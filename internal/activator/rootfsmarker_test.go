//go:build linux

package activator

// Branch review r1 P1-1: a rootfs instance never boots empty after it has
// served, across boxes. The local good build (GoodVersion) is registry
// state, so a replacement box with a fresh registry cannot tell a first
// boot from a lost database; the lifetime's first-boot marker beside the
// replica can (rootfsmarker.go). The two-box and the real-store tests run
// the production ExecBackend over a shared bucket (release.DirStore) and
// real Litestream; the rest use fakeBackend's marker.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// faultyBucket is a hibernate bucket whose Get or Put can be made to fail,
// counting what it is asked.
type faultyBucket struct {
	release.Store
	mu             sync.Mutex
	getErr, putErr error
	gets, puts     int
}

func (f *faultyBucket) Get(ctx context.Context, key string) ([]byte, string, error) {
	f.mu.Lock()
	err := f.getErr
	if strings.Contains(key, "/"+rootfsMarkerDir+"/") {
		f.gets++
	}
	f.mu.Unlock()
	if err != nil {
		return nil, "", err
	}
	return f.Store.Get(ctx, key)
}

func (f *faultyBucket) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	f.mu.Lock()
	err := f.putErr
	if strings.Contains(key, "/"+rootfsMarkerDir+"/") {
		f.puts++
	}
	f.mu.Unlock()
	if err != nil {
		return "", err
	}
	return f.Store.Put(ctx, key, body, ifMatch)
}

func (f *faultyBucket) set(getErr, putErr error) {
	f.mu.Lock()
	f.getErr, f.putErr = getErr, putErr
	f.mu.Unlock()
}

func (f *faultyBucket) counts() (gets, puts int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gets, f.puts
}

func wakeOnce(a *Service, rt registry.Route) error {
	done, err := a.beginRequest(context.Background(), rt)
	if err == nil {
		done()
	}
	return err
}

func markerPresent(t *testing.T, s release.Store, eb *ExecBackend, rt registry.Route) bool {
	t.Helper()
	_, _, err := s.Get(context.Background(), eb.Cfg.rootfsMarkerKey(rt))
	if err == nil {
		return true
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read the marker: %v", err)
	}
	return false
}

// The failure the review names, end to end: box A first-boots lifetime 1,
// writes and confirms the marker before it places the database, and serves; it never records a good
// build anywhere box B can see, and the replica is then lost. Box B, with
// its own registry and data directory (GoodVersion empty, no database, no
// replica), reads the marker under its lease and refuses: nothing placed,
// nothing started, the lease given back, and never the build's failure.
func TestRootfsReplacementBoxRefusesAfterTheReplicaIsLost(t *testing.T) {
	dir := t.TempDir()
	rig := &bucketRig{dir: dir}
	bucket := &faultyBucket{Store: release.NewDirStore(filepath.Join(dir, "bucket"))}

	aA, bbA, ctlA, rtA := bucketServiceOn(t, rig, bucket)
	rtA.Incarnation = 1
	if err := wakeOnce(aA, rtA); err != nil {
		t.Fatalf("box A's first boot: %v; calls:\n%s", err, ctlA.joined())
	}
	if bbA.placements() != 1 || !markerPresent(t, bucket.Store, bbA.ExecBackend, rtA) {
		t.Fatalf("box A: placements %d, marker %v; want 1, present", bbA.placements(), markerPresent(t, bucket.Store, bbA.ExecBackend, rtA))
	}
	if gets, puts := bucket.counts(); gets != 2 || puts != 1 {
		t.Fatalf("box A's first boot asked the bucket %d GETs and %d PUTs for the marker, want 2 (read, read back) and 1", gets, puts)
	}
	sleepEntry(t, aA, rtA.Host)
	if err := os.RemoveAll(filepath.Join(rig.dir, "replica")); err != nil {
		t.Fatal(err)
	}

	aB, bbB, ctlB, rtB := bucketServiceOn(t, rig, bucket)
	rtB.Incarnation = 1
	if rtB.GoodVersion != "" || rtB.DBPath == rtA.DBPath {
		t.Fatalf("rig: box B's row %+v is not a fresh box's", rtB)
	}
	err := wakeOnce(aB, rtB)
	if !errors.Is(err, errRootfsReplicaMissing) || !errors.Is(err, errRootfsRefused) {
		t.Fatalf("box B's wake = %v, want a rootfs refusal with errRootfsReplicaMissing", err)
	}
	if v := verdictOf(err); v != gateNoOwnership {
		t.Errorf("verdictOf = %d, want gateNoOwnership (never the build's failure)", v)
	}
	if bbB.placements() != 0 || len(ctlB.started()) != 0 {
		t.Fatalf("box B placed %d and started %v: it booted empty", bbB.placements(), ctlB.started())
	}
	if _, err := os.Stat(rtB.DBPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("box B wrote a database: %v", err)
	}
	if aB.entryCount() != 0 {
		t.Fatal("box B kept an entry for the refused wake")
	}
	if gets, puts := bucket.counts(); gets != 3 || puts != 1 {
		t.Fatalf("after box B: %d marker GETs and %d PUTs, want 3 and 1 (one GET for the fresh wake, no write)", gets, puts)
	}
}

