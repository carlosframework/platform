package replicas

import (
	"encoding/json"
	"errors"
	"math/rand"
	"slices"
	"testing"
	"time"
)

var deployNow = time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

func releasedDeploy() Deploy {
	return Deploy{ID: "deploy-2", Incarnation: "life", Target: Build{Version: "v2", Digest: "canonical-2"}, Phase: "released", Term: "term-a", LastGood: Build{Version: "v2", Digest: "canonical-2"}, Revision: 3}
}

func coordinatorA() Coordinator {
	return Coordinator{Term: "term-a", Box: "a", BootID: "boot", ExpiresAt: deployNow.Add(time.Minute)}
}

func coordinatorChange(d Deploy, op string) DeployChange {
	return DeployChange{Op: op, ID: d.ID, Term: "term-a", Box: "a", Revision: d.Revision, Target: d.Target}
}

func mustNext(t *testing.T, d Deploy, c DeployChange) Deploy {
	t.Helper()
	next, err := NextDeploy(d, c, coordinatorA(), deployNow)
	if err != nil {
		t.Fatalf("%s: %v", c.Op, err)
	}
	if next.Revision != d.Revision+1 {
		t.Fatalf("%s: revision %d after %d", c.Op, next.Revision, d.Revision)
	}
	return next
}

