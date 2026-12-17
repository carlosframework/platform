package host

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

func TestStatelessBindingOnlyCoordinator(t *testing.T) {
	priorDue := backstopFullDue.Load()
	t.Cleanup(func() { backstopFullDue.Store(priorDue) })
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())
	reg := testRegistry(t)
	rt := registry.Route{Host: "shop.example.com", Kind: "instance", Stateless: true}
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	fleetBindingHook(store, "fleet", "follower")(rt)
	publishResidentFleetBindings(store, "fleet", "follower", reg)
	if _, _, err := store.Get(ctx, fleetBindingKey("fleet", rt.Host)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("follower wrote a binding: %v", err)
	}
	if !backstopFullDue.Load() {
		t.Fatal("stateless wake did not signal reconcile")
	}
	rec := provision.Record{Account: "bab", App: "shop", Host: rt.Host, Region: "fleet/fleet", FleetBox: "coordinator", CreatedAt: time.Unix(1, 0), Coordinator: &replicas.Coordinator{Term: "term", Box: "coordinator", BootID: "boot"}}
	incarnation, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	id := replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: incarnation}
	coordinator := activator.NewCoordinatorClient("coordinator", "boot", func(context.Context, replicas.Identity, replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
		return replicas.CoordinatorReply{Lease: *rec.Coordinator, RemainingMS: replicas.CoordinatorTTL.Milliseconds()}, nil
	}, nil)
	t.Cleanup(func() { coordinator.Close(ctx) })
	count := &statelessBindingStore{Store: store}
	publisher := &statelessBindingPublisher{store: count, fleet: "fleet", box: "coordinator", coordinator: coordinator}
	rt.Account, rt.App, rt.Provisioned, rt.Status, rt.ServingVersion = rec.Account, rec.App, true, "ready", "v1"
	if err := publisher.publish(ctx, rec, rt); err != nil {
		t.Fatal(err)
	}
	if count.gets != 0 || count.puts != 0 {
		t.Fatal("non-coordinator attempted binding I/O")
	}
	rec.Coordinator.ExpiresAt = time.Now().Add(replicas.CoordinatorTTL)
	if _, err := coordinator.Acquire(ctx, id); err != nil {
		t.Fatal(err)
	}
	// #1784: even holding the lease, the untied box offers the label
	// door no binding. Once tied, the same publisher can write one.
	untied := rec
	untied.FleetBox = ""
	if published, err := publisher.publishCurrent(ctx, untied, rt); err != nil || published || count.gets != 0 || count.puts != 0 {
		t.Fatalf("untied coordinator: published=%v err=%v gets=%d puts=%d", published, err, count.gets, count.puts)
	}
	if err := publisher.publish(ctx, rec, rt); err != nil {
		t.Fatal(err)
	}
	if count.gets != 1 || count.puts != 1 {
		t.Fatalf("coordinator requests: get=%d put=%d", count.gets, count.puts)
	}
	raw, _, err := store.Get(ctx, fleetBindingKey("fleet", rt.Host))
	if err != nil {
		t.Fatal(err)
	}
	var binding FleetBinding
	if err := json.Unmarshal(raw, &binding); err != nil || binding.Box != "coordinator" {
		t.Fatalf("binding: %+v, %v", binding, err)
	}
	rec.Coordinator.ExpiresAt = time.Now().Add(time.Hour)
	if err := publisher.publish(ctx, rec, rt); err != nil {
		t.Fatal(err)
	}
	if count.gets != 1 || count.puts != 1 {
		t.Fatal("unchanged/renewed state republished")
	}
	rec.ReplicaDeploy = &replicas.Deploy{ID: "deploy", Phase: "released", Revision: 2}
	if err := publisher.publish(ctx, rec, rt); err != nil {
		t.Fatal(err)
	}
	if count.puts != 2 {
		t.Fatal("deploy change did not publish")
	}
	// A read that outlives authority cannot reach either CAS write.
	count.afterGet = func() { coordinator.Close(ctx) }
	rec.ReplicaDeploy.Revision++
	if err := publisher.publish(ctx, rec, rt); err == nil {
		t.Fatal("lost coordinator wrote after the binding read")
	}
	if count.puts != 2 {
		t.Fatal("publication after authority loss")
	}
	if err := publisher.publish(ctx, rec, rt); err != nil {
		t.Fatal(err)
	}
	if count.gets != 3 {
		t.Fatal("follower kept polling binding")
	}
}

type statelessBindingStore struct {
	release.Store
	gets, puts int
	afterGet   func()
}

func (s *statelessBindingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.gets++
	body, etag, err := s.Store.Get(ctx, key)
	if s.afterGet != nil {
		s.afterGet()
	}
	return body, etag, err
}
func (s *statelessBindingStore) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	s.puts++
	return s.Store.Put(ctx, key, body, etag)
}

func TestStatelessBindingSignalsExistingTick(t *testing.T) {
	prior := backstopFullDue.Load()
	t.Cleanup(func() { backstopFullDue.Store(prior) })
	backstopFullDue.Store(false)
	f := newFastFixture(t)
	passes := 0
	d := f.deps(func() { passes++ })
	d.fullDue = &backstopFullDue
	now := time.Unix(1754640000, 0)
	fastTick(context.Background(), d, now)
	fleetBindingHook(f.store, "fleet", "box")(registry.Route{Host: "shop.example.com", Stateless: true})
	fastTick(context.Background(), d, now.Add(10*time.Second))
	if passes != 1 || backstopFullDue.Load() {
		t.Fatal("wake did not run one existing reconcile pass")
	}
	fastTick(context.Background(), d, now.Add(20*time.Second))
	if passes != 1 {
		t.Fatal("wake added recurring binding work")
	}
}
