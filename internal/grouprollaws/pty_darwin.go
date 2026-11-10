//go:build darwin

package grouprollaws

import (
	"bytes"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	ioctlGetTermios      = unix.TIOCGETA
	ioctlSetTermiosFlush = unix.TIOCSETAF // tcsetattr(TCSAFLUSH)
)

// openPTY opens a pseudo-terminal pair with posix_openpt semantics:
// /dev/ptmx, then grantpt (TIOCPTYGRANT), unlockpt (TIOCPTYUNLK) and
// ptsname (TIOCPTYGNAME), and the slave set raw as Python's tty.setraw
// does.
func openPTY() (*pty, error) {
	master, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	p := &pty{master: master, slave: -1}
	if err := unix.IoctlSetInt(master, unix.TIOCPTYGRANT, 0); err != nil {
		p.close()
		return nil, err
	}
	if err := unix.IoctlSetInt(master, unix.TIOCPTYUNLK, 0); err != nil {
		p.close()
		return nil, err
	}
	var name [128]byte
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(master), uintptr(unix.TIOCPTYGNAME),
		uintptr(unsafe.Pointer(&name[0]))); errno != 0 {
		p.close()
		return nil, errno
	}
	n := bytes.IndexByte(name[:], 0)
	if n < 0 {
		n = len(name)
	}
	path := string(name[:n])
	if p.slave, err = unix.Open(path, unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0); err != nil {
		p.slave = -1
		p.close()
		return nil, err
	}
	if err := setRaw(p.slave); err != nil {
		p.close()
		return nil, err
	}
	return p, nil
}

// watchExit closes the returned channel once pid has exited, without
// reaping it: a kqueue EVFILT_PROC/NOTE_EXIT event leaves the zombie, and
// with it the pid and process group id, to the caller's cmd.Wait.
func watchExit(pid int) (<-chan struct{}, error) {
	kq, err := unix.Kqueue()
	if err != nil {
		return nil, err
	}
	var ev unix.Kevent_t
	unix.SetKevent(&ev, pid, unix.EVFILT_PROC, unix.EV_ADD|unix.EV_ONESHOT)
	ev.Fflags = unix.NOTE_EXIT
	ch := make(chan struct{})
	if _, err := unix.Kevent(kq, []unix.Kevent_t{ev}, nil, nil); err != nil {
		_ = unix.Close(kq)
		if err == unix.ESRCH {
			// Already exited (and still unreaped: only the caller reaps).
			close(ch)
			return ch, nil
		}
		return nil, err
	}
	go func() {
		defer close(ch)
		defer unix.Close(kq)
		events := make([]unix.Kevent_t, 1)
		for {
			n, err := unix.Kevent(kq, nil, events, nil)
			if err == unix.EINTR {
				continue
			}
			if err != nil || n > 0 {
				return
			}
		}
	}()
	return ch, nil
}
