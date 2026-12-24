package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// What an offline move's landing and promotion owe the copy they put in the
// instance's own location: the rules of internal/activator/promote_guard.go,
// which the first wake used to keep for them, and the lease they hold for it.

const doesNotRestore = "the staged replica does not restore clean"

// logged collects the process log until the test ends.
func logged(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(io.MultiWriter(old, &buf))
	t.Cleanup(func() { log.SetOutput(old) })
	return &buf
}

// ltxIn is the names of the LTX files under prefix, oldest first.
func (lw *landWorld) ltxIn(bucket, prefix string) []string {
	var out []string
	for k := range lw.sw.list(bucket, prefix) {
		if strings.HasSuffix(k, ".ltx") {
			out = append(out, strings.TrimPrefix(k, prefix))
		}
	}
	slices.SortFunc(out, func(a, b string) int { return strings.Compare(filepath.Base(a), filepath.Base(b)) })
	return out
}

// A replica that only its listing condemns: two formats side by side, a gap,
// a file too short to be one. The first wake refuses such a copy, so the
// landing must, while the move can still go back, for one that changed after
// the seal judged it. The source then serves again with every row.
func TestE2EALandingThatRefusesTheCopyGoesBack(t *testing.T) {
	src := activator.HibernatePrefix(sealPrefix, offHost) + "/"
	for _, c := range spoilCases {
		t.Run(c.name, func(t *testing.T) {
			w := newE2EWorld(t, landOpts{})
			db := w.ie.row(offHost).DBPath
			for range 3 {
				w.sw.writeRows(w.ie, db, w.rows, w.rows+1, true)
				w.rows++
			}
			if n := len(w.ltxIn(sealIE, src)); n < 3 {
				t.Fatalf("fixture: %d files", n)
			}
			out := logged(t)
			w.begin()
			spoiled := false
			offlineSealFaults.Store(w.ie.w, func(point string) error {
				if point == "checkpoint" && !spoiled {
					spoiled = true
					c.spoil(w.landWorld, src)
				}
				return nil
			})
			t.Cleanup(func() { offlineSealFaults.Delete(w.ie.w) })
			w.seal()
			if !spoiled {
				t.Fatal("fixture: the replica is as it was")
			}
			w.accept("flip", "", provision.OfflineLanding)
			w.tickAll()
			w.tickAll()
			r := w.wd.reportFor(w.id, moves.OfflineRoleTarget, "uk-box")
			if r.Phase != moves.OfflinePhaseFailed || r.Items["db"].Reason != doesNotRestore {
				t.Fatalf("phase %s, db %+v", r.Phase, r.Items["db"])
			}
			if !strings.Contains(out.String(), c.cause.Error()) {
				t.Fatalf("the box's log does not say %q", c.cause)
			}
			if got := w.s3.current(t, sealUK, ownLoc()); len(got) != 0 {
				t.Fatalf("the location has %v", keysOf(got))
			}
			w.accept("abort", "", provision.OfflineReverting)
			w.until("the revert", nextIs("finish"))
			w.finish("aborted")
			w.tickAll()
			if _, _, err := w.wd.s.Get(context.Background(), moves.OfflinePromotedKey(offHost, w.id)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a promoted record: %v", err)
			}
			rt := w.ie.row(offHost)
			if rt == nil || rt.Status != "ready" {
				t.Fatalf("the source's row %+v", rt)
			}
			l, err := w.ieEB.Acquire(context.Background(), *rt)
			if err != nil {
				t.Fatal(err)
			}
			defer l.Release(context.Background())
			if fresh, err := w.ieEB.Restore(context.Background(), *rt); err != nil || fresh {
				t.Fatalf("the source's wake: fresh %v, %v", fresh, err)
			}
			if n := countRows(t, rt.DBPath); n != w.rows {
				t.Fatalf("the source has %d rows, want %d", n, w.rows)
			}
		})
	}
}

