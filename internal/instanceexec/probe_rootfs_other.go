//go:build !linux

package instanceexec

import "errors"

// openPtmx off Linux keeps the package building: the probe only runs
// inside a systemd namespace on Linux.
func openPtmx() error { return errors.ErrUnsupported }

// productionRootfsProbeEnv has nothing to probe off Linux: every line
// that touches the namespace fails.
func productionRootfsProbeEnv() rootfsProbeEnv {
	unsupported := func(string) error { return errors.ErrUnsupported }
	e := productionProbeEnv()
	return rootfsProbeEnv{
		probeEnv:       e,
		ownerUID:       func(string) (uint32, error) { return 0, errors.ErrUnsupported },
		mkfile:         unsupported,
		selfCgroupFile: "/proc/self/cgroup",
		scopeNetlink:   ScopeNetlinkRoute,
		netlinkDump:    func() error { return errors.ErrUnsupported },
		netlinkOpen:    func(int) error { return errors.ErrUnsupported },
		netlinkWrite:   func() error { return errors.ErrUnsupported },
	}
}
