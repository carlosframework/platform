//go:build linux

package instanceexec

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/carlosframework/platform/internal/instancectl"
)

// openPTY is a fresh Unix98 pty pair, both ends opened without becoming
// the test's controlling terminal, as the agent opens one.
func openPTY(t *testing.T) (master, slave *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open /dev/ptmx: %v", err)
	}
	t.Cleanup(func() { master.Close() })
	// Through SyscallConn, not Fd, which would put the master in blocking
	// mode and make every read deadline below a no-op.
	rc, err := master.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var n int
	var ioctlErr error
	if err := rc.Control(func(fd uintptr) {
		if ioctlErr = unix.IoctlSetPointerInt(int(fd), unix.TIOCSPTLCK, 0); ioctlErr == nil {
			n, ioctlErr = unix.IoctlGetInt(int(fd), unix.TIOCGPTN)
		}
	}); err != nil || ioctlErr != nil {
		t.Fatalf("unlockpt/ptsname: %v %v", err, ioctlErr)
	}
	slave, err = os.OpenFile("/dev/pts/"+strconv.Itoa(n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open the slave: %v", err)
	}
	t.Cleanup(func() { slave.Close() })
	return master, slave
}

// socketPair is the stdin socket of a tty unit: the agent's end and the
// trampoline's.
func socketPair(t *testing.T) (agent, trampoline *os.File) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	agent, trampoline = os.NewFile(uintptr(fds[0]), "agent"), os.NewFile(uintptr(fds[1]), "trampoline")
	t.Cleanup(func() { agent.Close(); trampoline.Close() })
	return agent, trampoline
}

// send is one sendmsg of payload with files as SCM_RIGHTS.
func send(t *testing.T, sock *os.File, payload string, files ...*os.File) {
	t.Helper()
	var oob []byte
	if len(files) > 0 {
		fds := make([]int, len(files))
		for i, f := range files {
			fds[i] = int(f.Fd())
		}
		oob = unix.UnixRights(fds...)
	}
	if err := unix.Sendmsg(int(sock.Fd()), []byte(payload), oob, nil, 0); err != nil {
		t.Fatalf("sendmsg: %v", err)
	}
}

// openFDs is how many fds this process has open.
func openFDs(t *testing.T) int {
	t.Helper()
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	return len(ents)
}

func rdevOf(t *testing.T, f *os.File) uint64 {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		t.Fatal(err)
	}
	return uint64(st.Rdev)
}

func TestReceivePTYTakesExactlyOnePTY(t *testing.T) {
	master, slave := openPTY(t)
	agent, tramp := socketPair(t)
	send(t, agent, instancectl.TTYHello, slave)
	got, err := receivePTY(tramp, time.Second)
	if err != nil {
		t.Fatalf("receivePTY: %v", err)
	}
	defer got.Close()
	if rdevOf(t, got) != rdevOf(t, slave) {
		t.Errorf("received fd is not the slave that was sent")
	}
	if _, err := unix.IoctlGetTermios(int(got.Fd()), unix.TCGETS); err != nil {
		t.Errorf("received fd is not a tty: %v", err)
	}
	if flags, err := unix.FcntlInt(got.Fd(), unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC == 0 {
		t.Errorf("received fd is not close-on-exec (flags %d, %v): it would leak into the tenant beside its stdio", flags, err)
	}
	// The received fd writes to the same terminal the agent reads.
	if _, err := got.Write([]byte("hi\n")); err != nil {
		t.Fatal(err)
	}
	master.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 16)
	n, err := master.Read(buf)
	if err != nil || !strings.HasPrefix(string(buf[:n]), "hi") {
		t.Errorf("master read %q, %v", buf[:n], err)
	}
}