// putV3Backup puts a Litestream v0.3 snapshot of a database of n rows under
// prefix in bucket, newer than everything there.
func putV3Backup(lw *landWorld, bucket, prefix string, n int) {
	t := lw.t
	t.Helper()
	db := filepath.Join(t.TempDir(), "old.db")
	lw.sw.writeRows(lw.uk, db, 0, n, false)
	body, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	// One LZ4 frame with its blocks stored, not compressed.
	frame := []byte{0x04, 0x22, 0x4d, 0x18, 0x60, 0x40, 0x82}
	for len(body) > 0 {
		b := body[:min(len(body), 64<<10)]
		body = body[len(b):]
		frame = append(frame, byte(len(b)), byte(len(b)>>8), byte(len(b)>>16), 0x80)
		frame = append(frame, b...)
	}
	lw.s3.f.Advance(24 * time.Hour)
	lw.s3.f.Put(bucket, prefix+"generations/0123456789abcdef/snapshots/00000000.snapshot.lz4", append(frame, 0, 0, 0, 0))
}

// merged is one LTX file holding files, which are contiguous.
func merged(t *testing.T, files ...[]byte) []byte {
	t.Helper()
	var in []io.Reader
	for _, f := range files {
		in = append(in, bytes.NewReader(f))
	}
	var out bytes.Buffer
	c, err := ltx.NewCompactor(&out, in)
	if err != nil {
		t.Fatal(err)
	}
	c.HeaderFlags = ltx.HeaderFlagNoChecksum
	if err := c.Compact(context.Background()); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func ltxSpan(t *testing.T, level int, first, last string) string {
	t.Helper()
	from, _, err := ltx.ParseFilename(filepath.Base(first))
	if err != nil {
		t.Fatal(err)
	}
	_, to, err := ltx.ParseFilename(filepath.Base(last))
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%04x/%s", level, ltx.FormatFilename(from, to))
}

// restoredRows restores the copy at loc through the sealed transaction, as
// the landing does, and again as a cold wake does.
func restoredRows(t *testing.T, loc string, txid uint64) (pinned, cold int) {
	t.Helper()
	ctx, dir := context.Background(), t.TempDir()
	a, b := filepath.Join(dir, "pinned.db"), filepath.Join(dir, "cold.db")
	if err := lease.ProveRestoreAt(ctx, sealUK, strings.TrimSuffix(loc, "/"), sealUKRegion, a, txid); err != nil {
		t.Fatalf("the pinned restore: %v", err)
	}
	if ok, err := lease.Restore(ctx, b, sealUK, strings.TrimSuffix(loc, "/"), sealUKRegion); err != nil || !ok {
		t.Fatalf("a cold restore: %v %v", ok, err)
	}
	return countRows(t, a), countRows(t, b)
}

// The landing restores the sealed transaction, and a cold wake restores the
// newest. Over every listing the landing accepts the two are the same copy:
// here every set of eight files a replica can have, at the sealed position.
func TestAnAcceptedListingRestoresOneWay(t *testing.T) {
	lw := newLandWorld(t)
	db := filepath.Join(t.TempDir(), offHost+".db")
	const loc, scratch = "formats/", "formats-source/"
	var files []string
	var bodies [][]byte
	for i := range 3 {
		lw.sw.writeRows(lw.uk, db, i*5, i*5+5, false)
		lw.replicateTo(db, scratch)
	}
	files = lw.ltxIn(sealUK, scratch)
	for _, f := range files {
		b, _ := lw.s3.f.Current(sealUK, scratch+f)
		bodies = append(bodies, b)
	}
	n := len(files)
	if n < 3 {
		t.Fatalf("fixture: the replica has %v", files)
	}
	parts := []struct {
		name string
		body []byte
	}{
		{files[n-1], bodies[n-1]},
		{files[0], bodies[0]},
		{files[1], bodies[1]},
		{ltxSpan(t, 1, files[0], files[1]), merged(t, bodies[0], bodies[1])},
		{ltxSpan(t, 2, files[1], files[n-1]), merged(t, bodies[1:]...)},
		{ltxSpan(t, 9, files[0], files[n-1]), merged(t, bodies...)},
		{"0003/0000000000000001-0000000000000001.ltx", []byte("short")},
		{"", nil}, // a v0.3 backup
	}
	_, final, err := ltx.ParseFilename(filepath.Base(files[n-1]))
	if err != nil {
		t.Fatal(err)
	}
	accepted, refused := 0, 0
	for set := range 1 << len(parts) {
		for k := range lw.sw.list(sealUK, loc) {
			lw.s3.f.BareDelete(sealUK, k)
		}
		var names []string
		for i, p := range parts {
			switch {
			case set&(1<<i) == 0:
				continue
			case p.body == nil:
				putV3Backup(lw, sealUK, loc, 2)
			default:
				lw.s3.f.Put(sealUK, loc+p.name, p.body)
			}
			names = append(names, p.name)
		}
		objs := lw.sw.list(sealUK, loc)
		if replicaPosition(objs, loc) != uint64(final) {
			continue // the landing refuses it for its position
		}
		if err := lease.ClassifyListing(loc, objs).Restorable(context.Background()); err != nil {
			refused++
			continue
		}
		accepted++
		if pinned, cold := restoredRows(t, loc, uint64(final)); pinned != 15 || cold != 15 {
			t.Fatalf("%v: %d rows pinned, %d cold, want 15", names, pinned, cold)
		}
	}
	if accepted < 10 || refused < 10 {
		t.Fatalf("fixture: %d listings accepted, %d refused", accepted, refused)
	}
}

// The same through a move whose agent stops between the promotion and the
// placement, so that the first wake restores cold from the location.
func TestAFirstWakeAfterACrashHasTheSealedRows(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, lw *landWorld, files []string){
		"as sealed": func(*testing.T, *landWorld, []string) {},
		"one whole snapshot": func(t *testing.T, lw *landWorld, files []string) {
			lw.mergeStaged(9, files)
			for _, f := range files {
				lw.s3.f.BareDelete(sealUK, stagedLoc()+f)
			}
		},
		"a snapshot beside the files it holds": func(t *testing.T, lw *landWorld, files []string) { lw.mergeStaged(9, files) },
		"times in another order": func(t *testing.T, lw *landWorld, files []string) {
			for _, f := range slices.Backward(files) {
				b, _ := lw.s3.f.Current(sealUK, stagedLoc()+f)
				lw.s3.f.Advance(time.Hour)
				lw.s3.f.Put(sealUK, stagedLoc()+f, b)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			lw := newLandWorld(t)
			lw.olderStay()
			change(t, lw, lw.ltxIn(sealUK, stagedLoc()))
			lw.reseal()
			lw.landAndOpen()
			crashed := lw.crashAt("offline-promoted")
			lw.uk.tick()
			if *crashed != 1 {
				t.Fatal("fixture: not reached")
			}
			lw.restart()
			lw.uk.tick()
			lw.requireOpened()
			if db := lw.uk.row(offHost).DBPath; lexists(db) {
				t.Fatal("fixture: the wake is not a cold one")
			}
			if n := lw.wake(); n != 20 {
				t.Fatalf("the first wake has %d rows, want 20", n)
			}
		})
	}
}

