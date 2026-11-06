package activator

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/registry"
)

func placementSnapshot(now time.Time) boxchoice.WakeSnapshot {
	candidate := func(ref string, free int64) boxchoice.Candidate {
		return boxchoice.Candidate{BoxID: ref, Region: "ie", Generation: now.Format(time.RFC3339), MemFreeMiB: free, MemTotalMiB: 100, DiskFreeMiB: 50, DiskTotalMiB: 100}
	}
	return boxchoice.WakeSnapshot{Enabled: true, Usable: true, Self: "a", Region: "ie", Serving: []boxchoice.Candidate{candidate("a", 20), candidate("b", 80)}, Running: map[string]boxchoice.Load{}}
}
func placementResult(d edge.ForwardDecision, status int, holder string) edge.ForwardResult {
	return edge.ForwardResult{Outcome: edge.ForwardDone, Ref: d.Ref, Kind: d.Kind, Gen: d.Gen, PeerGen: d.PeerGen, Status: status, Holder: holder}
}
func TestPlacementExpiredOwner(t *testing.T) {
	now := time.Now()
	s := placementSnapshot(now)
	self := hafresh.Self{Ref: "a", IID: "i-a"}
	rt := registry.Route{Host: "shop.example.com", HA: true}
	for _, tc := range []struct {
		name, owner string
		expiry      time.Time
		want        PlacementKind
	}{
		{"self expired", hafresh.OwnerFor(self, 1, true), now.Add(-time.Second), Base},
		{"self equality", hafresh.OwnerFor(self, 1, true), now, Base},
		{"same iid different ref", hafresh.OwnerFor(hafresh.Self{Ref: "old", IID: "i-a"}, 1, true), now.Add(-time.Second), Base},
		{"peer expired", heldByB, now.Add(-time.Second), Recovery},
		{"peer equality", heldByB, now, Base},
		{"legacy", "legacy:2", now.Add(-time.Second), Base},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &hafresh.View{Lock: hafresh.Lock{Owner: tc.owner, ExpiresAt: tc.expiry}}
			d := DecidePlacement(rt, self, v, s, true, PlacementPeerView{}, now)
			if d.Kind != tc.want {
				t.Fatalf("%+v want %v", d, tc.want)
			}
		})
	}
	v := &hafresh.View{Lock: hafresh.Lock{Owner: heldByB, ExpiresAt: now.Add(-time.Second)}}
	for _, low := range []bool{false, true} {
		if low {
			s.Serving[1].MemFreeMiB = 0
		}
		if d := DecidePlacement(rt, self, v, s, true, PlacementPeerView{}, now); d.Kind != Recovery || d.Ref != "b" {
			t.Fatalf("recovery %+v", d)
		}
	}
	if d := DecidePlacement(rt, self, v, s, true, PlacementPeerView{Suspect: map[string]bool{"b": true}}, now); d.Kind != Base {
		t.Fatal(d)
	}
	s.Serving = s.Serving[:1]
	if d := DecidePlacement(rt, self, v, s, true, PlacementPeerView{}, now); d.Kind != Base {
		t.Fatal(d)
	}
}
func TestPlacementApplicability(t *testing.T) {
	now := time.Now()
	rt := registry.Route{Host: "shop.example.com", HA: true}
	self := hafresh.Self{Ref: "a"}
	for _, tc := range []struct {
		name   string
		v      *hafresh.View
		mutate func(*boxchoice.WakeSnapshot)
		want   PlacementKind
	}{
		{"switch off", &hafresh.View{Absent: true}, func(s *boxchoice.WakeSnapshot) { s.Enabled = false; s.LocalDenied = true }, Base},
		{"no snapshot", &hafresh.View{Absent: true}, func(s *boxchoice.WakeSnapshot) { s.Usable = false }, Base},
		{"probe failure", nil, func(*boxchoice.WakeSnapshot) {}, Base},
		{"malformed marker", &hafresh.View{Lock: hafresh.Lock{Release: &hafresh.Marker{V: 2, Box: "b", Clean: true}}}, func(*boxchoice.WakeSnapshot) {}, Base},
		{"clean releaser", &hafresh.View{Lock: hafresh.Lock{Release: &hafresh.Marker{V: 1, Box: "a", Clean: true}}}, func(*boxchoice.WakeSnapshot) {}, Place},
		{"roomiest", &hafresh.View{Absent: true}, func(*boxchoice.WakeSnapshot) {}, Place},
		{"denied no snapshot", nil, func(s *boxchoice.WakeSnapshot) { s.LocalDenied = true; s.Usable = false }, Refuse},
		{"saturation", &hafresh.View{Absent: true}, func(*boxchoice.WakeSnapshot) {}, Base},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := placementSnapshot(now)
			tc.mutate(&s)
			p := PlacementPeerView{Saturated: tc.name == "saturation"}
			d := DecidePlacement(rt, self, tc.v, s, true, p, now)
			if d.Kind != tc.want {
				t.Fatalf("%+v want %v", d, tc.want)
			}
		})
	}
}
func TestPlacementRefusalMarksSuspect(t *testing.T) {
	for _, tc := range []struct {
		name     string
		outcome  edge.ForwardOutcome
		status   int
		holder   string
		keepPeer bool
	}{
		{"none", edge.ForwardDone, 503, "none", false}, {"503", edge.ForwardDone, 503, "", false}, {"502", edge.ForwardDone, 502, "", false}, {"zero", edge.ForwardDone, 0, "", false}, {"out of view", edge.ForwardNotInView, 0, "", false}, {"dial", edge.ForwardUnreachable, 0, "", false},
		{"client canceled", edge.ForwardCanceled, 0, "", true},
	} {
		for _, clean := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/clean=%v", tc.name, clean), func(t *testing.T) {
				s := haService(t, "shop.example.com")
				s.rt.HA = true
				if clean {
					putLockFor(t, s.b, s.rt, markerBody(t, "b", "i-b", haFixOf(s.b).lifetime, 5, true))
				}
				clk := &fakeClock{t: time.Now()}
				s.a.holders.now = clk.now
				snap := placementSnapshot(clk.now())
				project := func() boxchoice.WakeSnapshot { return snap }
				d := s.a.ForwardTarget(context.Background(), s.rt, project)
				if d.Ref != "b" || d.Kind != edge.Placement {
					t.Fatalf("initial %+v", d)
				}
				r := placementResult(d, tc.status, tc.holder)
				r.Outcome = tc.outcome
				s.a.NoteForward(s.rt.Host, r)
				wantRef := ""
				if tc.keepPeer {
					wantRef = "b"
				}
				if d = s.a.ForwardTarget(context.Background(), s.rt, project); d.Ref != wantRef || d.Refuse {
					t.Fatalf("next %+v, want ref %q", d, wantRef)
				}
				other := s.rt
				other.Host = "other.example.com"
				if d = s.a.ForwardTarget(context.Background(), other, project); d.Ref != wantRef {
					t.Fatalf("cross host %+v", d)
				}
				if lockGets(s.b, s.rt) != 1 {
					t.Fatal("failure discarded observation")
				}
				clk.advance(10 * time.Second)
				if d = s.a.ForwardTarget(context.Background(), s.rt, project); d.Ref != "b" {
					t.Fatalf("expiry %+v", d)
				}
			})
		}
	}
}
func TestPlacementCachesObservationNotChoice(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	clk := &fakeClock{t: time.Now()}
	s.a.holders.now = clk.now
	snap := placementSnapshot(clk.now())
	project := func() boxchoice.WakeSnapshot { return snap }
	d := s.a.ForwardTarget(context.Background(), s.rt, project)
	s.a.NoteForward(s.rt.Host, placementResult(d, 200, ""))
	snap.Serving[0].MemFreeMiB = 90
	if d = s.a.ForwardTarget(context.Background(), s.rt, project); d.Ref != "" {
		t.Fatalf("choice pinned %+v", d)
	}
	if n := lockGets(s.b, s.rt); n != 1 {
		t.Fatalf("%d GETs", n)
	}
	snap.Serving[0].MemFreeMiB = 20
	d = s.a.ForwardTarget(context.Background(), s.rt, project)
	s.a.NoteForward(s.rt.Host, placementResult(d, 503, "b"))
	snap.Serving = nil
	clk.advance(11 * time.Second)
	if d = s.a.ForwardTarget(context.Background(), s.rt, project); d.Ref != "b" || d.Kind != edge.Holder {
		t.Fatal(d)
	}
	if n := lockGets(s.b, s.rt); n != 1 {
		t.Fatal(n)
	}
	clk.advance(time.Hour)
	s.a.ForwardTarget(context.Background(), s.rt, project)
	if n := lockGets(s.b, s.rt); n != 2 {
		t.Fatal(n)
	}
}
func TestPlacementSnapshotIsLazy(t *testing.T) {
	for _, mode := range []string{"cold", "positive", "suspect", "failed revalidation", "awake", "waking", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			s := haService(t, "shop.example.com")
			s.rt.HA = true
			clk := &fakeClock{t: time.Now()}
			s.a.holders.now = clk.now
			switch mode {
			case "positive":
				s.a.holders.set(s.rt.Host, "b")
			case "suspect", "failed revalidation":
				putLockFor(t, s.b, s.rt, leaseBody(t, heldByB, clk.now().Add(time.Minute)))
				s.a.holders.set(s.rt.Host, "b")
				s.a.holders.mu.Lock()
				gen := s.a.holders.holders[s.rt.Host].Value.(*holderEntry).gen
				s.a.holders.mu.Unlock()
				s.a.holders.unreachable(s.rt.Host, gen)
				if mode == "failed revalidation" {
					clk.advance(holderSuspectTTL)
					old := readHolderLock
					readHolderLock = func(context.Context, string, string, string) (hafresh.View, error) {
						return hafresh.View{}, context.DeadlineExceeded
					}
					t.Cleanup(func() { readHolderLock = old })
				}
			case "awake":
				s.a.entries[s.rt.Host] = &actEntry{route: s.rt, state: actAwake, proc: &fakeProc{}, rep: &fakeRep{}}
			case "waking":
				s.a.entries[s.rt.Host] = &actEntry{route: s.rt, state: actWaking}
			case "legacy":
				s.rt.HA = false
			}
			calls := 0
			d := s.a.ForwardTarget(context.Background(), s.rt, func() boxchoice.WakeSnapshot { calls++; return boxchoice.WakeSnapshot{} })
			if mode == "failed revalidation" && !d.Refuse {
				t.Fatalf("failed suspect revalidation must refuse: %+v", d)
			}
			want := 0
			if mode == "cold" {
				want = 1
			}
			if calls != want {
				t.Fatalf("projections %d want %d", calls, want)
			}
		})
	}
}
func TestPlacementSingleFlight(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	old := readHolderLock
	gate := make(chan struct{})
	var reads atomic.Int32
	readHolderLock = func(ctx context.Context, b, p, r string) (hafresh.View, error) {
		reads.Add(1)
		<-gate
		return old(ctx, b, p, r)
	}
	t.Cleanup(func() { readHolderLock = old })
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan edge.ForwardDecision, 1)
	go func() { first <- s.a.ForwardTarget(ctx, s.rt, nil) }()
	waitFor(t, "read", func() bool { return reads.Load() == 1 })
	got := make(chan edge.ForwardDecision, 20)
	for range 20 {
		go func() {
			got <- s.a.ForwardTarget(context.Background(), s.rt, func() boxchoice.WakeSnapshot { return placementSnapshot(time.Now()) })
		}()
	}
	cancel()
	select {
	case <-first:
	case <-time.After(time.Second):
		t.Fatal("canceled leader blocked")
	}
	close(gate)
	for range 20 {
		if d := recv(t, got); d.Ref != "b" {
			t.Fatal(d)
		}
	}
	if reads.Load() != 1 {
		t.Fatal(reads.Load())
	}
}
func TestPlacementProbeFailureUsesBase(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	old := readHolderLock
	readHolderLock = func(context.Context, string, string, string) (hafresh.View, error) {
		return hafresh.View{}, errors.New("unavailable")
	}
	t.Cleanup(func() { readHolderLock = old })
	if d := s.a.ForwardTarget(context.Background(), s.rt, func() boxchoice.WakeSnapshot { return placementSnapshot(time.Now()) }); d != (edge.ForwardDecision{}) {
		t.Fatal(d)
	}
}
func TestPlacementHintIsNotAHolder(t *testing.T) {
	for _, recovery := range []bool{false, true} {
		for _, status := range []int{200, 404, 503} {
			t.Run(http.StatusText(status)+map[bool]string{true: " recovery", false: " placement"}[recovery], func(t *testing.T) {
				s := haService(t, "shop.example.com")
				s.rt.HA = true
				if recovery {
					putLockFor(t, s.b, s.rt, leaseBody(t, heldByB, time.Now().Add(-time.Second)))
				}
				snap := placementSnapshot(time.Now())
				d := s.a.ForwardTarget(context.Background(), s.rt, func() boxchoice.WakeSnapshot { return snap })
				s.a.NoteForward(s.rt.Host, placementResult(d, status, ""))
				if _, pos, found := s.a.holders.get(s.rt.Host); pos || !found {
					t.Fatal("hint became holder or lost observation")
				}
			})
		}
	}
}

