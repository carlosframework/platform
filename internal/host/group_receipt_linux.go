//go:build linux

package host

import (
	"crypto/rand"
	"encoding/json"
	"golang.org/x/sys/unix"
	"io"
	"os"
)

func openGroupReceiptDir(path string) (int, error) {
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS})
	if err != nil {
		return -1, err
	}
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&0777 != 0700 || int(st.Uid) != os.Geteuid() {
		unix.Close(fd)
		return -1, errGroupLaunch
	}
	return fd, nil
}
func groupReceiptLeaf(dir int, name string, flags int) (*os.File, error) {
	fd, err := unix.Openat(dir, name, flags|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&0777 != 0600 || int(st.Uid) != os.Geteuid() || st.Nlink != 1 || st.Size > 65536 {
		f.Close()
		return nil, errGroupLaunch
	}
	return f, nil
}
func withGroupReceiptLock(path string, run func() error) error {
	dir, err := openGroupReceiptDir(path)
	if err != nil {
		return err
	}
	defer unix.Close(dir)
	f, err := groupReceiptLeaf(dir, "lock", unix.O_RDWR|unix.O_CREAT)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return err
	}
	defer unix.Flock(int(f.Fd()), unix.LOCK_UN)
	return run()
}
func readGroupReceiptFile(path, name string, out any) error {
	dir, err := openGroupReceiptDir(path)
	if err != nil {
		return err
	}
	defer unix.Close(dir)
	f, err := groupReceiptLeaf(dir, name, unix.O_RDONLY)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil {
		return err
	}
	return decodeGroupReceipt(b, out)
}
func writeGroupReceiptFile(path, name string, value any) error {
	dir, err := openGroupReceiptDir(path)
	if err != nil {
		return err
	}
	defer unix.Close(dir)
	// Refuse unsafe existing leaves even though rename itself follows no link.
	f, err := groupReceiptLeaf(dir, name, unix.O_RDONLY)
	if err == nil {
		f.Close()
	} else if !os.IsNotExist(err) {
		return err
	}
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	tmp := ".receipt-" + rand.Text()
	f, err = groupReceiptLeaf(dir, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL)
	if err != nil {
		return err
	}
	defer unix.Unlinkat(dir, tmp, 0)
	if _, err = f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = unix.Renameat(dir, tmp, dir, name); err != nil {
		return err
	}
	return unix.Fsync(dir)
}
