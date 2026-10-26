package activator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/registry"
)

// sliceEvents is the host slice as cgroupfs shows it: present, populated
// or not. A unit's own cgroup reads absent.
func sliceEvents(populated bool) CgroupEvents {
	return func(_, unit string) (bool, bool, error) {
		if unit == "" {
			return true, populated, nil
		}
		return false, false, nil
	}
}

// noFlatCgroup is a delegated box with no flat cgroup for any host.
func noFlatCgroup(string) (bool, bool, error) { return false, false, nil }

// sameBoxReady is b as a restarted agent whose startup sweep succeeded:
// the sweep proven, the host's slice present and empty, no flat cgroup.
func sameBoxReady(b *ExecBackend) {
	b.StartupSwept = func() bool { return true }
	b.CgroupEvents = sliceEvents(false)
	b.sameBox.flatEvents = noFlatCgroup
}

func TestSameBoxEmptyNeedsTheNestedProof(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		mod  func(*ExecBackend, *registry.Route)
		want bool
	}{
		{"swept, slice empty", nil, true},
		{"sweep failed", func(b *ExecBackend, _ *registry.Route) { b.StartupSwept = func() bool { return false } }, false},
		{"no sweep wired", func(b *ExecBackend, _ *registry.Route) { b.StartupSwept = nil }, false},
		{"acquired by this process", func(b *ExecBackend, rt *registry.Route) { markAcquiredHere(b, rt.Host) }, false},
		{"slice populated", func(b *ExecBackend, _ *registry.Route) { b.CgroupEvents = sliceEvents(true) }, false},
		{"slice unreadable", func(b *ExecBackend, _ *registry.Route) {
			b.CgroupEvents = func(string, string) (bool, bool, error) { return true, true, errors.New("permission denied") }
		}, false},
		{"flat", func(b *ExecBackend, rt *registry.Route) { flattenRoute(t, b, rt) }, false},
		{"unit-backed", func(_ *ExecBackend, rt *registry.Route) { rt.Backing = registry.BackingUnit }, false},
		{"no control channel", func(b *ExecBackend, _ *registry.Route) { b.Control = nil }, false},
		{"nested gate fails", func(b *ExecBackend, _ *registry.Route) {
			b.NestedOK = func() error { return errors.New("instance control not ready") }
		}, false},
		// The slice gone is empty only beside a flat cgroup proven absent
		// or empty: a process of the host from a flat past would live there.
		{"slice absent", func(b *ExecBackend, _ *registry.Route) {
			b.CgroupEvents = func(string, string) (bool, bool, error) { return false, false, nil }
		}, true},
		{"slice absent, flat cgroup populated", func(b *ExecBackend, _ *registry.Route) {
			b.CgroupEvents = func(string, string) (bool, bool, error) { return false, false, nil }
			b.sameBox.flatEvents = func(string) (bool, bool, error) { return true, true, nil }
		}, false},
		{"flat cgroup present and empty", func(b *ExecBackend, _ *registry.Route) {
			b.sameBox.flatEvents = func(string) (bool, bool, error) { return true, false, nil }
		}, true},
		{"flat cgroup unreadable", func(b *ExecBackend, _ *registry.Route) {
			b.sameBox.flatEvents = func(string) (bool, bool, error) { return true, true, errors.New("permission denied") }
		}, false},
		// Undelegated: the agent has no cgroup subtree, so nothing proves
		// where a flat process of the host would be.
		{"undelegated", func(b *ExecBackend, _ *registry.Route) { b.sameBox.flatEvents, b.Cgroups = nil, nil }, false},
	} {
		b, rt := haBackend(t, "shop.example.com")
		sameBoxReady(b)
		if tc.mod != nil {
			tc.mod(b, &rt)
		}
		before := len(haFixOf(b).fx.Requests())
		ok, err := b.sameBoxEmpty(ctx, rt)()
		if n := len(haFixOf(b).fx.Requests()) - before; n != 0 {
			t.Errorf("%s: the proof made %d S3 requests", tc.name, n)
		}
		if ok != tc.want {
			t.Errorf("%s: %v (%v)", tc.name, ok, err)
		}
		if !ok && err == nil {
			t.Errorf("%s: refused without saying why", tc.name)
		}
	}
}

