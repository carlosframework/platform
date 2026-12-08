// Package sliceguard is TestSliceGuardCatchesANewCopyOnlyProof's fixture:
// a host-stopped proof written the way every proof was before a capped
// worker had its own slice. It reads the copy's slice alone, so a worker
// still running in its sibling slice is invisible to it. It is never
// built; the guard must report it.
package sliceguard

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/instancectl"
)

// hostStopped reports whether nothing of host runs, by its copy's slice.
func hostStopped(cgroupRoot, host string) (bool, error) {
	b, err := os.ReadFile(filepath.Join(cgroupRoot, instancectl.SliceControlGroup(host), "cgroup.events"))
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return strings.Contains(string(b), "populated 0"), nil
}
