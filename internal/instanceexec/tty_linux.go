//go:build linux

package instanceexec

import (
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"

	"github.com/carlosframework/platform/internal/instancectl"
)

// The tty role (rootfs apps design §5.10, C9). A tty unit's stdin is a
// socket to the agent (StandardInput=file: on the session's socket), and
// the agent sends one message on it: TTYHello with the slave side of a pty
// it opened as SCM_RIGHTS. The trampoline takes that fd, closes the socket
// and starts the tenant on the pty as a session leader whose controlling
// terminal it is. The agent keeps the master.
//
// The trampoline itself is in another session, so the line discipline's
// Ctrl-C (SIGINT) reaches only the tenant's foreground process group. The
// tenant's process group is orphaned (its parent, the trampoline, is in
// another session), so the kernel discards a terminal-generated SIGTSTP
// and Ctrl-Z cannot freeze the session. A stop's SIGTERM is forwarded as
// for every role (init_linux.go).

var (
	errNoTerminal = errors.New("instance-exec: no terminal was handed over")
	errNotAPTY    = errors.New("instance-exec: the handed fd is not a pty")
)

// ttyHandoffWait is how long the trampoline waits for the agent's message.
const ttyHandoffWait = 10 * time.Second

// Unix98 pty slaves (/dev/pts/N) have majors 136 to 143
// (UNIX98_PTY_SLAVE_MAJOR and UNIX98_PTY_MAJOR_COUNT). The ptmx and a
// master are major 5, never taken.
const (
	ptySlaveMajorFirst = 136
	ptySlaveMajorLast  = 143
)

// ttyLaunch is the tty role's launch: take the terminal, close the
// handoff socket, and run the tenant on the terminal under the init.
func ttyLaunch(argv0 string, argv, env []string) error {
	return ttyLaunchScoped(argv0, argv, env, ScopeAbstractUnix)
}

// ttyLaunchScoped is ttyLaunch with the scope a test can replace.
func ttyLaunchScoped(argv0 string, argv, env []string, scope func() error) error {
	pty, err := receivePTY(os.Stdin, ttyHandoffWait)
	if err != nil {
		return err
	}
	// The socket's work is done. Closing it tells the agent the handoff
	// is over, and nothing of it reaches the tenant.
	if err := os.Stdin.Close(); err != nil {
		pty.Close()
		return fmt.Errorf("closing the handoff socket: %w", err)
	}
	return runTTYInit(argv0, argv, env, pty, scope)
}

// receivePTY reads the agent's one message from sock: exactly TTYHello and
// exactly one SCM_RIGHTS fd, else errNoTerminal. The fd must be a Unix98
// pty slave that answers TCGETS, else errNotAPTY. Nothing arriving within
// wait is errNoTerminal. On a refusal every fd received is closed. The
// returned file is close-on-exec; the tenant gets it as its stdio only.
func receivePTY(sock *os.File, wait time.Duration) (*os.File, error) {
	fd := int(sock.Fd())
	deadline := time.Now().Add(wait)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return nil, fmt.Errorf("%w: nothing within %v", errNoTerminal, wait)
		}
		ms := int((left + time.Millisecond - 1) / time.Millisecond)
		n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, ms)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %v", errNoTerminal, err)
		}
		if n > 0 {
			break
		}
	}

	buf := make([]byte, 64)
	oob := make([]byte, unix.CmsgSpace(4))
	var (
		n, oobn, flags int
		err            error
	)
	for {
		n, oobn, flags, _, err = unix.Recvmsg(fd, buf, oob, unix.MSG_CMSG_CLOEXEC|unix.MSG_DONTWAIT)
		if err != unix.EINTR {
			break
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errNoTerminal, err)
	}
	fds, rightsErr := unixRights(oob[:oobn])
	refuse := func(why string) (*os.File, error) {
		for _, f := range fds {
			unix.Close(f)
		}
		return nil, fmt.Errorf("%w: %s", errNoTerminal, why)
	}
	switch {
	case rightsErr != nil:
		return refuse(rightsErr.Error())
	case flags&unix.MSG_CTRUNC != 0:
		return refuse("more than one fd")
	case len(fds) != 1:
		return refuse(fmt.Sprintf("%d fds, not one", len(fds)))
	case string(buf[:n]) != instancectl.TTYHello:
		return refuse(fmt.Sprintf("the message %q is not the hello", buf[:n]))
	}

	var st unix.Stat_t
	statErr := unix.Fstat(fds[0], &st)
	if statErr != nil {
		unix.Close(fds[0])
		return nil, fmt.Errorf("%w: %v", errNotAPTY, statErr)
	}
	_, tcgetsErr := unix.IoctlGetTermios(fds[0], unix.TCGETS)
	if err := ptyCheck(&st, tcgetsErr); err != nil {
		unix.Close(fds[0])
		return nil, err
	}
	return os.NewFile(uintptr(fds[0]), "pty"), nil
}

// unixRights is every fd in the control messages. Anything that is not
// SCM_RIGHTS is an error; the fds already parsed are still returned, so
// the caller can close them.
func unixRights(oob []byte) ([]int, error) {
	if len(oob) == 0 {
		return nil, nil
	}
	msgs, err := unix.ParseSocketControlMessage(oob)
	if err != nil {
		return nil, err
	}
	var fds []int
	for _, m := range msgs {
		got, err := unix.ParseUnixRights(&m)
		if err != nil {
			return fds, err
		}
		fds = append(fds, got...)
	}
	return fds, nil
}

// ptyCheck is receivePTY's verdict on the fd's fstat and its TCGETS
// answer: a character device of a Unix98 pty slave major that is a
// terminal, else errNotAPTY.
func ptyCheck(st *unix.Stat_t, tcgetsErr error) error {
	if st.Mode&unix.S_IFMT != unix.S_IFCHR {
		return fmt.Errorf("%w: not a character device (mode %#o)", errNotAPTY, st.Mode)
	}
	if major := unix.Major(uint64(st.Rdev)); major < ptySlaveMajorFirst || major > ptySlaveMajorLast {
		return fmt.Errorf("%w: device major %d is not a pty slave's", errNotAPTY, major)
	}
	if tcgetsErr != nil {
		return fmt.Errorf("%w: TCGETS: %v", errNotAPTY, tcgetsErr)
	}
	return nil
}

// runTTYInit runs the tenant under the init with the pty as its stdin,
// stdout and stderr and as its controlling terminal (Setsid, then
// TIOCSCTTY on its fd 0). runInitChecked closes the init's own copy of the
// pty after the fork, so the agent's master reads EIO once the tenant's
// side is gone. It returns only if the tenant could not be started.
func runTTYInit(argv0 string, argv, env []string, pty *os.File, scope func() error) error {
	defer pty.Close()
	return runInitChecked(argv0, argv, env, []*os.File{pty, pty, pty}, true, scope, nil)
}
