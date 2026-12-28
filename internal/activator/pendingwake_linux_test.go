//go:build linux

package activator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/rolloutwords"
)

// A pending wake and the start rule (managed fleets 1b, branch review R1
// P1-1). A wake reads its route, then waits for the instance lease. If the
// record moves to another box while it waits, that box can take the lease,
// write and release before the wait ends. The waiting wake must then judge
// the route as it is under the lease, not as it was before: the row it
// began from may be gone, retired or reassigned, and its local copy is
// then not the newest data.

const assignC = "2026-10-30T12:00:00.000000003Z"

// sharedLock is the one instance lease two boxes contend for: the fleet
// bucket's lock.json, held by at most one box at a time.
type sharedLock struct {
	mu     sync.Mutex
	holder string
}

func (l *sharedLock) take(who string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.holder != "" {
		return fmt.Errorf("lease held by %s", l.holder)
	}
	l.holder = who
	return nil
}

func (l *sharedLock) drop(who string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.holder == who {
		l.holder = ""
	}
}

func (l *sharedLock) heldBy() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.holder
}

// fleetBucket is the fleet bucket's replica of the host's database: a
// restore copies it down, a final sync copies the box's database up.
type fleetBucket struct {
	mu      sync.Mutex
	path    string
	has     bool
	uploads int
}

func (fb *fleetBucket) upload(t *testing.T, from string) {
	t.Helper()
	fb.mu.Lock()
	defer fb.mu.Unlock()
	copyFile(t, from, fb.path)
	fb.has = true
	fb.uploads++
}

func (fb *fleetBucket) uploadCount() int {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	return fb.uploads
}

func (fb *fleetBucket) restoreTo(t *testing.T, dbPath string) bool {
	t.Helper()
	fb.mu.Lock()
	defer fb.mu.Unlock()
	if !fb.has {
		return false
	}
	copyFile(t, fb.path, dbPath)
	return true
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	src, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		t.Fatal(err)
	}
	if err := dst.Close(); err != nil {
		t.Fatal(err)
	}
}

// leasedBox is one fleet box: the real start rule (ruleBackend over an
// ExecBackend) under the shared lock. gate, when set, holds the box's
// Acquire before it takes the lock; entered is closed once the Acquire is
// waiting there.
type leasedBox struct {
	*ruleBackend
	t       *testing.T
	name    string
	lock    *sharedLock
	bucket  *fleetBucket
	dbPath  string
	gate    chan struct{}
	entered chan struct{}
	once    sync.Once
}

func (b *leasedBox) Acquire(ctx context.Context, rt registry.Route) (Lease, error) {
	if b.entered != nil {
		b.once.Do(func() { close(b.entered) })
	}
	if b.gate != nil {
		<-b.gate
	}
	if err := b.lock.take(b.name); err != nil {
		return nil, err
	}
	l, err := b.ruleBackend.Acquire(ctx, rt)
	if err != nil {
		b.lock.drop(b.name)
		return nil, err
	}
	return &boxLease{inner: l.(*fakeLease), box: b}, nil
}

// boxLease drops the shared lock when it is released or when its
// replication closes; the close is the final sync, so the box's database
// goes up to the bucket first.
type boxLease struct {
	inner *fakeLease
	box   *leasedBox
}

func (l *boxLease) Err() error { return l.inner.Err() }

func (l *boxLease) Replicate(ctx context.Context, dbPath string, iv time.Duration) (Rep, error) {
	r, err := l.inner.Replicate(ctx, dbPath, iv)
	if err != nil {
		return nil, err
	}
	return &boxRep{Rep: r, box: l.box}, nil
}

func (l *boxLease) Release(ctx context.Context) error {
	err := l.inner.Release(ctx)
	l.box.lock.drop(l.box.name)
	return err
}

type boxRep struct {
	Rep
	box *leasedBox
}

func (r *boxRep) Close(ctx context.Context) error {
	r.box.bucket.upload(r.box.t, r.box.dbPath)
	err := r.Rep.Close(ctx)
	r.box.lock.drop(r.box.name)
	return err
}

// fleetBox is a box's Service over its own registry, holding rt.
func fleetBox(t *testing.T, name string, lock *sharedLock, bucket *fleetBucket, eb *ExecBackend, rt registry.Route) (*Service, *leasedBox, *registry.Registry) {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	box := &leasedBox{ruleBackend: &ruleBackend{fakeBackend: &fakeBackend{}, eb: eb, t: t},
		t: t, name: name, lock: lock, bucket: bucket, dbPath: rt.DBPath}
	a := newTrackedService(t, Config{Bucket: "test-bucket", Idle: time.Hour}, box, reg)
	a.Routes = reg
	return a, box, reg
}

// The review's interleaving, at the Service: box A's wake reads its route
// and stalls before its lease; the record moves to box B (A's row goes, and
// in the first case A retires it); B takes the lease, restores, writes and
// sleeps, releasing it; then A's acquisition resumes and succeeds. A must
// not boot the copy it kept under its old assignment: it refuses and gives
// the lease back. The other cases change A's row without a retirement (the
// row gone before A's reconcile retires it; the record moved away and back
// so A's row names a newer assignment): the check under the lease refuses
// those too, and the next wake judges the current route.
func TestPendingWakeDoesNotBootAStaleCopy(t *testing.T) {
	for _, tc := range []struct {
		name string
		// change is what happens to A's row while A's wake waits.
		change func(t *testing.T, a *Service, reg *registry.Registry, host string)
		gone   bool
	}{
		{
			name: "retired and gone",
			change: func(t *testing.T, a *Service, reg *registry.Registry, host string) {
				if err := reg.Delete(host); err != nil {
					t.Fatal(err)
				}
				a.RetireExcept(map[string]bool{})
			},
			gone: true,
		},
		{
			name: "gone before the retirement",
			change: func(t *testing.T, _ *Service, reg *registry.Registry, host string) {
				if err := reg.Delete(host); err != nil {
					t.Fatal(err)
				}
			},
			gone: true,
		},
		{
			name: "moved away and back",
			change: func(t *testing.T, _ *Service, reg *registry.Registry, host string) {
				if err := reg.SetFleetAssignment(host, assignC, true); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lock := &sharedLock{}
			bucket := &fleetBucket{path: filepath.Join(t.TempDir(), "replica.db")}
			swapRestoreReplica(t, func(_ context.Context, dbPath, _, _, _ string) (bool, error) {
				return bucket.restoreTo(t, dbPath), nil
			})

			// A served the instance under assignA and slept: its local copy
			// (one row) is kept under assignA, and the bucket holds the same.
			ebA := testExecBackend(t)
			rtA := fleetRoute(ebA, assignA, false)
			writeUsableDB(t, rtA.DBPath)
			writeAssignedMarker(t, rtA.DBPath, assignA)
			bucket.upload(t, rtA.DBPath)
			aSvc, boxA, regA := fleetBox(t, "pi-1", lock, bucket, ebA, rtA)
			boxA.gate, boxA.entered = make(chan struct{}), make(chan struct{})

			// A's wake reads its route and waits for the lease.
			woke := make(chan error, 1)
			goTracked(func() {
				release, err := aSvc.beginRequest(context.Background(), rtA)
				if err == nil {
					release()
				}
				woke <- err
			})
			select {
			case <-boxA.entered:
			case <-time.After(10 * time.Second):
				t.Fatal("A's wake never reached its lease")
			}

			// The record moves to B: A's row changes.
			tc.change(t, aSvc, regA, rtA.Host)

			// B takes the lease, restores the replica, writes a second row
			// and sleeps: its final sync puts two rows in the bucket and
			// releases the lease.
			ebB := testExecBackend(t)
			rtB := fleetRoute(ebB, assignB, true)
			bSvc, boxB, _ := fleetBox(t, "pi-2", lock, bucket, ebB, rtB)
			release, err := bSvc.beginRequest(context.Background(), rtB)
			if err != nil {
				t.Fatalf("B's wake: %v", err)
			}
			release()
			boxB.fakeBackend.mu.Lock()
			bStarts := boxB.starts
			boxB.fakeBackend.mu.Unlock()
			if bStarts != 1 {
				t.Fatalf("B started %d times, want 1", bStarts)
			}
			appendRow(t, rtB.DBPath)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			bSvc.Shutdown(ctx)
			if h := lock.heldBy(); h != "" {
				t.Fatalf("B's sleep left the lease held by %s", h)
			}

			// A's acquisition resumes and takes the free lease.
			close(boxA.gate)
			var wakeErr error
			select {
			case wakeErr = <-woke:
			case <-time.After(10 * time.Second):
				t.Fatal("A's wake never finished")
			}
			boxA.fakeBackend.mu.Lock()
			starts := boxA.starts
			boxA.fakeBackend.mu.Unlock()
			if starts != 0 || wakeErr == nil {
				t.Fatalf("A started %d times (wake error %v): it booted the copy kept under its old assignment, one row behind the bucket's %d", starts, wakeErr, countRows(t, bucket.path))
			}
			if h := lock.heldBy(); h != "" {
				t.Fatalf("A's refused wake left the lease held by %s", h)
			}
			if n := countRows(t, rtA.DBPath); n != 1 {
				t.Fatalf("A's kept copy has %d rows; the refusal must leave it as it was", n)
			}
			row, err := regA.Get(rtA.Host)
			if err != nil {
				t.Fatal(err)
			}
			if tc.gone {
				if row != nil {
					t.Fatalf("A's row is back: %+v", row)
				}
				return
			}
			// The next wake judges the current route: the copy kept under
			// assignA is set aside and the bucket's two rows restored.
			release, err = aSvc.beginRequest(context.Background(), *row)
			if err != nil {
				t.Fatalf("A's next wake: %v", err)
			}
			release()
			if n := countRows(t, rtA.DBPath); n != 2 {
				t.Fatalf("A's next wake runs %d rows, want the bucket's 2", n)
			}
			if got, _ := markerAt(t, rtA.DBPath); got != assignC {
				t.Fatalf("marker = %q, want %q", got, assignC)
			}
			assertOneSetAside(t, ebA, rtA.Host)
		})
	}
}