func TestPlacementRecoveryFailurePreservesTermination(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	putLockFor(t, s.b, s.rt, leaseBody(t, heldByB, time.Now().Add(-time.Minute)))
	oracle := &terminatedOracle{yes: map[string]bool{}}
	s.b.OwnerTerminated = oracle.terminated
	project := func() boxchoice.WakeSnapshot { return placementSnapshot(time.Now()) }
	d := s.a.ForwardTarget(context.Background(), s.rt, project)
	if d.Kind != edge.Recovery {
		t.Fatal(d)
	}
	if len(oracle.calls()) != 0 {
		t.Fatal("routing invented a termination proof")
	}
	r := placementResult(d, 0, "")
	r.Outcome = edge.ForwardUnreachable
	s.a.NoteForward(s.rt.Host, r)
	if d = s.a.ForwardTarget(context.Background(), s.rt, project); d.Ref != "" || d.Refuse {
		t.Fatalf("recovery blackout %+v", d)
	}
	if _, err := s.b.Acquire(context.Background(), s.rt); err == nil {
		t.Fatal("took alive peer's lock")
	}
	oracle.mu.Lock()
	oracle.yes["i-b"] = true
	oracle.mu.Unlock()
	if d = s.a.ForwardTarget(context.Background(), s.rt, project); d.Ref != "" || d.Refuse {
		t.Fatal(d)
	}
	l, err := s.b.Acquire(context.Background(), s.rt)
	if err != nil {
		t.Fatal(err)
	}
	releaseHALease(t, l)
	if n := lockGets(s.b, s.rt); n != 3 {
		t.Fatalf("%d ingress+acquire reads, want 3", n)
	}
}
func TestPlacementSwitchOff(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	s.a.OnHAOverCapacity = func(string, string, string) { t.Error("switch off paged") }
	if d := s.a.ForwardTarget(context.Background(), s.rt, func() boxchoice.WakeSnapshot { return boxchoice.WakeSnapshot{} }); d != (edge.ForwardDecision{}) {
		t.Fatal(d)
	}
	if _, err := s.wakeForTest(context.Background()); err != nil {
		t.Fatalf("local HA wake: %v", err)
	}
	held := haHeldByB(t)
	if d := held.a.ForwardTarget(context.Background(), held.rt, func() boxchoice.WakeSnapshot { t.Fatal("holder projected"); return boxchoice.WakeSnapshot{} }); d.Ref != "b" {
		t.Fatal(d)
	}
}
func TestPlacementRefusalKeepsObservation(t *testing.T) {
	for _, header := range []string{"none", ""} {
		t.Run("holder="+header, func(t *testing.T) {
			s := haService(t, "shop.example.com")
			s.rt.HA = true
			clk := &fakeClock{t: time.Now()}
			s.a.holders.now = clk.now
			project := func() boxchoice.WakeSnapshot { return placementSnapshot(clk.now()) }
			d := s.a.ForwardTarget(context.Background(), s.rt, project)
			s.a.NoteForward(s.rt.Host, placementResult(d, 503, header))
			for i := 0; i < 4; i++ {
				clk.advance(2 * time.Second)
				if d = s.a.ForwardTarget(context.Background(), s.rt, project); d.Ref != "" || d.Refuse {
					t.Fatal(d)
				}
				before := lockGets(s.b, s.rt)
				l, err := s.b.Acquire(context.Background(), s.rt)
				if i == 0 {
					if err != nil {
						t.Fatal(err)
					}
					releaseHALease(t, l)
				} else {
					var held *errLeaseHeld
					if !errors.As(err, &held) {
						t.Fatalf("local acquire must still validate the held lease: %v", err)
					}
				}
				if n := lockGets(s.b, s.rt) - before; n != 1 {
					t.Fatalf("acquire used %d GETs", n)
				}
			}
			if n := lockGets(s.b, s.rt); n != 5 {
				t.Fatalf("sliding observation: %d GETs, want 1+4", n)
			}
			clk.advance(2 * time.Second)
			s.a.ForwardTarget(context.Background(), s.rt, project)
			if n := lockGets(s.b, s.rt); n != 6 {
				t.Fatalf("original deadline: %d", n)
			}
		})
	}
}
func TestPlacementSuspectBox(t *testing.T) {
	now := time.Now()
	var p placementPeers
	token, ok := p.begin("b", now)
	if !ok {
		t.Fatal("begin")
	}
	fail := edge.ForwardResult{Kind: edge.Placement, Ref: "b", PeerGen: token, Outcome: edge.ForwardDone, Status: 503, Holder: "none"}
	p.note(fail, now)
	lateToken, _ := p.holderToken("b", now)
	p.note(edge.ForwardResult{Kind: edge.Placement, Ref: "b", PeerGen: lateToken, Outcome: edge.ForwardDone, Status: 404}, now)
	if !p.snapshot(now).Suspect["b"] {
		t.Fatal("ordinary error cleared suspicion")
	}
	p.note(fail, now.Add(9*time.Second))
	if p.snapshot(now.Add(10 * time.Second)).Suspect["b"] {
		t.Fatal("stale failure slid suspect deadline")
	}
	if _, ok := p.begin("b", now.Add(time.Second)); ok {
		t.Fatal("suspect admitted")
	}
	s := placementSnapshot(now)
	v := &hafresh.View{Lock: hafresh.Lock{Release: &hafresh.Marker{V: 1, Box: "b", Clean: true}}}
	if d := DecidePlacement(registry.Route{Host: "shop.example.com"}, hafresh.Self{Ref: "a"}, v, s, true, p.snapshot(now), now); d.Ref != "a" {
		t.Fatalf("suspect releaser chosen %+v", d)
	}
	token, _ = p.holderToken("b", now)
	p.note(edge.ForwardResult{Kind: edge.Holder, Ref: "b", PeerGen: token, Outcome: edge.ForwardDone, Status: 503, Holder: "b"}, now)
	p.note(fail, now.Add(time.Second))
	if p.snapshot(now).Suspect["b"] {
		t.Fatal("late failure poisoned holder answer")
	}
	token, _ = p.begin("b", now)
	p.note(edge.ForwardResult{Kind: edge.Placement, Ref: "b", PeerGen: token, Outcome: edge.ForwardDone, Status: 200}, now)
	p.note(edge.ForwardResult{Kind: edge.Placement, Ref: "b", PeerGen: token, Outcome: edge.ForwardUnreachable}, now)
	if p.snapshot(now).Suspect["b"] {
		t.Fatal("late failure poisoned success")
	}
	for i := 0; i < holderCacheMax; i++ {
		p.begin(fmt.Sprintf("ref-%d", i), now)
	}
	if len(p.refs) != holderCacheMax {
		t.Fatal(len(p.refs))
	}
	if _, ok := p.begin("overflow", now); ok {
		t.Fatal("unbounded")
	}
	token, _ = p.begin("b", now)
	p.note(edge.ForwardResult{Kind: edge.Placement, Ref: "b", PeerGen: token, Outcome: edge.ForwardUnreachable}, now)
	if !p.snapshot(now.Add(9 * time.Second)).Suspect["b"] {
		t.Fatal("active suspect evicted at bound")
	}
	if !p.snapshot(now).Saturated {
		t.Fatal("not saturated")
	}
	if _, ok := p.begin("after-idle", now.Add(10*time.Second)); !ok {
		t.Fatal("idle entries not reclaimed")
	}
}
func TestPlacementStaleResultCannotPoisonAcquire(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	d := s.a.ForwardTarget(context.Background(), s.rt, func() boxchoice.WakeSnapshot { return placementSnapshot(time.Now()) })
	if _, err := s.wakeForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	r := placementResult(d, 0, "")
	r.Outcome = edge.ForwardUnreachable
	s.a.NoteForward(s.rt.Host, r)
	if s.a.peers.snapshot(time.Now()).Suspect["b"] {
		t.Fatal("stale failure after acquire")
	}
	s.a.NoteForward(s.rt.Host, placementResult(d, 503, "b"))
	if _, _, found := s.a.holders.get(s.rt.Host); found {
		t.Fatal("stale header after acquire")
	}
}
func TestPlacementNoCapacityStillWakes(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	clk := &fakeClock{t: time.Now()}
	s.a.holders.now = clk.now
	pages := make(chan string, 4)
	s.a.OnHAOverCapacity = func(region, host, ref string) { pages <- region + "/" + host + "/" + ref }
	snap := placementSnapshot(clk.now())
	for i := range snap.Serving {
		snap.Serving[i].MemFreeMiB = 0
		snap.Serving[i].DiskFreeMiB = 0
	}
	snap.Serving = snap.Serving[:1]
	project := func() boxchoice.WakeSnapshot { return snap }
	for range 4 {
		if d := s.a.ForwardTarget(context.Background(), s.rt, project); d != (edge.ForwardDecision{}) {
			t.Fatal(d)
		}
	}
	select {
	case p := <-pages:
		if p != "ie/shop.example.com/a" {
			t.Fatal(p)
		}
	case <-time.After(time.Second):
		t.Fatal("no warning")
	}
	select {
	case <-pages:
		t.Fatal("page flood")
	default:
	}
	if n := lockGets(s.b, s.rt); n != 1 {
		t.Fatalf("page read store: %d", n)
	}
	clk.advance(time.Hour)
	snap = placementSnapshot(clk.now())
	snap.Serving = snap.Serving[:1]
	snap.Serving[0].MemFreeMiB = 0
	s.a.ForwardTarget(context.Background(), s.rt, project)
	select {
	case <-pages:
	case <-time.After(time.Second):
		t.Fatal("hour did not rearm")
	}
	if _, err := s.wakeForTest(context.Background()); err != nil {
		t.Fatalf("capacity blocked wake: %v", err)
	}
}
func TestPlacementDecisionLogIsBounded(t *testing.T) {
	logs := captureLog(t)
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	for range 20 {
		s.a.ForwardTarget(context.Background(), s.rt, func() boxchoice.WakeSnapshot { return placementSnapshot(time.Now()) })
	}
	if n := strings.Count(logs.String(), "HA placement host=shop.example.com"); n != 1 {
		t.Fatalf("%d log lines", n)
	}
	if !strings.Contains(logs.String(), "reason=roomiest") || !strings.Contains(logs.String(), "ref=b") || !strings.Contains(logs.String(), "generation=") {
		t.Fatal(logs.String())
	}
	for i := range holderCacheMax + 1 {
		s.a.observePlacement(fmt.Sprintf("host-%d", i), PlacementDecision{Reason: "base-no-snapshot"}, boxchoice.WakeSnapshot{}, nil, time.Now())
	}
	if len(s.a.placementLog.hosts) > holderCacheMax {
		t.Fatal("unbounded logs")
	}
	if n := lockGets(s.b, s.rt); n != 1 {
		t.Fatalf("logging used %d reads", n)
	}
}

