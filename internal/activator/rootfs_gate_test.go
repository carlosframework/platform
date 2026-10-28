package activator

// Rootfs apps Plan 3 Task 7: where a rootfs row may start, and how long its
// wake may take. INV-3 (refuse before the lease), the startup proof, the
// gates off a.mu, the served-never-empty refusal, the placeholder database
// (D7) and the rootfs first-wake budget, over fakeBackend; the production
// composition's half is production_backend_test.go, the real control
// handler's rootfs_admission_test.go, and D7's file rootfsdb_test.go.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rolloutwords"
)

// armRootfsForTest opens a's rootfs admission as a box with the overlap
// scheduler armed and a clean startup sweep would.
func armRootfsForTest(a *Service) {
	a.ArmRootfs()
	a.MarkRootfsSwept()
}

// rootfsStartable is fakeBackend's early rootfs gates: startable's answer,
// nil when unset, counted per host.
func (b *fakeBackend) rootfsStartable(ctx context.Context, rt registry.Route) error {
	b.mu.Lock()
	if b.startableAsks == nil {
		b.startableAsks = map[string]int{}
	}
	b.startableAsks[rt.Host]++
	f := b.startable
	b.mu.Unlock()
	if f == nil {
		return nil
	}
	return f(ctx, rt)
}

// Processes is fakeBackend's ProcessReader, as every production backend
// has one: processes' answer when set, else a build declaring web alone
// (no release is due, so a rootfs wake starts web as it did before Group
// R). Counted.
func (b *fakeBackend) Processes(rt registry.Route, id release.StagedIdentity) (map[string]release.Process, error) {
	b.mu.Lock()
	b.processReads++
	f := b.processes
	b.mu.Unlock()
	if f != nil {
		return f(rt, id)
	}
	return map[string]release.Process{release.ProcessWeb: {Command: []string{"/app/serve"}}}, nil
}

func (b *fakeBackend) processReadCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.processReads
}

func (b *fakeBackend) startableAsked(host string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.startableAsks[host]
}

// PlaceRootfsDB is fakeBackend's D7 placement: counted, in the order log,
// answering placeErr.
func (b *fakeBackend) PlaceRootfsDB(context.Context, registry.Route) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.placeholders++
	b.order = append(b.order, "placeholder")
	return b.placeErr
}

// fakeMarker is fakeBackend's first-boot marker: marked holds the
// bucket's markers, keyed host@incarnation. readErr answers every read,
// confirmErr only the read back after a write; writeErr answers the write,
// and a write with writeLost set leaves nothing at the key.
type fakeMarker struct {
	marked                        map[string]bool
	readErr, confirmErr, writeErr error
	writeLost                     bool
	reads, writes                 int
}

func markerID(rt registry.Route) string {
	return fmt.Sprintf("%s@%d", rt.Host, rt.Incarnation)
}

func (b *fakeBackend) RootfsInitialized(_ context.Context, rt registry.Route) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.marker.reads++
	b.order = append(b.order, "marker-read")
	if b.marker.readErr != nil {
		return false, b.marker.readErr
	}
	if b.marker.writes > 0 && b.marker.confirmErr != nil {
		return false, b.marker.confirmErr
	}
	return b.marker.marked[markerID(rt)], nil
}

func (b *fakeBackend) WriteRootfsMarker(_ context.Context, rt registry.Route) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.marker.writes++
	b.order = append(b.order, "marker-write")
	if !b.marker.writeLost {
		if b.marker.marked == nil {
			b.marker.marked = map[string]bool{}
		}
		b.marker.marked[markerID(rt)] = true
	}
	return b.marker.writeErr
}

// SyncAndWait is a first upload asked of the replica, counted and logged.
func (r *fakeRep) SyncAndWait(context.Context) error {
	r.mu.Lock()
	r.syncs++
	b := r.b
	r.mu.Unlock()
	if b != nil {
		b.record("sync")
	}
	return nil
}

func (r *fakeRep) syncCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.syncs
}

// gateCounts is what a refused wake must not have touched (INV-3).
type gateCounts struct{ acquires, restores, materialized, captures, starts, records int }

func (b *fakeBackend) gateCounts() gateCounts {
	b.mu.Lock()
	defer b.mu.Unlock()
	return gateCounts{acquires: b.acquires, restores: b.restores, materialized: b.ident.materializes, captures: b.ident.captures, starts: b.starts}
}

// rootfsSink is a concurrency-safe EventSink.
type rootfsSink struct {
	mu     sync.Mutex
	events []eventRec
}

