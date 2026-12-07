//go:build linux

package managedboot

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// maxIdentityBytes bounds IdentityPath; the real file is under 200 bytes.
const maxIdentityBytes = 4096

// maxKeyStatusBytes bounds KeyStatusPath; the real file is under 50 bytes.
const maxKeyStatusBytes = 1024

// loadIdentity is LoadIdentity with the expected owner uid as a parameter,
// so an unprivileged test can own its fake root.
func loadIdentity(root string, owner int) (Identity, bool, error) {
	b, present, err := readRootOwned(root, IdentityPath, owner, maxIdentityBytes)
	if !present || err != nil {
		if errors.Is(err, errNotRootOwned) {
			err = errIdentity
		}
		return Identity{}, present, err
	}
	id, err := ParseIdentity(b)
	return id, true, err
}

// loadKeyStatus is LoadKeyStatus with the expected owner uid as a parameter.
func loadKeyStatus(root string, owner int) (string, bool, error) {
	b, present, err := readRootOwned(root, KeyStatusPath, owner, maxKeyStatusBytes)
	if !present || err != nil {
		return "", present, err
	}
	code, err := ParseKeyStatus(b)
	return code, true, err
}

var errNotRootOwned = errors.New("managedboot: not owned by root alone")

// readRootOwned reads root+abs, opening every component from root down
// without following a symlink; each must be owned by owner and not writable
// by group or other, and the file regular, singly linked and at most limit
// bytes. present is false with no error only when a component is absent.
func readRootOwned(root, abs string, owner int, limit int64) ([]byte, bool, error) {
	return readRootOwnedMode(root, abs, owner, limit, 0)
}

// readDropIn is a unit's admission drop-in under root, read as
// readRootOwned reads and with mode exactly 0644 (managed fleets 2c-lite
// Task 1, the coverage check root makes before it commits a hold).
func readDropIn(root, unit string, owner int) ([]byte, bool, error) {
	return readRootOwnedMode(root, "/etc/systemd/system/"+unit+".d/"+AdmissionDropInName, owner, 4096, 0o644)
}

// readRootOwnedMode is readRootOwned that also requires the file's mode
// to be exactly mode, unless mode is 0.
func readRootOwnedMode(root, abs string, owner int, limit int64, mode uint32) ([]byte, bool, error) {
	if root == "" {
		root = "/"
	}
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, true, err
	}
	parts := strings.Split(strings.TrimPrefix(filepath.Clean(abs), "/"), "/")
	for n, part := range parts {
		last := n == len(parts)-1
		flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW
		if last {
			flags |= unix.O_NONBLOCK
		} else {
			flags |= unix.O_DIRECTORY
		}
		next, err := unix.Openat(fd, part, flags, 0)
		unix.Close(fd)
		if errors.Is(err, unix.ENOENT) {
			// No /etc/carlos or no such file.
			return nil, false, nil
		}
		if err != nil {
			return nil, true, err
		}
		fd = next
		var st unix.Stat_t
		if err = unix.Fstat(fd, &st); err != nil {
			unix.Close(fd)
			return nil, true, err
		}
		if int(st.Uid) != owner || st.Mode&0o022 != 0 || (last && (st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || (mode != 0 && st.Mode&0o7777 != mode))) {
			unix.Close(fd)
			return nil, true, errNotRootOwned
		}
	}
	f := os.NewFile(uintptr(fd), abs)
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, true, err
	}
	if int64(len(b)) > limit {
		return nil, true, errNotRootOwned
	}
	return b, true, nil
}
