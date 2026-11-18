//go:build linux

package activator

// Rootfs apps Plan 6 Task 8: the agent's pty, its handoff to the tty unit,
// and the tty start on either kind of row. Not parallel: some tests swap
// ttyPeerOK, others shrink package bounds.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// fdControl runs f on f's fd without putting the file in blocking mode
// (File.Fd would, and every deadline on it would stop working).
func fdControl(t *testing.T, f *os.File, do func(fd int)) {
	t.Helper()
	rc, err := f.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	if err := rc.Control(func(fd uintptr) { do(int(fd)) }); err != nil {
		t.Fatal(err)
	}
}

func rdevOfFile(t *testing.T, f *os.File) uint64 {
	t.Helper()
	var st unix.Stat_t
	var err error
	fdControl(t, f, func(fd int) { err = unix.Fstat(fd, &st) })
	if err != nil {
		t.Fatal(err)
	}
	return uint64(st.Rdev)
}

func skipAsRoot(t *testing.T, why string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skipf("running as root: %s", why)
	}
}

// shortSocketDir is a directory whose socket paths fit sun_path.
func shortSocketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "pty")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// productionTTYPeerOK is the production peer check, kept so a test that
// swapped it can put it back mid-test.
var productionTTYPeerOK = ttyPeerOK

// setTTYPeerOK swaps the handoff's peer check for one test.
func setTTYPeerOK(t *testing.T, ok func(*net.UnixConn) error) {
	t.Helper()
	ttyPeerMu.Lock()
	old := ttyPeerOK
	ttyPeerOK = ok
	ttyPeerMu.Unlock()
	t.Cleanup(func() {
		ttyPeerMu.Lock()
		ttyPeerOK = old
		ttyPeerMu.Unlock()
	})
}

// peerIsMe is the test's stand-in for root: the peer is this test's uid.
func peerIsMe(c *net.UnixConn) error {
	uid, err := ttyPeerUID(c)
	if err != nil {
		return err
	}
	if int(uid) != os.Getuid() {
		return fmt.Errorf("peer uid %d", uid)
	}
	return nil
}

// receiveTTY connects to the handoff at path as the tty unit's stdin
// would, and reads what the agent sends: the payload and any fds, until
// EOF or the agent's one message.
func receiveTTY(t *testing.T, path string) (string, []int, error) {
	t.Helper()
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatalf("dial %s: %v", path, err)
	}
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 64)
	oob := make([]byte, unix.CmsgSpace(4*4))
	n, oobn, _, _, err := c.ReadMsgUnix(buf, oob)
	var fds []int
	if oobn > 0 {
		msgs, perr := unix.ParseSocketControlMessage(oob[:oobn])
		if perr != nil {
			t.Fatal(perr)
		}
		for _, m := range msgs {
			got, perr := unix.ParseUnixRights(&m)
			if perr != nil {
				t.Fatal(perr)
			}
			fds = append(fds, got...)
		}
	}
	for _, fd := range fds {
		t.Cleanup(func() { unix.Close(fd) })
	}
	return string(buf[:n]), fds, err
}

func TestOpenPTYLocksOutOtherOpeners(t *testing.T) {
	skipAsRoot(t, "CAP_SYS_ADMIN opens a TIOCEXCL terminal anyway")
	master, slave, err := openPTY(132, 43)
	if err != nil {
		t.Fatalf("openPTY: %v", err)
	}
	defer master.Close()
	defer slave.Close()
	var n int
	var ioctlErr error
	fdControl(t, master, func(fd int) { n, ioctlErr = unix.IoctlGetInt(fd, unix.TIOCGPTN) })
	if ioctlErr != nil {
		t.Fatal(ioctlErr)
	}
	path := fmt.Sprintf("/dev/pts/%d", n)
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil || uint64(st.Rdev) != rdevOfFile(t, slave) {
		t.Fatalf("%s (%v) is not the slave openPTY returned", path, err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|unix.O_NOCTTY, 0)
	if err == nil {
		f.Close()
		t.Fatalf("%s opened by path: the slave is not exclusive (TIOCEXCL)", path)
	}
	if !errors.Is(err, unix.EBUSY) {
		t.Fatalf("open %s: %v, want EBUSY", path, err)
	}
	var ws *unix.Winsize
	fdControl(t, slave, func(fd int) { ws, ioctlErr = unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ) })
	if ioctlErr != nil || ws.Col != 132 || ws.Row != 43 {
		t.Errorf("window size %+v (%v), want 132x43", ws, ioctlErr)
	}
	for name, f := range map[string]*os.File{"master": master, "slave": slave} {
		var flags int
		fdControl(t, f, func(fd int) { flags, ioctlErr = unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0) })
		if ioctlErr != nil || flags&unix.FD_CLOEXEC == 0 {
			t.Errorf("the %s is not close-on-exec (flags %d, %v)", name, flags, ioctlErr)
		}
	}
	// The master is pollable: a read deadline ends a read with nothing to
	// read, so a session's reader can be woken.
	master.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if _, err := master.Read(make([]byte, 8)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("master read past its deadline: %v, want a deadline error", err)
	}
}

