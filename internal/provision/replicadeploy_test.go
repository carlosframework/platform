package provision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// An HA instance's builds all run under its lease, so no release command
// is begun beside it, whatever row the box that asks has (#2202).
func TestNoReplicaReleaseOnAnHARecord(t *testing.T) {
	ctx, id := replicaFixture(t)
	s, rec := fleetBoxFixture(t)
	id.Incarnation, _ = Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err := SetRecordFleetBox(ctx, s, id.Account, id.App, id.Host, FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "local", time.Now()); err != nil {
		t.Fatal(err)
	}
	r, err := SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "acquire", Box: "local", BootID: "boot"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	key := RecordKey(id.Account, id.App, id.Host)
	setHA := func(ha bool) {
		t.Helper()
		raw, etag, err := s.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		var now Record
		if err := json.Unmarshal(raw, &now); err != nil {
			t.Fatal(err)
		}
		now.HA = ha
		if raw, err = json.Marshal(now); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Put(ctx, key, raw, etag); err != nil {
			t.Fatal(err)
		}
	}
	d := replicas.Deploy{ID: "deploy-1", Incarnation: id.Incarnation, Target: replicas.Build{Version: "v1", Digest: "digest"}, Term: r.Coordinator.Term, Phase: "pending"}
	setHA(true)
	if _, err := SetRecordReplicaRelease(ctx, s, id, 0, d); !errors.Is(err, replicas.ErrFenced) {
		t.Fatalf("begin on an HA record: %v, want ErrFenced", err)
	}
	setHA(false)
	if _, err := SetRecordReplicaRelease(ctx, s, id, 0, d); err != nil {
		t.Fatal(err)
	}
}

func TestReplicaReleaseTermFencesLateResults(t *testing.T) {
	ctx, id := replicaFixture(t)
	s, rec := fleetBoxFixture(t)
	id.Incarnation, _ = Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err := SetRecordFleetBox(ctx, s, id.Account, id.App, id.Host, FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "local", time.Now()); err != nil {
		t.Fatal(err)
	}
	r, err := SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "acquire", Box: "local", BootID: "boot"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	d := replicas.Deploy{ID: "deploy-1", Incarnation: id.Incarnation, Target: replicas.Build{Version: "v1", Digest: "digest"}, Term: r.Coordinator.Term, Phase: "pending"}
	r, err = SetRecordReplicaRelease(ctx, s, id, 0, d)
	if err != nil {
		t.Fatal(err)
	}
	d.Phase = "releasing"
	r, err = SetRecordReplicaRelease(ctx, s, id, r.ReplicaDeploy.Revision, d)
	if err != nil {
		t.Fatal(err)
	}

	// Keep the deploy term unchanged while the coordinator changes. This
	// isolates the current-term fence from the pinned deploy-term check.
	key := RecordKey(id.Account, id.App, id.Host)
	original, etag, err := s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	var successor Record
	if err := json.Unmarshal(original, &successor); err != nil {
		t.Fatal(err)
	}
	successor.Coordinator.Term = "successor-term"
	raw, err := json.Marshal(successor)
	if err != nil {
		t.Fatal(err)
	}
	tag, err := s.Put(ctx, key, raw, etag)
	if err != nil {
		t.Fatal(err)
	}
	d.Phase = "released"
	if _, err := SetRecordReplicaRelease(ctx, s, id, r.ReplicaDeploy.Revision, d); err == nil {
		t.Fatal("expired term remained authoritative")
	}
	if _, err := s.Put(ctx, key, original, tag); err != nil {
		t.Fatal(err)
	}
	d.Term = "late-term"
	d.Phase = "released"
	if _, err = SetRecordReplicaRelease(ctx, s, id, r.ReplicaDeploy.Revision, d); err == nil {
		t.Fatal("late term accepted")
	}
	d.Term = r.Coordinator.Term
	d.Target.Version = "other"
	if _, err = SetRecordReplicaRelease(ctx, s, id, r.ReplicaDeploy.Revision, d); err == nil {
		t.Fatal("target changed")
	}
	d.Target = r.ReplicaDeploy.Target
	stale := id
	stale.Incarnation = "recreated"
	if _, err = SetRecordReplicaRelease(ctx, s, stale, r.ReplicaDeploy.Revision, d); err == nil {
		t.Fatal("stale lifetime accepted")
	}
	r, err = SetRecordReplicaRelease(ctx, s, id, r.ReplicaDeploy.Revision, d)
	if err != nil {
		t.Fatal(err)
	}
	seq := r.RecordSeq
	r, err = SetRecordReplicaRelease(ctx, s, id, 1, d)
	if err != nil || r.RecordSeq != seq {
		t.Fatalf("lost success reply: %v %+v", err, r)
	}
}

func TestReplicaReleaseCASRechecksLifetime(t *testing.T) {
	ctx, id := replicaFixture(t)
	s, rec := fleetBoxFixture(t)
	id.Incarnation, _ = Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	_ = SetRecordFleetBox(ctx, s, id.Account, id.App, id.Host, FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "local", time.Now())
	r, err := SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "acquire", Box: "local", BootID: "boot"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	id.Incarnation = "recreated"
	d := replicas.Deploy{ID: "deploy", Incarnation: id.Incarnation, Term: r.Coordinator.Term, Target: replicas.Build{Version: "v1", Digest: "digest"}, Phase: "pending"}
	if _, err = SetRecordReplicaRelease(ctx, s, id, 0, d); err == nil {
		t.Fatal("stale lifetime accepted")
	}
}

