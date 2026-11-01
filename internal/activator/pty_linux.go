//go:build linux

package activator

// A session's pty and its handoff to the tty unit (rootfs apps design
// §5.10, C9; Plan 6 Task 8). The agent opens the pair, keeps the master,
// and hands the slave to the tty unit over the unit's stdin socket: the
// unit's StandardInput=file: names the socket, and PID 1's exec child
// connects to it as root before it drops to User=carlos. The trampoline
// (instance-exec tty, receivePTY) takes the one fd and closes the socket.
// Only a root peer ever gets the slave: the agent and the tenant run as
// the same uid, so a connection from anything that is not root is closed
// with no byte and no fd sent.

import (
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"sync"
	"sync/atomic"

	"golang.org/x/sys/unix"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/instancectl"
)

// ttyCapable: this platform opens a session's pty.
const ttyCapable = true

// openPTY opens a fresh Unix98 pty pair: /dev/ptmx with O_RDWR, O_NOCTTY
// and O_CLOEXEC, unlocked (TIOCSPTLCK 0); the slave from the master by
// TIOCGPTPEER with the same flags, never opened by its /dev/pts path;
// TIOCEXCL on the slave, so no later open of that path by anything but
// CAP_SYS_ADMIN succeeds; and the window size set on the master. The
// master is non-blocking and pollable, so a read on it can be ended by a
// deadline or a Close.
func openPTY(cols, rows uint16) (master, slave *os.File, err error) {
	const flags = unix.O_RDWR | unix.O_NOCTTY | unix.O_CLOEXEC
	mfd, err := unix.Open("/dev/ptmx", flags, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("open /dev/ptmx: %w", err)
	}
	sfd := -1
	defer func() {
		if err != nil {
			unix.Close(mfd)
			if sfd >= 0 {
				unix.Close(sfd)
			}
		}
	}()
	if err = unix.IoctlSetPointerInt(mfd, unix.TIOCSPTLCK, 0); err != nil {
		return nil, nil, fmt.Errorf("unlock the pty: %w", err)
	}
	r, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(mfd), uintptr(unix.TIOCGPTPEER), uintptr(flags))
	if errno != 0 {
		err = fmt.Errorf("open the pty's slave (TIOCGPTPEER): %w", errno)
		return nil, nil, err
	}
	sfd = int(r)
	if err = unix.IoctlSetInt(sfd, unix.TIOCEXCL, 0); err != nil {
		return nil, nil, fmt.Errorf("make the pty's slave exclusive: %w", err)
	}
	if err = unix.IoctlSetWinsize(mfd, unix.TIOCSWINSZ, &unix.Winsize{Col: cols, Row: rows}); err != nil {
		return nil, nil, fmt.Errorf("set the pty's window size: %w", err)
	}
	if err = unix.SetNonblock(mfd, true); err != nil {
		return nil, nil, fmt.Errorf("pty master: %w", err)
	}
	return os.NewFile(uintptr(mfd), "/dev/ptmx"), os.NewFile(uintptr(sfd), "pty slave"), nil
}

// errTTYPeerNotRoot: a connection to a session's handoff socket from
// anything but root. It gets nothing.
var errTTYPeerNotRoot = errors.New("activator: the tty handoff's peer is not root")

// ttyPeerOK is the handoff's check of a peer: SO_PEERCRED's uid must be 0.
// PID 1's exec child connects StandardInput= before it drops to
// User=carlos, and the kernel records the credentials at connect. A test
// swaps it under ttyPeerMu.
var ttyPeerOK = func(c *net.UnixConn) error {
	uid, err := ttyPeerUID(c)
	if err != nil {
		return err
	}
	if uid != 0 {
		return fmt.Errorf("%w: uid %d", errTTYPeerNotRoot, uid)
	}
	return nil
}

// ttyPeerMu guards ttyPeerOK, which the accept loop reads.
var ttyPeerMu sync.Mutex

func ttyPeerCheck(c *net.UnixConn) error {
	ttyPeerMu.Lock()
	ok := ttyPeerOK
	ttyPeerMu.Unlock()
	return ok(c)
}

// ttyPeerUID is c's peer's uid as the kernel recorded it at connect
// (SO_PEERCRED).
func ttyPeerUID(c *net.UnixConn) (uint32, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *unix.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) { cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) }); err != nil {
		return 0, err
	}
	if credErr != nil {
		return 0, fmt.Errorf("SO_PEERCRED: %w", credErr)
	}
	return cred.Uid, nil
}

// ttyHandoff is the agent's end of a session's handoff: the listener the
// tty unit's stdin connects to, and the slave it hands over.
type ttyHandoff struct {
	ln     *net.UnixListener
	path   string
	handed atomic.Bool
	looped chan struct{} // closed when the accept loop has returned

	mu    sync.Mutex
	slave *os.File // nil once handed over or closed
}

// listenTTY binds path owner-only (edge.SecureUnixListen) and hands slave
// to the first root peer, once. It takes slave: Close closes it, and so
// does the handoff once it is sent. The listener stays until Close.
func listenTTY(path string, slave *os.File) (*ttyHandoff, error) {
	ln, err := edge.SecureUnixListen(path)
	if err != nil {
		return nil, err
	}
	ul, ok := ln.(*net.UnixListener)
	if !ok {
		ln.Close()
		return nil, fmt.Errorf("tty handoff %s: listener is %T", path, ln)
	}
	h := &ttyHandoff{ln: ul, path: path, slave: slave, looped: make(chan struct{})}
	go h.accept()
	return h, nil
}

