//go:build linux

package grouprollaws

import (
	"strconv"

	"golang.org/x/sys/unix"
)

const (
	ioctlGetTermios      = unix.TCGETS
	ioctlSetTermiosFlush = unix.TCSETSF // tcsetattr(TCSAFLUSH)
)

// openPTY opens a pseudo-terminal pair: /dev/ptmx, unlocked with
// TIOCSPTLCK (grantpt is a no-op on devpts), the slave named by TIOCGPTN,
// and the slave set raw as Python's tty.setraw does.
func openPTY() (*pty, error) {
	master, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	p := &pty{master: master, slave: -1}
	if err := unix.IoctlSetPointerInt(master, unix.TIOCSPTLCK, 0); err != nil {
		p.close()
		return nil, err
	}
	n, err := unix.IoctlGetInt(master, unix.TIOCGPTN)
	if err != nil {
		p.close()
		return nil, err
	}
	if p.slave, err = unix.Open("/dev/pts/"+strconv.Itoa(n), unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0); err != nil {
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
// reaping it: waitid(P_PID, WEXITED|WNOWAIT) leaves the zombie, and with it
// the pid and process group id, to the caller's cmd.Wait.
func watchExit(pid int) (<-chan struct{}, error) {
	ch := make(chan struct{})
	go func() {
		defer close(ch)
		var info unix.Siginfo
		for {
			// ECHILD once the caller has reaped it: done either way.
			if err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil); err != unix.EINTR {
				return
			}
		}
	}()
	return ch, nil
}