// RetireExcept fences a wake that has not yet taken its lease: once the
// lease comes, the wake gives it back and starts nothing, even when its
// row is still there (a retirement that is not a removal: the hibernate
// flag turned off).
func TestRetirementFencesAPendingWake(t *testing.T) {
	lock := &sharedLock{}
	bucket := &fleetBucket{path: filepath.Join(t.TempDir(), "replica.db")}
	swapRestoreReplica(t, func(_ context.Context, dbPath, _, _, _ string) (bool, error) {
		return bucket.restoreTo(t, dbPath), nil
	})
	eb := testExecBackend(t)
	rt := fleetRoute(eb, assignA, false)
	writeUsableDB(t, rt.DBPath)
	writeAssignedMarker(t, rt.DBPath, assignA)
	a, box, _ := fleetBox(t, "pi-1", lock, bucket, eb, rt)
	box.gate, box.entered = make(chan struct{}), make(chan struct{})
	woke := make(chan error, 1)
	goTracked(func() {
		release, err := a.beginRequest(context.Background(), rt)
		if err == nil {
			release()
		}
		woke <- err
	})
	<-box.entered
	a.RetireExcept(map[string]bool{})
	close(box.gate)
	var err error
	select {
	case err = <-woke:
	case <-time.After(10 * time.Second):
		t.Fatal("the wake never finished")
	}
	box.fakeBackend.mu.Lock()
	starts, restores := box.starts, box.restores
	box.fakeBackend.mu.Unlock()
	if err == nil || starts != 0 || restores != 0 {
		t.Fatalf("a wake retired while it waited for its lease: err %v, %d restores, %d starts; want a refusal before both", err, restores, starts)
	}
	if !errors.Is(err, ErrFenced) && !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the fence", err)
	}
	if h := lock.heldBy(); h != "" {
		t.Fatalf("the lease is still held by %s", h)
	}
}

// appendRow adds one row to a database writeUsableDB made.
func appendRow(t *testing.T, dbPath string) {
	t.Helper()
	// The monitor's snapshot at a start has the write lock for a moment.
	db, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("INSERT INTO t DEFAULT VALUES"); err != nil {
		t.Fatal(err)
	}
}

// assertOneSetAside checks there is exactly one complete set-aside entry.
func assertOneSetAside(t *testing.T, b *ExecBackend, host string) {
	t.Helper()
	names := supersededEntries(t, b, host)
	if len(names) != 1 {
		t.Fatalf("set-aside entries %q, want one", names)
	}
}

// The record under the lease (controller ruling after this wave's R1
// report, concern 1). A box's registry can lag the bucket: its reconcile
// has not yet read that the record moved. The row it holds then still
// names the old assignment, so the registry re-read under the lease sees
// nothing wrong. A labelled wake therefore also reads the instance record
// from the bucket, once, under the lease.

const (
	recAcct    = "bab"
	recApp     = "shop"
	recRegion  = "fleet/pi"
	recCreated = "2026-10-30T09:00:00Z"
)

// countingStore counts Gets of one key.
type countingStore struct {
	release.Store
	key  string
	gets atomic.Int64
}

func (c *countingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == c.key {
		c.gets.Add(1)
	}
	return c.Store.Get(ctx, key)
}

// deployStore is the deployment store with host's record labelled for box
// at assigned, its Get of the record counted.
func deployStore(t *testing.T, box, assigned string) *countingStore {
	t.Helper()
	ds := release.NewDirStore(t.TempDir())
	created, _ := time.Parse(time.RFC3339, recCreated)
	rec := provision.Record{Schema: 1, Host: ruleHost, Slug: "shop", App: recApp, Account: recAcct,
		Region: recRegion, Channel: "edge", CreatedAt: created, FleetBox: box, FleetBoxAt: assigned}
	if err := provision.CreateRecord(context.Background(), ds, rec); err != nil {
		t.Fatal(err)
	}
	return &countingStore{Store: ds, key: provision.RecordKey(recAcct, recApp, ruleHost)}
}

// moveRecord relabels the record from box from to box to at assigned, as
// the console's relabel does.
func moveRecord(t *testing.T, s release.Store, from, to, assigned string) {
	t.Helper()
	created, _ := time.Parse(time.RFC3339, recCreated)
	at, err := time.Parse(time.RFC3339Nano, assigned)
	if err != nil {
		t.Fatal(err)
	}
	if err := provision.SetRecordFleetBox(context.Background(), s, recAcct, recApp, ruleHost,
		provision.FleetBoxExpect{Region: recRegion, Label: from, CreatedAt: created}, to, at); err != nil {
		t.Fatal(err)
	}
}

// recordRoute is fleetRoute with the record's account, app and placement.
func recordRoute(b *ExecBackend, assigned string, moved bool) registry.Route {
	rt := fleetRoute(b, assigned, moved)
	rt.Account, rt.App, rt.Region = recAcct, recApp, recRegion
	return rt
}

// asFleetBox makes a box's Service read labelled records from store under
// the lease, as label.
func asFleetBox(a *Service, label string, store release.Store) {
	a.Fleet = FleetWakeChecked(label, store)
}

// The lagging reconcile: A served the instance under assignA. The record
// moved to B, and A's registry has not caught up, so its row still names
// assignA and its kept copy matches it. B wakes, restores, writes a second
// row and sleeps. A then wakes: it must read the record, refuse, give the
// lease back and boot nothing, and its sleep must write nothing to the
// bucket.
func TestLaggingReconcileDoesNotBootAStaleCopy(t *testing.T) {
	lock := &sharedLock{}
	bucket := &fleetBucket{path: filepath.Join(t.TempDir(), "replica.db")}
	swapRestoreReplica(t, func(_ context.Context, dbPath, _, _, _ string) (bool, error) {
		return bucket.restoreTo(t, dbPath), nil
	})
	store := deployStore(t, "pi-1", assignA)

	ebA := testExecBackend(t)
	rtA := recordRoute(ebA, assignA, false)
	writeUsableDB(t, rtA.DBPath)
	writeAssignedMarker(t, rtA.DBPath, assignA)
	bucket.upload(t, rtA.DBPath)
	aSvc, boxA, regA := fleetBox(t, "pi-1", lock, bucket, ebA, rtA)
	asFleetBox(aSvc, "pi-1", store)

	// The record moves to B; A's registry is not told.
	moveRecord(t, store, "pi-1", "pi-2", assignB)

	ebB := testExecBackend(t)
	rtB := recordRoute(ebB, assignB, true)
	bSvc, boxB, _ := fleetBox(t, "pi-2", lock, bucket, ebB, rtB)
	asFleetBox(bSvc, "pi-2", store)
	release, err := bSvc.beginRequest(context.Background(), rtB)
	if err != nil {
		t.Fatalf("B's wake: %v", err)
	}
	release()
	boxB.fakeBackend.mu.Lock()
	bStarts := boxB.starts
	boxB.fakeBackend.mu.Unlock()
	if bStarts != 1 {
		t.Fatalf("B started %d times, want 1", bStarts)
	}
	appendRow(t, rtB.DBPath)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	bSvc.Shutdown(ctx)
	if n := countRows(t, bucket.path); n != 2 {
		t.Fatalf("B's sleep left %d rows in the bucket, want 2", n)
	}
	uploads := bucket.uploadCount()

	// A wakes on its lagging row.
	if row, err := regA.Get(rtA.Host); err != nil || row == nil || row.Assigned != assignA {
		t.Fatalf("A's row = %+v, %v; the test needs it still under assignA", row, err)
	}
	release, err = aSvc.beginRequest(context.Background(), rtA)
	if err == nil {
		release()
	}
	boxA.fakeBackend.mu.Lock()
	starts := boxA.starts
	boxA.fakeBackend.mu.Unlock()
	if err == nil || starts != 0 {
		t.Fatalf("A started %d times (wake error %v) on a row its record no longer names", starts, err)
	}
	if h := lock.heldBy(); h != "" {
		t.Fatalf("A's refused wake left the lease held by %s", h)
	}
	aSvc.Shutdown(ctx)
	if got := bucket.uploadCount(); got != uploads {
		t.Fatalf("A's sleep wrote to the bucket (%d uploads, want %d)", got, uploads)
	}
	if n := countRows(t, bucket.path); n != 2 {
		t.Fatalf("the bucket has %d rows after A, want B's 2", n)
	}
	if n := countRows(t, rtA.DBPath); n != 1 {
		t.Fatalf("A's kept copy has %d rows; the refusal must leave it as it was", n)
	}
}