func (s *rootfsSink) App(string, string, string, string) {}
func (s *rootfsSink) Event(acct, app, host, level, msg string) {
	s.mu.Lock()
	s.events = append(s.events, eventRec{acct, app, host, level, msg})
	s.mu.Unlock()
}
func (s *rootfsSink) msgs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, e := range s.events {
		out = append(out, e.msg)
	}
	return out
}

// rootfsGateRoute is a hibernating rootfs row of host.
func rootfsGateRoute(host string) registry.Route {
	rt := testRoute(host)
	rt.Runtime = registry.RuntimeRootfsV1
	rt.App, rt.Account = "shop", "acme"
	return rt
}

// gateService is a Service over fakeBackend with generations on, its
// rootfs admission open, a build-state hook that counts its records, and
// an identity capability whose live link would have to be materialized
// (so a wake that got as far as LiveIdentity counts one).
func gateService(t *testing.T) (*Service, *fakeBackend, *rootfsSink, *int) {
	t.Helper()
	a, b, _, _ := testActivator(t, time.Hour)
	a.gens = true
	armRootfsForTest(a)
	sink := &rootfsSink{}
	a.Logs = sink
	records := new(int)
	var rmu sync.Mutex
	a.BeforeExec = func(context.Context, string, string) error { rmu.Lock(); *records++; rmu.Unlock(); return nil }
	b.mu.Lock()
	b.ident.on, b.ident.live, b.ident.materializeTo = true, "", "v1"
	b.mu.Unlock()
	t.Cleanup(func() { a.Shutdown(context.Background()) })
	return a, b, sink, records
}

// dueWake is a wake that did not come through begin (the due sweep's
// shape): an entry made and woken, synchronously here. It returns the
// wake's error.
func dueWake(a *Service, rt registry.Route) error {
	e := &actEntry{host: rt.Host, route: rt, state: actWaking, ready: make(chan struct{})}
	a.mu.Lock()
	a.entries[rt.Host] = e
	a.mu.Unlock()
	a.wake(e)
	return e.err
}

// gateCase is one reason a box refuses a rootfs row.
type gateCase struct {
	name string
	// set shapes the Service, the backend and the row; want is a fragment
	// of the refusal; locked says the cheap half refuses (the backend's
	// gates are never asked).
	set    func(t *testing.T, a *Service, b *fakeBackend, rt *registry.Route)
	want   string
	locked bool
}

// planTwoGate returns a startable answering what the real ExecBackend's
// rootfsGates answers for its own rootfs row once mut has been applied:
// each of Plan 2's reasons, through the real gates.
func planTwoGate(t *testing.T, mut func(eb *ExecBackend, rt *registry.Route)) func(context.Context, registry.Route) error {
	t.Helper()
	eb, _ := newRootfsBackend(t)
	ert := rootfsRoute(eb)
	mut(eb, &ert)
	return func(ctx context.Context, _ registry.Route) error { return eb.rootfsStartable(ctx, ert) }
}

func rootfsGateCases(t *testing.T) []gateCase {
	gate := func(mut func(eb *ExecBackend, rt *registry.Route)) func(*testing.T, *Service, *fakeBackend, *registry.Route) {
		return func(t *testing.T, _ *Service, b *fakeBackend, _ *registry.Route) { b.startable = planTwoGate(t, mut) }
	}
	return []gateCase{
		{"unknown runtime", func(_ *testing.T, _ *Service, _ *fakeBackend, rt *registry.Route) { rt.Runtime = "rootfs-v2" }, "does not know the instance's runtime", true},
		{"generations off", func(_ *testing.T, a *Service, _ *fakeBackend, _ *registry.Route) { a.gens = false }, "overlap scheduler armed", true},
		{"ArmRootfs not called", func(_ *testing.T, a *Service, _ *fakeBackend, _ *registry.Route) { a.rootfsArmed.Store(false) }, "overlap scheduler armed", true},
		{"startup sweep not proven", func(_ *testing.T, a *Service, _ *fakeBackend, _ *registry.Route) { a.rootfsSwept.Store(false) }, "startup sweep did not prove", true},
		{"not nested-ready", gate(func(eb *ExecBackend, _ *registry.Route) {
			eb.NestedOK = func() error { return errors.New("no isolation mounts") }
		}), "no isolation mounts", false},
		{"layout flat", gate(func(eb *ExecBackend, rt *registry.Route) {
			rt.DBPath, rt.Socket = provision.DefaultDBPath(eb.DataDir, rt.Host), filepath.Join(eb.RunDirOverride, rt.Host+".sock")
		}), "nested isolation", false},
		{"layout conflicting", gate(func(eb *ExecBackend, _ *registry.Route) {
			eb.LayoutFacts.Peers = func() ([]registry.Route, error) { return []registry.Route{testRoute("other.example.com")}, nil }
			eb.LayoutFacts.SameID = func(string, string) bool { return true }
		}), "collides with other.example.com", false},
		{"probe not passed", gate(func(eb *ExecBackend, _ *registry.Route) {
			eb.RootfsOK = func(context.Context) error { return errors.New("root-image fail") }
		}), "root-image fail", false},
		{"no probe", gate(func(eb *ExecBackend, _ *registry.Route) { eb.RootfsOK = nil }), "no rootfs probe", false},
		{"placement refused", gate(func(eb *ExecBackend, _ *registry.Route) {
			eb.RootfsPlacement = func(context.Context, registry.Route) error { return errors.New("this box is shared") }
		}), "this box is shared", false},
		{"no placement check", gate(func(eb *ExecBackend, _ *registry.Route) { eb.RootfsPlacement = nil }), "no rootfs placement check", false},
		{"claim switch on", gate(func(eb *ExecBackend, _ *registry.Route) { eb.Cfg.HostWrites.Enabled = true }), "claim", false},
		{"no rootfs control half", gate(func(eb *ExecBackend, _ *registry.Route) { eb.Control = plainControl(eb.Control) }), "cannot start a rootfs instance", false},
	}
}