// A deleted and recreated instance with the same host is a new lifetime
// (a higher Incarnation): it does not inherit the old lifetime's marker,
// so its fresh first boot places, writes its own marker and serves.
func TestRootfsRecreatedLifetimeFirstBootsAfresh(t *testing.T) {
	dir := t.TempDir()
	rig := &bucketRig{dir: dir}
	bucket := release.NewDirStore(filepath.Join(dir, "bucket"))
	a, bb, ctl, rt := bucketServiceOn(t, rig, bucket)
	old := rt
	old.Incarnation = 1
	body := []byte(`{"host":"` + rt.Host + `","incarnation":1}`)
	if _, err := bucket.Put(context.Background(), bb.Cfg.rootfsMarkerKey(old), body, ""); err != nil {
		t.Fatal(err)
	}
	rt.Incarnation = 2
	if err := wakeOnce(a, rt); err != nil {
		t.Fatalf("the new lifetime's first boot: %v; calls:\n%s", err, ctl.joined())
	}
	if bb.placements() != 1 || len(ctl.started()) != 1 {
		t.Fatalf("placements %d, starts %d; want 1, 1", bb.placements(), len(ctl.started()))
	}
	if !markerPresent(t, bucket, bb.ExecBackend, rt) {
		t.Fatal("the new lifetime's marker was not written")
	}
	if bb.Cfg.rootfsMarkerKey(rt) == bb.Cfg.rootfsMarkerKey(old) {
		t.Fatal("two lifetimes share one marker key")
	}
}

// The marker sits beside the replica: under the instance's hibernate
// prefix, one key per lifetime.
func TestRootfsMarkerKeyIsBesideTheReplica(t *testing.T) {
	c := Config{Prefix: "instances"}
	rt := rootfsGateRoute("shop.example.com")
	rt.Incarnation = 7
	if got, want := c.rootfsMarkerKey(rt), c.hibernatePrefix(rt.Host)+"/rootfs-initialized/7.json"; got != want {
		t.Fatalf("marker key %q, want %q", got, want)
	}
}

// A marker that cannot be written refuses the first boot with nothing
// placed and the lease given back, so the next wake is a fresh first boot
// again and tries the write again; it places and starts only once the
// write is confirmed (r2 ruling: no local pending record).
func TestRootfsUnwritableMarkerRefusesTheFirstBoot(t *testing.T) {
	dir := t.TempDir()
	bucket := &faultyBucket{Store: release.NewDirStore(filepath.Join(dir, "bucket"))}
	a, bb, ctl, rt := bucketServiceOn(t, &bucketRig{dir: dir}, bucket)
	bucket.set(nil, errors.New("access denied"))

	for i := 0; i < 2; i++ {
		err := wakeOnce(a, rt)
		if err == nil || !strings.Contains(err.Error(), "access denied") || !errors.Is(err, errRootfsRefused) {
			t.Fatalf("wake %d = %v, want a rootfs refusal carrying the write's error", i, err)
		}
		if v := verdictOf(err); v != gateNoOwnership {
			t.Errorf("wake %d: verdictOf = %d, want gateNoOwnership", i, v)
		}
		if n := len(ctl.started()); n != 0 || bb.placements() != 0 {
			t.Fatalf("wake %d: started %d, placed %d with no marker confirmed", i, n, bb.placements())
		}
		if _, err := os.Stat(rt.DBPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("wake %d wrote a database: %v", i, err)
		}
	}
	if _, puts := bucket.counts(); puts != 2 {
		t.Fatalf("marker PUTs %d, want 2: each fresh retry writes it again", puts)
	}

	bucket.set(nil, nil)
	if err := wakeOnce(a, rt); err != nil {
		t.Fatalf("the wake once the bucket takes the write: %v; calls:\n%s", err, ctl.joined())
	}
	if !markerPresent(t, bucket.Store, bb.ExecBackend, rt) || len(ctl.started()) != 1 || bb.placements() != 1 {
		t.Fatalf("marker %v, starts %d, placements %d; want present, 1, 1", markerPresent(t, bucket.Store, bb.ExecBackend, rt), len(ctl.started()), bb.placements())
	}
	sleepEntry(t, a, rt.Host)
	// A warm wake asks the bucket nothing.
	gets, puts := bucket.counts()
	if err := wakeOnce(a, rt); err != nil {
		t.Fatalf("a warm wake: %v", err)
	}
	if g, p := bucket.counts(); g != gets || p != puts {
		t.Fatalf("a warm wake asked the bucket %d GETs and %d PUTs", g-gets, p-puts)
	}
}

