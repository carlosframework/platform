package provision

import (
	"context"
	"encoding/json"
	"github.com/carlosframework/platform/internal/replicas"
	"testing"
	"time"
)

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
			r, err = SetRecordReplicaRelease(ctx, s, id, 1, d)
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
			if _, err := SetRecordReplicaRelease(ctx, s, id, 3, attempt); err != nil {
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
				next.ID = "retry"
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
