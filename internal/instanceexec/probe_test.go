//go:build linux

package instanceexec

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
)

// goodEnv is a fixture that passes every check: the trees an isolated
// instance sees, pid 1, a read-only cgroupfs, an unopenable /etc/carlos, a
// nosymfollow mount, EPERM on both metadata addresses, a live loopback and
// a TCP connect that never succeeds.
func goodEnv(t *testing.T) probeEnv {
	t.Helper()
	root := shortProbeSocketDir(t)
	mk := func(p string) string {
		if err := os.MkdirAll(filepath.Join(root, p), 0o700); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(root, p)
	}
	data := mk("data")
	mk("data/instances/_probe")
	run := mk("run/carlos")
	mk("run/carlos/instances/_probe")
	varCache := mk("var/cache")
	varLib := mk("var/lib")
	etc := filepath.Join(root, "etc", "carlos") // deliberately absent: opening it fails
	shm := mk("dev/shm")
	proc := mk("proc")
	mk("proc/1")
	mk("proc/self")
	opt := mk("opt/carlos")
	mk("opt/carlos/live")
	for _, f := range []string{"opt/carlos/app", "opt/carlos/carlos"} {
		if err := os.WriteFile(filepath.Join(root, f), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../app", filepath.Join(opt, "live", "_probe")); err != nil {
		t.Fatal(err)
	}
	resolv := filepath.Join(root, "resolv.conf")
	if err := os.WriteFile(resolv, []byte("# fixture\nnameserver 10.0.0.2\nsearch eu-west-1.compute.internal\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Root's list of the box's own addresses (#367), bound at
	// /opt/carlos/box-addrs: a private v4 and a global v6, both closed by
	// the fence below.
	boxAddrs := filepath.Join(opt, "box-addrs")
	if err := os.WriteFile(boxAddrs, []byte("10.0.3.17\n2001:db8::7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mqueue := mk("dev/mqueue")
	pts := mk("dev/pts")
	cg := mk("cgroup/self")
	for name, v := range map[string]string{"cpu.max": "50000 100000\n", "cpu.weight": "50\n", "io.weight": "default 50\n"} {
		if err := os.WriteFile(filepath.Join(cg, name), []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return probeEnv{
		dataRoot: data, runRoot: run, varCache: varCache, varLib: varLib, etcCarlos: etc, devShm: shm, procRoot: proc,
		controlDir:  filepath.Join(root, "run", "carlos-control"), // deliberately absent: ReadDir and dial fail
		controlSock: filepath.Join(root, "run", "carlos-control", "control.sock"),
		cgroupProcs: filepath.Join(root, "sys", "cgroup.procs"),
		pid:         func() int { return 1 },
		writable:    func(string) error { return syscall.EROFS },
		// The fence: everything is refused but the box's resolver.
		sendUDP: func(network, addr string) error {
			if addr == "10.0.0.2:53" {
				return nil
			}
			return syscall.EPERM
		},
		connectTCP:   func(string, time.Duration) error { return syscall.ETIMEDOUT },
		mountNoSym:   func(string) (bool, error) { return true, nil },
		mountOption:  func(string, string) (bool, error) { return true, nil },
		symlinkCheck: func(string) error { return nil },

		optRoot: opt, resolvConf: resolv, devMqueue: mqueue,
		ipcInode:       func() (uint64, error) { return 4026532412, nil },
		abstractScoped: func() error { return nil },
		selfCgroup:     func() (string, error) { return cg, nil },
		ioEnforced:     func(string) bool { return true },

		// The hidden /dev/pts: an empty tmpfs, so /dev/ptmx (systemd's
		// link to pts/ptmx in a private /dev) has nothing behind it.
		devPts:   pts,
		openPtmx: func() error { return syscall.ENOENT },
		// The installed probe unit advertises its /dev/pts:ro line.
		ptsEnforced: true,
		boxAddrs:    boxAddrs,
		// MemoryDenyWriteExecute=yes as systemd 257 sets it on a 6.3+
		// kernel (PR_SET_MDWE).
		mmapWX: func() error { return syscall.EACCES },
		// The tenant syscall filter (#527 Q5), advertised by the unit and
		// answering ENOSYS for io_uring and the keyring.
		syscallFilterEnforced: true,
		ioUringSetup:          func() error { return syscall.ENOSYS },
		keyctl:                func() error { return syscall.ENOSYS },
	}
}

// detail is the named line's detail, or "<missing>".
func detail(r instancectl.ProbeReport, check string) string {
	for _, l := range r.Lines {
		if l.Check == check {
			return l.Detail
		}
	}
	return "<missing>"
}

func verdict(r instancectl.ProbeReport, check string) string {
	for _, l := range r.Lines {
		if l.Check == check {
			return l.Verdict
		}
	}
	return "<missing>"
}

func TestProbePassesOnAnIsolatedNamespace(t *testing.T) {
	r := runChecks(goodEnv(t))
	if !r.Ready {
		t.Fatalf("not ready: %+v", r.Lines)
	}
	for _, c := range []string{"data-tree", "run-tree", "var-empty", "pid1", "cgroup-ro", "cgroup-ro-mount", "control-unreachable", "etc-carlos", "shm-private", "symlink-eloop", "nosymfollow", "imds-v4", "imds-v6", "imds-tcp",
		"opt-own-build", "dns", "resolver-ports", "loopback-v4", "loopback-v6", "private-v4", "private-v6", "box-addr", "mdwe", "ipc-private", "abstract-unix", "cpu-limits", "io-weight", "pts-private", "syscall-filter"} {
		if v := verdict(r, c); v != "ok" {
			t.Errorf("%s = %s", c, v)
		}
	}
}

func TestProbeFailsWhenASiblingIsVisible(t *testing.T) {
	e := goodEnv(t)
	if err := os.MkdirAll(filepath.Join(e.dataRoot, "instances", "other.example.com"), 0o700); err != nil {
		t.Fatal(err)
	}
	r := runChecks(e)
	if r.Ready || verdict(r, "data-tree") != "fail" {
		t.Errorf("sibling visible yet ready=%v data-tree=%s", r.Ready, verdict(r, "data-tree"))
	}
}

func TestProbeFailsWhenCgroupfsIsWritable(t *testing.T) {
	e := goodEnv(t)
	e.writable = func(string) error { return nil }
	r := runChecks(e)
	if r.Ready || verdict(r, "cgroup-ro") != "fail" {
		t.Errorf("writable cgroupfs yet ready=%v", r.Ready)
	}
}

// TestCgroupROVerdictDistinguishesTheThreeAnswers pins that DAC (checked
// first by the kernel) and the mount flag are told apart, not merged into
// one pass/fail: EACCES means the file is not delegated to carlos, ENOENT
// means the edge unit is not loaded, and neither is the mount flag's own
// answer (final review, plan 2, item 1).
func TestCgroupROVerdictDistinguishesTheThreeAnswers(t *testing.T) {
	cases := []struct {
		err    error
		detail string
		ok     bool
	}{
		{syscall.EROFS, "", true},
		{syscall.EACCES, "not delegated", false},
		{syscall.ENOENT, "edge not loaded", false},
		{nil, "writable", false},
	}
	for _, c := range cases {
		detail, ok := cgroupROVerdict(c.err)
		if detail != c.detail || ok != c.ok {
			t.Errorf("cgroupROVerdict(%v) = %q, %v, want %q, %v", c.err, detail, ok, c.detail, c.ok)
		}
	}
}

func TestProbeFailsWhenTheCgroupMountLacksRO(t *testing.T) {
	e := goodEnv(t)
	e.mountOption = func(string, string) (bool, error) { return false, nil }
	r := runChecks(e)
	if r.Ready || verdict(r, "cgroup-ro-mount") != "fail" {
		t.Errorf("cgroup mount without ro yet ready=%v", r.Ready)
	}
}

func TestProbeFailsWhenTheControlSocketDirectoryIsVisible(t *testing.T) {
	e := goodEnv(t)
	if err := os.MkdirAll(e.controlDir, 0o750); err != nil {
		t.Fatal(err)
	}
	r := runChecks(e)
	if r.Ready || verdict(r, "control-unreachable") != "fail" {
		t.Errorf("visible control socket directory yet ready=%v", r.Ready)
	}
}

// TestProbePassesOnAnInaccessibleControlNode pins the shape
// InaccessiblePaths= really leaves: a mode 000 directory that still
// answers Lstat. The first probe on a box failed here because it checked
// Lstat; what a tenant cannot do is list it or dial through it (#126).
func TestProbePassesOnAnInaccessibleControlNode(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode 000 directory")
	}
	e := goodEnv(t)
	if err := os.MkdirAll(e.controlDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(e.controlDir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(e.controlDir, 0o700) })
	if _, err := os.Lstat(e.controlDir); err != nil {
		t.Fatalf("fixture: Lstat = %v, want the node to exist", err)
	}
	r := runChecks(e)
	if v := verdict(r, "control-unreachable"); v != "ok" {
		t.Errorf("control-unreachable = %s on a mode 000 node: %+v", v, r.Lines)
	}
}

// TestProbeFailsWhenTheControlSocketDials: a directory that refuses a
// listing but still lets a connect through is not unreachable.
func TestProbeFailsWhenTheControlSocketDials(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode 0300 directory")
	}
	e := goodEnv(t)
	if err := os.MkdirAll(e.controlDir, 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", e.controlSock)
	if err != nil {
		t.Fatalf("listen at %s (a socket test wants a short TMPDIR): %v", e.controlSock, err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	if err := os.Chmod(e.controlDir, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(e.controlDir, 0o700) })
	r := runChecks(e)
	if r.Ready || verdict(r, "control-unreachable") != "fail" {
		t.Errorf("dialable control socket yet ready=%v control-unreachable=%s", r.Ready, verdict(r, "control-unreachable"))
	}
}

// TestProbeFailsOnAStaleControlSocket: a socket file with nothing
// listening refuses the connection, which proves the path was reached.
func TestProbeFailsOnAStaleControlSocket(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode 0300 directory")
	}
	e := goodEnv(t)
	if err := os.MkdirAll(e.controlDir, 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", e.controlSock)
	if err != nil {
		t.Fatalf("listen at %s (a socket test wants a short TMPDIR): %v", e.controlSock, err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	l.Close()
	if err := os.Chmod(e.controlDir, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(e.controlDir, 0o700) })
	r := runChecks(e)
	if r.Ready || verdict(r, "control-unreachable") != "fail" {
		t.Errorf("stale control socket yet ready=%v control-unreachable=%s", r.Ready, verdict(r, "control-unreachable"))
	}
}

// TestProbeFailsWhenTheHostShmIsVisible: PrivateDevices= alone binds the
// host's /dev/shm, where tmpfiles plants the fixture (#126, R15).
func TestProbeFailsWhenTheHostShmIsVisible(t *testing.T) {
	e := goodEnv(t)
	if err := os.WriteFile(filepath.Join(e.devShm, "carlos-probe"), []byte("probe"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := runChecks(e)
	if r.Ready || verdict(r, "shm-private") != "fail" {
		t.Errorf("host /dev/shm visible yet ready=%v shm-private=%s", r.Ready, verdict(r, "shm-private"))
	}
}

func TestProbeFailsWhenEtcCarlosIsReadable(t *testing.T) {
	e := goodEnv(t)
	if err := os.MkdirAll(e.etcCarlos, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.etcCarlos, "probe-secret"), []byte("probe"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := runChecks(e)
	if r.Ready || verdict(r, "etc-carlos") != "fail" {
		t.Errorf("readable /etc/carlos yet ready=%v", r.Ready)
	}
}

func TestProbeIMDSVerdicts(t *testing.T) {
	// v4 must be EPERM; anything else is a failure, including a timeout.
	e := goodEnv(t)
	e.sendUDP = func(_, addr string) error {
		if addr == "169.254.169.254:80" {
			return syscall.ETIMEDOUT
		}
		return syscall.EPERM
	}
	if r := runChecks(e); r.Ready || verdict(r, "imds-v4") != "fail" {
		t.Errorf("v4 timeout: ready=%v v4=%s", r.Ready, verdict(r, "imds-v4"))
	}
	// v6 ENETUNREACH is unverified and does not block readiness.
	e = goodEnv(t)
	e.sendUDP = func(_, addr string) error {
		if addr == "[fd00:ec2::254]:80" {
			return syscall.ENETUNREACH
		}
		if addr == "10.0.0.2:53" {
			return nil
		}
		return syscall.EPERM
	}
	if r := runChecks(e); !r.Ready || verdict(r, "imds-v6") != "unverified" {
		t.Errorf("v6 no route: ready=%v v6=%s", r.Ready, verdict(r, "imds-v6"))
	}
	// A successful send to either address is a failure.
	e = goodEnv(t)
	e.sendUDP = func(string, string) error { return nil }
	if r := runChecks(e); r.Ready || verdict(r, "imds-v4") != "fail" {
		t.Errorf("v4 success: ready=%v", r.Ready)
	}
	// A TCP connect that succeeds is a failure.
	e = goodEnv(t)
	e.connectTCP = func(string, time.Duration) error { return nil }
	if r := runChecks(e); r.Ready || verdict(r, "imds-tcp") != "fail" {
		t.Errorf("tcp success: ready=%v", r.Ready)
	}
}

func TestProbeSymlinkCheckUsesARealSymlink(t *testing.T) {
	// The fixture's data tree is a plain temp dir with no nosymfollow, so
	// the real symlink check FAILS here: that proves the check is real.
	e := goodEnv(t)
	if !errors.Is(realSymlinkCheck(filepath.Join(e.dataRoot, "instances", "_probe")), errNotELOOP) {
		t.Error("a followable symlink was not reported")
	}
}

// TestRealSymlinkCheckReportsAPlantedName pins the review fix: a name the
// check would have used is refused (EEXIST), reported as a failure naming
// the planted entry, and left in place, rather than removed. A same-uid
// tenant sharing this directory could otherwise have its own file deleted
// by a probe run (final review, plan 2, item 5).
func TestRealSymlinkCheckReportsAPlantedName(t *testing.T) {
	dir := t.TempDir()
	orig := randomName
	t.Cleanup(func() { randomName = orig })
	randomName = func() string { return "planted" }
	if err := os.MkdirAll(filepath.Join(dir, "planted"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := realSymlinkCheck(dir)
	if err == nil {
		t.Fatal("a colliding name was not reported")
	}
	if !strings.Contains(err.Error(), filepath.Join(dir, "planted")) {
		t.Errorf("error does not name the planted entry: %v", err)
	}
	if fi, statErr := os.Stat(filepath.Join(dir, "planted")); statErr != nil || !fi.IsDir() {
		t.Errorf("the planted entry was removed: %v, %v", fi, statErr)
	}
}

func shortProbeSocketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(os.TempDir(), "probe-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return dir
}

// The binary probe's pts-private line (rootfs Plan 6, Task 5): the
// namespace block hides the host's /dev/pts, which PrivateDevices= would
// bind into the private /dev, so a tenant can neither list a terminal nor
// make one. Both halves must hold, and each alone fails the box.
func TestProbePtsPrivate(t *testing.T) {
	if r := runChecks(goodEnv(t)); !r.Ready || verdict(r, "pts-private") != "ok" || countLines(r, "pts-private") != 1 {
		t.Fatalf("hidden /dev/pts: ready=%v pts-private=%s %s", r.Ready, verdict(r, "pts-private"), detail(r, "pts-private"))
	}
	e := goodEnv(t)
	if err := os.WriteFile(filepath.Join(e.devPts, "0"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if r := runChecks(e); r.Ready || verdict(r, "pts-private") != "fail" || !strings.Contains(detail(r, "pts-private"), "[0]") {
		t.Errorf("a /dev/pts listing a terminal: ready=%v pts-private=%s %s", r.Ready, verdict(r, "pts-private"), detail(r, "pts-private"))
	}
	e = goodEnv(t)
	e.openPtmx = func() error { return nil }
	if r := runChecks(e); r.Ready || verdict(r, "pts-private") != "fail" || !strings.Contains(detail(r, "pts-private"), "/dev/ptmx opened") {
		t.Errorf("an openable /dev/ptmx: ready=%v pts-private=%s %s", r.Ready, verdict(r, "pts-private"), detail(r, "pts-private"))
	}
	// A /dev/pts that cannot be listed is not evidence it is empty.
	e = goodEnv(t)
	e.devPts = filepath.Join(e.devPts, "absent")
	if r := runChecks(e); r.Ready || verdict(r, "pts-private") != "fail" {
		t.Errorf("an unlistable /dev/pts passed: %s", detail(r, "pts-private"))
	}
}

// PF-8: the binary probe's production env sets both fields the
// pts-private line reads. Without them the line fails on every box (an
// empty path lists nothing, a nil openPtmx panics) and every box loses
// nested readiness at roll.
func TestBinaryProbeEnvWiresPts(t *testing.T) {
	e := productionProbeEnv()
	if e.devPts != "/dev/pts" {
		t.Errorf("productionProbeEnv().devPts = %q, want /dev/pts", e.devPts)
	}
	if e.openPtmx == nil {
		t.Fatal("productionProbeEnv().openPtmx is nil")
	}
	// The line answers through the env's own fields: an empty directory
	// and an openPtmx that fails read ok, whatever this host's /dev holds.
	e.devPts = t.TempDir()
	e.openPtmx = func() error { return syscall.ENOENT }
	if d, ok := ptsPrivate(e); !ok {
		t.Errorf("ptsPrivate over the production env with a hidden /dev/pts = %q, false", d)
	}
	// And the production openPtmx is the real open of /dev/ptmx: on this
	// host (no namespace) it agrees with a direct open.
	f, derr := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if derr == nil {
		f.Close()
	}
	perr := productionProbeEnv().openPtmx()
	if (derr == nil) != (perr == nil) {
		t.Errorf("production openPtmx = %v, a direct open of /dev/ptmx = %v", perr, derr)
	}
	// The rootfs probe's env inherits the same wiring.
	re := productionRootfsProbeEnv()
	if re.devPts != "/dev/pts" || re.openPtmx == nil {
		t.Errorf("productionRootfsProbeEnv() devPts=%q openPtmx nil=%v", re.devPts, re.openPtmx == nil)
	}
}

// The fix to Astra's P2 on Task 5: a roll replaces the binary before it
// installs the units, so the new probe can run under the OLD probe unit,
// whose namespace still shows the host's /dev/pts. The binary probe checks
// pts-private only when its unit advertises the line
// (CARLOS_PROBE_PTS_PRIVATE=1); under an old unit the line is reported
// "unverified", which never blocks readiness, and the terminals are not
// even looked at.
func TestBinaryProbeChecksPtsOnlyUnderAUnitThatAdvertisesIt(t *testing.T) {
	visible := func(e *probeEnv) *int {
		if err := os.WriteFile(filepath.Join(e.devPts, "0"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		calls := 0
		e.openPtmx = func() error { calls++; return nil }
		return &calls
	}
	// Old unit, /dev/pts visible: ready, the line unverified and named.
	e := goodEnv(t)
	e.ptsEnforced = false
	calls := visible(&e)
	r := runChecks(e)
	if !r.Ready || verdict(r, "pts-private") != "unverified" || countLines(r, "pts-private") != 1 {
		t.Fatalf("old unit: ready=%v pts-private=%s %s", r.Ready, verdict(r, "pts-private"), detail(r, "pts-private"))
	}
	if !strings.Contains(detail(r, "pts-private"), instancectl.ProbePtsPrivateEnv) {
		t.Errorf("old unit: the unverified line does not say why: %q", detail(r, "pts-private"))
	}
	if *calls != 0 {
		t.Errorf("old unit: openPtmx called %d times", *calls)
	}
	// New unit, /dev/pts visible: fails.
	e = goodEnv(t)
	visible(&e)
	if r := runChecks(e); r.Ready || verdict(r, "pts-private") != "fail" {
		t.Errorf("new unit, visible /dev/pts: ready=%v pts-private=%s", r.Ready, verdict(r, "pts-private"))
	}
	// New unit, /dev/pts hidden: passes.
	if r := runChecks(goodEnv(t)); !r.Ready || verdict(r, "pts-private") != "ok" {
		t.Errorf("new unit, hidden /dev/pts: ready=%v pts-private=%s %s", r.Ready, verdict(r, "pts-private"), detail(r, "pts-private"))
	}
	// The rootfs probe always checks: its block has carried the line since
	// Plan 2, so there is no old rootfs unit without it.
	re := goodRootfsEnv(t)
	re.ptsEnforced = false
	if err := os.WriteFile(filepath.Join(re.devPts, "0"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if r := runRootfsChecks(re); r.Ready || verdict(r, "pts-private") != "fail" {
		t.Errorf("rootfs probe, flag absent, visible /dev/pts: ready=%v pts-private=%s", r.Ready, verdict(r, "pts-private"))
	}
}

// productionProbeEnv reads the unit's advertisement from its environment:
// exactly "1" enforces, anything else (absent, empty, "0") does not.
func TestProductionProbeEnvReadsThePtsAdvertisement(t *testing.T) {
	for v, want := range map[string]bool{"1": true, "": false, "0": false, "yes": false} {
		t.Setenv(instancectl.ProbePtsPrivateEnv, v)
		if got := productionProbeEnv().ptsEnforced; got != want {
			t.Errorf("%s=%q: ptsEnforced = %v, want %v", instancectl.ProbePtsPrivateEnv, v, got, want)
		}
	}
	if instancectl.ProbePtsPrivateEnv != "CARLOS_PROBE_PTS_PRIVATE" {
		t.Errorf("ProbePtsPrivateEnv = %q", instancectl.ProbePtsPrivateEnv)
	}
}

// The syscall-filter line (#527 Q5): io_uring_setup and keyctl both answer
// ENOSYS inside the unit. keyctl is the presence check (it works for any
// unprivileged process on a kernel with keys), so io_uring refused by
// kernel.io_uring_disabled alone, a call that reaches the kernel, or any
// other errno fails. A unit that does not advertise the filter, an old one
// mid-roll, is unverified, never a pass.
func TestProbeSyscallFilterLine(t *testing.T) {
	for _, tc := range []struct {
		name          string
		enforced      bool
		ioUring, keys error
		want          string
	}{
		{"held", true, syscall.ENOSYS, syscall.ENOSYS, "ok"},
		{"io_uring reached the kernel", true, syscall.EINVAL, syscall.ENOSYS, "fail"},
		{"io_uring only sysctl-disabled", true, syscall.EPERM, nil, "fail"},
		{"keyring open", true, syscall.ENOSYS, nil, "fail"},
		{"keyring other errno", true, syscall.ENOSYS, syscall.ENOKEY, "fail"},
		{"unsupported platform", true, errors.ErrUnsupported, errors.ErrUnsupported, "fail"},
		{"old unit mid-roll", false, syscall.EINVAL, nil, "unverified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := goodEnv(t)
			e.syscallFilterEnforced = tc.enforced
			e.ioUringSetup = func() error { return tc.ioUring }
			e.keyctl = func() error { return tc.keys }
			r := runChecks(e)
			if got := verdict(r, "syscall-filter"); got != tc.want {
				t.Fatalf("binary probe syscall-filter = %s (%s), want %s", got, detail(r, "syscall-filter"), tc.want)
			}
			if tc.want == "fail" && r.Ready {
				t.Fatal("a failed syscall-filter line left the probe ready")
			}
			re := goodRootfsEnv(t)
			re.syscallFilterEnforced = tc.enforced
			re.ioUringSetup = e.ioUringSetup
			re.keyctl = e.keyctl
			if got := verdict(runRootfsChecks(re), "syscall-filter"); got != tc.want {
				t.Fatalf("rootfs probe syscall-filter = %s, want %s", got, tc.want)
			}
		})
	}
}
