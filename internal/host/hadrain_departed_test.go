package host

// #1192: a drain does not wait for a peer that is a proven-departed group
// member. On dev IE (2026-11-17) the dead member g-03152630's edges record
// stayed published, the verb listed it, and the drain of the next member
// asked it for 2 minutes and failed ("the draining state was not
// acknowledged by g-03152630...: context deadline exceeded").

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDrainSkipsProvenDepartedPeer(t *testing.T) {
	defer shorten(&drainAckBound, 200*time.Millisecond)()
	defer shorten(&drainAckEvery, 20*time.Millisecond)()
	act, ed, marks := healthyDrain()
	ed.peers = []string{"b", "c", "g-dead"}
	ed.ack = func(peer string) (bool, error) {
		if peer == "g-dead" {
			return false, context.DeadlineExceeded
		}
		return true, nil
	}
	d := newDrainDriver(act, ed, marks, fenceOf("t1"))
	d.departed = func(_ context.Context, ref string) bool { return ref == "g-dead" }
	rep := runDrainListed(t, d, "t1", []string{"b", "g-dead"})
	if rep.Result != "ok" {
		t.Fatalf("report %+v", rep)
	}
	if !slices.Equal(rep.Departed, []string{"g-dead"}) || slices.Contains(rep.Acked, "g-dead") || !slices.Contains(rep.Acked, "b") || !slices.Contains(rep.Acked, "c") {
		t.Fatalf("acked %v departed %v", rep.Acked, rep.Departed)
	}
	if n := ed.askCount("g-dead draining") + ed.askCount("g-dead drained"); n != 0 {
		t.Fatalf("a proven-departed peer was asked %d times", n)
	}
}

// A peer proven departed only while the drain waits (its departure enrolls
// late) stops being waited for at once; one never proven still fails the
// drain at the bound, named, as before.
func TestDrainDepartedPeerProvenLateAndNever(t *testing.T) {
	defer shorten(&drainAckBound, 300*time.Millisecond)()
	defer shorten(&drainAckEvery, 20*time.Millisecond)()
	act, ed, marks := healthyDrain()
	ed.ack = func(peer string) (bool, error) {
		if peer == "c" {
			return false, errors.New("dial refused")
		}
		return true, nil
	}
	d := newDrainDriver(act, ed, marks, fenceOf("t1"))
	d.departed = func(_ context.Context, ref string) bool { return ref == "c" && ed.askCount("c draining") >= 2 }
	if rep := runDrain(t, d, "t1"); rep.Result != "ok" || !slices.Equal(rep.Departed, []string{"c"}) {
		t.Fatalf("late proof: report %+v", rep)
	}

	act, ed, marks = healthyDrain()
	ed.ack = func(peer string) (bool, error) {
		if peer == "c" {
			return false, errors.New("dial refused")
		}
		return true, nil
	}
	d = newDrainDriver(act, ed, marks, fenceOf("t1"))
	d.departed = func(context.Context, string) bool { return false }
	if rep := runDrain(t, d, "t1"); rep.Result != "failed" || !strings.Contains(strings.Join(rep.Reasons, ";"), "c (dial refused)") || len(rep.Departed) != 0 {
		t.Fatalf("never proven: report %+v", rep)
	}
}

// The 11-17 sequence on the production departure wiring (the DR-5 rig with
// the trashed g6x host): member A terminated, its departure enrolled; a
// drain on this box that lists A does not wait for it; the departure then
// finishes within the DR-5 bound and retires A's edges record. PeerDeparted
// answers only for the proven group member: never for a live peer, an
// unknown ref, this box, or a fixed ref (whose name a replacement reuses).
func TestDrainAfterLostMember1192(t *testing.T) {
	defer shorten(&drainAckBound, 300*time.Millisecond)()
	defer shorten(&drainAckEvery, 20*time.Millisecond)()
	// The fixed-ref case on its own rig: its serving replacement blocks A.
	fx := newDR5Rig(t, dr5Options{fixedPeer: true})
	if fx.c.PeerDeparted(t.Context(), "fixedha") {
		t.Fatal("PeerDeparted(fixed ref) = true")
	}

	x := newDR5Rig(t, dr5Options{})
	withTrashedHost(t, x)
	ctx := t.Context()

	if !x.c.PeerDeparted(ctx, x.dead.Ref) || !x.c.PeerDeparted(ctx, x.b.Ref) {
		t.Fatal("the terminated members are not proven departed")
	}
	for _, ref := range []string{x.peer.Ref, x.a.Self.Ref, "g-00000000000000000000", "not a ref"} {
		if x.c.PeerDeparted(ctx, ref) {
			t.Fatalf("PeerDeparted(%q) = true", ref)
		}
	}

	drain := func(listed []string) *drainReport {
		act, ed, marks := healthyDrain()
		ed.peers = append([]string{x.peer.Ref}, listed...)
		ed.ack = func(peer string) (bool, error) {
			if peer == x.peer.Ref {
				return true, nil
			}
			return false, context.DeadlineExceeded
		}
		d := newDrainDriver(act, ed, marks, fenceOf("t1"))
		d.departed = x.c.PeerDeparted
		return runDrainListed(t, d, "t1", append([]string{x.peer.Ref}, listed...))
	}
	// Before the departure finishes: A is still listed and does not answer.
	if x.gone(t, x.edgesKey) {
		t.Fatal("A's edges record is already gone; the witness proves nothing")
	}
	rep := drain([]string{x.dead.Ref})
	if rep.Result != "ok" || !slices.Equal(rep.Departed, []string{x.dead.Ref}) {
		t.Fatalf("drain with A listed: %+v", rep)
	}

	doneA, _ := x.run(t, 5*time.Minute, nil)
	if doneA == 0 || doneA > dr5Bound || !x.gone(t, x.edgesKey) {
		t.Fatalf("A's departure: done at T+%s, edges gone %v; logs %q", doneA, x.gone(t, x.edgesKey), x.logs)
	}
	// After: the verb no longer lists A, and the drain acks the live peer.
	if rep = drain(nil); rep.Result != "ok" || len(rep.Departed) != 0 {
		t.Fatalf("drain after the departure: %+v", rep)
	}
}
