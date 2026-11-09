package host

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// The drain state's transitions: drained needs draining, clearing draining
// clears drained, and IsDraining follows the wanted state at once.
func TestHADrainStateTransitions(t *testing.T) {
	s := newHADrainState()
	if s.IsDraining() || s.needsPublish() {
		t.Fatal("a new state drains")
	}
	if err := s.setDrained(); err == nil {
		t.Fatal("drained without draining")
	}
	if err := s.begin(""); err == nil {
		t.Fatal("a drain without a transaction")
	}
	if err := s.begin("txn-1"); err != nil {
		t.Fatal(err)
	}
	if !s.IsDraining() || !s.needsPublish() {
		t.Fatal("draining not wanted")
	}
	_, _, m1 := s.want()
	if err := s.setDrained(); err != nil {
		t.Fatal(err)
	}
	d, dd, m2 := s.want()
	if !d || !dd || m1 == nil || m2 == nil || m2.Txn != "txn-1" || m2.ID <= m1.ID {
		t.Fatalf("want %v %v %+v after %+v: drained needs a new, later identity", d, dd, m2, m1)
	}
	s.clear()
	if d, dd, m := s.want(); d || dd || m != nil || s.IsDraining() {
		t.Fatalf("cleared state still wants %v %v %+v", d, dd, m)
	}
}

// The existing publisher carries the state: the box-level draining field
// and ha_drained, each change written and reported with its generation, and
// a wanted state not yet reported forces a write even when the body did not
// change (the seeded gate after a restart).
func TestHADrainPublishedThroughEdgesFile(t *testing.T) {
	ctx := context.Background()
	st := release.NewDirStore(t.TempDir())
	reg := edgesTestRegistry(t)
	seedRoute(t, reg, "shop.example.com")
	drain := newHADrainState()
	pass := func(last *[]byte) map[string]json.RawMessage {
		t.Helper()
		ident := edgesFile{Box: "box", DrainSource: drain}
		ident.Draining, ident.HADrained, ident.HADrain = drain.want()
		ident.DrainPublishRequired = drain.needsPublish()
		if err := edgesFilePass(ctx, st, reg, ident, "203.0.113.1", last); err != nil {
			t.Fatal(err)
		}
		body, _, err := st.Get(ctx, edgesFileKey("box"))
		if err != nil {
			t.Fatal(err)
		}
		var f map[string]json.RawMessage
		if err := json.Unmarshal(body, &f); err != nil {
			t.Fatal(err)
		}
		return f
	}
	var last []byte
	f := pass(&last)
	if _, ok := f["draining"]; ok {
		t.Fatalf("a box not draining published draining: %s", f["draining"])
	}
	if _, ok := f["ha_drained"]; ok {
		t.Fatal("a box not draining published ha_drained")
	}
	if _, ok := f["ha_drain"]; ok {
		t.Fatal("a box not draining published ha_drain")
	}
	drain.begin("txn-1")
	f = pass(&last)
	p := drain.published()
	_, _, want := drain.want()
	var mark haDrainMark
	json.Unmarshal(f["ha_drain"], &mark)
	if string(f["draining"]) != "true" || !p.Draining || p.Drained || p.Generation == "" || `"`+p.Generation+`"` != string(f["generation"]) || p.Mark == nil || *p.Mark != *want || mark != *want {
		t.Fatalf("draining publication %+v, file %s %s %s", p, f["draining"], f["generation"], f["ha_drain"])
	}
	if drain.needsPublish() {
		t.Fatal("a published state still needs publishing")
	}
	if err := drain.setDrained(); err != nil {
		t.Fatal(err)
	}
	f = pass(&last)
	_, _, want = drain.want()
	json.Unmarshal(f["ha_drain"], &mark)
	if p = drain.published(); string(f["ha_drained"]) != "true" || string(f["draining"]) != "true" || !p.Drained || mark != *want {
		t.Fatalf("drained publication %+v, file %s %s", p, f["ha_drained"], f["ha_drain"])
	}
	// A restarted publisher whose gate is seeded from a file that already
	// says draining still reports, so a driver waiting on it is answered.
	seeded := seedEdgesFileGate(ctx, st, "box")
	fresh := newHADrainState()
	fresh.begin("txn-1")
	if err := fresh.setDrained(); err != nil {
		t.Fatal(err)
	}
	drain = fresh
	pass(&seeded)
	if p := fresh.published(); !p.Draining || !p.Drained || p.Generation == "" {
		t.Fatalf("a seeded gate swallowed the publication: %+v", p)
	}
}

// waitPublished returns the generation once the wanted state is reported,
// and gives up with its context.
func TestHADrainWaitPublished(t *testing.T) {
	s := newHADrainState()
	s.begin("txn-1")
	_, _, want := s.want()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := s.waitPublished(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unpublished wait: %v", err)
	}
	done := make(chan haDrainMark, 1)
	go func() {
		m, err := s.waitPublished(context.Background())
		if err != nil {
			t.Error(err)
		}
		done <- m
	}()
	time.Sleep(10 * time.Millisecond)
	// Another publication's identity does not answer the wait.
	s.EdgesDrainPublished(true, false, &haDrainMark{Txn: "txn-1", ID: want.ID - 1}, "2026-11-08T12:00:00Z")
	time.Sleep(10 * time.Millisecond)
	s.EdgesDrainPublished(true, false, want, "2026-11-08T12:00:00Z")
	select {
	case m := <-done:
		if m != *want {
			t.Fatalf("mark %+v, want %+v", m, *want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waitPublished did not return")
	}
}

// A wanted state not yet published makes the loop's next tick a pass,
// whatever the registry and timer say; once published it does not.
func TestHADrainForcesAPass(t *testing.T) {
	start := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	state := &edgesLoopState{sched: newEdgesFileSchedule(start, func() time.Duration { return 5 * time.Minute })}
	drain := newHADrainState()
	clock := start.Add(2 * time.Second)
	if state.dueWithRole(clock, "fp", true, drain.needsPublish(), edgesFile{}) {
		t.Fatal("due with nothing to publish")
	}
	drain.begin("txn-1")
	_, _, mark := drain.want()
	clock = clock.Add(2 * time.Second)
	if !state.dueWithRole(clock, "fp", true, drain.needsPublish(), edgesFile{}) {
		t.Fatal("a wanted drain state did not make the tick a pass")
	}
	state.done(clock, true)
	drain.EdgesDrainPublished(true, false, mark, "2026-11-08T09:00:04Z")
	clock = clock.Add(2 * time.Second)
	if state.dueWithRole(clock, "fp", true, drain.needsPublish(), edgesFile{}) {
		t.Fatal("due after the state was published")
	}
}
