package host

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// lockProbe is a worker's routes seam that records, on every call from
// inside consider, whether the worker's pass lock was free (it must never
// be: whoever calls consider holds it).
type lockProbe struct {
	mu    sync.Mutex
	calls int
	free  int
	lock  *sync.Mutex
}

func (p *lockProbe) routes(string) (*registry.Route, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if p.lock.TryLock() {
		p.free++
		p.lock.Unlock()
	}
	return nil, nil // not owned: consider stops here
}

func queuedRun(host string) provision.Record {
	return provision.Record{Host: host, Account: "bab", App: "shop",
		ActiveRun: &provision.RunState{ID: "run_x", State: provision.RunQueued, Deadline: time.Now().Add(time.Minute)}}
}

func sessionAt(host, id string, pickup time.Time) provision.Record {
	return provision.Record{Host: host, Account: "bab", App: "shop",
		Interactive: &provision.InteractiveState{ID: id, PickupBy: pickup}}
}

// The runs and sessions legs run right after reconcile (and, in the pass set,
// the new routes' config), before build states, telemetry, plans and moves,
// in the serial pass set and in the 5-minute floor (#1682 M2): on Tito's IE
// a run waited ~9.4 s of a 13 s pass for those stages, none of which it
// reads.
func TestMarkerLegsRunRightAfterReconcile(t *testing.T) {
	for _, c := range []struct{ file, fn, refresh string }{
		{"changeindex.go", "(l *passLegs) run", "l.bs.refreshKept("},
		{"instancesfloor.go", "instancesFloorPass", "bs.refreshAll("},
	} {
		body := funcSource(t, c.file, c.fn)
		at := sourceAt(t, c.fn, body)
		reconcile, runs, sessions := at("reconcileSerialized("), at("runRunsPass(ctx)"), at("runInteractivePass(ctx)")
		if !(reconcile < runs && runs < sessions) {
			t.Fatalf("%s: reconcile %d, runs %d, sessions %d: want that order", c.fn, reconcile, runs, sessions)
		}
		for _, later := range []string{c.refresh, "telemetryPass(", "runMovesPass("} {
			if at(later) < sessions {
				t.Errorf("%s: %s runs before the runs and sessions legs", c.fn, later)
			}
		}
		// The plans snapshot (the disabled-host gate a wake checks) is
		// published before either (Astra R3).
		if at("plansPass(") > runs {
			t.Errorf("%s: plans runs after the runs leg", c.fn)
		}
	}
	body := funcSource(t, "changeindex.go", "(l *passLegs) run")
	at := sourceAt(t, "passLegs.run", body)
	if at("l.newConfigFirst(") > at("runRunsPass(ctx)") {
		t.Error("passLegs.run: the runs leg runs before a new route's config is delivered")
	}
}

// Every way into the runs worker's consider holds its pass lock: the pass
// set's and the floor's pass run on different goroutines.
func TestRunsWorkerConsidersOnlyUnderItsPassLock(t *testing.T) {
	w := newRunsWorker(release.NewDirStore(t.TempDir()), nil, nil, t.TempDir(), "box-1", "boot-1")
	p := &lockProbe{lock: &w.passMu}
	w.routes = p.routes
	w.booted.Store(true)
	w.note(queuedRun("a.example.com"))
	w.pass(context.Background())
	if p.calls != 1 || p.free != 0 {
		t.Fatalf("consider reached routes %d times, %d with the pass lock free; want 1 and 0", p.calls, p.free)
	}
}

// The interactive worker the same, through dispatch.
func TestInteractiveWorkerConsidersOnlyUnderItsPassLock(t *testing.T) {
	w := newInteractiveWorker(release.NewDirStore(t.TempDir()), nil, nil, nil, "box-1")
	p := &lockProbe{lock: &w.passMu}
	w.routes = p.routes
	w.note(sessionAt("a.example.com", "tty_a", time.Now().Add(time.Minute)))
	w.pass(context.Background())
	if p.calls != 1 || p.free != 0 {
		t.Fatalf("consider reached routes %d times, %d with the pass lock free; want 1 and 0", p.calls, p.free)
	}
}

// Each worker takes its pass lock before it takes the notes and holds it
// until every note is considered: reconciles are serialized and write one
// noted map, so considering under the same lock as the taking considers
// records in reconcile order, and an older session is never considered
// after a newer one (Astra R3 P1-1). Guard on the source.
func TestPassTakesTheNotesUnderItsLock(t *testing.T) {
	for _, c := range []struct{ file, fn string }{
		{"runs.go", "(w *runsWorker) pass"},
		{"interactive.go", "(w *interactiveWorker) pass"},
	} {
		body := funcSource(t, c.file, c.fn)
		at := sourceAt(t, c.fn, body)
		lock, take, consider := at("w.passMu.Lock()"), at("noted := w.noted"), at("w.consider(ctx, rec)")
		if !(lock < take && take < consider) || !strings.Contains(body, "defer w.passMu.Unlock()") {
			t.Fatalf("%s: lock %d, take %d, consider %d (and a deferred unlock): want the lock first, held to the end", c.fn, lock, take, consider)
		}
	}
	b, err := os.ReadFile("interactive.go")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), "w.consider("); n != 1 {
		t.Fatalf("interactive.go calls w.consider %d times; only pass may", n)
	}
}

// stallAfterPick lands a write that picks a run, then stalls until its
// context ends: a CAS whose answer was lost. Its reads honour their context,
// as the S3 store's do (DirStore's would answer an expired one).
type stallAfterPick struct{ release.Store }

func (s stallAfterPick) Get(ctx context.Context, key string) ([]byte, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	return s.Store.Get(ctx, key)
}

func (s stallAfterPick) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	etag, err := s.Store.Put(ctx, key, body, ifMatch)
	if err != nil || !strings.Contains(string(body), `"state":"picked"`) {
		return etag, err
	}
	<-ctx.Done()
	return "", ctx.Err()
}

// The pickup CAS is bounded, but its read-back is not inside that bound:
// a CAS that landed and then stalled past the bound is read back and the run
// launches, as before the bound (Fable review R3, P2-1). Inside one shared
// deadline the read-back would start expired, the run would be forgotten,
// and the record would name a picked run nothing executes.
func TestPickupReadBackOutlivesTheCASBound(t *testing.T) {
	old := pickupCASBound
	pickupCASBound = 50 * time.Millisecond
	t.Cleanup(func() { pickupCASBound = old })
	inner := release.NewDirStore(t.TempDir())
	rec, id := queueRun(t, inner, time.Now().Add(time.Minute))
	var log execLog
	w := testWorker(stallAfterPick{inner}, runOwnedRoute(runHost), "box-1", "boot-1", &log)
	w.consider(context.Background(), rec)
	r := currentRun(t, inner)
	if r.State != provision.RunPicked || r.ID != id {
		t.Fatalf("the CAS did not land: %+v", r)
	}
	if log.count() != 1 {
		t.Fatalf("a landed pickup whose answer stalled launched %d times, want 1", log.count())
	}
}