// Every acquire this process makes puts the host in acquiredHere, an HA
// one and a legacy one alike, and nothing takes it out: a lock this
// process wrote is never taken back on the startup sweep's proof.
func TestAcquireMarksTheHostAcquiredHere(t *testing.T) {
	ctx := context.Background()
	b, rt := haBackend(t, "shop.example.com")
	sameBoxReady(b)
	if ok, err := b.sameBoxEmpty(ctx, rt)(); !ok {
		t.Fatalf("before the acquire: %v", err)
	}
	l, err := b.Acquire(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	releaseHALease(t, l)
	if ok, _ := b.sameBoxEmpty(ctx, rt)(); ok {
		t.Fatal("the same-box proof passed for a host this process acquired")
	}

	lb, lrt := haBackend(t, "legacy.example.com")
	sameBoxReady(lb)
	haFixOf(lb).records[lrt.Host] = haRecord(lrt.Host, false)
	lb.Lifetimes = nil
	ll, err := lb.Acquire(ctx, lrt)
	if err != nil {
		t.Fatal(err)
	}
	releaseHALease(t, ll)
	if ok, _ := lb.sameBoxEmpty(ctx, lrt)(); ok {
		t.Fatal("the same-box proof passed for a host this process acquired legacy")
	}
}

// expireLock is the TTL passing on the HA lock a dead agent left: the
// same lock, expired a minute ago.
func expireLock(t *testing.T, s *haSvc) {
	t.Helper()
	v := s.lockView(t)
	if v.Absent || v.Lock.Release != nil || !v.HAOn() {
		t.Fatalf("the dead agent left %+v", v)
	}
	expired := v.Lock
	expired.ExpiresAt = time.Now().Add(-time.Minute).UTC()
	body, err := json.Marshal(expired)
	if err != nil {
		t.Fatal(err)
	}
	s.fx.PutLock(s.b.Cfg.hibernatePrefix(s.rt.Host), body)
}

// servingUnit replaces s's start with one that keeps the serving socket's
// stop, so the startup sweep can end the app a dead agent left running.
type servingUnit struct {
	mu   sync.Mutex
	stop []func()
}

func (u *servingUnit) sweep() {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, f := range u.stop {
		f()
	}
	u.stop = nil
}

func trackServing(t *testing.T, s *haSvc) *servingUnit {
	t.Helper()
	u := &servingUnit{}
	s.ctl.onStart = func() {
		if err := ensureDB(s.b.pathsFor(s.rt).dbPath); err != nil {
			t.Error(err)
		}
		s.unit.started("inv1")
		stop := serveOK(t, s.rt.Socket)
		u.mu.Lock()
		u.stop = append(u.stop, stop)
		u.mu.Unlock()
	}
	t.Cleanup(u.sweep)
	return u
}

// restartWithSweep is the agent restarted on the same box, after its
// startup sweep: swept, root stopped every instance unit (the dead
// agent's app among them) and proved each one gone, and the host's slice
// reads empty; not swept, the sweep failed and the unit still runs.
func restartWithSweep(t *testing.T, s *haSvc, u *servingUnit, swept bool) *haSvc {
	t.Helper()
	if swept {
		u.sweep()
		s.unit.stopped()
	}
	s2 := s.restart(t)
	s2.b.StartupSwept = func() bool { return swept }
	s2.b.sameBox.flatEvents = noFlatCgroup
	return s2
}

// r3.5, through the service wake path: the agent dies with the host awake
// and its unit outlives it. The restarted agent is refused until its
// startup sweep has proven the unit gone, and then, once the lock has
// expired, takes the host back on this box.
func TestRestartedAgentRetakesNestedHostAfterExpiry(t *testing.T) {
	ctx := context.Background()
	s := haService(t, "shop.example.com")
	u := trackServing(t, s)
	if _, err := s.wakeForTest(ctx); err != nil {
		t.Fatalf("wake: %v", err)
	}
	// The crash: the agent never runs again (abandon: its renewer, its
	// replication and its files publisher stopped and joined, its unit
	// left running), and then its lock's TTL passes.
	s.abandon()
	expireLock(t, s)

	// The sweep failed: the dead agent's unit may still write.
	unproven := restartWithSweep(t, s, u, false)
	_, err := unproven.wakeForTest(ctx)
	var refused *errLeaseRefused
	if !errors.As(err, &refused) || !strings.Contains(refused.reason, hafresh.ReasonSameBoxUnsure) {
		t.Fatalf("woken without the sweep's proof: %v", err)
	}
	if v := s.lockView(t); v.Lock.Owner == "" || !v.Lock.ExpiresAt.Before(time.Now()) {
		t.Fatalf("the refused wake wrote the lock: %+v", v.Lock)
	}

	before := len(lockWriteLogOf(s))
	a2 := restartWithSweep(t, s, u, true)
	e, err := a2.wakeForTest(ctx)
	if err != nil {
		t.Fatalf("same box not recovered: %v", err)
	}
	if e == nil || e.state != actAwake {
		t.Fatalf("no awake entry: %+v", e)
	}
	w := lockWriteLogOf(s)
	if len(w) <= before || !isHAHeld(w[len(w)-1], a2.b.self()) || !s.lockView(t).Lock.ExpiresAt.After(time.Now()) {
		t.Fatal("the restarted agent did not take the host's lock")
	}
}

// F5: the crash model. Once the agent is abandoned, nothing it owns runs:
// the surviving unit goes on writing its database and its files, and no
// request of the dead agent's (a replica upload, a files publish, a lease
// renewal) reaches the store. The lock is left as the agent held it.
func TestAbandonedAgentWritesNothing(t *testing.T) {
	s, _ := haServiceEntry(t, "shop.example.com")
	time.Sleep(1200 * time.Millisecond) // the publisher's first pass has run
	held := s.lockView(t)
	s.abandon()
	n := len(s.fx.Requests())
	dir := filesDirOf(s.b, s.rt)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", s.b.pathsFor(s.rt).dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i := 0; i < 5; i++ { // the surviving unit writes on
		if _, err := db.Exec("insert into t values (?)", i); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "instance.key"), []byte(time.Now().String()), 0o600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	if got := s.fx.Requests()[n:]; len(got) != 0 {
		t.Fatalf("the dead agent kept working: %v", got)
	}
	if v := s.lockView(t); v.ETag != held.ETag || v.Lock.Release != nil {
		t.Fatalf("the dead agent's lock changed: %+v", v.Lock)
	}
}