// INV-3: every reason a box refuses a rootfs row refuses it before the
// lease, through begin (a request, and ServeHTTP's answer) and through
// doWake (a wake that did not come through begin): no Acquire, no
// Restore, no live link materialized or captured, no build state
// recorded, no start, no entry left. Task 8 adds rootfsTick's rows: the
// same row as a resident, three ticks, the refusal recorded once and no
// failure counted.
func TestRootfsRefusalPrecedesTheLease(t *testing.T) {
	for _, c := range rootfsGateCases(t) {
		for _, path := range []string{"begin", "doWake", "ServeHTTP", "rootfsTick"} {
			t.Run(c.name+"/"+path, func(t *testing.T) {
				a, b, _, records := gateService(t)
				rt := rootfsGateRoute("shop.example.com")
				c.set(t, a, b, &rt)
				var err error
				switch path {
				case "begin":
					_, err = a.beginRequest(context.Background(), rt)
				case "doWake":
					err = dueWake(a, rt)
				case "ServeHTTP":
					rec := httptest.NewRecorder()
					a.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://shop.example.com/", nil), rt, okHandler())
					if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "instance failed to wake") {
						t.Fatalf("ServeHTTP = %d %q, want 503 instance failed to wake", rec.Code, rec.Body.String())
					}
					_, err = a.beginRequest(context.Background(), rt) // the error the answer was for
				case "rootfsTick":
					res := rt
					res.Hibernate, res.Status = false, "ready"
					a.residentLister = &fakeResidents{routes: []registry.Route{res}}
					for i := 0; i < 3; i++ {
						tickSettled(t, a)
					}
					st, _ := a.residentOf(rt.Host)
					if !strings.Contains(st.refused, c.want) {
						t.Fatalf("the tick recorded refusal %q, want one saying %q", st.refused, c.want)
					}
					if st.failures != 0 || !st.retryAt.IsZero() || st.starting {
						t.Fatalf("a refused resident's state %+v: a refusal counts no failure", st)
					}
				}
				if path != "rootfsTick" {
					if err == nil || !strings.Contains(err.Error(), c.want) {
						t.Fatalf("err = %v, want a refusal saying %q", err, c.want)
					}
					if !errors.Is(err, errRootfsRefused) || !errors.Is(err, errRootfsNotAdmitted) {
						t.Fatalf("err = %v is not marked a refusal before the lease", err)
					}
					if v := verdictOf(err); v != gateNoOwnership {
						t.Errorf("verdictOf = %d, want gateNoOwnership", v)
					}
				}
				if got := b.gateCounts(); got != (gateCounts{}) {
					t.Fatalf("a refused wake touched %+v; want nothing", got)
				}
				if *records != 0 {
					t.Fatalf("a refused wake recorded %d build states", *records)
				}
				if n := a.entryCount(); n != 0 {
					t.Fatalf("%d entries left; want none", n)
				}
				if asked := b.startableAsked(rt.Host); c.locked && asked != 0 {
					t.Fatalf("the backend's gates were asked %d times for a refusal the locked half makes", asked)
				}
			})
		}
	}
}