// mergeStaged puts one file holding files beside them, at level.
func (lw *landWorld) mergeStaged(level int, files []string) {
	var bodies [][]byte
	for _, f := range files {
		b, _ := lw.s3.f.Current(sealUK, stagedLoc()+f)
		bodies = append(bodies, b)
	}
	lw.s3.f.Put(sealUK, stagedLoc()+ltxSpan(lw.t, level, files[0], files[len(files)-1]), merged(lw.t, bodies...))
}

// --- only what was checked is promoted ------------------------------------------

// tamperMirror is a mirror that calls before ahead of a call it names.
type tamperMirror struct {
	lease.MirrorStore
	list func(prefix string)
	copy func(key string) error
}

func (m tamperMirror) List(ctx context.Context, bucket, prefix string) (map[string]lease.MirrorObject, error) {
	if m.list != nil {
		m.list(prefix)
	}
	return m.MirrorStore.List(ctx, bucket, prefix)
}

func (m tamperMirror) Copy(ctx context.Context, srcBucket, srcKey, srcETag, dstBucket, dstKey string) (string, error) {
	if m.copy != nil {
		if err := m.copy(srcKey); err != nil {
			return "", err
		}
	}
	return m.MirrorStore.Copy(ctx, srcBucket, srcKey, srcETag, dstBucket, dstKey)
}