func TestReplicaReleaseCASRetryRejudges(t *testing.T) {
	for _, kind := range []string{"lifetime", "term", "expiry", "revision", "assignment"} {
		t.Run(kind, func(t *testing.T) {
			ctx, id := replicaFixture(t)
			base, rec := fleetBoxFixture(t)
			id.Incarnation, _ = Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
			if err := SetRecordFleetBox(ctx, base, id.Account, id.App, id.Host, FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "local", time.Now()); err != nil {
				t.Fatal(err)
			}
			r, err := SetRecordCoordinator(ctx, base, id, replicas.CoordinatorChange{Op: "acquire", Box: "local", BootID: "boot"}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			d := replicas.Deploy{ID: "deploy", Incarnation: id.Incarnation, Term: r.Coordinator.Term, Target: replicas.Build{Version: "v1", Digest: "digest"}, Phase: "pending"}
			r, err = SetRecordReplicaRelease(ctx, base, id, 0, d)
			if err != nil {
				t.Fatal(err)
			}
			s := &replicaConflictStore{Store: base}
			var raced []byte
			s.hook = func(ctx context.Context, key string, body []byte, etag string) {
				raw, tag, err := base.Get(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
				var current Record
				if err := json.Unmarshal(raw, &current); err != nil {
					t.Fatal(err)
				}
				switch kind {
				case "lifetime":
					current.CreatedAt = current.CreatedAt.Add(time.Second)
				case "term":
					current.Coordinator.Term = "successor"
				case "expiry":
					current.Coordinator.ExpiresAt = time.Now().Add(-time.Second)
				case "revision":
					current.ReplicaDeploy.Revision++
				case "assignment":
					current.FleetBox = "other"
				}
				raced, err = json.Marshal(current)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := base.Put(ctx, key, raced, tag); err != nil {
					t.Fatal(err)
				}
			}
			d.Phase = "releasing"
			if _, err := SetRecordReplicaRelease(ctx, s, id, r.ReplicaDeploy.Revision, d); err == nil {
				t.Fatal("CAS retry accepted fenced state")
			}
			raw, _, err := base.Get(ctx, RecordKey(id.Account, id.App, id.Host))
			if err != nil || string(raw) != string(raced) {
				t.Fatalf("retry wrote: %v", err)
			}
		})
	}
}

func TestReplicaReleaseUnknownStopsDeployProvision(t *testing.T) {
	ctx, id := replicaFixture(t)
	s, rec := fleetBoxFixture(t)
	id.Incarnation, _ = Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err := SetRecordFleetBox(ctx, s, id.Account, id.App, id.Host, FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "local", time.Now()); err != nil {
		t.Fatal(err)
	}
	r, err := SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "acquire", Box: "local", BootID: "boot"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	d := replicas.Deploy{ID: "deploy", Incarnation: id.Incarnation, Term: r.Coordinator.Term, Target: replicas.Build{Version: "v1", Digest: "digest"}, Phase: "pending"}
	for _, phase := range []string{"pending", "releasing", "unknown"} {
		d.Phase = phase
		revision := uint64(0)
		if r.ReplicaDeploy != nil {
			revision = r.ReplicaDeploy.Revision
		}
		r, err = SetRecordReplicaRelease(ctx, s, id, revision, d)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, phase := range []string{"pending", "releasing", "released"} {
		d.Phase = phase
		if _, err := SetRecordReplicaRelease(ctx, s, id, r.ReplicaDeploy.Revision, d); err == nil {
			t.Fatalf("unknown resumed as %s", phase)
		}
	}
	d.ID = "explicit-retry"
	d.Phase = "pending"
	// R9: an unchanged target needs the durable retry request first.
	if _, err := SetRecordReplicaRelease(ctx, s, id, r.ReplicaDeploy.Revision, d); err == nil {
		t.Fatal("fresh ID without a retry request")
	}
	if r, err = RequestRecordReplicaRetry(ctx, s, id, "deploy", "request-1"); err != nil {
		t.Fatal(err)
	}
	d.RetryOf = "deploy"
	if _, err := SetRecordReplicaRelease(ctx, s, id, r.ReplicaDeploy.Revision, d); err != nil {
		t.Fatal(err)
	}
}

func TestReplicaReleaseLegalTransitions(t *testing.T) {
	for _, terminal := range []string{"released", "failed", "unknown"} {
		t.Run(terminal, func(t *testing.T) {
			ctx, id := replicaFixture(t)
			s, rec := fleetBoxFixture(t)
			id.Incarnation, _ = Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
			if err := SetRecordFleetBox(ctx, s, id.Account, id.App, id.Host, FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "local", time.Now()); err != nil {
				t.Fatal(err)
			}
			r, err := SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "acquire", Box: "local", BootID: "boot"}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			d := replicas.Deploy{ID: "deploy", Incarnation: id.Incarnation, Term: r.Coordinator.Term, Target: replicas.Build{Version: "v1", Digest: "digest"}, Phase: "released"}
			if _, err := SetRecordReplicaRelease(ctx, s, id, 0, d); err == nil {
				t.Fatal("success without begin")
			}
			d.Phase = "pending"
			r, err = SetRecordReplicaRelease(ctx, s, id, 0, d)
			if err != nil {
				t.Fatal(err)
			}
			if replay, err := SetRecordReplicaRelease(ctx, s, id, 0, d); err != nil || replay.RecordSeq != r.RecordSeq || replay.ReplicaDeploy.Revision != 1 {
				t.Fatalf("begin replay: %+v %v", replay, err)
			}
			d.Phase = "releasing"
			_, err = SetRecordReplicaRelease(ctx, s, id, 1, d)
			if err != nil {
				t.Fatal(err)
			}
			attempt := d
			attempt.ID = "other"
			attempt.Phase = "pending"
			if _, err := SetRecordReplicaRelease(ctx, s, id, 2, attempt); err == nil {
				t.Fatal("outstanding release overwritten")
			}
			d.Phase = terminal
			r, err = SetRecordReplicaRelease(ctx, s, id, 2, d)
			if err != nil {
				t.Fatal(err)
			}
			d.Phase = "releasing"
			if _, err := SetRecordReplicaRelease(ctx, s, id, 3, d); err == nil {
				t.Fatal("terminal deploy rerun")
			}
			attempt.ID = "explicit-retry"
			if _, err := SetRecordReplicaRelease(ctx, s, id, 3, attempt); err == nil {
				t.Fatal("fresh ID for an unchanged target")
			}
			if terminal == "released" {
				attempt.Target = replicas.Build{Version: "v2", Digest: "digest-2"}
			} else {
				if r, err = RequestRecordReplicaRetry(ctx, s, id, "deploy", "request-1"); err != nil {
					t.Fatal(err)
				}
				attempt.RetryOf = "deploy"
			}
			if _, err := SetRecordReplicaRelease(ctx, s, id, r.ReplicaDeploy.Revision, attempt); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReplicaReleasePendingSuccessor(t *testing.T) {
	for _, sameID := range []bool{true, false} {
		t.Run(map[bool]string{true: "retake", false: "supersede"}[sameID], func(t *testing.T) {
			ctx, id := replicaFixture(t)
			s, rec := fleetBoxFixture(t)
			id.Incarnation, _ = Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
			if err := SetRecordFleetBox(ctx, s, id.Account, id.App, id.Host, FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "local", time.Now()); err != nil {
				t.Fatal(err)
			}
			r, err := SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "acquire", Box: "local", BootID: "boot"}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			d := replicas.Deploy{ID: "deploy", Incarnation: id.Incarnation, Term: r.Coordinator.Term, Target: replicas.Build{Version: "v1", Digest: "digest"}, Phase: "pending"}
			r, err = SetRecordReplicaRelease(ctx, s, id, 0, d)
			if err != nil {
				t.Fatal(err)
			}
			next := d
			if !sameID {
				// R9: only a changed target supersedes a dead term's pending.
				next.ID = "retry"
				next.Target = replicas.Build{Version: "v2", Digest: "digest-2"}
			}
			if replay, err := SetRecordReplicaRelease(ctx, s, id, 1, next); sameID {
				if err != nil || replay.RecordSeq != r.RecordSeq {
					t.Fatalf("same-term begin replay: %+v %v", replay, err)
				}
				changed := next
				changed.Target.Digest = "other"
				if _, err := SetRecordReplicaRelease(ctx, s, id, 1, changed); err == nil {
					t.Fatal("begin changed target")
				}
			} else if err == nil {
				t.Fatal("live pending replaced")
			}
			// Expire A without sleeping; only a coordinator acquisition can
			// create the live successor term.
			key := RecordKey(id.Account, id.App, id.Host)
			raw, etag, err := s.Get(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			var expired Record
			if err := json.Unmarshal(raw, &expired); err != nil {
				t.Fatal(err)
			}
			expired.Coordinator.ExpiresAt = time.Now().Add(-time.Second)
			raw, err = json.Marshal(expired)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Put(ctx, key, raw, etag); err != nil {
				t.Fatal(err)
			}
			r, err = SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "acquire", Box: "local", BootID: "boot"}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			next.Term = r.Coordinator.Term
			if sameID {
				changed := next
				changed.Target.Digest = "other-digest"
				if _, err := SetRecordReplicaRelease(ctx, s, id, 1, changed); err == nil {
					t.Fatal("retake changed pinned target")
				}
			}
			// A successor must first persist pending, never jump directly
			// from the dead term's pending to successful evidence.
			for _, phase := range []string{"released", "releasing"} {
				bad := next
				bad.Phase = phase
				if _, err := SetRecordReplicaRelease(ctx, s, id, 1, bad); err == nil {
					t.Fatal("successor skipped pending")
				}
			}
			r, err = SetRecordReplicaRelease(ctx, s, id, 1, next)
			if err != nil {
				t.Fatal(err)
			}
			if r.ReplicaDeploy.ID != next.ID || r.ReplicaDeploy.Term != next.Term || r.ReplicaDeploy.Revision != 2 {
				t.Fatal("pending not retaken")
			}
			late := d
			late.Phase = "releasing"
			if _, err := SetRecordReplicaRelease(ctx, s, id, 2, late); err == nil {
				t.Fatal("dead term executed")
			}
			next.Phase = "releasing"
			if _, err := SetRecordReplicaRelease(ctx, s, id, 2, next); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// swapWorld is a two-box assignment whose coordinator a has passed the
// release of deploy-2.
type swapWorld struct {
	ctx  context.Context
	s    release.Store
	id   replicas.Identity
	want replicas.Expect
	rec  *Record
	term string
}

var swapTarget = replicas.Build{Version: "v2", Digest: "canonical-2"}

func newSwapWorld(t *testing.T, phases ...string) *swapWorld {
	t.Helper()
	ctx, s, _, id, want := assignmentFixture(t)
	_, err := SetRecordReplicaAssignment(ctx, s, id, want, replicas.Assignment{Desired: 2, Boxes: []string{"a", "b"}})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "acquire", Box: "a", BootID: "boot"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	w := &swapWorld{ctx: ctx, s: s, id: id, want: want, rec: rec, term: rec.Coordinator.Term}
	if len(phases) == 0 {
		phases = []string{"pending", "releasing", "released"}
	}
	w.release(t, "deploy-2", swapTarget, "", phases...)
	return w
}

func (w *swapWorld) revision() uint64 {
	if w.rec.ReplicaDeploy == nil {
		return 0
	}
	return w.rec.ReplicaDeploy.Revision
}

func (w *swapWorld) release(t *testing.T, deployID string, target replicas.Build, retryOf string, phases ...string) {
	t.Helper()
	for _, phase := range phases {
		d := replicas.Deploy{ID: deployID, Incarnation: w.id.Incarnation, Term: w.term, Target: target, Phase: phase}
		if phase == "pending" {
			d.RetryOf = retryOf
		}
		rec, err := SetRecordReplicaRelease(w.ctx, w.s, w.id, w.revision(), d)
		if err != nil {
			t.Fatalf("%s %s: %v", deployID, phase, err)
		}
		w.rec = rec
	}
}

func (w *swapWorld) change(op string) replicas.DeployChange {
	d := w.rec.ReplicaDeploy
	c := replicas.DeployChange{Op: op, ID: d.ID, Box: "a", Target: d.Target}
	if op != "ack" {
		c.Term = w.term
	}
	return c
}

func (w *swapWorld) apply(t *testing.T, c replicas.DeployChange) {
	t.Helper()
	rec, err := SetRecordReplicaDeploy(w.ctx, w.s, w.id, w.revision(), c, time.Now())
	if err != nil {
		t.Fatalf("%s: %v", c.Op, err)
	}
	w.rec = rec
}

func (w *swapWorld) ack(box string, switched bool) replicas.DeployChange {
	d := w.rec.ReplicaDeploy
	return replicas.DeployChange{Op: "ack", ID: d.ID, Box: box, Target: d.Target, Permit: d.Swap.Permit, Switched: switched}
}

// swapThrough orders a and b and switches both, then closes the deploy.
func (w *swapWorld) swapThrough(t *testing.T) {
	t.Helper()
	order := w.change("order")
	order.Order = []string{"a", "b"}
	w.apply(t, order)
	for _, box := range []string{"a", "b"} {
		permit := w.change("permit")
		permit.Grant = box
		w.apply(t, permit)
		w.apply(t, w.ack(box, true))
	}
	w.apply(t, w.change("done"))
}

// TestReplicaDeployTransitionCASStore: the typed writer rejudges the
// lifetime, live term, coordinator box, assignment and revision on every
// attempt, including a store-conflict retry, and only an assigned box
// holding the permit acknowledges it.
func TestReplicaDeployTransitionCASStore(t *testing.T) {
	w := newSwapWorld(t)
	order := w.change("order")
	order.Order = []string{"a", "c"}
	if _, err := SetRecordReplicaDeploy(w.ctx, w.s, w.id, w.revision(), order, time.Now()); err == nil {
		t.Fatal("ordered an unassigned box")
	}
	stale := w.id
	stale.Incarnation = "recreated"
	order.Order = []string{"a", "b"}
	if _, err := SetRecordReplicaDeploy(w.ctx, w.s, stale, w.revision(), order, time.Now()); err == nil {
		t.Fatal("stale lifetime accepted")
	}
	if _, err := SetRecordReplicaDeploy(w.ctx, w.s, w.id, w.revision(), order, time.Now(), SoleFleetBox{Fleet: "pi", Box: "a"}); err == nil {
		t.Fatal("legacy sole-box proof accepted on an assignment")
	}
	w.apply(t, order)
	permit := w.change("permit")
	permit.Grant = "a"
	for _, kind := range []string{"term", "expiry", "revision", "assignment", "lifetime"} {
		t.Run(kind, func(t *testing.T) {
			base := w.s
			raced := assignmentReplace(t, base, w.id, func(r *Record) {})
			conflict := &replicaConflictStore{Store: base}
			conflict.hook = func(ctx context.Context, key string, body []byte, etag string) {
				raced = assignmentReplace(t, base, w.id, func(r *Record) {
					switch kind {
					case "term":
						r.Coordinator.Term = "successor"
					case "expiry":
						r.Coordinator.ExpiresAt = time.Now().Add(-time.Second)
					case "revision":
						r.ReplicaDeploy.Revision++
					case "assignment":
						r.ReplicaAssignment.Boxes = []string{"b"}
						r.ReplicaAssignment.Retiring = []string{"a"}
					case "lifetime":
						r.CreatedAt = r.CreatedAt.Add(time.Second)
					}
				})
			}
			if _, err := SetRecordReplicaDeploy(w.ctx, conflict, w.id, w.revision(), permit, time.Now()); err == nil {
				t.Fatal("CAS retry accepted fenced state")
			}
			if got := assignmentBytes(t, base, w.id); !bytes.Equal(got, raced) {
				t.Fatal("retry wrote")
			}
			// Restore the world for the next case.
			assignmentReplace(t, base, w.id, func(r *Record) { *r = *w.rec })
			w.rec, _ = GetRecord(w.ctx, base, w.id.Account, w.id.App, w.id.Host)
		})
	}
	w.apply(t, permit)
	if !ReplicaSwapActive(w.rec) || !ReplicaSwapFrozen(w.rec) {
		t.Fatal("granted permit is not active")
	}
	for _, box := range []string{"b", "c"} {
		ack := w.ack(box, true)
		if _, err := SetRecordReplicaDeploy(w.ctx, w.s, w.id, w.revision(), ack, time.Now()); err == nil {
			t.Fatalf("%s acked a's permit", box)
		}
	}
	w.apply(t, w.ack("a", true))
	if ReplicaSwapActive(w.rec) || w.rec.ReplicaDeploy.Swap.Completed[0] != "a" {
		t.Fatalf("ack did not resolve: %+v", w.rec.ReplicaDeploy.Swap)
	}
}

// TestReplicaReleaseDurableAttemptWins (R9): the release writer binds every
// box, including a v0.34 box posting a plain begin: an unchanged target
// keeps the record's attempt after released, failed, unknown and done,
// unless an unconsumed durable RetryOf names that failed attempt.
func TestReplicaReleaseDurableAttemptWins(t *testing.T) {
	for _, end := range []string{"released", "failed", "unknown", "done"} {
		t.Run(end, func(t *testing.T) {
			phases := []string{"pending", "releasing", end}
			if end == "done" {
				phases = phases[:2]
				phases = append(phases, "released")
			}
			w := newSwapWorld(t, phases...)
			if end == "done" {
				w.swapThrough(t)
			}
			fresh := replicas.Deploy{ID: "v034-fresh", Incarnation: w.id.Incarnation, Term: w.term, Target: swapTarget, Phase: "pending"}
			if _, err := SetRecordReplicaRelease(w.ctx, w.s, w.id, w.revision(), fresh); err == nil {
				t.Fatal("old-box begin with a fresh ID started a second run")
			}
			forged := fresh
			forged.RetryOf = "deploy-2"
			if _, err := SetRecordReplicaRelease(w.ctx, w.s, w.id, w.revision(), forged); err == nil {
				t.Fatal("RetryOf without a durable request")
			}
			_, err := RequestRecordReplicaRetry(w.ctx, w.s, w.id, "deploy-2", "request-1")
			if end == "released" || end == "done" {
				if err == nil {
					t.Fatal("retry requested for a passed release")
				}
				changed := fresh
				changed.Target = replicas.Build{Version: "v3", Digest: "canonical-3"}
				if _, err := SetRecordReplicaRelease(w.ctx, w.s, w.id, w.revision(), changed); err != nil {
					t.Fatalf("new build refused: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			w.rec, _ = GetRecord(w.ctx, w.s, w.id.Account, w.id.App, w.id.Host)
			// A lost reply to the retry request: asking again changes nothing.
			again, err := RequestRecordReplicaRetry(w.ctx, w.s, w.id, "deploy-2", "request-1")
			if err != nil || again.RecordSeq != w.rec.RecordSeq {
				t.Fatalf("retry replay: %v", err)
			}
			if _, err := SetRecordReplicaRelease(w.ctx, w.s, w.id, w.revision(), fresh); err == nil {
				t.Fatal("plain begin consumed the retry")
			}
			w.release(t, "retry-1", swapTarget, "deploy-2", "pending")
			if w.rec.ReplicaDeploy.RetryOf != "deploy-2" || w.rec.ReplicaDeploy.RetryRequest != "request-1" || replicas.RetryRequested(w.rec.ReplicaDeploy) {
				t.Fatalf("retry not consumed: %+v", w.rec.ReplicaDeploy)
			}
			second := forged
			second.ID = "retry-2"
			if _, err := SetRecordReplicaRelease(w.ctx, w.s, w.id, w.revision(), second); err == nil {
				t.Fatal("consumed retry minted a second attempt")
			}
			w.release(t, "retry-1", swapTarget, "", "releasing", "released")
			if w.rec.ReplicaDeploy.RetryOf != "deploy-2" || w.rec.ReplicaDeploy.LastGood != swapTarget {
				t.Fatalf("retry lost its fields: %+v", w.rec.ReplicaDeploy)
			}
		})
	}
}

// TestReplicaDeployPermitBlocksNewAttempt (R2): an unresolved permit,
// halted or not, refuses any new attempt from either writer; only its box's
// ack, or that box's retirement proof after a halt, resolves it. Two
// complete deploys run back to back.
func TestReplicaDeployPermitBlocksNewAttempt(t *testing.T) {
	w := newSwapWorld(t)
	order := w.change("order")
	order.Order = []string{"a", "b"}
	w.apply(t, order)
	permit := w.change("permit")
	permit.Grant = "a"
	w.apply(t, permit)
	next := replicas.Deploy{ID: "deploy-3", Incarnation: w.id.Incarnation, Term: w.term, Target: replicas.Build{Version: "v3", Digest: "canonical-3"}, Phase: "pending"}
	if _, err := SetRecordReplicaRelease(w.ctx, w.s, w.id, w.revision(), next); !errors.Is(err, replicas.ErrFenced) {
		t.Fatalf("new attempt over an open permit: %v", err)
	}
	// Placement halts the swap; membership unfreezes but the permit stays.
	want := w.want
	want.Revision, want.RecordSeq = w.rec.ReplicaAssignment.Revision, w.rec.RecordSeq
	rec, err := HaltRecordReplicaDeploy(w.ctx, w.s, w.id, want, w.revision())
	if err != nil {
		t.Fatal(err)
	}
	w.rec = rec
	d := w.rec.ReplicaDeploy
	if d.Phase != "released" || !d.Swap.Halted || d.Swap.ActiveBox != "a" || !ReplicaSwapActive(w.rec) || ReplicaSwapFrozen(w.rec) {
		t.Fatalf("halt: %+v", d)
	}
	if _, err := HaltRecordReplicaDeploy(w.ctx, w.s, w.id, want, w.revision()); err == nil {
		t.Fatal("halted twice")
	}
	if _, err := SetRecordReplicaRelease(w.ctx, w.s, w.id, w.revision(), next); !errors.Is(err, replicas.ErrFenced) {
		t.Fatalf("new attempt over a halted permit: %v", err)
	}
	if _, err := RequestRecordReplicaRetry(w.ctx, w.s, w.id, "deploy-2", "request-1"); err == nil {
		t.Fatal("retry over a halted permit")
	}
	// The old box returns and answers its permit: resolved, not completed.
	w.apply(t, w.ack("a", false))
	if ReplicaSwapActive(w.rec) || len(w.rec.ReplicaDeploy.Swap.Completed) != 0 {
		t.Fatalf("returning box: %+v", w.rec.ReplicaDeploy.Swap)
	}
	w.release(t, "deploy-3", next.Target, "", "pending", "releasing", "released")
	if w.rec.ReplicaDeploy.LastGood != next.Target {
		t.Fatalf("LastGood: %+v", w.rec.ReplicaDeploy)
	}
	w.swapThrough(t)
	w.release(t, "deploy-4", replicas.Build{Version: "v4", Digest: "canonical-4"}, "", "pending", "releasing", "released")
	w.swapThrough(t)
	if w.rec.ReplicaDeploy.Phase != "done" || w.rec.ReplicaDeploy.ID != "deploy-4" {
		t.Fatalf("second deploy: %+v", w.rec.ReplicaDeploy)
	}
}

// TestReplicaDeployRetiredResolvesHaltedPermit: a halted permit's box that
// placement moved to Retiring resolves the permit with its root termination
// proof, in the same write, without completing it.
func TestReplicaDeployRetiredResolvesHaltedPermit(t *testing.T) {
	w := newSwapWorld(t)
	order := w.change("order")
	order.Order = []string{"a", "b"}
	w.apply(t, order)
	permit := w.change("permit")
	permit.Grant = "a"
	w.apply(t, permit)
	want := w.want
	want.Revision, want.RecordSeq = w.rec.ReplicaAssignment.Revision, w.rec.RecordSeq
	if _, err := SetRecordReplicaAssignment(w.ctx, w.s, w.id, want, replicas.Assignment{Revision: want.Revision, Desired: 2, Boxes: []string{"b"}, Retiring: []string{"a"}}); err == nil {
		t.Fatal("membership changed under an active swap")
	}
	rec, err := HaltRecordReplicaDeploy(w.ctx, w.s, w.id, want, w.revision())
	if err != nil {
		t.Fatal(err)
	}
	want.RecordSeq = rec.RecordSeq
	rec, err = SetRecordReplicaAssignment(w.ctx, w.s, w.id, want, replicas.Assignment{Revision: want.Revision, Desired: 2, Boxes: []string{"b"}, Retiring: []string{"a"}})
	if err != nil {
		t.Fatalf("halted swap still froze membership: %v", err)
	}
	if !ReplicaSwapActive(rec) {
		t.Fatal("membership change resolved the permit")
	}
	rec, err = RecordReplicaRetired(w.ctx, w.s, w.id, rec.ReplicaAssignment.Revision, "a")
	if err != nil {
		t.Fatal(err)
	}
	if ReplicaSwapActive(rec) || len(rec.ReplicaDeploy.Swap.Completed) != 0 || !rec.ReplicaDeploy.Swap.Halted || len(rec.ReplicaAssignment.Retiring) != 0 {
		t.Fatalf("retirement proof: %+v %+v", rec.ReplicaDeploy.Swap, rec.ReplicaAssignment)
	}
}

// TestReplicaDeployLastGoodSurvivesFailures (R3, R13): a legacy released
// record without LastGood normalizes on the next begin; failures and unknown
// results never clear it; the next pass sets it to its own target.
func TestReplicaDeployLastGoodSurvivesFailures(t *testing.T) {
	w := newSwapWorld(t)
	// Make the record legacy: released without LastGood.
	assignmentReplace(t, w.s, w.id, func(r *Record) { r.ReplicaDeploy.LastGood = replicas.Build{} })
	w.rec, _ = GetRecord(w.ctx, w.s, w.id.Account, w.id.App, w.id.Host)
	v3 := replicas.Build{Version: "v3", Digest: "canonical-3"}
	w.release(t, "deploy-3", v3, "", "pending")
	if w.rec.ReplicaDeploy.LastGood != swapTarget {
		t.Fatalf("legacy released not normalized: %+v", w.rec.ReplicaDeploy)
	}
	w.release(t, "deploy-3", v3, "", "failed")
	v4 := replicas.Build{Version: "v4", Digest: "canonical-4"}
	w.release(t, "deploy-4", v4, "", "pending", "releasing", "unknown")
	if w.rec.ReplicaDeploy.LastGood != swapTarget {
		t.Fatalf("failure cleared LastGood: %+v", w.rec.ReplicaDeploy)
	}
	w.release(t, "deploy-5", replicas.Build{Version: "v5", Digest: "canonical-5"}, "", "pending", "failed")
	if w.rec.ReplicaDeploy.LastGood != swapTarget {
		t.Fatalf("second failure cleared LastGood: %+v", w.rec.ReplicaDeploy)
	}
	forged := replicas.Deploy{ID: "deploy-6", Incarnation: w.id.Incarnation, Term: w.term, Target: v3, Phase: "pending", LastGood: v3}
	if _, err := SetRecordReplicaRelease(w.ctx, w.s, w.id, w.revision(), forged); err == nil {
		t.Fatal("a box wrote LastGood")
	}
}

// failingPutStore fails the next Put of key once.
type failingPutStore struct {
	release.Store
	key  string
	fail bool
}

func (s *failingPutStore) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	if s.fail && key == s.key {
		s.fail = false
		return "", errors.New("store unavailable")
	}
	return s.Store.Put(ctx, key, body, etag)
}

// TestReplicaRetryReplayFinishesOnlyUnreached (R1, fix round 2): one retry
// request arms A, fails on B, and A's retried release then fails. Replaying
// the same request, with its original targets or after a fresh strict
// read, finishes only B and never arms A's newer attempt; a new request
// does. An unreadable record refuses the whole request.
func TestReplicaRetryReplayFinishesOnlyUnreached(t *testing.T) {
	ctx := WithRecordSequence(context.Background())
	base := release.NewDirStore(t.TempDir())
	target := replicas.Build{Version: "v1", Digest: "canonical"}
	put := func(host string, d replicas.Deploy) {
		t.Helper()
		key := RecordKey("acme", "shop", host)
		raw, etag, err := base.Get(ctx, key)
		if err != nil {
			rec := Record{Schema: 1, Account: "acme", App: "shop", Host: host, Slug: host[:1], Channel: "edge", CreatedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
			if err := CreateRecord(ctx, base, rec); err != nil {
				t.Fatal(err)
			}
			if raw, etag, err = base.Get(ctx, key); err != nil {
				t.Fatal(err)
			}
		}
		rec, err := DecodeRecord(raw)
		if err != nil {
			t.Fatal(err)
		}
		d.Incarnation, _ = Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
		rec.ReplicaDeploy = &d
		raw, _ = json.Marshal(rec)
		if _, err := base.Put(ctx, key, raw, etag); err != nil {
			t.Fatal(err)
		}
	}
	get := func(host string) *replicas.Deploy {
		t.Helper()
		rec, err := GetRecord(ctx, base, "acme", "shop", host)
		if err != nil {
			t.Fatal(err)
		}
		return rec.ReplicaDeploy
	}
	list := func() ([]Record, map[string]bool) {
		t.Helper()
		recs, unreadable, err := ListRecordsStrict(ctx, base, "acme", "shop", 100)
		if err != nil {
			t.Fatal(err)
		}
		return recs, unreadable
	}
	put("a.example.com", replicas.Deploy{ID: "a1", Target: target, Phase: "failed", Term: "t", Revision: 3})
	put("b.example.com", replicas.Deploy{ID: "b1", Target: target, Phase: "unknown", Term: "t", Revision: 3})

	recs, unreadable := list()
	targets, err := ReplicaRetryTargets(recs, unreadable, "edge", "v1", "req-1")
	if err != nil || len(targets) != 2 {
		t.Fatalf("targets: %d %v", len(targets), err)
	}
	failing := &failingPutStore{Store: base, key: RecordKey("acme", "shop", "b.example.com"), fail: true}
	if err := RequestReplicaRetries(ctx, failing, targets, "req-1"); err == nil {
		t.Fatal("B's failed write was not reported")
	}
	if a := get("a.example.com"); !replicas.RetryRequested(a) || a.RetryRequest != "req-1" {
		t.Fatalf("A not armed: %+v", a)
	}
	// A's coordinator consumes the retry, and the new attempt fails too.
	put("a.example.com", replicas.Deploy{ID: "a2", Target: target, Phase: "failed", Term: "t2", RetryOf: "a1", RetryRequest: "req-1", Revision: 6})
	before := get("a.example.com")

	// Replay with the request's original targets: A is newer, B finishes.
	if err := RequestReplicaRetries(ctx, base, targets, "req-1"); err != nil {
		t.Fatal(err)
	}
	if a := get("a.example.com"); replicas.RetryRequested(a) || a.Revision != before.Revision {
		t.Fatalf("replay re-armed A's newer attempt: %+v", a)
	}
	if b := get("b.example.com"); !replicas.RetryRequested(b) || b.RetryRequest != "req-1" {
		t.Fatalf("replay did not finish B: %+v", b)
	}

	// Replay after a fresh strict read selects nothing this request reached.
	put("b.example.com", replicas.Deploy{ID: "b1", Target: target, Phase: "unknown", Term: "t", Revision: 3})
	recs, unreadable = list()
	targets, err = ReplicaRetryTargets(recs, unreadable, "edge", "v1", "req-1")
	if err != nil || len(targets) != 1 || targets[0].Host != "b.example.com" {
		t.Fatalf("fresh replay targets: %+v %v", targets, err)
	}
	// A new request is a new retry of A's newer failed attempt.
	targets, err = ReplicaRetryTargets(recs, unreadable, "edge", "v1", "req-2")
	if err != nil || len(targets) != 2 {
		t.Fatalf("new request targets: %d %v", len(targets), err)
	}
	if err := RequestReplicaRetries(ctx, base, targets, "req-2"); err != nil {
		t.Fatal(err)
	}
	if a := get("a.example.com"); !replicas.RetryRequested(a) || a.ID != "a2" || a.RetryRequest != "req-2" {
		t.Fatalf("new request did not arm A: %+v", a)
	}

	// Any record that cannot be read refuses the request.
	if _, err := base.Put(ctx, RecordKey("acme", "shop", "c.example.com"), []byte("not a record"), ""); err != nil {
		t.Fatal(err)
	}
	recs, unreadable = list()
	if _, err := ReplicaRetryTargets(recs, unreadable, "edge", "v1", "req-3"); !errors.Is(err, ErrReplicaRetryUnreadable) {
		t.Fatalf("unreadable record: %v", err)
	}
}

// TestReplicaRetryReplayRefusedWhenChanged (fix round 3): r1 arms A and
// fails writing B. If another request r2 then retries B and B's new attempt
// fails, or a new build starts an attempt on B, replaying r1 is refused
// whole with ErrReplicaRetryStale and writes nothing.
func TestReplicaRetryReplayRefusedWhenChanged(t *testing.T) {
	for _, change := range []string{"other-request", "new-target"} {
		t.Run(change, func(t *testing.T) {
			ctx := WithRecordSequence(context.Background())
			base := release.NewDirStore(t.TempDir())
			v1 := replicas.Build{Version: "v1", Digest: "canonical-1"}
			put := func(host string, d replicas.Deploy) {
				t.Helper()
				key := RecordKey("acme", "shop", host)
				raw, etag, err := base.Get(ctx, key)
				if err != nil {
					rec := Record{Schema: 1, Account: "acme", App: "shop", Host: host, Slug: host[:1], Channel: "edge", CreatedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
					if err := CreateRecord(ctx, base, rec); err != nil {
						t.Fatal(err)
					}
					if raw, etag, err = base.Get(ctx, key); err != nil {
						t.Fatal(err)
					}
				}
				rec, err := DecodeRecord(raw)
				if err != nil {
					t.Fatal(err)
				}
				d.Incarnation, _ = Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
				rec.ReplicaDeploy = &d
				raw, _ = json.Marshal(rec)
				if _, err := base.Put(ctx, key, raw, etag); err != nil {
					t.Fatal(err)
				}
			}
			targets := func(request string) ([]Record, error) {
				t.Helper()
				recs, unreadable, err := ListRecordsStrict(ctx, base, "acme", "shop", 100)
				if err != nil {
					t.Fatal(err)
				}
				return ReplicaRetryTargets(recs, unreadable, "edge", "v1", request)
			}
			snapshot := func() map[string]string {
				t.Helper()
				keys, err := base.List(ctx, "")
				if err != nil {
					t.Fatal(err)
				}
				out := map[string]string{}
				for _, k := range keys {
					raw, _, _ := base.Get(ctx, k)
					out[k] = string(raw)
				}
				return out
			}
			put("a.example.com", replicas.Deploy{ID: "a1", Target: v1, Phase: "failed", Term: "t", Revision: 3})
			put("b.example.com", replicas.Deploy{ID: "b1", Target: v1, Phase: "failed", Term: "t", Revision: 3})
			r1, err := targets("r1")
			if err != nil || len(r1) != 2 {
				t.Fatalf("r1 targets: %d %v", len(r1), err)
			}
			failing := &failingPutStore{Store: base, key: RecordKey("acme", "shop", "b.example.com"), fail: true}
			if err := RequestReplicaRetries(ctx, failing, r1, "r1"); err == nil {
				t.Fatal("B's failed write was not reported")
			}
			switch change {
			case "other-request":
				// r2, a legitimate new request, retries B; B2 fails.
				r2, err := targets("r2")
				if err != nil || len(r2) != 1 || r2[0].Host != "b.example.com" {
					t.Fatalf("r2 targets: %+v %v", r2, err)
				}
				if err := RequestReplicaRetries(ctx, base, r2, "r2"); err != nil {
					t.Fatal(err)
				}
				put("b.example.com", replicas.Deploy{ID: "b2", Target: v1, Phase: "failed", Term: "t2", RetryOf: "b1", RetryRequest: "r2", Revision: 6})
			case "new-target":
				// A new pointer: B starts the new build without any retry.
				put("b.example.com", replicas.Deploy{ID: "b-v2", Target: replicas.Build{Version: "v2", Digest: "canonical-2"}, Phase: "failed", Term: "t2", Revision: 6})
			}
			before := snapshot()
			if _, err := targets("r1"); !errors.Is(err, ErrReplicaRetryStale) {
				t.Fatalf("replay of r1: %v", err)
			}
			if !reflect.DeepEqual(snapshot(), before) {
				t.Fatal("the refused replay wrote")
			}
		})
	}
}

// TestReplicaSwapBaselineSurvivesTheRelease (Task 2): a new attempt records
// the LastGood it began with as Previous, so a copy that is not yet allowed
// the target still knows its baseline after the release passes and LastGood
// names the target. A failure keeps both, and the next attempt starts from
// the last passed build.
func TestReplicaSwapBaselineSurvivesTheRelease(t *testing.T) {
	w := newSwapWorld(t)
	w.swapThrough(t)
	v3 := replicas.Build{Version: "v3", Digest: "canonical-3"}
	w.release(t, "deploy-3", v3, "", "pending")
	if d := w.rec.ReplicaDeploy; d.Previous != swapTarget || d.LastGood != swapTarget {
		t.Fatalf("begin: %+v", d)
	}
	w.release(t, "deploy-3", v3, "", "releasing", "released")
	if d := w.rec.ReplicaDeploy; d.Previous != swapTarget || d.LastGood != v3 || d.Want("b") != swapTarget || d.Allows("b", w.id.Incarnation, v3.Digest) {
		t.Fatalf("released: %+v", d)
	}
	v4 := replicas.Build{Version: "v4", Digest: "canonical-4"}
	// deploy-3 is released with no open permit and not done: halt it first,
	// as an operator retry or a new pointer would find it. No copy switched
	// to v3, so every copy keeps its baseline, v2 (final wave, item 1);
	// LastGood still names v3.
	order := w.change("order")
	order.Order = []string{"a", "b"}
	w.apply(t, order)
	w.apply(t, w.change("halt"))
	w.release(t, "deploy-4", v4, "", "pending", "failed")
	if d := w.rec.ReplicaDeploy; d.Previous != swapTarget || d.LastGood != v3 || d.Want("b") != swapTarget || len(d.Baselines) != 0 {
		t.Fatalf("failed: %+v", d)
	}
	// A box's begin replay carries the Previous it read; the writer keeps it.
	d := *w.rec.ReplicaDeploy
	forged := replicas.Deploy{ID: "deploy-5", Incarnation: w.id.Incarnation, Term: w.term, Target: replicas.Build{Version: "v5", Digest: "canonical-5"}, Phase: "pending", Previous: replicas.Build{Version: "v0", Digest: "canonical-0"}}
	rec, err := SetRecordReplicaRelease(w.ctx, w.s, w.id, d.Revision, forged)
	if err != nil {
		t.Fatal(err)
	}
	if rec.ReplicaDeploy.Previous != swapTarget {
		t.Fatalf("a box chose the baseline: %+v", rec.ReplicaDeploy)
	}
}

// TestReplicaWriterCarriesPerBoxBaseline (#511 final wave, item 1; Astra
// C1, Fable I2): a new attempt keeps, for each box, the build that box was
// authorised to run under the attempt it replaces. A box in the old
// Swap.Completed keeps the old target; every other box keeps the old
// baseline. It holds through a retry of a halted swap, through that
// retry's own halt, and through a new build after it, and a box's copy of
// the baselines is ignored.
func TestReplicaWriterCarriesPerBoxBaseline(t *testing.T) {
	w := newSwapWorld(t)
	w.swapThrough(t) // v2 done on a and b
	v3 := replicas.Build{Version: "v3", Digest: "canonical-3"}
	// a switches to v3, b's switch fails: halted with a completed.
	halt := func(t *testing.T, switched map[string]bool) {
		t.Helper()
		order := w.change("order")
		order.Order = []string{"a", "b"}
		w.apply(t, order)
		for _, box := range []string{"a", "b"} {
			permit := w.change("permit")
			permit.Grant = box
			w.apply(t, permit)
			w.apply(t, w.ack(box, switched[box]))
			if !switched[box] {
				return
			}
		}
	}
	w.release(t, "deploy-3", v3, "", "pending", "releasing", "released")
	halt(t, map[string]bool{"a": true})
	if _, err := RequestRecordReplicaRetry(w.ctx, w.s, w.id, "deploy-3", "retry-1"); err != nil {
		t.Fatal(err)
	}
	w.rec, _ = GetRecord(w.ctx, w.s, w.id.Account, w.id.App, w.id.Host)
	check := func(t *testing.T, step string, previous replicas.Build, a replicas.Build) {
		t.Helper()
		d := w.rec.ReplicaDeploy
		if d.Previous != previous || d.Want("a") != a || d.Want("b") != previous || d.Allows("b", w.id.Incarnation, d.Target.Digest) && d.Target != previous {
			t.Fatalf("%s: %+v", step, d)
		}
	}
	for _, phase := range []string{"pending", "releasing", "released"} {
		w.release(t, "deploy-3r", v3, "deploy-3", phase)
		check(t, "retry "+phase, swapTarget, v3)
	}
	if d := w.rec.ReplicaDeploy; len(d.Baselines) != 1 || d.Baselines["a"] != v3 {
		t.Fatalf("retry baselines: %+v", d.Baselines)
	}
	// The retry halts the same way; a new build after it keeps both.
	halt(t, map[string]bool{"a": true})
	v4 := replicas.Build{Version: "v4", Digest: "canonical-4"}
	w.release(t, "deploy-4", v4, "", "pending")
	check(t, "v4 pending", swapTarget, v3)
	w.release(t, "deploy-4", v4, "", "releasing", "released")
	check(t, "v4 released", swapTarget, v3)
	// v4 halts before any box switched: the next build still keeps both.
	halt(t, nil)
	v5 := replicas.Build{Version: "v5", Digest: "canonical-5"}
	d := *w.rec.ReplicaDeploy
	forged := replicas.Deploy{ID: "deploy-5", Incarnation: w.id.Incarnation, Term: w.term, Target: v5, Phase: "pending", Baselines: map[string]replicas.Build{"b": v4}}
	rec, err := SetRecordReplicaRelease(w.ctx, w.s, w.id, d.Revision, forged)
	if err != nil {
		t.Fatal(err)
	}
	w.rec = rec
	check(t, "v5 pending", swapTarget, v3)
	// A done deploy resets every box to its target.
	w.release(t, "deploy-5", v5, "", "releasing", "released")
	w.swapThrough(t)
	w.release(t, "deploy-6", replicas.Build{Version: "v6", Digest: "canonical-6"}, "", "pending")
	if d := w.rec.ReplicaDeploy; d.Previous != v5 || len(d.Baselines) != 0 {
		t.Fatalf("after done: %+v", d)
	}
}

// TestReplicaWriterKeepsEmptyBaseline (#511 micro-fix, P1a; Astra C1,
// Fable I2): through the real writer, a box the replaced attempt
// authorised to run nothing may not start the old target without a
// permit during the replacement's pending, releasing or failed phases.
// The bootstrap case: deploy-2 is the lifetime's first attempt, a switched
// and b kept nothing before the halt; a retry and a new build follow. The
// legacy case: a released record with no Previous, LastGood or
// BaselineSet, which the begin normalises with an explicit empty baseline.
func TestReplicaWriterKeepsEmptyBaseline(t *testing.T) {
	v3 := replicas.Build{Version: "v3", Digest: "canonical-3"}
	check := func(t *testing.T, w *swapWorld, step string, switched map[string]bool) {
		t.Helper()
		d := w.rec.ReplicaDeploy
		if !d.BaselineSet {
			t.Fatalf("%s: the begin left the baseline implicit: %+v", step, d)
		}
		for _, box := range []string{"a", "b"} {
			if d.Allows(box, w.id.Incarnation, swapTarget.Digest) != switched[box] {
				t.Fatalf("%s: box %s may start the old target: %t, switched %t (%+v)", step, box, !switched[box], switched[box], d)
			}
		}
	}
	t.Run("bootstrap halted", func(t *testing.T) {
		for _, retry := range []bool{true, false} {
			w := newSwapWorld(t)
			order := w.change("order")
			order.Order = []string{"a", "b"}
			w.apply(t, order)
			permit := w.change("permit")
			permit.Grant = "a"
			w.apply(t, permit)
			w.apply(t, w.ack("a", true))
			permit = w.change("permit")
			permit.Grant = "b"
			w.apply(t, permit)
			w.apply(t, w.ack("b", false))
			if d := w.rec.ReplicaDeploy; !d.Swap.Halted || d.Previous != (replicas.Build{}) || d.Allows("b", w.id.Incarnation, swapTarget.Digest) {
				t.Fatalf("halted bootstrap: %+v", d)
			}
			id, target, retryOf := "deploy-3", v3, ""
			if retry {
				if _, err := RequestRecordReplicaRetry(w.ctx, w.s, w.id, "deploy-2", "retry-1"); err != nil {
					t.Fatal(err)
				}
				w.rec, _ = GetRecord(w.ctx, w.s, w.id.Account, w.id.App, w.id.Host)
				id, target, retryOf = "deploy-2r", swapTarget, "deploy-2"
			}
			w.release(t, id, target, retryOf, "pending")
			check(t, w, id+" pending", map[string]bool{"a": true})
			w.release(t, id, target, "", "releasing")
			check(t, w, id+" releasing", map[string]bool{"a": true})
			w.release(t, id, target, "", "failed")
			check(t, w, id+" failed", map[string]bool{"a": true})
		}
	})
	t.Run("legacy released", func(t *testing.T) {
		for _, last := range []string{"releasing", "failed"} {
			w := newSwapWorld(t)
			assignmentReplace(t, w.s, w.id, func(r *Record) {
				r.ReplicaDeploy.LastGood, r.ReplicaDeploy.Previous, r.ReplicaDeploy.BaselineSet = replicas.Build{}, replicas.Build{}, false
			})
			w.rec, _ = GetRecord(w.ctx, w.s, w.id.Account, w.id.App, w.id.Host)
			w.release(t, "deploy-3", v3, "", "pending")
			if w.rec.ReplicaDeploy.LastGood != swapTarget {
				t.Fatalf("legacy released not normalised: %+v", w.rec.ReplicaDeploy)
			}
			check(t, w, "pending", nil)
			w.release(t, "deploy-3", v3, "", last)
			check(t, w, last, nil)
		}
	})
}
