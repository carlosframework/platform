package managedboot

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// AdmissionDropInName sorts after every platform drop-in (50-carlos-*,
// config-sync's env drop-ins), so an earlier empty ConditionPathExists=
// reset is always followed by this assignment.
const AdmissionDropInName = "zz-carlos-managed-admission.conf"

// AdmissionDropIn is the body of every workload unit's admission drop-in:
// root has admitted the box (rule 12) and root has not held it (rule 21).
// systemd ANDs the two conditions.
const AdmissionDropIn = "[Unit]\nConditionPathExists=" + AdmittedMarker + "\nConditionPathExists=!" + HeldMarker + "\n"

// ControlDropInName lets the root control service write the admission
// directory under its ProtectSystem=strict sandbox.
const ControlDropInName = "60-carlos-managed-root.conf"

// ControlDropIn is ControlDropInName's body.
const ControlDropIn = "[Service]\nReadWritePaths=" + RootAdmissionDir + "\n"

// ControlUnit is the unit ControlDropInName belongs to.
const ControlUnit = "carlos-instance-control.service"

// WorkloadUnits are today's embedded units that run tenant code or tenant
// data work, plus the inference gateway and its replicator: they run no
// tenant code, but a joining box is not a gateway, so they wait for
// admission like any workload (and for their vendor key after it). They
// are the only entries that are not templates. Gating does not read this
// list: GatedUnits gates every unit that is not a MaintenanceUnits entry.
// It documents the set, and TestManagedUnitClassification pins it to
// GatedUnits' answer.
var WorkloadUnits = []string{
	"carlos-app@.service",
	"carlos-app@.socket",
	"carlos-instance@.service",
	"carlos-instance-gen@.service",
	"carlos-instance-sidecar@.service",
	"carlos-instance-cmd@.service",
	"carlos-instance-tty@.service",
	"carlos-instance-seed@.service",
	"carlos-instance-rootfs@.service",
	"carlos-instance-rootfs-gen@.service",
	"carlos-instance-rootfs-cmd@.service",
	"carlos-instance-rootfs-tty@.service",
	"carlos-instance-rootfs-worker@.service",
	"carlos-demo-build@.service",
	"carlos-demo-snapshot@.service",
	"carlos-dbread@.service",
	// The image helper decodes a tenant's pictures, the db-read worker's
	// shape: its socket is maintenance, each worker waits for admission.
	"carlos-image@.service",
	"carlos-instance-gvisor@.service",
	"carlos-demo-build-gvisor@.service",
	"carlos-inference.service",
	"carlos-inference-litestream.service",
}

// MaintenanceUnits are the platform's own units, the allowlist of units
// that carry no admission condition: a joining box must still bootstrap,
// report status, take updates and answer probes. A unit missing from it is
// gated until admission, which fails safe.
var MaintenanceUnits = []string{
	"carlos-edge.service",
	"carlos-relay.service",
	"carlos-adopt.service",
	"carlos-adopt.path",
	"carlos-adopt.timer",
	"carlos-config-sync.service",
	"carlos-system-update.service",
	"carlos-system-update.path",
	"carlos-system-recover.service",
	"carlos-restart.service",
	"carlos-restart.path",
	"carlos-stage.service",
	"carlos-stage.path",
	"carlos-instance-control.service",
	"carlos-instance-control.socket",
	"carlos-instance-probe.service",
	"carlos-instance-rootfs-probe.service",
	"carlos-instance-gvisor-probe.service",
	"carlos-runsc.service",
	"carlos-litestream.service",
	"carlos-hibernate-verify.service",
	"carlos-hibernate-verify.timer",
	"carlos-restore-verify.service",
	"carlos-restore-verify.timer",
	"carlos-dbread.socket",
	// The image helper's socket and its installer (edge image resize plan
	// 2, Task 6): the installer only fetches a pinned file, and the socket
	// starts workers, which are gated (carlos-image@.service above).
	"carlos-image.socket",
	"carlos-image-ensure.service",
	"carlos.slice",
	"carlos-instances.slice",
	"carlos-demo-builds.slice",
	"data-instances.mount",
	"run-carlos-instances.mount",
	"run-carlos-logs.mount",
	"carlos-managed-boot.service",
	// Main's units since 173c7033 (merge of origin/main 65951fbb): the
	// edge's ingress drain companion runs only __ingress-drain at stop; the
	// box-local mailer, its agent-only socket and its arming path run no
	// tenant code and serve only apps, which cannot run before admission.
	"carlos-edge-drain.service",
	"carlos-mailer.service",
	"carlos-mailer.socket",
	"carlos-mailer-arm.path",
	// The box-local pusher (platform push submission, Task 1), the
	// mailer's shape: its agent-only socket and arming path run no tenant
	// code and serve only apps, which cannot run before admission.
	"carlos-pusher.service",
	"carlos-pusher.socket",
	"carlos-pusher-arm.path",
}