// accept takes connections until the handoff is closed. Any peer that is
// not root is closed without a byte or an fd. The first root peer gets
// one sendmsg of TTYHello with the slave as SCM_RIGHTS; then the agent
// closes its slave, whether or not the send succeeded. That is the one
// transfer: every later root peer is accepted and closed at once, with no
// byte and no fd. The endpoint stays until Close (the unit's settle,
// after its stop and cgroup proof), because the tty unit's ExecStopPost=
// runs with the same StandardInput= and opens it again: with the socket
// gone, systemd fails the post command (EXIT_STDIN) before instance-exit
// runs (fix round 1).
func (h *ttyHandoff) accept() {
	defer close(h.looped)
	spent := false // the one transfer was attempted
	for {
		c, err := h.ln.AcceptUnix()
		if err != nil {
			return
		}
		if err := ttyPeerCheck(c); err != nil {
			log.Printf("activator: tty handoff %s: refused a connection: %v", h.path, err)
			c.Close()
			continue
		}
		if spent {
			c.Close()
			continue
		}
		spent = true
		if err := h.send(c); err != nil {
			log.Printf("activator: tty handoff %s: %v", h.path, err)
		}
		c.Close()
		h.closeSlave()
	}
}

// send is the one sendmsg of the hello with the slave.
func (h *ttyHandoff) send(c *net.UnixConn) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.slave == nil {
		return errors.New("the slave is already closed")
	}
	raw, err := h.slave.SyscallConn()
	if err != nil {
		return err
	}
	var sendErr error
	if err := raw.Control(func(fd uintptr) {
		_, _, sendErr = c.WriteMsgUnix([]byte(instancectl.TTYHello), unix.UnixRights(int(fd)), nil)
	}); err != nil {
		return err
	}
	if sendErr != nil {
		return fmt.Errorf("handing over the pty: %w", sendErr)
	}
	h.handed.Store(true)
	return nil
}

func (h *ttyHandoff) closeSlave() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.slave != nil {
		h.slave.Close()
		h.slave = nil
	}
}

// Handed reports whether the slave went to a root peer.
func (h *ttyHandoff) Handed() bool { return h.handed.Load() }

// Close stops listening and unlinks the socket, waits for the accept
// loop, and closes the slave if it was never handed over. Safe to call
// more than once. Only the unit's settle (or a failed start) calls it.
func (h *ttyHandoff) Close() error {
	err := h.ln.Close()
	<-h.looped
	h.closeSlave()
	if errors.Is(err, net.ErrClosed) {
		err = nil
	}
	return err
}

// ptyTerminal is a session's Terminal: the master the agent kept, and the
// handoff of its slave.
type ptyTerminal struct {
	master *os.File
	h      *ttyHandoff

	closeOnce sync.Once
	closeErr  error
	// masterOnce closes the master once, for Hangup and close alike.
	masterOnce sync.Once
	masterErr  error
}

// openTTY opens a session's pty at cols x rows and listens at path to hand
// its slave to the tty unit. Nothing is left open on an error.
func openTTY(path string, cols, rows uint16) (*ptyTerminal, error) {
	master, slave, err := openPTY(cols, rows)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNoTTY, err)
	}
	h, err := listenTTY(path, slave)
	if err != nil {
		master.Close()
		slave.Close()
		return nil, fmt.Errorf("tty handoff %s: %w", path, err)
	}
	return &ptyTerminal{master: master, h: h}, nil
}

func (t *ptyTerminal) Read(p []byte) (int, error)  { return t.master.Read(p) }
func (t *ptyTerminal) Write(p []byte) (int, error) { return t.master.Write(p) }

// Resize sets the master's window size (TIOCSWINSZ); the kernel sends
// SIGWINCH to the terminal's foreground process group.
func (t *ptyTerminal) Resize(cols, rows uint16) error {
	raw, err := t.master.SyscallConn()
	if err != nil {
		return err
	}
	var ioctlErr error
	if err := raw.Control(func(fd uintptr) {
		ioctlErr = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Col: cols, Row: rows})
	}); err != nil {
		return err
	}
	return ioctlErr
}

// Hangup closes the master alone: the kernel hangs up the tenant's session
// (SIGHUP to its session leader). The handoff listener stays until the
// settle closes it (close, from StopAndSettle), because the unit's
// ExecStopPost opens the same StandardInput= socket (Task 8's ruling; Task
// 12 fix round 1, P2). Safe to call more than once, and after the settle.
func (t *ptyTerminal) Hangup() error { return t.closeMaster() }

// closeMaster closes the master, once.
func (t *ptyTerminal) closeMaster() error {
	t.masterOnce.Do(func() { t.masterErr = t.master.Close() })
	return t.masterErr
}

// handed reports whether the slave reached the tty unit.
func (t *ptyTerminal) handed() bool { return t.h.Handed() }

// close closes the handoff and the master, once.
func (t *ptyTerminal) close() error {
	t.closeOnce.Do(func() {
		t.closeErr = errors.Join(t.h.Close(), t.closeMaster())
	})
	return t.closeErr
}
