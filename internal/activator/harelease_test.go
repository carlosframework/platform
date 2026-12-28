package activator

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// haUnit is the nested host as systemd and cgroupfs would show it: the
// instance unit's state and cgroup, and the host slice's cgroup, behind
// the UnitState and CgroupEvents seams the real unitProc observer reads.
type haUnit struct {
	mu          sync.Mutex
	active, inv string
	unitPop     bool
	sliceExists bool
	slicePop    bool
	sliceErr    error
	// stuck: a stop leaves the unit active (the observer never proves it).
	stuck bool
	// sliceHeld: a stop leaves the host slice populated (a descendant
	// outlived the unit).
	sliceHeld bool
}

func (u *haUnit) state(context.Context, string) (string, string, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.active, u.inv, nil
}

func (u *haUnit) events(slice, unit string) (bool, bool, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if unit == "" {
		if u.sliceErr != nil {
			return true, true, u.sliceErr
		}
		return u.sliceExists, u.slicePop, nil
	}
	return u.active != "inactive", u.unitPop, nil
}

func (u *haUnit) started(inv string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.active, u.inv, u.unitPop, u.sliceExists, u.slicePop = "active", inv, true, true, true
}

func (u *haUnit) stopped() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.stuck {
		return
	}
	u.active, u.unitPop = "inactive", false
	if !u.sliceHeld {
		u.slicePop = false
	}
}

func (u *haUnit) set(f func(u *haUnit)) {
	u.mu.Lock()
	defer u.mu.Unlock()
	f(u)
}

// haControl is root's control channel for the fixture: identityControl,
// whose every stop (a generation's too) runs the stop hook.
type haControl struct{ identityControl }

func (c haControl) StopGen(ctx context.Context, host string, n uint64, kill bool) error {
	if err := c.identityControl.StopGen(ctx, host, n, kill); err != nil {
		return err
	}
	if c.stopHook != nil {
		c.stopHook(host, instancectl.RoleRun)
	}
	return nil
}

// lockWrite is one write that changed the lock: its method and the body
// it left (nil after a delete).
type lockWrite struct {
	method string
	body   []byte
}

// haSvc is one box serving an HA host through the production wake and
// stop: haBackend's real lease against the lock fixture, the files store
// built by lease.NewFilesStore on the same fixture, the nested layout with
// a fake root, and the real unitProc and observer under the UnitState and
// CgroupEvents seams.
type haSvc struct {
	t       *testing.T
	a       *Service
	b       *ExecBackend
	rt      registry.Route
	fx      *locktest.LockFixture
	ctl     *fakeControl
	unit    *haUnit
	owedDir string

	mu      sync.Mutex
	lockLog []lockWrite
}

func haService(t *testing.T, host string) *haSvc {
	t.Helper()
	// The store's background passes off (lease.SetStoreMonitorsOffForTest):
	// they would race the request counts and the teardown below.
	t.Cleanup(lease.SetStoreMonitorsOffForTest())
	b, rt := haBackend(t, host)
	h := haFixOf(b)
	// A short run directory, so the unix sockets beneath it fit whatever
	// the test's name.
	run, err := os.MkdirTemp("", "ha")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(run) })
	b.RunDirOverride = run
	rt.Socket = nestedRoute(b, host).Socket
	if err := b.Registry.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	s := &haSvc{t: t, b: b, rt: rt, fx: h.fx, ctl: h.ctl, unit: &haUnit{}, owedDir: t.TempDir()}
	if err := lease.RestartObligationsForTest(s.owedDir); err != nil {
		t.Fatal(err)
	}
	fs, err := lease.NewFilesStore(context.Background(), s.fx.Bucket, "")
	if err != nil {
		t.Fatal(err)
	}
	b.FilesStore = fs
	s.wire(b)
	stageLive(t, b, rt.Host, "v1")
	s.ctl.inv = "inv1"
	var serving []func()
	s.ctl.onStart = func() {
		if err := ensureDB(b.pathsFor(rt).dbPath); err != nil {
			t.Error(err)
		}
		s.unit.started("inv1")
		serving = append(serving, serveOK(t, rt.Socket))
	}
	s.ctl.stopHook = func(string, instancectl.Role) { s.unit.stopped() }
	t.Cleanup(func() {
		for _, stop := range serving {
			stop()
		}
	})
	// The lock's writes, in order, as they changed it (a fault-failed or
	// refused write changes nothing), kept beside haFix's count.
	key := lockKeyOf(b, rt)
	var before []byte
	s.fx.BeforeWrite(func(_, k string) {
		if k == key {
			s.mu.Lock()
			before = s.fx.LockBody(b.Cfg.hibernatePrefix(rt.Host))
			s.mu.Unlock()
		}
	})
	s.fx.AfterWrite(func(method, k string) {
		if k != key {
			return
		}
		after := s.fx.LockBody(b.Cfg.hibernatePrefix(rt.Host))
		s.mu.Lock()
		changed := !bytes.Equal(after, before)
		if changed {
			s.lockLog = append(s.lockLog, lockWrite{method: method, body: after})
		}
		s.mu.Unlock()
		if changed {
			h.mu.Lock()
			h.applied[k]++
			h.mu.Unlock()
		}
	})
	s.a = newTrackedService(t, Config{Bucket: b.Cfg.Bucket, Idle: time.Hour}, &SplitBackend{Exec: b}, // as in production
		b.Registry)
	t.Cleanup(s.abandon)
	return s
}

// wire gives b the fixture's nested seams.
func (s *haSvc) wire(b *ExecBackend) {
	b.UnitState, b.CgroupEvents, b.ObservePoll = s.unit.state, s.unit.events, 20*time.Millisecond
	b.Control = haControl{identityControl{s.ctl}}
}

