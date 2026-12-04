//go:build linux

package edge

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// listenFDsStart is the first descriptor systemd passes (SD_LISTEN_FDS_START).
const listenFDsStart = 3

// activatedListeners reads the listeners systemd passed this process
// (sd_listen_fds_with_names): LISTEN_PID must be pid, LISTEN_FDS counts
// the descriptors from 3, and LISTEN_FDNAMES names them, colon-separated.
// For the edge these come from its unit's file-descriptor store (S4, hub
// HA spec §3.6): the listeners an earlier process of the unit stored.
//
// A LISTEN_PID for another process (or none) means nothing was passed to
// this one: no listeners and no error. A count that disagrees with the
// names, a repeated name, or a descriptor that is not a listening socket
// is an error, and no listener comes back with it. The caller unsets the
// three variables afterwards, so no child sees them.
//
// file is os.NewFile in production; each descriptor's *os.File is closed
// once net.FileListener has its own (close-on-exec) copy, so the inherited
// descriptor does not leak into a child process.
func activatedListeners(getenv func(string) string, pid int, file func(fd uintptr, name string) *os.File) (map[string]net.Listener, error) {
	out := map[string]net.Listener{}
	if p, err := strconv.Atoi(getenv("LISTEN_PID")); err != nil || p != pid {
		return out, nil
	}
	n, err := strconv.Atoi(getenv("LISTEN_FDS"))
	if err != nil || n < 0 {
		return out, fmt.Errorf("edge: systemd passed LISTEN_FDS=%q", getenv("LISTEN_FDS"))
	}
	names := strings.Split(getenv("LISTEN_FDNAMES"), ":")
	if getenv("LISTEN_FDNAMES") == "" || len(names) != n {
		return out, fmt.Errorf("edge: systemd passed %d descriptors named %q", n, getenv("LISTEN_FDNAMES"))
	}
	fail := func(err error) (map[string]net.Listener, error) {
		for _, ln := range out {
			ln.Close()
		}
		return map[string]net.Listener{}, err
	}
	for i, name := range names {
		if _, dup := out[name]; dup {
			return fail(fmt.Errorf("edge: systemd passed two descriptors named %q", name))
		}
		f := file(uintptr(listenFDsStart+i), name)
		if f == nil {
			return fail(fmt.Errorf("edge: systemd's descriptor %d (%s) is not open", listenFDsStart+i, name))
		}
		ln, err := net.FileListener(f)
		f.Close()
		if err != nil {
			return fail(fmt.Errorf("edge: systemd's descriptor %d (%s): %w", listenFDsStart+i, name, err))
		}
		out[name] = ln
	}
	return out, nil
}

// storeListener asks systemd to keep ln's socket in the unit's
// file-descriptor store under name (sd_pid_notify_with_fds with
// "FDSTORE=1\nFDNAME=<name>"): one datagram to the notify socket with the
// descriptor attached. systemd keeps its own copy, so the socket stays
// open, and keeps accepting connections into its queue, while the edge
// restarts; the next process gets it back through LISTEN_FDS. The process
// keeps serving from ln as before.
func storeListener(notifySocket, name string, ln net.Listener) error {
	sc, ok := ln.(syscall.Conn)
	if !ok {
		return fmt.Errorf("edge: %s listener %T has no descriptor to store", name, ln)
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return err
	}
	// One unconnected datagram socket and one sendmsg, as sd_notify does.
	// A leading "@" (an abstract socket) is SockaddrUnix's own convention.
	s, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(s)
	msg := []byte("FDSTORE=1\nFDNAME=" + name + "\n")
	var sendErr error
	if err := raw.Control(func(fd uintptr) {
		sendErr = syscall.Sendmsg(s, msg, syscall.UnixRights(int(fd)), &syscall.SockaddrUnix{Name: notifySocket}, 0)
	}); err != nil {
		return err
	}
	return sendErr
}