func (lw *landWorld) tamper(with tamperMirror) {
	lw.restart() // the worker keeps the mirror it has opened
	mirror := lw.uk.w.cfg.Mirror
	lw.uk.w.cfg.Mirror = func(ctx context.Context, region string) (lease.MirrorStore, error) {
		m, err := mirror(ctx, region)
		with.MirrorStore = m
		return with, err
	}
}

// requireStay: the location is still the older stay's, and nothing opened.
func (lw *landWorld) requireStay(when string) {
	t := lw.t
	t.Helper()
	if _, ok := lw.promoted(); ok {
		t.Fatalf("%s: promoted", when)
	}
	if rt := lw.uk.row(offHost); !registry.IsHold(rt.Status) || lexists(rt.DBPath) {
		t.Fatalf("%s: opened: %+v", when, rt)
	}
	got := lw.s3.current(t, sealUK, ownLoc())
	for k, v := range lw.stay {
		if g, ok := got[k]; !ok || fmt.Sprint(g) != fmt.Sprint(v) {
			t.Fatalf("%s: %s of the older stay is gone or changed", when, k)
		}
	}
}

// The staged copy changes after the landing's last look at it, to bytes of
// the same length. What was restored and checked is not what would be copied,
// so nothing is.
func TestOpenPromotesOnlyTheListingThatWasChecked(t *testing.T) {
	lw := newLandWorld(t)
	lw.olderStay()
	lw.landAndOpen()
	file := lw.ltxIn(sealUK, stagedLoc())[0]
	lists := 0
	lw.tamper(tamperMirror{list: func(prefix string) {
		if prefix != stagedLoc() {
			return
		}
		if lists++; lists == 2 { // the db item's, then the copy's
			b, _ := lw.s3.f.Current(sealUK, stagedLoc()+file)
			b = bytes.Clone(b)
			b[len(b)/2] ^= 0xff
			lw.s3.f.Put(sealUK, stagedLoc()+file, b)
		}
	}})
	lw.uk.pass()
	if lists < 2 {
		t.Fatalf("fixture: %d listings", lists)
	}
	lw.requireStay("after the change")
}

// A staged object that changes while it is copied stops the promotion before
// it deletes anything, and the next pass makes it whole.
func TestAPromotionDeletesNothingUntilEveryCopyLanded(t *testing.T) {
	lw := newLandWorld(t)
	lw.olderStay()
	lw.s3.f.Put(sealUK, ownLoc()+"stay-only.bin", []byte("the older stay's"))
	lw.stay = lw.s3.current(t, sealUK, ownLoc())
	lw.landAndOpen()
	var changed atomic.Bool
	lw.tamper(tamperMirror{copy: func(key string) error {
		if strings.HasPrefix(key, stagedLoc()) && changed.CompareAndSwap(false, true) {
			return lease.ErrCopySourceChanged
		}
		return nil
	}})
	lw.uk.pass()
	if !changed.Load() {
		t.Fatal("fixture: nothing was copied")
	}
	if _, ok := lw.s3.f.Current(sealUK, ownLoc()+"stay-only.bin"); !ok {
		t.Fatal("deleted from the location with a copy still owed")
	}
	if _, ok := lw.promoted(); ok {
		t.Fatal("promoted")
	}
	lw.uk.tick()
	lw.requireOpened()
	lw.requirePromoted()
}

// --- the promotion's lease ------------------------------------------------------

func locationLockOwner(t *testing.T) string {
	t.Helper()
	_, owner, _, err := lease.LockState(context.Background(), sealUK, strings.TrimSuffix(ownLoc(), "/"), sealUKRegion)
	if err != nil {
		t.Fatal(err)
	}
	return owner
}

