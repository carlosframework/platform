//go:build unix

package schedule

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// openEnvNoFollow opens an instance env file for reading and refuses, in the
// open itself, what a tenant could have planted at the name: a symlink, by
// O_NOFOLLOW; a FIFO or a device, by opening O_NONBLOCK (so the open never
// waits for a writer) and accepting only a regular file from fstat. The
// activator's openOwnEnvNoFollow, read-only.
func openEnvNoFollow(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if errors.Is(err, unix.ELOOP) {
		return nil, errEnvSymlink
	}
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !st.Mode().IsRegular() {
		f.Close()
		return nil, errEnvNotRegular
	}
	if err := syscall.SetNonblock(int(f.Fd()), false); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