// The request budget: a wake of a current labelled route reads its record
// exactly once, as does an unlabelled fleet-placed route (the R1 fence); a
// box that is not a fleet box reads none.
func TestLabelledWakeReadsTheRecordOnce(t *testing.T) {
	for _, tc := range []struct {
		name      string
		assigned  string
		fleetBox  bool
		wantReads int64
	}{
		{"labelled", assignA, true, 1},
		{"unlabelled", "", true, 1},
		{"not a fleet box", assignA, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lock := &sharedLock{}
			bucket := &fleetBucket{path: filepath.Join(t.TempDir(), "replica.db")}
			swapRestoreReplica(t, func(_ context.Context, dbPath, _, _, _ string) (bool, error) {
				return bucket.restoreTo(t, dbPath), nil
			})
			box := "pi-1"
			if tc.assigned == "" {
				box = ""
			}
			store := deployStore(t, box, tc.assigned)
			eb := testExecBackend(t)
			rt := recordRoute(eb, tc.assigned, false)
			writeUsableDB(t, rt.DBPath)
			if tc.assigned != "" {
				writeAssignedMarker(t, rt.DBPath, tc.assigned)
			}
			a, fb, _ := fleetBox(t, "pi-1", lock, bucket, eb, rt)
			if tc.fleetBox {
				asFleetBox(a, "pi-1", store)
			}
			release, err := a.beginRequest(context.Background(), rt)
			if err != nil {
				t.Fatalf("wake: %v", err)
			}
			release()
			fb.fakeBackend.mu.Lock()
			starts := fb.starts
			fb.fakeBackend.mu.Unlock()
			if starts != 1 {
				t.Fatalf("starts = %d, want 1", starts)
			}
			if n := store.gets.Load(); n != tc.wantReads {
				t.Fatalf("the wake read the record %d times, want %d", n, tc.wantReads)
			}
		})
	}
}

// A labelled wake whose record cannot be read refuses, the lease given
// back: a fleet box whose deployment store did not open (FleetRecordFrom
// of nil), and one whose record is gone from the bucket.
func TestUnreadableRecordRefusesTheWake(t *testing.T) {
	for _, tc := range []struct {
		name  string
		store func(t *testing.T) release.Store
	}{
		{"no store", func(*testing.T) release.Store { return nil }},
		{"no record", func(t *testing.T) release.Store { return release.NewDirStore(t.TempDir()) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lock := &sharedLock{}
			bucket := &fleetBucket{path: filepath.Join(t.TempDir(), "replica.db")}
			swapRestoreReplica(t, func(_ context.Context, dbPath, _, _, _ string) (bool, error) {
				return bucket.restoreTo(t, dbPath), nil
			})
			eb := testExecBackend(t)
			rt := recordRoute(eb, assignA, false)
			writeUsableDB(t, rt.DBPath)
			writeAssignedMarker(t, rt.DBPath, assignA)
			a, fb, _ := fleetBox(t, "pi-1", lock, bucket, eb, rt)
			asFleetBox(a, "pi-1", tc.store(t))
			release, err := a.beginRequest(context.Background(), rt)
			if err == nil {
				release()
			}
			fb.fakeBackend.mu.Lock()
			starts := fb.starts
			fb.fakeBackend.mu.Unlock()
			if err == nil || starts != 0 {
				t.Fatalf("wake with an unreadable record: err %v, %d starts; want a refusal", err, starts)
			}
			if !errors.Is(err, errRecordUnreadUnderLease) {
				t.Fatalf("err = %v, want errRecordUnreadUnderLease", err)
			}
			if h := lock.heldBy(); h != "" {
				t.Fatalf("the lease is still held by %s", h)
			}
		})
	}
}

// Branch review R2 (Paul's ruling: refuse up front): a box that is on a
// fleet but whose fleet identity is invalid (CARLOS_FLEET=pi with an
// invalid CARLOS_FLEET_BOX, say) cannot check a labelled wake against its
// record, so it refuses every labelled wake under the lease, naming the
// identity error, and gives the lease back. Here A kept its labelled row
// and a copy whose marker matches it, and the record has moved to B: A
// must boot nothing. An unlabelled wake on the same box is fenced by the
// record instead (R1): it reads it once and refuses, since it names B.
func TestInvalidFleetIdentityRefusesLabelledWakes(t *testing.T) {
	identityErr := errors.New(`fleet box label "Bad_Box" is invalid`)
	for _, tc := range []struct {
		name     string
		assigned string
	}{
		{"labelled", assignA},
		{"unlabelled", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lock := &sharedLock{}
			bucket := &fleetBucket{path: filepath.Join(t.TempDir(), "replica.db")}
			swapRestoreReplica(t, func(_ context.Context, dbPath, _, _, _ string) (bool, error) {
				return bucket.restoreTo(t, dbPath), nil
			})
			store := deployStore(t, "pi-1", assignA)
			moveRecord(t, store, "pi-1", "pi-2", assignB)
			store.gets.Store(0) // the move's own read
			eb := testExecBackend(t)
			rt := recordRoute(eb, tc.assigned, false)
			writeUsableDB(t, rt.DBPath)
			if tc.assigned != "" {
				writeAssignedMarker(t, rt.DBPath, tc.assigned)
			}
			a, fb, _ := fleetBox(t, "pi-1", lock, bucket, eb, rt)
			a.Fleet = FleetWakeIdentityUnknown("pi", identityErr, FleetRecordFrom(store))
			release, err := a.beginRequest(context.Background(), rt)
			if err == nil {
				release()
			}
			fb.fakeBackend.mu.Lock()
			starts, acquires := fb.starts, fb.acquires
			fb.fakeBackend.mu.Unlock()
			if tc.assigned == "" {
				if !errors.Is(err, errRouteChangedUnderLease) || starts != 0 {
					t.Fatalf("an unlabelled wake on a box with an invalid identity: err %v, %d starts; want the R1 fence", err, starts)
				}
				if n := store.gets.Load(); n != 1 {
					t.Fatalf("the fence read the record %d times, want 1", n)
				}
				if h := lock.heldBy(); h != "" {
					t.Fatalf("the lease is still held by %s", h)
				}
				return
			}
			if err == nil || starts != 0 {
				t.Fatalf("a labelled wake on a box with an invalid identity: err %v, %d starts; want a refusal", err, starts)
			}
			if acquires != 1 {
				t.Fatalf("acquires = %d; the refusal comes under the lease", acquires)
			}
			if !errors.Is(err, errFleetIdentityUnknown) || !strings.Contains(err.Error(), identityErr.Error()) {
				t.Fatalf("err = %v; want errFleetIdentityUnknown naming the identity error", err)
			}
			if h := lock.heldBy(); h != "" {
				t.Fatalf("the lease is still held by %s", h)
			}
			if n := store.gets.Load(); n != 0 {
				t.Fatalf("the refusal read the record %d times; it cannot trust a label it does not know", n)
			}
			if n := countRows(t, rt.DBPath); n != 1 {
				t.Fatalf("the kept copy has %d rows; the refusal must leave it as it was", n)
			}
		})
	}
}

// Members read the identity refusal as the fence, like the other
// refusals under the lease.
func TestFleetIdentityRefusalReadsAsTheFence(t *testing.T) {
	err := fmt.Errorf("x: refusing to wake: %w: boom", errFleetIdentityUnknown)
	if got, want := memberSafeWakeReason(err), memberSafeWakeReason(ErrFenced); got != want {
		t.Fatalf("member reason %q, want the fence's %q", got, want)
	}
}

// R1, the stale unlabelled wake fence (fleet record labels spec §3). A
// fleet box whose row has not converged still holds it unlabelled, while
// the record already names a box (or carries copies). Its local copy is
// then not the newest data: under the lease, before any restore or start,
// the wake reads the record once and refuses, giving the lease back.

// unlabelledRig is box A on an unlabelled fleet-placed row. Its local copy
// holds one row; the bucket holds two, written by another box since.
type unlabelledRig struct {
	lock     *sharedLock
	bucket   *fleetBucket
	restores *atomic.Int64
	eb       *ExecBackend
	rt       registry.Route
	a        *Service
	box      *leasedBox
	reg      *registry.Registry
}

func newUnlabelledRig(t *testing.T) *unlabelledRig {
	t.Helper()
	r := &unlabelledRig{lock: &sharedLock{}, bucket: &fleetBucket{path: filepath.Join(t.TempDir(), "replica.db")}, restores: &atomic.Int64{}}
	swapRestoreReplica(t, func(_ context.Context, dbPath, _, _, _ string) (bool, error) {
		r.restores.Add(1)
		return r.bucket.restoreTo(t, dbPath), nil
	})
	newer := filepath.Join(t.TempDir(), "newer.db")
	writeUsableDB(t, newer)
	appendRow(t, newer)
	r.bucket.upload(t, newer)
	r.eb = testExecBackend(t)
	r.rt = recordRoute(r.eb, "", false)
	writeUsableDB(t, r.rt.DBPath)
	r.a, r.box, r.reg = fleetBox(t, "pi-1", r.lock, r.bucket, r.eb, r.rt)
	return r
}

