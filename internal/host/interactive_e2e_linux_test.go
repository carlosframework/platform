//go:build linux

package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/registry"
)

// e2ePTY is a real pty: the master is the session's Terminal, as the
// activator's ptyTerminal is.
type e2ePTY struct {
	master    *os.File
	slavePath string
	closeOnce sync.Once
}

func openE2EPTY(t *testing.T) (*e2ePTY, *os.File) {
	t.Helper()
	const flags = unix.O_RDWR | unix.O_NOCTTY | unix.O_CLOEXEC
	mfd, err := unix.Open("/dev/ptmx", flags, 0)
	if err != nil {
		t.Skipf("no pty here: %v", err)
	}
	if err := unix.IoctlSetPointerInt(mfd, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(mfd, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/dev/pts/%d", n)
	sfd, err := unix.Open(path, flags, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.IoctlSetWinsize(mfd, unix.TIOCSWINSZ, &unix.Winsize{Col: 80, Row: 24}); err != nil {
		t.Fatal(err)
	}
	if err := unix.SetNonblock(mfd, true); err != nil {
		t.Fatal(err)
	}
	p := &e2ePTY{master: os.NewFile(uintptr(mfd), "/dev/ptmx"), slavePath: path}
	t.Cleanup(func() { p.Hangup() })
	return p, os.NewFile(uintptr(sfd), path)
}

func (p *e2ePTY) Read(b []byte) (int, error)  { return p.master.Read(b) }
func (p *e2ePTY) Write(b []byte) (int, error) { return p.master.Write(b) }
func (p *e2ePTY) Resize(cols, rows uint16) error {
	conn, err := p.master.SyscallConn()
	if err != nil {
		return err
	}
	var ioctlErr error
	if err := conn.Control(func(fd uintptr) {
		ioctlErr = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Col: cols, Row: rows})
	}); err != nil {
		return err
	}
	return ioctlErr
}
func (p *e2ePTY) Hangup() error {
	var err error
	p.closeOnce.Do(func() { err = p.master.Close() })
	return err
}

// slaveSize is the window size the slave's TIOCGWINSZ reads.
func (p *e2ePTY) slaveSize() (cols, rows uint16, err error) {
	fd, err := unix.Open(p.slavePath, unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, 0, err
	}
	defer unix.Close(fd)
	ws, err := unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ)
	if err != nil {
		return 0, 0, err
	}
	return ws.Col, ws.Row, nil
}

// e2eCat is the session's unit: /bin/cat on the pty's slave, in its own
// session with the slave as its controlling terminal, as the tty unit's
// command is.
type e2eCat struct {
	term    *e2ePTY
	cmd     *exec.Cmd
	done    chan struct{}
	status  instancectl.CmdStatus
	mu      sync.Mutex
	stopped bool
}

func (c *e2eCat) Invocation() string { return "inv-e2e" }
func (c *e2eCat) Poll(ctx context.Context) (instancectl.CmdStatus, error) {
	select {
	case <-c.done:
		return c.status, nil
	case <-ctx.Done():
		return instancectl.CmdStatus{}, ctx.Err()
	case <-time.After(time.Second):
		return instancectl.CmdStatus{State: instancectl.CmdRunning}, nil
	}
}
func (c *e2eCat) Interrupted() (string, time.Time) { return "", time.Time{} }
func (c *e2eCat) Stop(context.Context) error {
	c.mu.Lock()
	c.stopped = true
	c.mu.Unlock()
	_ = c.cmd.Process.Kill()
	<-c.done
	return c.term.Hangup()
}
func (c *e2eCat) Release()                     {}
func (c *e2eCat) Terminal() activator.Terminal { return c.term }

// e2eLaunch starts /bin/cat on a fresh pty for the session it is handed.
type e2eLaunch struct {
	t    *testing.T
	mu   sync.Mutex
	cat  *e2eCat
	spec activator.CmdSpec
}

func (l *e2eLaunch) RunCmd(ctx context.Context, rt registry.Route, spec activator.CmdSpec) (activator.CmdHandle, error) {
	term, slave := openE2EPTY(l.t)
	defer slave.Close()
	cmd := exec.Command("/bin/cat")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := &e2eCat{term: term, cmd: cmd, done: make(chan struct{})}
	go func() {
		err := cmd.Wait()
		code := 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		c.status = instancectl.CmdStatus{State: instancectl.CmdDone, Code: "exited", Status: fmt.Sprint(code)}
		close(c.done)
	}()
	l.mu.Lock()
	l.cat, l.spec = c, spec
	l.mu.Unlock()
	return c, nil
}

func TestInteractiveSessionEndToEnd(t *testing.T) {
	if _, err := os.Stat("/bin/cat"); err != nil {
		t.Skip("no /bin/cat")
	}
	c := newIxConsole(t)
	cli := c.open(t, interactive.Open{Schema: 1, Argv: []string{"cat"}, Term: "xterm-256color", Cols: 80, Rows: 24})
	rec := c.record(t)
	if rec.Interactive == nil {
		t.Fatal("the console wrote no marker")
	}
	launch := &e2eLaunch{t: t}
	events := &eventLog{}
	w := newInteractiveWorker(c.store, ixRoutes(ixRoute(ixHost)), launch, c.pub, "box-a")
	endSessionsWith(t, func() *interactiveWorker { return w })
	w.events = events
	w.note(rec)
	w.pass(context.Background())
	if st := cliStatus(t, cli); st != interactive.StateStarting {
		t.Fatalf("status %q", st)
	}
	if st := cliStatus(t, cli); st != interactive.StateStarted {
		t.Fatalf("status %q", st)
	}
	if launch.spec.RunID != rec.Interactive.ID || fmt.Sprint(launch.spec.Args) != "[cat]" || launch.spec.TTY == nil {
		t.Fatalf("spec %+v", launch.spec)
	}

	if err := interactive.Send(cli, interactive.KindData, []byte("hello\r")); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for !strings.Contains(out.String(), "hello\r\nhello") {
		kind, p := cliNext(t, cli)
		if kind != interactive.KindData {
			t.Fatalf("frame %q %s while waiting for the echo; output so far %q", kind, p, out.String())
		}
		out.Write(p)
	}

	if err := interactive.Send(cli, interactive.KindResize, interactive.ResizePayload(132, 43)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the slave to read the new size", func() bool {
		cols, rows, err := launch.cat.term.slaveSize()
		return err == nil && cols == 132 && rows == 43
	})

	if err := interactive.Send(cli, interactive.KindData, []byte{0x04}); err != nil {
		t.Fatal(err)
	}
	e := cliEnd(t, cli)
	if e.Reason != interactive.EndExited || e.Exit != 0 {
		t.Fatalf("end %+v, want exited 0", e)
	}
	waitFor(t, "the console's end writes", func() bool {
		r := c.record(t)
		got := strings.Join(c.audit(t), ",")
		return r.Interactive == nil && strings.Contains(got, "interactive-start") && strings.Contains(got, "interactive-end")
	})
	waitFor(t, "the worker's session to end", func() bool { w.mu.Lock(); defer w.mu.Unlock(); return len(w.active) == 0 })
	if launch.cat.stopped != true {
		t.Fatal("the unit was not stopped after the exit")
	}
	msgs := events.all()
	if len(msgs) != 2 || msgs[0].msg != "interactive session "+rec.Interactive.ID+" opened by paul@keymail.dev" ||
		!strings.HasPrefix(msgs[1].msg, "interactive session "+rec.Interactive.ID+" ended with exit 0 after ") {
		t.Fatalf("events %+v", msgs)
	}
}