func TestPlacementStaleSelfUsesBase(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	snap := placementSnapshot(time.Now())
	snap.Usable = false
	d := s.a.ForwardTarget(context.Background(), s.rt, func() boxchoice.WakeSnapshot { return snap })
	if d != (edge.ForwardDecision{}) {
		t.Fatal(d)
	}
	putLockFor(t, s.b, s.rt, leaseBody(t, heldByB, time.Now().Add(time.Minute)))
	if _, err := s.b.Acquire(context.Background(), s.rt); err == nil {
		t.Fatal("cached free observation bypassed held lease")
	}
	snap.LocalDenied = true
	if d = s.a.ForwardTarget(context.Background(), s.rt, func() boxchoice.WakeSnapshot { return snap }); !d.Unavailable || s.wokeHere() {
		t.Fatalf("explicit denial %+v", d)
	}
}
func TestPlacementNoSnapshotUsesBase(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	if d := s.a.ForwardTarget(context.Background(), s.rt, func() boxchoice.WakeSnapshot { return boxchoice.WakeSnapshot{Enabled: true} }); d != (edge.ForwardDecision{}) {
		t.Fatal(d)
	}
	if _, err := s.wakeForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
}
func TestPlacementPrefersCleanReleaser(t *testing.T) {
	now := time.Now()
	snap := placementSnapshot(now)
	rt := registry.Route{Host: "shop.example.com"}
	v := &hafresh.View{Lock: hafresh.Lock{Release: &hafresh.Marker{V: 1, Box: "a", Clean: true}}}
	if d := DecidePlacement(rt, hafresh.Self{Ref: "a"}, v, snap, true, PlacementPeerView{}, now); d.Ref != "a" || d.Reason != "clean-releaser" {
		t.Fatal(d)
	}
	v.Lock.Release.Clean = false
	if d := DecidePlacement(rt, hafresh.Self{Ref: "a"}, v, snap, true, PlacementPeerView{}, now); d.Ref != "b" || d.Reason != "roomiest" {
		t.Fatal(d)
	}
	snap.LocalDenied = true
	v.Lock.Release.Clean = true
	if d := DecidePlacement(rt, hafresh.Self{Ref: "a"}, v, snap, true, PlacementPeerView{}, now); d.Ref != "b" {
		t.Fatalf("non-serving self chosen %+v", d)
	}
}
func TestPlacementChoosesRoomiest(t *testing.T) {
	now := time.Now()
	snap := placementSnapshot(now)
	rt := registry.Route{Host: "shop.example.com", Account: "acct", App: "shop"}
	if d := DecidePlacement(rt, hafresh.Self{Ref: "a"}, &hafresh.View{Absent: true}, snap, true, PlacementPeerView{}, now); d.Ref != "b" {
		t.Fatal(d)
	}
	snap.Running["b"] = boxchoice.Load{Apps: map[string]int{"acct/shop": 1}}
	if d := DecidePlacement(rt, hafresh.Self{Ref: "a"}, &hafresh.View{Absent: true}, snap, true, PlacementPeerView{}, now); d.Ref != "a" {
		t.Fatal(d)
	}
}
func TestPlacementHeldOwnerWins(t *testing.T) {
	s := haHeldByB(t)
	d := s.a.ForwardTarget(context.Background(), s.rt, func() boxchoice.WakeSnapshot {
		t.Fatal("held owner reached placement")
		return placementSnapshot(time.Now())
	})
	if d.Ref != "b" || d.Kind != edge.Holder {
		t.Fatal(d)
	}
}

