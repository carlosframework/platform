package rollout

import (
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// TestManagedIncludesResidentRootfs: Managed asks ActivatorOwned, so the
// scheduler moves a resident rootfs instance although it never hibernates.
// A binary instance asleep and awake, a hibernating and an always-on binary
// sidecar, a named unit and a unit-backed row answer as on main.
func TestManagedIncludesResidentRootfs(t *testing.T) {
	row := func(edit func(*registry.Route)) registry.Route {
		rt := registry.Route{Host: "shop.example.com", Kind: "instance", App: "shop", Account: "bab", Status: "ready",
			Socket: "/run/carlos/instances/shop/app.sock"}
		edit(&rt)
		return rt
	}
	for _, c := range []struct {
		name string
		rt   registry.Route
		want bool
	}{
		{"resident rootfs", row(func(r *registry.Route) { r.Runtime = registry.RuntimeRootfsV1 }), true},
		{"unknown runtime", row(func(r *registry.Route) { r.Runtime = "rootfs-v9" }), true},
		{"binary hibernating", row(func(r *registry.Route) { r.Hibernate = true }), true},
		{"binary awake", row(func(*registry.Route) {}), false},
		{"hibernating sidecar", row(func(r *registry.Route) { r.Kind, r.Socket, r.Hibernate = "sidecar", "", true }), true},
		{"always-on sidecar", row(func(r *registry.Route) { r.Kind, r.Socket = "sidecar", "" }), true},
		{"resident rootfs, platform alias", row(func(r *registry.Route) { r.Runtime, r.Platform = registry.RuntimeRootfsV1, true }), false},
		{"resident rootfs, unit-backed", row(func(r *registry.Route) { r.Runtime, r.Backing = registry.RuntimeRootfsV1, registry.BackingUnit }), false},
		{"binary hibernating, named unit", row(func(r *registry.Route) { r.Hibernate, r.Unit = true, "carlos-app@shop" }), false},
	} {
		if got := Managed(c.rt); got != c.want {
			t.Errorf("Managed(%s) = %v, want %v", c.name, got, c.want)
		}
	}
}
