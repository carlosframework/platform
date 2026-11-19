package activator

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/schedule"
)

func TestHADutyOwnerTable(t *testing.T) {
	base := DutyInput{HA: true, Host: "shop.example.com", Lifetime: "life", Self: hafresh.Self{Ref: "a", IID: "i-a"}, ViewKnown: true, Eligible: []string{"a"}}
	for _, tc := range []struct {
		name string
		edit func(*DutyInput)
		want DutyDecision
	}{
		{"awake holder", func(i *DutyInput) { i.OwnedAwake = true }, DutyAttempt},
		{"sleeping releaser", func(i *DutyInput) { i.Basis = DutyLocalRelease }, DutyAttempt},
		{"finalized adopter", func(i *DutyInput) { i.Basis = DutyAdopted }, DutyAttempt},
		{"pending import", func(i *DutyInput) { i.Basis = "imported_pending_authority" }, Inspect},
		{"unknown starter", func(i *DutyInput) {}, Inspect},
		{"pre-upgrade releaser", func(i *DutyInput) { i.Eligible = []string{"b"} }, Inspect},
		{"local denied", func(i *DutyInput) { i.LocalDenied = true; i.Basis = DutyAdopted }, Defer},
		{"missing view", func(i *DutyInput) { i.ViewKnown = false }, Inspect},
		{"missing view known local", func(i *DutyInput) { i.ViewKnown = false; i.Basis = DutyLocalRelease }, DutyAttempt},
		{"peer suppressed", func(i *DutyInput) { i.Suppressed = true }, Defer},
		{"HA switch off", func(i *DutyInput) { i.ViewKnown = false; i.Basis = DutyAdopted }, DutyAttempt},
		{"missing lifetime", func(i *DutyInput) { i.Lifetime = "" }, Defer},
		{"legacy local denied", func(i *DutyInput) { i.HA = false; i.LocalDenied = true }, Defer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := base
			tc.edit(&in)
			if got := DecideDuty(in); got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}

func TestHADutySuppressLivePeer(t *testing.T) {
	s := haHeldByB(t)
	snap := boxchoice.WakeSnapshot{Usable: true, Self: "a", Serving: []boxchoice.Candidate{{BoxID: "a"}, {BoxID: "b"}}}
	s.a.SetDutyView(func(registry.Route) boxchoice.WakeSnapshot { return snap })
	attempt := func() {
		_ = s.a.WithDuty(context.Background(), s.rt, func(ctx context.Context) error {
			done, err := s.a.begin(ctx, s.rt, false, nil)
			if done != nil {
				done()
			}
			return err
		})
	}
	for range 20 {
		attempt()
	}
	if n := lockGets(s.b, s.rt); n != 1 {
		t.Fatalf("20 sweeps read lock %d times", n)
	}
	s.a.InvalidateDutyHolder("b", "i-b")
	attempt()
	if n := lockGets(s.b, s.rt); n != 2 {
		t.Fatalf("confirmation reads=%d", n)
	}
	snap.Serving = snap.Serving[:1]
	attempt()
	if n := lockGets(s.b, s.rt); n != 3 {
		t.Fatalf("departure reads=%d", n)
	}
}

func TestHADutyPeerRelease(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	putLockFor(t, s.b, s.rt, markerBody(t, "b", "i-b", haFixOf(s.b).lifetime, 5, true))
	err := s.a.WithDuty(context.Background(), s.rt, func(ctx context.Context) error {
		done, err := s.a.begin(ctx, s.rt, false, nil)
		if done != nil {
			done()
		}
		return err
	})
	if !errors.Is(err, ErrDutyDeferred) || s.wokeHere() {
		t.Fatalf("peer release: err=%v woke=%v", err, s.wokeHere())
	}
}

func TestHADutyTickAge(t *testing.T) {
	now := time.Now()
	if got := DutyForTick(Defer, registry.Timer{Kind: "schedule", DueAt: now.Add(-15*time.Minute + time.Second).Unix()}, now); got != Defer {
		t.Fatal(got)
	}
	if got := DutyForTick(Defer, registry.Timer{Kind: "schedule", DueAt: now.Add(-15 * time.Minute).Unix()}, now); got != AdvanceOldTick {
		t.Fatal(got)
	}
	if got := DutyForTick(Defer, registry.Timer{Kind: "once", DueAt: now.Add(-time.Hour).Unix()}, now); got != Defer {
		t.Fatal(got)
	}
}

func TestHADutyNeverWokenPool(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	peer := ""
	for n := 0; n < 100; n++ {
		ref := fmt.Sprintf("shared-%d", n)
		if win, _ := dutyHRW(s.rt.Host, []string{"a", ref}); win == ref {
			peer = ref
			break
		}
	}
	if peer == "" {
		t.Fatal("no peer winner")
	}
	store := release.NewDirStore(t.TempDir())
	for _, ref := range []string{"a", peer} {
		hosts := map[string]any{}
		if ref == "a" {
			hosts[s.rt.Host] = map[string]any{"role": "home", "account": release.RouteAccount(s.rt), "app": s.rt.App}
		}
		body, _ := json.Marshal(map[string]any{"v": 1, "box": ref, "box_id": "i-" + ref, "eip": "203.0.113.10", "region": "eu-west-1", "placement": "hapair", "data_bucket": "data", "secrets_key_fp": "fp", "generation": time.Now().UTC().Format(time.RFC3339Nano), "capabilities": []string{boxchoice.Capability}, "hibernation_configured": true, "served_pools": []string{""}, "hosts": hosts})
		if _, err := store.Put(context.Background(), "control/edges/"+ref+".json", body, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Put(context.Background(), "control/edge-mesh-key", []byte(strings.Repeat("a", 64)), ""); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CARLOS_REGION_HA", "1")
	e, err := edge.New(s.b.Registry, s.a)
	if err != nil {
		t.Fatal(err)
	}
	edge.WithBoxLabel("a")(e)
	e.EnableStatic(store, ed25519.NewKeyFromSeed(make([]byte, 32)).Public().(ed25519.PublicKey), t.TempDir())
	if e.ArmHomeMap() == nil {
		t.Fatal("no home map")
	}
	snap := e.DutySnapshot(s.rt)
	if !snap.Usable || len(snap.Serving) != 1 || snap.Serving[0].BoxID != "a" {
		t.Fatalf("pool projection: %+v", snap)
	}
	s.a.SetDutyView(e.DutySnapshot)
	delivered := false
	if err := s.a.WithDuty(context.Background(), s.rt, func(context.Context) error { delivered = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if !delivered || !s.wokeHere() {
		t.Fatal("in-pool box did not deliver without a visitor")
	}
}

func TestHADutyBeforeEveryProducer(t *testing.T) {
	for _, producer := range []string{"due", "worker boot", "worker sweep"} {
		t.Run(producer, func(t *testing.T) {
			s := haHeldByB(t)
			// T does not reclassify native sidecars. Exercise the worker wake seam
			// against a born-HA instance to prove its acquire is restricted too.
			switch producer {
			case "due":
				if err := s.b.Registry.Upsert(s.rt); err != nil {
					t.Fatal(err)
				}
				if err := s.b.Registry.SetNextDue(s.rt.Host, time.Now().Add(-time.Second).Unix()); err != nil {
					t.Fatal(err)
				}
				s.a.sweepOnce()
			case "worker boot":
				_ = s.a.WakeWorker(s.rt)
			case "worker sweep":
				s.a.due = &dutyDueStore{Registry: s.b.Registry, always: []registry.Route{s.rt}}
				s.a.sweepOnce()
			}
			waitFor(t, "duty probe", func() bool { return lockGets(s.b, s.rt) == 1 })
			waitFor(t, "refusal settled", func() bool { return !s.a.Owns(s.rt.Host) })
			if s.wokeHere() || s.a.WorkerToken(s.rt.Host) != "" {
				t.Fatal("loser started or minted token")
			}
			if producer == "due" {
				rt, _ := s.b.Registry.Get(s.rt.Host)
				if rt.NextDue == 0 {
					t.Fatal("deferred due wake consumed")
				}
			}
		})
	}
}

type dutyWaitContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *dutyWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestHADutyVisitorCoalescing(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	putLockFor(t, s.b, s.rt, markerBody(t, "b", "i-b", haFixOf(s.b).lifetime, 5, false))
	entered, unblock := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	s.a.SetDutyView(func(registry.Route) boxchoice.WakeSnapshot {
		if calls.Add(1) == 3 {
			close(entered)
			<-unblock
		}
		return boxchoice.WakeSnapshot{}
	})
	bg := make(chan error, 1)
	goTracked(func() {
		bg <- s.a.WithDuty(context.Background(), s.rt, func(context.Context) error { t.Error("losing background callback ran"); return nil })
	})
	<-entered
	visitor := make(chan error, 1)
	vc := &dutyWaitContext{Context: context.Background(), waiting: make(chan struct{})}
	goTracked(func() { _, err := s.wakeForTest(vc); visitor <- err })
	<-vc.waiting // the visitor is waiting on the background entry's ready channel
	close(unblock)
	if err := <-bg; !errors.Is(err, ErrDutyDeferred) {
		t.Fatalf("background=%v", err)
	}
	if err := <-visitor; err != nil {
		t.Fatal(err)
	}
	if !s.a.HoldsAwake(s.rt.Host) {
		t.Fatal("visitor inherited duty refusal")
	}
}

type fakeDutyStore struct {
	reg  *registry.Registry
	mu   sync.Mutex
	rows map[string]DutyState
}

func (s *fakeDutyStore) Get(host string) (*registry.Route, error) { return s.reg.Get(host) }
func (s *fakeDutyStore) HADuty(host, life string) (DutyState, bool, error) {
	d, err := s.LoadDuty(context.Background(), host, life)
	return d, true, err
}
func (s *fakeDutyStore) BindHADuty(context.Context, string, registry.Pair, string, uint64) (bool, error) {
	return false, registry.ErrHAChanged
}
func (s *fakeDutyStore) LoadDuty(_ context.Context, h, l string) (DutyState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rows[h+"/"+l], nil
}
func (s *fakeDutyStore) CompareDuty(_ context.Context, h, l string, rev uint64, n DutyState) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := h + "/" + l
	if s.rows[k].Revision != rev {
		return false, nil
	}
	n.Revision = rev + 1
	s.rows[k] = n
	return true, nil
}

func TestHADutyStoreDeadlineAndLifetime(t *testing.T) {
	s := haHeldByB(t)
	store := &fakeDutyStore{reg: s.b.Registry, rows: map[string]DutyState{}}
	s.a.DutyStore = store
	now := time.Now()
	s.a.now = func() time.Time { return now }
	life := haFixOf(s.b).lifetime
	store.rows[s.rt.Host+"/"+life] = DutyState{Basis: DutyAdopted, NotBefore: now.Add(time.Minute)}
	if d, err := s.a.Duty(context.Background(), s.rt); err != nil || d != Defer {
		t.Fatal(d, err)
	}
	now = now.Add(time.Minute)
	if d, err := s.a.Duty(context.Background(), s.rt); err != nil || d != DutyAttempt {
		t.Fatal(d, err)
	}
	// Advisory state for a retired lifetime cannot authorize the current one.
	delete(store.rows, s.rt.Host+"/"+life)
	store.rows[s.rt.Host+"/old"] = DutyState{Basis: DutyAdopted}
	if d, err := s.a.Duty(context.Background(), s.rt); err != nil || d != Inspect {
		t.Fatal(d, err)
	}
}

func TestHADutySelfReleaseWithoutView(t *testing.T) {
	s, e := haServiceEntry(t, "shop.example.com")
	s.stopForTest(e)
	st, err := s.a.dutyState(context.Background(), s.rt.Host, haFixOf(s.b).lifetime)
	if err != nil || st.Basis != DutyLocalRelease {
		t.Fatalf("release basis=%+v err=%v", st, err)
	}
	// A pre-upgrade/restarted process has no local duty row. It discovers
	// the self marker, regardless of HRW and of the placement switch.
	s.a.duties.mu.Lock()
	clear(s.a.duties.states)
	s.a.duties.mu.Unlock()
	called := false
	if err := s.a.WithDuty(context.Background(), s.rt, func(context.Context) error { called = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("self releaser did not run")
	}
}

type dutyFailedRep struct{ Rep }

func (r dutyFailedRep) Err() error { return errors.New("test lease lost") }
func TestHADutyLeaseLossDuringDelivery(t *testing.T) {
	s, e := haServiceEntry(t, "shop.example.com")
	s.a.mu.Lock()
	original := e.rep
	s.a.mu.Unlock()
	defer func() { s.a.mu.Lock(); e.rep = original; s.a.mu.Unlock() }()
	err := s.a.WithDuty(context.Background(), s.rt, func(context.Context) error {
		s.a.mu.Lock()
		e.rep = dutyFailedRep{original}
		s.a.mu.Unlock()
		return nil
	})
	if !errors.Is(err, ErrDutyDeferred) {
		t.Fatalf("lease loss=%v", err)
	}
}

func TestHADutyVisitorAcquireClearsSuppressionBeforeFailedWake(t *testing.T) {
	s := haHeldByB(t)
	if err := s.a.WithDuty(context.Background(), s.rt, func(context.Context) error { return nil }); !errors.Is(err, ErrDutyDeferred) {
		t.Fatal(err)
	}
	putLockFor(t, s.b, s.rt, markerBody(t, "b", "i-b", haFixOf(s.b).lifetime, 5, false))
	s.failAfterReplicate()
	if _, err := s.wakeForTest(context.Background()); err == nil {
		t.Fatal("wake should fail after acquire")
	}
	st, err := s.a.dutyState(context.Background(), s.rt.Host, haFixOf(s.b).lifetime)
	if err != nil || st.HolderRef != "" || st.Basis != "local-holder" {
		t.Fatalf("stale peer after local acquisition: %+v %v", st, err)
	}
}

type dutyDueStore struct {
	*registry.Registry
	always []registry.Route
}

func (d *dutyDueStore) AlwaysOnWorkers() ([]registry.Route, error) { return d.always, nil }

func TestHADutyStaleLegacyClassification(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = false
	rec := haFixOf(s.b).records[s.rt.Host]
	rec.HA = false
	s.b.Lifetimes = &provision.LifetimeIndex{}
	s.b.Lifetimes.Merge(map[string]provision.Record{s.rt.Host: rec})
	putLockFor(t, s.b, s.rt, markerBody(t, "b", "i-b", haFixOf(s.b).lifetime, 5, false))
	err := s.a.WithDuty(context.Background(), s.rt, func(ctx context.Context) error {
		done, err := s.a.begin(ctx, s.rt, false, nil)
		if done != nil {
			done()
		}
		return err
	})
	if !errors.Is(err, ErrDutyDeferred) || s.wokeHere() {
		t.Fatalf("stale legacy bypass: err=%v woke=%v", err, s.wokeHere())
	}
}

func TestDutyAcquireRestrictionOnlyExpiryEquality(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	now := time.Now().UTC().Truncate(time.Second)
	s.a.now = func() time.Time { return now }
	life := haFixOf(s.b).lifetime
	putLockFor(t, s.b, s.rt, leaseBody(t, hafresh.OwnerFor(hafresh.Self{Ref: "a", IID: "i-a"}, 1, true), now))
	proofs, calls := 0, 0
	p := hafresh.Proofs{LocalEligible: func() bool { return true }, SameBoxEmpty: func() (bool, error) { proofs++; return true, nil }}
	acquire := func() (*lease.Held, error) {
		return lease.AcquireHAForDuty(context.Background(), s.fx.Bucket, s.b.Cfg.hibernatePrefix(s.rt.Host), "", hafresh.Marker{Lifetime: life}, p, func(v hafresh.View) error {
			calls++
			return s.a.allowDuty(context.Background(), s.rt, life, v)
		})
	}
	held, err := acquire()
	if held != nil {
		held.Release(context.Background())
	}
	if !errors.Is(err, ErrDutyDeferred) || proofs != 0 || calls != 1 {
		t.Fatalf("equality: err=%v proofs=%d calls=%d", err, proofs, calls)
	}
	st, err := s.a.dutyState(context.Background(), s.rt.Host, life)
	if err != nil || !st.NotBefore.Equal(now.Add(time.Nanosecond)) {
		t.Fatalf("deadline=%+v err=%v", st, err)
	}
	for _, req := range s.fx.Requests() {
		if strings.HasPrefix(req, "PUT ") {
			t.Fatalf("equality wrote: %s", req)
		}
	}
	now = now.Add(time.Nanosecond)
	held, err = acquire()
	if err != nil {
		t.Fatal(err)
	}
	held.Release(context.Background())
	if proofs != 1 || calls != 2 {
		t.Fatalf("after equality: proofs=%d calls=%d", proofs, calls)
	}
}

func TestHADutyScheduleTokenAfterWake(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	if err := s.b.Registry.Upsert(s.rt); err != nil {
		t.Fatal(err)
	}
	s.a.SetDutyView(func(registry.Route) boxchoice.WakeSnapshot {
		return boxchoice.WakeSnapshot{Usable: true, Self: "a", Serving: []boxchoice.Candidate{{BoxID: "a"}}}
	})
	now := time.Now().Truncate(time.Second)
	timer := registry.Timer{Host: s.rt.Host, Name: "tick", Kind: "schedule", Spec: "every 1h", Path: "/job", NextAt: now.Unix()}
	if err := s.b.Registry.UpsertTimer(timer); err != nil {
		t.Fatal(err)
	}
	var tokens atomic.Int32
	done := make(chan error, 1)
	r := schedule.Runner{Reg: s.b.Registry, Now: func() time.Time { return now }, Token: func(string) (string, error) {
		tokens.Add(1)
		if !s.wokeHere() || !s.a.HoldsAwake(s.rt.Host) {
			t.Error("token minted before restore and start completed")
		}
		return "", errors.New("stop after token ordering check")
	}, WithDuty: func(ctx context.Context, rt registry.Route, work func(context.Context) error) error {
		err := s.a.WithDuty(ctx, rt, work)
		done <- err
		return err
	}}
	r.Tick(context.Background())
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("schedule gate did not finish")
	}
	if tokens.Load() != 1 || lockGets(s.b, s.rt) != 1 {
		t.Fatalf("tokens=%d lock reads=%d", tokens.Load(), lockGets(s.b, s.rt))
	}
}

func TestHADutyLocalDeniedRetainsTick(t *testing.T) {
	s := haHeldByB(t)
	life := haFixOf(s.b).lifetime
	if err := s.a.saveDuty(context.Background(), s.rt.Host, life, DutyState{}, DutyState{Basis: DutyLocalRelease}); err != nil {
		t.Fatal(err)
	}
	s.a.SetDutyView(func(registry.Route) boxchoice.WakeSnapshot { return boxchoice.WakeSnapshot{LocalDenied: true} })
	err := s.a.WithDuty(context.Background(), s.rt, func(context.Context) error { t.Error("denied owner ran"); return nil })
	if !errors.Is(err, ErrDutyDeferred) || errors.Is(err, schedule.ErrDutyNotOwner) || lockGets(s.b, s.rt) != 0 {
		t.Fatalf("err=%v lock reads=%d", err, lockGets(s.b, s.rt))
	}
}

func TestHADutySelfExpiryRetainsTick(t *testing.T) {
	s := haHeldByB(t)
	life := haFixOf(s.b).lifetime
	if err := s.a.saveDuty(context.Background(), s.rt.Host, life, DutyState{}, DutyState{Basis: DutyLocalRelease, HolderRef: "b", HolderIID: "i-b", NotBefore: time.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	err := s.a.WithDuty(context.Background(), s.rt, func(context.Context) error { t.Error("expiry wait ran"); return nil })
	if !errors.Is(err, ErrDutyDeferred) || errors.Is(err, schedule.ErrDutyNotOwner) || lockGets(s.b, s.rt) != 0 {
		t.Fatalf("err=%v lock reads=%d", err, lockGets(s.b, s.rt))
	}
}
