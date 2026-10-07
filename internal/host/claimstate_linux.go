//go:build linux

package host

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strconv"

	"github.com/carlosframework/platform/internal/hostwrite"
	"golang.org/x/sys/unix"
)

func claimStateOwner() (int, int, error) {
	u, err := user.Lookup(serviceUser)
	if err != nil {
		return 0, 0, err
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil || uid <= 0 {
		return 0, 0, hostwrite.ErrUnavailable
	}
	gid, err := strconv.Atoi(u.Gid)
	return uid, gid, err
}
func claimPrivatePathOwner(path string, uid, gid int, directory bool) error {
	flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW
	if directory {
		flags |= unix.O_DIRECTORY
	}
	fd, err := unix.Open(path, flags, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var stat unix.Stat_t
	if err = unix.Fstat(fd, &stat); err != nil {
		return err
	}
	kind := uint32(unix.S_IFREG)
	mode := uint32(0600)
	if directory {
		kind = unix.S_IFDIR
		mode = 0700
	}
	if stat.Mode&unix.S_IFMT != kind {
		return hostwrite.ErrUnavailable
	}
	if os.Geteuid() == 0 {
		if err = unix.Fchown(fd, uid, gid); err != nil {
			return err
		}
		if err = unix.Fchmod(fd, mode); err != nil {
			return err
		}
	} else {
		if int(stat.Uid) != uid {
			return hostwrite.ErrUnavailable
		}
		if err = unix.Fchmod(fd, mode); err != nil {
			return err
		}
	}
	return nil
}
func prepareClaimStateDirectory(path string) error {
	uid, gid, err := claimStateOwner()
	if err != nil {
		return err
	}
	if err = os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err = claimPrivatePathOwner(path, uid, gid, true); err != nil {
		return err
	}
	retired := filepath.Join(path, "retire")
	if err = os.Mkdir(retired, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return claimPrivatePathOwner(retired, uid, gid, true)
}
func claimStateDatabaseOwner(path string) error {
	uid, gid, err := claimStateOwner()
	if err != nil {
		return err
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		err = claimPrivatePathOwner(path+suffix, uid, gid, false)
		if suffix != "" && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func prepareClaimStateDatabase(path string) error {
	uid, gid, err := claimStateOwner()
	if err != nil {
		return err
	}
	return prepareClaimDatabaseOwner(path, uid, gid)
}
func prepareClaimDatabaseOwner(path string, uid, gid int) error {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		name := path + suffix
		fd, err := unix.Open(name, unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
		created := false
		if errors.Is(err, unix.ENOENT) {
			if suffix != "" {
				continue
			}
			fd, err = unix.Open(name, unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_CREAT|unix.O_EXCL, 0600)
			created = err == nil
		}
		if err != nil {
			return err
		}
		err = func() error {
			defer unix.Close(fd)
			var stat unix.Stat_t
			if err := unix.Fstat(fd, &stat); err != nil {
				return err
			}
			if stat.Mode&unix.S_IFMT != unix.S_IFREG || (!created && int(stat.Uid) != uid) {
				return hostwrite.ErrUnavailable
			}
			if created && os.Geteuid() == 0 {
				if err := unix.Fchown(fd, uid, gid); err != nil {
					return err
				}
			}
			return unix.Fchmod(fd, 0600)
		}()
		if err != nil {
			return err
		}
	}
	return nil
}