// TestReplicaDeployTransitionCAS: every swap op names the exact attempt,
// pinned digest, live term of the calling box and the expected revision; an
// ack names the permit's box and revision; illegal edges and late results
// are refused, and a refusal leaves the input untouched.
func TestReplicaDeployTransitionCAS(t *testing.T) {
	d := releasedDeploy()
	order := coordinatorChange(d, "order")
	order.Order = []string{"a", "b"}
	ordered := mustNext(t, d, order)
	permit := coordinatorChange(ordered, "permit")
	permit.Grant = "a"
	granted := mustNext(t, ordered, permit)
	if granted.Swap.ActiveBox != "a" || granted.Swap.Permit != granted.Revision {
		t.Fatalf("permit: %+v", granted.Swap)
	}
	ack := DeployChange{Op: "ack", ID: granted.ID, Box: "a", Revision: granted.Revision, Target: granted.Target, Permit: granted.Swap.Permit, Switched: true}
	acked := mustNext(t, granted, ack)
	if acked.Swap.ActiveBox != "" || !slices.Equal(acked.Swap.Completed, []string{"a"}) {
		t.Fatalf("ack: %+v", acked.Swap)
	}

	refused := []struct {
		name string
		cur  Deploy
		c    func(DeployChange) DeployChange
		base DeployChange
		co   Coordinator
		now  time.Time
	}{
		{name: "wrong id", cur: ordered, base: permit, c: func(c DeployChange) DeployChange { c.ID = "deploy-1"; return c }},
		{name: "target digest", cur: ordered, base: permit, c: func(c DeployChange) DeployChange { c.Target.Digest = "other"; return c }},
		{name: "target version", cur: ordered, base: permit, c: func(c DeployChange) DeployChange { c.Target.Version = "v3"; return c }},
		{name: "empty digest", cur: Deploy{ID: "x", Phase: "released", Target: Build{Version: "v2"}}, base: DeployChange{Op: "order", ID: "x", Term: "term-a", Box: "a", Target: Build{Version: "v2"}, Order: []string{"a"}}, c: func(c DeployChange) DeployChange { return c }},
		{name: "term", cur: ordered, base: permit, c: func(c DeployChange) DeployChange { c.Term = "term-old"; return c }},
		{name: "expired term", cur: ordered, base: permit, now: deployNow.Add(time.Hour), c: func(c DeployChange) DeployChange { return c }},
		{name: "other box as coordinator", cur: ordered, base: permit, c: func(c DeployChange) DeployChange { c.Box = "b"; return c }},
		{name: "stale revision", cur: ordered, base: permit, c: func(c DeployChange) DeployChange { c.Revision--; return c }},
		{name: "future revision", cur: ordered, base: permit, c: func(c DeployChange) DeployChange { c.Revision++; return c }},
		{name: "permit out of order", cur: ordered, base: permit, c: func(c DeployChange) DeployChange { c.Grant = "b"; return c }},
		{name: "second permit", cur: granted, base: coordinatorChange(granted, "permit"), c: func(c DeployChange) DeployChange { c.Grant = "b"; return c }},
		{name: "permit renewed for the active box", cur: granted, base: coordinatorChange(granted, "permit"), c: func(c DeployChange) DeployChange { c.Grant = "a"; return c }},
		{name: "order twice", cur: ordered, base: coordinatorChange(ordered, "order"), c: func(c DeployChange) DeployChange { c.Order = []string{"a"}; return c }},
		{name: "unsorted order", cur: d, base: order, c: func(c DeployChange) DeployChange { c.Order = []string{"b", "a"}; return c }},
		{name: "duplicate order", cur: d, base: order, c: func(c DeployChange) DeployChange { c.Order = []string{"a", "a"}; return c }},
		{name: "bootstrap of two", cur: d, base: order, c: func(c DeployChange) DeployChange { c.Bootstrap = true; return c }},
		{name: "done early", cur: acked, base: coordinatorChange(acked, "done"), c: func(c DeployChange) DeployChange { return c }},
		{name: "done with open permit", cur: granted, base: coordinatorChange(granted, "done"), c: func(c DeployChange) DeployChange { return c }},
		{name: "ack from other box", cur: granted, base: ack, c: func(c DeployChange) DeployChange { c.Box = "b"; return c }},
		{name: "ack wrong permit", cur: granted, base: ack, c: func(c DeployChange) DeployChange { c.Permit--; return c }},
		{name: "ack with a term", cur: granted, base: ack, c: func(c DeployChange) DeployChange { c.Term = "term-a"; return c }},
		{name: "late ack", cur: acked, base: ack, c: func(c DeployChange) DeployChange { c.Revision = acked.Revision; return c }},
		{name: "unknown op", cur: ordered, base: permit, c: func(c DeployChange) DeployChange { c.Op = "released"; return c }},
		{name: "no skip op", cur: acked, base: coordinatorChange(acked, "skip"), c: func(c DeployChange) DeployChange { c.Grant = "b"; return c }},
	}
	for _, phase := range []string{"pending", "releasing", "failed", "unknown", "done"} {
		cur := d
		cur.Phase = phase
		refused = append(refused, struct {
			name string
			cur  Deploy
			c    func(DeployChange) DeployChange
			base DeployChange
			co   Coordinator
			now  time.Time
		}{name: "order after " + phase, cur: cur, base: order, c: func(c DeployChange) DeployChange { return c }})
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			co, now := coordinatorA(), deployNow
			if tc.now != (time.Time{}) {
				now = tc.now
			}
			before := tc.cur.Clone()
			next, err := NextDeploy(tc.cur, tc.c(tc.base), co, now)
			if err == nil || next.ID != "" {
				t.Fatalf("accepted: %+v", next)
			}
			if tc.cur.Revision != before.Revision || !slices.Equal(tc.cur.Swap.Order, before.Swap.Order) || tc.cur.Swap.ActiveBox != before.Swap.ActiveBox {
				t.Fatal("refusal changed the input")
			}
		})
	}

	// Retry rereads every guard: the same permit retried after a halt landed
	// is refused even though nothing else about the request changed.
	halted := mustNext(t, granted, coordinatorChange(granted, "halt"))
	if !halted.Swap.Halted || halted.Swap.ActiveBox != "a" || halted.Phase != "released" {
		t.Fatalf("halt: %+v", halted)
	}
	retry := permit
	retry.Revision = halted.Revision
	if _, err := NextDeploy(halted, retry, coordinatorA(), deployNow); err == nil {
		t.Fatal("permit after halt")
	}
	// The halted permit's own box still resolves it, without completing it
	// unless it switched, and the ack cannot grant anything.
	late := ack
	late.Revision = halted.Revision
	late.Switched = false
	resolved := mustNext(t, halted, late)
	if resolved.Swap.ActiveBox != "" || len(resolved.Swap.Completed) != 0 || !resolved.Swap.Halted {
		t.Fatalf("halted ack: %+v", resolved.Swap)
	}
}

