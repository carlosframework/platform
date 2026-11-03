//go:build linux

package main

import (
	"encoding/binary"
	"os"
	"runtime"
	"strconv"

	"golang.org/x/sys/unix"
)

// Pin the inode before inspecting it: the service owns the sticky parent
// directory and can replace either the socket or the directory itself.
func openDevboxSocket(path string, uid int) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, refuseWith(devboxNotASocket(path))
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFSOCK {
		unix.Close(fd)
		return nil, refuseWith(devboxNotASocket(path))
	}
	if int(stat.Uid) != uid {
		unix.Close(fd)
		return nil, refuseWith(devboxSocketNotYours(path))
	}
	return os.NewFile(uintptr(fd), path), nil
}

func grantServiceACL(path string, serviceUID uint32) error {
	socket, err := openDevboxSocket(path, os.Geteuid())
	if err != nil {
		return err
	}
	defer socket.Close()
	return grantDevboxSocketACL(socket, serviceUID)
}

// O_PATH fds cannot use Fsetxattr. Procfs resolves this descriptor to the
// checked inode even if its original name has been removed or replaced.
// The ACL itself sets owner/mask/other mode bits; no separate chmod is needed.
func grantDevboxSocketACL(socket *os.File, serviceUID uint32) error {
	path := "/proc/self/fd/" + strconv.FormatUint(uint64(socket.Fd()), 10)
	err := unix.Setxattr(path, "system.posix_acl_access", devboxServiceACL(serviceUID), 0)
	runtime.KeepAlive(socket)
	return err
}

func devboxServiceACL(serviceUID uint32) []byte {
	const (
		aclUserObj  = 0x01
		aclUser     = 0x02
		aclGroupObj = 0x04
		aclMask     = 0x10
		aclOther    = 0x20
	)
	entries := [...]struct {
		tag, perm uint16
		id        uint32
	}{
		{aclUserObj, 6, 0xffffffff},
		{aclUser, 6, serviceUID},
		{aclGroupObj, 0, 0xffffffff},
		{aclMask, 6, 0xffffffff},
		{aclOther, 0, 0xffffffff},
	}
	data := make([]byte, 4+8*len(entries))
	binary.LittleEndian.PutUint32(data, 2)
	for i, entry := range entries {
		offset := 4 + 8*i
		binary.LittleEndian.PutUint16(data[offset:], entry.tag)
		binary.LittleEndian.PutUint16(data[offset+2:], entry.perm)
		binary.LittleEndian.PutUint32(data[offset+4:], entry.id)
	}
	return data
}
