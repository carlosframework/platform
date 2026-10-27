package release

import (
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// TestBuildStateKeptCoversResident: BuildStateKept asks ActivatorOwned, so
// a resident rootfs instance's build state is one the agent keeps, as the
// host's keepsBuildState already says through ActivatorManaged [pf 1.13].
// Binary rows and sidecars answer as on main.
func TestBuildStateKeptCoversResident(t *testing.T) {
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
		{"hibernating sidecar", row(func(r *registry.Route) { r.Kind, r.Socket, r.Hibernate = "sidecar", "", true }), false},
		{"resident rootfs, no socket", row(func(r *registry.Route) { r.Runtime, r.Socket = registry.RuntimeRootfsV1, "" }), false},
		{"resident rootfs, platform alias", row(func(r *registry.Route) { r.Runtime, r.Platform = registry.RuntimeRootfsV1, true }), false},
		{"binary hibernating, named unit", row(func(r *registry.Route) { r.Hibernate, r.Unit = true, "carlos-app@shop" }), false},
	} {
		if got := BuildStateKept(c.rt); got != c.want {
			t.Errorf("BuildStateKept(%s) = %v, want %v", c.name, got, c.want)
		}
	}

	// The settings reading follows: a held resident whose build state is
	// not read yet is incomplete, so no sweep reads its refs as all there
	// are before keepsBuildState's read.
	u := UpdateSettings{Updates: UpdatesManual, Channel: "stable", Pin: "v1"}
	resident := row(func(r *registry.Route) { r.Runtime, r.UpdateSettings = registry.RuntimeRootfsV1, u.Column() })
	if _, err := SettingsRefs(resident); err == nil {
		t.Error("SettingsRefs(held resident, build state unread) = nil error, want incomplete")
	}
	awake := row(func(r *registry.Route) { r.UpdateSettings = u.Column() })
	if _, err := SettingsRefs(awake); err != nil {
		t.Errorf("SettingsRefs(held binary awake row) = %v, want nil as on main (the agent never refreshes it)", err)
	}
}
