//go:build linux

package host

import (
	"os"
	"os/exec"
	"strconv"

	"golang.org/x/sys/unix"
)

var registryExecutable, registryExecutableError = os.Open("/proc/self/exe")

func registryChildExec(path string, uid, gid int) (*exec.Cmd, error) {
	if registryExecutableError != nil {
		return nil, registryExecutableError
	}
	cmd := exec.Command("/proc/self/fd/3", registryChildCommand, path, strconv.Itoa(uid), strconv.Itoa(gid))
	cmd.ExtraFiles = []*os.File{registryExecutable}
	return cmd, nil
}

func registryChildCloseExec() error {
	return unix.CloseRange(3, ^uint(0), unix.CLOSE_RANGE_CLOEXEC)
}

func closeRegistryExecutable() {
	// fd 3 is the parent's pinned executable, passed only for exec.
	unix.Close(3)
	if registryExecutable != nil {
		registryExecutable.Close()
	}
}
