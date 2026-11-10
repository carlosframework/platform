//go:build linux || darwin

package grouproll

import (
	"errors"
	"os"
	"syscall"
)

// privateFile opens path without following a symlink and refuses anything
// but a regular 0600 file owned by owner with one link (script
// private_file, :826-833). A symlink is "unsafe_state"; any other open
// failure is "record".
func privateFile(path string, flags int, owner int) (*os.File, error) {
	fd, err := syscall.Open(path, flags|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, refuse("unsafe_state")
		}
		return nil, refuse("record")
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		syscall.Close(fd)
		return nil, refuse("record")
	}
	if uint32(st.Mode)&syscall.S_IFMT != syscall.S_IFREG || int(st.Uid) != owner ||
		uint32(st.Mode)&0o7777 != 0o600 || uint64(st.Nlink) != 1 {
		syscall.Close(fd)
		return nil, refuse("unsafe_state")
	}
	return os.NewFile(uintptr(fd), path), nil
}

// lstatOwner reads path's type, owner and mode without following it.
func lstatOwner(path string) (fileInfo, error) {
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		return fileInfo{}, err
	}
	mode := uint32(st.Mode)
	return fileInfo{
		dir:     mode&syscall.S_IFMT == syscall.S_IFDIR,
		symlink: mode&syscall.S_IFMT == syscall.S_IFLNK,
		uid:     int(st.Uid),
		perm:    mode & 0o7777,
	}, nil
}

// syncDirectory fsyncs a directory so a create, rename or unlink in it is
// durable (script sync_directory).
func syncDirectory(path string) error {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	return syscall.Fsync(fd)
}

// lockExclusive takes flock(LOCK_EX|LOCK_NB) on f; a held lock is "busy".
func lockExclusive(f *os.File) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case err == nil:
			return nil
		case errors.Is(err, syscall.EINTR):
			continue
		case errors.Is(err, syscall.EWOULDBLOCK):
			return refuse("busy")
		default:
			return refuse("record")
		}
	}
}