// N-HA12 uses the reference epoch even after a negative observation expires
// or another request re-reads it. The forward can take up to thirty seconds.
func TestPlacementSlowOutcome(t *testing.T) {
	for _, kind := range []edge.ForwardKind{edge.Placement, edge.Recovery} {
		for _, reread := range []bool{false, true} {
			for _, status := range []int{503, 200} {
				t.Run(fmt.Sprintf("kind=%d/reread=%v/status=%d", kind, reread, status), func(t *testing.T) {
					s := haService(t, "shop.example.com")
					s.rt.HA = true
					clk := &fakeClock{t: time.Now()}
					s.a.holders.now = clk.now
					if kind == edge.Recovery {
						putLockFor(t, s.b, s.rt, leaseBody(t, heldByB, clk.now().Add(-time.Second)))
					}
					snap := placementSnapshot(clk.now())
					project := func() boxchoice.WakeSnapshot { return snap }
					first := s.a.ForwardTarget(context.Background(), s.rt, project)
					if first.Ref != "b" || first.Kind != kind {
						t.Fatalf("initial %+v", first)
					}
					clk.advance(12 * time.Second)
					latest := first
					if reread {
						latest = s.a.ForwardTarget(context.Background(), s.rt, project)
						if latest.Ref != "b" || latest.Gen == first.Gen {
							t.Fatalf("re-read %+v, first %+v", latest, first)
						}
					}
					s.a.NoteForward(s.rt.Host, placementResult(first, status, ""))
					if status == 200 {
						// An older failure cannot overwrite the newer reference success.
						s.a.NoteForward(s.rt.Host, placementResult(latest, 503, "none"))
						if s.a.peers.snapshot(clk.now()).Suspect["b"] {
							t.Fatal("late failure poisoned slow success")
						}
						return
					}
					if !s.a.peers.snapshot(clk.now()).Suspect["b"] {
						t.Fatal("slow failure was not recorded")
					}
					if next := s.a.ForwardTarget(context.Background(), s.rt, project); next.Ref != "" || next.Refuse || next.Unavailable {
						t.Fatalf("next request must avoid b and preserve local recovery: %+v", next)
					}
					clk.advance(9 * time.Second)
					if !s.a.peers.snapshot(clk.now()).Suspect["b"] {
						t.Fatal("suspicion did not last ten seconds from the outcome")
					}
					clk.advance(time.Second)
					if next := s.a.ForwardTarget(context.Background(), s.rt, project); next.Ref != "b" || next.Kind != kind {
						t.Fatalf("reference not readmitted after ten seconds: %+v", next)
					}
				})
			}
		}
	}
}

