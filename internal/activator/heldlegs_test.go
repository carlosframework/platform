package activator

import (
	"context"
	"errors"
	"runtime/pprof"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/registry"
)

// Held legs (edge-held streams spec §3.2, §3.5): the activator admits every
// upstream leg of a held stream, registers it against the entry and the
// generation it was admitted on, and cancels it synchronously with the stop
// or the generation switch that would otherwise leave it running.

func heldEntry(a *Service, host string) *actEntry {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.entries[host]
}

func heldLegCount(a *Service, host string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.entries[host]; e != nil {
		return len(e.heldLegs)
	}
	return 0
}

func TestAdmitHeldLegAsleepRefusesWithoutWake(t *testing.T) {
	t.Parallel()
	a, b, _, _ := testActivator(t, time.Hour)
	leg, err := a.AdmitHeldLeg(t.Context(), testRoute("shop.example.com"))
	if !errors.Is(err, ErrHeldAsleep) || leg != nil {
		t.Fatalf("AdmitHeldLeg asleep = %v, %v; want ErrHeldAsleep", leg, err)
	}
	if _, _, starts := b.counts(); starts != 0 {
		t.Fatalf("starts = %d, want 0: a held leg woke the host", starts)
	}
	if a.entryCount() != 0 {
		t.Fatal("a held leg created an entry")
	}
}

func TestAdmitHeldLegAwakeNoActivity(t *testing.T) {
	t.Parallel()
	a, _, clk, _ := testActivator(t, time.Hour)
	rt := testRoute("shop.example.com")
	arrangeAwake(t, a, rt)
	clk.advance(5 * time.Second)
	a.mu.Lock()
	e := a.entries[rt.Host]
	inflight, last := e.inflight, e.lastActive
	a.mu.Unlock()

	leg, err := a.AdmitHeldLeg(t.Context(), rt)
	if err != nil {
		t.Fatalf("AdmitHeldLeg awake: %v", err)
	}
	if leg.Context().Err() != nil {
		t.Fatalf("an admitted leg's context is already done: %v", leg.Context().Err())
	}
	a.mu.Lock()
	gotInflight, gotLast, n := e.inflight, e.lastActive, len(e.heldLegs)
	a.mu.Unlock()
	if gotInflight != inflight || !gotLast.Equal(last) {
		t.Fatalf("held leg touched activity: inflight %d->%d lastActive %v->%v", inflight, gotInflight, last, gotLast)
	}
	if n != 1 {
		t.Fatalf("registered legs = %d, want 1", n)
	}
	leg.Done()
	if n := heldLegCount(a, rt.Host); n != 0 {
		t.Fatalf("registered legs after Done = %d, want 0", n)
	}
	leg.Done() // idempotent
}

func TestBeginStopCancelsHeldLegsBeforeStop(t *testing.T) {
	t.Parallel()
	a, b, clk, _ := testActivator(t, 10*time.Second)
	rt := testRoute("shop.example.com")
	arrangeAwake(t, a, rt)
	leg, err := a.AdmitHeldLeg(t.Context(), rt)
	if err != nil {
		t.Fatalf("AdmitHeldLeg: %v", err)
	}
	b.mu.Lock()
	p := b.procs[0]
	b.mu.Unlock()
	var mu sync.Mutex
	var atStop error
	stopped := false
	p.mu.Lock()
	p.onStopEnter = func() {
		mu.Lock()
		atStop, stopped = leg.Context().Err(), true
		mu.Unlock()
	}
	p.mu.Unlock()

	clk.advance(11 * time.Second)
	a.sweepOnce()
	waitFor(t, "hibernation", func() bool { return a.entryCount() == 0 })
	mu.Lock()
	defer mu.Unlock()
	if !stopped {
		t.Fatal("the process was never stopped")
	}
	if !errors.Is(atStop, context.Canceled) {
		t.Fatalf("leg context at Proc.Stop = %v, want context.Canceled", atStop)
	}
}

func TestAdmitHeldLegAfterStopRefused(t *testing.T) {
	t.Parallel()
	a, b, _, _ := testActivator(t, time.Hour)
	rt := testRoute("shop.example.com")
	arrangeAwake(t, a, rt)
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	b.mu.Lock()
	p := b.procs[0]
	b.mu.Unlock()
	p.mu.Lock()
	p.stopGate = gate
	p.mu.Unlock()
	a.mu.Lock()
	a.beginStopLocked(a.entries[rt.Host], StopIdle)
	a.mu.Unlock()
	if leg, err := a.AdmitHeldLeg(t.Context(), rt); !errors.Is(err, ErrHeldAsleep) || leg != nil {
		t.Fatalf("AdmitHeldLeg on a stopping host = %v, %v; want ErrHeldAsleep", leg, err)
	}
}

