package instancectl

import (
	"strings"

	"github.com/carlosframework/platform/internal/execsandbox"
)

// UnitFamily reports which sandbox family runs unit, and whether unit is a
// well-formed instance unit at all. The name's instance ID is checked as an
// instance ID (validInstanceIDPart), not as an OCI container ID: a host
// over provision.MaxInstanceID bytes is keyed by a hashed ID that starts
// with "_", which execsandbox.ValidID refuses (#854). Only a gVisor unit's
// ID becomes a container ID, as "run-"+iid (GVisorID), so only that is
// held to execsandbox.ValidID.
func UnitFamily(unit string) (execsandbox.Family, bool) {
	_, esc, ok := ParseUnitName(unit)
	if !ok {
		return "", false
	}
	id, ok := Unescape(esc)
	if !ok || !validInstanceIDPart(id) {
		return "", false
	}
	if strings.HasPrefix(unit, UnitPrefixGVisor) {
		if !execsandbox.ValidID("run-" + id) {
			return "", false
		}
		return execsandbox.FamilyGVisor, true
	}
	return execsandbox.FamilySystemd, true
}

// ValidateStartIdentity binds a response to the request and the agent's fixed
// effective mode. The expected name is only a check; callers retain got.Unit.
func ValidateStartIdentity(got StartResponse, mode execsandbox.Effective, host string, role Role, gen uint64, rootfs bool, worker string) error {
	if mode == "" {
		mode = execsandbox.EffectiveSystemd
	}
	if got.Sandbox != mode || got.Unit == "" {
		return execsandbox.ErrMismatch
	}
	if _, ok := UnitFamily(got.Unit); !ok {
		return execsandbox.ErrMismatch
	}
	want := ""
	switch {
	case mode == execsandbox.EffectiveGVisor:
		if rootfs || role != RoleRun || gen != 0 || worker != "" {
			return execsandbox.ErrMismatch
		}
		want = GVisorUnitName(host)
	case mode != execsandbox.EffectiveSystemd:
		return execsandbox.ErrMismatch
	case rootfs && worker != "":
		if role != RoleWorker || gen != 0 {
			return execsandbox.ErrMismatch
		}
		want = WorkerUnitName(host, worker)
	case gen != 0:
		if role != RoleRun {
			return execsandbox.ErrMismatch
		}
		want = GenUnitName(host, gen)
		if rootfs {
			want = RootfsGenUnitName(host, gen)
		}
	case rootfs:
		want = RootfsUnitName(role, host)
	default:
		want = UnitName(role, host)
	}
	if want == "" || got.Unit != want {
		return execsandbox.ErrMismatch
	}
	return nil
}
