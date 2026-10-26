//go:build !linux

package instancectl

import "errors"

// populatedHostSlices reads cgroupfs, which only linux has; the control
// service runs on linux alone.
func populatedHostSlices(string) ([]string, error) {
	return nil, errors.New("per-host slices are a linux cgroup feature")
}

// sliceRunningServices reads cgroupfs, which only linux has.
func sliceRunningServices(string, string) (bool, []string, error) {
	return false, nil, errors.New("per-host slices are a linux cgroup feature")
}
