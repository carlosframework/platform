package activator

import (
	"context"
	"testing"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

// A worker has no binary unit (rootfs apps plan 2, Task 1): UnitName
// answers "", and a wait keyed by "" would read the slice's own
// cgroup.events as the unit's. The wait refuses instead of reading.
func TestWaitRoleCgroupEmptyRefusesAWorker(t *testing.T) {
	t.Parallel()
	b := &ExecBackend{ServedPools: eligibleSharedPools, CgroupEvents: func(slice, unit string) (bool, bool, error) {
		t.Errorf("cgroup.events read for slice %q unit %q", slice, unit)
		return false, false, nil
	}}
	if err := b.waitRoleCgroupEmpty(context.Background(), registry.Route{Host: "shop.example.com"}, instancectl.RoleWorker); err == nil {
		t.Fatal("a worker's wait was not refused")
	}
}

// unitName answers an error, never "", for a role with no binary unit, and
// newUnitProcFor refuses before it watches anything.
func TestUnitNameRefusesAWorker(t *testing.T) {
	t.Parallel()
	if u, err := unitName(instancectl.RoleWorker, "shop.example.com", 0); err == nil || u != "" {
		t.Fatalf("unitName(worker) = %q, %v; want an error", u, err)
	}
	if u, err := unitName(instancectl.RoleRun, "shop.example.com", 0); err != nil || u != instancectl.UnitName(instancectl.RoleRun, "shop.example.com") {
		t.Fatalf("unitName(run) = %q, %v", u, err)
	}
	if u := runUnitName("shop.example.com", 7); u != instancectl.GenUnitName("shop.example.com", 7) {
		t.Fatalf("runUnitName(7) = %q", u)
	}
	b := &ExecBackend{ServedPools: eligibleSharedPools}
	if up, err := b.newUnitProcFor(registry.Route{Host: "shop.example.com"}, instancectl.RoleWorker, 0, instancePaths{}, instancectl.StartResponse{InvocationID: "inv"}, nil, nil); err == nil || up != nil {
		t.Fatalf("newUnitProcFor(worker) = %v, %v; want a refusal", up, err)
	}
}

// The role comes first (task 11 fix F4): only the run role has
// generations, so a binary row's worker, seed, sidecar or cmd at a
// generation names no unit, never a generation's; nor does unitNameFor.
func TestUnitNameChecksTheRoleBeforeTheGeneration(t *testing.T) {
	t.Parallel()
	bin := registry.Route{Host: "shop.example.com"}
	for _, role := range []instancectl.Role{instancectl.RoleWorker, instancectl.RoleSeed, instancectl.RoleSidecar, instancectl.RoleCmd} {
		if u, err := unitName(role, bin.Host, 3); err == nil || u != "" {
			t.Errorf("unitName(%s, gen 3) = %q, %v; want an error", role, u, err)
		}
		if u := unitNameFor(bin, role, 3); u != "" {
			t.Errorf("unitNameFor(binary, %s, gen 3) = %q, want \"\"", role, u)
		}
	}
	if u := unitNameFor(bin, instancectl.RoleWorker, 0); u != "" {
		t.Errorf("unitNameFor(binary, worker, 0) = %q, want \"\"", u)
	}
	if u := unitNameFor(bin, instancectl.RoleRun, 3); u != instancectl.GenUnitName(bin.Host, 3) {
		t.Errorf("unitNameFor(binary, run, gen 3) = %q", u)
	}
}

// mustUnitProc wraps newUnitProcFor for a test whose role always has a
// unit: mustUnitProc(t)(b.newUnitProcFor(...)).
func mustUnitProc(t *testing.T) func(*unitProc, error) *unitProc {
	return func(up *unitProc, err error) *unitProc {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return up
	}
}
