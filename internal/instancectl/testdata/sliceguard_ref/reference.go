// Package sliceguardref is TestSliceGuardCreditsAWrapperOnlyWhenCalled's
// fixture: a host-stopped proof that once listed every slice of the copy
// through HostSlices, then lost the call and kept the name. It reads the
// copy's slice alone again. It is never built; the guard must not credit
// the reference as a wrapper call.
package sliceguardref

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/instancectl"
)

// listSlices is what the proof used to call.
var listSlices = instancectl.HostSlices

// hostStoppedByReference names HostSlices and never calls it.
func hostStoppedByReference(cgroupRoot, host string) (bool, error) {
	_ = instancectl.HostSlices
	_ = listSlices
	return sliceEmpty(filepath.Join(cgroupRoot, instancectl.SliceControlGroup(host)))
}

// hostStoppedByCall is the proof as it should be: every slice listed.
func hostStoppedByCall(cgroupRoot, host string) (bool, error) {
	all, err := instancectl.HostSlices(cgroupRoot, host)
	if err != nil {
		return false, err
	}
	for _, slice := range all {
		empty, err := sliceEmpty(filepath.Join(cgroupRoot, filepath.Dir(instancectl.SliceControlGroup(host)), slice))
		if err != nil || !empty {
			return false, err
		}
	}
	return true, nil
}

func sliceEmpty(dir string) (bool, error) {
	b, err := os.ReadFile(filepath.Join(dir, "cgroup.events"))
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return strings.Contains(string(b), "populated 0"), nil
}
