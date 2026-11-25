//go:build linux

package instanceexec

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// ScopeNetlinkRoute narrows AF_NETLINK, which the rootfs units allow for
// getifaddrs (#1419), to NETLINK_ROUTE: socket(AF_NETLINK, any type, any
// other protocol) answers EAFNOSUPPORT, what a unit without AF_NETLINK
// answers. systemd's RestrictAddressFamilies= cannot name a protocol, and
// the others are leaks or attack surface even without capabilities
// (SOCK_DIAG lists every socket in the box's network namespace,
// KOBJECT_UEVENT streams device events, GENERIC reaches many kernel
// families). The filter is installed on every thread (TSYNC) and kept
// across fork and exec, so the tenant and everything it starts carry it.
// It adds to the unit's filters and loosens nothing.
func ScopeNetlinkRoute() error {
	var arch uint32
	switch runtime.GOARCH {
	case "amd64":
		arch = unix.AUDIT_ARCH_X86_64
	case "arm64":
		arch = unix.AUDIT_ARCH_AARCH64
	default:
		return errors.New("netlink scope: no seccomp architecture for " + runtime.GOARCH)
	}
	filter := netlinkRouteFilter(arch, unix.SYS_SOCKET, unix.SYS_SOCKETPAIR)
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	program := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	unsynced, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&program)))
	runtime.KeepAlive(filter)
	if errno != 0 {
		return errno
	}
	if unsynced != 0 {
		return errors.New("netlink scope: a thread could not take the filter")
	}
	return nil
}

// netlinkRouteFilter is ScopeNetlinkRoute's program for arch, whose
// socket(2) and socketpair(2) numbers are sysSocket and sysSocketpair.
// socketpair(AF_NETLINK, ...) is refused whatever the protocol: netlink
// never supports it, but the kernel creates (and for an unknown protocol
// tries to load) both protocol sockets before it says so.
// Arguments are read as their low 32 bits (offsets 16 and 32 on these
// little-endian architectures), as the kernel reads the int family and
// protocol.
func netlinkRouteFilter(arch, sysSocket, sysSocketpair uint32) []unix.SockFilter {
	ret := func(k uint32) unix.SockFilter { return unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: k} }
	allow := ret(unix.SECCOMP_RET_ALLOW)
	return []unix.SockFilter{
		/* 0 */ {Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 4},
		/* 1 */ {Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jt: 1, K: arch},
		// A nonnative call is refused, never killed: the unit's
		// SystemCallArchitectures=native refuses it already, and this
		// filter must not turn that answer into a kill.
		/* 2 */ ret(unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS)),
		/* 3 */ {Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 0},
		// x32 calls carry this bit under AUDIT_ARCH_X86_64; refuse them
		// rather than let a second socket number past the check below.
		/* 4 */ {Code: unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K, Jf: 1, K: 0x40000000},
		/* 5 */ ret(unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS)),
		/* 6 */ {Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jt: 3, K: sysSocket},
		/* 7 */ {Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jf: 7, K: sysSocketpair},
		// socketpair: any netlink pair is refused.
		/* 8 */ {Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 16},
		/* 9 */ {Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jt: 4, Jf: 5, K: unix.AF_NETLINK},
		// socket: a netlink socket only of NETLINK_ROUTE.
		/* 10 */ {Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 16},
		/* 11 */ {Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jf: 3, K: unix.AF_NETLINK},
		/* 12 */ {Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 32},
		/* 13 */ {Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jt: 1, K: unix.NETLINK_ROUTE},
		/* 14 */ ret(unix.SECCOMP_RET_ERRNO | uint32(unix.EAFNOSUPPORT)),
		/* 15 */ allow,
	}
}

// netlinkAddrDump makes glibc getifaddrs's two requests over
// NETLINK_ROUTE: an RTM_GETLINK dump, then an RTM_GETADDR dump (glibc
// getifaddrs_internal). Only the rootfs probe calls it.
func netlinkAddrDump() error {
	if _, err := syscall.NetlinkRIB(syscall.RTM_GETLINK, syscall.AF_UNSPEC); err != nil {
		return fmt.Errorf("RTM_GETLINK dump: %w", err)
	}
	if _, err := syscall.NetlinkRIB(syscall.RTM_GETADDR, syscall.AF_UNSPEC); err != nil {
		return fmt.Errorf("RTM_GETADDR dump: %w", err)
	}
	return nil
}

// netlinkSocketOpen opens and closes one netlink socket of proto. Only
// the rootfs probe calls it.
func netlinkSocketOpen(proto int) error {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, proto)
	if err != nil {
		return err
	}
	return unix.Close(fd)
}

// netlinkDeleteRefused asks the kernel to delete 127.0.0.2 from interface
// index 0 and answers the kernel's error. No device ever has index 0 (the
// kernel allocates positive indexes), so the request cannot change the
// box even when the capability it tests for is present (Astra R2 P1):
// rtnetlink checks CAP_NET_ADMIN first, so a process without it gets
// EPERM, and one with it gets ENODEV from inet_rtm_deladdr's device
// lookup. Only the rootfs probe calls it (netlink-readonly).
// deleteTargetIndex is the interface netlinkDeleteRefused names: 0, which
// no device has. TestNetlinkDeleteCannotChangeTheBox pins it.
const deleteTargetIndex = 0

func netlinkDeleteRefused() error {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{Sec: 2}); err != nil {
		return err
	}
	// nlmsghdr (16) + ifaddrmsg (8) + IFA_LOCAL rtattr (4 + 4).
	const total = unix.SizeofNlMsghdr + unix.SizeofIfAddrmsg + 8
	msg := make([]byte, total)
	nlh := (*unix.NlMsghdr)(unsafe.Pointer(&msg[0]))
	nlh.Len = total
	nlh.Type = unix.RTM_DELADDR
	nlh.Flags = unix.NLM_F_REQUEST | unix.NLM_F_ACK
	nlh.Seq = 1
	ifa := (*unix.IfAddrmsg)(unsafe.Pointer(&msg[unix.SizeofNlMsghdr]))
	ifa.Family = unix.AF_INET
	ifa.Prefixlen = 32
	ifa.Index = deleteTargetIndex
	attr := msg[unix.SizeofNlMsghdr+unix.SizeofIfAddrmsg:]
	*(*uint16)(unsafe.Pointer(&attr[0])) = 8
	*(*uint16)(unsafe.Pointer(&attr[2])) = unix.IFA_LOCAL
	copy(attr[4:], []byte{127, 0, 0, 2})
	if err := unix.Sendto(fd, msg, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return err
	}
	buf := make([]byte, 4096)
	n, _, err := unix.Recvfrom(fd, buf, 0)
	if err != nil {
		return err
	}
	msgs, err := syscall.ParseNetlinkMessage(buf[:n])
	if err != nil {
		return err
	}
	for _, m := range msgs {
		if m.Header.Type == unix.NLMSG_ERROR && len(m.Data) >= 4 {
			if code := *(*int32)(unsafe.Pointer(&m.Data[0])); code != 0 {
				return syscall.Errno(-code)
			}
			return nil
		}
	}
	return errors.New("netlink: no acknowledgement")
}