func TestTTYHandoffGivesTheFdOnlyToRoot(t *testing.T) {
	skipAsRoot(t, "the test's own connection would be root's")
	master, slave, err := openPTY(80, 24)
	if err != nil {
		t.Fatalf("openPTY: %v", err)
	}
	defer master.Close()
	slaveRdev := rdevOfFile(t, slave)
	path := filepath.Join(shortSocketDir(t), "s.tty.sock")
	h, err := listenTTY(path, slave)
	if err != nil {
		t.Fatalf("listenTTY: %v", err)
	}
	defer h.Close()

	// The production check: this test is not root, so its connection is
	// closed with no byte and no fd, and the handoff keeps listening.
	payload, fds, err := receiveTTY(t, path)
	if payload != "" || len(fds) != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("a non-root peer got %q and %d fds (%v), want EOF and nothing", payload, len(fds), err)
	}
	if h.Handed() {
		t.Fatal("Handed after a non-root peer")
	}
	if _, err := slave.Stat(); err != nil {
		t.Fatalf("the slave was closed for a non-root peer: %v", err)
	}

	// With this test's uid standing in for root, the next connection gets
	// the hello and the slave.
	setTTYPeerOK(t, peerIsMe)
	payload, fds, err = receiveTTY(t, path)
	if err != nil || payload != instancectl.TTYHello || len(fds) != 1 {
		t.Fatalf("the root peer got %q and %d fds (%v), want the hello and one fd", payload, len(fds), err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fds[0], &st); err != nil || uint64(st.Rdev) != slaveRdev {
		t.Errorf("the fd handed over is not the slave (%v)", err)
	}
	if _, err := unix.IoctlGetTermios(fds[0], unix.TCGETS); err != nil {
		t.Errorf("the fd handed over is no terminal: %v", err)
	}
	waitFor(t, "Handed", h.Handed)
	// The agent keeps only the master: its slave is closed.
	waitFor(t, "the agent's slave to close", func() bool { _, err := slave.Stat(); return errors.Is(err, os.ErrClosed) })

	// The endpoint stays until the unit is settled (fix round 1): the tty
	// unit's ExecStopPost= opens the same StandardInput= again, so a later
	// root peer connects, and gets nothing: exactly one fd ever goes out.
	payload, fds, err = receiveTTY(t, path)
	if payload != "" || len(fds) != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("a second root peer got %q and %d fds (%v), want EOF and nothing", payload, len(fds), err)
	}
	// A non-root peer after the handoff is refused as before.
	ttyPeerMu.Lock()
	ttyPeerOK = productionTTYPeerOK
	ttyPeerMu.Unlock()
	payload, fds, err = receiveTTY(t, path)
	if payload != "" || len(fds) != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("a non-root peer after the handoff got %q and %d fds (%v), want EOF and nothing", payload, len(fds), err)
	}
	if fi, err := os.Lstat(path); err != nil || fi.Mode().Type() != os.ModeSocket {
		t.Fatalf("the handoff socket after the handoff: %v, want it kept until the settle", err)
	}
	if err := h.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the handoff socket after Close: %v, want it gone", err)
	}
}

// The handoff closes its listener and its slave when it is closed before
// a root peer came.
func TestTTYHandoffCloseClosesTheSlave(t *testing.T) {
	master, slave, err := openPTY(80, 24)
	if err != nil {
		t.Fatalf("openPTY: %v", err)
	}
	defer master.Close()
	path := filepath.Join(shortSocketDir(t), "s.tty.sock")
	h, err := listenTTY(path, slave)
	if err != nil {
		t.Fatalf("listenTTY: %v", err)
	}
	if err := h.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := slave.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Errorf("the slave after Close: %v, want closed", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the socket after Close: %v, want it gone", err)
	}
	if h.Handed() {
		t.Error("Handed after a Close with no peer")
	}
	if err := h.Close(); err != nil {
		t.Errorf("a second Close: %v", err)
	}
}

// startBinaryTTY starts a session on a binary nested row through StartCmd.
func startBinaryTTY(t *testing.T) (*ExecBackend, registry.Route, *fakeControl, *fakeUnit, CmdUnit) {
	t.Helper()
	ctl := &fakeControl{ttyInv: "inv-t"}
	unit := &fakeUnit{}
	b, rt := nestedBackend(t, ctl, unit)
	b.layoutFn = func(registry.Route) (Layout, string) { return LayoutNested, "" }
	u, err := b.StartCmd(context.Background(), rt, ttySpecIn("sess_a", "console"))
	if err != nil {
		t.Fatalf("StartCmd: %v", err)
	}
	t.Cleanup(func() { u.StopAndSettle(context.Background()) }) //nolint:errcheck
	return b, rt, ctl, unit, u
}