func (r *unlabelledRig) wake(a *Service) error {
	release, err := a.beginRequest(context.Background(), r.rt)
	if err == nil {
		release()
	}
	return err
}

func (r *unlabelledRig) starts() int {
	r.box.fakeBackend.mu.Lock()
	defer r.box.fakeBackend.mu.Unlock()
	return r.box.starts
}

// assertRefused checks a refused wake: the error wraps every want, the
// lease is free, nothing was restored or started, and A's copy is as it
// was.
func (r *unlabelledRig) assertRefused(t *testing.T, err error, want ...error) {
	t.Helper()
	for _, w := range want {
		if !errors.Is(err, w) {
			t.Fatalf("wake err = %v, want it to wrap %v", err, w)
		}
	}
	if h := r.lock.heldBy(); h != "" {
		t.Fatalf("the refused wake left the lease held by %s", h)
	}
	if n := r.restores.Load(); n != 0 {
		t.Fatalf("the refused wake restored %d times", n)
	}
	if n := r.starts(); n != 0 {
		t.Fatalf("the refused wake started %d processes", n)
	}
	if n := countRows(t, r.rt.DBPath); n != 1 {
		t.Fatalf("A's copy has %d rows; the refusal must leave it at 1", n)
	}
}

// unlabelledStore is the deployment store with the host's record
// unlabelled, its read count reset after any setup reads.
func unlabelledStore(t *testing.T, labelTo string) *countingStore {
	t.Helper()
	store := deployStore(t, "", "")
	if labelTo != "" {
		moveRecord(t, store, "", labelTo, assignB)
	}
	store.gets.Store(0)
	return store
}

// staticRecord is a record reader answering rec and err, counting reads.
func staticRecord(reads *atomic.Int64, rec *provision.Record, err error) func(context.Context, registry.Route) (*provision.Record, error) {
	return func(context.Context, registry.Route) (*provision.Record, error) {
		reads.Add(1)
		return rec, err
	}
}

// unlabelledRecord is the record behind recordRoute, unlabelled.
func unlabelledRecord() provision.Record {
	created, _ := time.Parse(time.RFC3339, recCreated)
	return provision.Record{Schema: 1, Host: ruleHost, Slug: "shop", App: recApp, Account: recAcct,
		Region: recRegion, Channel: "edge", CreatedAt: created}
}

func TestUnlabelledStaleWakeRefusedWhenRecordNamesAnotherBox(t *testing.T) {
	r := newUnlabelledRig(t)
	store := unlabelledStore(t, "pi-2")
	asFleetBox(r.a, "pi-1", store)
	err := r.wake(r.a)
	r.assertRefused(t, err, errRouteChangedUnderLease)
	if !errors.Is(err, errUnlabelledRecordLabelled) {
		t.Fatalf("err = %v, want errUnlabelledRecordLabelled", err)
	}
	if n := store.gets.Load(); n != 1 {
		t.Fatalf("the wake read the record %d times, want 1", n)
	}
}

// Even a label naming this box refuses: the row has not converged, and
// must wake on the labelled path once it has.
func TestUnlabelledWakeRefusedWhenRecordLabelledToThisBox(t *testing.T) {
	r := newUnlabelledRig(t)
	store := unlabelledStore(t, "pi-1")
	asFleetBox(r.a, "pi-1", store)
	r.assertRefused(t, r.wake(r.a), errRouteChangedUnderLease, errUnlabelledRecordLabelled)
	if n := store.gets.Load(); n != 1 {
		t.Fatalf("the wake read the record %d times, want 1", n)
	}
}

func TestUnlabelledWakeRefusedWhenRecordHasAssignment(t *testing.T) {
	r := newUnlabelledRig(t)
	rec := unlabelledRecord()
	rec.ReplicaAssignment = &replicas.Assignment{Desired: 1, Revision: 1, Boxes: []string{"pi-1"}}
	var reads atomic.Int64
	r.a.Fleet = FleetWake{Mode: FleetWakeCheck, Fleet: "pi", Label: "pi-1", Record: staticRecord(&reads, &rec, nil)}
	r.assertRefused(t, r.wake(r.a), errRouteChangedUnderLease)
	if n := reads.Load(); n != 1 {
		t.Fatalf("the wake read the record %d times, want 1", n)
	}
}

func TestUnlabelledWakeRefusedWhenRecordUnreadable(t *testing.T) {
	retired := unlabelledRecord()
	retired.Retired = true
	for _, tc := range []struct {
		name string
		rec  *provision.Record
		err  error
	}{
		{"read error", nil, errors.New("bucket unavailable")},
		{"no record", nil, nil},
		{"retired", &retired, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newUnlabelledRig(t)
			var reads atomic.Int64
			r.a.Fleet = FleetWake{Mode: FleetWakeCheck, Fleet: "pi", Label: "pi-1", Record: staticRecord(&reads, tc.rec, tc.err)}
			r.assertRefused(t, r.wake(r.a), errRouteChangedUnderLease, errRecordUnreadUnderLease)
			if n := reads.Load(); n != 1 {
				t.Fatalf("the wake read the record %d times, want 1", n)
			}
		})
	}
	t.Run("no reader", func(t *testing.T) {
		r := newUnlabelledRig(t)
		r.a.Fleet = FleetWake{Mode: FleetWakeCheck, Fleet: "pi", Label: "pi-1"}
		r.assertRefused(t, r.wake(r.a), errRouteChangedUnderLease, errRecordUnreadUnderLease)
	})
}

// The label lands while A's wake waits for the lease: the record read
// under the lease sees it.
func TestUnlabelledWakeFencedWhenLabelledWhileWaitingForTheLease(t *testing.T) {
	r := newUnlabelledRig(t)
	store := unlabelledStore(t, "")
	asFleetBox(r.a, "pi-1", store)
	r.box.gate, r.box.entered = make(chan struct{}), make(chan struct{})
	woke := make(chan error, 1)
	goTracked(func() { woke <- r.wake(r.a) })
	select {
	case <-r.box.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("A's wake never reached its lease")
	}
	moveRecord(t, store, "", "pi-2", assignB)
	store.gets.Store(0) // the move's own read
	close(r.box.gate)
	var err error
	select {
	case err = <-woke:
	case <-time.After(10 * time.Second):
		t.Fatal("A's wake never finished")
	}
	r.assertRefused(t, err, errRouteChangedUnderLease, errUnlabelledRecordLabelled)
	if n := store.gets.Load(); n != 1 {
		t.Fatalf("the wake read the record %d times, want 1", n)
	}
}

// An agent restart forgets everything in memory: a fresh Service over A's
// registry, whose row still reads unlabelled (no reconcile has run since
// the label), is fenced by the record alone.
func TestFenceHoldsAfterAgentRestartBeforeReconcile(t *testing.T) {
	r := newUnlabelledRig(t)
	store := unlabelledStore(t, "")
	asFleetBox(r.a, "pi-1", store)
	if err := r.wake(r.a); err != nil {
		t.Fatalf("A's first wake: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r.a.Shutdown(ctx)
	if h := r.lock.heldBy(); h != "" {
		t.Fatalf("A's shutdown left the lease held by %s", h)
	}
	// Another box writes on, and the record is labelled to it.
	newer := filepath.Join(t.TempDir(), "newer.db")
	writeUsableDB(t, newer)
	appendRow(t, newer)
	r.bucket.upload(t, newer)
	moveRecord(t, store, "", "pi-2", assignB)

	restarted := newTrackedService(t, Config{Bucket: "test-bucket", Idle: time.Hour}, r.box, r.reg)
	restarted.Routes = r.reg
	asFleetBox(restarted, "pi-1", store)
	t.Cleanup(func() { restarted.Shutdown(context.Background()) })
	if row, err := r.reg.Get(r.rt.Host); err != nil || row == nil || row.Assigned != "" {
		t.Fatalf("A's row = %+v, %v; the test needs it still unlabelled", row, err)
	}
	r.box.fakeBackend.mu.Lock()
	r.box.starts = 0
	r.box.fakeBackend.mu.Unlock()
	r.restores.Store(0)
	store.gets.Store(0) // the first wake's and the move's reads
	r.assertRefused(t, r.wake(restarted), errRouteChangedUnderLease, errUnlabelledRecordLabelled)
	if n := store.gets.Load(); n != 1 {
		t.Fatalf("the restarted wake read the record %d times, want 1", n)
	}
}

// The request budget on the pass-through path: an unlabelled record wakes
// as today, after one read.
func TestUnlabelledWakeOnUnlabelledRecordWakesAsToday(t *testing.T) {
	r := newUnlabelledRig(t)
	store := unlabelledStore(t, "")
	asFleetBox(r.a, "pi-1", store)
	if err := r.wake(r.a); err != nil {
		t.Fatalf("wake: %v", err)
	}
	if n := r.starts(); n != 1 {
		t.Fatalf("starts = %d, want 1", n)
	}
	if n := store.gets.Load(); n != 1 {
		t.Fatalf("the wake read the record %d times, want 1", n)
	}
	if n := countRows(t, r.rt.DBPath); n != 1 {
		t.Fatalf("the warm copy has %d rows; today's wake keeps it", n)
	}
}

// A box not on a fleet, or a row not placed on one, reads nothing. The
// record names another box, so a read would have refused.
func TestUnlabelledWakeOffFleetReadsNothing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mode   FleetWakeMode
		region string
	}{
		{"box not on a fleet", FleetWakeNone, recRegion},
		{"row not on a fleet", FleetWakeCheck, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newUnlabelledRig(t)
			if tc.region != r.rt.Region {
				r.rt.Region = tc.region
				if err := r.reg.Upsert(r.rt); err != nil {
					t.Fatal(err)
				}
			}
			store := unlabelledStore(t, "pi-2")
			r.a.Fleet = FleetWake{Mode: tc.mode, Fleet: "pi", Label: "pi-1", Record: FleetRecordFrom(store)}
			if err := r.wake(r.a); err != nil {
				t.Fatalf("wake: %v", err)
			}
			if n := r.starts(); n != 1 {
				t.Fatalf("starts = %d, want 1", n)
			}
			if n := store.gets.Load(); n != 0 {
				t.Fatalf("the wake read the record %d times, want 0", n)
			}
		})
	}
}

