//go:build !windows

package ops

import "syscall"

// freeBytes is what the filesystem of dir has free for an ordinary user.
func freeBytes(dir string) (uint64, error) {
	var fs syscall.Statfs_t
	err := syscall.Statfs(dir, &fs)
	return uint64(fs.Bavail) * uint64(fs.Bsize), err
}