func launchEnvMap(l instancectl.Launch) map[string]string {
	m := map[string]string{}
	for _, kv := range l.Env {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	return m
}

func TestStartCmdTTYStartsTheTTYRole(t *testing.T) {
	b, rt, ctl, _, u := startBinaryTTY(t)
	if u.Invocation() != "inv-t" {
		t.Errorf("invocation %q, want the tty start's", u.Invocation())
	}
	ctl.mustHaveCallPrefix(t, fmt.Sprintf("tty %s memory_max=%d", rt.Host, b.tier(rt).MemoryMax))
	noCallStarts(t, ctl, "cmd ", "tty-exe ", "cmd-rootfs ", "tty-rootfs ")
	l := readLaunchFile(t, b, rt, instancectl.RoleTTY)
	if l.Schema != instancectl.LaunchSchema || !slices.Equal(l.Argv, []string{b.liveLink(rt.Host), "console"}) {
		t.Errorf("launch.tty.json schema %d argv %q, want [%s console]", l.Schema, l.Argv, b.liveLink(rt.Host))
	}
	env := launchEnvMap(l)
	if env["TERM"] != "xterm-256color" || env["CARLOS_SESSION_ID"] != "sess_a" || env["CARLOS_HOST"] != rt.Host || env["SHOP_MODE"] != "live" {
		t.Errorf("session env %v: want TERM, CARLOS_SESSION_ID, CARLOS_HOST and the generation's file", env)
	}
	for _, k := range []string{"CARLOS_RUN_DIR", "CARLOS_RUN_ID", "CARLOS_CONTROL_SOCKET"} {
		if _, ok := env[k]; ok {
			t.Errorf("the session's env has %s", k)
		}
	}
	if u.Terminal() == nil {
		t.Fatal("a session's unit has no terminal")
	}
	// The handoff socket, where the tty template's StandardInput= names
	// it, and no stream listener.
	if fi, err := os.Lstat(b.logSocketNamed(rt.Host, TTYSocketName)); err != nil || fi.Mode().Type() != os.ModeSocket {
		t.Errorf("the handoff socket: %v", err)
	}
	if b.RunDirOverride == "" && b.logSocketNamed(rt.Host, TTYSocketName) != provision.LogSocket(rt.Host, "tty") {
		t.Error("the handoff socket is not the tty template's StandardInput=")
	}
	for _, name := range []string{string(instancectl.RoleCmd), cmdErrSocket} {
		if _, err := os.Lstat(b.logSocketNamed(rt.Host, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a session made the %s stream listener (%v)", name, err)
		}
	}
	// A run's unit has no terminal.
	if (&cmdUnit{role: instancectl.RoleCmd}).Terminal() != nil {
		t.Error("a run's unit has a terminal")
	}
}

// A session naming its serving build starts through TTYExe, never TTY or
// a cmd verb.
func TestStartCmdTTYNamesItsServingBuild(t *testing.T) {
	ctl := &fakeControl{ttyInv: "inv-t"}
	b, rt := nestedBackend(t, ctl, &fakeUnit{})
	b.layoutFn = func(registry.Route) (Layout, string) { return LayoutNested, "" }
	spec := ttySpecIn("sess_a", "console")
	spec.serving = &instancectl.StagedExe{Path: "/opt/carlos/versions/acme/v2/shop", Version: "v2", Digest: "abc"}
	u, err := b.StartCmd(context.Background(), rt, spec)
	if err != nil {
		t.Fatalf("StartCmd: %v", err)
	}
	t.Cleanup(func() { u.StopAndSettle(context.Background()) }) //nolint:errcheck
	ctl.mustHaveCallPrefix(t, "tty-exe "+rt.Host+" ")
	noCallStarts(t, ctl, "tty "+rt.Host, "cmd ")
}

func TestStartCmdTTYRefusesAFlatRow(t *testing.T) {
	ctl := &fakeControl{ttyInv: "inv-t"}
	b, rt := nestedBackend(t, ctl, &fakeUnit{})
	b.layoutFn = func(registry.Route) (Layout, string) { return LayoutFlat, "test" }
	if _, err := b.StartCmd(context.Background(), rt, ttySpecIn("sess_a", "console")); !errors.Is(err, ErrCmdNotNested) {
		t.Fatalf("flat: %v, want ErrCmdNotNested", err)
	}
	nothingStarted(t, b, rt, ctl)
}

// rootfsTTYStart starts a session on the rootfs test row through the
// production composition, over generation 7's launch environment and the
// serving image v2.
func rootfsTTYStart(t *testing.T, b *ExecBackend, ctl *fakeControl, rt registry.Route, up *unitProc, id release.StagedIdentity, spec CmdSpec) (CmdUnit, error) {
	t.Helper()
	spec.serving = stagedExeOf(id)
	spec.genEnv = up.LaunchEnv()
	return productionBackend(t, b).StartCmd(context.Background(), rt, spec)
}

func TestStartCmdTTYOnARootfsRow(t *testing.T) {
	t.Setenv("PATH", "/agent/bin")
	b, ctl := newRootfsBackend(t)
	ctl.ttyInv = "inv-t"
	rt := rootfsRoute(b)
	up, _ := startRootfsGen7(t, b, ctl, rt, rootfsContractEnvFile)
	id := stagedRootfsIdentity(t, b, "v2")
	spec := CmdSpec{RunID: "sess_a", Process: release.ProcessConsole, TTY: &TTYSpec{Term: "xterm", Cols: 80, Rows: 24}}
	u, err := rootfsTTYStart(t, b, ctl, rt, up, id, spec)
	if err != nil {
		t.Fatalf("StartCmd: %v", err)
	}
	t.Cleanup(func() { u.StopAndSettle(context.Background()) }) //nolint:errcheck
	ctl.mustHaveCallPrefix(t, fmt.Sprintf("tty-rootfs %s memory_max=%d process=console version=v2", rt.Host, b.tier(rt).MemoryMax))
	if img := ctl.lastRootfsImage(); img.Path != id.StagedPath || img.Version != id.Version || img.Digest != id.Digest || img.Process != release.ProcessConsole || img.Argv != nil {
		t.Errorf("TTYRootfs named %+v, want the serving image with process console", img)
	}
	noCallStarts(t, ctl, "tty "+rt.Host, "tty-exe ", "cmd ", "cmd-rootfs ")
	l := readLaunchFile(t, b, rt, instancectl.RoleTTY)
	if l.Schema != instancectl.LaunchSchemaRootfs || len(l.Argv) != 0 || l.Process != release.ProcessConsole || l.Runtime != registry.RuntimeRootfsV1 {
		t.Errorf("launch.tty.json %+v, want schema 2, process console, no argv", l)
	}
	p := b.pathsFor(rt)
	if want := rootfsLaunchEnv(b.rootfsTTYVars(rt, up.LaunchEnv(), p.dbPath, "sess_a", "xterm")); !slices.Equal(l.Env, want) {
		t.Errorf("launch env:\n%s\nwant:\n%s", strings.Join(l.Env, "\n"), strings.Join(want, "\n"))
	}
	env := launchEnvMap(l)
	if env["CARLOS_SOCKET"] != rt.Socket || env["CARLOS_DB"] != p.dbPath || env["TERM"] != "xterm" || env["CARLOS_SESSION_ID"] != "sess_a" || env["SHOP_MODE"] != "live" {
		t.Errorf("session env %v", env)
	}
	for _, k := range []string{"CARLOS_RUN_DIR", "CARLOS_RUN_ID", "CARLOS_CONTROL_SOCKET", "CARLOS_PURGE", "PATH"} {
		if _, ok := env[k]; ok {
			t.Errorf("the rootfs session's env has %s", k)
		}
	}
	if u.Terminal() == nil {
		t.Error("a rootfs session's unit has no terminal")
	}
}

func TestRootfsTTYKeepsTheDeclaredProcess(t *testing.T) {
	b, ctl := newRootfsBackend(t)
	ctl.ttyInv = "inv-t"
	rt := rootfsRoute(b)
	up, _ := startRootfsGen7(t, b, ctl, rt, "SHOP_MODE=live\n")
	id := stagedRootfsIdentity(t, b, "v2")
	term := &TTYSpec{Term: "xterm", Cols: 80, Rows: 24}

	for _, c := range []struct {
		name    string
		spec    CmdSpec
		process string
		argv    []string
	}{
		{"carlos console", CmdSpec{RunID: "sess_a", Process: release.ProcessConsole, TTY: term}, release.ProcessConsole, nil},
		{"run -it -- bin/rails console", CmdSpec{RunID: "sess_b", Args: []string{"bin/rails", "console"}, TTY: term}, "", []string{"bin/rails", "console"}},
	} {
		u, err := rootfsTTYStart(t, b, ctl, rt, up, id, c.spec)
		if err != nil {
			t.Fatalf("%s: StartCmd: %v", c.name, err)
		}
		img := ctl.lastRootfsImage()
		if img.Process != c.process || !slices.Equal(img.Argv, c.argv) {
			t.Errorf("%s: TTYRootfs named process %q argv %q, want %q %q", c.name, img.Process, img.Argv, c.process, c.argv)
		}
		wantLaunch := c.process
		if wantLaunch == "" {
			wantLaunch = "cmd"
		}
		if l := readLaunchFile(t, b, rt, instancectl.RoleTTY); l.Process != wantLaunch || len(l.Argv) != 0 {
			t.Errorf("%s: launch.tty.json process %q argv %q, want %q and no argv", c.name, l.Process, l.Argv, wantLaunch)
		}
		if err := u.StopAndSettle(context.Background()); err != nil {
			t.Fatalf("%s: StopAndSettle: %v", c.name, err)
		}
		if err := os.Remove(filepath.Join(b.pathsFor(rt).dataDir, instancectl.LaunchFileName(instancectl.RoleTTY))); err != nil {
			t.Fatal(err)
		}
	}

	// The refusals: before anything is listened on, written or started.
	before := len(ctl.callList())
	brt := registry.Route{Host: "h.example.com", Kind: "instance", Hibernate: true}
	bb, _ := nestedBackend(t, ctl, &fakeUnit{})
	bb.layoutFn = func(registry.Route) (Layout, string) { return LayoutNested, "" }
	brt.DBPath, brt.Socket = provision.NestedDBPath(bb.DataDir, brt.Host), filepath.Join(bb.RunDirOverride, "instances", brt.Host, "app.sock")
	for _, c := range []struct {
		name string
		b    *ExecBackend
		rt   registry.Route
		spec CmdSpec
		want error
	}{
		{"a session with both", b, rt, CmdSpec{RunID: "s1", Process: release.ProcessConsole, Args: []string{"bin/rails", "console"}, TTY: term}, errCmdLaunchShape},
		{"a session with neither", b, rt, CmdSpec{RunID: "s1", TTY: term}, errCmdLaunchShape},
		{"a session naming another process", b, rt, CmdSpec{RunID: "s1", Process: release.ProcessRelease, TTY: term}, errCmdLaunchShape},
		{"a run naming a process", b, rt, CmdSpec{RunID: "r1", RunDir: filepath.Join(b.pathsFor(rt).dataDir, CmdRunDirName, "r1"), Process: release.ProcessConsole}, errCmdLaunchShape},
		{"a binary session naming a process", bb, brt, CmdSpec{RunID: "s1", Process: release.ProcessConsole, TTY: term}, errBinaryProcess},
		{"a session with a run directory", b, rt, CmdSpec{RunID: "s1", Args: []string{"sh"}, RunDir: filepath.Join(b.pathsFor(rt).dataDir, CmdRunDirName, "s1"), TTY: term}, errCmdLaunchShape},
		{"a session with a stream", b, rt, CmdSpec{RunID: "s1", Args: []string{"sh"}, Stdout: io.Discard, TTY: term}, errCmdLaunchShape},
		{"a session with an unsafe id", b, rt, CmdSpec{RunID: "../s1", Args: []string{"sh"}, TTY: term}, nil},
	} {
		spec := c.spec
		spec.serving, spec.genEnv = stagedExeOf(id), up.LaunchEnv()
		u, err := productionBackend(t, c.b).StartCmd(context.Background(), c.rt, spec)
		if u != nil || err == nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: %v, %v; want %v and no unit", c.name, u, err, c.want)
		}
		nothingStarted(t, c.b, c.rt, &fakeControl{})
	}
	if after := ctl.callList()[before:]; len(after) != 0 {
		t.Errorf("a refused session reached root: %q", after)
	}
}

// recordEvents wraps b's cgroup reader to record every unit it is asked
// about once arm is called. Install it before anything starts: a unit's
// observer reads b.CgroupEvents from its own goroutine, so swapping the
// field after a start is a data race. arm marks where recording begins.
func recordEvents(b *ExecBackend) (arm func(), units func() []string) {
	var mu sync.Mutex
	var armed bool
	var got []string
	prev := b.CgroupEvents
	b.CgroupEvents = func(slice, unit string) (bool, bool, error) {
		mu.Lock()
		if armed {
			got = append(got, unit)
		}
		mu.Unlock()
		if prev == nil {
			return false, false, nil
		}
		return prev(slice, unit)
	}
	arm = func() { mu.Lock(); armed = true; mu.Unlock() }
	units = func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
	return arm, units
}

// TTYUnitPollsAndStopsItsOwnRole (PF-7): on either kind of row, a
// session's Poll asks the tty status verb, and its StopAndSettle stops role
// tty and waits on the tty unit's cgroup; nothing names a cmd unit.
func TestTTYUnitPollsAndStopsItsOwnRole(t *testing.T) {
	t.Run("binary", func(t *testing.T) {
		b, rt, ctl, _, u := startBinaryTTY(t)
		arm, events := recordEvents(b)
		arm()
		ctl.ttyStatus = instancectl.CmdStatus{InvocationID: "inv-t", State: instancectl.CmdRunning}
		ctl.cmdStatus = instancectl.CmdStatus{InvocationID: "inv-t", State: instancectl.CmdGone}
		st, err := u.Poll(context.Background())
		if err != nil || st.State != instancectl.CmdRunning {
			t.Fatalf("Poll = %+v, %v; want running, from the tty unit", st, err)
		}
		ctl.mustHaveCallPrefix(t, "ttystatus "+rt.Host+" inv-t")
		if err := u.StopAndSettle(context.Background()); err != nil {
			t.Fatalf("StopAndSettle: %v", err)
		}
		ctl.mustHaveCallPrefix(t, "stop "+rt.Host+" tty")
		noCallStarts(t, ctl, "cmd", "stop "+rt.Host+" cmd")
		ttyUnit := instancectl.UnitName(instancectl.RoleTTY, rt.Host)
		got := events()
		if !slices.Contains(got, ttyUnit) {
			t.Errorf("the settle read %q, want the tty unit %s", got, ttyUnit)
		}
		for _, unit := range got {
			if unit != ttyUnit {
				t.Errorf("the settle read another unit's cgroup: %s", unit)
			}
		}
	})
	t.Run("rootfs", func(t *testing.T) {
		b, ctl := newRootfsBackend(t)
		arm, events := recordEvents(b)
		ctl.ttyInv = "inv-t"
		rt := rootfsRoute(b)
		up, _ := startRootfsGen7(t, b, ctl, rt, "SHOP_MODE=live\n")
		id := stagedRootfsIdentity(t, b, "v2")
		u, err := rootfsTTYStart(t, b, ctl, rt, up, id, CmdSpec{RunID: "sess_a", Process: release.ProcessConsole, TTY: &TTYSpec{Term: "xterm"}})
		if err != nil {
			t.Fatalf("StartCmd: %v", err)
		}
		arm()
		ctl.ttyStatusRootfs = instancectl.CmdStatus{InvocationID: "inv-t", State: instancectl.CmdRunning}
		ctl.cmdStatusRootfs = instancectl.CmdStatus{InvocationID: "inv-t", State: instancectl.CmdGone}
		st, err := u.Poll(context.Background())
		if err != nil || st.State != instancectl.CmdRunning {
			t.Fatalf("Poll = %+v, %v; want running, from the rootfs tty unit", st, err)
		}
		ctl.mustHaveCallPrefix(t, "ttystatus-rootfs "+rt.Host+" inv-t")
		if err := u.StopAndSettle(context.Background()); err != nil {
			t.Fatalf("StopAndSettle: %v", err)
		}
		ctl.mustHaveCallPrefix(t, "stop-rootfs "+rt.Host+" role=tty gen=0 worker= kill=false")
		for _, c := range ctl.callList() {
			if strings.Contains(c, "role=cmd") || strings.HasPrefix(c, "cmd") || strings.HasPrefix(c, "ttystatus "+rt.Host) {
				t.Errorf("a session's poll or settle asked %q", c)
			}
		}
		ttyUnit := instancectl.RootfsUnitName(instancectl.RoleTTY, rt.Host)
		got := events()
		if !slices.Contains(got, ttyUnit) {
			t.Errorf("the settle read %q, want the rootfs tty unit %s", got, ttyUnit)
		}
		for _, unit := range got {
			// The serving generation's own observer reads its unit for as
			// long as it runs; that is not the session's settle.
			if unit != ttyUnit && unit != up.unit {
				t.Errorf("the settle read another unit's cgroup: %s", unit)
			}
		}
	})
}

func TestTTYUnitStopAndSettleClosesTheMaster(t *testing.T) {
	old := roleEmptyBound
	roleEmptyBound = 100 * time.Millisecond
	t.Cleanup(func() { roleEmptyBound = old })
	b, rt, _, unit, u := startBinaryTTY(t)
	term := u.Terminal()
	sock := b.logSocketNamed(rt.Host, TTYSocketName)
	// Unproven: the tty unit's cgroup is populated, so the master stays
	// open, the session still writable, and the handoff still listening.
	unit.set("active", "inv-t", true, true)
	if err := u.StopAndSettle(context.Background()); err == nil {
		t.Fatal("StopAndSettle proved the tty unit gone while its cgroup is populated")
	}
	if _, err := term.Write([]byte("x")); err != nil {
		t.Fatalf("the master was closed before the proof: %v", err)
	}
	if _, err := os.Lstat(sock); err != nil {
		t.Fatalf("the handoff was closed before the proof: %v", err)
	}
	unit.set("inactive", "inv-t", false, false)
	if err := u.StopAndSettle(context.Background()); err != nil {
		t.Fatalf("StopAndSettle once the cgroup is empty: %v", err)
	}
	if _, err := term.Write([]byte("x")); !errors.Is(err, os.ErrClosed) {
		t.Errorf("a write after the proof: %v, want the master closed", err)
	}
	if err := term.Resize(80, 24); err == nil {
		t.Error("a resize after the proof reached a closed master")
	}
	if _, err := os.Lstat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the handoff socket after the proof: %v, want it gone", err)
	}
	if err := term.Hangup(); err != nil {
		t.Errorf("Hangup after the settle closed the master: %v, want nil", err)
	}
}

