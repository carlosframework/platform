//go:build linux

package host

import (
	"os"

	"github.com/carlosframework/platform/internal/execsandbox"
	"golang.org/x/sys/unix"
)

// EnvironmentFile authority does not depend on file ownership, permissions or
// link count. Keep no-follow at every component; the caller bounds the read.
func openSandboxHostEnvironment(path string) (*os.File, error) {
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil, execsandbox.ErrConfig
	}
	return f, nil
}