func TestHeldAdmissibleMatchesAdmit(t *testing.T) {
	t.Parallel()
	const host = "shop.example.com"
	closed := make(chan struct{})
	close(closed)
	cases := []struct {
		name    string
		awake   bool                                           // wake the host first
		startup <-chan struct{}                                // a.Startup, set before any wake
		after   func(t *testing.T, a *Service, b *fakeBackend) // arrange the state
		// waits: the host is woken, then a.Startup is replaced by a gate
		// only the test closes, so AdmitHeldLeg can admit only by waiting.
		waits bool
		want  bool
	}{
		{name: "asleep"},
		{name: "awake", awake: true, want: true},
		{name: "stopping", awake: true, after: func(t *testing.T, a *Service, b *fakeBackend) {
			gate := make(chan struct{})
			t.Cleanup(func() { close(gate) })
			b.mu.Lock()
			p := b.procs[0]
			b.mu.Unlock()
			p.mu.Lock()
			p.stopGate = gate
			p.mu.Unlock()
			a.mu.Lock()
			a.beginStopLocked(a.entries[host], StopIdle)
			a.mu.Unlock()
		}},
		{name: "fenced", awake: true, after: func(t *testing.T, a *Service, _ *fakeBackend) {
			a.mu.Lock()
			if a.fences == nil {
				a.fences = map[string]uint64{}
			}
			a.fences[host] = 7
			a.mu.Unlock()
		}},
		{name: "probeHeld", awake: true, after: func(t *testing.T, a *Service, _ *fakeBackend) {
			a.mu.Lock()
			a.entries[host].probeHeld = true
			a.mu.Unlock()
		}},
		{name: "replica error", awake: true, after: func(t *testing.T, a *Service, b *fakeBackend) {
			b.mu.Lock()
			r := b.reps[0]
			b.mu.Unlock()
			r.setErr(errors.New("lease lost"))
		}},
		{name: "proc exited", awake: true, after: func(t *testing.T, a *Service, b *fakeBackend) {
			b.mu.Lock()
			p := b.procs[0]
			b.mu.Unlock()
			p.mu.Lock()
			p.dead = true
			p.mu.Unlock()
		}},
		{name: "shutting down", awake: true, after: func(t *testing.T, a *Service, _ *fakeBackend) {
			a.mu.Lock()
			a.shuttingDown = true
			a.mu.Unlock()
		}},
		{name: "Startup nil", awake: true, want: true},
		{name: "Startup closed", awake: true, startup: closed, want: true},
		// Woken before the gate was set; the gate is not yet closed.
		{name: "Startup open", awake: true, waits: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			a, b, _, _ := testActivator(t, time.Hour)
			if c.startup != nil {
				a.Startup = c.startup
			}
			rt := testRoute(host)
			if c.awake {
				arrangeAwake(t, a, rt)
			}
			if c.after != nil {
				c.after(t, a, b)
			}
			var gate chan struct{}
			if c.waits {
				gate = make(chan struct{})
				a.Startup = gate
			}
			admissible := a.HeldAdmissible(host)
			type result struct {
				leg edge.HeldLeg
				err error
			}
			resC := make(chan result, 1)
			label := pprof.Labels("heldadmit", c.name)
			go pprof.Do(t.Context(), label, func(ctx context.Context) {
				leg, err := a.AdmitHeldLeg(ctx, rt)
				resC <- result{leg, err}
			})
			// Admitted without waiting: every gate this case could wait on
			// stays shut until the call has returned, so a call that
			// returns a leg here did not wait for one. The bound only ends
			// a call that waits for ever; it classifies nothing.
			var res result
			waited := false
			if c.waits {
				// Observe the call parked in awaitStartup's select while
				// the gate is shut. It cannot return before the gate
				// opens, so this is reached only if it really waits; a
				// call that skips the wait returns and fails here.
				deadline := time.Now().Add(30 * time.Second)
				for !waited {
					select {
					case r := <-resC:
						t.Fatalf("AdmitHeldLeg returned %v, %v with the startup gate shut; it did not wait", r.leg, r.err)
					default:
					}
					waited = parkedInAwaitStartup(c.name)
					if !waited {
						if time.Now().After(deadline) {
							t.Fatalf("AdmitHeldLeg never parked in awaitStartup within 30s")
						}
						time.Sleep(time.Millisecond)
					}
				}
				close(gate)
				res = <-resC
				// It returned only once the test opened the gate, with a
				// leg: it waited, so it was not admitted without waiting.
				if res.err != nil || res.leg == nil {
					t.Errorf("AdmitHeldLeg after the startup gate opened = %v, %v; want a leg", res.leg, res.err)
				}
			} else {
				select {
				case res = <-resC:
				case <-time.After(30 * time.Second):
					t.Fatalf("AdmitHeldLeg still waiting after 30s with every gate shut")
				}
			}
			if res.leg != nil {
				defer res.leg.Done()
			}
			admitted := !waited && res.err == nil
			if admissible != c.want {
				t.Errorf("HeldAdmissible = %v, want %v", admissible, c.want)
			}
			if admissible != admitted {
				t.Errorf("HeldAdmissible = %v but AdmitHeldLeg = %v (waited for a gate: %v)", admissible, res.err, waited)
			}
			if res.err != nil && res.leg != nil {
				t.Errorf("a refused admission returned a leg")
			}
		})
	}
}