// Hangup closes the master: the session's side then reads EIO, as the
// tenant's would after SIGHUP. Resize reaches the master's window size.
func TestTTYTerminalResizesAndHangsUp(t *testing.T) {
	_, _, _, _, u := startBinaryTTY(t)
	term := u.Terminal()
	pt := term.(*ptyTerminal)
	if err := term.Resize(200, 50); err != nil {
		t.Fatalf("Resize: %v", err)
	}
	var ws *unix.Winsize
	var err error
	fdControl(t, pt.master, func(fd int) { ws, err = unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ) })
	if err != nil || ws.Col != 200 || ws.Row != 50 {
		t.Errorf("window size %+v (%v), want 200x50", ws, err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := term.Read(make([]byte, 8))
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	if err := term.Hangup(); err != nil {
		t.Fatalf("Hangup: %v", err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Error("a read blocked on the master returned no error after the hangup")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a read blocked on the master did not end at the hangup")
	}
	if err := term.Hangup(); err != nil {
		t.Errorf("a second Hangup: %v", err)
	}
}

// A session whose unit is done without its terminal ever reaching a root
// peer could not start: TTYStartFailed (runs.InterruptedStartFailed at the
// box). One that took its terminal ended as itself.
func TestTTYStartFailedIsADoneUnitThatNeverTookItsTerminal(t *testing.T) {
	skipAsRoot(t, "the test's own connection would be root's")
	b, rt, _, _, u := startBinaryTTY(t)
	term := u.Terminal()
	for _, st := range []string{instancectl.CmdDone, instancectl.CmdGone} {
		if !TTYStartFailed(term, instancectl.CmdStatus{State: st}) {
			t.Errorf("%s without a handoff: not a start failure", st)
		}
	}
	if TTYStartFailed(term, instancectl.CmdStatus{State: instancectl.CmdRunning}) {
		t.Error("a running unit read as a start failure")
	}
	if TTYStartFailed(nil, instancectl.CmdStatus{State: instancectl.CmdDone}) {
		t.Error("a run (no terminal) read as a session's start failure")
	}
	setTTYPeerOK(t, peerIsMe)
	if _, fds, err := receiveTTY(t, b.logSocketNamed(rt.Host, TTYSocketName)); err != nil || len(fds) != 1 {
		t.Fatalf("handoff: %d fds, %v", len(fds), err)
	}
	waitFor(t, "the handoff", func() bool { return !TTYStartFailed(term, instancectl.CmdStatus{State: instancectl.CmdDone}) })
}

// The one-shot seams refuse what StartCmd never passes them: a role whose
// I/O does not fit it, a session without the session verbs, a unit of no
// one-shot role. Nothing is listened on, written or started.
func TestOneShotSeamsRefuseAMismatch(t *testing.T) {
	b, ctl := newRootfsBackend(t)
	ctl.ttyInv, ctl.cmdInv = "inv-t", "inv-c"
	rt := rootfsRoute(b)
	id := stagedRootfsIdentity(t, b, "v2")
	argv := rootfsCmdLaunch{Argv: []string{"sh"}}
	for name, c := range map[string]struct {
		role  instancectl.Role
		sinks oneShotSinks
	}{
		"tty without a terminal": {instancectl.RoleTTY, oneShotSinks{Stdout: io.Discard}},
		"cmd with a terminal":    {instancectl.RoleCmd, oneShotSinks{TTY: &TTYSpec{Term: "xterm"}}},
		"the run role":           {instancectl.RoleRun, oneShotSinks{}},
	} {
		if u, err := b.startRootfsCmd(context.Background(), rt, c.role, id, argv, map[string]string{}, c.sinks); u != nil || err == nil {
			t.Errorf("%s: %v, %v; want a refusal", name, u, err)
		}
	}
	nothingStarted(t, b, rt, ctl)
	// Nothing was prepared either: no stream listener, and none of the
	// run role's listeners (its app log, its control socket).
	for name, path := range map[string]string{
		"stdout": b.logSocketNamed(rt.Host, string(instancectl.RoleCmd)), "stderr": b.logSocketNamed(rt.Host, cmdErrSocket),
		"run log": b.logSocketFor(rt.Host, instancectl.RoleRun, 0), "run control": rt.Socket + ".control",
	} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a refused one-shot made the %s listener %s (%v)", name, path, err)
		}
	}
	// The logs directory exists, so a refusal is listenOneShot's own.
	if err := os.MkdirAll(filepath.Dir(b.logSocketNamed(rt.Host, TTYSocketName)), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		role instancectl.Role
		tty  *TTYSpec
	}{{instancectl.RoleRun, nil}, {instancectl.RoleRun, &TTYSpec{}}, {instancectl.RoleTTY, nil}, {instancectl.RoleCmd, &TTYSpec{}}} {
		if ios, err := b.listenOneShot(rt.Host, c.role, nil, nil, c.tty); err == nil {
			ios.close()
			t.Errorf("listenOneShot opened I/O for role %s with a terminal %t", c.role, c.tty != nil)
		}
	}

	b.Control = rootfsOnlyControl{Control: ctl, RootfsControl: ctl}
	if u, err := b.startRootfsCmd(context.Background(), rt, instancectl.RoleTTY, id, argv, map[string]string{}, oneShotSinks{TTY: &TTYSpec{Term: "xterm"}}); u != nil || !errors.Is(err, ErrNoTTY) {
		t.Errorf("a rootfs session without the session verbs: %v, %v; want ErrNoTTY", u, err)
	}
	nothingStarted(t, b, rt, ctl)

	u := &cmdUnit{b: b, rt: rt, role: instancectl.RoleRun, inv: "inv1"}
	before := len(ctl.callList())
	if _, err := u.Poll(context.Background()); err == nil {
		t.Error("Poll of a unit of the run role answered")
	}
	if err := u.StopAndSettle(context.Background()); err == nil {
		t.Error("StopAndSettle of a unit of the run role proved something")
	}
	if after := ctl.callList()[before:]; len(after) != 0 {
		t.Errorf("a unit of no one-shot role asked root: %q", after)
	}
}

