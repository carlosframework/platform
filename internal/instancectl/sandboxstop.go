package instancectl

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/provision"
)

const runProofProperties = "LoadState,ActiveState,SubState,InvocationID,MainPID,ControlPID,Job,ControlGroup"

func (s *Server) stopRunFamiliesBestEffort(ctx context.Context, host string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), DeadlineControl)
	defer cancel()
	for _, unit := range []string{UnitName(RoleRun, host), GVisorUnitName(host)} {
		if unit != "" {
			_ = s.stopAndProveRun(ctx, host, unit)
		}
	}
}

// stopRunFamilies runs while the caller holds the original-run start fence.
// Configuration and readiness cannot disable cleanup of an older family.
func (s *Server) stopRunFamilies(ctx context.Context, host string) error {
	if _, err := GVisorID(host, RoleRun, 0); err != nil {
		return errors.Join(s.stopAndProveRun(ctx, host, UnitName(RoleRun, host)), err)
	}
	return s.stopRunFamiliesID(ctx, provision.InstanceID(host))
}
func (s *Server) stopRunFamiliesID(ctx context.Context, iid string) error {
	if !validInstanceIDPart(iid) || !execsandbox.ValidID("run-"+iid) {
		return execsandbox.ErrRole
	}
	native := UnitPrefixRun + Escape(iid) + ".service"
	sibling := UnitPrefixGVisor + Escape(iid) + ".service"
	nativeErr := s.stopAndProveRun(ctx, iid, native)
	siblingErr := s.stopAndProveRun(ctx, iid, sibling)
	if err := errors.Join(nativeErr, siblingErr); err != nil {
		return err
	}
	if _, err := s.removeGenFiles(sibling, gvisorRemoveBundle); err != nil {
		return err
	}
	if err := s.removeGVisorDropIn(ctx, sibling); err != nil {
		return err
	}
	s.gvisorSweepBlocked.Delete(iid)
	return nil
}

func runInactive(m map[string]string) bool {
	return (m["ActiveState"] == "inactive" || m["ActiveState"] == "failed") &&
		(m["SubState"] == "dead" || m["SubState"] == "failed") &&
		m["MainPID"] == "0" && m["ControlPID"] == "0" && (m["Job"] == "" || m["Job"] == "0")
}
func (s *Server) stopAndProveRun(ctx context.Context, host, unit string) error {
	if s.gvisorUnitNeverLoaded(ctx, host, unit) {
		return nil
	}
	if strings.HasPrefix(unit, UnitPrefixRun) && s.effectiveSandbox() == execsandbox.EffectiveSystemd {
		if _, err := s.Systemctl(ctx, "stop", unit); err != nil {
			return fmt.Errorf("%s: %w", unit, err)
		}
		return s.proveRunGone(ctx, host, unit)
	}
	out, err := s.Systemctl(ctx, "show", "-p", runProofProperties, unit)
	if err != nil {
		return fmt.Errorf("%s: %w", unit, err)
	}
	m := parseShow(out)
	// An inactive invocation needs only proof, including a commandless template.
	// A running stop-post has a ControlPID or a nonterminal substate.
	if m["ActiveState"] != "inactive" || m["SubState"] != "dead" || !runInactive(m) {
		if _, err := s.Systemctl(ctx, "stop", unit); err != nil {
			return fmt.Errorf("%s: %w", unit, err)
		}
	}
	return s.proveRunGone(ctx, host, unit)
}

func (s *Server) proveRunGone(ctx context.Context, host, unit string) error {
	if s.gvisorUnitNeverLoaded(ctx, host, unit) {
		return nil
	}
	out, err := s.Systemctl(ctx, "show", "-p", runProofProperties, unit)
	if err != nil {
		return fmt.Errorf("%s: %w", unit, err)
	}
	m := parseShow(out)
	for _, key := range []string{"LoadState", "ActiveState", "SubState", "MainPID", "ControlPID"} {
		if _, ok := m[key]; !ok {
			return fmt.Errorf("%s: missing %s in stop proof", unit, key)
		}
	}
	if !runInactive(m) {
		return fmt.Errorf("%s: termination unproven", unit)
	}
	if s.CgroupRoot == "" {
		return fmt.Errorf("%s: cgroup root unavailable", unit)
	}
	want := "/" + filepath.Join(parentSlices, SliceName(host), unit)
	if group := m["ControlGroup"]; group != "" && group != want {
		return fmt.Errorf("%s: unexpected control group", unit)
	}
	path := filepath.Join(s.CgroupRoot, want, "cgroup.events")
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s: %w", unit, err)
	}
	populated := ""
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(line)
		if len(f) > 0 && f[0] == "populated" {
			if len(f) != 2 || populated != "" {
				return fmt.Errorf("%s: invalid cgroup proof", unit)
			}
			populated = f[1]
		}
	}
	if populated != "0" {
		return fmt.Errorf("%s: cgroup termination unproven", unit)
	}
	return nil
}