// TestReplicaDeployNewAttemptRules is R9 and R2 at the writer's rule: the
// record's attempt for this lifetime and target wins in every phase; a new ID
// needs a changed target or lifetime or an unconsumed retry; nothing replaces
// an unresolved permit; LastGood survives failures and normalizes legacy.
func TestReplicaDeployNewAttemptRules(t *testing.T) {
	target := Build{Version: "v2", Digest: "canonical-2"}
	fresh := Deploy{ID: "fresh", Incarnation: "life", Target: target, Phase: "pending", Term: "term-b"}
	for _, phase := range []string{"released", "failed", "unknown", "done"} {
		old := &Deploy{ID: "old", Incarnation: "life", Target: target, Phase: phase, Term: "term-a"}
		if err := NewAttemptAllowed(old, fresh); err == nil {
			t.Fatalf("%s: fresh ID for an unchanged target", phase)
		}
		if DurableAttempt(old, "life", target) != old {
			t.Fatalf("%s: durable attempt not adopted", phase)
		}
		changed := fresh
		changed.Target = Build{Version: "v3", Digest: "canonical-3"}
		if err := NewAttemptAllowed(old, changed); err != nil {
			t.Fatalf("%s: changed target refused: %v", phase, err)
		}
		retry := fresh
		retry.RetryOf = "old"
		err := NewAttemptAllowed(old, retry)
		if phase == "failed" || phase == "unknown" {
			if err == nil {
				t.Fatalf("%s: retry without a durable request", phase)
			}
			old.RetryOf = "old"
			if DurableAttempt(old, "life", target) != nil {
				t.Fatalf("%s: requested retry still adopted", phase)
			}
			if err := NewAttemptAllowed(old, retry); err != nil {
				t.Fatalf("%s: requested retry refused: %v", phase, err)
			}
			if err := NewAttemptAllowed(old, fresh); err == nil {
				t.Fatalf("%s: requested retry consumed without RetryOf", phase)
			}
			// Consumed: the new attempt carries RetryOf and is itself adopted.
			consumed := &Deploy{ID: "fresh", Incarnation: "life", Target: target, Phase: "pending", Term: "term-b", RetryOf: "old"}
			if RetryRequested(consumed) || DurableAttempt(consumed, "life", target) != consumed {
				t.Fatalf("%s: consumed retry is not durable", phase)
			}
			again := retry
			again.ID = "third"
			if err := NewAttemptAllowed(consumed, again); err == nil {
				t.Fatalf("%s: consumed retry minted twice", phase)
			}
		} else if err == nil {
			t.Fatalf("%s: retry of a passed release", phase)
		}
	}
	// A pending attempt of a dead term is retaken, not replaced.
	pending := &Deploy{ID: "old", Incarnation: "life", Target: target, Phase: "pending", Term: "term-a"}
	if err := NewAttemptAllowed(pending, fresh); err == nil {
		t.Fatal("pending replaced for an unchanged target")
	}
	// An unresolved permit blocks any new attempt, halted or not.
	for _, halted := range []bool{false, true} {
		open := &Deploy{ID: "old", Incarnation: "life", Target: target, Phase: "released", Swap: Swap{Order: []string{"a", "b"}, ActiveBox: "a", Permit: 4, Halted: halted}}
		changed := fresh
		changed.Target = Build{Version: "v3", Digest: "canonical-3"}
		if err := NewAttemptAllowed(open, changed); !errors.Is(err, ErrFenced) {
			t.Fatalf("halted=%t: new attempt over an open permit: %v", halted, err)
		}
		if Retryable(open) {
			t.Fatal("retry requested over an open permit")
		}
	}
	// LastGood: written at released, carried by every begin, never cleared.
	legacy := &Deploy{ID: "old", Incarnation: "life", Target: target, Phase: "released"}
	if got := CarryLastGood(legacy, "life"); got != target {
		t.Fatalf("legacy released not normalized: %+v", got)
	}
	failed := &Deploy{ID: "old", Incarnation: "life", Target: Build{Version: "v3", Digest: "c3"}, Phase: "failed", LastGood: target}
	if got := CarryLastGood(failed, "life"); got != target {
		t.Fatalf("failure cleared LastGood: %+v", got)
	}
	if got := CarryLastGood(failed, "other-life"); got != (Build{}) {
		t.Fatalf("LastGood crossed lifetimes: %+v", got)
	}
	legacyFailed := &Deploy{ID: "old", Incarnation: "life", Target: target, Phase: "failed"}
	if got := CarryLastGood(legacyFailed, "life"); got != (Build{}) {
		t.Fatalf("legacy failure invented LastGood: %+v", got)
	}
}

