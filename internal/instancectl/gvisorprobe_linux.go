//go:build linux

package instancectl

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/execsandbox"
)

func (s *Server) assertGVisorProbeProcesses(ctx context.Context) error {
	out, err := s.Systemctl(ctx, "show", gvisorProbeUnit, "-p", "MainPID,ControlPID,ControlGroup,ActiveState")
	if err != nil {
		return err
	}
	m := parseShow(out)
	main, err := strconv.Atoi(m["MainPID"])
	group := "/" + parentSlices + "/" + gvisorProbeUnit
	if err != nil || main <= 0 || m["ActiveState"] != "active" || m["ControlGroup"] != group {
		return errGVisorProbe
	}
	pin, err := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
	if err != nil {
		return err
	}
	return gvisorProbeProcesses(s.gvisorProbeOperations().procRoot, s.CgroupRoot, group, main, pin)
}
func gvisorProbeProcesses(procRoot, cgroupRoot, group string, main int, pin execsandbox.RunscPin) error {
	allowed := map[string]bool{}
	for _, member := range pin.Files {
		allowed[filepath.Join(execsandbox.RunscDir(pin), member.Path)] = true
	}
	pids := map[int]bool{}
	err := filepath.WalkDir(filepath.Join(cgroupRoot, group), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		raw, err := os.ReadFile(filepath.Join(path, "cgroup.procs"))
		if err != nil {
			return err
		}
		for _, word := range strings.Fields(string(raw)) {
			pid, err := strconv.Atoi(word)
			if err != nil || pid <= 0 {
				return errGVisorProbe
			}
			pids[pid] = true
		}
		return nil
	})
	if err != nil || !pids[main] {
		return errGVisorProbe
	}
	gofer, sentry := false, false
	for pid := range pids {
		base := filepath.Join(procRoot, strconv.Itoa(pid))
		exe, err := os.Readlink(filepath.Join(base, "exe"))
		if err != nil || !allowed[exe] {
			return fmt.Errorf("%w: pid %d executable", errGVisorProbe, pid)
		}
		raw, err := os.ReadFile(filepath.Join(base, "cgroup"))
		if err != nil {
			return err
		}
		membership := strings.TrimSpace(string(raw))
		if membership != "0::"+group && !strings.HasPrefix(membership, "0::"+group+"/") {
			return fmt.Errorf("%w: pid %d membership", errGVisorProbe, pid)
		}
		args, err := os.ReadFile(filepath.Join(base, "cmdline"))
		if err != nil {
			return err
		}
		if exe == execsandbox.RunscPath(pin) {
			for _, arg := range strings.Split(string(args), "\x00") {
				if arg == "gofer" {
					gofer = true
				}
			}
		}
		if exe == filepath.Join(execsandbox.RunscDir(pin), "gvisor-bin/gvisor_sentry") {
			sentry = true
		}
		// Linux exposes children per thread. Any live descendant outside the unit
		// defeats the unit's termination proof, even if it is not in cgroup.procs.
		tasks, err := os.ReadDir(filepath.Join(base, "task"))
		if err != nil {
			return err
		}
		for _, task := range tasks {
			children, err := os.ReadFile(filepath.Join(base, "task", task.Name(), "children"))
			if err != nil {
				return err
			}
			for _, word := range strings.Fields(string(children)) {
				child, e := strconv.Atoi(word)
				if e != nil || !pids[child] {
					return fmt.Errorf("%w: child outside unit", errGVisorProbe)
				}
			}
		}
	}
	if !gofer || !sentry {
		return fmt.Errorf("%w: runtime processes missing", errGVisorProbe)
	}
	return nil
}
