package host

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/ingresshealth"
)

const (
	tgA = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/edge-80/0123456789abcdef"
	tgB = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/edge-443/fedcba9876543210"
)

var ingressTestSelf = hafresh.Self{Ref: "leo", IID: "i-0123456789abcdef0", Account: "123456789012", Region: "eu-west-1"}

// fakeIngressClock is the drain's clock: sleep moves time on at once, and
// after records what would run later.
type fakeIngressClock struct {
	mu      sync.Mutex
	t       time.Time
	pending []fakeAfter
}

type fakeAfter struct {
	d       time.Duration
	f       func()
	stopped *bool
}

func (c *fakeIngressClock) clock() ingressClock {
	return ingressClock{
		now: func() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t },
		sleep: func(d time.Duration) {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.t = c.t.Add(d)
		},
		after: func(d time.Duration, f func()) func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			stopped := new(bool)
			c.pending = append(c.pending, fakeAfter{d: d, f: f, stopped: stopped})
			return func() bool { c.mu.Lock(); defer c.mu.Unlock(); was := !*stopped; *stopped = true; return was }
		},
	}
}

func (c *fakeIngressClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func (c *fakeIngressClock) afters() []fakeAfter {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.pending)
}

// fakeTargetHealth answers each read from script, by the time since the
// drain's clock started.
type fakeTargetHealth struct {
	clock     *fakeIngressClock
	start     time.Time
	script    func(at time.Duration) (ingresshealth.Verdict, error)
	retention []ingresshealth.Retention
	retErr    error
	// gate, when set, holds the first read until it is closed; entered,
	// when set, is closed as that read begins.
	gate    chan struct{}
	entered chan struct{}
	// delay, when set, is how long a read starting at at takes on the
	// drain's clock.
	delay func(at time.Duration) time.Duration
	// honorBound, when set, makes a delayed read heed its context as the
	// AWS client does: a read that would outlast the bound the drain gave
	// it ends at that bound, with no answer.
	honorBound bool

	mu       sync.Mutex
	reads    int
	retReads int
	selves   []ingresshealth.Self
}

func (f *fakeTargetHealth) Withdrawn(ctx context.Context, self ingresshealth.Self) (ingresshealth.Verdict, error) {
	f.mu.Lock()
	f.reads++
	first := f.reads == 1
	f.selves = append(f.selves, self)
	f.mu.Unlock()
	if first && f.entered != nil {
		close(f.entered)
	}
	if first && f.gate != nil {
		<-f.gate
	}
	f.clock.mu.Lock()
	at := f.clock.t.Sub(f.start)
	f.clock.mu.Unlock()
	if f.delay != nil {
		if d := f.delay(at); d > 0 {
			if b, ok := fakeBound(ctx); ok && f.honorBound && d >= b {
				f.clock.advance(b)
				return ingresshealth.Verdict{}, context.DeadlineExceeded
			}
			f.clock.advance(d)
			at += d
		}
	}
	return f.script(at)
}

// fakeBound is the bound the drain gave a call, read off its context's
// deadline: the drain sets it from its own clock an instant before, so it
// is rounded to the tenth of a second the tests' times are written in.
func fakeBound(ctx context.Context) (time.Duration, bool) {
	dl, ok := ctx.Deadline()
	if !ok {
		return 0, false
	}
	return time.Until(dl).Round(100 * time.Millisecond), true
}

func (f *fakeTargetHealth) Retention(context.Context) ([]ingresshealth.Retention, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.retReads++
	if f.retErr != nil {
		return nil, f.retErr
	}
	if f.retention != nil {
		return f.retention, nil
	}
	return []ingresshealth.Retention{
		{TargetGroup: tgA, TerminationOff: true, DrainingInterval: 180 * time.Second},
		{TargetGroup: tgB, TerminationOff: true, DrainingInterval: 180 * time.Second},
	}, nil
}

type fakeIngressEdge struct {
	mu       sync.Mutex
	calls    []string
	beginErr error
	out      edge.IngressClose
	closeErr error
	waits    []time.Duration
	health   *fakeIngressHealth
	// during, when set, runs inside CloseIngress (the connection wait).
	during func()
	// closing, when set, is CloseIngress's answer, given its context and
	// wait.
	closing func(ctx context.Context, wait time.Duration) (edge.IngressClose, error)
	// healthAtClose is whether the health check was failing when step 3
	// began.
	healthAtClose bool
}

func (e *fakeIngressEdge) BeginIngressDrain() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, "begin")
	return e.beginErr
}

func (e *fakeIngressEdge) CloseIngress(ctx context.Context, wait time.Duration) (edge.IngressClose, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, "close")
	e.waits = append(e.waits, wait)
	e.healthAtClose = e.health.on()
	if e.during != nil {
		e.during()
	}
	if e.closing != nil {
		return e.closing(ctx, wait)
	}
	return e.out, e.closeErr
}

func (e *fakeIngressEdge) called() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.calls)
}

type fakeIngressHealth struct {
	mu  sync.Mutex
	set []bool
}

func (h *fakeIngressHealth) SetIngressDrain(on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.set = append(h.set, on)
}

func (h *fakeIngressHealth) on() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.set) > 0 && h.set[len(h.set)-1]
}

type ingressFixture struct {
	d      *ingressDrain
	clock  *fakeIngressClock
	tg     *fakeTargetHealth
	edge   *fakeIngressEdge
	health *fakeIngressHealth
	exits  *[]int
	// terms counts the SIGTERMs the drain sent its own process.
	terms *int
}

func newIngressFixture(t *testing.T, script func(at time.Duration) (ingresshealth.Verdict, error)) *ingressFixture {
	t.Helper()
	c := &fakeIngressClock{t: time.Unix(1_000_000, 0)}
	tg := &fakeTargetHealth{clock: c, start: c.t, script: script}
	h := &fakeIngressHealth{}
	e := &fakeIngressEdge{health: h}
	env := map[string]string{"CARLOS_REGION_HA": "true", ingressTargetGroupsKey: tgA + "," + tgB}
	admission := &fixedAdmission{}
	d := newIngressDrain(func() ingressArming {
		return ingressDrainArming(func(k string) string { return env[k] }, admission, ingressTestSelf)
	}, h)
	d.clock = c.clock()
	d.reader = func(_ context.Context, region string, groups []string) (ingresshealth.Reader, error) {
		if region != "eu-west-1" || !slices.Equal(groups, []string{tgA, tgB}) {
			t.Errorf("reader for %s %v", region, groups)
		}
		return tg, nil
	}
	exits := &[]int{}
	d.exit = func(code int) { *exits = append(*exits, code) }
	terms := new(int)
	d.terminate = func() error { *terms++; return nil }
	d.setEdge(e)
	return &ingressFixture{d: d, clock: c, tg: tg, edge: e, health: h, exits: exits, terms: terms}
}