func TestPlacementDecisionLogAfterLostRace(t *testing.T) {
	for _, denied := range []bool{false, true} {
		t.Run(fmt.Sprintf("denied=%v", denied), func(t *testing.T) {
			logs := captureLog(t)
			s := haService(t, "shop.example.com")
			s.rt.HA = true
			d := s.a.ForwardTarget(context.Background(), s.rt, func() boxchoice.WakeSnapshot {
				// Invalidate the observation after resolution, before attempt tagging.
				s.a.holders.drop(s.rt.Host)
				snap := placementSnapshot(time.Now())
				snap.LocalDenied = denied
				return snap
			})
			kind := "Base"
			if denied {
				kind = "Refuse"
			}
			if d.Ref != "" || d.Unavailable != denied {
				t.Fatalf("lost race %+v", d)
			}
			if !strings.Contains(logs.String(), "kind="+kind+" ref= reason=base-no-observation") {
				t.Fatalf("log does not match returned decision: %s", logs.String())
			}
		})
	}
}

func TestPlacementBusyPeerUsesSurvivor(t *testing.T) {
	logs := captureLog(t)
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	now := time.Now()
	token, _ := s.a.peers.begin("b", now)
	s.a.peers.note(edge.ForwardResult{Kind: edge.Placement, Ref: "b", PeerGen: token, Outcome: edge.ForwardUnreachable}, now)
	snap := placementSnapshot(now)
	snap.LocalDenied = true
	survivor := snap.Serving[1]
	survivor.BoxID = "c"
	snap.Serving = append(snap.Serving, survivor)
	d := s.a.ForwardTarget(context.Background(), s.rt, func() boxchoice.WakeSnapshot { return snap })
	if d.Ref != "c" || d.Kind != edge.Placement || d.PeerGen == 0 || d.Unavailable {
		t.Fatalf("busy peer hid survivor: %+v", d)
	}
	if !strings.Contains(logs.String(), "kind=Place ref=c reason=roomiest") {
		t.Fatalf("busy-peer log: %s", logs.String())
	}
}

