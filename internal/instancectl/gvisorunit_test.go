package instancectl

import (
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/registry"
)

func TestGVisorFamilyPolicy(t *testing.T) {
	demoRoute := &registry.Route{DemoID: "demo"}
	for _, tc := range []struct {
		name         string
		mode         execsandbox.Effective
		role         Role
		route        *registry.Route
		box, claims  bool
		config, want error
	}{
		{"run", execsandbox.EffectiveGVisor, RoleRun, demoRoute, true, false, nil, nil},
		{"probe", execsandbox.EffectiveGVisor, roleProbe, nil, true, false, nil, nil},
		{"build", execsandbox.EffectiveGVisor, roleBuild, nil, true, false, nil, nil},
		{"config", execsandbox.EffectiveGVisor, RoleRun, demoRoute, true, false, execsandbox.ErrConfig, execsandbox.ErrConfig},
		{"mode", execsandbox.EffectiveSystemd, RoleRun, demoRoute, true, false, nil, execsandbox.ErrMismatch},
		{"box", execsandbox.EffectiveGVisor, RoleRun, demoRoute, false, false, nil, execsandbox.ErrUnsupported},
		{"route", execsandbox.EffectiveGVisor, RoleRun, &registry.Route{}, true, false, nil, execsandbox.ErrUnsupported},
		{"missing route", execsandbox.EffectiveGVisor, RoleRun, nil, true, false, nil, execsandbox.ErrUnsupported},
		{"rootfs", execsandbox.EffectiveGVisor, RoleRun, &registry.Route{Runtime: registry.RuntimeRootfsV1, DemoID: "demo"}, true, false, nil, execsandbox.ErrRootfs},
		{"claims", execsandbox.EffectiveGVisor, RoleRun, demoRoute, true, true, nil, execsandbox.ErrClaims},
		{"gen", execsandbox.EffectiveGVisor, roleGen, demoRoute, true, false, nil, execsandbox.ErrRole},
		{"sidecar", execsandbox.EffectiveGVisor, RoleSidecar, demoRoute, true, false, nil, execsandbox.ErrRole},
		{"seed", execsandbox.EffectiveGVisor, RoleSeed, demoRoute, true, false, nil, execsandbox.ErrRole},
		{"cmd", execsandbox.EffectiveGVisor, RoleCmd, demoRoute, true, false, nil, execsandbox.ErrRole},
		{"tty", execsandbox.EffectiveGVisor, RoleTTY, demoRoute, true, false, nil, execsandbox.ErrRole},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{SandboxEffective: execsandbox.EffectiveGVisor, DemoBox: tc.box, HostClaims: tc.claims, SandboxConfigErr: tc.config}
			family, err := s.unitFamily(tc.mode, tc.role, tc.route)
			if !errors.Is(err, tc.want) {
				t.Fatalf("family=%s err=%v want=%v", family, err, tc.want)
			}
			if err == nil && family != execsandbox.FamilyGVisor {
				t.Fatal(family)
			}
		})
	}
	for _, role := range []Role{roleGen, roleProbe, roleBuild, RoleGVisorRun} {
		if _, ok := ParseRole(string(role)); ok {
			t.Fatalf("public role %s", role)
		}
	}
}