// deploySim is a randomized world: one durable Deploy, coordinators that
// crash and change term, and boxes that see delayed, duplicated, reordered
// or lost copies of the record and act on them.
type deploySim struct {
	rng       *rand.Rand
	durable   Deploy
	co        Coordinator
	boxes     []string
	inbox     map[string][]Deploy // stale record copies in flight to each box
	acked     map[string]uint64   // each box's memory of permits it acked
	switched  map[string]bool     // box serves the target
	starts    int                 // target generations started on permits
	mid       map[string]uint64   // box mid-switch on this permit
	seen      map[string]uint64   // newest revision each box observed
	terms     int
	accepted  int
	maxActive int
}

func (s *deploySim) apply(c DeployChange) bool {
	next, err := NextDeploy(s.durable, c, s.co, deployNow)
	if err != nil {
		return false
	}
	if c.Op == "ack" && next.Swap.ActiveBox != "" {
		panic("an ack granted a permit")
	}
	s.durable = next
	s.accepted++
	for _, b := range s.boxes {
		if s.rng.Intn(4) != 0 { // a lost copy never arrives
			s.inbox[b] = append(s.inbox[b], next.Clone())
		}
	}
	return true
}

func (s *deploySim) coordinatorStep() {
	d := s.durable
	if d.Phase != "released" || d.Swap.Halted || d.Swap.ActiveBox != "" {
		return
	}
	c := DeployChange{ID: d.ID, Term: s.co.Term, Box: s.co.Box, Revision: d.Revision, Target: d.Target}
	switch next := d.Swap.NextSwapBox(); {
	case len(d.Swap.Order) == 0:
		c.Op, c.Order = "order", slices.Clone(s.boxes)
	case next != "":
		c.Op, c.Grant = "permit", next
	default:
		c.Op = "done"
	}
	// A stale coordinator view sometimes sends an older revision.
	if s.rng.Intn(5) == 0 && c.Revision > 0 {
		c.Revision--
	}
	s.apply(c)
	if s.rng.Intn(3) == 0 { // duplicate delivery
		s.apply(c)
	}
}

func (s *deploySim) boxStep(b string) {
	q := s.inbox[b]
	if len(q) == 0 {
		return
	}
	i := s.rng.Intn(len(q)) // reordered delivery
	view := q[i]
	s.inbox[b] = append(q[:i:i], q[i+1:]...)
	if s.rng.Intn(4) == 0 { // duplicate stays queued
		s.inbox[b] = append(s.inbox[b], view)
	}
	// The worker keeps the newest observation (Note): an older copy is dropped.
	if view.Revision < s.seen[b] {
		return
	}
	s.seen[b] = view.Revision
	if view.Swap.ActiveBox == b && view.Swap.Permit != 0 && s.acked[b] != view.Swap.Permit && s.mid[b] != view.Swap.Permit {
		if !ReleasePassed(view.Phase) {
			panic("permit on an unreleased attempt")
		}
		s.mid[b] = view.Swap.Permit
		if !s.switched[b] {
			s.starts++
		}
	}
	if p := s.mid[b]; p != 0 {
		switched := s.rng.Intn(5) != 0
		ack := DeployChange{Op: "ack", ID: view.ID, Box: b, Revision: view.Revision, Target: view.Target, Permit: p, Switched: switched}
		if s.rng.Intn(3) == 0 {
			ack.Revision = s.durable.Revision // a reread
		}
		if s.apply(ack) {
			s.acked[b] = p
			s.seen[b] = s.durable.Revision
			delete(s.mid, b)
			s.switched[b] = s.switched[b] || switched
		}
	}
	// A rogue box replays any permit it saw for another box.
	if other := view.Swap.ActiveBox; other != "" && other != b {
		rogue := DeployChange{Op: "ack", ID: view.ID, Box: b, Revision: s.durable.Revision, Target: view.Target, Permit: view.Swap.Permit, Switched: true}
		if s.apply(rogue) {
			panic("a box acked another box's permit")
		}
	}
}

