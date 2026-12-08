//go:build !linux

package cgroup

// hostProcs has no cgroup v2 to read off Linux: every answer is unknown,
// which a report records as not stopped.
func hostProcs(string, string, string) (int, error) { return 0, ErrUnknown }

// sliceProcs is unknown off Linux, as hostProcs is.
func sliceProcs(string) (int, error) { return 0, ErrUnknown }