// ensureDB is the app's database, as a booting app leaves it.
func ensureDB(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.Exec("create table if not exists t(x)")
	return err
}

// haServiceEntry is haService with the host woken: the awake entry.
func haServiceEntry(t *testing.T, host string) (*haSvc, *actEntry) {
	t.Helper()
	s := haService(t, host)
	e, err := s.wakeForTest(context.Background())
	if err != nil {
		t.Fatalf("wake: %v\nroot was asked:\n%s", err, s.ctl.joined())
	}
	return s, e
}

func (s *haSvc) wakeForTest(ctx context.Context) (*actEntry, error) {
	done, err := s.a.beginRequest(ctx, s.rt)
	if err != nil {
		return nil, err
	}
	done()
	s.a.mu.Lock()
	defer s.a.mu.Unlock()
	return s.a.entries[s.rt.Host], nil
}

// stopForTest stops e (an awake entry), or retries its pending stop, and
// waits until the stop has finished or is pending.
func (s *haSvc) stopForTest(e *actEntry) {
	s.t.Helper()
	s.a.mu.Lock()
	if e.state == actAwake {
		s.a.beginStopLocked(e, StopIdle)
	} else if e.pendingStop {
		e.pendingStop = false // finishPendingStops' own reap clears it; the wait below needs a fresh answer
		e.genReaping = true
		s.a.mu.Unlock()
		s.a.reapCurrentGen(e)
		s.a.mu.Lock()
	}
	s.a.mu.Unlock()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-e.stopped:
			return
		default:
		}
		s.a.mu.Lock()
		pending := e.pendingStop && !e.genReaping
		s.a.mu.Unlock()
		if pending {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.t.Fatal("the stop neither finished nor went pending")
}

func (s *haSvc) stoppedFor(e *actEntry) bool {
	select {
	case <-e.stopped:
		return true
	default:
		return false
	}
}

// restart is the agent restarted on the same box: the old agent dies
// first (abandon: its background work stopped and joined, its unit and its
// lock left as they are), then a new backend and Service over the same
// data, registry, index and fixture, and lease's obligation store loaded
// again from its directory (memory dropped). The replacement is torn down
// when the test ends.
func (s *haSvc) restart(t *testing.T) *haSvc {
	t.Helper()
	s.abandon()
	return s.peer(t)
}

// peer is a second agent over the same data, registry, index and fixture
// while s's own agent runs on (as another box, for an acquire with another
// self), with lease's obligation store loaded again from its directory.
// It is torn down when the test ends.
func (s *haSvc) peer(t *testing.T) *haSvc {
	t.Helper()
	if err := lease.RestartObligationsForTest(s.owedDir); err != nil {
		t.Fatal(err)
	}
	old := s.b
	b := testExecBackend(t)
	b.Cfg = old.Cfg
	b.OptDir, b.DataDir, b.RunDirOverride = old.OptDir, old.DataDir, old.RunDirOverride
	b.StartupSwept, b.FilesStore, b.Lifetimes, b.Registry = old.StartupSwept, old.FilesStore, old.Lifetimes, old.Registry
	// The same deployment's CARLOS_SECRETS_KEY: every box of it seals to
	// and opens with the one key (plan 3a choice 2).
	b.EscrowKeys = old.EscrowKeys
	haFixtures.Store(b, haFixOf(old))
	t.Cleanup(func() { haFixtures.Delete(b) })
	s2 := &haSvc{t: t, b: b, rt: s.rt, fx: s.fx, ctl: s.ctl, unit: s.unit, owedDir: s.owedDir}
	s2.wire(b)
	s2.a = newTrackedService(t, Config{Bucket: b.Cfg.Bucket, Idle: time.Hour}, &SplitBackend{Exec: b}, // as in production
		b.Registry)
	t.Cleanup(s2.abandon)
	return s2
}

// abandon is the agent's death, as these tests model it (final review
// F5): every background job the agent owns is stopped and joined (the
// service lifetime's work, each entry's files publisher, and each
// replica's renewer and replication, by lease's Abandon: no final sync, no
// marker, no delete; and each generation retirement, joined), and nothing
// else changes. The fixture's unit, its
// serving socket and the lock survive, as they outlive a crash.
// Idempotent.
func (s *haSvc) abandon() {
	s.a.mu.Lock()
	var entries []*actEntry
	for _, e := range s.a.entries {
		entries = append(entries, e)
	}
	var reps []Rep
	for _, u := range s.a.unprovenWakes {
		if u.rep != nil {
			reps = append(reps, u.rep)
		}
	}
	s.a.mu.Unlock()
	if s.a.lifeStop != nil {
		s.a.lifeStop()
	}
	for _, e := range entries {
		s.a.stopFiles(e)
		s.a.mu.Lock()
		r := e.rep
		s.a.mu.Unlock()
		if r != nil {
			reps = append(reps, r)
		}
	}
	for _, r := range reps {
		if ab, ok := r.(interface{ Abandon(context.Context) }); ok {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			ab.Abandon(ctx)
			cancel()
		}
	}
	// A generation retirement still running (startRetirement) is the
	// agent's own background work too: joined before the test goes on, and
	// so before its cleanup restores the environment or closes the bucket.
	s.b.retiring.Wait()
}

func (s *haSvc) lockKey() string { return lockKeyOf(s.b, s.rt) }

// lockWriteLog is every write that changed the host's lock, in order.
func (s *haSvc) lockWriteLog() []lockWrite {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]lockWrite(nil), s.lockLog...)
}

// lockWriteLogOf is lockWriteLog across a restart: both services share
// the first one's log.
func lockWriteLogOf(s *haSvc) []lockWrite { return s.lockWriteLog() }

