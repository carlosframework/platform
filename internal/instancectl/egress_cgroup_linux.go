//go:build linux

package instancectl

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// populatedHostSlices lists the per-host slices under
// carlos.slice/carlos-instances.slice whose cgroup.events says
// "populated 1": the slices something runs in now. It reads cgroupfs
// only. A slice whose events file is gone (it emptied between the list
// and the read) is skipped; any other read error fails the whole list,
// so a sweep never mistakes an unreadable tree for an empty one.
func populatedHostSlices(cgroupRoot string) ([]string, error) {
	parent := filepath.Join(cgroupRoot, parentSlices)
	entries, err := os.ReadDir(parent)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, ent := range entries {
		name := ent.Name()
		if !ent.IsDir() || !strings.HasPrefix(name, hostSlicePrefix) || !strings.HasSuffix(name, ".slice") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(parent, name, "cgroup.events"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if slices.Contains(strings.Split(string(b), "\n"), "populated 1") {
			out = append(out, name)
		}
	}
	return out, nil
}

// sliceRunningServices is what runs in one host slice now, as the kernel
// sees it: whether the slice's cgroup.events says "populated 1", and the
// services among its child cgroups whose own cgroup.events says so. A unit
// in a slice is a child cgroup named for it (systemd prefixes "_" to a
// name that would clash with a cgroupfs file, so one leading "_" is
// dropped); systemd's own dependency lists do not carry slice membership.
// A slice with no cgroup is not populated. The root itself must exist, so
// a wrong root is an error, never "nothing runs".
func sliceRunningServices(cgroupRoot, slice string) (populated bool, units []string, err error) {
	if _, err := os.Stat(cgroupRoot); err != nil {
		return false, nil, err
	}
	dir := filepath.Join(cgroupRoot, parentSlices, slice)
	b, err := os.ReadFile(filepath.Join(dir, "cgroup.events"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	if !slices.Contains(strings.Split(string(b), "\n"), "populated 1") {
		return false, nil, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return true, nil, err
	}
	for _, ent := range entries {
		name := ent.Name()
		if !ent.IsDir() || !strings.HasSuffix(name, ".service") {
			continue
		}
		ev, err := os.ReadFile(filepath.Join(dir, name, "cgroup.events"))
		if errors.Is(err, os.ErrNotExist) {
			continue // it emptied and went between the list and the read
		}
		if err != nil {
			return true, nil, fmt.Errorf("%s: %w", name, err)
		}
		if slices.Contains(strings.Split(string(ev), "\n"), "populated 1") {
			units = append(units, strings.TrimPrefix(name, "_"))
		}
	}
	return true, units, nil
}