// prepare treats a session's tty role as the one-shot it is (PF-7): no
// environment read, no control listener, no app-log listener, which would
// otherwise bind the handoff's own socket path.
func TestPrepareTreatsTheTTYAsAOneShot(t *testing.T) {
	ctl := &fakeControl{}
	b, rt := nestedBackend(t, ctl, &fakeUnit{})
	writeInstanceEnv(t, b, rt, "SHOP_MODE=live\n")
	p, cl, logs, env, err := b.prepare(rt, instancectl.RoleTTY)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if cl != nil || logs != nil || env != nil {
		t.Errorf("prepare(tty) = control %v, logs %v, env %v; want none of them", cl, logs, env)
	}
	if _, err := os.Lstat(b.logSocketNamed(rt.Host, TTYSocketName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("prepare(tty) bound the handoff's socket path (%v)", err)
	}
	if fi, err := os.Stat(p.dataDir); err != nil || !fi.IsDir() {
		t.Errorf("prepare(tty) did not make the instance directory: %v", err)
	}
}

// A session, on either kind of row, is refused as a run is when its
// generation kept no launch environment (errNoGenEnv), when it names no
// serving image on a rootfs row (errNoCmdExe), and on a replica without
// its home's key (ErrReplicaKey): before anything is listened on, written
// or asked of root.
func TestSessionRefusesWithoutEnvImageOrReplicaKey(t *testing.T) {
	term := &TTYSpec{Term: "xterm"}
	for _, c := range []struct {
		name    string
		rootfs  bool
		replica bool
		serving bool
		env     map[string]string
		want    error
	}{
		{"rootfs: no launch environment", true, false, true, nil, errNoGenEnv},
		{"rootfs: no serving image", true, false, false, map[string]string{}, errNoCmdExe},
		{"rootfs: a replica without its home's key", true, true, true, map[string]string{"SHOP_MODE": "live"}, ErrReplicaKey},
		{"binary: no launch environment", false, false, false, nil, errNoGenEnv},
		{"binary: a replica without its home's key", false, true, false, map[string]string{"SHOP_MODE": "live"}, ErrReplicaKey},
	} {
		t.Run(c.name, func(t *testing.T) {
			var b *ExecBackend
			var ctl *fakeControl
			var rt registry.Route
			spec := CmdSpec{RunID: "s1", Args: []string{"sh"}, TTY: term, genEnv: c.env}
			if c.rootfs {
				b, ctl = newRootfsBackend(t)
				rt = rootfsRoute(b)
				if c.serving {
					spec.serving = stagedExeOf(stagedRootfsIdentity(t, b, "v2"))
				}
			} else {
				ctl = &fakeControl{}
				b, rt = nestedBackend(t, ctl, &fakeUnit{})
				b.layoutFn = func(registry.Route) (Layout, string) { return LayoutNested, "" }
			}
			rt.Replica = c.replica
			u, err := b.StartCmd(context.Background(), rt, spec)
			if !errors.Is(err, c.want) || u != nil {
				t.Fatalf("StartCmd = %v, %v; want %v and no unit", u, err, c.want)
			}
			nothingStarted(t, b, rt, ctl)
		})
	}
}

// A root peer that has gone before the agent sends never had the
// terminal: Handed stays false (the box reports the session as a failed
// start), and the handoff closes its slave: the one transfer is spent,
// and the endpoint stays for the unit's ExecStopPost=.
func TestTTYHandoffToAPeerThatLeftIsNotHanded(t *testing.T) {
	master, slave, err := openPTY(80, 24)
	if err != nil {
		t.Fatalf("openPTY: %v", err)
	}
	defer master.Close()
	path := filepath.Join(shortSocketDir(t), "s.tty.sock")
	gone := make(chan struct{})
	setTTYPeerOK(t, func(c *net.UnixConn) error {
		<-gone // the peer has closed its end before the send
		return peerIsMe(c)
	})
	h, err := listenTTY(path, slave)
	if err != nil {
		t.Fatalf("listenTTY: %v", err)
	}
	defer h.Close()
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	close(gone)
	waitFor(t, "the handoff to close its slave", func() bool { _, err := slave.Stat(); return errors.Is(err, os.ErrClosed) })
	if h.Handed() {
		t.Error("Handed for a peer that had gone before the send")
	}
	// The one transfer was spent on that peer: a later root peer gets
	// nothing, and the endpoint stays for the unit's ExecStopPost=.
	payload, fds, err := receiveTTY(t, path)
	if payload != "" || len(fds) != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("a later root peer got %q and %d fds (%v), want EOF and nothing", payload, len(fds), err)
	}
	if h.Handed() {
		t.Error("Handed after a later peer")
	}
	if _, err := os.Lstat(path); err != nil {
		t.Errorf("the handoff socket: %v, want it kept until Close", err)
	}
}