func TestReceivePTYRefusesAPlainFile(t *testing.T) {
	plain, err := os.Create(filepath.Join(t.TempDir(), "plain"))
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	master, _ := openPTY(t)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	// A pty slave opened O_PATH: its fstat is a Unix98 slave's (a
	// character device at major 136..143), but it is no open terminal and
	// TCGETS answers EBADF. Only the TCGETS verdict refuses it (Task 7's
	// M8).
	_, slave := openPTY(t)
	pfd, err := unix.Open(slave.Name(), unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("open %s O_PATH: %v", slave.Name(), err)
	}
	pathSlave := os.NewFile(uintptr(pfd), slave.Name()+" (O_PATH)")
	defer pathSlave.Close()
	var st unix.Stat_t
	if err := unix.Fstat(pfd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFCHR || unix.Major(uint64(st.Rdev)) < ptySlaveMajorFirst || unix.Major(uint64(st.Rdev)) > ptySlaveMajorLast {
		t.Fatalf("the O_PATH slave's fstat (%+v, %v) is not a pty slave's: the case would not reach TCGETS", st, err)
	}
	if _, err := unix.IoctlGetTermios(pfd, unix.TCGETS); !errors.Is(err, unix.EBADF) {
		t.Fatalf("TCGETS on the O_PATH slave: %v, want EBADF", err)
	}
	for name, f := range map[string]*os.File{
		"a regular file":                                   plain,
		"/dev/null (a char device, not a tty)":             devNull,
		"the pty master (a tty, not a slave)":              master,
		"a pipe":                                           r,
		"a pty slave opened O_PATH (TCGETS answers EBADF)": pathSlave,
	} {
		agent, tramp := socketPair(t)
		send(t, agent, instancectl.TTYHello, f)
		before := openFDs(t)
		got, err := receivePTY(tramp, time.Second)
		if !errors.Is(err, errNotAPTY) {
			t.Errorf("%s: got %v, %v; want errNotAPTY", name, got, err)
		}
		if after := openFDs(t); err != nil && after != before {
			t.Errorf("%s: %d fds open after the refusal, %d before: the received fd leaked", name, after, before)
		}
		if got != nil {
			got.Close()
		}
	}
}

func TestReceivePTYRefusesNoFdAndWrongHello(t *testing.T) {
	_, slave := openPTY(t)
	cases := map[string]func(agent *os.File){
		"the hello with no fd":    func(a *os.File) { send(t, a, instancectl.TTYHello) },
		"a wrong hello":           func(a *os.File) { send(t, a, "hello", slave) },
		"the hello and two fds":   func(a *os.File) { send(t, a, instancectl.TTYHello, slave, slave) },
		"the hello and three fds": func(a *os.File) { send(t, a, instancectl.TTYHello, slave, slave, slave) },
		"a longer hello":          func(a *os.File) { send(t, a, instancectl.TTYHello+"x", slave) },
		"a hello cut short":       func(a *os.File) { send(t, a, instancectl.TTYHello[:len(instancectl.TTYHello)-1], slave) },
		"the agent hangs up":      func(a *os.File) { a.Close() },
	}
	for name, do := range cases {
		agent, tramp := socketPair(t)
		do(agent)
		before := openFDs(t)
		got, err := receivePTY(tramp, time.Second)
		if !errors.Is(err, errNoTerminal) {
			t.Errorf("%s: got %v, %v; want errNoTerminal", name, got, err)
		}
		if after := openFDs(t); err != nil && after != before {
			t.Errorf("%s: %d fds open after the refusal, %d before: a received fd leaked", name, after, before)
		}
		if got != nil {
			got.Close()
		}
	}

	// Nothing within wait.
	_, tramp := socketPair(t)
	start := time.Now()
	got, err := receivePTY(tramp, 200*time.Millisecond)
	if !errors.Is(err, errNoTerminal) {
		t.Errorf("nothing sent: got %v, %v; want errNoTerminal", got, err)
	}
	if d := time.Since(start); d < 200*time.Millisecond || d > 5*time.Second {
		t.Errorf("nothing sent: returned after %v, want the wait (200ms)", d)
	}
}

// ptyCheck is receivePTY's verdict on what fstat and TCGETS said, apart
// so the shapes no unprivileged test can open are covered too.
func TestPTYCheckTakesOnlyAUnix98Slave(t *testing.T) {
	chr := func(major uint32) *unix.Stat_t {
		return &unix.Stat_t{Mode: unix.S_IFCHR | 0o620, Rdev: unix.Mkdev(major, 3)}
	}
	for _, major := range []uint32{136, 140, 143} {
		if err := ptyCheck(chr(major), nil); err != nil {
			t.Errorf("major %d slave refused: %v", major, err)
		}
	}
	bad := map[string]struct {
		st  *unix.Stat_t
		tty error
	}{
		"major 135":                   {chr(135), nil},
		"major 144":                   {chr(144), nil},
		"the ptmx (5)":                {chr(5), nil},
		"a block device at major 136": {&unix.Stat_t{Mode: unix.S_IFBLK | 0o660, Rdev: unix.Mkdev(136, 3)}, nil},
		"a regular file":              {&unix.Stat_t{Mode: unix.S_IFREG | 0o600}, nil},
		"a slave that refuses TCGETS": {chr(136), syscall.ENOTTY},
	}
	for name, c := range bad {
		if err := ptyCheck(c.st, c.tty); !errors.Is(err, errNotAPTY) {
			t.Errorf("%s: %v, want errNotAPTY", name, err)
		}
	}
}

// PF-9: instance-exec takes tty and --rootfs tty, and launches it through
// ttyLaunch; every other role keeps its launch.
func TestExecDispatchesTheTTYRoleToTTYLaunch(t *testing.T) {
	ptr := func(f func(string, []string, []string) error) uintptr { return reflect.ValueOf(f).Pointer() }
	for _, args := range [][]string{{"tty", "shop.example.com"}, {"--rootfs", "tty", "shop.example.com"}} {
		c, err := parseExecArgs(args)
		if err != nil || c.role != instancectl.RoleTTY || c.inst != "shop.example.com" || c.rootfs != (args[0] == "--rootfs") {
			t.Fatalf("parseExecArgs(%v) = %+v, %v", args, c, err)
		}
		if ptr(c.launcher()) != ptr(ttyLaunch) {
			t.Errorf("%v does not launch through ttyLaunch", args)
		}
	}
	for _, args := range [][]string{{"run", "shop.example.com"}, {"cmd", "shop.example.com"}, {"--rootfs", "cmd", "shop.example.com"}, {"--rootfs", "worker", "shop.example.com:jobs"}} {
		c, err := parseExecArgs(args)
		if err != nil {
			t.Fatal(err)
		}
		if ptr(c.launcher()) != ptr(scopedInit) {
			t.Errorf("%v does not launch through scopedInit", args)
		}
	}
	c, err := parseExecArgs([]string{"--claim-reservation", instancectl.ClaimExecSnapshot, "run", "shop.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if p := ptr(c.launcher()); p == ptr(scopedInit) || p == ptr(ttyLaunch) {
		t.Error("the claim launch lost its reservation")
	}
	// tty has no claim launch and no generation.
	if _, err := parseExecArgs([]string{"--claim-reservation", instancectl.ClaimExecSnapshot, "tty", "shop.example.com"}); err == nil {
		t.Error("instance-exec took a claim reservation for a tty")
	}
	if _, _, err := launchTarget(instancectl.RoleTTY, "shop.example.com:3"); err == nil {
		t.Error("a tty unit took a generation instance")
	}
}

// Both launches read the tty's own file, launch.tty.json.
func TestTTYLaunchReadsTheTTYLaunchFile(t *testing.T) {
	data := t.TempDir()
	host := "shop.example.com"
	dir := filepath.Join(data, "instances", host)
	writeLaunch(t, dir, instancectl.RoleTTY, instancectl.Launch{
		Schema: 1, Host: host, Argv: []string{"/opt/carlos/live/" + host, "console"},
	})
	var c captured
	if err := execLaunch(data, instancectl.RoleTTY, host, c.exec); err != nil {
		t.Fatalf("binary tty: %v", err)
	}
	if c.calls != 1 || !reflect.DeepEqual(c.argv, []string{"/opt/carlos/live/" + host, "console"}) {
		t.Errorf("binary tty exec = %+v", c)
	}
	if _, err := os.Stat(filepath.Join(dir, "launch.tty.json")); err != nil {
		t.Fatalf("launch file name: %v", err)
	}

	f := newRootfsExecFixture(t)
	f.tenant.Process = "console"
	writeLaunch(t, filepath.Join(f.dataDir, "instances", f.iid), instancectl.RoleTTY, f.tenant)
	root := goodRootLaunch(f)
	root.Process = "console"
	f.writeRoot(t, root)
	var r captured
	if err := execRootfsLaunch(f.dataDir, f.rootLaunch, instancectl.RoleTTY, f.iid, r.exec); err != nil {
		t.Fatalf("rootfs tty: %v", err)
	}
	if r.calls != 1 || r.argv0 != f.imagePath("app/serve") {
		t.Errorf("rootfs tty exec = %+v", r)
	}
}

// ttyHelper is the "tty-init" helper role (init_test.go's runHelper): the
// trampoline's tty launch, with the tenant's script in ieArgEnv and the
// handoff socket on stdin, unscoped (the scope has its own test).
func ttyHelper() int {
	err := ttyLaunchScoped("/bin/sh", []string{"sh", "-c", os.Getenv(ieArgEnv)}, os.Environ(), func() error { return nil })
	fmt.Println("tty-init:", err)
	return 71
}

// startTTYInit runs the tty trampoline in a child process (this test
// binary), hands it a fresh pty's slave over its stdin socket as the agent
// does, and returns the child, the master and the child's stdout.
func startTTYInit(t *testing.T, script string) (*exec.Cmd, *os.File, <-chan struct{}) {
	t.Helper()
	cmd, master, _, done := startTTYInitAgent(t, script)
	return cmd, master, done
}

// startTTYInitAgent is startTTYInit that also returns the agent's end of
// the handoff socket, still open.
func startTTYInitAgent(t *testing.T, script string) (*exec.Cmd, *os.File, *os.File, <-chan struct{}) {
	t.Helper()
	master, slave := openPTY(t)
	agent, tramp := socketPair(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self)
	cmd.Env = append(withRole("tty-init"), ieArgEnv+"="+script)
	cmd.Stdin = tramp
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// done closes once the child is reaped, so the test and the cleanup
	// can both wait on it.
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	})
	tramp.Close()
	send(t, agent, instancectl.TTYHello, slave)
	// The agent keeps only the master, as it will.
	slave.Close()
	return cmd, master, agent, done
}

