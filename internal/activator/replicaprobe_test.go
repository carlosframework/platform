package activator

import (
	"context"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

func replicaProbeFixture(t *testing.T) (*Service, *fakeBackend, registry.Route) {
	t.Helper()
	a, b, _, _ := testActivator(t, time.Hour)
	rt := testRoute("shop.example.com")
	rt.Account, rt.App, rt.Region = "bab", "shop", "fleet/pi"
	rt.Hibernate, rt.Stateless = false, true
	rt.FleetBoxes, rt.Copies, rt.ReplicaRevision, rt.ReplicaIncarnation = `["a","b"]`, 2, 7, "life"
	a.Routes = startupRoutes{rt.Host: rt}
	a.Fleet = FleetWake{Mode: FleetWakeCheck, Fleet: "pi", Label: "a", Record: func(context.Context, registry.Route) (*provision.Record, error) {
		t.Fatal("probe read bucket")
		return nil, nil
	}}
	a.Coordinator = NewCoordinatorClient("a", "boot", func(context.Context, replicas.Identity, replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
		t.Fatal("probe acquired authority")
		return replicas.CoordinatorReply{}, nil
	}, nil)
	// Install launch evidence directly: the probe fixture never wakes.
	a.entries[rt.Host] = &actEntry{host: rt.Host, route: rt, state: actAwake,
		proc: &fakeProc{label: "instance", rec: b}, lastActive: time.Unix(1, 0),
		gen: Gen{N: 12, Stateless: true, Socket: "/unused/serving.sock", Build: "v1", Digest: "digest"}}
	return a, b, rt
}

func TestReplicaProbeNeverWakes(t *testing.T) {
	for _, state := range []string{"running", "asleep", "down", "hibernating", "waking", "fenced", "probe-held", "shutdown", "stateful", "legacy", "old-lifetime", "new-revision", "wrong-account", "removed", "unknown-fleet", "cancelled"} {
		t.Run(state, func(t *testing.T) {
			a, b, rt := replicaProbeFixture(t)
			e := a.entries[rt.Host]
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch state {
			case "asleep":
				delete(a.entries, rt.Host)
			case "down":
				e.proc.(*fakeProc).dead = true
			case "hibernating":
				e.state = actStopping
			case "waking":
				e.state = actWaking
			case "fenced":
				a.fences = map[string]uint64{rt.Host: 1}
			case "probe-held":
				e.probeHeld = true
			case "shutdown":
				a.shuttingDown = true
			case "stateful":
				e.gen.Stateless = false
			case "legacy":
				e.route.FleetBoxes = ""
			case "old-lifetime":
				rt.ReplicaIncarnation = "new"
			case "new-revision":
				rt.ReplicaRevision++
			case "wrong-account":
				rt.Account = "other"
			case "removed":
				rt.FleetBoxes = `["b"]`
			case "unknown-fleet":
				a.Fleet.Mode = FleetWakeUnknown
			case "cancelled":
				cancel()
			}
			a.Routes = startupRoutes{rt.Host: rt}
			c, err := a.ProbeCopy(ctx, rt.Host)
			if (err == nil) != (state == "running" || state == "new-revision") {
				t.Fatalf("copy=%+v err=%v", c, err)
			}
			if state == "new-revision" && c.AssignmentRevision != 8 {
				t.Fatalf("current revision=%d", c.AssignmentRevision)
			}
			if state == "running" && (c.Host != rt.Host || c.Box != "a" || c.BootID != "boot" || c.Incarnation != "life" || c.AssignmentRevision != 7 || c.Generation != 12 || c.Version != "v1" || c.Digest != "digest" || c.State != "running" || c.Healthy || c.Socket != e.gen.Socket) {
				t.Fatalf("evidence=%+v", c)
			}
			if acquires, restores, starts := b.counts(); acquires != 0 || restores != 0 || starts != 0 {
				t.Fatalf("probe woke: %d/%d/%d", acquires, restores, starts)
			}
			if e.inflight != 0 || e.lastActive != time.Unix(1, 0) || len(e.heldLegs) != 0 {
				t.Fatal("probe recorded activity")
			}
		})
	}
}