func (s *haSvc) lockView(t *testing.T) hafresh.View {
	t.Helper()
	body := s.fx.LockBody(s.b.Cfg.hibernatePrefix(s.rt.Host))
	if body == nil {
		return hafresh.View{Absent: true}
	}
	v, err := hafresh.DecodeLock(body, "x")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// storeWrites is every write request the store saw, in order: "PUT key"
// or "DELETE key".
func (s *haSvc) storeWrites() []string {
	var out []string
	for _, r := range s.fx.Requests() {
		if strings.HasPrefix(r, "PUT ") || strings.HasPrefix(r, "DELETE ") {
			out = append(out, r)
		}
	}
	return out
}

// failMarkerPuts fails the next n marker PUTs on the lock with a 403 (the
// SDK does not retry it), matched on the body so no renewal uses one up.
func (s *haSvc) failMarkerPuts(n int) {
	key := s.lockKey()
	for i := 0; i < n; i++ {
		s.fx.FailNextMatching("PUT", 403, func(k string, body []byte) bool {
			return k == key && bytes.Contains(body, []byte(`"carlos_release"`))
		})
	}
}

// failAfterReplicate makes the wake fail once its replica runs: the files
// store goes once the app is spawned (its launch has published its
// secrets by then, Task 11), so the files publisher cannot open.
func (s *haSvc) failAfterReplicate() {
	start := s.ctl.onStart
	s.ctl.onStart = func() {
		start()
		s.b.FilesStore = nil
	}
}

func isMarker(w lockWrite) bool {
	v, err := hafresh.DecodeLock(w.body, "x")
	return err == nil && v.Lock.Release != nil
}

func isHAHeld(w lockWrite, self hafresh.Self) bool {
	v, err := hafresh.DecodeLock(w.body, "x")
	if err != nil || v.Lock.Release != nil || !v.HAOn() {
		return false
	}
	o, ok := hafresh.ParseOwner(v.Lock.Owner)
	return ok && o.HA && o.Ref == self.Ref && o.IID == self.IID
}

func (s *haSvc) manifest(t *testing.T) (hostfiles.Manifest, bool) {
	t.Helper()
	m, found, err := hostfiles.Load(context.Background(), s.b.FilesStore, s.b.filesPrefix(s.rt.Host))
	if err != nil {
		t.Fatal(err)
	}
	return m, found
}

// r2.1: a wake that fails once its replica runs releases with an unclean
// marker through the replica's close, never a delete.
func TestFailedWakeAfterReplicationLeavesUncleanMarker(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.failAfterReplicate()
	if _, err := s.wakeForTest(context.Background()); err == nil {
		t.Fatal("the wake should fail when its files publisher cannot open")
	}
	if v := s.lockView(t); v.Absent || v.Lock.Release == nil || v.Lock.Release.Clean {
		t.Fatalf("want an unclean marker, the lock is %+v", v)
	}
	for _, w := range s.storeWrites() {
		if strings.HasPrefix(w, "DELETE ") {
			t.Fatalf("a delete went out: %v", s.storeWrites())
		}
	}
}

// The marker is the last write: nothing of the host (its files, its
// replica) is written after it, however busy the app's tree is.
func TestNoWriteAfterMarker(t *testing.T) {
	s, e := haServiceEntry(t, "shop.example.com")
	dir := filesDirOf(s.b, s.rt)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var writer sync.WaitGroup
	writer.Add(1)
	goTracked(func() { // keepWriting: the trio, an app file and the database
		defer writer.Done()
		db, _ := sql.Open("sqlite", s.b.pathsFor(s.rt).dbPath)
		defer db.Close()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
			_ = os.WriteFile(filepath.Join(dir, "instance.key"), []byte(time.Now().String()), 0o600)
			_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte(time.Now().String()), 0o600)
			_, _ = db.Exec("insert into t values (?)", i)
		}
	})
	time.Sleep(1500 * time.Millisecond) // the publisher's platform pass has run
	s.unit.set(func(u *haUnit) { u.active, u.unitPop, u.slicePop = "inactive", false, false })
	if err := s.a.releaseHAClean(context.Background(), e); err != nil {
		t.Logf("release: %v", err)
	}
	time.Sleep(1500 * time.Millisecond) // anything still running would publish now
	close(stop)
	writer.Wait()
	w := s.storeWrites()
	if len(w) == 0 || w[len(w)-1] != "PUT "+s.lockKey() || !isMarker(s.lockWriteLog()[len(s.lockWriteLog())-1]) {
		t.Fatalf("a write after the marker: %v", w)
	}
}

// Review Focus 2: a marker whose PUT failed is persisted by lease, and the
// restarted agent's next acquire of the host writes it first, then takes
// the lock.
func TestOwedMarkerRetriedBeforeAcquire(t *testing.T) {
	s, e := haServiceEntry(t, "shop.example.com")
	s.unit.set(func(u *haUnit) { u.slicePop = false })
	s.failMarkerPuts(1)
	var oe *lease.ObligationError
	if err := s.a.releaseHAClean(context.Background(), e); !errors.As(err, &oe) {
		t.Fatalf("release: %v, want the persisted obligation", err)
	}
	if n := len(lease.PendingObligations()); n != 1 {
		t.Fatalf("%d obligations pending", n)
	}
	s2 := s.restart(t)
	if n := len(lease.PendingObligations()); n != 1 {
		t.Fatalf("after the restart, %d obligations pending: it was not on disk", n)
	}
	if _, err := s2.b.Acquire(context.Background(), s2.rt); err != nil {
		t.Fatal(err)
	}
	w := lockWriteLogOf(s)
	if len(w) < 2 || !isMarker(w[len(w)-2]) || !isHAHeld(w[len(w)-1], s2.b.self()) || len(lease.PendingObligations()) != 0 {
		t.Fatalf("writes %d, pending %d", len(w), len(lease.PendingObligations()))
	}
}