// TestReplicaOnlyOneOutstandingPermit: under duplicated, reordered and
// lost messages, coordinator crashes and box crashes, at most one box is
// ever switching, permits follow the order, an unreleased attempt starts
// no target, and only the matching ACK clears ActiveBox.
func TestReplicaOnlyOneOutstandingPermit(t *testing.T) {
	dones, starts, halts := 0, 0, 0
	for seed := int64(1); seed <= 400; seed++ {
		rng := rand.New(rand.NewSource(seed))
		phase := []string{"released", "released", "released", "failed", "unknown", "pending", "releasing"}[rng.Intn(7)]
		d := releasedDeploy()
		d.Phase = phase
		s := &deploySim{rng: rng, durable: d, co: coordinatorA(), boxes: []string{"a", "b", "c"}, inbox: map[string][]Deploy{}, acked: map[string]uint64{}, switched: map[string]bool{}, mid: map[string]uint64{}, seen: map[string]uint64{}}
		for step := 0; step < 300; step++ {
			switch r := rng.Intn(10); {
			case r < 3:
				s.coordinatorStep()
			case r == 3 && rng.Intn(6) == 0:
				// The coordinator dies; a successor takes a new term on any box.
				s.terms++
				s.co = Coordinator{Term: "term-" + string(rune('b'+s.terms)), Box: s.boxes[rng.Intn(3)], BootID: "boot", ExpiresAt: deployNow.Add(time.Minute)}
			case r == 4 && rng.Intn(6) == 0:
				// A box restarts and forgets what it was doing; a stop proof
				// is lost with it, so its permit stays unresolved.
				// Messages to the old process are lost; the new one starts from
				// a fresh read of the record.
				b := s.boxes[rng.Intn(3)]
				delete(s.acked, b)
				delete(s.mid, b)
				delete(s.seen, b)
				s.inbox[b] = []Deploy{s.durable.Clone()}
			case r == 5 && rng.Intn(8) == 0 && s.durable.Phase == "released" && len(s.durable.Swap.Order) != 0:
				s.apply(DeployChange{Op: "halt", ID: s.durable.ID, Term: s.co.Term, Box: s.co.Box, Revision: s.durable.Revision, Target: s.durable.Target})
			default:
				s.boxStep(s.boxes[rng.Intn(3)])
			}
			if len(s.mid) > s.maxActive {
				s.maxActive = len(s.mid)
			}
			sw := s.durable.Swap
			activePermits := 0
			if sw.ActiveBox != "" {
				activePermits = 1
				if sw.ActiveBox != sw.NextSwapBox() {
					t.Fatalf("seed %d: permit %s is not the next ordered box %+v", seed, sw.ActiveBox, sw)
				}
			}
			if activePermits > 1 || len(s.mid) > 1 {
				t.Fatalf("seed %d: %d permits, %d boxes switching", seed, activePermits, len(s.mid))
			}
			for b, p := range s.mid {
				if sw.ActiveBox != b || sw.Permit != p {
					t.Fatalf("seed %d: %s switching on permit %d, durable holds %s/%d", seed, b, p, sw.ActiveBox, sw.Permit)
				}
			}
			if !slices.Equal(sw.Completed, sw.Order[:len(sw.Completed)]) {
				t.Fatalf("seed %d: completed %v is not an order prefix of %v", seed, sw.Completed, sw.Order)
			}
		}
		if !ReleasePassed(phase) && (s.starts != 0 || s.accepted != 0) {
			t.Fatalf("seed %d: release %s started %d targets, %d transitions", seed, phase, s.starts, s.accepted)
		}
		starts += s.starts
		if s.durable.Phase == "done" {
			dones++
			if !slices.Equal(s.durable.Swap.Completed, s.boxes) {
				t.Fatalf("seed %d: done before every box switched: %+v", seed, s.durable.Swap)
			}
		}
		if s.durable.Swap.Halted {
			halts++
		}
	}
	// The world must actually reach both ends, or the invariants say nothing.
	if dones == 0 || halts == 0 || starts == 0 {
		t.Fatalf("simulation never progressed: done=%d halted=%d starts=%d", dones, halts, starts)
	}
	t.Logf("done=%d halted=%d starts=%d", dones, halts, starts)
}

