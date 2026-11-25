//go:build linux

package instanceexec

import (
	"errors"
	"os"
	"syscall"

	"github.com/carlosframework/platform/internal/instancectl"
)

// productionRootfsProbeEnv is the rootfs probe's view of its namespace:
// the binary probe's paths, which an image root binds or mounts at the
// same places, its own cgroup read from inside the cgroup namespace, and
// the image root's own.
func productionRootfsProbeEnv() rootfsProbeEnv {
	e := productionProbeEnv()
	e.selfCgroup = func() (string, error) { return rootfsOwnCgroup("/proc/self/cgroup", cgroupMountpoint) }
	return rootfsProbeEnv{
		probeEnv:       e,
		mountinfo:      "/proc/self/mountinfo",
		rootMarker:     instancectl.RootfsProbeMarker,
		launchPath:     instancectl.RootfsLaunchPath,
		tmpRoot:        "/tmp",
		selfCgroupFile: "/proc/self/cgroup",
		cgroupRoot:     cgroupMountpoint,
		ownerUID:       lstatUID,
		mkfile:         createThenRemove,
		scopeNetlink:   ScopeNetlinkRoute,
		netlinkDump:    netlinkAddrDump,
		netlinkOpen:    netlinkSocketOpen,
		netlinkWrite:   netlinkDeleteRefused,
	}
}

// openPtmx opens /dev/ptmx as a terminal client would and closes it at
// once.
func openPtmx() error {
	f, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return err
	}
	return f.Close()
}

// lstatUID is path's owner, the path itself and not what it links to.
func lstatUID(path string) (uint32, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, errors.New(path + " has no owner to read")
	}
	return st.Uid, nil
}

// createThenRemove creates path exclusively (O_EXCL never follows a
// planted link) and removes it again. The error is the create's.
func createThenRemove(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	f.Close()
	return os.Remove(path)
}
