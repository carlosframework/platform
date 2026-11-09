package instancectl

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/provision"
)

var errSandboxDrain = errors.New("EXEC-SANDBOX-DRAIN")

func (s *Server) gvisorPrerequisites(ctx context.Context) error {
	if _, err := s.unitFamily(s.effectiveSandbox(), roleProbe, nil); err != nil {
		return err
	}
	if s.SandboxBaseline == nil {
		return errors.New("EXEC-SANDBOX-BASELINE")
	}
	if err := s.SandboxBaseline(); err != nil {
		return err
	}
	if s.SandboxRunsc == nil {
		return execsandbox.ErrRunsc
	}
	if err := s.SandboxRunsc(ctx); err != nil {
		s.mu.Lock()
		s.gvisorProbeIdentity = ""
		s.mu.Unlock()
		return err
	}
	return nil
}

func (s *Server) sandboxUnits(ctx context.Context) (map[string]bool, error) {
	return s.sandboxUnitsFor(ctx, "")
}
func (s *Server) sandboxUnitsFor(ctx context.Context, family execsandbox.Family) (map[string]bool, error) {
	if s.Systemctl == nil || s.CgroupRoot == "" {
		return nil, errSandboxDrain
	}
	units := map[string]bool{}
	patterns := []string{"carlos-instance*.service", "carlos-demo-build*.service"}
	if family == execsandbox.FamilyGVisor {
		patterns = []string{UnitPrefixGVisor + "*.service", gvisorProbeUnit, "carlos-demo-build-gvisor@*.service"}
	}
	wanted := func(unit string) bool { f, ok := sandboxUnitFamily(unit); return ok && (family == "" || f == family) }
	args := append([]string{"list-units", "--all", "--plain", "--no-legend", "--no-pager"}, patterns...)
	out, err := s.Systemctl(ctx, args...)
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) > 0 && wanted(f[0]) {
			units[f[0]] = false
		}
	}
	out, err = s.Systemctl(ctx, "list-jobs", "--no-legend", "--no-pager")
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 && wanted(f[1]) {
			units[f[1]] = true
		}
	}
	root := filepath.Join(s.CgroupRoot, "carlos.slice")
	err = walkSandboxCgroups(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && strings.HasSuffix(d.Name(), ".service") {
			if _, ok := units[d.Name()]; !ok && wanted(d.Name()) {
				units[d.Name()] = false
			}
			return filepath.SkipDir
		}
		return nil
	})
	return units, err
}

func sandboxUnitFamily(unit string) (execsandbox.Family, bool) {
	if unit == gvisorProbeUnit || strings.HasPrefix(unit, "carlos-demo-build-gvisor@") && strings.HasSuffix(unit, ".service") {
		return execsandbox.FamilyGVisor, true
	}
	if unit == probeUnit || unit == RootfsProbeUnit || strings.HasPrefix(unit, "carlos-demo-build@") && strings.HasSuffix(unit, ".service") {
		return execsandbox.FamilySystemd, true
	}
	role, _, ok := ParseUnitName(unit)
	if !ok {
		return "", false
	}
	if role == RoleGVisorRun {
		return execsandbox.FamilyGVisor, true
	}
	return execsandbox.FamilySystemd, true
}

func (s *Server) assertSandboxDrain(ctx context.Context) error {
	opposite := execsandbox.FamilyGVisor
	if s.effectiveSandbox() == execsandbox.EffectiveGVisor {
		opposite = execsandbox.FamilySystemd
	}
	units, err := s.sandboxUnitsFor(ctx, opposite)
	if err != nil {
		return fmt.Errorf("%w: %v", errSandboxDrain, err)
	}
	for unit, queued := range units {
		family, ok := sandboxUnitFamily(unit)
		if !ok || string(family) == string(s.effectiveSandbox()) {
			continue
		}
		if queued {
			return fmt.Errorf("%w: %s queued", errSandboxDrain, unit)
		}
		out, err := s.Systemctl(ctx, "show", "-p", runProofProperties, unit)
		if err != nil {
			return fmt.Errorf("%w: %v", errSandboxDrain, err)
		}
		m := parseShow(out)
		if !runInactive(m) {
			return fmt.Errorf("%w: %s", errSandboxDrain, unit)
		}
		for _, key := range strings.Split(runProofProperties, ",") {
			if _, ok := m[key]; !ok {
				return errSandboxDrain
			}
		}
		if group := m["ControlGroup"]; group != "" {
			_, esc, run := ParseUnitName(unit)
			expected := "/" + parentSlices + "/" + unit
			if run {
				expected = "/" + parentSlices + "/carlos-instances-" + esc + ".slice/" + unit
			}
			if strings.HasPrefix(unit, "carlos-demo-build") {
				expected = "/carlos.slice/carlos-demo-builds.slice/" + unit
			}
			if group != expected {
				return fmt.Errorf("%w: unexpected cgroup for %s", errSandboxDrain, unit)
			}
		}
		// Search derived cgroups too: an empty ControlGroup is not kernel proof.
		if err = s.sandboxUnitEmpty(unit); err != nil {
			return fmt.Errorf("%w: %v", errSandboxDrain, err)
		}
	}
	return nil
}