// parkedInAwaitStartup reports whether a goroutine labelled heldadmit=name
// is inside awaitStartup, blocked on the shut gate, read from the goroutine profile.
func parkedInAwaitStartup(name string) bool {
	var buf strings.Builder
	if err := pprof.Lookup("goroutine").WriteTo(&buf, 1); err != nil {
		return false
	}
	want := `# labels: {"heldadmit":"` + name + `"}`
	for _, block := range strings.Split(buf.String(), "\n\n") {
		if !strings.Contains(block, want) {
			continue
		}
		// The profile hides runtime frames, so a goroutine parked in the
		// select shows awaitStartup as its innermost frame. With the gate
		// shut and the context and deadline unfired, it can only leave by
		// the gate opening.
		for _, line := range strings.Split(block, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "#\t") {
				return strings.Contains(line, "activator.(*Service).awaitStartup+")
			}
		}
	}
	return false
}

func TestAdmitHeldLegCancelledContext(t *testing.T) {
	t.Parallel()
	a, _, _, _ := testActivator(t, time.Hour)
	rt := testRoute("shop.example.com")
	arrangeAwake(t, a, rt)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	leg, err := a.AdmitHeldLeg(ctx, rt)
	if !errors.Is(err, context.Canceled) || leg != nil {
		t.Fatalf("AdmitHeldLeg with a cancelled context = %v, %v; want context.Canceled", leg, err)
	}
	if n := heldLegCount(a, rt.Host); n != 0 {
		t.Fatalf("registered legs = %d, want 0", n)
	}
}

func TestInstallProcCancelsPreviousGenLegs(t *testing.T) {
	t.Parallel()
	a, b, _, _ := testActivator(t, time.Hour)
	a.gens = true
	rt := testRoute("shop.example.com")
	arrangeAwake(t, a, rt)
	old, err := a.AdmitHeldLeg(t.Context(), rt)
	if err != nil {
		t.Fatalf("AdmitHeldLeg on N: %v", err)
	}
	defer old.Done()

	a.mu.Lock()
	e := a.entries[rt.Host]
	n := e.gen.N
	succ := Gen{N: nextGen(), Socket: e.gen.Socket, Control: e.gen.Control}
	a.installProcLocked(e, nil, &fakeProc{label: "instance", rec: b}, succ)
	a.mu.Unlock()
	if n == 0 || succ.N == n {
		t.Fatalf("generations: old %d, successor %d", n, succ.N)
	}
	if !errors.Is(old.Context().Err(), context.Canceled) {
		t.Fatalf("leg on generation %d after the switch: %v, want context.Canceled", n, old.Context().Err())
	}

	fresh, err := a.AdmitHeldLeg(t.Context(), rt)
	if err != nil {
		t.Fatalf("AdmitHeldLeg on N+1: %v", err)
	}
	defer fresh.Done()
	if fresh.Context().Err() != nil {
		t.Fatalf("a leg admitted after the switch is cancelled: %v", fresh.Context().Err())
	}
	got := fresh.(*heldLeg).gen
	if got != succ.N {
		t.Fatalf("fresh leg registered on generation %d, want %d", got, succ.N)
	}

	// Re-installing the same generation (a worker's respawn under its
	// number) does not cancel that generation's legs.
	a.mu.Lock()
	a.installProcLocked(e, nil, e.proc, succ)
	a.mu.Unlock()
	if fresh.Context().Err() != nil {
		t.Fatalf("same-generation install cancelled its legs: %v", fresh.Context().Err())
	}
}