// A box on a fleet whose identity is invalid fails closed: its unlabelled
// wakes are fenced by the record, as a checking box's are.
func TestUnlabelledWakeOnIdentityUnknownBoxIsFenced(t *testing.T) {
	r := newUnlabelledRig(t)
	store := unlabelledStore(t, "pi-2")
	r.a.Fleet = FleetWakeIdentityUnknown("pi", errors.New(`fleet box label "Bad_Box" is invalid`), FleetRecordFrom(store))
	r.assertRefused(t, r.wake(r.a), errRouteChangedUnderLease)
	if n := store.gets.Load(); n != 1 {
		t.Fatalf("the wake read the record %d times, want 1", n)
	}
}

// The stateless final exec gate (statelessFinalRecord) goes through the
// same fence: an unlabelled stateless row on a fleet whose record names a
// box starts nothing; an unlabelled record starts, after one read.
func TestStatelessUnlabelledWakeFenced(t *testing.T) {
	for _, labelled := range []bool{true, false} {
		t.Run(fmt.Sprint(labelled), func(t *testing.T) {
			r := newWakeRelRig(t)
			store := wireStatelessRig(r)
			r.rt.CreatedAt = 1
			r.rt.Region = "fleet/pi"
			r.routes.set(r.rt)
			var reads atomic.Int64
			r.a.Fleet = FleetWake{Mode: FleetWakeCheck, Fleet: "pi", Label: "box-a", Record: func(context.Context, registry.Route) (*provision.Record, error) {
				reads.Add(1)
				rec := &provision.Record{Account: r.rt.Account, App: r.rt.App, Host: r.rt.Host, CreatedAt: time.Unix(1, 0), Runtime: r.rt.Runtime, Channel: r.rt.Channel, Environment: r.rt.Environment, Region: r.rt.Region, ReplicaDeploy: store.snapshot()}
				if labelled {
					rec.FleetBox, rec.FleetBoxAt = "box-b", assignB
				}
				return rec, nil
			}}
			done := r.wake(r.a)
			unit := r.nextUnit(t)
			unit.done("exited", "0", "success")
			err := waitErr(t, done)
			if n := reads.Load(); n != 1 {
				t.Fatalf("record reads = %d, want 1", n)
			}
			if !labelled {
				if err != nil || len(r.b.started()) != 1 {
					t.Fatalf("unlabelled record: err %v, starts %v; want it to start", err, r.b.started())
				}
				return
			}
			if !errors.Is(err, errRouteChangedUnderLease) || len(r.b.started()) != 0 {
				t.Fatalf("labelled record: err %v, starts %v; want the fence", err, r.b.started())
			}
		})
	}
}

// A standalone sidecar's row (Kind sidecar) has no instance record: its
// record is sidecars/<name>.json, and a fleet placement is a valid sidecar
// region. The R1 fence must not read an instance record for it, so a
// fleet-placed sidecar's wake on a checking box reads nothing and starts.
// The reader answers "no record", which the fence would refuse (M1 review
// Fable P1-1).
func TestUnlabelledFenceSkipsFleetSidecarWorkerWake(t *testing.T) {
	a, b, _, _ := testActivator(t, time.Hour)
	rt := testWorkerRoute("bot.x.internal")
	rt.Region, rt.Provisioned, rt.App, rt.Account = recRegion, true, recApp, recAcct
	var reads atomic.Int64
	a.Fleet = FleetWake{Mode: FleetWakeCheck, Fleet: "pi", Label: "pi-1", Record: staticRecord(&reads, nil, nil)}
	if err := a.WakeWorker(rt); err != nil {
		t.Fatalf("WakeWorker: %v", err)
	}
	if n := b.workerStarts(); n != 1 {
		t.Fatalf("worker starts = %d, want 1", n)
	}
	if n := reads.Load(); n != 0 {
		t.Fatalf("the sidecar wake read an instance record %d times, want 0", n)
	}
}

// The stateless final exec gate (statelessFinalRecord) for a stateless
// fleet-placed sidecar: no instance record read, and the start goes on.
func TestUnlabelledFenceSkipsStatelessFleetSidecar(t *testing.T) {
	rt := registry.Route{Host: "jobs.example.com", Kind: "sidecar", Account: recAcct, App: recApp, Channel: "edge",
		Region: recRegion, Stateless: true, Provisioned: true, Hibernate: true, CreatedAt: 1, Args: `["sidecar","run"]`, Status: "ready"}
	facts, err := RecordFactsOf(provision.Record{Account: rt.Account, App: rt.App, Host: rt.Host, CreatedAt: time.Unix(1, 0)})
	if err != nil {
		t.Fatal(err)
	}
	target := replicas.Build{Version: "v1", Digest: "canonical"}
	facts.ReplicaDeploy = &replicas.Deploy{ID: "deploy-v1", Incarnation: facts.Identity.Incarnation, Target: target, LastGood: target, Phase: "done", Revision: 4}
	var reads atomic.Int64
	a := &Service{Routes: startupRoutes{rt.Host: rt}, Fleet: FleetWake{Mode: FleetWakeCheck, Fleet: "pi", Label: "pi-1", Record: staticRecord(&reads, nil, nil)}}
	a.cfg.Record = func(context.Context, registry.Route) (RecordFacts, error) { return facts, nil }
	ctx := WithReplicaReleaseObservation(context.Background(), facts, target, true)
	ctx = context.WithValue(ctx, statelessRecordKey{}, rt)
	ctx = context.WithValue(ctx, statelessPreparedKey{}, &statelessPreparation{route: rt, id: release.StagedIdentity{Version: "v1"}, digest: "canonical", deployID: "deploy-v1"})
	ctx = a.withStatelessFinalCheck(ctx, rt)
	if err := runExecGate(ctx); err != nil {
		t.Fatalf("the stateless sidecar's final gate refused: %v", err)
	}
	if n := reads.Load(); n != 0 {
		t.Fatalf("the stateless sidecar read an instance record %d times, want 0", n)
	}
}

// workerErrBackend is the stateless wake backend whose worker launches
// keep their last error: the refusal reason.
type workerErrBackend struct {
	*statelessWakeBackend
	mu      sync.Mutex
	lastErr error
}

func (b *workerErrBackend) LaunchRootfsWorker(ctx context.Context, rt registry.Route, name string, g Gen, p Proc) (Proc, error) {
	proc, err := b.statelessWakeBackend.LaunchRootfsWorker(ctx, rt, name, g, p)
	b.mu.Lock()
	b.lastErr = err
	b.mu.Unlock()
	return proc, err
}

func (b *workerErrBackend) err() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.lastErr
}

// unlabelledWorkerRig is a stateless unlabelled fleet row, awake, with one
// declared worker ("jobs") not yet started. labelled switches its record
// to name box b; reads counts record reads after the wake, each stamped
// with the rig's clock.
type unlabelledWorkerRig struct {
	*wakeRelRig
	workers  *fakeWorkerBackend
	backend  *workerErrBackend
	labelled atomic.Bool
	mu       sync.Mutex
	readAt   []time.Time
}

func newUnlabelledWorkerRig(t *testing.T) *unlabelledWorkerRig {
	t.Helper()
	r := &unlabelledWorkerRig{wakeRelRig: newWakeRelRig(t)}
	store := wireStatelessRig(r.wakeRelRig)
	r.rt.CreatedAt = 1
	r.rt.Region = "fleet/pi"
	r.rt.Stateless = true
	r.routes.set(r.rt)
	r.workers = &fakeWorkerBackend{killBackend: &killBackend{fakeBackend: r.b.fakeBackend}}
	r.backend = &workerErrBackend{statelessWakeBackend: &statelessWakeBackend{r.b, r.workers}}
	r.a.backend = r.backend
	r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}, "jobs": {Command: []string{"jobs"}}}
	r.a.Fleet = FleetWake{Mode: FleetWakeCheck, Fleet: "pi", Label: "a", Record: func(context.Context, registry.Route) (*provision.Record, error) {
		r.mu.Lock()
		r.readAt = append(r.readAt, r.clk.now())
		r.mu.Unlock()
		rec := &provision.Record{Account: r.rt.Account, App: r.rt.App, Host: r.rt.Host, CreatedAt: time.Unix(1, 0), Runtime: r.rt.Runtime, Channel: r.rt.Channel, Environment: r.rt.Environment, Region: r.rt.Region, ReplicaDeploy: store.snapshot()}
		if r.labelled.Load() {
			rec.FleetBox, rec.FleetBoxAt = "b", assignB
		}
		return rec, nil
	}}
	if err := waitErr(t, r.wake(r.a)); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.readAt = nil
	r.mu.Unlock()
	return r
}

