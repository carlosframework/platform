//go:build !linux

package host

// cgroupID has no cgroup to name off Linux: nested instances are a Linux
// layout, and nothing read here is ever vouched.
func cgroupID(string) (uint64, bool) { return 0, false }