// TestReplicaSwapAllowsOnlyPermittedTarget is the launch rule every path
// asks (Task 2): a box runs the attempt's target only after its release
// passed and the box completed its switch, holds the permit, or the deploy
// is done. Otherwise it runs the baseline: LastGood before the release
// passes, and after it the LastGood the attempt began with (Previous).
func TestReplicaSwapAllowsOnlyPermittedTarget(t *testing.T) {
	good := Build{Version: "v1", Digest: "canonical-1"}
	target := Build{Version: "v2", Digest: "canonical-2"}
	attempt := func(phase string, swap Swap) *Deploy {
		d := &Deploy{ID: "deploy-2", Incarnation: "life", Target: target, Previous: good, Phase: phase, LastGood: good, Swap: swap, Revision: 4}
		if ReleasePassed(phase) {
			d.LastGood = target
		}
		return d
	}
	swapping := Swap{Order: []string{"a", "b", "c"}, Completed: []string{"a"}, ActiveBox: "b", Permit: 3}
	for _, tc := range []struct {
		name    string
		d       *Deploy
		box     string
		target  bool // may run the target
		want    Build
		allowed []Build
	}{
		{"absent", nil, "a", false, Build{}, nil},
		{"pending", attempt("pending", Swap{}), "a", false, good, []Build{good}},
		{"releasing", attempt("releasing", Swap{}), "a", false, good, []Build{good}},
		{"failed", attempt("failed", Swap{}), "a", false, good, []Build{good}},
		{"unknown", attempt("unknown", Swap{}), "a", false, good, []Build{good}},
		{"released, not yet ordered", attempt("released", Swap{}), "a", false, good, []Build{good}},
		// A box that completed its switch has the target as its baseline:
		// returning it to the previous build is a new attempt (fix round 2).
		{"released, completed", attempt("released", swapping), "a", true, target, []Build{target}},
		{"released, holds the permit", attempt("released", swapping), "b", true, target, []Build{target, good}},
		{"released, waiting", attempt("released", swapping), "c", false, good, []Build{good}},
		{"released, not ordered", attempt("released", swapping), "d", false, good, []Build{good}},
		{"halted, completed", attempt("released", Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, Halted: true}), "a", true, target, []Build{target}},
		{"halted, waiting", attempt("released", Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, Halted: true}), "b", false, good, []Build{good}},
		// Done: the previous build is no fallback; a rollback is a new attempt.
		{"done", attempt("done", Swap{Order: []string{"a"}, Completed: []string{"a"}}), "z", true, target, []Build{target}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.d.TargetAllowed(tc.box); got != tc.target {
				t.Fatalf("TargetAllowed(%s) = %t", tc.box, got)
			}
			if got := tc.d.Want(tc.box); got != tc.want {
				t.Fatalf("Want(%s) = %+v, want %+v", tc.box, got, tc.want)
			}
			for _, b := range []Build{good, target, {Version: "v0", Digest: "canonical-0"}, {}} {
				want := slices.Contains(tc.allowed, b)
				if got := tc.d.Allows(tc.box, "life", b.Digest); got != want {
					t.Fatalf("Allows(%s, %q) = %t, want %t", tc.box, b.Digest, got, want)
				}
				if tc.d.Allows(tc.box, "another-life", b.Digest) {
					t.Fatalf("Allows accepted another lifetime for %q", b.Digest)
				}
			}
		})
	}
	// A record begun before Previous was written has no baseline once its
	// release passed: nothing but a permitted target starts.
	legacy := &Deploy{ID: "deploy-2", Incarnation: "life", Target: target, Phase: "released", LastGood: target, Swap: swapping}
	if legacy.Allows("c", "life", target.Digest) || legacy.Allows("c", "life", "") || legacy.Want("c") != (Build{}) {
		t.Fatal("a waiting box ran something without a baseline")
	}
}

// TestReplicaSwapWorkersFailedAckHalts (fix round 2): a box that switched
// but whose new workers failed acknowledges switched with WorkersFailed.
// The permit resolves (the box joins Completed, ActiveBox clears), the
// deploy halts with the box named, and a retry or a new attempt may begin.
// A worker failure without a switch is not an answer.
func TestReplicaSwapWorkersFailedAckHalts(t *testing.T) {
	cur := releasedDeploy()
	cur.Swap = Swap{Order: []string{"a", "b"}, ActiveBox: "a", Permit: 3}
	ack := DeployChange{Op: "ack", ID: cur.ID, Box: "a", Revision: cur.Revision, Target: cur.Target, Permit: 3, Switched: true, WorkersFailed: true}
	next, err := NextDeploy(cur, ack, Coordinator{}, deployNow)
	if err != nil {
		t.Fatal(err)
	}
	s := next.Swap
	if s.ActiveBox != "" || !slices.Equal(s.Completed, []string{"a"}) || !s.Halted || s.WorkersFailed != "a" || next.PermitOutstanding() || !Retryable(&next) {
		t.Fatalf("workers failed: %+v", next)
	}
	if err := NewAttemptAllowed(&next, Deploy{ID: "deploy-3", Incarnation: next.Incarnation, Target: Build{Version: "v3", Digest: "canonical-3"}, Phase: "pending", Term: "term-a"}); err != nil {
		t.Fatalf("a fix build could not begin: %v", err)
	}
	ack.Switched = false
	if _, err := NextDeploy(cur, ack, Coordinator{}, deployNow); !errors.Is(err, ErrInvalid) {
		t.Fatalf("workers failed without a switch: %v", err)
	}
}

