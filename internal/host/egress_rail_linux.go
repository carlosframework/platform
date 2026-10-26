//go:build linux

package host

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/cgroup"
)

// agentSubtreeOthers reads the agent's delegated cgroup subtree (its
// unit's ControlGroup under cgroupRoot) and reports, as a reason, the
// first thing that runs there outside the agent's own leaf
// (cgroup.SuperviseLeaf): a populated child cgroup (a flat exec child or a
// sidecar member, in its carlos-exec@ cgroup), a populated cgroup under the
// leaf, or a process in the subtree's root itself (an agent that never
// moved to its leaf, so its children cannot be told from it). Not counted:
// the leaf's own processes (the agent and the helpers it runs there),
// cgroup.PlacementCheckName (the agent's own placement probe, at most 4 s
// at arm time) and systemd's ".control" (the unit file's own control
// processes, ExecReload). A subtree that is gone has nothing running.
func agentSubtreeOthers(cgroupRoot, controlGroup string) (string, error) {
	rel := strings.TrimPrefix(controlGroup, "/")
	if rel == "" || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%s's ControlGroup is %q", agentUnit, controlGroup)
	}
	root := filepath.Join(cgroupRoot, rel)
	procs, err := os.ReadFile(filepath.Join(root, "cgroup.procs"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil // the unit stopped between systemd's answer and this read
	}
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(string(procs)) != "" {
		return fmt.Sprintf("processes run in the agent's cgroup %s outside its own leaf (%s)", controlGroup, cgroup.SuperviseLeaf), nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	for _, ent := range entries {
		name := ent.Name()
		if !ent.IsDir() || name == cgroup.PlacementCheckName || name == ".control" {
			continue
		}
		if name == cgroup.SuperviseLeaf {
			kids, err := os.ReadDir(filepath.Join(root, name))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return "", err
			}
			for _, kid := range kids {
				if !kid.IsDir() {
					continue
				}
				populated, err := cgroupPopulated(filepath.Join(root, name, kid.Name()))
				if err != nil {
					return "", err
				}
				if populated {
					return fmt.Sprintf("%s/%s runs under the agent's own leaf in its cgroup %s", name, kid.Name(), controlGroup), nil
				}
			}
			continue
		}
		populated, err := cgroupPopulated(filepath.Join(root, name))
		if err != nil {
			return "", err
		}
		if populated {
			return fmt.Sprintf("%s runs in the agent's cgroup %s, outside its own leaf", name, controlGroup), nil
		}
	}
	return "", nil
}

// cgroupPopulated reads a cgroup's cgroup.events ("populated 1": something
// runs in it or below it). One that went between the list and the read
// holds nothing.
func cgroupPopulated(dir string) (bool, error) {
	b, err := os.ReadFile(filepath.Join(dir, "cgroup.events"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return slices.Contains(strings.Split(string(b), "\n"), "populated 1"), nil
}