// unitSuffixes are the systemd unit types a published unit file can be.
var unitSuffixes = []string{".service", ".socket", ".timer", ".path", ".mount", ".automount", ".slice", ".target", ".swap"}

// namedUnitRE is what a declared named unit may be called: a service or
// socket name, no path separator.
var namedUnitRE = regexp.MustCompile(`^[A-Za-z0-9:_.\\@-]{1,200}\.(service|socket)$`)

// ErrUnitScope refuses a unit whose admission drop-in would reach a
// maintenance unit, or a named unit that is not a plain service or socket.
var ErrUnitScope = errors.New("managedboot: this unit cannot carry the admission condition")

// unitType is ".service" for "x.service", "" for a name with no unit type.
func unitType(name string) string {
	for _, t := range unitSuffixes {
		if strings.HasSuffix(name, t) && len(name) > len(t) {
			return t
		}
	}
	return ""
}

// DropInScope is every drop-in directory name whose *.conf systemd applies
// to unit (systemd.unit(5)): the type-wide <type>.d, one per dash prefix
// of the name before any "@", the template's <name>@.<type>.d for an
// instance, and the unit's own <unit>.d.
func DropInScope(unit string) []string {
	typ := unitType(unit)
	if typ == "" {
		return nil
	}
	name := strings.TrimSuffix(unit, typ)
	dirs := []string{strings.TrimPrefix(typ, ".") + ".d"}
	base := name
	if at := strings.IndexByte(name, '@'); at >= 0 {
		base = name[:at]
	}
	for i := 0; i < len(base); i++ {
		if base[i] == '-' {
			dirs = append(dirs, base[:i+1]+typ+".d")
		}
	}
	if at := strings.IndexByte(name, '@'); at >= 0 && at+1 < len(name) {
		dirs = append(dirs, name[:at+1]+typ+".d")
	}
	return append(dirs, unit+".d")
}

// reachesMaintenance reports whether name's own drop-in directory is in
// the drop-in scope of a maintenance unit: a prefix form such as
// "carlos-.service" or "carlos-instance-.service" is.
func reachesMaintenance(name string) bool {
	if slices.Contains(MaintenanceUnits, name) || strings.HasSuffix(strings.TrimSuffix(name, unitType(name)), "-") {
		return true
	}
	for _, m := range MaintenanceUnits {
		if slices.Contains(DropInScope(m), name+".d") {
			return true
		}
	}
	return false
}

// GatedUnits is the set of units a managed box conditions on root's
// admission when units are published beside the declared named units:
// default-gated, every unit file that is not a MaintenanceUnits entry
// (the allowlist), so a template a later binary adds is gated without
// being listed anywhere. A named unit must be a plain service or socket
// name; any gated name whose drop-in would reach a maintenance unit is
// refused with ErrUnitScope before anything is written. Sorted, unique.
func GatedUnits(units, named []string) ([]string, error) {
	var out []string
	for _, u := range named {
		if !namedUnitRE.MatchString(u) || strings.ContainsAny(u, "/") || reachesMaintenance(u) {
			return nil, fmt.Errorf("%w: %s", ErrUnitScope, u)
		}
		out = append(out, u)
	}
	for _, u := range units {
		if unitType(u) == "" || strings.ContainsAny(u, "/") || slices.Contains(MaintenanceUnits, u) {
			continue
		}
		if reachesMaintenance(u) {
			return nil, fmt.Errorf("%w: %s", ErrUnitScope, u)
		}
		out = append(out, u)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}