// r3.3, path 2: a failed wake retained because its stop was unproven,
// with replication started; its reaper's close writes the unclean marker,
// whose PUT fails. The obligation survives a restart and is written before
// the next acquire.
func TestReapedWakeObligationSurvivesRestart(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.unit.set(func(u *haUnit) { u.stuck = true })
	s.failAfterReplicate()
	if _, err := s.wakeForTest(context.Background()); err == nil {
		t.Fatal("the wake should fail")
	}
	s.a.mu.Lock()
	u := s.a.unprovenWakes[s.rt.Host]
	s.a.mu.Unlock()
	if u == nil || u.rep == nil {
		t.Fatalf("no retained wake with a replica: %+v", u)
	}
	s.failMarkerPuts(1)
	s.unit.set(func(u *haUnit) { u.stuck = false; u.active, u.unitPop, u.slicePop = "inactive", false, false })
	s.a.mu.Lock()
	s.a.reapUnprovenWakesLocked()
	s.a.mu.Unlock()
	waitFor(t, "the reaper", func() bool {
		s.a.mu.Lock()
		defer s.a.mu.Unlock()
		return s.a.unprovenWakes[s.rt.Host] == nil
	})
	s2 := s.restart(t)
	if n := len(lease.PendingObligations()); n != 1 {
		t.Fatalf("the reaper's obligation was dropped: %d pending", n)
	}
	// The acquire settles the owed marker first. The reaped wake had
	// replicated, so its unclean marker is not settled and holds every box
	// for a lease term (region HA rev 6.7): the acquire is held, naming the
	// marker, and writes nothing more.
	_, err := s2.b.Acquire(context.Background(), s2.rt)
	var held *errLeaseHeld
	if !errors.As(err, &held) || !strings.HasPrefix(held.holder, hafresh.MarkerOwnerPrefix) || held.retryAfter < lease.LeaseTTL-time.Minute {
		t.Fatalf("acquire after the owed unclean marker: %v", err)
	}
	w := lockWriteLogOf(s)
	if len(w) < 1 || !isMarker(w[len(w)-1]) || len(lease.PendingObligations()) != 0 {
		t.Fatalf("writes %d, pending %d", len(w), len(lease.PendingObligations()))
	}
}

// Review Focus 7, r3.2: a descendant outlives the unit's stop. No marker
// goes out while the host slice holds anything, or cannot be read; the
// lease stays held and renewing, and the stop pending. Once the slice is
// empty, the retried stop writes it.
func TestNoMarkerWhileHostSlicePopulated(t *testing.T) {
	s, e := haServiceEntry(t, "shop.example.com")
	s.unit.set(func(u *haUnit) { u.sliceHeld = true })
	before := len(s.lockWriteLog())
	s.stopForTest(e)
	if s.stoppedFor(e) || len(s.lockWriteLog()) != before {
		t.Fatal("a marker went out while the host's slice was populated")
	}
	if v := s.lockView(t); v.Lock.Release != nil || !v.HAOn() || e.rep.Err() != nil {
		t.Fatalf("the lease is not held: %+v, %v", v, e.rep.Err())
	}
	s.unit.set(func(u *haUnit) { u.sliceErr = errors.New("cgroup.events: permission denied") })
	s.stopForTest(e)
	if s.stoppedFor(e) || len(s.lockWriteLog()) != before {
		t.Fatal("a marker went out over an unreadable host slice")
	}
	s.unit.set(func(u *haUnit) { u.sliceErr, u.sliceHeld, u.slicePop = nil, false, false })
	s.stopForTest(e)
	if !s.stoppedFor(e) {
		t.Fatal("the stop did not finish once the slice was empty")
	}
	if v := s.lockView(t); v.Lock.Release == nil {
		t.Fatal("no marker after the proof")
	}
}

// The observer never sees the unit stop: unitProc.Stop answers
// ErrStillRunning, the stop stays pending, and no marker goes out.
func TestNoMarkerWhileUnitStopUnproven(t *testing.T) {
	s, e := haServiceEntry(t, "shop.example.com")
	// The slice reads empty throughout, so this isolates the observer's
	// proof: the unit's own unproven stop is what holds the marker back.
	s.unit.set(func(u *haUnit) { u.stuck, u.slicePop = true, false })
	before := len(s.lockWriteLog())
	s.stopForTest(e) // unitProc.Stop waits actStopTimeout
	if s.stoppedFor(e) || len(s.lockWriteLog()) != before {
		t.Fatal("a marker before the observer's proof")
	}
}