func TestPlacementStaleResultCannotPoisonHolder(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	d := s.a.ForwardTarget(context.Background(), s.rt, func() boxchoice.WakeSnapshot { return placementSnapshot(time.Now()) })
	s.a.holders.set(s.rt.Host, "c")
	s.a.NoteForward(s.rt.Host, placementResult(d, 503, "none"))
	if s.a.peers.snapshot(time.Now()).Suspect["b"] {
		t.Fatal("superseded hint poisoned reference after a newer holder")
	}
	if ref, positive, _ := s.a.holders.get(s.rt.Host); ref != "c" || !positive {
		t.Fatalf("superseded hint replaced holder: %q positive=%v", ref, positive)
	}
}

func TestPlacementCanceledPreservesPeerState(t *testing.T) {
	for _, kind := range []edge.ForwardKind{edge.Placement, edge.Recovery, edge.Holder} {
		for _, suspect := range []bool{false, true} {
			t.Run(fmt.Sprintf("kind=%d/suspect=%v", kind, suspect), func(t *testing.T) {
				now := time.Now()
				var p placementPeers
				token, _ := p.begin("b", now)
				if suspect {
					p.note(edge.ForwardResult{Ref: "b", Kind: edge.Placement, PeerGen: token, Outcome: edge.ForwardUnreachable}, now)
				}
				before, seq := *p.refs["b"], p.seq
				// Cancellation is not evidence, even with response fields present.
				p.note(edge.ForwardResult{Ref: "b", Kind: kind, PeerGen: before.epoch, Outcome: edge.ForwardCanceled, Status: 200, Holder: "b"}, now.Add(time.Second))
				if after := *p.refs["b"]; after != before || p.seq != seq {
					t.Fatalf("cancellation changed peer: before=%+v after=%+v seq=%d/%d", before, after, seq, p.seq)
				}
			})
		}
	}
}