// drain runs one drain to its end and returns the report.
func (f *ingressFixture) drain(t *testing.T) *ingressReport {
	t.Helper()
	done, answer := f.d.start()
	if done == nil {
		t.Fatalf("no drain ran: %+v", answer)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the drain never ended")
	}
	return f.d.snapshot()
}

// group is one target group's answer: this box on :80 and :443 in state,
// and others other healthy targets.
func group(tg string, state ingresshealth.State, others int) ingresshealth.Group {
	return ingresshealth.Group{TargetGroup: tg, OtherHealthy: others,
		Self: []ingresshealth.Entry{{Port: 80, State: state}, {Port: 443, State: state}}}
}

func verdict(groups ...ingresshealth.Group) ingresshealth.Verdict {
	return ingresshealth.Verdict{Groups: groups}
}

// healthyUntil is a target group pair that reports this box healthy until
// at, then a and b, with one other healthy target throughout.
func healthyUntil(at time.Duration, a, b ingresshealth.State) func(time.Duration) (ingresshealth.Verdict, error) {
	return func(now time.Duration) (ingresshealth.Verdict, error) {
		if now < at {
			return verdict(group(tgA, ingresshealth.StateHealthy, 1), group(tgB, ingresshealth.StateHealthy, 1)), nil
		}
		return verdict(group(tgA, a, 1), group(tgB, b, 1)), nil
	}
}

func elapsed(rep *ingressReport, at *time.Time) time.Duration {
	return at.Sub(*rep.StartedAt)
}

func TestIngressDrainArming(t *testing.T) {
	fixed, member := &fixedAdmission{}, &fixedAdmission{group: true}
	full := map[string]string{"CARLOS_REGION_HA": "true", ingressTargetGroupsKey: tgA + ", " + tgB}
	with := func(k, v string) map[string]string {
		m := map[string]string{}
		for kk, vv := range full {
			m[kk] = vv
		}
		m[k] = v
		return m
	}
	noIID := ingressTestSelf
	noIID.IID = ""
	noRegion := ingressTestSelf
	noRegion.Region = ""
	for _, c := range []struct {
		name      string
		env       map[string]string
		admission *fixedAdmission
		self      hafresh.Self
		answer    string
		reason    string
		served    bool
	}{
		{"armed", full, fixed, ingressTestSelf, ingressArmed, "", true},
		{"group member", full, member, ingressTestSelf, ingressGroupMember, "region HA drain", false},
		{"region HA off", with("CARLOS_REGION_HA", ""), fixed, ingressTestSelf, ingressNotArmed, "region HA is off", false},
		{"region HA false", with("CARLOS_REGION_HA", "false"), fixed, ingressTestSelf, ingressNotArmed, "region HA is off", false},
		{"no admission", full, nil, ingressTestSelf, ingressNotArmed, "no tenant admission", false},
		{"no key", with(ingressTargetGroupsKey, ""), fixed, ingressTestSelf, ingressNotArmed, "no target groups", false},
		{"blank key", with(ingressTargetGroupsKey, " "), fixed, ingressTestSelf, ingressNotArmed, "no target groups", false},
		{"bad key", with(ingressTargetGroupsKey, tgA+","+tgA), fixed, ingressTestSelf, ingressNotArmed, "entry 2 repeats entry 1", true},
		{"other account", with(ingressTargetGroupsKey, strings.Replace(tgA, "123456789012", "210987654321", 1)), fixed, ingressTestSelf, ingressNotArmed, "account 210987654321", true},
		{"no instance id", full, fixed, noIID, ingressNotArmed, "instance id is not known", true},
		{"no region", full, fixed, noRegion, ingressNotArmed, "region is unknown", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			getenv := func(k string) string { return c.env[k] }
			a := ingressDrainArming(getenv, c.admission, c.self)
			if a.Answer != c.answer || !strings.Contains(a.Reason, c.reason) {
				t.Fatalf("arming = %+v, want %s with %q", a, c.answer, c.reason)
			}
			if c.answer == ingressArmed {
				if !slices.Equal(a.Groups, []string{tgA, tgB}) || a.Region != "eu-west-1" ||
					a.Self.InstanceID != ingressTestSelf.IID || !slices.Equal(a.Self.Ports, []int32{80, 443}) {
					t.Fatalf("armed with %+v", a)
				}
			}
			if got := ingressDrainServed(getenv, c.admission); got != c.served {
				t.Fatalf("served = %v, want %v", got, c.served)
			}
		})
	}
}

// Step 1, step 2's settle, step 3 and the report, in order: withdrawn only
// after the states held for 10 s, not at the first withdrawn read.
func TestIngressDrainWithdrawnAfterTheSettle(t *testing.T) {
	f := newIngressFixture(t, healthyUntil(6*time.Second, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthyDraining))
	f.edge.out = edge.IngressClose{HeldClosed: 1, Finished: 3, Closed: 2}
	rep := f.drain(t)
	if rep.Result != "done" || rep.Verdict != ingressWithdrawn || len(rep.Reasons) != 0 {
		t.Fatalf("report %+v", rep)
	}
	if got := elapsed(rep, rep.WaitEndedAt); got != 16*time.Second {
		t.Fatalf("the wait ended at %s; want the first withdrawn read (6s) plus the 10s settle", got)
	}
	if got := elapsed(rep, rep.HealthFailedAt); got != 0 {
		t.Fatalf("health failed at %s", got)
	}
	if !slices.Equal(f.edge.called(), []string{"begin", "close"}) || !f.edge.healthAtClose || !slices.Equal(f.edge.waits, []time.Duration{30 * time.Second}) {
		t.Fatalf("edge calls %v, waits %v, health failing at close %v", f.edge.called(), f.edge.waits, f.edge.healthAtClose)
	}
	if !slices.Equal(f.health.set, []bool{true}) {
		t.Fatalf("health switch %v", f.health.set)
	}
	if rep.HeldClosed != 1 || rep.Finished != 3 || rep.Closed != 2 || rep.ListenersClosedAt == nil || rep.FinishedAt == nil {
		t.Fatalf("step 3 report %+v", rep)
	}
	// Reads every 2 s: 0, 2, 4 healthy; 6..16 withdrawn. Two kept polls,
	// the states over time.
	if rep.Reads != 9 || len(rep.Polls) != 2 || rep.Polls[0].Groups[0].Self[0].State != ingresshealth.StateHealthy ||
		rep.Polls[1].Groups[1].Self[1].State != ingresshealth.StateUnhealthyDraining || rep.Polls[1].At.Sub(*rep.StartedAt) != 6*time.Second {
		t.Fatalf("reads %d, polls %+v", rep.Reads, rep.Polls)
	}
	f.tg.mu.Lock()
	self := f.tg.selves[0]
	retReads := f.tg.retReads
	f.tg.mu.Unlock()
	if self.InstanceID != ingressTestSelf.IID || !slices.Equal(self.Ports, []int32{80, 443}) || retReads != 1 {
		t.Fatalf("read as %+v; retention read %d times", self, retReads)
	}
}