func (s *Server) sandboxUnitEmpty(unit string) error {
	root := filepath.Join(s.CgroupRoot, "carlos.slice")
	return walkSandboxCgroups(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && strings.HasSuffix(d.Name(), ".service") && d.Name() != unit {
			return filepath.SkipDir
		}
		if d.IsDir() && d.Name() == unit {
			if err := sandboxGroupEmpty(filepath.Join(path, "cgroup.events")); err != nil {
				return err
			}
			return filepath.SkipDir
		}
		return nil
	})
}
func sandboxGroupEmpty(path string) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	value := ""
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(line)
		if len(f) > 0 && f[0] == "populated" {
			if len(f) != 2 || value != "" {
				return execsandbox.ErrOverlap
			}
			value = f[1]
		}
	}
	if value != "0" {
		return execsandbox.ErrOverlap
	}
	return nil
}

func (s *Server) assertGVisorIdle(ctx context.Context, host string) error {
	for _, unit := range []string{UnitName(RoleRun, host), GVisorUnitName(host)} {
		if err := s.proveRunGone(ctx, host, unit); err != nil {
			return fmt.Errorf("%w: %v", execsandbox.ErrOverlap, err)
		}
	}
	units, err := s.sandboxUnits(ctx)
	if err != nil {
		return err
	}
	for unit, queued := range units {
		_, esc, ok := ParseUnitName(unit)
		if !ok || esc != Escape(provision.InstanceID(host)) {
			continue
		}
		if queued {
			return execsandbox.ErrOverlap
		}
		if err := s.proveRunGone(ctx, host, unit); err != nil {
			return fmt.Errorf("%w: %v", execsandbox.ErrOverlap, err)
		}
	}
	return sandboxGroupEmpty(filepath.Join(s.CgroupRoot, parentSlices, SliceName(host), "cgroup.events"))
}

// A readiness request may reap retained run files, but never a start's files.
// The same instance-ID fence is also used for rows removed from the registry.
func (s *Server) sweepGVisorBundles(ctx context.Context) error {
	if s.sandboxBundleRoot == "" {
		return nil
	}
	entries, err := os.ReadDir(s.sandboxBundleRoot)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			break
		}
		iid, ok := strings.CutPrefix(entry.Name(), "run-")
		if !ok {
			continue
		}
		if !execsandbox.ValidID(entry.Name()) || !validInstanceIDPart(iid) {
			return errSandboxDrain
		}
		unit := UnitPrefixGVisor + Escape(iid) + ".service"
		// An active same-family unit is expected. Prove it idle before fencing.
		if err := s.proveRunGone(ctx, iid, unit); err != nil {
			continue
		}
		s.legacyMu.Lock()
		busy := len(s.legacyStarts[iid]) != 0 || s.legacyStopping[iid] != 0
		s.legacyMu.Unlock()
		if busy {
			continue
		}
		release, err := s.fenceLegacyStarts(ctx, iid)
		if err == nil {
			err = s.stopRunFamiliesID(ctx, iid)
		}
		if err != nil {
			s.gvisorSweepBlocked.Store(iid, fmt.Errorf("%w: %s: %v", errSandboxDrain, iid, err))
			s.logf("instance-control: gVisor cleanup %s: %v", iid, err)
		}
		release()
	}
	return nil
}

func (s *Server) sweepOriginalRun(ctx context.Context, esc string) error {
	iid, ok := Unescape(esc)
	if !ok || !validInstanceIDPart(iid) {
		return execsandbox.ErrRole
	}
	release, err := s.fenceLegacyStarts(ctx, iid)
	defer release()
	if err != nil {
		return err
	}
	return s.stopRunFamiliesID(ctx, iid)
}

// Files are created before every gVisor start and removed only after the stop
// proof. The controller's final P2-1 ruling therefore excludes loaded but
// inactive units with no retained files from native Ready's drain trigger.
func (s *Server) sandboxFilesPresent() (bool, error) {
	for _, root := range []string{s.sandboxBundleRoot, s.sandboxRootfsRoot} {
		if root == "" {
			continue
		}
		entries, err := os.ReadDir(root)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("%w: %v", errSandboxDrain, err)
		}
		if len(entries) > 0 {
			return true, nil
		}
	}
	return false, nil
}

func walkSandboxCgroups(root string, visit fs.WalkDirFunc) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			return filepath.SkipDir
		}
		return visit(path, d, err)
	})
}
