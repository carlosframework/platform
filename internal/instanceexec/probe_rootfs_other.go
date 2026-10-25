//go:build !linux

package instanceexec

import "errors"

// productionRootfsProbeEnv has nothing to probe off Linux: every line
// that touches the namespace fails.
func productionRootfsProbeEnv() rootfsProbeEnv {
	unsupported := func(string) error { return errors.ErrUnsupported }
	e := productionProbeEnv()
	e.openPtmx = func() error { return errors.ErrUnsupported }
	return rootfsProbeEnv{
		probeEnv:       e,
		ownerUID:       func(string) (uint32, error) { return 0, errors.ErrUnsupported },
		mkfile:         unsupported,
		selfCgroupFile: "/proc/self/cgroup",
	}
}