func TestPlacementCanceledRetry(t *testing.T) {
	for _, kind := range []edge.ForwardKind{edge.Placement, edge.Recovery, edge.Holder} {
		t.Run(fmt.Sprintf("kind=%d", kind), func(t *testing.T) {
			s := haService(t, "shop.example.com")
			s.rt.HA = true
			clk := &fakeClock{t: time.Now()}
			s.a.holders.now = clk.now
			if kind != edge.Placement {
				expiry := clk.now().Add(-time.Second)
				if kind == edge.Holder {
					expiry = clk.now().Add(time.Minute)
				}
				putLockFor(t, s.b, s.rt, leaseBody(t, heldByB, expiry))
			}
			project := func() boxchoice.WakeSnapshot { return placementSnapshot(clk.now()) }
			first := s.a.ForwardTarget(context.Background(), s.rt, project)
			if first.Ref != "b" || first.Kind != kind {
				t.Fatalf("initial %+v", first)
			}
			r := placementResult(first, 0, "")
			r.Outcome = edge.ForwardCanceled
			s.a.NoteForward(s.rt.Host, r)
			if next := s.a.ForwardTarget(context.Background(), s.rt, project); next != first {
				t.Fatalf("retry %+v, want unchanged decision %+v", next, first)
			}
			if n := lockGets(s.b, s.rt); n != 1 {
				t.Fatalf("retry used %d GETs, want 1 total", n)
			}
		})
	}
}

