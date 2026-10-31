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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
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
	a := New(Config{Bucket: "test-bucket", Idle: time.Hour}, box, reg)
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
			go func() {
				release, err := aSvc.beginRequest(context.Background(), rtA)
				if err == nil {
					release()
				}
				woke <- err
			}()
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
	go func() {
		release, err := a.beginRequest(context.Background(), rt)
		if err == nil {
			release()
		}
		woke <- err
	}()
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
	db, err := sql.Open("sqlite", dbPath)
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
// exactly once; an unlabelled route, or a box that is not a fleet box,
// reads none.
func TestLabelledWakeReadsTheRecordOnce(t *testing.T) {
	for _, tc := range []struct {
		name      string
		assigned  string
		fleetBox  bool
		wantReads int64
	}{
		{"labelled", assignA, true, 1},
		{"unlabelled", "", true, 0},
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
// must boot nothing. An unlabelled wake on the same box is unaffected.
func TestInvalidFleetIdentityRefusesLabelledWakes(t *testing.T) {
	identityErr := errors.New(`fleet box label "Bad_Box" is invalid`)
	for _, tc := range []struct {
		name     string
		assigned string
		refused  bool
	}{
		{"labelled", assignA, true},
		{"unlabelled", "", false},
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
			a.Fleet = FleetWakeIdentityUnknown("pi", identityErr)
			release, err := a.beginRequest(context.Background(), rt)
			if err == nil {
				release()
			}
			fb.fakeBackend.mu.Lock()
			starts, acquires := fb.starts, fb.acquires
			fb.fakeBackend.mu.Unlock()
			if !tc.refused {
				if err != nil || starts != 1 {
					t.Fatalf("an unlabelled wake on a box with an invalid identity: err %v, %d starts; want it to start", err, starts)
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