// Interrupted init is refused (r2 ruling): an agent that stopped after the
// marker was confirmed and before the database was placed leaves the
// marker and nothing else. The next wake, on this box or any other, is a
// fresh wake that finds the marker and refuses with nothing placed, until
// an operator deletes the marker (rootfsmarker.go's recipe). Then the
// next wake first-boots.
func TestRootfsInterruptedInitRefusesUntilTheMarkerIsDeleted(t *testing.T) {
	dir := t.TempDir()
	bucket := release.NewDirStore(filepath.Join(dir, "bucket"))
	a, bb, ctl, rt := bucketServiceOn(t, &bucketRig{dir: dir}, bucket)
	if err := bb.WriteRootfsMarker(context.Background(), rt); err != nil {
		t.Fatal(err)
	}
	err := wakeOnce(a, rt)
	if !errors.Is(err, errRootfsReplicaMissing) || !errors.Is(err, errRootfsRefused) {
		t.Fatalf("wake after an interrupted init = %v, want a refused errRootfsReplicaMissing", err)
	}
	if bb.placements() != 0 || len(ctl.started()) != 0 {
		t.Fatalf("placements %d, starts %d; want 0, 0", bb.placements(), len(ctl.started()))
	}
	if err := bucket.Delete(context.Background(), bb.Cfg.rootfsMarkerKey(rt)); err != nil {
		t.Fatal(err)
	}
	if err := wakeOnce(a, rt); err != nil {
		t.Fatalf("the wake after the operator's repair: %v; calls:\n%s", err, ctl.joined())
	}
	if bb.placements() != 1 || len(ctl.started()) != 1 || !markerPresent(t, bucket, bb.ExecBackend, rt) {
		t.Fatalf("placements %d, starts %d; want 1, 1 and the marker back", bb.placements(), len(ctl.started()))
	}
}

// A marker that cannot be read refuses (fail closed): no placeholder, no
// start, no write.
func TestRootfsUnreadableMarkerRefuses(t *testing.T) {
	dir := t.TempDir()
	bucket := &faultyBucket{Store: release.NewDirStore(filepath.Join(dir, "bucket"))}
	a, bb, ctl, rt := bucketServiceOn(t, &bucketRig{dir: dir}, bucket)
	bucket.set(errors.New("slow down"), nil)
	err := wakeOnce(a, rt)
	if err == nil || !strings.Contains(err.Error(), "slow down") || !errors.Is(err, errRootfsRefused) {
		t.Fatalf("wake = %v, want a rootfs refusal carrying the read's error", err)
	}
	if errors.Is(err, errRootfsReplicaMissing) {
		t.Errorf("an unreadable marker reads as a present one: %v", err)
	}
	if bb.placements() != 0 || len(ctl.started()) != 0 {
		t.Fatalf("placements %d, starts %d; want 0, 0", bb.placements(), len(ctl.started()))
	}
	if _, puts := bucket.counts(); puts != 0 {
		t.Fatalf("marker PUTs %d after an unreadable read", puts)
	}
}

// A box with no hibernate bucket store cannot read or write the marker:
// the first boot refuses before it places anything.
func TestRootfsFirstBootWithoutAMarkerStoreRefuses(t *testing.T) {
	a, bb, ctl, rt := bucketService(t)
	bb.FilesStore = nil
	err := wakeOnce(a, rt)
	if !errors.Is(err, errNoRootfsMarker) || !errors.Is(err, errRootfsRefused) {
		t.Fatalf("wake = %v, want a refused errNoRootfsMarker", err)
	}
	if bb.placements() != 0 || len(ctl.started()) != 0 {
		t.Fatalf("placements %d, starts %d; want 0, 0", bb.placements(), len(ctl.started()))
	}
}

