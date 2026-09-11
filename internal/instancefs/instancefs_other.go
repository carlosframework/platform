//go:build !linux

package instancefs

import (
	"errors"
	"os"
)

func OpenBeneath(dir, name string, flag int, perm os.FileMode) (*os.File, error) {
	if _, err := cleanRel(name); err != nil {
		return nil, err
	}
	return nil, errors.ErrUnsupported
}

func WriteAtomic(dir, name string, data []byte, perm os.FileMode) error {
	if _, err := cleanRel(name); err != nil {
		return err
	}
	return errors.ErrUnsupported
}

func MountOptionOf(mountpoint, opt string) (bool, error) { return false, errors.ErrUnsupported }

func MountNoSymfollow(mountpoint string) (bool, error) {
	return MountOptionOf(mountpoint, "nosymfollow")
}

func mountinfoLineHas(line, mountpoint, option string) bool { return false }