// A state that flips back during the settle restarts it; the verdict needs
// the states to hold through a whole settle.
func TestIngressDrainSettleRestartsOnAFlip(t *testing.T) {
	f := newIngressFixture(t, func(at time.Duration) (ingresshealth.Verdict, error) {
		a, s := ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy
		if at < 6*time.Second || at == 10*time.Second {
			s = ingresshealth.StateHealthy
		}
		if at < 6*time.Second {
			a = ingresshealth.StateHealthy
		}
		return verdict(group(tgA, a, 1), group(tgB, s, 1)), nil
	})
	rep := f.drain(t)
	if rep.Verdict != ingressWithdrawn || elapsed(rep, rep.WaitEndedAt) != 22*time.Second {
		t.Fatalf("verdict %s at %s, want withdrawn at 22s (12s + settle)", rep.Verdict, elapsed(rep, rep.WaitEndedAt))
	}
}

// The settle may end past the cap, but a flip after the cap ends the wait
// unverified, naming the group.
func TestIngressDrainFlipAfterTheCap(t *testing.T) {
	f := newIngressFixture(t, func(at time.Duration) (ingresshealth.Verdict, error) {
		a, b := ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy
		if at < 86*time.Second || at >= 92*time.Second {
			a = ingresshealth.StateHealthy
		}
		if at < 86*time.Second {
			b = ingresshealth.StateHealthy
		}
		return verdict(group(tgA, a, 1), group(tgB, b, 1)), nil
	})
	rep := f.drain(t)
	if rep.Verdict != ingressUnverified || elapsed(rep, rep.WaitEndedAt) != 92*time.Second ||
		!slices.Equal(rep.Reasons, []string{"target group " + tgA + " reports healthy"}) {
		t.Fatalf("verdict %s %q at %s", rep.Verdict, rep.Reasons, elapsed(rep, rep.WaitEndedAt))
	}

	// Withdrawn at 86 s and holding: the settle ends at 96 s, withdrawn.
	f = newIngressFixture(t, healthyUntil(86*time.Second, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	rep = f.drain(t)
	if rep.Verdict != ingressWithdrawn || elapsed(rep, rep.WaitEndedAt) != 96*time.Second {
		t.Fatalf("verdict %s at %s", rep.Verdict, elapsed(rep, rep.WaitEndedAt))
	}
}

// Only unhealthy and unhealthy.draining count; anything else at the cap is
// unverified, naming the group and its state. absent and unknown included.
func TestIngressDrainStatesThatNeverCount(t *testing.T) {
	for _, s := range []ingresshealth.State{ingresshealth.StateDraining, ingresshealth.StateUnused, ingresshealth.StateHealthy,
		ingresshealth.StateInitial, ingresshealth.StateUnknown, ingresshealth.StateUnavailable} {
		t.Run(string(s), func(t *testing.T) {
			f := newIngressFixture(t, healthyUntil(4*time.Second, ingresshealth.StateUnhealthy, s))
			rep := f.drain(t)
			if rep.Verdict != ingressUnverified || elapsed(rep, rep.WaitEndedAt) != 90*time.Second ||
				!slices.Equal(rep.Reasons, []string{"target group " + tgB + " reports " + string(s)}) {
				t.Fatalf("verdict %s %q at %s", rep.Verdict, rep.Reasons, elapsed(rep, rep.WaitEndedAt))
			}
			if !slices.Equal(f.edge.called(), []string{"begin", "close"}) {
				t.Fatalf("the drain did not go on to step 3: %v", f.edge.called())
			}
		})
	}
	t.Run("absent", func(t *testing.T) {
		f := newIngressFixture(t, func(at time.Duration) (ingresshealth.Verdict, error) {
			return verdict(group(tgA, ingresshealth.StateUnhealthy, 1), ingresshealth.Group{TargetGroup: tgB, OtherHealthy: 1}), nil
		})
		rep := f.drain(t)
		want := []string{"not healthy at start: target group " + tgA + " reports unhealthy",
			"not healthy at start: target group " + tgB + " reports absent",
			"target group " + tgB + " reports absent"}
		if rep.Verdict != ingressUnverified || !slices.Equal(rep.Reasons, want) {
			t.Fatalf("verdict %s %q", rep.Verdict, rep.Reasons)
		}
	})
}

// Retention that would reset connections, or that cannot be read, makes
// the verdict unverified however the wait goes; the wait itself is the
// same.
func TestIngressDrainRetention(t *testing.T) {
	f := newIngressFixture(t, healthyUntil(6*time.Second, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	f.tg.retention = []ingresshealth.Retention{
		{TargetGroup: tgA, TerminationOff: true, DrainingInterval: 180 * time.Second},
		{TargetGroup: tgB, TerminationOff: false, DrainingInterval: 300 * time.Second},
	}
	rep := f.drain(t)
	if rep.Verdict != ingressUnverified || elapsed(rep, rep.WaitEndedAt) != 16*time.Second ||
		!slices.Equal(rep.Reasons, []string{"target group retention: target group " + tgB + ": unhealthy connection termination is on"}) {
		t.Fatalf("verdict %s %q at %s", rep.Verdict, rep.Reasons, elapsed(rep, rep.WaitEndedAt))
	}

	f = newIngressFixture(t, healthyUntil(6*time.Second, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	f.tg.retention = []ingresshealth.Retention{
		{TargetGroup: tgA, TerminationOff: true, DrainingInterval: 120 * time.Second},
		{TargetGroup: tgB, TerminationOff: true, DrainingInterval: 180 * time.Second},
	}
	rep = f.drain(t)
	if rep.Verdict != ingressUnverified || len(rep.Reasons) != 1 || !strings.HasPrefix(rep.Reasons[0], "target group retention: target group "+tgA+": draining interval 2m0s") {
		t.Fatalf("verdict %s %q", rep.Verdict, rep.Reasons)
	}

	f = newIngressFixture(t, healthyUntil(6*time.Second, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	f.tg.retErr = errors.New("target group " + tgA + ": describe target group attributes: AccessDenied")
	rep = f.drain(t)
	if rep.Verdict != ingressUnverified || !slices.Equal(rep.Reasons, []string{"target group retention: target group " + tgA + ": describe target group attributes: AccessDenied"}) {
		t.Fatalf("verdict %s %q", rep.Verdict, rep.Reasons)
	}
}

// A box not healthy at the first read has been out for an unknown time.
func TestIngressDrainNotHealthyAtStart(t *testing.T) {
	f := newIngressFixture(t, healthyUntil(0, ingresshealth.StateUnhealthyDraining, ingresshealth.StateUnhealthy))
	rep := f.drain(t)
	want := []string{"not healthy at start: target group " + tgA + " reports unhealthy.draining",
		"not healthy at start: target group " + tgB + " reports unhealthy"}
	if rep.Verdict != ingressUnverified || !slices.Equal(rep.Reasons, want) || elapsed(rep, rep.WaitEndedAt) != 10*time.Second {
		t.Fatalf("verdict %s %q at %s", rep.Verdict, rep.Reasons, elapsed(rep, rep.WaitEndedAt))
	}

	// Initial at the start counts the same.
	f = newIngressFixture(t, func(at time.Duration) (ingresshealth.Verdict, error) {
		s := ingresshealth.StateInitial
		if at >= 4*time.Second {
			s = ingresshealth.StateUnhealthy
		}
		return verdict(group(tgA, s, 1), group(tgB, ingresshealth.StateHealthy, 1)), nil
	})
	rep = f.drain(t)
	if rep.Verdict != ingressUnverified || len(rep.Reasons) == 0 || rep.Reasons[0] != "not healthy at start: target group "+tgA+" reports initial" {
		t.Fatalf("verdict %s %q", rep.Verdict, rep.Reasons)
	}
}

// The healthy-peer count from the unfiltered read: withdrawn needs another
// healthy target in every group; the last healthy target waits out the cap
// and reports no other healthy target.
func TestIngressDrainHealthyPeers(t *testing.T) {
	f := newIngressFixture(t, func(at time.Duration) (ingresshealth.Verdict, error) {
		if at < 4*time.Second {
			return verdict(group(tgA, ingresshealth.StateHealthy, 2), group(tgB, ingresshealth.StateHealthy, 0)), nil
		}
		return verdict(group(tgA, ingresshealth.StateUnhealthy, 2), group(tgB, ingresshealth.StateUnhealthy, 0)), nil
	})
	rep := f.drain(t)
	if rep.Verdict != ingressUnverified || elapsed(rep, rep.WaitEndedAt) != 90*time.Second ||
		!slices.Equal(rep.Reasons, []string{"no other healthy target: target group " + tgB}) {
		t.Fatalf("verdict %s %q at %s", rep.Verdict, rep.Reasons, elapsed(rep, rep.WaitEndedAt))
	}
	if rep.Polls[0].Groups[0].OtherHealthy != 2 || rep.Polls[0].Groups[1].OtherHealthy != 0 {
		t.Fatalf("polls %+v", rep.Polls)
	}

	// A peer turns healthy at 30 s: withdrawn at 40 s.
	f = newIngressFixture(t, func(at time.Duration) (ingresshealth.Verdict, error) {
		if at == 0 {
			return verdict(group(tgA, ingresshealth.StateHealthy, 1), group(tgB, ingresshealth.StateHealthy, 0)), nil
		}
		others := 0
		if at >= 30*time.Second {
			others = 1
		}
		return verdict(group(tgA, ingresshealth.StateUnhealthy, 1), group(tgB, ingresshealth.StateUnhealthy, others)), nil
	})
	rep = f.drain(t)
	if rep.Verdict != ingressWithdrawn || elapsed(rep, rep.WaitEndedAt) != 40*time.Second {
		t.Fatalf("verdict %s %q at %s", rep.Verdict, rep.Reasons, elapsed(rep, rep.WaitEndedAt))
	}
}

// Read errors: polled on, and at the cap the verdict names the error. A
// read that recovers before the cap is fine.
func TestIngressDrainReadErrors(t *testing.T) {
	boom := errors.New("target group " + tgB + ": describe target health: throttled")
	f := newIngressFixture(t, func(time.Duration) (ingresshealth.Verdict, error) { return ingresshealth.Verdict{}, boom })
	rep := f.drain(t)
	if rep.Verdict != ingressUnverified || elapsed(rep, rep.WaitEndedAt) != 90*time.Second ||
		!slices.Equal(rep.Reasons, []string{"read failed: " + boom.Error()}) || rep.Reads != 46 || len(rep.Polls) != 1 || rep.Polls[0].Error != boom.Error() {
		t.Fatalf("verdict %s %q at %s, %d reads, polls %+v", rep.Verdict, rep.Reasons, elapsed(rep, rep.WaitEndedAt), rep.Reads, rep.Polls)
	}

	// Errors until 20 s, then healthy, then withdrawn at 24 s.
	f = newIngressFixture(t, func(at time.Duration) (ingresshealth.Verdict, error) {
		if at < 20*time.Second {
			return ingresshealth.Verdict{}, boom
		}
		return healthyUntil(24*time.Second, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy)(at)
	})
	rep = f.drain(t)
	if rep.Verdict != ingressWithdrawn || elapsed(rep, rep.WaitEndedAt) != 34*time.Second {
		t.Fatalf("verdict %s %q at %s", rep.Verdict, rep.Reasons, elapsed(rep, rep.WaitEndedAt))
	}

	// A reader that cannot be built: unverified on retention and at the
	// cap, and the drain still closes the listeners.
	f = newIngressFixture(t, nil)
	f.d.reader = func(context.Context, string, []string) (ingresshealth.Reader, error) {
		return nil, errors.New("no credentials")
	}
	rep = f.drain(t)
	want := []string{"target group retention: target health reader: no credentials", "read failed: target health reader: no credentials"}
	if rep.Verdict != ingressUnverified || !slices.Equal(rep.Reasons, want) || !slices.Equal(f.edge.called(), []string{"begin", "close"}) {
		t.Fatalf("verdict %s %q, edge %v", rep.Verdict, rep.Reasons, f.edge.called())
	}
}

// One drain per process: a second ask joins the running drain, and an ask
// after it ended gets the same report without draining again.
func TestIngressDrainJoins(t *testing.T) {
	f := newIngressFixture(t, healthyUntil(6*time.Second, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	f.tg.gate = make(chan struct{})
	first, _ := f.d.start()
	second, _ := f.d.start()
	if first == nil || first != second {
		t.Fatal("the second ask did not join the first")
	}
	if rep := f.d.snapshot(); rep.Result != "running" {
		t.Fatalf("while running: %+v", rep)
	}
	close(f.tg.gate)
	<-first
	a := f.d.snapshot()
	third, _ := f.d.start()
	<-third
	b := f.d.snapshot()
	if third != first || a.Result != "done" || b.Result != "done" || *a.FinishedAt != *b.FinishedAt || a.Reads != b.Reads {
		t.Fatalf("after the drain: %+v then %+v", a, b)
	}
	if got := f.edge.called(); !slices.Equal(got, []string{"begin", "close"}) {
		t.Fatalf("edge calls %v", got)
	}
	if n := len(f.clock.afters()); n != 1 {
		t.Fatalf("%d exits scheduled", n)
	}
}

// Three minutes after step 3 the agent shuts itself down, unless its own
// shutdown began first: SIGTERM to its own process, so the normal shutdown
// runs (clean marker, lease release), and os.Exit(1) only as a backstop if
// the process is still alive agentShutdownBudget later (W6 final review
// F6).
func TestIngressDrainExitsThreeMinutesAfterStepThree(t *testing.T) {
	f := newIngressFixture(t, healthyUntil(0, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	f.drain(t)
	as := f.clock.afters()
	if len(as) != 1 || as[0].d != 3*time.Minute {
		t.Fatalf("scheduled %+v", as)
	}
	if len(*f.exits) != 0 || *f.terms != 0 {
		t.Fatal("ended at step 3")
	}
	as[0].f()
	if *f.terms != 1 || len(*f.exits) != 0 {
		t.Fatalf("at 3 minutes: %d SIGTERM(s), exits %v; want one SIGTERM and no exit", *f.terms, *f.exits)
	}
	// The SIGTERM starts the agent's shutdown, which must not disarm the
	// backstop: it is there for a shutdown that hangs.
	f.d.shutdownStarted()
	as = f.clock.afters()
	if len(as) != 2 || as[1].d != agentShutdownBudget || *as[1].stopped {
		t.Fatalf("backstop %+v", as)
	}
	as[1].f()
	if !slices.Equal(*f.exits, []int{1}) {
		t.Fatalf("backstop exits %v", *f.exits)
	}

	// A SIGTERM that cannot be sent: the exit at once.
	f = newIngressFixture(t, healthyUntil(0, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	f.d.terminate = func() error { return errors.New("no signal") }
	f.drain(t)
	f.clock.afters()[0].f()
	if !slices.Equal(*f.exits, []int{1}) {
		t.Fatalf("exits %v", *f.exits)
	}

	// The stop came: shutdown cancels the timer, and a timer that fires
	// anyway (the race) sends nothing either.
	f = newIngressFixture(t, healthyUntil(0, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	f.drain(t)
	f.d.shutdownStarted()
	as = f.clock.afters()
	if len(as) != 1 || !*as[0].stopped {
		t.Fatalf("the exit was not cancelled: %+v", as)
	}
	as[0].f()
	if len(*f.exits) != 0 || *f.terms != 0 || len(f.clock.afters()) != 1 {
		t.Fatalf("ended during shutdown: exits %v, SIGTERMs %d", *f.exits, *f.terms)
	}

	// Shutdown before step 3 ends: no exit is scheduled at all.
	f = newIngressFixture(t, healthyUntil(0, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	f.d.shutdownStarted()
	f.drain(t)
	if n := len(f.clock.afters()); n != 0 {
		t.Fatalf("%d exits scheduled during shutdown", n)
	}
	var nilDrain *ingressDrain
	nilDrain.shutdownStarted()
}

// The §25 guard: the edge refuses step 1 while a connection drain is on,
// and then nothing changes.
func TestIngressDrainRefusedByTheEdge(t *testing.T) {
	f := newIngressFixture(t, healthyUntil(0, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	f.edge.beginErr = edge.ErrConnectionDrainOn
	rep := f.drain(t)
	if rep.Result != "refused" || rep.Reason != edge.ErrConnectionDrainOn.Error() || rep.Verdict != "" {
		t.Fatalf("report %+v", rep)
	}
	if len(f.health.set) != 0 || !slices.Equal(f.edge.called(), []string{"begin"}) || len(f.clock.afters()) != 0 || f.tg.reads != 0 {
		t.Fatalf("a refused drain changed something: health %v, edge %v, exits %d, reads %d", f.health.set, f.edge.called(), len(f.clock.afters()), f.tg.reads)
	}
}

// A box with no drain answers at once, and nothing runs.
func TestIngressDrainNotArmedAnswers(t *testing.T) {
	f := newIngressFixture(t, nil)
	f.d.arm = func() ingressArming { return ingressArming{Answer: ingressGroupMember, Reason: "member"} }
	done, ans := f.d.start()
	if done != nil || ans.Result != ingressGroupMember || ans.Reason != "member" || ans.Incarnation != agentIncarnation {
		t.Fatalf("answer %+v", ans)
	}
	f = newIngressFixture(t, nil)
	f.d.setEdge(nil)
	if done, ans := f.d.start(); done != nil || ans.Result != ingressNotArmed || ans.Reason != "the edge is not running" {
		t.Fatalf("no edge: %+v", ans)
	}
	if f.d.snapshot() != nil || len(f.edge.called()) != 0 || len(f.health.set) != 0 {
		t.Fatal("a drain ran")
	}
}

func ingressRouteAsk(t *testing.T, h http.Handler, ctx context.Context, method, path string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, "http://agent"+path, nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var body map[string]any
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s %s: %q: %v", method, path, rec.Body.String(), err)
		}
	}
	return rec, body
}

// The routes: status before and after, the drain's report, unknown paths
// and queries refused.
func TestIngressDrainRoutes(t *testing.T) {
	f := newIngressFixture(t, healthyUntil(6*time.Second, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	h := (&haDrainSocket{ingress: f.d}).handler()
	ctx := context.Background()

	rec, st := ingressRouteAsk(t, h, ctx, http.MethodGet, "/v1/ingress/status")
	if rec.Code != http.StatusOK || st["armed"] != ingressArmed || st["report"] != nil || st["incarnation"] != agentIncarnation ||
		rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status before: %d %v", rec.Code, st)
	}
	for _, p := range []struct{ method, path string }{
		{http.MethodGet, "/v1/ingress/drain"},
		{http.MethodPost, "/v1/ingress/status"},
		{http.MethodPost, "/v1/ingress/drain?x=1"},
		{http.MethodPost, "/v1/ingress/other"},
	} {
		if rec, _ := ingressRouteAsk(t, h, ctx, p.method, p.path); rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s answered %d", p.method, p.path, rec.Code)
		}
	}
	if f.d.snapshot() != nil {
		t.Fatal("a refused ask started a drain")
	}

	rec, rep := ingressRouteAsk(t, h, ctx, http.MethodPost, "/v1/ingress/drain")
	if rec.Code != http.StatusOK || rep["result"] != "done" || rep["verdict"] != ingressWithdrawn {
		t.Fatalf("drain: %d %v", rec.Code, rep)
	}
	_, st = ingressRouteAsk(t, h, ctx, http.MethodGet, "/v1/ingress/status")
	if r, _ := st["report"].(map[string]any); st["armed"] != ingressArmed || r["result"] != "done" {
		t.Fatalf("status after: %v", st)
	}
	// A repeat joins and gets the same report.
	_, again := ingressRouteAsk(t, h, ctx, http.MethodPost, "/v1/ingress/drain")
	if again["finished_at"] != rep["finished_at"] || again["reads"] != rep["reads"] {
		t.Fatalf("repeat: %v, first %v", again, rep)
	}
}

// On a box with no drain the route answers why, at once.
func TestIngressDrainRouteNotArmed(t *testing.T) {
	f := newIngressFixture(t, nil)
	f.d.arm = func() ingressArming {
		return ingressArming{Answer: ingressNotArmed, Reason: "region HA is off (CARLOS_REGION_HA)"}
	}
	h := f.d.handler()
	_, ans := ingressRouteAsk(t, h, context.Background(), http.MethodPost, "/v1/ingress/drain")
	if ans["result"] != ingressNotArmed || ans["reason"] != "region HA is off (CARLOS_REGION_HA)" {
		t.Fatalf("answer %v", ans)
	}
	_, st := ingressRouteAsk(t, h, context.Background(), http.MethodGet, "/v1/ingress/status")
	if st["armed"] != ingressNotArmed || st["reason"] != "region HA is off (CARLOS_REGION_HA)" {
		t.Fatalf("status %v", st)
	}
}

// A caller that goes away before step 3 changes nothing: the drain runs to
// the end on the agent, and the next ask gets its report.
func TestIngressDrainCallerGoesAway(t *testing.T) {
	f := newIngressFixture(t, healthyUntil(6*time.Second, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	f.tg.gate, f.tg.entered = make(chan struct{}), make(chan struct{})
	h := f.d.handler()
	ctx, cancel := context.WithCancel(context.Background())
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "http://agent/v1/ingress/drain", nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		answered <- rec
	}()
	// The drain is in step 2, inside its first read, held there: step 1
	// has run before the caller goes away.
	<-f.tg.entered
	cancel()
	rec := <-answered
	if rec.Body.Len() != 0 {
		t.Fatalf("the gone caller was answered %q", rec.Body.String())
	}
	if got := f.edge.called(); !slices.Equal(got, []string{"begin"}) {
		t.Fatalf("edge calls %v before the wait ended", got)
	}
	close(f.tg.gate)
	_, rep := ingressRouteAsk(t, h, context.Background(), http.MethodPost, "/v1/ingress/drain")
	if rep["result"] != "done" || rep["verdict"] != ingressWithdrawn || !slices.Equal(f.edge.called(), []string{"begin", "close"}) {
		t.Fatalf("report %v, edge %v", rep, f.edge.called())
	}
}

// The route is bounded: past the bound it answers the drain as it stands,
// and the drain goes on.
func TestIngressDrainRouteBound(t *testing.T) {
	old := ingressCallBound
	ingressCallBound = 20 * time.Millisecond
	t.Cleanup(func() { ingressCallBound = old })
	f := newIngressFixture(t, healthyUntil(6*time.Second, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	f.tg.gate = make(chan struct{})
	h := f.d.handler()
	_, rep := ingressRouteAsk(t, h, context.Background(), http.MethodPost, "/v1/ingress/drain")
	if rep["result"] != "running" || rep["health_failed_at"] == nil {
		t.Fatalf("bounded answer %v", rep)
	}
	close(f.tg.gate)
	ingressCallBound = old
	_, rep = ingressRouteAsk(t, h, context.Background(), http.MethodPost, "/v1/ingress/drain")
	if rep["result"] != "done" {
		t.Fatalf("report %v", rep)
	}
}

// The socket's routes by box: on a fixed box the group drain's routes
// answer 404 and the ingress routes are served; on a group member both
// are, and the ingress drain answers group_member.
func TestDrainSocketRoutesByBox(t *testing.T) {
	f := newIngressFixture(t, nil)
	fixed := (&haDrainSocket{ingress: f.d}).handler()
	for _, p := range []struct{ method, path string }{
		{http.MethodGet, "/v1/drain/status"},
		{http.MethodPost, "/v1/drain/withdraw"},
		{http.MethodPost, "/v1/drain/move"},
		{http.MethodPost, "/v1/drain/cancel"},
	} {
		if rec, _ := ingressRouteAsk(t, fixed, context.Background(), p.method, p.path); rec.Code != http.StatusNotFound {
			t.Fatalf("fixed box: %s %s answered %d", p.method, p.path, rec.Code)
		}
	}
	if rec, _ := ingressRouteAsk(t, fixed, context.Background(), http.MethodGet, "/v1/ingress/status"); rec.Code != http.StatusOK {
		t.Fatalf("fixed box: ingress status %d", rec.Code)
	}

	member := newIngressDrain(func() ingressArming {
		return ingressDrainArming(func(string) string { return "true" }, &fixedAdmission{group: true}, ingressTestSelf)
	}, &fakeIngressHealth{})
	g := newDrainDriver(&fakeDrainAct{}, &fakeDrainEdge{}, &fakeMarks{}, func() fenceState { return fenceState{} })
	both := (&haDrainSocket{group: g, ingress: member}).handler()
	if rec, st := ingressRouteAsk(t, both, context.Background(), http.MethodGet, "/v1/drain/status"); rec.Code != http.StatusOK || st["result"] != "none" {
		t.Fatalf("member: drain status %d %v", rec.Code, st)
	}
	if _, ans := ingressRouteAsk(t, both, context.Background(), http.MethodPost, "/v1/ingress/drain"); ans["result"] != ingressGroupMember {
		t.Fatalf("member: ingress drain %v", ans)
	}
}

// Each step's time is its own: time spent in step 3 moves the listeners'
// and the finish times only, and status read throughout (encoded as JSON,
// as the route does) never races the driver's writes.
func TestIngressDrainStepTimesAreTheirOwn(t *testing.T) {
	f := newIngressFixture(t, healthyUntil(6*time.Second, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	f.edge.during = func() { f.clock.advance(7 * time.Second) }
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := json.Marshal(f.d.status()); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	rep := f.drain(t)
	close(stop)
	wg.Wait()
	if elapsed(rep, rep.HealthFailedAt) != 0 || elapsed(rep, rep.WaitEndedAt) != 16*time.Second ||
		elapsed(rep, rep.ListenersClosedAt) != 23*time.Second || elapsed(rep, rep.FinishedAt) != 23*time.Second {
		t.Fatalf("times: failed %s, waited %s, closed %s, finished %s", elapsed(rep, rep.HealthFailedAt),
			elapsed(rep, rep.WaitEndedAt), elapsed(rep, rep.ListenersClosedAt), elapsed(rep, rep.FinishedAt))
	}
	if rep.WaitEndedAt == rep.ListenersClosedAt || rep.ListenersClosedAt == rep.FinishedAt || rep.HealthFailedAt == rep.WaitEndedAt {
		t.Fatal("two steps share one time value")
	}
}

// A withdrawn answer that arrives after the cap starts no settle, even
// when the read began before it.
func TestIngressDrainNoSettleStartsAfterTheCap(t *testing.T) {
	f := newIngressFixture(t, healthyUntil(90*time.Second, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	f.tg.delay = func(at time.Duration) time.Duration {
		if at == 80*time.Second {
			return 12 * time.Second
		}
		return 0
	}
	rep := f.drain(t)
	if rep.Verdict != ingressUnverified || elapsed(rep, rep.WaitEndedAt) != 92*time.Second ||
		!slices.Equal(rep.Reasons, []string{"the target groups withdrew the box only after the cap"}) {
		t.Fatalf("verdict %s %q at %s", rep.Verdict, rep.Reasons, elapsed(rep, rep.WaitEndedAt))
	}

	// A settle begun before the cap still finishes after it, past a slow
	// read.
	f = newIngressFixture(t, healthyUntil(88*time.Second, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	f.tg.delay = func(at time.Duration) time.Duration {
		if at == 90*time.Second {
			return 3 * time.Second
		}
		return 0
	}
	rep = f.drain(t)
	if rep.Verdict != ingressWithdrawn || elapsed(rep, rep.WaitEndedAt) != 99*time.Second {
		t.Fatalf("verdict %s %q at %s", rep.Verdict, rep.Reasons, elapsed(rep, rep.WaitEndedAt))
	}
}

// The cap counts from the request: a reader slow to build spends it.
func TestIngressDrainCapCountsFromTheRequest(t *testing.T) {
	f := newIngressFixture(t, healthyUntil(120*time.Second, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	build := f.d.reader
	f.d.reader = func(ctx context.Context, region string, groups []string) (ingresshealth.Reader, error) {
		f.clock.advance(85 * time.Second)
		return build(ctx, region, groups)
	}
	rep := f.drain(t)
	if rep.Verdict != ingressUnverified || elapsed(rep, rep.WaitEndedAt) != 91*time.Second || rep.Reads != 4 {
		t.Fatalf("verdict %s %q at %s after %d reads", rep.Verdict, rep.Reasons, elapsed(rep, rep.WaitEndedAt), rep.Reads)
	}
}

// Building the reader and each read are bounded: a call that never
// answers is an error after the bound, and the drain goes on.
func TestIngressDrainBoundsHungCalls(t *testing.T) {
	old := ingressReadBound
	ingressReadBound = 20 * time.Millisecond
	t.Cleanup(func() { ingressReadBound = old })
	never := make(chan struct{})
	t.Cleanup(func() { close(never) })

	f := newIngressFixture(t, healthyUntil(6*time.Second, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	f.d.reader = func(context.Context, string, []string) (ingresshealth.Reader, error) {
		<-never
		return nil, errors.New("late")
	}
	rep := f.drain(t)
	if rep.Verdict != ingressUnverified || len(rep.Reasons) != 2 || !strings.Contains(rep.Reasons[0], "no answer within 20ms") ||
		!slices.Equal(f.edge.called(), []string{"begin", "close"}) {
		t.Fatalf("hung construction: %s %q, edge %v", rep.Verdict, rep.Reasons, f.edge.called())
	}

	f = newIngressFixture(t, healthyUntil(6*time.Second, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	f.tg.gate = never // the first read never answers
	rep = f.drain(t)
	if rep.Verdict != ingressWithdrawn || rep.Polls[0].Error != "no answer within 20ms" || elapsed(rep, rep.WaitEndedAt) != 16*time.Second {
		t.Fatalf("hung read: %s %q at %s, polls %+v", rep.Verdict, rep.Reasons, elapsed(rep, rep.WaitEndedAt), rep.Polls)
	}
}

// The exit and the shutdown are one decision: a shutdown that starts while
// the 3-minute exit is deciding waits for it, and a timer that fires while
// the shutdown is starting does nothing after it.
func TestIngressDrainExitAndShutdownInterleave(t *testing.T) {
	f := newIngressFixture(t, healthyUntil(0, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	entered, release := make(chan struct{}), make(chan struct{})
	f.d.terminate = func() error {
		close(entered)
		<-release
		*f.terms++
		return nil
	}
	f.drain(t)
	timer := f.clock.afters()[0].f
	go timer()
	<-entered
	shut := make(chan struct{})
	go func() { f.d.shutdownStarted(); close(shut) }()
	select {
	case <-shut:
		t.Fatal("the shutdown began while the exit was deciding")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-shut
	if *f.terms != 1 || len(f.clock.afters()) != 2 {
		t.Fatalf("SIGTERMs %d, scheduled %+v", *f.terms, f.clock.afters())
	}

	// The shutdown holds the decision: a timer fired while shutdownStarted
	// is inside its critical section sends nothing after it.
	f = newIngressFixture(t, healthyUntil(0, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	f.drain(t)
	timer = f.clock.afters()[0].f
	f.d.mu.Lock() // the shutdown, mid-transition
	fired := make(chan struct{})
	go func() { timer(); close(fired) }()
	select {
	case <-fired:
		t.Fatal("the exit decided without the shutdown's lock")
	case <-time.After(50 * time.Millisecond):
	}
	f.d.stopping = true
	f.d.mu.Unlock()
	<-fired
	if len(*f.exits) != 0 || *f.terms != 0 {
		t.Fatalf("ended during the shutdown: exits %v, SIGTERMs %d", *f.exits, *f.terms)
	}
}

// The whole drain fits the socket's bound in the worst case (W6 final
// review F1): a settle begun at 89.9 s with slow reads, a Shutdown that
// takes its whole wait and a join that would outlast what is left. Step 2
// ends by 100 s (cap plus settle; the read still out then is abandoned),
// step 3 by 140 s, and the report is final before the route's 150 s.
func TestIngressDrainWorstCaseEndsInsideTheSocketBound(t *testing.T) {
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	f := newIngressFixture(t, healthyUntil(ms(89_900), ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	f.tg.honorBound = true
	f.tg.delay = func(at time.Duration) time.Duration {
		switch {
		case at == 88*time.Second:
			return ms(1_900) // withdrawn first seen at 89.9 s: the settle begins
		case at > 88*time.Second:
			return ms(4_900) // every read after it is slow
		}
		return 0
	}
	var wait, budget time.Duration
	f.edge.closing = func(ctx context.Context, w time.Duration) (edge.IngressClose, error) {
		b, ok := fakeBound(ctx)
		if !ok {
			t.Error("step 3 was given no deadline")
			b = time.Hour
		}
		wait, budget = w, b
		// Shutdown takes its whole wait; the join then runs until ctx ends
		// (the edge's half, TestCloseIngressJoinEndsWithTheContext).
		f.clock.advance(w)
		f.clock.advance(b - w)
		return edge.IngressClose{Finished: 3, Closed: 2}, edge.ErrDrainNotIdle
	}
	h := f.d.handler()
	_, ans := ingressRouteAsk(t, h, context.Background(), http.MethodPost, "/v1/ingress/drain")
	rep := f.d.snapshot()
	if rep.Result != "done" || rep.Verdict != ingressUnverified || ans["result"] != "done" || ans["finished_at"] == nil {
		t.Fatalf("report %+v, answered %v", rep, ans)
	}
	if got := elapsed(rep, rep.WaitEndedAt); got != 100*time.Second {
		t.Fatalf("step 2 ended at %s, want 1m40s", got)
	}
	if !slices.Contains(rep.Reasons, "the settle did not end within 1m40s of the request") {
		t.Fatalf("reasons %q", rep.Reasons)
	}
	if last := rep.Polls[len(rep.Polls)-1]; last.Error != "no answer within 1m40s of the request" {
		t.Fatalf("the read out at 100 s was not abandoned: %+v", last)
	}
	if wait != 30*time.Second || budget != 40*time.Second {
		t.Fatalf("step 3 given wait %s, deadline %s after step 2; want 30s and 40s", wait, budget)
	}
	if got := elapsed(rep, rep.FinishedAt); got != 140*time.Second || got >= ingressCallBound {
		t.Fatalf("the report was final at %s; the route answers at %s", got, ingressCallBound)
	}
	if rep.Finished != 3 || rep.Closed != 2 || rep.CloseError != edge.ErrDrainNotIdle.Error() {
		t.Fatalf("step 3's counts %+v", rep)
	}
}

// The budget's parts add up: the wait's end (cap and settle), the
// connection wait and the edge's join fit inside step 3's deadline, that
// inside the route's bound, the route inside the helper's, and the
// helper inside the drain unit's stop timeout.
func TestIngressDrainBudgetAddsUp(t *testing.T) {
	if ingressCap+ingressSettle+ingressConnWait+10*time.Second > ingressCloseBy {
		t.Fatalf("cap %s + settle %s + wait %s + join 10s > step 3's deadline %s", ingressCap, ingressSettle, ingressConnWait, ingressCloseBy)
	}
	if ingressCloseBy+5*time.Second > ingressCallBound || ingressCallBound != 150*time.Second {
		t.Fatalf("step 3 by %s, route bound %s; want the route at 150s with slack", ingressCloseBy, ingressCallBound)
	}
	stop := strings.Join(unitValues(readUnit(t, ingressDrainUnit), "[Service]TimeoutStopSec"), "")
	if stop != "170" || ingressAskBound >= 170*time.Second {
		t.Fatalf("drain unit TimeoutStopSec=%s, helper bound %s", stop, ingressAskBound)
	}
}

// A read that would answer after the wait's end is abandoned there, even
// when its answer would have finished the settle; and step 2 never sleeps
// past that end.
func TestIngressDrainAbandonsTheReadOutAtTheWaitsEnd(t *testing.T) {
	f := newIngressFixture(t, healthyUntil(89*time.Second, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	f.tg.delay = func(at time.Duration) time.Duration {
		if at == 88*time.Second {
			return time.Second // withdrawn first seen at 89 s
		}
		if at >= 97*time.Second {
			return 4 * time.Second // would answer withdrawn at 101 s or later
		}
		return 0
	}
	rep := f.drain(t)
	if rep.Verdict != ingressUnverified || elapsed(rep, rep.WaitEndedAt) > 101*time.Second {
		t.Fatalf("verdict %s %q at %s", rep.Verdict, rep.Reasons, elapsed(rep, rep.WaitEndedAt))
	}
	if !slices.Contains(rep.Reasons, "the settle did not end within 1m40s of the request") {
		t.Fatalf("reasons %q", rep.Reasons)
	}
}

// An edge with no public listener to close (dev mode's plain HTTP) makes
// the drain unverified, with the edge's reason, never withdrawn with the
// listeners reported closed (W6 final review F7).
func TestIngressDrainWithNoPublicListenersIsUnverified(t *testing.T) {
	f := newIngressFixture(t, healthyUntil(6*time.Second, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	f.edge.closeErr = edge.ErrNoPublicListeners
	rep := f.drain(t)
	if rep.Result != "done" || rep.Verdict != ingressUnverified || !slices.Equal(rep.Reasons, []string{edge.ErrNoPublicListeners.Error()}) ||
		rep.CloseError != edge.ErrNoPublicListeners.Error() {
		t.Fatalf("report %+v", rep)
	}
}

// Step 1 closes the box's tenant starts (W6 final review F4) once the edge
// has taken the drain, before the health check fails; a refused drain
// closes nothing.
func TestIngressDrainClosesStartsAtStepOne(t *testing.T) {
	f := newIngressFixture(t, healthyUntil(6*time.Second, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	closedWithHealth := []bool{}
	f.d.closeStarts = func() { closedWithHealth = append(closedWithHealth, f.health.on()) }
	f.drain(t)
	if !slices.Equal(closedWithHealth, []bool{false}) {
		t.Fatalf("starts closed %v (health failing at each)", closedWithHealth)
	}

	f = newIngressFixture(t, healthyUntil(0, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	f.edge.beginErr = edge.ErrConnectionDrainOn
	closes := 0
	f.d.closeStarts = func() { closes++ }
	f.drain(t)
	if closes != 0 {
		t.Fatal("a refused drain closed the starts")
	}
}

// On a hub (hub HA spec §3.2, S0) the edge kept its listeners open at step
// 3: the report leaves listeners_closed_at unset, the log says so, and the
// 3-minute exit is still scheduled.
func TestIngressDrainReportKeptListening(t *testing.T) {
	logs := captureLog(t)
	f := newIngressFixture(t, healthyUntil(6*time.Second, ingresshealth.StateUnhealthy, ingresshealth.StateUnhealthy))
	f.edge.out = edge.IngressClose{HeldClosed: 1, Finished: 3, Closed: 2, KeptListening: true}
	rep := f.drain(t)
	if rep.Result != "done" || rep.Verdict != ingressWithdrawn || rep.ListenersClosedAt != nil || rep.FinishedAt == nil ||
		rep.HeldClosed != 1 || rep.Finished != 3 || rep.Closed != 2 || rep.CloseError != "" {
		t.Fatalf("report %+v", rep)
	}
	want := "agent: ingress drain done: withdrawn; listeners kept open (hub), 3 request(s) finished, 2 cut, 1 held stream(s) closed"
	if got := logs(); !strings.Contains(got, want) || strings.Contains(got, "listeners closed") {
		t.Fatalf("log %q; want %q", got, want)
	}
	if as := f.clock.afters(); len(as) != 1 || as[0].d != ingressExitAfter {
		t.Fatalf("scheduled %+v; want the 3-minute exit", as)
	}
}