// Gens on, ArmRootfs not called: refused, and the member's event is
// RFS-3-C12 with RFS-3-C14, once for many tries; after ArmRootfs it wakes.
func TestRootfsWakeRefusedUnarmed(t *testing.T) {
	a, b, sink, _ := gateService(t)
	a.rootfsArmed.Store(false)
	rt := rootfsGateRoute("shop.example.com")
	for i := 0; i < 3; i++ {
		if _, err := a.beginRequest(context.Background(), rt); !errors.Is(err, errRootfsUnarmed) {
			t.Fatalf("try %d: err = %v, want errRootfsUnarmed", i, err)
		}
		if err := dueWake(a, rt); !errors.Is(err, errRootfsUnarmed) {
			t.Fatalf("due wake %d: err = %v, want errRootfsUnarmed", i, err)
		}
	}
	want := "this box cannot run the instance: overlap swaps are not armed here"
	if got := fmt.Sprintf(rolloutwords.EventRootfsRefused, rolloutwords.RootfsRefusedUnarmed); got != want {
		t.Fatalf("C12 with C14 = %q", got)
	}
	if msgs := sink.msgs(); len(msgs) != 1 || msgs[0] != want {
		t.Fatalf("events %q, want %q once", msgs, want)
	}
	if got := b.gateCounts(); got.acquires != 0 {
		t.Fatalf("an unarmed box took the lease: %+v", got)
	}
	a.ArmRootfs()
	done, err := a.beginRequest(context.Background(), rt)
	if err != nil {
		t.Fatalf("after ArmRootfs: %v", err)
	}
	done()
	if got := b.gateCounts(); got.acquires != 1 || got.starts != 1 {
		t.Fatalf("after ArmRootfs: %+v, want one lease and one start", got)
	}
}

// A binary hibernating row wakes with neither ArmRootfs nor the startup
// proof, and no rootfs gate is asked for it (INV-6).
func TestBinaryWakeNotGated(t *testing.T) {
	a, b, _, _ := testActivator(t, time.Hour)
	a.gens = true
	t.Cleanup(func() { a.Shutdown(context.Background()) })
	rt := testRoute("blog.example.com")
	done, err := a.beginRequest(context.Background(), rt)
	if err != nil {
		t.Fatalf("binary wake: %v", err)
	}
	done()
	if b.acquires != 1 || b.startableAsked(rt.Host) != 0 || b.placeholders != 0 {
		t.Fatalf("acquires %d, gate asks %d, placeholders %d", b.acquires, b.startableAsked(rt.Host), b.placeholders)
	}
}

// An unknown runtime never wakes, however the box is armed, and it is the
// operator's to see: no member event (no member can cause one).
func TestUnknownRuntimeNeverWakes(t *testing.T) {
	a, b, sink, _ := gateService(t)
	rt := rootfsGateRoute("shop.example.com")
	rt.Runtime, rt.Hibernate = "rootfs-v2", true
	if _, err := a.beginRequest(context.Background(), rt); !errors.Is(err, errRuntimeUnknown) {
		t.Fatalf("begin: %v, want errRuntimeUnknown", err)
	}
	if err := dueWake(a, rt); !errors.Is(err, errRuntimeUnknown) {
		t.Fatalf("due wake: %v, want errRuntimeUnknown", err)
	}
	if b.acquires != 0 || b.startableAsked(rt.Host) != 0 {
		t.Fatalf("acquires %d, gate asks %d", b.acquires, b.startableAsked(rt.Host))
	}
	if msgs := sink.msgs(); len(msgs) != 0 {
		t.Fatalf("member events %q, want none", msgs)
	}
	// A sidecar row is a row too.
	sc := testWorkerRoute("bot.example.com")
	sc.Runtime = "rootfs-v2"
	if err := a.WakeWorker(sc); err == nil {
		t.Fatal("an unknown-runtime sidecar woke")
	}
	waitFor(t, "the sidecar's wake to end", func() bool { return a.entryCount() == 0 })
	if b.acquires != 0 {
		t.Fatalf("an unknown-runtime sidecar took the lease")
	}
}

// Review Focus 4: a rootfs row that has served, fresh on restore (no
// database, no replica), never boots empty: RFS-3-C15, nothing started,
// the lease given back, no placeholder.
func TestServedRootfsNeverBootsEmpty(t *testing.T) {
	a, b, sink, _ := gateService(t)
	b.restoreFresh = true
	rt := rootfsGateRoute("shop.example.com")
	rt.GoodVersion = "v1"
	err := dueWake(a, rt)
	if !errors.Is(err, errRootfsReplicaMissing) {
		t.Fatalf("err = %v, want errRootfsReplicaMissing", err)
	}
	if v := verdictOf(err); v != gateNoOwnership {
		t.Errorf("verdictOf = %d: a missing replica is not the build's failure", v)
	}
	if b.starts != 0 || b.releases != 1 || b.placeholders != 0 {
		t.Fatalf("starts %d, releases %d, placeholders %d; want 0, 1, 0", b.starts, b.releases, b.placeholders)
	}
	want := "wake failed: the instance has served before and its database replica is missing, so it was not started with an empty database"
	if msgs := sink.msgs(); len(msgs) != 1 || msgs[0] != want {
		t.Fatalf("events %q, want %q", msgs, want)
	}
}