func (r *unlabelledWorkerRig) reads() []time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.readAt)
}

// startDone is the jobs worker's current start channel (nil: none yet),
// read under a.mu.
func (r *unlabelledWorkerRig) startDone(t *testing.T) chan struct{} {
	t.Helper()
	r.a.mu.Lock()
	defer r.a.mu.Unlock()
	e := r.a.entries[r.rt.Host]
	if e == nil || e.rootfsWorkers["jobs"] == nil {
		t.Fatal("the entry has no jobs worker")
	}
	return e.rootfsWorkers["jobs"].startDone
}

// tick runs one resident tick and, when it dispatched a worker start,
// waits for that start to finish, so its outcome is settled before the
// caller looks. A dispatch makes a new startDone channel
// (restartRootfsWorkerLocked), so the channel is compared before and
// after the tick; the new one is always waited on, closed already or not.
// wk.starting is never read: a start can finish before the tick returns.
// It reports whether a start was dispatched.
func (r *unlabelledWorkerRig) tick(t *testing.T) bool {
	t.Helper()
	before := r.startDone(t)
	r.a.rootfsTick()
	done := r.startDone(t)
	if done == nil || done == before {
		return false
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the worker start never finished")
	}
	return true
}

// A declared worker's start (runWorkerStart's gate) on an unlabelled
// stateless fleet row reads the record through the same fence: labelled
// since the wake, the worker is refused by the fence, after one read, and
// that refusal is no crash.
func TestWorkerUnlabelledWakeFenced(t *testing.T) {
	for _, labelled := range []bool{true, false} {
		t.Run(fmt.Sprint(labelled), func(t *testing.T) {
			r := newUnlabelledWorkerRig(t)
			r.labelled.Store(labelled)
			if !r.tick(t) {
				t.Fatal("the tick began no worker start")
			}
			if n := len(r.reads()); n != 1 {
				t.Fatalf("the worker start read the record %d times, want 1", n)
			}
			if !labelled {
				if err := r.backend.err(); err != nil || r.workers.alive() != 1 {
					t.Fatalf("unlabelled record: err %v, %d alive; want the worker started", err, r.workers.alive())
				}
				return
			}
			err := r.backend.err()
			if !errors.Is(err, errRouteChangedUnderLease) || !errors.Is(err, errUnlabelledRecordLabelled) {
				t.Fatalf("refusal = %v, want the R1 fence", err)
			}
			if r.workers.alive() != 0 || len(r.workers.stampsOf("start jobs gen1")) != 0 {
				t.Fatal("a worker started on a row whose record names another box")
			}
			r.a.mu.Lock()
			wk := r.a.entries[r.rt.Host].rootfsWorkers["jobs"]
			restarts, crashLoop, backoff, pacing := wk.restarts, wk.crashLoop, wk.backoff, wk.fenceBackoff
			r.a.mu.Unlock()
			if restarts != 0 || crashLoop || backoff != 0 || pacing != sidecarRestartBase {
				t.Fatalf("restarts %d, crash loop %v, backoff %s, fence pacing %s; want no crash noted, no crash backoff and the base fence pacing", restarts, crashLoop, backoff, pacing)
			}
		})
	}
}

