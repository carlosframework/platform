package instancectl

import (
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/provision"
)

// A host over provision.MaxInstanceID bytes is keyed by a hashed instance
// ID that starts with "_" (provision.InstanceID). Every unit root starts
// for it carries that ID, so the agent's check of root's answer must
// accept it (#854: v0.34.34..v0.34.42 refused it and SIGKILLed the unit
// it had just started).
func TestValidateStartIdentityAcceptsHashedInstanceIDs(t *testing.T) {
	const long = "imageproxy.shop.staging.platform.example.com"
	if id := provision.InstanceID(long); !strings.HasPrefix(id, "_") {
		t.Fatalf("test host %q is not hashed (InstanceID %q); make it longer", long, id)
	}
	sys := execsandbox.EffectiveSystemd
	for _, tc := range []struct {
		name   string
		unit   string
		mode   execsandbox.Effective
		role   Role
		gen    uint64
		rootfs bool
		worker string
	}{
		{"run", UnitName(RoleRun, long), sys, RoleRun, 0, false, ""},
		{"seed", UnitName(RoleSeed, long), sys, RoleSeed, 0, false, ""},
		{"cmd", UnitName(RoleCmd, long), sys, RoleCmd, 0, false, ""},
		{"generation", GenUnitName(long, 7), sys, RoleRun, 7, false, ""},
		{"rootfs run", RootfsUnitName(RoleRun, long), sys, RoleRun, 0, true, ""},
		{"rootfs generation", RootfsGenUnitName(long, 7), sys, RoleRun, 7, true, ""},
		{"rootfs worker", WorkerUnitName(long, "sidekiq"), sys, RoleWorker, 0, true, "sidekiq"},
		{"gvisor run", GVisorUnitName(long), execsandbox.EffectiveGVisor, RoleRun, 0, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.unit == "" {
				t.Fatal("no unit name for the long host")
			}
			if _, ok := UnitFamily(tc.unit); !ok {
				t.Errorf("UnitFamily(%q) refused a hashed instance ID", tc.unit)
			}
			got := StartResponse{Unit: tc.unit, Sandbox: tc.mode, InvocationID: "inv"}
			if err := ValidateStartIdentity(got, tc.mode, long, tc.role, tc.gen, tc.rootfs, tc.worker); err != nil {
				t.Errorf("ValidateStartIdentity(%q) = %v, want nil", tc.unit, err)
			}
		})
	}
}

// The check still refuses what it exists to refuse: another host's unit,
// and an instance ID no host could have.
func TestValidateStartIdentityStillRefusesMismatches(t *testing.T) {
	const long = "imageproxy.shop.staging.platform.example.com"
	sys := execsandbox.EffectiveSystemd
	other := RootfsGenUnitName("billing.shop.staging.platform.example.com", 7)
	if err := ValidateStartIdentity(StartResponse{Unit: other, Sandbox: sys, InvocationID: "inv"}, sys, long, RoleRun, 7, true, ""); err == nil {
		t.Error("another host's generation unit was accepted")
	}
	for _, unit := range []string{
		UnitPrefixRun + Escape("a/b") + ".service",
		UnitPrefixRun + Escape("..") + ".service",
		UnitPrefixGVisor + Escape("x\x00y") + ".service",
	} {
		if _, ok := UnitFamily(unit); ok {
			t.Errorf("UnitFamily(%q) accepted an invalid instance ID", unit)
		}
	}
}