// readUntil reads the master until want appears or d passes.
func readUntil(t *testing.T, master *os.File, want string, d time.Duration) string {
	t.Helper()
	master.SetReadDeadline(time.Now().Add(d))
	var b strings.Builder
	buf := make([]byte, 256)
	for !strings.Contains(b.String(), want) {
		n, err := master.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			t.Fatalf("reading the master for %q: %v (read %q)", want, err, b.String())
		}
	}
	return b.String()
}

func exitCodeWithin(t *testing.T, cmd *exec.Cmd, done <-chan struct{}, d time.Duration) int {
	t.Helper()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("the trampoline is still running after %v", d)
	}
	ws := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if ws.Signaled() {
		t.Fatalf("the trampoline died by %v", ws.Signal())
	}
	return ws.ExitStatus()
}

func TestTTYTenantOwnsTheTerminal(t *testing.T) {
	t.Run("session leader with the pty as its terminal", func(t *testing.T) {
		cmd, master, done := startTTYInit(t, `tty -s && ps -o pid= -o sid= -o pgid= -o tpgid= -p $$ && echo done`)
		out := readUntil(t, master, "done", 10*time.Second)
		var nums []int
		for _, line := range strings.Split(out, "\n") {
			f := strings.Fields(line)
			if len(f) != 4 {
				continue
			}
			nums = nums[:0]
			for _, s := range f {
				n, err := strconv.Atoi(s)
				if err != nil {
					break
				}
				nums = append(nums, n)
			}
			if len(nums) == 4 {
				break
			}
		}
		if len(nums) != 4 {
			t.Fatalf("no pid/sid/pgid/tpgid line in %q", out)
		}
		pid, sid, pgid, tpgid := nums[0], nums[1], nums[2], nums[3]
		if sid != pid {
			t.Errorf("tenant sid %d, pid %d: not a session leader", sid, pid)
		}
		if tpgid != pgid {
			t.Errorf("terminal's foreground group %d, tenant's group %d: the pty is not the tenant's terminal", tpgid, pgid)
		}
		if code := exitCodeWithin(t, cmd, done, 10*time.Second); code != 0 {
			t.Errorf("trampoline exit %d, want the tenant's 0", code)
		}
	})

	t.Run("Ctrl-C ends the tenant and Ctrl-Z cannot freeze it", func(t *testing.T) {
		cmd, master, done := startTTYInit(t, `echo ready; exec sleep 30`)
		readUntil(t, master, "ready", 10*time.Second)
		time.Sleep(200 * time.Millisecond) // past the exec of sleep
		// Ctrl-Z first: a stopped sleep would never see the Ctrl-C.
		if _, err := master.Write([]byte{0x1a}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(300 * time.Millisecond)
		if _, err := master.Write([]byte{0x03}); err != nil {
			t.Fatal(err)
		}
		if code := exitCodeWithin(t, cmd, done, 10*time.Second); code != 130 {
			t.Errorf("trampoline exit %d, want 130 (the tenant's SIGINT)", code)
		}
	})
}

// The trampoline keeps no copy of the pty: once the tenant has closed its
// side, the agent's master reads EIO while the trampoline still runs.
func TestTTYInitKeepsNoCopyOfThePTY(t *testing.T) {
	_, master, done := startTTYInit(t, `exec sleep 30 0<&- 1>&- 2>&-`)
	master.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 64)
	var err error
	for err == nil {
		_, err = master.Read(buf)
	}
	if !errors.Is(err, syscall.EIO) {
		t.Fatalf("master read: %v, want EIO once the tenant's side is gone", err)
	}
	select {
	case <-done:
		t.Fatal("the trampoline exited: the EIO proves nothing about its copy")
	default:
	}
}