// TestReplicaCarryBaselinesPerBox (#511 final wave, item 1): a new attempt
// inherits, per box, the build that box was authorised to run under the
// old attempt: the old target for a box in its Completed, the old
// baseline for every other box, the target for all once done, and
// LastGood for a record with no assignment (one copy, no permits).
func TestReplicaCarryBaselinesPerBox(t *testing.T) {
	v1, v2, v3 := Build{Version: "v1", Digest: "c1"}, Build{Version: "v2", Digest: "c2"}, Build{Version: "v3", Digest: "c3"}
	halted := Deploy{ID: "d2", Incarnation: "life", Target: v2, Previous: v1, LastGood: v2, Phase: "released", Swap: Swap{Order: []string{"a", "b", "c"}, Completed: []string{"a"}, Halted: true}}
	cases := []struct {
		name     string
		old      *Deploy
		assigned bool
		previous Build
		boxes    map[string]Build
	}{
		{"none", nil, true, Build{}, nil},
		{"other lifetime", &Deploy{Incarnation: "old", Target: v2, Phase: "done"}, true, Build{}, nil},
		{"done", &Deploy{Incarnation: "life", Target: v2, Previous: v1, Phase: "done"}, true, v2, nil},
		{"halted, a switched", &halted, true, v1, map[string]Build{"a": v2}},
		{"halted, nobody switched", &Deploy{Incarnation: "life", Target: v2, Previous: v1, LastGood: v2, Phase: "released", Swap: Swap{Order: []string{"a", "b"}, Halted: true}}, true, v1, nil},
		{"failed after a halt", &Deploy{Incarnation: "life", Target: v3, Previous: v1, Baselines: map[string]Build{"a": v2}, LastGood: v2, Phase: "failed"}, true, v1, map[string]Build{"a": v2}},
		{"halted again, b switched", &Deploy{Incarnation: "life", Target: v3, Previous: v1, Baselines: map[string]Build{"a": v2}, LastGood: v3, Phase: "released", Swap: Swap{Order: []string{"a", "b"}, Completed: []string{"b"}, Halted: true}}, true, v1, map[string]Build{"a": v2, "b": v3}},
		{"legacy failed", &Deploy{Incarnation: "life", Target: v2, LastGood: v1, Phase: "failed"}, true, v1, nil},
		{"unassigned released", &Deploy{Incarnation: "life", Target: v2, Previous: v1, Phase: "released"}, false, v2, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			previous, boxes := CarryBaselines(c.old, "life", c.assigned)
			if previous != c.previous || len(boxes) != len(c.boxes) {
				t.Fatalf("got %+v %+v, want %+v %+v", previous, boxes, c.previous, c.boxes)
			}
			for box, b := range c.boxes {
				if boxes[box] != b {
					t.Fatalf("box %s: got %+v, want %+v", box, boxes[box], b)
				}
			}
			next := Deploy{Incarnation: "life", Target: Build{Version: "v9", Digest: "c9"}, Phase: "released", Previous: previous, Baselines: boxes}
			for _, box := range []string{"a", "b", "c", "z"} {
				if c.old == nil || c.old.Incarnation != "life" {
					break
				}
				want := c.old.Want(box)
				if !c.assigned {
					want = previous
				}
				if got := next.Baseline(box); got != want {
					t.Fatalf("box %s keeps %+v, was authorised %+v", box, got, want)
				}
			}
		})
	}
	// Clone shares no baselines.
	d := Deploy{Baselines: map[string]Build{"a": v1}}
	c := d.Clone()
	c.Baselines["a"] = v2
	if d.Baselines["a"] != v1 {
		t.Fatal("Clone shared Baselines")
	}
}