// The same refusal, read as the placeholder's: a served row never gets one.
func TestServedRootfsPlacesNoPlaceholder(t *testing.T) {
	a, b, _, _ := gateService(t)
	b.restoreFresh = true
	rt := rootfsGateRoute("shop.example.com")
	rt.GoodVersion = "v1"
	if _, err := a.beginRequest(context.Background(), rt); !errors.Is(err, errRootfsReplicaMissing) {
		t.Fatalf("err = %v", err)
	}
	if b.placeholders != 0 {
		t.Fatalf("placeholders %d, want 0", b.placeholders)
	}
}

// A first boot (no good build yet) may boot fresh: the placeholder is
// placed under the lease before the start, no seed runs, and the replica
// is asked for its first upload once, after Replicate.
func TestFirstRootfsWakeMayBootFresh(t *testing.T) {
	a, b, _, _ := gateService(t)
	b.restoreFresh = true
	rt := rootfsGateRoute("shop.example.com")
	done, err := a.beginRequest(context.Background(), rt)
	if err != nil {
		t.Fatalf("first wake: %v", err)
	}
	done()
	if b.starts != 1 || b.seeds != 0 || b.placeholders != 1 {
		t.Fatalf("starts %d, seeds %d, placeholders %d; want 1, 0, 1", b.starts, b.seeds, b.placeholders)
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
	if p, s, y := idx("placeholder"), idx("start"), idx("sync"); p < 0 || s < 0 || y < 0 || !(idx("restore") < p && p < s && s < y) {
		t.Fatalf("order %v: want restore, placeholder, start, then the first sync", ev)
	}
	if n := b.reps[len(b.reps)-1].syncCount(); n != 1 {
		t.Fatalf("SyncAndWait asked %d times, want once", n)
	}
}

// A binary hibernating row that boots fresh places nothing: its seed runs
// as today.
func TestBinaryFreshWakePlacesNothing(t *testing.T) {
	a, b, _, _ := testActivator(t, time.Hour)
	a.gens = true
	t.Cleanup(func() { a.Shutdown(context.Background()) })
	b.restoreFresh = true
	rt := testRoute("blog.example.com")
	rt.Seed = `["seed"]`
	done, err := a.beginRequest(context.Background(), rt)
	if err != nil {
		t.Fatalf("wake: %v", err)
	}
	done()
	if b.placeholders != 0 || b.seeds != 1 {
		t.Fatalf("placeholders %d, seeds %d; want 0, 1", b.placeholders, b.seeds)
	}
	if n := b.reps[len(b.reps)-1].syncCount(); n != 0 {
		t.Fatalf("a binary wake asked for a first upload %d times", n)
	}
}

// noPlacer is a backend with the early gates but no rootfsDBPlacer.
type noPlacer struct{ Backend }

func (noPlacer) rootfsStartable(context.Context, registry.Route) error { return nil }

// A placement that fails starts nothing and gives the lease back; so does
// a backend that cannot place one (errNoRootfsDB).
func TestRootfsPlaceholderFailureStartsNothing(t *testing.T) {
	t.Run("placement fails", func(t *testing.T) {
		a, b, _, _ := gateService(t)
		b.restoreFresh = true
		b.placeErr = errors.New("disk full")
		err := dueWake(a, rootfsGateRoute("shop.example.com"))
		if err == nil || !strings.Contains(err.Error(), "disk full") {
			t.Fatalf("err = %v", err)
		}
		if v := verdictOf(err); v != gateNoOwnership {
			t.Errorf("verdictOf = %d, want gateNoOwnership", v)
		}
		if b.starts != 0 || b.releases != 1 {
			t.Fatalf("starts %d, releases %d; want 0, 1", b.starts, b.releases)
		}
	})
	t.Run("no placer", func(t *testing.T) {
		a, b, _, _ := gateService(t)
		b.restoreFresh = true
		a.backend = noPlacer{b}
		err := dueWake(a, rootfsGateRoute("shop.example.com"))
		if !errors.Is(err, errNoRootfsDB) {
			t.Fatalf("err = %v, want errNoRootfsDB", err)
		}
		if b.starts != 0 || b.releases != 1 || b.acquires != 1 {
			t.Fatalf("acquires %d, starts %d, releases %d; want 1, 0, 1", b.acquires, b.starts, b.releases)
		}
	})
}

// [Astra R1 8] The backend's gates run off a.mu and are shared per host:
// while host A's gate is blocked, a request to binary host B and to awake
// rootfs host C complete; C's requests never ask the gates; twenty cold
// requests to A ask them once and coalesce on one wake; and Shutdown is
// not held up by A's gate, which ends with the service's lifetime.
func TestRootfsGatesRunOffTheLock(t *testing.T) {
	// Every host starts from a staged identity (gateService's): a rootfs
	// row with none refuses (Group R [pf R3.6]).
	a, b, _, _ := gateService(t)
	hostA, hostB, hostC := "a.example.com", "blog.example.com", "c.example.com"
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	b.startable = func(ctx context.Context, rt registry.Route) error {
		if rt.Host != hostA {
			return nil
		}
		once.Do(func() { close(entered) })
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	arrangeAwake(t, a, rootfsGateRoute(hostC))
	asksC := b.startableAsked(hostC)

	const n = 20
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			done, err := a.beginRequest(ctx, rootfsGateRoute(hostA))
			if err == nil {
				done()
			}
			errs <- err
		}()
	}
	<-entered
	for _, rt := range []registry.Route{testRoute(hostB), rootfsGateRoute(hostC)} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		done, err := a.beginRequest(ctx, rt)
		cancel()
		if err != nil {
			t.Fatalf("%s while A's gate is blocked: %v", rt.Host, err)
		}
		done()
	}
	if got := b.startableAsked(hostC); got != asksC {
		t.Fatalf("awake host C's request asked the gates (%d -> %d)", asksC, got)
	}
	waitFor(t, "every request to A to join the one ask", func() bool { return a.rootfsGateWaiters(hostA) == n })
	close(release)
	for i := 0; i < n; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("a request to A: %v", err)
		}
	}
	if got := b.startableAsked(hostA); got != 1 {
		t.Fatalf("twenty cold requests asked A's gates %d times, want once", got)
	}
	if got := b.gateCounts(); got.acquires != 3 {
		t.Fatalf("acquires %d, want one per host", got.acquires)
	}

	t.Run("shutdown", func(t *testing.T) {
		a, b, _, _ := gateService(t)
		entered := make(chan struct{})
		var once sync.Once
		b.startable = func(ctx context.Context, rt registry.Route) error {
			once.Do(func() { close(entered) })
			<-ctx.Done()
			return ctx.Err()
		}
		res := make(chan error, 1)
		go func() {
			_, err := a.beginRequest(context.Background(), rootfsGateRoute(hostA))
			res <- err
		}()
		<-entered
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		began := time.Now()
		a.Shutdown(ctx)
		if took := time.Since(began); took > time.Second {
			t.Fatalf("Shutdown took %s behind a blocked rootfs gate", took)
		}
		select {
		case err := <-res:
			if err == nil {
				t.Fatal("a request whose gate ended with the service woke")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("the request behind the gate did not end with the service")
		}
		if b.acquires != 0 {
			t.Fatalf("acquires %d after shutdown", b.acquires)
		}
	})
}

