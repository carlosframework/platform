package provision

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

func replicaFixture(t *testing.T) (context.Context, replicas.Identity) {
	t.Helper()
	return context.Background(), replicas.Identity{Account: "acme", App: "shop", Host: "web.shop.example.com"}
}

func TestCoordinatorCASRechecksLifetimeAndExpiry(t *testing.T) {
	ctx, id := replicaFixture(t)
	s, rec := fleetBoxFixture(t)
	id.Incarnation, _ = Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err := SetRecordFleetBox(ctx, s, id.Account, id.App, id.Host, FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "local", time.Now()); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	got, err := SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "acquire", Box: "local", BootID: "boot-a"}, now)
	if err != nil {
		t.Fatal(err)
	}
	lease := *got.Coordinator
	for _, op := range []string{"renew", "release"} {
		change := replicas.CoordinatorChange{Op: op, Term: lease.Term, Box: lease.Box, BootID: lease.BootID}
		stale := id
		stale.Incarnation = "recreated"
		if _, err := SetRecordCoordinator(ctx, s, stale, change, now); err == nil {
			t.Fatal("stale lifetime accepted")
		}
		change.BootID = "boot-b"
		if _, err := SetRecordCoordinator(ctx, s, id, change, now); err == nil {
			t.Fatal("new boot accepted")
		}
		change.BootID = lease.BootID
		if _, err := SetRecordCoordinator(ctx, s, id, change, lease.ExpiresAt); err == nil {
			t.Fatal("expired authority accepted")
		}
	}
}

func TestCoordinatorRequiresAssignment(t *testing.T) {
	ctx, id := replicaFixture(t)
	s, rec := fleetBoxFixture(t)
	id.Incarnation, _ = Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	change := replicas.CoordinatorChange{Op: "acquire", Box: "local", BootID: "boot-a"}
	if _, err := SetRecordCoordinator(ctx, s, id, change, time.Now()); err == nil {
		t.Fatal("unassigned fleet instance acquired")
	}
	if err := SetRecordFleetBox(ctx, s, id.Account, id.App, id.Host, FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "other", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := SetRecordCoordinator(ctx, s, id, change, time.Now()); err == nil {
		t.Fatal("wrong assigned box acquired")
	}
}

func TestCoordinatorUnrelatedWritersPreserveFields(t *testing.T) {
	ctx, id := replicaFixture(t)
	s, rec := fleetBoxFixture(t)
	id.Incarnation, _ = Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err := SetRecordFleetBox(ctx, s, id.Account, id.App, id.Host, FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "local", time.Now()); err != nil {
		t.Fatal(err)
	}
	got, err := SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "acquire", Box: "local", BootID: "boot-a"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := updateRecord(ctx, s, id.Account, id.App, id.Host, func(r *Record) error { r.Coordinator = nil; return nil }); err == nil {
		t.Fatal("ordinary writer erased coordinator")
	}
	before := *got.Coordinator
	if _, err := updateRecord(ctx, s, id.Account, id.App, id.Host, func(r *Record) error { r.Coordinator.Term = "spoofed"; return nil }); err == nil {
		t.Fatal("ordinary writer replaced term")
	}
	current := fleetBoxGet(t, s)
	if current.Coordinator.Term != before.Term || current.Coordinator.Box != before.Box || current.Coordinator.BootID != before.BootID || !current.Coordinator.ExpiresAt.Equal(before.ExpiresAt) {
		t.Fatal("refused writer changed record")
	}
}

type replicaConflictStore struct {
	release.Store
	hook func(context.Context, string, []byte, string)
}

func (s *replicaConflictStore) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	if s.hook != nil {
		hook := s.hook
		s.hook = nil
		hook(ctx, key, body, etag)
		return "", release.ErrCASConflict
	}
	return s.Store.Put(ctx, key, body, etag)
}

func TestCoordinatorCASRetryRejudgesRecord(t *testing.T) {
	for _, kind := range []string{"expiry", "lifetime", "boot", "assignment"} {
		t.Run(kind, func(t *testing.T) {
			ctx, id := replicaFixture(t)
			base, rec := fleetBoxFixture(t)
			id.Incarnation, _ = Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
			if err := SetRecordFleetBox(ctx, base, id.Account, id.App, id.Host, FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "local", time.Now()); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			got, err := SetRecordCoordinator(ctx, base, id, replicas.CoordinatorChange{Op: "acquire", Box: "local", BootID: "boot-a"}, now)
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
				case "expiry":
					current.Coordinator.ExpiresAt = now.Add(-time.Second)
				case "lifetime":
					current.CreatedAt = current.CreatedAt.Add(time.Second)
				case "boot":
					current.Coordinator.BootID = "boot-b"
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
			if _, err := SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "renew", Term: got.Coordinator.Term, Box: "local", BootID: "boot-a"}, now); err == nil {
				t.Fatal("CAS retry revived fenced authority")
			}
			raw, _, err := base.Get(ctx, RecordKey(id.Account, id.App, id.Host))
			if err != nil || string(raw) != string(raced) {
				t.Fatalf("fenced retry wrote: %v", err)
			}
		})
	}
}

func TestCoordinatorPreservesDurableDeploy(t *testing.T) {
	ctx, id := replicaFixture(t)
	s, rec := fleetBoxFixture(t)
	id.Incarnation, _ = Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	rec.ReplicaDeploy = &replicas.Deploy{ID: "deploy-a", Incarnation: id.Incarnation, Target: replicas.Build{Version: "v1", Digest: "digest"}, Previous: replicas.Build{Version: "v0", Digest: "previous"}, Phase: "released", Term: "old-term", Swap: replicas.Swap{Order: []string{"local"}, Completed: []string{"local"}, ActiveBox: "local", Permit: 3}, LastGood: replicas.Build{Version: "v1", Digest: "digest"}, RetryOf: "deploy-0", Revision: 4}
	rec.FleetBox = "local"
	key := RecordKey(id.Account, id.App, id.Host)
	_, tag, err := s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, key, raw, tag); err != nil {
		t.Fatal(err)
	}
	got, err := SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "acquire", Box: "local", BootID: "boot-a"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(rec.ReplicaDeploy)
	actual, _ := json.Marshal(got.ReplicaDeploy)
	if string(actual) != string(want) {
		t.Fatal("coordinator write changed durable deploy")
	}
	if _, err := updateRecord(ctx, s, id.Account, id.App, id.Host, func(r *Record) error { r.ReplicaDeploy.Term = "spoofed"; return nil }); err == nil {
		t.Fatal("ordinary writer changed durable deploy")
	}
	if _, err := updateRecord(ctx, s, id.Account, id.App, id.Host, func(r *Record) error { r.ReplicaDeploy = nil; return nil }); err == nil {
		t.Fatal("ordinary writer erased durable deploy")
	}
	if _, err := updateRecord(ctx, s, id.Account, id.App, id.Host, func(r *Record) error { r.FleetBoxAt = "unchanged-authority"; return nil }); err != nil {
		t.Fatal(err)
	}
}