// The trampoline closes the handoff socket once it has the terminal: the
// agent reads EOF on it while the tenant still runs.
func TestTTYLaunchClosesTheHandoffSocket(t *testing.T) {
	_, master, agent, done := startTTYInitAgent(t, `echo ready; exec sleep 30`)
	readUntil(t, master, "ready", 10*time.Second)
	fds := []unix.PollFd{{Fd: int32(agent.Fd()), Events: unix.POLLIN}}
	n, err := unix.Poll(fds, 5000)
	for err == unix.EINTR {
		n, err = unix.Poll(fds, 5000)
	}
	if err != nil || n != 1 {
		t.Fatalf("the handoff socket is still open with the tenant running (poll %d, %v)", n, err)
	}
	buf := make([]byte, 8)
	if got, err := unix.Read(int(agent.Fd()), buf); got != 0 || err != nil {
		t.Errorf("agent read %d, %v; want EOF", got, err)
	}
	select {
	case <-done:
		t.Fatal("the trampoline exited: the EOF proves nothing about the handoff")
	default:
	}
}

// A controlling terminal needs stdio, and stdio is three files: refused
// before anything is set up (scope is never reached).
func TestRunInitCheckedRefusesABadStdio(t *testing.T) {
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	errScope := errors.New("scope reached")
	for name, c := range map[string]struct {
		stdio []*os.File
		ctty  bool
	}{
		"ctty with the init's own stdio": {nil, true},
		"one file":                       {[]*os.File{devNull}, false},
		"four files":                     {[]*os.File{devNull, devNull, devNull, devNull}, true},
	} {
		reached := false
		err := runInitChecked("/bin/true", []string{"true"}, nil, c.stdio, c.ctty, func() error { reached = true; return errScope }, nil)
		if err == nil || errors.Is(err, errScope) || reached {
			t.Errorf("%s: %v (scope reached %t)", name, err, reached)
		}
	}
}