// rootfsGateWaiters is how many callers wait on host's ask in flight.
func (a *Service) rootfsGateWaiters(host string) int {
	a.rootfsGateMu.Lock()
	defer a.rootfsGateMu.Unlock()
	n := 0
	for _, r := range a.rootfsGateRuns {
		if r.host == host {
			n += r.waiters
		}
	}
	return n
}

// The first-wake budget is the row's own: a rootfs row's health bound plus
// the kill reserve, the binary 55 s otherwise.
func TestFirstWakeBudgetIsTheRowsBound(t *testing.T) {
	if got := firstWakeBudgetFor(testRoute("blog.example.com")); got != firstWakeBudget {
		t.Fatalf("binary budget %s, want %s", got, firstWakeBudget)
	}
	if got, want := firstWakeBudgetFor(rootfsGateRoute("shop.example.com")), rootfsHealthTimeout+firstWakeKillReserve; got != want || want != 145*time.Second {
		t.Fatalf("rootfs budget %s, want %s (145 s)", got, want)
	}
}

// A rootfs build's planned first wake is judged on the rootfs bound, and
// its waiters wait that long: with a binary first-wake budget of 600 ms
// (B's window 300 ms, the waiters' 600 ms) and a rootfs bound of 2 s, a
// rootfs B that answers at 900 ms serves, and the request that woke it is
// answered.
func TestRootfsPlannedFirstWakeGetsTheRootfsBudget(t *testing.T) {
	shrinkHealthBounds(t, 300*time.Millisecond, 2*time.Second, 100*time.Millisecond)
	ob, or, ow := firstWakeBudget, firstWakeKillReserve, wakeWaitBound
	firstWakeBudget, firstWakeKillReserve, wakeWaitBound = 600*time.Millisecond, 300*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { firstWakeBudget, firstWakeKillReserve, wakeWaitBound = ob, or, ow })
	lb, ctl := newRootfsLaunch(t, &fakeSwapBackend{fakeBackend: &fakeBackend{}})
	next, good := stagedRootfsIdentity(t, lb.eb, "v2"), stagedRootfsIdentity(t, lb.eb, "v3")
	ctl.setServe(serveVersions(t, lb.eb, lb.rt, 900*time.Millisecond, "v2", "v3"))
	a, rt, evs := rootfsPlanned(t, lb, WakePlan{Boot: next, Mode: ModeOverlap, FirstWake: true, Fallback: &good}, registry.RuntimeRootfsV1)
	done, err := a.beginRequest(context.Background(), rt)
	if err != nil {
		t.Fatalf("the planned wake: %v; calls:\n%s", err, ctl.joined())
	}
	done()
	if g, _ := a.genStateForTest(rt.Host); g.Build != "v2" {
		t.Fatalf("serving %+v, want B", g)
	}
	evs.wait(t, GenHealthy)
}