// Through fakeBackend: the order (marker read, marker write, the read back,
// placeholder, start), and each refusal giving the lease back with nothing
// placed or started. A write conflict is never taken as the marker: only
// the read back confirms it (census r2 P1-1).
func TestRootfsFirstBootMarkerOrderAndRefusals(t *testing.T) {
	t.Run("order", func(t *testing.T) {
		a, b, _, _ := gateService(t)
		b.restoreFresh = true
		if err := wakeOnce(a, rootfsGateRoute("shop.example.com")); err != nil {
			t.Fatalf("first wake: %v", err)
		}
		ev := b.events()
		idx := func(s string) int {
			for i, e := range ev {
				if e == s || strings.HasPrefix(e, s) {
					return i
				}
			}
			return -1
		}
		r, w, p, s := idx("marker-read"), idx("marker-write"), idx("placeholder"), idx("start")
		back := -1
		for i := w + 1; w >= 0 && i < len(ev); i++ {
			if ev[i] == "marker-read" {
				back = i
				break
			}
		}
		if r < 0 || !(r < w && w < back && back < p && p < s) {
			t.Fatalf("order %v: want marker-read, marker-write, marker-read, placeholder, start", ev)
		}
	})
	t.Run("a conflict the read back confirms", func(t *testing.T) {
		a, b, _, _ := gateService(t)
		b.restoreFresh = true
		b.marker.writeErr = release.ErrCASConflict
		if err := wakeOnce(a, rootfsGateRoute("shop.example.com")); err != nil {
			t.Fatalf("wake = %v, want admitted: the read back found the marker", err)
		}
		if b.placeholders != 1 || b.starts != 1 {
			t.Fatalf("placeholders %d, starts %d; want 1, 1", b.placeholders, b.starts)
		}
	})
	for name, set := range map[string]func(b *fakeBackend, rt registry.Route){
		"present":    func(b *fakeBackend, rt registry.Route) { b.marker.marked = map[string]bool{markerID(rt): true} },
		"unreadable": func(b *fakeBackend, _ registry.Route) { b.marker.readErr = errors.New("unreadable") },
		"unwritable": func(b *fakeBackend, _ registry.Route) { b.marker.writeErr = errors.New("unwritable") },
		"a conflict with nothing at the key": func(b *fakeBackend, _ registry.Route) {
			b.marker.writeErr, b.marker.writeLost = release.ErrCASConflict, true
		},
		"a read back that fails": func(b *fakeBackend, _ registry.Route) { b.marker.confirmErr = errors.New("slow down") },
	} {
		t.Run(name, func(t *testing.T) {
			a, b, _, _ := gateService(t)
			b.restoreFresh = true
			rt := rootfsGateRoute("shop.example.com")
			b.mu.Lock()
			set(b, rt)
			b.mu.Unlock()
			err := dueWake(a, rt)
			if err == nil || !errors.Is(err, errRootfsRefused) {
				t.Fatalf("wake = %v, want a rootfs refusal", err)
			}
			if (name == "present") != errors.Is(err, errRootfsReplicaMissing) {
				t.Errorf("wake = %v: errRootfsReplicaMissing only for a present marker", err)
			}
			if b.starts != 0 || b.releases != 1 {
				t.Fatalf("starts %d, releases %d; want 0, 1", b.starts, b.releases)
			}
			if b.placeholders != 0 {
				t.Fatalf("placeholders %d, want 0", b.placeholders)
			}
			if name == "a conflict with nothing at the key" && !errors.Is(err, errRootfsMarkerUnconfirmed) {
				t.Errorf("wake = %v, want errRootfsMarkerUnconfirmed", err)
			}
		})
	}
}

// A binary row is untouched: a fresh wake and a warm one never read or
// write a marker.
func TestBinaryWakesAskNoMarker(t *testing.T) {
	for _, fresh := range []bool{true, false} {
		t.Run(fmt.Sprintf("fresh=%v", fresh), func(t *testing.T) {
			a, b, _, _ := testActivator(t, time.Hour)
			a.gens = true
			t.Cleanup(func() { a.Shutdown(context.Background()) })
			b.restoreFresh = fresh
			rt := testRoute("blog.example.com")
			rt.Seed = `["seed"]`
			if err := wakeOnce(a, rt); err != nil {
				t.Fatalf("wake: %v", err)
			}
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.marker.reads != 0 || b.marker.writes != 0 || len(b.marker.marked) != 0 {
				t.Fatalf("a binary wake asked the marker: reads %d, writes %d, marked %v", b.marker.reads, b.marker.writes, b.marker.marked)
			}
		})
	}
}