// Through a session's unit: the handoff socket outlives the handoff, so
// the tty unit's ExecStopPost= can open its stdin again, and goes only at
// StopAndSettle, after the stop and the cgroup proof.
func TestTTYHandoffSocketLastsUntilTheSettle(t *testing.T) {
	skipAsRoot(t, "the test's own connection would be root's")
	b, rt, _, _, u := startBinaryTTY(t)
	sock := b.logSocketNamed(rt.Host, TTYSocketName)
	setTTYPeerOK(t, peerIsMe)
	if _, fds, err := receiveTTY(t, sock); err != nil || len(fds) != 1 {
		t.Fatalf("handoff: %d fds, %v", len(fds), err)
	}
	// ExecStopPost='s stdin: it connects, and gets nothing.
	if payload, fds, err := receiveTTY(t, sock); payload != "" || len(fds) != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("the post hook's connect got %q and %d fds (%v), want EOF and nothing", payload, len(fds), err)
	}
	if _, err := os.Lstat(sock); err != nil {
		t.Fatalf("the handoff socket before the settle: %v, want it kept", err)
	}
	if err := u.StopAndSettle(context.Background()); err != nil {
		t.Fatalf("StopAndSettle: %v", err)
	}
	if _, err := os.Lstat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the handoff socket after the settle: %v, want it gone", err)
	}
}