// routeTable is a RouteLookup whose rows the test sets.
type routeTable struct {
	mu   sync.Mutex
	rows map[string]registry.Route
}

func (r *routeTable) Get(host string) (*registry.Route, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rt, ok := r.rows[host]
	if !ok {
		return nil, nil
	}
	return &rt, nil
}

// [Astra Task 7 R1 1, INV-3] Admission authorizes the row whose storage is
// touched: begin admits the edge's cached nested rootfs row, but the
// registry's current row for the host has foreign paths (wakeRouteChanged
// lets DBPath and Socket move). doWake's refresh swaps in the current row,
// and the admission judges it afresh before Acquire: refused (it is not
// nested), with no lease and no restore.
func TestAdmissionFollowsTheRefreshedRow(t *testing.T) {
	eb, _ := newRootfsBackend(t)
	cached := rootfsRoute(eb)
	current := cached
	current.Socket = filepath.Join(eb.RunDirOverride, "elsewhere.sock")
	a, b, _, _ := gateService(t)
	var mu sync.Mutex
	judged := map[string]int{}
	b.startable = func(ctx context.Context, rt registry.Route) error {
		mu.Lock()
		judged[rt.Socket]++
		mu.Unlock()
		return eb.rootfsStartable(ctx, rt)
	}
	a.Routes = &routeTable{rows: map[string]registry.Route{current.Host: current}}
	_, err := a.beginRequest(context.Background(), cached)
	if err == nil || !errors.Is(err, errRootfsNotAdmitted) || !strings.Contains(err.Error(), "nested isolation") {
		t.Fatalf("wake = %v, want the current (foreign) row refused before the lease", err)
	}
	if got := b.gateCounts(); got.acquires != 0 || got.restores != 0 {
		t.Fatalf("the refreshed row reached the lease: %+v", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if judged[cached.Socket] != 1 || judged[current.Socket] != 1 {
		t.Fatalf("rows judged %v: want the cached row once (begin) and the current row once (doWake)", judged)
	}
}

// Two different rows of one host checked at once are asked apart, each
// getting its own answer: the shared ask is keyed by the row, not the host.
func TestRootfsGatesAreSharedPerRowNotPerHost(t *testing.T) {
	eb, _ := newRootfsBackend(t)
	nested := rootfsRoute(eb)
	foreign := nested
	foreign.Socket = filepath.Join(eb.RunDirOverride, "elsewhere.sock")
	a, b, _, _ := gateService(t)
	release := make(chan struct{})
	var mu sync.Mutex
	asked := 0
	b.startable = func(ctx context.Context, rt registry.Route) error {
		mu.Lock()
		asked++
		mu.Unlock()
		<-release
		return eb.rootfsStartable(ctx, rt)
	}
	res := make(map[string]chan error)
	for _, rt := range []registry.Route{nested, foreign} {
		ch := make(chan error, 1)
		res[rt.Socket] = ch
		go func(rt registry.Route) { ch <- a.rootfsStartRefusal(context.Background(), rt) }(rt)
	}
	waitFor(t, "both rows to be asked", func() bool { mu.Lock(); defer mu.Unlock(); return asked == 2 })
	close(release)
	if err := <-res[nested.Socket]; err != nil {
		t.Fatalf("the nested row: %v", err)
	}
	if err := <-res[foreign.Socket]; err == nil || !strings.Contains(err.Error(), "nested isolation") {
		t.Fatalf("the foreign row took the nested row's answer: %v", err)
	}
}

// [Astra Task 7 R1 3, Astra R3 P1 1] Through Service.Start: the sweeper's
// own due wake of a rootfs row blocks in the backend's gate, yet the
// sweeper keeps sweeping and an unrelated binary request is served; then
// Shutdown, with a short deadline, ends the blocked gate (the service's
// lifetime) and the wake behind it, and nothing took the rootfs row's
// lease.
func TestRootfsGateNeverHoldsTheSweeper(t *testing.T) {
	a, b, clk, reg := testActivator(t, 400*time.Millisecond)
	a.gens = true
	armRootfsForTest(a)
	rt := rootfsGateRoute("a.example.com")
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetNextDue(rt.Host, clk.now().Add(-time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	ended := make(chan error, 1)
	var once sync.Once
	b.startable = func(ctx context.Context, got registry.Route) error {
		once.Do(func() { close(entered) })
		<-ctx.Done()
		ended <- ctx.Err()
		return ctx.Err()
	}
	a.Start()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the sweeper never due-woke the rootfs row")
	}
	for i := 0; i < 3; i++ {
		last := a.LastSweep()
		waitFor(t, "the sweeper to sweep past the blocked gate", func() bool { return a.LastSweep().After(last) })
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	done, err := a.beginRequest(ctx, testRoute("blog.example.com"))
	cancel()
	if err != nil {
		t.Fatalf("an unrelated request while the gate is blocked: %v", err)
	}
	done()
	sctx, scancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer scancel()
	began := time.Now()
	a.Shutdown(sctx)
	if took := time.Since(began); took > time.Second {
		t.Fatalf("Shutdown took %s behind a blocked rootfs gate", took)
	}
	select {
	case err := <-ended:
		if err == nil {
			t.Fatal("the gate ended without its context ending")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Shutdown did not end the blocked gate")
	}
	waitFor(t, "the rootfs wake to end", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.entries[rt.Host] == nil
	})
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.startedRoutes) != 1 || b.startedRoutes[0].Host != "blog.example.com" || b.acquires != 1 {
		t.Fatalf("acquires %d, starts %v: only the binary request may have taken a lease", b.acquires, b.startedRoutes)
	}
}

// seqTable answers each Get with the next row of its list (the last one
// from then on): a registry row that changes between two reads of one
// wake.
type seqTable struct {
	mu   sync.Mutex
	rows []registry.Route
}

func (s *seqTable) Get(string) (*registry.Route, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rt := s.rows[0]
	if len(s.rows) > 1 {
		s.rows = s.rows[1:]
	}
	return &rt, nil
}

// The same through the held wake's second read (step 0.65): the row is
// nested at step 0's refresh, so the cheap re-check passes, and foreign at
// the re-read after the wait for root. Step 0.66 admits the re-read row in
// full right after the re-read: before the planner (whose production form
// may materialize a build), so the refused row is never planned,
// materialized or leased.
func TestAdmissionFollowsTheHeldWakesReread(t *testing.T) {
	eb, _ := newRootfsBackend(t)
	nested := rootfsRoute(eb)
	foreign := nested
	foreign.Socket = filepath.Join(eb.RunDirOverride, "elsewhere.sock")
	a, b, _, _ := gateService(t)
	b.mu.Lock()
	b.ident.live = "v1"
	b.mu.Unlock()
	a.HeldTarget = func(string) HeldWake { return HeldWake{Held: true, Target: "v1"} }
	b.startable = func(ctx context.Context, rt registry.Route) error { return eb.rootfsStartable(ctx, rt) }
	a.Routes = &seqTable{rows: []registry.Route{nested, foreign}}
	var pmu sync.Mutex
	planned := 0
	a.Planner = func(context.Context, registry.Route) WakePlan {
		pmu.Lock()
		planned++
		pmu.Unlock()
		b.mu.Lock()
		b.ident.materializes++ // the production planner's Materialize for a Version "" row
		b.mu.Unlock()
		return WakePlan{}
	}
	_, err := a.beginRequest(context.Background(), nested)
	if err == nil || !errors.Is(err, errRootfsNotAdmitted) || !strings.Contains(err.Error(), "nested isolation") {
		t.Fatalf("wake = %v, want the re-read (foreign) row refused before the lease", err)
	}
	if got := b.gateCounts(); got.acquires != 0 || got.restores != 0 || got.materialized != 0 {
		t.Fatalf("the re-read row reached the planner's materialization or the lease: %+v", got)
	}
	pmu.Lock()
	defer pmu.Unlock()
	if planned != 0 {
		t.Fatalf("the refused row was planned %d times", planned)
	}
}
