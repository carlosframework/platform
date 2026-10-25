//go:build linux

package instancectl

import (
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// fileIdentityOf reads the identity of the opened file itself (fstat), so
// the digest cache keys a hash by the inode that was hashed, never by a
// path that may since name another file.
func fileIdentityOf(f *os.File) (fileIdentity, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return fileIdentity{}, &os.PathError{Op: "fstat", Path: f.Name(), Err: err}
	}
	sec, nsec := st.Mtim.Unix()
	return fileIdentity{dev: uint64(st.Dev), ino: uint64(st.Ino), size: st.Size, mtime: time.Unix(sec, nsec)}, nil
}
