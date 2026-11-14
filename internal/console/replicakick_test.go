package console

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
)

// holdFleet holds fleet's lock as a running pass would, released by the
// returned func or, at the latest, when the test ends: a failure never
// leaves the lock held for the fixture's wait on the kick.
func holdFleet(t *testing.T, fx *consoleFixture, fleet string) func() {
	t.Helper()
	release := sync.OnceFunc(fx.srv.lockFleet(fleet))
	t.Cleanup(release)
	return release
}

// #1061: raising copies places the new copy at once. The copies door kicks
// placement for the app's fleet after it answers; no FleetRelabel pass runs.
// The fleet lock is held across the request, as a running pass would hold
// it: the door still answers, and the kick places once the lock is free.
func TestCopiesRaisePlacesWithoutRelabelPass(t *testing.T) {
	fx, token := copiesWorld(t)
	fx.srv.replicaKickOff = false
	before := serialNow(t, fx)
	release := holdFleet(t, fx, "pi")
	code, out := copiesPut(t, fx, token, `{"copies":2}`)
	if a := shopRec(t, fx, "a.example.com").ReplicaAssignment; a != nil {
		t.Fatalf("placed under a held fleet lock: %+v", a)
	}
	release()
	if code != 200 {
		t.Fatalf("copies: %d %s", code, out)
	}
	fx.srv.replicaKicks.Wait()
	for _, host := range []string{"a.example.com", "b.example.com"} {
		a := shopRec(t, fx, host).ReplicaAssignment
		if a == nil || a.Desired != 2 || len(a.Boxes) != 2 || !slices.Contains(a.Boxes, "pi-1") || !slices.Contains(a.Boxes, "pi-2") {
			t.Fatalf("%s: assignment %+v; want both boxes placed without a relabel pass", host, a)
		}
	}
	if after := serialNow(t, fx); after < before+2 {
		t.Fatalf("serial %d -> %d; want the door's bump and the placement's", before, after)
	}

	// A count of 1 is admitted without reading the placement, so the door
	// has no fleet to kick: lowering to 1 is left to the relabel pass.
	var starts atomic.Int32
	fx.srv.replicaKickHook = func(_, stage string) {
		if stage == "start" {
			starts.Add(1)
		}
	}
	if code, out := copiesPut(t, fx, token, `{"copies":1}`); code != 200 {
		t.Fatalf("lower: %d %s", code, out)
	}
	fx.srv.replicaKicks.Wait()
	if n := starts.Load(); n != 0 {
		t.Fatalf("lowering to 1 started %d kick runs; want 0", n)
	}
}

// A burst of copies writes behind a held fleet lock starts one kick run
// for the fleet, not one per write, and that run reconciles once after
// the lock is free: every kick came before it read its view.
func TestCopiesKicksCoalescePerFleet(t *testing.T) {
	fx, token := copiesWorld(t)
	fx.srv.replicaKickOff = false
	var starts, reconciles atomic.Int32
	fx.srv.replicaKickHook = func(fleet, stage string) {
		if fleet != "pi" {
			t.Errorf("kick for fleet %q", fleet)
		}
		switch stage {
		case "start":
			starts.Add(1)
		case "reconcile":
			reconciles.Add(1)
		}
	}
	release := holdFleet(t, fx, "pi")
	for i, body := range []string{`{"copies":2}`, `{"copies":1}`, `{"copies":2}`, `{"copies":2}`} {
		if code, out := copiesPut(t, fx, token, body); code != 200 {
			t.Fatalf("write %d: %d %s", i, code, out)
		}
	}
	if n := starts.Load(); n != 1 {
		t.Fatalf("%d kick runs started behind the held lock; want 1", n)
	}
	if n := reconciles.Load(); n != 0 {
		t.Fatalf("%d reconciles under the held lock; want 0", n)
	}
	release()
	fx.srv.replicaKicks.Wait()
	if s, r := starts.Load(), reconciles.Load(); s != 1 || r != 1 {
		t.Fatalf("starts %d reconciles %d after release; want 1 and 1", s, r)
	}
	for _, host := range []string{"a.example.com", "b.example.com"} {
		if a := shopRec(t, fx, host).ReplicaAssignment; a == nil || a.Desired != 2 || len(a.Boxes) != 2 {
			t.Fatalf("%s: assignment %+v; want the last count, 2, placed", host, a)
		}
	}
}

// The kick reads nothing on the request goroutine: with the console
// database's only connection held, enqueueing still returns at once.
func TestCopiesKickEnqueueTouchesNoDatabase(t *testing.T) {
	fx, _ := copiesWorld(t)
	fx.srv.replicaKickOff = false
	var starts atomic.Int32
	fx.srv.replicaKickHook = func(_, stage string) {
		if stage == "start" {
			starts.Add(1)
		}
	}
	release := holdFleet(t, fx, "pi")
	conn, err := fx.st.rawPool.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	freeConn := sync.OnceFunc(func() { conn.Close() })
	t.Cleanup(freeConn)
	fx.srv.kickReplicaPlacement("pi") // blocks, and the test times out, if it queries
	if n := starts.Load(); n != 1 {
		t.Fatalf("%d kick runs started; want 1", n)
	}
	freeConn()
	release()
	fx.srv.replicaKicks.Wait()
}

// A kick that lands after the run has cleared its dirty mark and read its
// view is not lost: the same run goes round once more.
func TestCopiesKickAfterViewReruns(t *testing.T) {
	fx, _ := copiesWorld(t)
	fx.srv.replicaKickOff = false
	var starts, reconciles, views atomic.Int32
	fx.srv.replicaKickHook = func(fleet, stage string) {
		switch stage {
		case "start":
			starts.Add(1)
		case "view":
			if views.Add(1) == 1 {
				fx.srv.kickReplicaPlacement(fleet) // a write landing mid-run
			}
		case "reconcile":
			reconciles.Add(1)
		}
	}
	fx.srv.kickReplicaPlacement("pi")
	fx.srv.replicaKicks.Wait()
	if s, v, r := starts.Load(), views.Load(), reconciles.Load(); s != 1 || v != 2 || r != 2 {
		t.Fatalf("starts %d views %d reconciles %d; want 1 run that went round twice", s, v, r)
	}
}