// A session's hangup closes the master alone (Task 12 fix round 1, P2): the
// box's worker hangs up before it stops the unit, and the handoff socket
// must still answer the tty unit's ExecStopPost= until the settle.
func TestTTYHangupKeepsTheHandoffUntilTheSettle(t *testing.T) {
	skipAsRoot(t, "the test's own connection would be root's")
	b, rt, _, _, u := startBinaryTTY(t)
	sock := b.logSocketNamed(rt.Host, TTYSocketName)
	setTTYPeerOK(t, peerIsMe)
	if _, fds, err := receiveTTY(t, sock); err != nil || len(fds) != 1 {
		t.Fatalf("handoff: %d fds, %v", len(fds), err)
	}
	term := u.Terminal()
	if err := term.Hangup(); err != nil {
		t.Fatalf("Hangup: %v", err)
	}
	if _, err := term.Read(make([]byte, 8)); err == nil {
		t.Fatal("the master still reads after the hangup")
	}
	if payload, fds, err := receiveTTY(t, sock); payload != "" || len(fds) != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("after the hangup the post hook's connect got %q and %d fds (%v), want EOF and nothing", payload, len(fds), err)
	}
	if _, err := os.Lstat(sock); err != nil {
		t.Fatalf("the handoff socket after the hangup: %v, want it kept until the settle", err)
	}
	if err := u.StopAndSettle(context.Background()); err != nil {
		t.Fatalf("StopAndSettle: %v", err)
	}
	if _, err := os.Lstat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the handoff socket after the settle: %v, want it gone", err)
	}
}