func TestPlacementCanceledDialCompletion(t *testing.T) {
	for _, kind := range []edge.ForwardKind{edge.Placement, edge.Recovery} {
		t.Run(fmt.Sprintf("kind=%d", kind), func(t *testing.T) {
			s := haService(t, "shop.example.com")
			s.rt.HA = true
			clk := &fakeClock{t: time.Now()}
			s.a.holders.now = clk.now
			if kind == edge.Recovery {
				putLockFor(t, s.b, s.rt, leaseBody(t, heldByB, clk.now().Add(-time.Second)))
			}
			project := func() boxchoice.WakeSnapshot { return placementSnapshot(clk.now()) }
			d := s.a.ForwardTarget(t.Context(), s.rt, project)
			if d.Ref != "b" || d.Kind != kind {
				t.Fatal(d)
			}
			r := placementResult(d, 0, "")
			r.Outcome = edge.ForwardCanceled
			s.a.NoteForward(s.rt.Host, r)
			if next := s.a.ForwardTarget(t.Context(), s.rt, project); next != d {
				t.Fatal("cancel changed decision", next)
			}
			r.Outcome = edge.ForwardUnreachable
			s.a.NoteForward(s.rt.Host, r)
			clk.advance(10*time.Second - time.Nanosecond)
			if next := s.a.ForwardTarget(t.Context(), s.rt, project); next.Ref == "b" {
				t.Fatal("failed dial was not excluded", next)
			}
			clk.advance(time.Nanosecond)
			if next := s.a.ForwardTarget(t.Context(), s.rt, project); next.Ref != "b" {
				t.Fatal("peer not readmitted after 10 seconds", next)
			}
		})
	}
}