func TestEntryRemovalCancelsHeldLegs(t *testing.T) {
	t.Parallel()
	obs := probeObserved(probeClaim(hostclaim.KindRestoring, hostclaim.PhaseProbing, "box"))
	a, _, _ := probeService(t, obs)
	p := probePolicy(probeInputs())
	e := &actEntry{host: probeHost, route: registry.Route{Host: probeHost}, state: actWaking, ready: make(chan struct{}), recoveryPolicy: &p, probeHeld: true}
	a.mu.Lock()
	a.entries[probeHost] = e
	// No admission reaches a waking probe entry; the leg is registered
	// directly to pin the removal site's cancellation.
	leg := a.registerHeldLegLocked(e, t.Context())
	a.mu.Unlock()
	if err := a.finishRecoveryProbe(e, 0, nil, errors.New("probe failed")); err == nil {
		t.Fatal("finishRecoveryProbe with a failure answered nil")
	}
	if a.Owns(probeHost) {
		t.Fatal("the failed probe's entry was kept")
	}
	if !errors.Is(leg.Context().Err(), context.Canceled) {
		t.Fatalf("leg on a removed entry: %v, want context.Canceled", leg.Context().Err())
	}
}

func TestHeldWakeHookFires(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var got []string
	hook := func(host string) {
		mu.Lock()
		got = append(got, host)
		mu.Unlock()
	}
	seen := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got...)
	}
	count := func(host string) int {
		n := 0
		for _, h := range seen() {
			if h == host {
				n++
			}
		}
		return n
	}

	// A completed wake.
	a, _, _, _ := testActivator(t, time.Hour)
	a.SetHeldWakeHook(hook)
	rt := testRoute("shop.example.com")
	arrangeAwake(t, a, rt)
	// The wake closes e.ready before it calls the hook, so the request
	// that woke the host can return first: wait, bounded, for the call.
	waitFor(t, "the wake's hook call", func() bool { return len(seen()) > 0 })
	if h := seen()[0]; h != rt.Host {
		t.Fatalf("wake: hook saw %q first, want %q", h, rt.Host)
	}
	if n := count(rt.Host); n != 1 {
		t.Fatalf("wake: hook saw %s %d times (%v), want 1", rt.Host, n, seen())
	}

	// A fence lift.
	const fenced = "fenced.example.com"
	a.mu.Lock()
	if a.fences == nil {
		a.fences = map[string]uint64{}
	}
	a.fences[fenced] = 5
	a.mu.Unlock()
	if !a.LiftFence(fenced, 5) {
		t.Fatal("LiftFence lifted nothing")
	}
	if n := count(fenced); n != 1 {
		t.Fatalf("fence lift: hook saw %s %d times (%v), want 1", fenced, n, seen())
	}
	// A lift that lifts nothing says nothing.
	if a.LiftFence(fenced, 5) {
		t.Fatal("LiftFence lifted twice")
	}
	if n := count(fenced); n != 1 {
		t.Fatalf("a no-op lift fired the hook: %v", seen())
	}

	// A recovery probe's release.
	obs := probeObserved(probeClaim(hostclaim.KindRestoring, hostclaim.PhaseProbing, "box"))
	admitted := probeAdmitted(obs)
	opened := probeAdmitted(obs)
	oc := *opened.Claim
	oc.Op.Phase = hostclaim.PhaseOpened
	opened.Claim = &oc
	pa, r, _ := probeService(t, obs)
	pa.SetHeldWakeHook(hook)
	e, _, _, err := heldProbe(t, pa, 0, admitted, probeInputs())
	if err != nil {
		t.Fatal(err)
	}
	if n := count(probeHost); n != 0 {
		t.Fatalf("a held probe fired the hook: %v", seen())
	}
	r.Read = func(context.Context, string) (hostclaim.Observed, error) { return opened, nil }
	pa.reviewRecoveryHold(e)
	if !pa.HeldAdmissible(probeHost) {
		t.Fatal("an opened probe is not admissible")
	}
	if n := count(probeHost); n != 1 {
		t.Fatalf("probe release: hook saw %s %d times (%v), want 1", probeHost, n, seen())
	}

	// nil removes the hook.
	a.SetHeldWakeHook(nil)
	a.mu.Lock()
	a.fences[fenced] = 6
	a.mu.Unlock()
	a.LiftFence(fenced, 6)
	if n := count(fenced); n != 1 {
		t.Fatalf("a removed hook fired: %v", seen())
	}
}