// Files precede every gVisor start and are removed only after proof. Under
// the start fence, their absence lets native /stop keep main's single stop;
// another host's files do not require proofs for this host (R2 N2b).
func (s *Server) sandboxRunFilesPresent(host string) (bool, error) {
	id, err := GVisorID(host, RoleRun, 0)
	if err != nil {
		return false, err
	}
	for _, root := range []string{s.sandboxBundleRoot, s.sandboxRootfsRoot} {
		if root == "" {
			continue
		}
		if _, err := os.Lstat(filepath.Join(root, id)); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return false, fmt.Errorf("%w: %v", errSandboxDrain, err)
		}
		// An unexpected leaf (including a dangling symlink) is retained state;
		// it cannot bypass the proof and the checked removal path.
		return true, nil
	}
	return false, nil
}

// gvisorUnitNeverLoaded proves a carlos-instance-gvisor@ instance gone
// without naming it to systemd. The template ships an empty ExecStart= that
// only a per-start drop-in fills, so `systemctl show` or `stop` of a name
// that was never started makes systemd load it and log "Service has no
// ExecStart=... Refusing" on every stop of a systemd-mode box. The proof
// here: no cgroup directory, no drop-in file a start could have used,
// and systemd does not list the name among the units it holds (a running
// unit, or one with a queued job, is always loaded). The listing asks for
// the family glob, never the escaped name: fnmatch would read the \x2d
// backslashes as escapes. Anything else, including any error, is false and
// the caller runs the existing show/stop proof.
func (s *Server) gvisorUnitNeverLoaded(ctx context.Context, host, unit string) bool {
	if !strings.HasPrefix(unit, UnitPrefixGVisor) || s.Systemctl == nil || s.CgroupRoot == "" || s.DropInDir == "" {
		return false
	}
	for _, path := range []string{
		filepath.Join(s.CgroupRoot, parentSlices, SliceName(host), unit),
		filepath.Join(s.DropInDir, unit+".d", gvisorDropInName),
	} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return s.gvisorUnloaded(ctx, UnitPrefixGVisor+"*.service", unit)
}

// gvisorProbeNeverLoaded is gvisorUnitNeverLoaded for the gVisor probe
// unit, which has no instance slice: its cgroup sits directly under the
// instances slice. Between probes it has no drop-in, and on a gVisor-mode
// box its installed template has an empty ExecStart, so naming it to
// systemctl only makes systemd load it and log "Refusing".
func (s *Server) gvisorProbeNeverLoaded(ctx context.Context) bool {
	if s.Systemctl == nil || s.CgroupRoot == "" || s.DropInDir == "" {
		return false
	}
	for _, path := range []string{
		filepath.Join(s.CgroupRoot, parentSlices, gvisorProbeUnit),
		filepath.Join(s.DropInDir, gvisorProbeUnit+".d", gvisorDropInName),
	} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return s.gvisorUnloaded(ctx, gvisorProbeUnit, gvisorProbeUnit)
}

// gvisorUnloaded lists the loaded units matching pattern (a fixed glob, never
// an escaped name) and reports whether unit is absent. Any error is false.
func (s *Server) gvisorUnloaded(ctx context.Context, pattern, unit string) bool {
	out, err := s.Systemctl(ctx, "list-units", "--all", "--plain", "--no-legend", "--no-pager", pattern)
	if err != nil {
		return false
	}
	return !unitListed(out, unit)
}

// unitListed reads list-units output loosely: any field equal to the name
// counts, so a marker column systemd may add can only turn the answer into
// "listed", which keeps the full proof.
func unitListed(out, unit string) bool {
	for _, line := range strings.Split(out, "\n") {
		for _, f := range strings.Fields(line) {
			if f == unit {
				return true
			}
		}
	}
	return false
}
