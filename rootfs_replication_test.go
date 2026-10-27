package main

import (
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// TestReplicationRailFollowsActivatorLeased: the rung is read where the
// activator replicates, which box-wide litestream decides by
// Route.ActivatorLeased (ops.FleetDBsWithSkipped). A resident rootfs
// instance never hibernates, but the activator replicates it, so the rail
// accepts a rung on it; an unknown runtime is the activator's too. Binary
// rows and sidecars answer as on main.
func TestReplicationRailFollowsActivatorLeased(t *testing.T) {
	row := func(edit func(*registry.Route)) registry.Route {
		rt := registry.Route{Host: "shop.example.com", Kind: "instance", App: "shop",
			Socket: "/run/carlos/instances/shop/app.sock", DBPath: "/data/instances/shop/shop.example.com.db"}
		edit(&rt)
		return rt
	}
	for _, c := range []struct {
		name   string
		rt     registry.Route
		accept bool
	}{
		{"resident rootfs", row(func(r *registry.Route) { r.Runtime = registry.RuntimeRootfsV1 }), true},
		{"unknown runtime", row(func(r *registry.Route) { r.Runtime = "rootfs-v9" }), true},
		{"resident rootfs, no db_path", row(func(r *registry.Route) { r.Runtime, r.DBPath = registry.RuntimeRootfsV1, "" }), false},
		{"binary hibernating", row(func(r *registry.Route) { r.Hibernate = true }), true},
		{"binary awake", row(func(*registry.Route) {}), false},
		{"hibernating sidecar", row(func(r *registry.Route) { r.Kind, r.Socket, r.Hibernate = "sidecar", "", true }), true},
		{"always-on sidecar", row(func(r *registry.Route) { r.Kind, r.Socket = "sidecar", "" }), false},
	} {
		if err := replicationRail(c.rt); (err == nil) != c.accept {
			t.Errorf("replicationRail(%s) = %v, want accepted %v", c.name, err, c.accept)
		}
	}
}
