//go:build linux || darwin

package grouprollaws

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/carlosframework/platform/internal/grouproll"
)

// pty is one pseudo-terminal pair. The plugin gets the slave as stdin,
// stdout and stderr; the master is read and never written, so stdin stays
// open and silent (the plugin exits on EOF).
type pty struct {
	master, slave int
}

func (p *pty) close() {
	if p.master >= 0 {
		_ = unix.Close(p.master)
		p.master = -1
	}
	if p.slave >= 0 {
		_ = unix.Close(p.slave)
		p.slave = -1
	}
}

// setRaw is Python's tty.setraw (cfmakeraw) with TCSAFLUSH.
func setRaw(fd int) error {
	t, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		return err
	}
	t.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.IGNCR | unix.INLCR | unix.ICRNL | unix.INPCK |
		unix.ISTRIP | unix.IXON | unix.PARMRK
	t.Oflag &^= unix.OPOST
	t.Cflag &^= unix.PARENB | unix.CSIZE
	t.Cflag |= unix.CS8
	t.Lflag &^= unix.ECHO | unix.ECHOE | unix.ECHOK | unix.ECHONL | unix.ICANON | unix.IEXTEN |
		unix.ISIG | unix.NOFLSH | unix.TOSTOP
	t.Cc[unix.VMIN] = 1
	t.Cc[unix.VTIME] = 0
	return unix.IoctlSetTermios(fd, ioctlSetTermiosFlush, t)
}

// fdSetSize is FD_SETSIZE: select cannot wait on a higher descriptor.
const fdSetSize = int(unsafe.Sizeof(unix.FdSet{})) * 8

// readable waits up to d for the master to have data or reach its end, as
// the script's select.select([master], [], [], ...).
func readable(fd int, d time.Duration) (bool, error) {
	if fd >= fdSetSize {
		return false, unix.EBADF
	}
	var set unix.FdSet
	set.Zero()
	set.Set(fd)
	tv := unix.NsecToTimeval(d.Nanoseconds())
	n, err := unix.Select(fd+1, &set, nil, nil, &tv)
	if err != nil {
		return false, err
	}
	return n > 0 && set.IsSet(fd), nil
}

// killGroup sends SIGKILL to process group pgid. Callers only use it
// while the group's leader is unreaped, so the id cannot name another
// process's group. Tests wrap it to observe the order.
var killGroup = func(pgid int) error { return unix.Kill(-pgid, unix.SIGKILL) }

// owned is a started child leading its own process group. It is reaped
// only by finish, which first kills the group when asked: until then the
// leader, alive or a zombie, keeps its pid and so the group id reserved.
// Exit is observed without reaping (watchExit).
type owned struct {
	cmd    *exec.Cmd
	pid    int
	exited <-chan struct{}
	reaped bool
	err    error // cmd.Wait's answer
}

func startOwned(cmd *exec.Cmd) (*owned, error) {
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	o := &owned{cmd: cmd, pid: cmd.Process.Pid}
	exited, err := watchExit(o.pid)
	if err != nil {
		o.finish(true)
		return nil, err
	}
	o.exited = exited
	return o, nil
}

// finish kills the group if kill is set, then reaps the leader, once.
func (o *owned) finish(kill bool) error {
	if !o.reaped {
		if kill {
			_ = killGroup(o.pid)
		}
		o.err = o.cmd.Wait()
		o.reaped = true
	}
	return o.err
}

// run is the script's session_output: start the plugin on the slave in a
// new session and process group, read the master until it ends or end
// passes, report each session id banner as it appears, then reap. A plugin
// that has not exited by the time the outcome is decided has its group
// killed with SIGKILL before its leader is reaped (:774-781); the leader
// is never reaped earlier, even when it exits while a descendant still
// holds the terminal.
func (p *pty) run(ctx context.Context, path string, argv, env []string, end time.Time, report func(string)) ([]byte, error) {
	// A cut request starts no plugin.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	slave := os.NewFile(uintptr(p.slave), "pty")
	p.slave = -1
	proc, err := startOwned(&exec.Cmd{
		Path:        path,
		Args:        append([]string{pluginName}, argv...),
		Env:         env,
		Stdin:       slave,
		Stdout:      slave,
		Stderr:      slave,
		SysProcAttr: &syscall.SysProcAttr{Setsid: true},
	})
	slave.Close()
	if err != nil {
		return nil, grouproll.Uncertain{Key: "remote"}
	}
	// Every early return kills the group, then reaps.
	defer proc.finish(true)

	var body []byte
	buf := make([]byte, 65536)
	from := 0
	for time.Now().Before(end) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ready, err := readable(p.master, min(200*time.Millisecond, max(0, time.Until(end))))
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return nil, grouproll.Uncertain{Key: "remote"}
		}
		if !ready {
			continue
		}
		n, err := unix.Read(p.master, buf)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil || n <= 0 {
			// EIO once every slave descriptor is closed: the end.
			break
		}
		body = append(body, buf[:n]...)
		if len(body) > outputCap {
			return nil, grouproll.Refusal{Key: "remote"}
		}
		from = scanSessions(body, from, report)
	}
	if !time.Now().Before(end) {
		return nil, grouproll.Uncertain{Key: "remote", Timeout: true}
	}
	timer := time.NewTimer(max(10*time.Millisecond, time.Until(end)))
	defer timer.Stop()
	select {
	case <-proc.exited:
		// The script's proc.wait() returned: reap without a kill.
		if err := proc.finish(false); err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return nil, grouproll.Refusal{Key: "remote"}
			}
			return nil, grouproll.Uncertain{Key: "remote"}
		}
		return body, nil
	case <-timer.C:
		return nil, grouproll.Uncertain{Key: "remote", Timeout: true}
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// versionOutputCap is how much of --version's output is kept.
const versionOutputCap = 4096

// runVersion runs `session-manager-plugin --version` in its own process
// group with stdin and stderr on /dev/null and returns its stdout. The
// bound covers the whole run: stdout is read with a deadline, so a
// descendant holding it open cannot stall the check, and at the end the
// group is killed before the leader is reaped. A run past the bound, a
// nonzero exit or a failure to start is an error; ctx's cancellation is
// ctx.Err().
func runVersion(ctx context.Context, path string, env []string, bound time.Duration) (string, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return "", err
	}
	defer r.Close()
	proc, err := startOwned(&exec.Cmd{
		Path:        path,
		Args:        []string{pluginName, "--version"},
		Env:         env,
		Stdout:      w,
		SysProcAttr: &syscall.SysProcAttr{Setpgid: true},
	})
	w.Close()
	if err != nil {
		return "", err
	}
	// The group is ours whatever happened: kill what is left, then reap.
	defer proc.finish(true)

	deadline := time.Now().Add(bound)
	if err := r.SetReadDeadline(deadline); err != nil {
		return "", err
	}
	stop := context.AfterFunc(ctx, func() { _ = r.SetReadDeadline(time.Now()) })
	defer stop()
	var out []byte
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		if room := versionOutputCap - len(out); room > 0 {
			out = append(out, buf[:min(n, room)]...)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", err
		}
	}
	timer := time.NewTimer(max(0, time.Until(deadline)))
	defer timer.Stop()
	select {
	case <-proc.exited:
		if err := proc.finish(true); err != nil {
			return "", err
		}
		return string(out), nil
	case <-timer.C:
		return "", os.ErrDeadlineExceeded
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