// TestReplicaEmptyBaselineStaysEmpty (#511 micro-fix, P1a; Astra C1): a
// box the replaced attempt authorised to run nothing keeps nothing through
// the replacement's pending, releasing, failed and unknown phases: it may
// not start the old target (LastGood) without a permit. Covered for a
// bootstrap attempt halted after one box switched, and for a legacy
// released record (no Previous, no LastGood) that CarryLastGood
// normalises to its own target.
func TestReplicaEmptyBaselineStaysEmpty(t *testing.T) {
	v1, v2 := Build{Version: "v1", Digest: "c1"}, Build{Version: "v2", Digest: "c2"}
	for _, c := range []struct {
		name     string
		old      Deploy
		switched map[string]bool
	}{
		{"bootstrap halted", Deploy{ID: "d1", Incarnation: "life", Target: v1, LastGood: v1, Phase: "released", BaselineSet: true, Swap: Swap{Order: []string{"a", "b"}, Completed: []string{"a"}, Halted: true}}, map[string]bool{"a": true}},
		{"legacy released", Deploy{ID: "d1", Incarnation: "life", Target: v1, Phase: "released"}, nil},
	} {
		for _, retry := range []bool{true, false} {
			target := v2
			if retry {
				target = v1
			}
			for _, phase := range []string{"pending", "releasing", "failed", "unknown"} {
				name := c.name + "/" + target.Version + "/" + phase
				t.Run(name, func(t *testing.T) {
					previous, boxes := CarryBaselines(&c.old, "life", true)
					next := Deploy{ID: "d2", Incarnation: "life", Target: target, Phase: phase, LastGood: CarryLastGood(&c.old, "life"), Previous: previous, Baselines: boxes, BaselineSet: true}
					if next.LastGood != v1 {
						t.Fatalf("LastGood %+v", next.LastGood)
					}
					for _, box := range []string{"a", "b", "z"} {
						if next.Want(box) != c.old.Want(box) {
							t.Fatalf("box %s: wants %+v, was authorised %+v", box, next.Want(box), c.old.Want(box))
						}
						if !c.switched[box] && next.Allows(box, "life", v1.Digest) {
							t.Fatalf("box %s may start the old target without a permit", box)
						}
					}
					// The JSON round trip keeps it explicit.
					raw, err := json.Marshal(next)
					if err != nil {
						t.Fatal(err)
					}
					var back Deploy
					if err := json.Unmarshal(raw, &back); err != nil || back.Allows("b", "life", v1.Digest) {
						t.Fatalf("round trip lost the explicit baseline: %s", raw)
					}
				})
			}
		}
	}
	// A legacy record itself (no BaselineSet) keeps its LastGood fallback.
	legacy := Deploy{Incarnation: "life", Target: v2, LastGood: v1, Phase: "failed"}
	if legacy.Baseline("b") != v1 {
		t.Fatal("legacy fallback lost")
	}
}

// TestReplicaSwapWebFailedAckHalts (#511 final wave, item 3): an ack that
// the box switched and its new build then failed resolves the permit,
// completes the box and halts the deploy, as a worker failure does. It is
// refused without Switched.
func TestReplicaSwapWebFailedAckHalts(t *testing.T) {
	d := releasedDeploy()
	d = mustNext(t, d, func() DeployChange { c := coordinatorChange(d, "order"); c.Order = []string{"a", "b"}; return c }())
	d = mustNext(t, d, func() DeployChange { c := coordinatorChange(d, "permit"); c.Grant = "a"; return c }())
	ack := DeployChange{Op: "ack", ID: d.ID, Box: "a", Revision: d.Revision, Target: d.Target, Permit: d.Swap.Permit, WebFailed: true}
	if _, err := NextDeploy(d, ack, coordinatorA(), deployNow); !errors.Is(err, ErrInvalid) {
		t.Fatalf("web failed without switched: %v", err)
	}
	ack.Switched = true
	next := mustNext(t, d, ack)
	if !next.Swap.Halted || next.PermitOutstanding() || next.Swap.WebFailed != "a" || !slices.Equal(next.Swap.Completed, []string{"a"}) || !Retryable(&next) {
		t.Fatalf("web failure did not resolve and halt: %+v", next.Swap)
	}
	if _, err := NextDeploy(next, coordinatorChange(next, "permit"), coordinatorA(), deployNow); err == nil {
		t.Fatal("a permit was granted after the failure")
	}
}