// stopEntryContainment is a claim process's containment that records, at
// the moment its Stop is entered (KillAndEmpty is Stop's first act on a
// contained process), what a held leg and the admission saw.
type stopEntryContainment struct {
	enter func()
	done  chan struct{}
}

func (c *stopEntryContainment) KillAndEmpty(context.Context) error {
	c.enter()
	close(c.done)
	return nil
}
func (c *stopEntryContainment) Close() error { return nil }

// A claim start's producer cleanup (bindProducer) stops its process
// directly, outside beginStopLocked: on a lease loss the host cancels the
// producer's context first. The held leg on that process is cancelled, and
// the process refuses new legs, before that Stop is entered.
func TestClaimProducerStopCancelsHeldLegsFirst(t *testing.T) {
	t.Parallel()
	a, _, _, _ := testActivator(t, time.Hour)
	rt := testRoute("shop.example.com")
	arrangeAwake(t, a, rt)
	p := &claimProcess{done: make(chan struct{})}
	a.mu.Lock()
	e := a.entries[rt.Host]
	a.installProcLocked(e, nil, p, e.gen)
	a.mu.Unlock()

	leg, err := a.AdmitHeldLeg(t.Context(), rt)
	if err != nil {
		t.Fatalf("AdmitHeldLeg on the claim process: %v", err)
	}
	defer leg.Done()

	var (
		mu         sync.Mutex
		atStop     error
		admissible bool
		admitErr   error
		entered    bool
	)
	p.prepared = &stopEntryContainment{done: p.done, enter: func() {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		late, lerr := a.AdmitHeldLeg(ctx, rt)
		if late != nil {
			late.Done()
		}
		mu.Lock()
		atStop, entered = leg.Context().Err(), true
		admissible, admitErr = a.HeldAdmissible(rt.Host), lerr
		mu.Unlock()
	}}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan error, 1)
	a.bindClaimProducer(e, p, RoleProducer{Context: ctx, Finish: func(err error) { finished <- err }})
	cancel() // the lease loss: the producer's parent context ends
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("the producer's cleanup never stopped the process")
	}
	mu.Lock()
	defer mu.Unlock()
	if !entered {
		t.Fatal("Stop never reached the containment")
	}
	if !errors.Is(atStop, context.Canceled) {
		t.Fatalf("leg context when Stop was entered = %v, want context.Canceled", atStop)
	}
	if admissible {
		t.Fatal("HeldAdmissible true on a process whose stop had begun")
	}
	if !errors.Is(admitErr, ErrHeldAsleep) {
		t.Fatalf("AdmitHeldLeg during the producer's stop = %v, want ErrHeldAsleep", admitErr)
	}
}

// A worker is never admissible for held legs: it has no socket, and its
// supervised respawn stops its current child outside beginStopLocked. The
// refusal is the held side's only; a sidecar-marked request to the same
// awake worker is admitted as before.
func TestHeldLegsRefuseWorkers(t *testing.T) {
	t.Parallel()
	a, _, _, _ := testActivator(t, time.Hour)
	rt := testRoute("worker.example.com")
	arrangeAwake(t, a, rt)
	a.mu.Lock()
	e := a.entries[rt.Host]
	e.worker = true // an awake worker entry, as WakeWorker leaves one
	a.mu.Unlock()

	if a.HeldAdmissible(rt.Host) {
		t.Fatal("HeldAdmissible true for an awake worker")
	}
	leg, err := a.AdmitHeldLeg(t.Context(), rt)
	if !errors.Is(err, ErrHeldAsleep) || leg != nil {
		t.Fatalf("AdmitHeldLeg on a worker = %v, %v; want ErrHeldAsleep", leg, err)
	}
	if n := heldLegCount(a, rt.Host); n != 0 {
		t.Fatalf("registered legs on a worker = %d, want 0", n)
	}
	if err := a.BeginSidecarRequest(t.Context(), rt); err != nil {
		t.Fatalf("BeginSidecarRequest on an awake worker = %v, want nil (unchanged)", err)
	}
}