// The request budget of a fenced worker: each start reads the record
// once, and a refused one backs off like a crash (2 s doubling to 60 s)
// without counting one, so ticks every second read on that curve, not
// every 2 s. The test clock drives every tick.
func TestWorkerUnlabelledFenceBacksOff(t *testing.T) {
	r := newUnlabelledWorkerRig(t)
	r.labelled.Store(true)
	start := r.clk.now()
	var dispatched []time.Duration
	for range 200 {
		if r.tick(t) {
			dispatched = append(dispatched, r.clk.now().Sub(start))
		}
		r.clk.advance(time.Second)
	}
	var got []time.Duration
	for _, at := range r.reads() {
		got = append(got, at.Sub(start))
	}
	var want []time.Duration
	for at, wait := time.Duration(0), sidecarRestartBase; at < 200*time.Second; at += wait {
		want = append(want, at)
		if at > 0 {
			wait = min(wait*2, sidecarRestartMax)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("record reads at %v, want %v", got, want)
	}
	if !slices.Equal(dispatched, want) {
		t.Fatalf("worker starts dispatched at %v, want one per read at %v", dispatched, want)
	}
	r.a.mu.Lock()
	wk := r.a.entries[r.rt.Host].rootfsWorkers["jobs"]
	restarts, crashLoop, backoff, pacing := wk.restarts, wk.crashLoop, wk.backoff, wk.fenceBackoff
	r.a.mu.Unlock()
	if restarts != 0 || crashLoop || backoff != 0 || pacing != sidecarRestartMax {
		t.Fatalf("restarts %d, crash loop %v, backoff %s, fence pacing %s; want no crash, no crash backoff and the fence pacing at its cap", restarts, crashLoop, backoff, pacing)
	}
	if r.workers.alive() != 0 {
		t.Fatal("a fenced worker started")
	}
}

// M1 review Astra P2-3: the fence's pacing is not crash history. A
// worker refused by the fence long enough for its pacing to reach the cap,
// then let through and installed, that crashes once is a first crash: the
// crash backoff starts at sidecarRestartBase, one restart is counted, and
// there is no crash loop and no RFS-3-C10.
func TestFencePacingIsNoCrashHistory(t *testing.T) {
	r := newUnlabelledWorkerRig(t)
	r.labelled.Store(true)
	for range 200 {
		r.tick(t)
		r.clk.advance(time.Second)
	}
	r.a.mu.Lock()
	wk := r.a.entries[r.rt.Host].rootfsWorkers["jobs"]
	fencePacing := wk.fenceBackoff
	r.a.mu.Unlock()
	if fencePacing != sidecarRestartMax {
		t.Fatalf("the fence's pacing is %s after 200 s of refusals; the witness needs it at its cap", fencePacing)
	}
	r.labelled.Store(false)
	// The next start, at most the capped pacing away, installs.
	for waited := time.Duration(0); r.workers.alive() == 0; waited += time.Second {
		if waited > sidecarRestartMax {
			t.Fatalf("no worker installed within %s of the record clearing", sidecarRestartMax)
		}
		r.clk.advance(time.Second)
		r.tick(t)
	}
	r.a.mu.Lock()
	wk = r.a.entries[r.rt.Host].rootfsWorkers["jobs"]
	fencePacing = wk.fenceBackoff
	r.a.mu.Unlock()
	if fencePacing != 0 {
		t.Fatalf("installation left the fence's pacing at %s", fencePacing)
	}

	r.workers.lastWorker(t, "jobs").exit("1", "exited")
	r.tick(t) // the crash is noted
	r.a.mu.Lock()
	wk = r.a.entries[r.rt.Host].rootfsWorkers["jobs"]
	restarts, crashLoop, backoff := wk.restarts, wk.crashLoop, wk.backoff
	r.a.mu.Unlock()
	if restarts != 1 || crashLoop || backoff != sidecarRestartBase {
		t.Fatalf("after one crash: restarts %d, crash loop %v, backoff %s; want 1, false and %s", restarts, crashLoop, backoff, sidecarRestartBase)
	}
	loop := fmt.Sprintf(rolloutwords.EventWorkerCrashLoop, "jobs")
	var loops, exits int
	for _, m := range r.sink.msgs() {
		switch {
		case m == loop:
			loops++
		case strings.HasPrefix(m, "worker jobs exited") && strings.HasSuffix(m, "starting it again in 2s"):
			exits++ // RFS-3-C09 or C35, at the first crash's delay
		}
	}
	if loops != 0 || exits != 1 {
		t.Fatalf("events %q: RFS-3-C10 %d times and the first crash's RFS-3-C09 %d times; want 0 and 1", r.sink.msgs(), loops, exits)
	}
}

// R2 (fleet record labels): a fleet stop's final checkpoint must succeed
// before its lease is released. checkpointRig is one box serving host
// through the production wake and stop: a real Service over a real
// ExecBackend, its lease and litestream replication against the lock
// fixture, and a child that is the test binary's fake app. The database
// holds one row before the wake.
type checkpointRig struct {
	fx     *locktest.LockFixture
	b      *ExecBackend
	a      *Service
	rt     registry.Route
	prefix string
	log    *syncBuffer
	// kept receives the host each time a stop is kept pending over an
	// unproven checkpoint (Service.checkpointKept).
	kept chan string
}

func newCheckpointRig(t *testing.T, region string) *checkpointRig {
	t.Helper()
	requireUnixSockets(t)
	// A final sync that fails is tried once, not retried for litestream's
	// default 30 seconds.
	t.Cleanup(lease.SetShutdownSyncTimeoutForTest(0))
	fx := locktest.NewLockFixture(t)
	b := testExecBackend(t)
	b.Cfg.Bucket = fx.Bucket
	stageServingLive(t, b, ruleHost)
	rt := registry.Route{Host: ruleHost, Kind: "instance", Hibernate: true, Socket: tmpSock(t),
		DBPath: filepath.Join(b.DataDir, ruleHost+".db"), Region: region}
	writeUsableDB(t, rt.DBPath)
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	r := &checkpointRig{fx: fx, b: b, rt: rt, prefix: b.Cfg.hibernatePrefix(rt.Host), log: captureLog(t), kept: make(chan string, 8)}
	r.a = newTrackedService(t, Config{Bucket: fx.Bucket, Idle: time.Hour}, b, reg)
	r.a.checkpointKept = func(host string) { r.kept <- host }
	// Whatever a test leaves running stops before the fixture closes,
	// unless the test shut the agent down itself.
	t.Cleanup(func() {
		r.a.mu.Lock()
		down := r.a.shuttingDown
		r.a.mu.Unlock()
		if down {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		r.a.Shutdown(ctx)
	})
	return r
}

// wake wakes the host and returns its awake entry.
func (r *checkpointRig) wake(t *testing.T) *actEntry {
	t.Helper()
	release, err := r.a.beginRequest(context.Background(), r.rt)
	if err != nil {
		t.Fatalf("wake: %v\n%s", err, r.log.String())
	}
	release()
	r.a.mu.Lock()
	defer r.a.mu.Unlock()
	e := r.a.entries[r.rt.Host]
	if e == nil || e.state != actAwake || e.rep == nil {
		t.Fatalf("after the wake the entry is %+v", e)
	}
	return e
}

// stop begins e's idle stop and returns the channel that closes once the
// stop has finished.
func (r *checkpointRig) stop(e *actEntry) chan struct{} {
	r.a.mu.Lock()
	defer r.a.mu.Unlock()
	r.a.beginStopLocked(e, StopIdle)
	return e.stopped
}

// restoredRows restores the bucket's replica as another box would and
// counts its rows.
func (r *checkpointRig) restoredRows(t *testing.T) int {
	t.Helper()
	path := filepath.Join(t.TempDir(), "box-b.db")
	ok, err := lease.Restore(context.Background(), path, r.fx.Bucket, r.prefix, "")
	if err != nil || !ok {
		t.Fatalf("restore on box B: %v (restored %v)", err, ok)
	}
	return countRows(t, path)
}

const c44Line = "final checkpoint for shop.example.com failed. keeping its lease until the checkpoint succeeds"

func TestFleetStopWithFailedCheckpointStaysPending(t *testing.T) {
	r := newCheckpointRig(t, registry.PlacementTarget("pi"))
	e := r.wake(t)
	heal := r.fx.FailReplicaPuts(r.prefix)
	appendRow(t, r.rt.DBPath) // the write the final checkpoint must carry
	stopped := r.stop(e)
	select {
	case host := <-r.kept:
		if host != r.rt.Host {
			t.Fatalf("kept pending: %s", host)
		}
	case <-stopped:
		t.Fatal("the stop finished over a failed final checkpoint")
	case <-time.After(30 * time.Second):
		t.Fatal("the stop neither finished nor was kept pending")
	}
	r.a.mu.Lock()
	cur, pending, p, rep := r.a.entries[r.rt.Host], e.pendingStop, e.proc, e.rep
	r.a.mu.Unlock()
	if !p.Exited() {
		t.Fatal("the process is still running")
	}
	if cur != e || !pending {
		t.Fatalf("the entry is not pending (current %v, pending %v)", cur == e, pending)
	}
	if r.fx.LockBody(r.prefix) == nil {
		t.Fatal("the lease was released over an unproven checkpoint")
	}
	if err := rep.Err(); err != nil {
		t.Fatalf("the lease is no longer held: %v", err)
	}
	if !strings.Contains(r.log.String(), c44Line) {
		t.Fatalf("no C44 line in the log:\n%s", r.log.String())
	}

	// Healed, the sweep finishes the stop: the checkpoint is proven, then
	// the lease released, and another box restores the write.
	heal()
	r.a.sweepOnce()
	select {
	case <-stopped:
	case <-time.After(30 * time.Second):
		t.Fatal("the sweep did not finish the pending stop once the bucket healed")
	}
	if body := r.fx.LockBody(r.prefix); body != nil {
		t.Fatalf("the lease is still held after a proven checkpoint: %s", body)
	}
	if n := r.restoredRows(t); n != 2 {
		t.Fatalf("box B restored %d rows, want 2: the write after the wake is lost", n)
	}
}

// removeDB removes the rig's database and its -wal and -shm files: an app
// that has never created its database.
func (r *checkpointRig) removeDB(t *testing.T) {
	t.Helper()
	for _, p := range []string{r.rt.DBPath, r.rt.DBPath + "-wal", r.rt.DBPath + "-shm"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
}

// M1 review Astra P1-2: a fleet binary that never opens its database (the
// fake app serves without touching it, and its prefix holds nothing) has
// nothing to checkpoint. Its stop finishes and releases the lease, as a
// proven-empty checkpoint, rather than staying pending forever with the
// lease renewing; and it wakes again.
func TestFleetStopOfANeverCreatedDatabaseFinishes(t *testing.T) {
	r := newCheckpointRig(t, registry.PlacementTarget("pi"))
	r.removeDB(t)
	for round := range 2 {
		// The fake app cannot bind over the socket file its killed
		// predecessor left (a real app unlinks it first).
		if err := os.Remove(r.rt.Socket); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		e := r.wake(t)
		stopped := r.stop(e)
		select {
		case <-stopped:
		case <-r.kept:
			t.Fatalf("round %d: the stop was kept pending over a database that was never created:\n%s", round, r.log.String())
		case <-time.After(30 * time.Second):
			t.Fatalf("round %d: the stop never finished:\n%s", round, r.log.String())
		}
		if body := r.fx.LockBody(r.prefix); body != nil {
			t.Fatalf("round %d: the lease is still held after the stop: %s", round, body)
		}
		r.a.mu.Lock()
		outcome := e.stopOutcome
		r.a.mu.Unlock()
		if outcome == nil || !outcome.replicaClosed {
			t.Fatalf("round %d: the stop finished unclean (%+v)", round, outcome)
		}
		if _, err := os.Stat(r.rt.DBPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("round %d: the database exists (%v); the witness needs it never created", round, err)
		}
	}
	if strings.Contains(r.log.String(), c44Line) {
		t.Fatalf("a stop logged C44:\n%s", r.log.String())
	}
}

// The proven-empty release needs the database to be missing: one that
// exists but has never reached the bucket (every replica PUT refused since
// before the wake) stays pending, the lease held and renewing.
func TestFleetStopOfAnUnsyncedDatabaseStaysPending(t *testing.T) {
	r := newCheckpointRig(t, registry.PlacementTarget("pi"))
	// The bucket refuses writes once the wake is up: a wake whose first
	// image cannot be uploaded does not serve at all (replicate before
	// start, #1290). The row written after it is what the bucket never
	// receives.
	e := r.wake(t)
	t.Cleanup(r.fx.FailReplicaPuts(r.prefix))
	appendRow(t, r.rt.DBPath)
	stopped := r.stop(e)
	select {
	case <-r.kept:
	case <-stopped:
		t.Fatal("the stop finished over a database the bucket never received")
	case <-time.After(30 * time.Second):
		t.Fatal("the stop neither finished nor was kept pending")
	}
	if r.fx.LockBody(r.prefix) == nil {
		t.Fatal("the lease was released over an unproven checkpoint")
	}
	if err := e.rep.Err(); err != nil {
		t.Fatalf("the lease is no longer held: %v", err)
	}
}

// A platform-region row's stop is unchanged: its final sync failing still
// releases the lease, as Close always has.
func TestPlatformRegionStopUnchanged(t *testing.T) {
	r := newCheckpointRig(t, "")
	e := r.wake(t)
	t.Cleanup(r.fx.FailReplicaPuts(r.prefix))
	appendRow(t, r.rt.DBPath)
	stopped := r.stop(e)
	select {
	case <-stopped:
	case <-r.kept:
		t.Fatal("a platform-region stop was kept pending")
	case <-time.After(30 * time.Second):
		t.Fatalf("the stop never finished:\n%s", r.log.String())
	}
	if body := r.fx.LockBody(r.prefix); body != nil {
		t.Fatalf("a platform-region stop kept its lease: %s", body)
	}
	logged := r.log.String()
	if !strings.Contains(logged, "activator: final checkpoint "+r.rt.Host+":") {
		t.Fatalf("the final sync did not fail, so this proves nothing:\n%s", logged)
	}
	if strings.Contains(logged, c44Line) {
		t.Fatalf("a platform-region stop logged C44:\n%s", logged)
	}
}

// R2 review fix: a failed renewal latches the lease lost, but the lock
// may still be ours and unexpired. A fleet stop whose final checkpoint
// fails over such a lease must not release it: the replicator is
// abandoned, lock.json is left to its TTL, an ERROR names the host, and
// the stop finishes unclean rather than staying pending forever.
func TestFleetStopWithLostLeaseFinishesUncleanWithoutRelease(t *testing.T) {
	r := newCheckpointRig(t, registry.PlacementTarget("pi"))
	e := r.wake(t)
	t.Cleanup(r.fx.FailReplicaPuts(r.prefix))
	appendRow(t, r.rt.DBPath)
	rep, ok := e.rep.(*lease.Replicator)
	if !ok {
		t.Fatalf("the entry's replica is %T", e.rep)
	}
	lockKey := r.prefix + "/lock.json"
	// The bucket fault reaches the lock too: its next PUT or DELETE fails.
	r.fx.FailNextMatching("PUT", 403, func(k string, _ []byte) bool { return k == lockKey })
	lease.LoseLeaseForTest(rep, errors.New("renewal: AccessDenied"))
	lock := r.fx.LockBody(r.prefix)
	before := len(r.fx.Requests())

	stopped := r.stop(e)
	select {
	case <-stopped:
	case <-r.kept:
		t.Fatal("a stop over a lost lease was kept pending: it would wait forever")
	case <-time.After(30 * time.Second):
		t.Fatalf("the stop never finished:\n%s", r.log.String())
	}
	if got := r.fx.LockBody(r.prefix); string(got) != string(lock) {
		t.Fatalf("lock.json changed to %s; an abandoned lease is left as it was", got)
	}
	for _, req := range r.fx.Requests()[before:] {
		if req == "DELETE "+lockKey {
			t.Fatal("the stop released the lock over an unproven checkpoint")
		}
	}
	r.a.mu.Lock()
	outcome := e.stopOutcome
	r.a.mu.Unlock()
	if outcome == nil || outcome.replicaClosed {
		t.Fatalf("the stop finished clean (%+v); want replicaClosed false", outcome)
	}
	logged := r.log.String()
	if !strings.Contains(logged, "activator: ERROR: "+r.rt.Host+": its final checkpoint failed. its lease stays held until it expires") {
		t.Fatalf("no ERROR naming %s:\n%s", r.rt.Host, logged)
	}
	if strings.Contains(logged, c44Line) {
		t.Fatalf("C44 promised to keep a lease that was given up:\n%s", logged)
	}
}

// c45Text is the body of C45, the ERROR an abandoned fleet checkpoint
// logs, whatever its prefix.
const c45Text = "its final checkpoint failed. its lease stays held until it expires"

// holdCheckpointReturn holds the next fleet checkpoint's handling once its
// CloseProven has returned (Service.checkpointReturned): returned receives
// CloseProven's answer, and the handling goes on once release is called.
// Later checkpoints are not held.
func (r *checkpointRig) holdCheckpointReturn(t *testing.T) (returned chan error, release func()) {
	t.Helper()
	returned, gate := make(chan error, 1), make(chan struct{})
	var once, closeOnce sync.Once
	release = func() { closeOnce.Do(func() { close(gate) }) }
	t.Cleanup(release)
	r.a.mu.Lock()
	r.a.checkpointReturned = func(_ string, err error) {
		held := false
		once.Do(func() { held = true })
		if held {
			returned <- err
			<-gate
		}
	}
	r.a.mu.Unlock()
	return returned, release
}

// shutdownSpent runs Shutdown with its budget already over and waits for
// it to return.
func (r *checkpointRig) shutdownSpent(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	goTracked(func() {
		r.a.Shutdown(ctx)
		close(done)
	})
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("Shutdown did not return once its budget was over")
	}
}

// signalRep is a fleet replica whose Close and CloseProven send their
// answers on closed once they have returned.
type signalRep struct {
	*lease.Replicator
	closed chan error
}

func (s signalRep) Close(ctx context.Context) error {
	err := s.Replicator.Close(ctx)
	s.closed <- err
	return err
}

func (s signalRep) CloseProven(ctx context.Context) error {
	err := s.Replicator.CloseProven(ctx)
	s.closed <- err
	return err
}

// closedWith waits for rep's next close and returns its answer.
func closedWith(t *testing.T, closed chan error, what string) error {
	t.Helper()
	select {
	case err := <-closed:
		return err
	case <-time.After(30 * time.Second):
		t.Fatalf("%s: the replica was never closed", what)
	}
	return nil
}

// retainedCheckpoint is the rig's host retained as a failed wake whose
// generation is proven stopped (an exited process) and whose replica, a
// real one, holds a write the bucket refuses. heal lifts the refusal.
func (r *checkpointRig) retainedCheckpoint(t *testing.T) (rep signalRep, heal func()) {
	t.Helper()
	ctx := context.Background()
	l, err := r.b.Acquire(ctx, r.rt)
	if err != nil {
		t.Fatal(err)
	}
	got, err := retainDatabase(ctx, r.rt, l)
	if err != nil {
		t.Fatal(err)
	}
	rep = signalRep{Replicator: got.(*lease.Replicator), closed: make(chan error, 8)}
	heal = r.fx.FailReplicaPuts(r.prefix)
	t.Cleanup(heal)
	appendRow(t, r.rt.DBPath)
	r.a.retainUnprovenWake(&unprovenWake{rt: r.rt, proc: goneProc{}, lease: l, rep: rep})
	return rep, heal
}

// assertCheckpointKept checks a failed wake kept over its unproven
// checkpoint: retained, the lease held and renewing.
func (r *checkpointRig) assertCheckpointKept(t *testing.T, rep signalRep) {
	t.Helper()
	select {
	case <-r.kept:
	case <-time.After(30 * time.Second):
		t.Fatalf("the failed wake was not kept over its unproven checkpoint:\n%s", r.log.String())
	}
	if r.fx.LockBody(r.prefix) == nil {
		t.Fatal("the failed wake's lease was released over an unproven checkpoint")
	}
	if err := rep.Err(); err != nil {
		t.Fatalf("the failed wake's lease is no longer held: %v", err)
	}
	r.a.mu.Lock()
	u := r.a.unprovenWakes[r.rt.Host]
	r.a.mu.Unlock()
	if u == nil {
		t.Fatal("the failed wake is not retained: a new wake could start over the unproven checkpoint")
	}
}

// assertHealedRelease heals the bucket, runs the reaper and checks it
// proves the checkpoint, then releases: another box restores the write.
func (r *checkpointRig) assertHealedRelease(t *testing.T, rep signalRep, heal func()) {
	t.Helper()
	heal()
	r.a.sweepOnce()
	if err := closedWith(t, rep.closed, "healed"); err != nil {
		t.Fatalf("the reaper's checkpoint once healed: %v", err)
	}
	if body := r.fx.LockBody(r.prefix); body != nil {
		t.Fatalf("the lease is still held after a proven checkpoint: %s", body)
	}
	if n := r.restoredRows(t); n != 2 {
		t.Fatalf("box B restored %d rows, want 2: the failed wake's write is lost", n)
	}
}

// M1 review Fable P2-1: a fleet wake that began replicating and then
// failed (here after its replica started, the app's boot write on disk)
// is torn down by cleanupFailedWake. Its release must prove its final
// checkpoint as a stop's does: while the bucket refuses the write, the
// wake is kept as an unproven one, its lease held and renewing, and the
// reaper releases it once the checkpoint is proven.
func TestFailedFleetWakeKeepsAnUnprovenCheckpoint(t *testing.T) {
	r := newCheckpointRig(t, registry.PlacementTarget("pi"))
	// The bucket refuses writes from just after the replica started: a
	// replica whose first image cannot be uploaded never starts at all
	// (replicate before start, #1290).
	heal := func() {}
	t.Cleanup(func() { heal() })
	var rep signalRep
	r.a.retainDB = func(ctx context.Context, rt registry.Route, l Lease) (Rep, error) {
		got, err := retainDatabase(ctx, rt, l)
		if err != nil {
			return got, err
		}
		heal = r.fx.FailReplicaPuts(r.prefix)
		rep = signalRep{Replicator: got.(*lease.Replicator), closed: make(chan error, 8)}
		appendRow(t, rt.DBPath) // the boot's write
		return rep, errors.New("the wake failed after its replica started")
	}
	if _, err := r.a.beginRequest(context.Background(), r.rt); err == nil {
		t.Fatal("the wake succeeded")
	}
	if err := closedWith(t, rep.closed, "failed wake"); !errors.Is(err, lease.ErrCheckpointUnproven) {
		t.Fatalf("the failed wake's close = %v, want an unproven checkpoint (CloseProven)", err)
	}
	r.assertCheckpointKept(t, rep)
	r.assertHealedRelease(t, rep, heal)
}

// The reaper's close of a retained failed wake (reapUnprovenWake) goes
// through the same proven close: its generation proven stopped, a fleet
// replica whose checkpoint fails stays retained, and is released once
// proven.
func TestReapedFleetWakeKeepsAnUnprovenCheckpoint(t *testing.T) {
	r := newCheckpointRig(t, registry.PlacementTarget("pi"))
	rep, heal := r.retainedCheckpoint(t)
	r.a.sweepOnce()
	if err := closedWith(t, rep.closed, "reaper"); !errors.Is(err, lease.ErrCheckpointUnproven) {
		t.Fatalf("the reaper's close = %v, want an unproven checkpoint (CloseProven)", err)
	}
	r.assertCheckpointKept(t, rep)
	r.assertHealedRelease(t, rep, heal)
}