// A clean release: the marker is clean, the local record carries its txid
// and files generation (the manifest's, as committed), and the same box's
// next wake keeps its local copy.
func TestCleanReleaseRecordMatchesMarkerAndKeeps(t *testing.T) {
	s, e := haServiceEntry(t, "shop.example.com")
	writeFiles(t, s.b, s.rt, map[string]string{"a.txt": "app file", "instance.key": "k1"})
	s.stopForTest(e)
	if !s.stoppedFor(e) {
		t.Fatal("the stop did not finish")
	}
	v := s.lockView(t)
	if v.Lock.Release == nil || !v.Lock.Release.Clean {
		t.Fatalf("want a clean marker: %+v", v.Lock.Release)
	}
	now, err := readLocalNow(s.b.pathsFor(s.rt), s.rt.Host)
	if err != nil || !now.HaveRecord || now.Record.Marker.TXID != v.Lock.Release.TXID || now.Record.Marker.FilesGen != v.Lock.Release.FilesGen {
		t.Fatalf("the record %+v does not match the marker %+v (%v)", now.Record.Marker, v.Lock.Release, err)
	}
	m, found := s.manifest(t)
	if !found || !strings.HasPrefix(v.Lock.Release.FilesGen, strconv.FormatInt(m.Seq, 10)+":") || m.Entries["a.txt"].Object == "" || m.Platform["instance.key.sealed"].Object == "" {
		t.Fatalf("files gen %q, manifest %+v", v.Lock.Release.FilesGen, m)
	}
	if _, raw := m.Entries["instance.key"]; raw {
		t.Fatal("the release published the instance key raw")
	}
	e, err = s.wakeForTest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if restoreCalls(s.b) != 0 || readFile(t, s.b, s.rt, "a.txt") != "app file" {
		t.Fatalf("the clean release was not kept: %d restores", restoreCalls(s.b))
	}
	// Litestream resumes over the WAL the release truncated: rows written
	// on the kept copy reach the replica, and a restore holds them.
	db, err := sql.Open("sqlite", s.b.pathsFor(s.rt).dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := db.Exec("insert into t values (?)", i); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	first := v.Lock.Release.TXID
	s.stopForTest(e)
	if v := s.lockView(t); !s.stoppedFor(e) || v.Lock.Release == nil || !v.Lock.Release.Clean || v.Lock.Release.TXID <= first {
		t.Fatalf("the second release: %+v", v.Lock.Release)
	}
	got := filepath.Join(t.TempDir(), "restored.db")
	if ok, err := lease.Restore(context.Background(), got, s.fx.Bucket, s.b.Cfg.hibernatePrefix(s.rt.Host), ""); err != nil || !ok {
		t.Fatalf("restore: %v, %v", ok, err)
	}
	rdb, err := sql.Open("sqlite", got)
	if err != nil {
		t.Fatal(err)
	}
	defer rdb.Close()
	var n int
	if err := rdb.QueryRow("select count(*) from t").Scan(&n); err != nil || n != 3 {
		t.Fatalf("the replica holds %d rows (%v), want 3", n, err)
	}
}

// The stream class captures every second for an HA host (the global
// cadence): the wake sets it on the lease before Replicate, and the
// replicator runs at it. Another class keeps litestream's default.
func TestHAStreamClassCapturesEverySecond(t *testing.T) {
	for class, want := range map[string]time.Duration{"": time.Second, replicationStream: time.Second, replicationDaily: 10 * time.Second} {
		s := haService(t, "shop.example.com")
		s.rt.Replication = class
		if err := s.b.Registry.SetReplication(s.rt.Host, class); err != nil {
			t.Fatal(err)
		}
		e, err := s.wakeForTest(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		r, ok := e.rep.(*lease.Replicator)
		if !ok || r.MonitorInterval() != want {
			t.Errorf("class %q: the replicator captures every %v, want %v", class, r.MonitorInterval(), want)
		}
	}
}

// The sleep's budget: one PUT on the lock (the marker, in place of a
// delete), nothing else of the lock, and a files publish only if the tree
// changed: nothing when it did not, one object and the manifest when one
// file did.
func TestHASleepRequestCounts(t *testing.T) {
	s, e := haServiceEntry(t, "shop.example.com")
	waitFor(t, "the platform pass's first commit", func() bool { _, found := s.manifest(t); return found })
	time.Sleep(1200 * time.Millisecond) // a pass that committed nothing new
	lockReqs, filesReqs := s.sleepRequests(t, e)
	if strings.Join(lockReqs, ",") != "PUT "+s.lockKey() || len(filesReqs) != 0 {
		t.Fatalf("an unchanged sleep: lock %v, files %v", lockReqs, filesReqs)
	}
	e, err := s.wakeForTest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, s.b, s.rt, map[string]string{"a.txt": "changed"})
	lockReqs, filesReqs = s.sleepRequests(t, e)
	prefix := s.b.filesPrefix(s.rt.Host)
	if strings.Join(lockReqs, ",") != "PUT "+s.lockKey() || len(filesReqs) != 2 ||
		!strings.HasPrefix(filesReqs[0], "PUT "+prefix+"objects/") || filesReqs[1] != "PUT "+hostfiles.ManifestKey(prefix) {
		t.Fatalf("a sleep with one file changed: lock %v, files %v", lockReqs, filesReqs)
	}
}

// sleepRequests stops e and returns the requests the stop made on the
// lock and on the files prefix.
func (s *haSvc) sleepRequests(t *testing.T, e *actEntry) (lockReqs, filesReqs []string) {
	t.Helper()
	n := len(s.fx.Requests())
	s.stopForTest(e)
	if !s.stoppedFor(e) {
		t.Fatal("the stop did not finish")
	}
	prefix := s.b.filesPrefix(s.rt.Host)
	for _, r := range s.fx.Requests()[n:] {
		_, key, _ := strings.Cut(r, " ")
		switch {
		case key == s.lockKey():
			lockReqs = append(lockReqs, r)
		case strings.HasPrefix(key, prefix):
			filesReqs = append(filesReqs, r)
		case strings.HasPrefix(r, "DELETE "):
			t.Fatalf("a delete in the sleep: %s", r)
		}
	}
	return lockReqs, filesReqs
}

// The sweep retries owed markers through lease.RetryPending, one pass at a
// time.
func TestSweepRetriesOwedMarkers(t *testing.T) {
	s := haService(t, "shop.example.com")
	var calls atomic.Int32
	release := make(chan struct{})
	setKnob(t, &retryPendingMarkers, func(context.Context) error { calls.Add(1); <-release; return nil })
	s.a.sweepOnce()
	s.a.sweepOnce() // the first is still running: no second pass
	waitFor(t, "the retry", func() bool { return calls.Load() == 1 })
	close(release)
	waitFor(t, "the retry to finish", func() bool { return !s.a.markers.running.Load() })
	s.a.sweepOnce()
	waitFor(t, "the next sweep's retry", func() bool { return calls.Load() == 2 })
}

// slowStore delays every Put by delay (nanoseconds; 0: none), standing in
// for a slow files publish.
type slowStore struct {
	release.Store
	delay atomic.Int64
}

func (s *slowStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	time.Sleep(time.Duration(s.delay.Load()))
	return s.Store.Put(ctx, key, body, ifMatch)
}

// The final sync's budget starts after the files publish: a publish that
// outlasts the caller's whole context still leaves the database's last
// writes a full sync, so the release is clean and the replica holds them.
func TestFinalSyncBudgetStartsAfterTheFilesPublish(t *testing.T) {
	s := haService(t, "shop.example.com")
	slow := &slowStore{Store: s.b.FilesStore}
	s.b.FilesStore = slow
	s.rt.Replication = replicationDaily // only the final sync ships these rows
	if err := s.b.Registry.SetReplication(s.rt.Host, replicationDaily); err != nil {
		t.Fatal(err)
	}
	e, err := s.wakeForTest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", s.b.pathsFor(s.rt).dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := db.Exec("insert into t values (?)", i); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	writeFiles(t, s.b, s.rt, map[string]string{"a.txt": "x"})
	s.unit.set(func(u *haUnit) { u.slicePop = false })
	slow.delay.Store(int64(400 * time.Millisecond))
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := s.a.releaseHAClean(ctx, e); err != nil {
		t.Logf("release: %v", err)
	}
	if v := s.lockView(t); v.Lock.Release == nil || !v.Lock.Release.Clean {
		t.Fatalf("want a clean marker: %+v", v.Lock.Release)
	}
	got := filepath.Join(t.TempDir(), "restored.db")
	if ok, err := lease.Restore(context.Background(), got, s.fx.Bucket, s.b.Cfg.hibernatePrefix(s.rt.Host), ""); err != nil || !ok {
		t.Fatalf("restore: %v, %v", ok, err)
	}
	rdb, err := sql.Open("sqlite", got)
	if err != nil {
		t.Fatal(err)
	}
	defer rdb.Close()
	var n int
	if err := rdb.QueryRow("select count(*) from t").Scan(&n); err != nil || n != 3 {
		t.Fatalf("the replica holds %d rows (%v), want 3", n, err)
	}
}

// §18's budget, through whole wakes: a first wake is GET, LIST and PUT on
// the lock and nothing of the files; a kept copy's wake is GET and PUT on
// the lock and one GET of head.json (region HA storage generations §9,
// switch off: none there), and nothing else (its publisher continues from
// the manifest its release record keeps); a restore reads the manifest
// once, the read its publisher then continues from.
func TestHAWakeRequestCounts(t *testing.T) {
	s := haService(t, "shop.example.com")
	lock := s.lockKey()
	manifest := hostfiles.ManifestKey(s.b.filesPrefix(s.rt.Host))
	l0 := "PUT " + s.b.Cfg.hibernatePrefix(s.rt.Host) + "/0000/"
	wake := func() (*actEntry, []string, []string) {
		t.Helper()
		n := len(s.fx.Requests())
		e, err := s.wakeForTest(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		// The wake's full image (replicate before start, #1290): an HA
		// release truncates the WAL, so every wake starts the replica
		// from an image and waits for its upload. Counted on its own.
		// The store's own background passes (compactions into levels
		// 1-8, snapshots at 9, retention's deletes) run whenever their
		// timers fire and race the wake, so they are set aside by
		// level; level 0 is the wake's alone.
		var images, rest []string
		for _, r := range s.wakeRequests(s.fx.Requests()[n:], true) {
			switch {
			case strings.HasPrefix(r, l0):
				images = append(images, r)
			case s.storeMonitorRequest(r):
			default:
				rest = append(rest, r)
			}
		}
		return e, rest, images
	}
	e, reqs, images := wake()
	if len(images) != 1 {
		t.Fatalf("a first wake uploaded %v, want exactly one image", images)
	}
	// A first wake: the lock's three, then the launch's publish of its
	// minted secrets (Task 11): the sealed env, the sealed cutover marker
	// (durability 3a) and the wake state objects, and the first manifest,
	// a create, with no read of it.
	objects := "PUT " + s.b.filesPrefix(s.rt.Host) + "objects/"
	if want := []string{"GET " + lock, "LIST " + s.b.Cfg.hibernatePrefix(s.rt.Host) + "/", "PUT " + lock}; len(reqs) != 7 || strings.Join(reqs[:3], ",") != strings.Join(want, ",") ||
		!strings.HasPrefix(reqs[3], objects) || !strings.HasPrefix(reqs[4], objects) || !strings.HasPrefix(reqs[5], objects) || reqs[6] != "PUT "+manifest {
		t.Fatalf("a first wake made %v, want %v, three objects and the manifest", reqs, want)
	}
	writeFiles(t, s.b, s.rt, map[string]string{"a.txt": "app"})
	s.stopForTest(e)
	e, reqs, images = wake()
	if want := []string{"GET " + lock, "PUT " + lock, "GET " + s.headKey()}; restoreCalls(s.b) != 0 || strings.Join(reqs, ",") != strings.Join(want, ",") || len(images) != 1 {
		t.Fatalf("a kept wake made %v and uploaded %v (%d restores), want %v and exactly one image", reqs, images, restoreCalls(s.b), want)
	}
	s.stopForTest(e)
	writeFiles(t, s.b, s.rt, map[string]string{"a.txt": "changed after the release"}) // the keep proof fails
	e, reqs, _ = wake()
	manifestReads := 0
	for _, r := range reqs {
		if r == "GET "+manifest {
			manifestReads++
		}
	}
	if restoreCalls(s.b) != 1 || manifestReads != 1 || reqs[0] != "GET "+lock || reqs[1] != "PUT "+lock {
		t.Fatalf("a restoring wake made %v (%d restores)", reqs, restoreCalls(s.b))
	}
	s.stopForTest(e) // the restore's publisher continued from that read: no conflict
	if v := s.lockView(t); v.Lock.Release == nil || !v.Lock.Release.Clean {
		t.Fatalf("the restored wake's release: %+v", v.Lock.Release)
	}
}

// wakePathRequests is reqs without the replica's level listings
// ("LIST <host>/0001/" ... "LIST <host>/0009/"). Those are litestream's
// compaction and snapshot monitors, which the store starts in goroutines
// of their own when the wake opens it: they list their level once at
// start, whenever they are scheduled, so on a loaded runner they land
// before the wake returns and otherwise after it (CI, 2026-10-26 and
// 2026-10-27). They are replication's requests, not the wake's, and
// counting them made the wake's budget depend on the scheduler.
func (s *haSvc) wakePathRequests(reqs []string) []string {
	return s.wakeRequests(reqs, false)
}

// wakeRequests is wakePathRequests, keeping litestream's level 0-8 PUTs
// when data is set.
func (s *haSvc) wakeRequests(reqs []string, data bool) []string {
	prefix := s.b.Cfg.hibernatePrefix(s.rt.Host) + "/"
	var out []string
	for _, r := range reqs {
		if level, ok := strings.CutPrefix(r, "LIST "+prefix); ok && isReplicaLevelDir(level) {
			continue
		}
		// litestream's own level 0-8 files: the full image a wake now
		// uploads before it serves when continuity is not proven (an HA
		// release truncates the WAL; replicate before start, #1290), and
		// compactions the store, ready earlier, finishes inside the wake.
		// They were the same requests a moment later. Snapshots (level 9)
		// still count.
		if rel, ok := strings.CutPrefix(r, "PUT "+prefix); ok && !data && replicaDataFile(rel) {
			continue
		}
		// The store's own background passes (compaction reads and writes
		// of levels 1-9, retention's deletes) run on their timers and,
		// with the store ready inside the wake (#1290), can land in it.
		if !data && s.storeMonitorRequest(r) {
			continue
		}
		if rel, ok := strings.CutPrefix(r, "PUT "+prefix+"g-"); ok && !data {
			if _, file, ok := strings.Cut(rel, "/"); ok && replicaDataFile(file) {
				continue
			}
		}
		// The same listing under a storage generation (g-N/NNNN/): the
		// replicator of a generations wake writes there.
		if rel, ok := strings.CutPrefix(r, "LIST "+prefix+"g-"); ok {
			if _, level, ok := strings.Cut(rel, "/"); ok && isReplicaLevelDir(level) {
				continue
			}
		}
		out = append(out, r)
	}
	return out
}

// storeMonitorRequest reports whether r is the replica store's own
// background work on this host's prefix (the root layout or a storage
// generation): a read or write of a level
// 1-9 file (compaction and snapshot passes), or any delete of a level file
// (retention).
func (s *haSvc) storeMonitorRequest(r string) bool {
	method, key, ok := strings.Cut(r, " ")
	if !ok {
		return false
	}
	rel, ok := strings.CutPrefix(key, s.b.Cfg.hibernatePrefix(s.rt.Host)+"/")
	if !ok {
		return false
	}
	if g, ok := strings.CutPrefix(rel, "g-"); ok {
		// The same files under a storage generation (g-N/NNNN/...).
		if _, rel, ok = strings.Cut(g, "/"); !ok {
			return false
		}
	}
	if len(rel) <= 5 || !isReplicaLevelDir(rel[:5]) || !strings.HasSuffix(rel, ".ltx") {
		return false
	}
	switch method {
	case "DELETE":
		return true
	case "GET", "PUT":
		return rel[:4] != "0000"
	}
	return false
}

// replicaDataFile reports whether rel is a litestream file of levels 0-8
// ("NNNN/<min>-<max>.ltx"), not a snapshot.
func replicaDataFile(rel string) bool {
	return len(rel) > 5 && isReplicaLevelDir(rel[:5]) && rel[:4] <= "0008" && strings.HasSuffix(rel, ".ltx")
}

// isReplicaLevelDir reports whether rel is one of litestream's level
// directories as a listing names it: four digits and a slash.
func isReplicaLevelDir(rel string) bool {
	if len(rel) != 5 || rel[4] != '/' {
		return false
	}
	for _, c := range rel[:4] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// I1, the failed wake (final review F1): the tracked invocation is gone,
// replaced by a foreign one (unitproc's observer counts a replacement after
// the stop as the old one's exit), but the host's slice still holds it. No
// marker goes out, the lease stays held, and no other box can acquire;
// the retained wake is retried, and once the slice reads empty the reaper
// writes the unclean marker.
func TestFailedWakeKeepsLeaseWhileSliceHoldsAReplacement(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.ctl.stopHook = func(string, instancectl.Role) {
		s.unit.set(func(u *haUnit) { u.active, u.inv, u.unitPop, u.slicePop = "active", "inv2", true, true })
	}
	s.failAfterReplicate()
	if _, err := s.wakeForTest(context.Background()); err == nil {
		t.Fatal("the wake should fail when its files publisher cannot open")
	}
	for _, w := range s.lockWriteLog() {
		if isMarker(w) {
			t.Fatal("a marker went out while the host's slice held a replacement")
		}
	}
	if v := s.lockView(t); v.Lock.Release != nil || !v.HAOn() {
		t.Fatalf("the lease is not held: %s", v.Lock.Owner)
	}
	s.a.mu.Lock()
	u := s.a.unprovenWakes[s.rt.Host]
	s.a.mu.Unlock()
	if u == nil || u.rep == nil {
		t.Fatalf("no retained wake with its replica: %+v", u)
	}
	other := s.peer(t)
	lease.SetSelf(hafresh.Self{Ref: "b", IID: "i-b", Account: "111122223333", Region: "eu-west-1"})
	_, err := other.b.Acquire(context.Background(), other.rt)
	lease.SetSelf(hafresh.Self{Ref: "a", IID: "i-a", Account: "111122223333", Region: "eu-west-1"})
	var held *errLeaseHeld
	if !errors.As(err, &held) {
		t.Fatalf("another box acquired the host beside its replacement: %v", err)
	}
	// The reaper, while the slice still holds it: nothing.
	s.a.mu.Lock()
	s.a.reapUnprovenWakesLocked()
	s.a.mu.Unlock()
	waitFor(t, "the reaper's try", func() bool {
		s.a.mu.Lock()
		defer s.a.mu.Unlock()
		return !u.busy
	})
	if v := s.lockView(t); v.Lock.Release != nil {
		t.Fatal("the reaper wrote a marker while the host's slice held a replacement")
	}
	// The replacement goes: the next try releases.
	s.unit.set(func(u *haUnit) { u.active, u.unitPop, u.slicePop = "inactive", false, false })
	s.a.mu.Lock()
	s.a.reapUnprovenWakesLocked()
	s.a.mu.Unlock()
	waitFor(t, "the reaper", func() bool {
		s.a.mu.Lock()
		defer s.a.mu.Unlock()
		return s.a.unprovenWakes[s.rt.Host] == nil
	})
	if v := s.lockView(t); v.Lock.Release == nil || v.Lock.Release.Clean {
		t.Fatalf("want an unclean marker once the slice is empty, the lock is %+v", v.Lock)
	}
}

// F1 on the start's own failure: root's start fails and leaves no process
// handle, but the host's slice is populated. No marker goes out and the
// lease stays held until the slice reads empty.
func TestFailedStartKeepsLeaseWhileSliceHoldsAProcess(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.unit.set(func(u *haUnit) { u.sliceHeld = true }) // root's kill leaves the slice populated
	start := s.ctl.onStart
	s.ctl.onStart = func() {
		start()
		s.ctl.startErr = errors.New("root: the start failed")
	}
	_, err := s.wakeForTest(context.Background())
	if err == nil {
		t.Fatal("the wake should fail when root's start fails")
	}
	t.Logf("wake: %v", err)
	if v := s.lockView(t); v.Lock.Release != nil || !v.HAOn() {
		t.Fatalf("the lease is not held over a populated slice: %+v", v.Lock)
	}
	s.unit.set(func(u *haUnit) { u.sliceHeld, u.active, u.unitPop, u.slicePop = false, "inactive", false, false })
	waitFor(t, "the reaper", func() bool {
		s.a.mu.Lock()
		s.a.reapUnprovenWakesLocked()
		gone := s.a.unprovenWakes[s.rt.Host] == nil
		s.a.mu.Unlock()
		return gone
	})
	if v := s.lockView(t); v.Lock.Release == nil || v.Lock.Release.Clean {
		t.Fatalf("want an unclean marker once the slice is empty, the lock is %+v", v.Lock)
	}
}

// F1, the reaper: a failed wake retained because its stop was unproven.
// Its unit then stops, but a descendant holds the host's slice: the
// reaper's retry writes no marker until the slice reads empty.
func TestReaperKeepsLeaseWhileSlicePopulated(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.unit.set(func(u *haUnit) { u.stuck = true })
	s.failAfterReplicate()
	if _, err := s.wakeForTest(context.Background()); err == nil {
		t.Fatal("the wake should fail")
	}
	s.a.mu.Lock()
	u := s.a.unprovenWakes[s.rt.Host]
	s.a.mu.Unlock()
	if u == nil || u.rep == nil {
		t.Fatalf("no retained wake with a replica: %+v", u)
	}
	s.unit.set(func(u *haUnit) {
		u.stuck, u.sliceHeld = false, true
		u.active, u.unitPop, u.slicePop = "inactive", false, true
	})
	s.a.mu.Lock()
	s.a.reapUnprovenWakesLocked()
	s.a.mu.Unlock()
	waitFor(t, "the reaper's try", func() bool {
		s.a.mu.Lock()
		defer s.a.mu.Unlock()
		return !u.busy
	})
	s.a.mu.Lock()
	still := s.a.unprovenWakes[s.rt.Host] == u
	s.a.mu.Unlock()
	if v := s.lockView(t); v.Lock.Release != nil || !v.HAOn() || !still {
		t.Fatalf("the reaper released over a populated slice: retained %v, lock %+v", still, v.Lock)
	}
	s.unit.set(func(u *haUnit) { u.sliceHeld, u.slicePop = false, false })
	s.a.mu.Lock()
	s.a.reapUnprovenWakesLocked()
	s.a.mu.Unlock()
	waitFor(t, "the reaper", func() bool {
		s.a.mu.Lock()
		defer s.a.mu.Unlock()
		return s.a.unprovenWakes[s.rt.Host] == nil
	})
	if v := s.lockView(t); v.Lock.Release == nil {
		t.Fatal("no marker once the slice is empty")
	}
}