// expireLocationLock makes the location's lease one whose time has passed.
func (lw *landWorld) expireLocationLock() {
	key := ownLoc() + "lock.json"
	body, ok := lw.s3.f.Current(sealUK, key)
	var lock litestream.Lease
	if err := json.Unmarshal(body, &lock); !ok || err != nil {
		lw.t.Fatalf("fixture: the lock is %q (%v)", body, err)
	}
	lock.ExpiresAt = time.Now().Add(-time.Minute)
	lw.s3.f.Put(sealUK, key, mustJSON(lw.t, lock))
}

// failLockDeletes fails the deletes of the location's lease that fail picks,
// by their number, and records everything else.
func (lw *landWorld) failLockDeletes(fail func(n int) bool) *s3Log {
	n := 0
	return lw.watchS3(func(op, key string) error {
		if op == "delete" && key == ownLoc()+"lock.json" {
			if n++; fail(n) {
				return errors.New("injected")
			}
		}
		return nil
	})
}

// The first wake needs the location's lease, so a row must not be released
// while the promotion's may still stand.
func TestAPromotionLeaseThatIsReleasedLateStillOpens(t *testing.T) {
	lw := newLandWorld(t)
	lw.landAndOpen()
	fails := 0
	lw.failLockDeletes(func(n int) bool {
		if n <= 4 { // more than one Release makes, however it retries
			fails = n
			return true
		}
		return false
	})
	lw.uk.pass()
	if fails == 0 {
		t.Fatal("fixture: no delete failed")
	}
	lw.requireOpened()
	if owner := locationLockOwner(t); owner != "" {
		t.Fatalf("opened with the lease held by %s", owner)
	}
	if n := lw.wake(); n != 20 {
		t.Fatalf("the first wake has %d rows, want 20", n)
	}
}

func TestAPromotionLeaseThatIsNotReleasedKeepsTheRowHeld(t *testing.T) {
	old := promoteReleaseWait
	t.Cleanup(func() { promoteReleaseWait = old })
	promoteReleaseWait = 100 * time.Millisecond
	lw := newLandWorld(t)
	lw.landAndOpen()
	s3 := lw.failLockDeletes(func(int) bool { return true })
	step := func() error {
		return lw.uk.w.offlineTargetStep(context.Background(), lw.wd.s, lw.wd.record())
	}
	for i := range 3 {
		if i == 2 { // it finds the lease expired, takes it and owes it again
			lw.expireLocationLock()
		}
		if err := step(); err == nil {
			t.Fatalf("pass %d: no error", i)
		}
		if rt := lw.uk.row(offHost); !registry.IsHold(rt.Status) {
			t.Fatalf("pass %d: released with the lease owed: %+v", i, rt)
		}
		if _, ok := lw.promoted(); !ok {
			t.Fatalf("pass %d: not promoted", i)
		}
		if locationLockOwner(t) == "" {
			t.Fatalf("fixture: pass %d left no lease", i)
		}
		for _, op := range s3.take() {
			if i > 0 && strings.HasPrefix(op, "copy ") {
				t.Fatalf("pass %d copied again: %s", i, op)
			}
		}
	}
	lw.sw.fake.FailOn = nil
	lw.expireLocationLock()
	if err := step(); err != nil {
		t.Fatal(err)
	}
	lw.requireOpened()
	if owner := locationLockOwner(t); owner != "" {
		t.Fatalf("opened with the lease held by %s", owner)
	}
	if n := lw.wake(); n != 20 {
		t.Fatalf("the first wake has %d rows, want 20", n)
	}
}

// A lease that is already gone, or someone else's, leaves nothing to release.
func TestAPromotionLeaseThatIsGoneIsSettled(t *testing.T) {
	lw := newLandWorld(t)
	lw.landAndOpen()
	lw.uk.w.cfg.landFault = func(p string) error {
		if p == "offline-promoted" {
			lw.s3.f.BareDelete(sealUK, ownLoc()+"lock.json")
		}
		return nil
	}
	lw.uk.pass()
	lw.requireOpened()
}
