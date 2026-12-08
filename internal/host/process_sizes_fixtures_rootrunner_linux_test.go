//go:build linux && rootrunner

package host

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/controlsock"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootfsimage"
	"github.com/carlosframework/platform/internal/version"
)

// Fixtures for the process-size witnesses (#1743, plan Task 4; spec rev 10
// §6.4, §6.6): one rootfs copy of shop on shop-a.example.com, its web as
// generation psGen and its worker sidekiq, both from one staged image, on
// the real control service with the real egress asserter, real units from
// the embedded rootfs templates run by systemd as the carlos user, and the
// real cgroup v2 files. The box is the rootfs witness's
// (interactive_rootrunner_linux_test.go, newIxrBox with rootfs): the three
// bind mounts, both probes run for real, the edge stand-in, plus the egress
// witnesses' target namespace (egressTargetNetns) for reach.
//
// The box is a fleet box: root's fleet gate is on, with the box's own
// MemTotal (C24: never faked), so a 4g worker needs a box whose fleet
// budget holds it, a t4g.large or larger. Every size the witnesses ask
// for is a 4g worker and an xlarge web: the box keeps room, and the worker
// allocates past its own cap, never the box's.
//
// Network: as the egress witnesses, only their own target namespace.

const (
	psHost    = egressTestHost // shop-a.example.com
	psApp     = "shop"
	psWorker  = "sidekiq"
	psVersion = "v1"
	psGen     = 1
	// psWebArg and psWorkerArg are the payloads' argv[1]: this binary as
	// /bin/witness in the image, run as web and as the worker.
	psWebArg    = "ps-web"
	psWorkerArg = "ps-worker"
	// psAllowed is the copy's egress allow; psDenied is the fixture's
	// second address, which nothing allows.
	psAllowed = "10.0.5.20"
	psDenied  = "10.0.5.21"
	// psWitness is where the image holds this binary.
	psWitness = "/bin/witness"
)

// psAcct is the copy's account (a valid sqid, so RouteAccount keeps it).
var psAcct = ixAcct

// psWebSocket is where web serves: the instance's run directory, bound at
// the same path inside the unit.
func psWebSocket() string { return filepath.Join(provision.InstanceRunDir(psHost), "ps-web.sock") }

// psWorkerSocket is the worker's command socket: its data directory, the
// instance's own, bound at the same path inside the unit.
func psWorkerSocket() string {
	return filepath.Join(provision.InstanceDir("/data", psHost), "ps-worker.sock")
}

// psSliceRow is one size row as `systemctl show` prints it on a slice,
// verbatim from the brief: the witnesses pin the numbers, not the code
// that derives them. psRowAgreesWithTable checks them against cgroup.Sizes.
type psSliceRow struct {
	name                       string
	max, high, swap            string
	cpuWeight, quota, ioWeight string
}

var (
	// psWorkerRow is the worker slice's: the worker's size, 4g.
	psWorkerRow = psSliceRow{name: "4g", max: "4294967296", high: "3865470561", swap: "4294967296", cpuWeight: "200", quota: "8s", ioWeight: "200"}
	// psCopyRow is the copy's slice's: web's size, xlarge.
	psCopyRow = psSliceRow{name: "xlarge", max: "2147483648", high: "1932735276", swap: "2147483648", cpuWeight: "200", quota: "4s", ioWeight: "200"}
)

// psSize is a size row's limit from cgroup.Sizes.
func psSize(t *testing.T, name string) cgroup.Limit {
	t.Helper()
	s, ok := cgroup.SizeByName(name)
	if !ok {
		t.Fatalf("cgroup.Sizes has no row %q", name)
	}
	return s.Limit
}

// psRowAgreesWithTable fails when the brief's numbers and cgroup.Sizes
// differ, so a change to either shows here before a slice is read.
func psRowAgreesWithTable(t *testing.T, row psSliceRow) {
	t.Helper()
	s, ok := cgroup.SizeByName(row.name)
	if !ok {
		t.Fatalf("cgroup.Sizes has no row %q", row.name)
	}
	max := strconv.FormatInt(s.Limit.MemoryMax, 10)
	want := psSliceRow{name: row.name, max: max, high: strconv.FormatInt(cgroup.HighOf(s.Limit.MemoryMax), 10), swap: max,
		cpuWeight: strconv.Itoa(s.Shares.CPUWeight), ioWeight: strconv.Itoa(s.Shares.IOWeight)}
	if s.Shares.CPUQuotaPercent%100 == 0 {
		want.quota = strconv.Itoa(s.Shares.CPUQuotaPercent/100) + "s"
	}
	if want != row {
		t.Fatalf("the brief's %s row %+v is not cgroup.Sizes' %+v", row.name, row, want)
	}
}

// The payloads, run before TestMain: ps-web <socket> serves HTTP on the
// unix socket (GET / answers "running", ?dial=<host:port> answers 204 when
// it connected and 403 when it did not); ps-worker <socket> answers one
// line per command on the unix socket: "dial <host:port>" ("reached" or
// "refused: <why>") and "alloc <bytes>" (allocates that much more, touches
// every page, keeps it, and answers "held <bytes>").
func init() {
	if len(os.Args) != 3 {
		return
	}
	switch os.Args[1] {
	case psWebArg:
		psWeb(os.Args[2])
	case psWorkerArg:
		psWorkerMain(os.Args[2])
	}
}

// psListen listens on a unix socket at path, replacing a stale socket a
// killed process left behind, and exits on any failure.
func psListen(path string) net.Listener {
	if st, err := os.Lstat(path); err == nil {
		if st.Mode()&os.ModeSocket == 0 || os.Remove(path) != nil {
			fmt.Fprintln(os.Stderr, "ps: stale path is not a removable socket:", path)
			os.Exit(1)
		}
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ps:", err)
		os.Exit(1)
	}
	return ln
}

func psWeb(socket string) {
	ln := psListen(socket)
	err := http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if target := r.URL.Query().Get("dial"); target != "" {
			c, err := net.DialTimeout("tcp", target, time.Second)
			if err != nil {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			c.Close()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Write([]byte("running"))
	}))
	fmt.Fprintln(os.Stderr, "ps-web:", err)
	os.Exit(1)
}

// psWorkerHeld is what the worker keeps of its allocations.
var (
	psWorkerMu   sync.Mutex
	psWorkerHeld int64
	psWorkerKeep [][]byte
)

// psAllocThreads is how many threads touch an allocation at once. The
// kernel's memory.high throttle sleeps the faulting thread, one at a time:
// a worker past its slice's MemoryHigh (90% of the cap) crawls on one
// thread, so the allocation is spread over many, as a busy worker's would
// be, to reach the cap in seconds rather than minutes. 128 locked threads
// and the runtime's own stay well under the unit's TasksMax=256.
const psAllocThreads = 128

func psWorkerMain(socket string) {
	runtime.GOMAXPROCS(psAllocThreads)
	ln := psListen(socket)
	for {
		c, err := ln.Accept()
		if err != nil {
			fmt.Fprintln(os.Stderr, "ps-worker:", err)
			os.Exit(1)
		}
		go psWorkerConn(c)
	}
}

func psWorkerConn(c net.Conn) {
	defer c.Close()
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		return
	}
	verb, arg, _ := strings.Cut(strings.TrimSpace(line), " ")
	switch verb {
	case "dial":
		d, err := net.DialTimeout("tcp", arg, time.Second)
		if err != nil {
			fmt.Fprintf(c, "refused: %v\n", err)
			return
		}
		d.Close()
		fmt.Fprintln(c, "reached")
	case "alloc":
		n, err := strconv.ParseInt(arg, 10, 64)
		if err != nil || n <= 0 {
			fmt.Fprintln(c, "bad alloc")
			return
		}
		fmt.Fprintf(c, "held %d\n", psAlloc(n))
	default:
		fmt.Fprintln(c, "unknown command")
	}
}

// psAlloc allocates n bytes more in psAllocThreads parts, each touched page
// by page from a thread of its own so it is resident, keeps them, and
// returns the bytes held.
func psAlloc(n int64) int64 {
	page := int64(os.Getpagesize())
	per := (n/psAllocThreads + page - 1) / page * page
	parts := make([][]byte, psAllocThreads)
	var wg sync.WaitGroup
	for i := range parts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runtime.LockOSThread() // never unlocked: the thread ends with the goroutine
			b := make([]byte, per)
			for j := int64(0); j < per; j += page {
				b[j] = 1
			}
			parts[i] = b
		}()
	}
	wg.Wait()
	psWorkerMu.Lock()
	defer psWorkerMu.Unlock()
	psWorkerKeep = append(psWorkerKeep, parts...)
	psWorkerHeld += per * psAllocThreads
	return psWorkerHeld
}

// psWorkerDo sends one command to the worker and returns its one-line
// answer.
func psWorkerDo(line string, within time.Duration) (string, error) {
	c, err := net.DialTimeout("unix", psWorkerSocket(), 2*time.Second)
	if err != nil {
		return "", err
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(within)); err != nil {
		return "", err
	}
	if _, err := fmt.Fprintf(c, "%s\n", line); err != nil {
		return "", err
	}
	reply, err := bufio.NewReader(c).ReadString('\n')
	return strings.TrimSpace(reply), err
}

// psUntil checks cond every 100 ms until it holds or within has passed,
// and reports whether it held. It waits on a ticker's channel.
func psUntil(within time.Duration, cond func() bool) bool {
	deadline := time.After(within)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if cond() {
			return true
		}
		select {
		case <-deadline:
			return cond()
		case <-tick.C:
		}
	}
}

// psInstallTemplates installs the rootfs generation and rootfs worker
// templates (UnitPrefixRootfsGen, UnitPrefixRootfsWorker) and the rootfs
// probe's unit from unitsFS, as the rootfs witness does (ixrInstallTemplate:
// the edge and mount dependencies dropped, everything else verbatim), and
// this test binary at /opt/carlos/carlos, the platform binary every
// template runs (instance-exec, instance-exit). The fixture root
// /opt/carlos must exist. Removed on cleanup.
func psInstallTemplates(t *testing.T) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(instancectl.SystemBinary, image, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{instancectl.UnitPrefixRootfsGen + ".service", instancectl.UnitPrefixRootfsWorker + ".service", instancectl.RootfsProbeUnit} {
		ixrInstallTemplate(t, name)
	}
	egressMustCtl(t, "daemon-reload")
}

// psStageImage stages shop's image as root's stage pass leaves it: a
// squashfs (read-only) holding this binary as /bin/witness, with the mount
// points every image needs, and the manifest beside it naming it for this
// box's platform with two processes, web and the worker sidekiq, both this
// binary (ps-web on psWebSocket, ps-worker on psWorkerSocket). The fixture
// root /opt/carlos must exist. It returns the identity a start names it by;
// the caller sets Process.
func psStageImage(t *testing.T) instancectl.StagedImage {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	acct := release.RouteAccount(registry.Route{Account: psAcct})
	staged := release.VersionPath("/opt/carlos", acct, psVersion, psApp)
	if err := os.MkdirAll(filepath.Dir(staged), 0o755); err != nil {
		t.Fatal(err)
	}
	var layer bytes.Buffer
	tw := tar.NewWriter(&layer)
	epoch := time.Unix(1, 0).UTC()
	for _, e := range []struct {
		name string
		mode int64
		body []byte
	}{
		{"bin/", 0o755, nil},
		{strings.TrimPrefix(psWitness, "/"), 0o755, binary},
	} {
		h := &tar.Header{Name: e.name, Mode: e.mode, ModTime: epoch, Typeflag: tar.TypeReg, Size: int64(len(e.body))}
		if strings.HasSuffix(e.name, "/") {
			h.Typeflag, h.Size = tar.TypeDir, 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(e.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	tree := rootfsimage.NewTree(t.TempDir())
	if err := tree.ApplyLayer(&layer); err != nil {
		t.Fatal(err)
	}
	if err := rootfsimage.AddMountPoints(tree); err != nil {
		t.Fatal(err)
	}
	out, err := os.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rootfsimage.WriteSquashfs(tree, out); err != nil {
		out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(staged)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	size, err := io.Copy(h, f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	digest := hex.EncodeToString(h.Sum(nil))
	env := map[string]string{"PATH": "/bin"}
	m := release.Manifest{Schema: 1, App: psApp, Version: psVersion, Kind: release.KindRootfs,
		Artifacts: map[string]release.Artifact{release.RootfsArtifactKey: {File: release.RootfsArtifactFile, SHA256: digest, Size: size}},
		Processes: map[string]release.Process{
			release.ProcessWeb: {Command: []string{psWitness, psWebArg, psWebSocket()}, Env: env, WorkingDir: "/"},
			psWorker:           {Command: []string{psWitness, psWorkerArg, psWorkerSocket()}, Env: env, WorkingDir: "/"},
		}}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(release.StagedManifestPath("/opt/carlos", acct, psVersion, psApp), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return instancectl.StagedImage{Path: staged, Version: psVersion, Digest: digest}
}

// psBox is a fleet box with one rootfs copy of shop: the real control
// service (instancectl.Server with the production pre-claim fields, the
// fleet gate on at the box's own MemTotal, and the real pre-claim egress
// asserter over a registry whose row for psHost carries the allow
// 10.0.5.20), served on a socket of the test's, with both probes passed.
type psBox struct {
	copySlice, workerSlice string
	webUnit, workerUnit    string
	targets                map[string]string
	reg                    *registry.Registry
	egress                 *instancectl.EgressAsserter
	client                 *instancectl.Client
	image                  instancectl.StagedImage

	// sweepFailures are the asserter's "egress: sweep:" and "failing for
	// N sweeps in a row" lines: a sweep that logs one did not do its work.
	sweepMu       sync.Mutex
	sweepFailures []string
}

// egressLogf is the asserter's Logf: the test's log, and every sweep
// failure line kept for wantNoSweepFailure.
func (b *psBox) egressLogf(t *testing.T) func(string, ...any) {
	return func(format string, args ...any) {
		line := fmt.Sprintf(format, args...)
		t.Log(line)
		if strings.HasPrefix(line, "egress: sweep:") || strings.Contains(line, "sweeps in a row") {
			b.sweepMu.Lock()
			b.sweepFailures = append(b.sweepFailures, line)
			b.sweepMu.Unlock()
		}
	}
}

// wantNoSweepFailure fails the test when the asserter has logged a sweep
// failure.
func (b *psBox) wantNoSweepFailure(t *testing.T, step string) {
	t.Helper()
	b.sweepMu.Lock()
	defer b.sweepMu.Unlock()
	if len(b.sweepFailures) != 0 {
		t.Fatalf("%s: the egress sweep failed: %q", step, b.sweepFailures)
	}
}

// newPsBox builds the box. It fails, never skips, without real root,
// systemd as PID 1, cgroup v2, at least 6 GiB, or a fleet budget that
// holds a 4g worker. On cleanup, in this order: the target namespace,
// the control service, both units stopped and their drop-ins removed,
// systemctl revert and stop of the worker slice and the copy's slice, then
// the rest of the box (the edge stand-in, the probes, the templates, the
// mounts and the fixture roots).
func newPsBox(t *testing.T) *psBox {
	t.Helper()
	egressRootPrereqs(t)
	psRowAgreesWithTable(t, psWorkerRow)
	psRowAgreesWithTable(t, psCopyRow)
	uid, gid := generationRunnerRegistryUser(t)
	t.Setenv("CARLOS_DATA_DIR", "/data") // instanceRegistryHostApp reads dataDir()
	b := &psBox{
		copySlice:   instancectl.SliceName(psHost),
		workerSlice: instancectl.WorkerSliceName(psHost, psWorker),
		webUnit:     instancectl.RootfsGenUnitName(psHost, psGen),
		workerUnit:  instancectl.WorkerUnitName(psHost, psWorker),
	}

	// The box's room (C24): its own MemTotal, as root's gate reads it.
	total, err := cgroup.ReadMemTotal("/proc/meminfo")
	if err != nil {
		t.Fatal("MemTotal:", err)
	}
	worker := psSize(t, psWorkerRow.name).MemoryMax
	if budget := cgroup.FleetMemoryBudget(total); total < 6<<30 || budget < worker {
		t.Fatalf("this box has MemTotal %d and a fleet budget of %d bytes; the witnesses need at least 6 GiB and a budget that holds a 4g worker (%d): run on a t4g.large or larger (C24)", total, budget, worker)
	}

	// Nothing of the copy is on the box yet.
	for _, u := range []string{b.webUnit, b.workerUnit, instancectl.RootfsProbeUnit} {
		if state := egressShow(t, u, "LoadState"); state != "not-found" {
			t.Fatal("unit already present", u, state)
		}
		for _, root := range []string{"/run/systemd/system", "/run/systemd/system.control", "/etc/systemd/system.control"} {
			if _, err := os.Lstat(filepath.Join(root, u+".d")); !errors.Is(err, fs.ErrNotExist) {
				t.Fatal("unit already has drop-ins", root, u, err)
			}
		}
	}
	for _, s := range []string{b.copySlice, b.workerSlice} {
		if _, err := os.Lstat(psSliceDir(s)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("slice's cgroup already exists", s, err)
		}
	}

	// Fixture roots: refused if present, removed last.
	for _, p := range []string{"/data", "/opt/carlos", "/run/carlos", controlsock.Dir, "/etc/carlos"} {
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatal("fixture root already exists", p, err)
		}
		t.Cleanup(func() {
			if err := os.RemoveAll(p); err != nil {
				t.Error(err)
			}
		})
	}
	psInstallTemplates(t)
	b.image = psStageImage(t)

	// The instance's directories and the logs directory, the carlos
	// user's, under the three bind mounts the rootfs gates ask for.
	if err := os.Chown("/data", uid, gid); err != nil {
		t.Fatal(err)
	}
	ixrMounts(t, uid, gid)
	for _, d := range []struct {
		path string
		mode fs.FileMode
	}{
		{filepath.Join(provision.SocketDir, "logs"), 0o700},
		{provision.InstanceDir("/data", psHost), 0o700},
		{provision.InstanceRunDir(psHost), 0o750 | fs.ModeSetgid},
	} {
		if err := os.MkdirAll(d.path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(os.Chown(d.path, uid, gid), os.Chmod(d.path, d.mode)); err != nil {
			t.Fatal(err)
		}
	}
	// The binary probe's unit and fixtures: the rootfs readiness needs
	// both probes passed.
	egressProbeFixture(t, uid, gid)
	egressMustCtl(t, "daemon-reload")
	// Both slices: refused if they carry drop-ins or an allow; stopped,
	// with their runtime drop-ins removed, after their units have stopped.
	egressSliceProperties(t, b.copySlice)
	egressSliceProperties(t, b.workerSlice)
	psEdgeStandIn(t)

	// The log sockets PID 1 connects each unit's output to.
	logs := &egressLogTail{}
	t.Cleanup(func() {
		if t.Failed() {
			logs.mu.Lock()
			t.Logf("tenant output:\n%s", logs.buf.String())
			logs.mu.Unlock()
		}
	})
	for _, sock := range []string{instancectl.GenLogSocket(psHost, psGen), instancectl.WorkerLogSocket(psHost, psWorker)} {
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go func() { io.Copy(logs.writer(filepath.Base(sock)), c); c.Close() }()
			}
		}()
	}

	// The copy's units and slices, before the rest of the box goes.
	t.Cleanup(func() { b.cleanup(t) })

	// The registry, written as the agent writes it: the rootfs row and
	// its allow.
	reg, err := openServiceRegistry("/data/registry.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	b.reg = reg
	if err := reg.Upsert(registry.Route{Host: psHost, Kind: "instance", Account: psAcct, App: psApp, Channel: "stable", Hibernate: true,
		Status: "ready", Provisioned: true, DBPath: provision.NestedDBPath("/data", psHost), Socket: provision.NestedSocket(psHost),
		Runtime: registry.RuntimeRootfsV1}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetPolicy(psHost, psAllowed, "", "", egressExpiry()); err != nil {
		t.Fatal(err)
	}

	// The tenant halves of the two launches, as the agent writes them.
	for name, process := range map[string]string{
		instancectl.GenLaunchFileName(psGen):       release.ProcessWeb,
		instancectl.WorkerLaunchFileName(psWorker): psWorker,
	} {
		raw, err := json.Marshal(instancectl.Launch{Schema: instancectl.LaunchSchemaRootfs, Host: psHost, Env: []string{},
			Runtime: registry.RuntimeRootfsV1, Process: process})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(provision.InstanceDir("/data", psHost), name), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// The production pre-claim asserter and the control service as
	// runWithClaim builds it on a pre-claim fleet box, minus the socket
	// activation, the probe loop and the disk floors.
	b.egress = newEgressAsserter(registryEgressSource("/data", time.Now), registryEgressHosts("/data"))
	b.egress.Logf = b.egressLogf(t)
	srv := &instancectl.Server{
		Systemctl: func(ctx context.Context, args ...string) (string, error) {
			out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
			return string(out), err
		},
		CgroupRoot:  "/sys/fs/cgroup",
		Logf:        t.Logf,
		ExeRoot:     filepath.Join(controlsock.Dir, "exe"),
		OptDir:      "/opt/carlos",
		HostApp:     instanceRegistryHostApp(nil),
		HostRuntime: instanceRegistryHostRuntime,
		DropInDir:   "/run/systemd/system",
		LocalAddrs:  instancectl.LocalAddresses,
		DataRoot:    "/data/instances",
		Egress:      b.egress,
		Fleet:       cgroup.FleetGate{Fleet: true, MemTotal: func() (int64, error) { return cgroup.ReadMemTotal("/proc/meminfo") }},
		Build:       version.Build,
		// The probe's production fields (runWithClaim's).
		ProbeOut:       egressProbeOut,
		FixtureOK:      instancectl.ProbeFixturesOK,
		ResolvConf:     "/etc/resolv.conf",
		ResolvedConf:   instancectl.ResolvedConf,
		ProbeImage:     instancectl.BuildProbeImage,
		ProbeImageFile: instancectl.ProbeImagePath,
		RootfsProbeOut: filepath.Join(controlsock.Dir, "rootfs-probe.out"),
	}
	b.client = egressServe(t, srv, filepath.Join(t.TempDir(), "control.sock"))

	// The probe loop's first pass, as the service runs it at start.
	pctx, pcancel := context.WithTimeout(t.Context(), 3*time.Minute)
	srv.RunProbe(pctx)
	pcancel()
	if rf, ready := srv.ReadyRootfs(); !ready {
		for _, l := range rf.Lines {
			t.Logf("rootfs probe: %s %s %s", l.Check, l.Verdict, l.Detail)
		}
		t.Fatalf("the rootfs probe did not pass on the runner\n%s\n%s", ixrJournal(egressProbeUnit), ixrJournal(instancectl.RootfsProbeUnit))
	}
	if ok, err := b.client.RootfsWorkerSlices(t.Context()); err != nil || !ok {
		t.Fatalf("the control service does not advertise worker slices: %v %v", ok, err)
	}
	// The target namespace once the probes have passed, as the egress
	// witnesses use it.
	b.targets = egressTargetNetns(t)
	return b
}

// cleanup stops both units and removes their drop-ins, then reverts and
// stops both slices (spec §6.6's means, by hand), so nothing of the copy
// outlives the test. It reports what it could not remove.
func (b *psBox) cleanup(t *testing.T) {
	for _, u := range []string{b.workerUnit, b.webUnit, instancectl.RootfsProbeUnit} {
		if out, _ := egressCtl("show", "-p", "LoadState", "--value", u); out != "not-found" {
			if out, err := egressCtl("stop", u); err != nil {
				t.Errorf("stop %s: %v: %s", u, err, out)
			}
		}
		egressCtl("reset-failed", u)
		for _, root := range []string{"/run/systemd/system", "/run/systemd/system.control"} {
			if err := os.RemoveAll(filepath.Join(root, u+".d")); err != nil {
				t.Error(err)
			}
		}
	}
	for _, s := range []string{b.workerSlice, b.copySlice} {
		if out, err := egressCtl("revert", s); err != nil {
			t.Logf("revert %s: %v: %s", s, err, out)
		}
		if _, err := os.Lstat(filepath.Join("/run/systemd/system.control", s+".d")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s's runtime drop-ins outlived systemctl revert: %v", s, err)
		}
		if out, _ := egressCtl("show", "-p", "ActiveState", "--value", s); out != "inactive" {
			if out, err := egressCtl("stop", s); err != nil {
				t.Errorf("stop %s: %v: %s", s, err, out)
			}
		}
		if _, err := os.Lstat(psSliceDir(s)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s's cgroup outlived its stop: %v", s, err)
		}
	}
	if out, err := egressCtl("daemon-reload"); err != nil {
		t.Errorf("daemon-reload: %v: %s", err, out)
	}
}

// psSliceDir is a host slice's cgroup directory.
func psSliceDir(slice string) string {
	return filepath.Join("/sys/fs/cgroup/carlos.slice", instancectl.InstancesSlice, slice)
}

// psOwnGroup is a unit's control group as systemd reports it, under slice.
func psOwnGroup(slice, unit string) string {
	return "/carlos.slice/" + instancectl.InstancesSlice + "/" + slice + "/" + unit
}

// startWeb starts web, generation psGen, at xlarge through POST /start and
// returns a client for it once it serves.
func (b *psBox) startWeb(t *testing.T) *http.Client {
	t.Helper()
	img := b.image
	img.Process = release.ProcessWeb
	if _, err := b.client.StartRootfs(t.Context(), psHost, psGen, psSize(t, psCopyRow.name).MemoryMax, img); err != nil {
		t.Fatalf("POST /start web: %v\n%s", err, ixrJournal(b.webUnit))
	}
	c := egressTenantClient(psWebSocket())
	egressServingBy(t, b.webUnit, c, time.Now().Add(30*time.Second))
	return c
}

// startCappedWorker starts sidekiq capped at 4g (worker_memory_max), with
// the copy at xlarge, and waits for its command socket.
func (b *psBox) startCappedWorker(t *testing.T) {
	t.Helper()
	img := b.image
	img.Process = psWorker
	resp, err := b.client.StartRootfsWorkerSized(t.Context(), psHost, psWorker, psSize(t, psCopyRow.name).MemoryMax, psSize(t, psWorkerRow.name).MemoryMax, img)
	if err != nil {
		t.Fatalf("POST /start sidekiq at 4g: %v\n%s", err, ixrJournal(b.workerUnit))
	}
	if resp.Slice != b.workerSlice {
		t.Fatalf("a capped start answered slice %q, want %q", resp.Slice, b.workerSlice)
	}
	b.workerServing(t)
}

// startUncappedWorker starts sidekiq with no process size and waits for
// its command socket.
func (b *psBox) startUncappedWorker(t *testing.T) instancectl.StartResponse {
	t.Helper()
	img := b.image
	img.Process = psWorker
	resp, err := b.client.StartRootfsWorker(t.Context(), psHost, psWorker, psSize(t, psCopyRow.name).MemoryMax, img)
	if err != nil {
		t.Fatalf("POST /start sidekiq, uncapped: %v\n%s", err, ixrJournal(b.workerUnit))
	}
	b.workerServing(t)
	return resp
}

// workerServing waits up to 30 s for the worker's command socket to take
// a connection.
func (b *psBox) workerServing(t *testing.T) {
	t.Helper()
	var last error
	if !psUntil(30*time.Second, func() bool {
		c, err := net.DialTimeout("unix", psWorkerSocket(), time.Second)
		if err != nil {
			last = err
			return false
		}
		c.Close()
		return true
	}) {
		t.Fatalf("%s did not take a connection on %s: %v\n%s", b.workerUnit, psWorkerSocket(), last, ixrJournal(b.workerUnit))
	}
}

// workerReaches asks the worker to dial addr (host:port).
func (b *psBox) workerReaches(t *testing.T, addr string) bool {
	t.Helper()
	reply, err := psWorkerDo("dial "+addr, 5*time.Second)
	if err != nil {
		t.Fatalf("worker dial %s: %v", addr, err)
	}
	switch {
	case reply == "reached":
		return true
	case strings.HasPrefix(reply, "refused: "):
		return false
	}
	t.Fatalf("worker dial %s answered %q", addr, reply)
	return false
}

// hostSlices is instancectl.HostSlices for the copy, as root reads it.
func (b *psBox) hostSlices(t *testing.T) []string {
	t.Helper()
	got, err := instancectl.HostSlices("/sys/fs/cgroup", psHost)
	if err != nil {
		t.Fatal("HostSlices:", err)
	}
	return got
}

// wantHostSlices fails unless HostSlices is want.
func (b *psBox) wantHostSlices(t *testing.T, step string, want ...string) {
	t.Helper()
	if got := b.hostSlices(t); !slices.Equal(got, want) {
		t.Fatalf("%s: HostSlices = %q, want %q", step, got, want)
	}
}

// psEdgeStandIn is the rootfs witness's edge stand-in (ixrEdgeStandIn: a
// transient carlos-edge.service with the edge's user, slice and
// delegation, running a sleep) with its process moved into its supervise
// leaf (cgroup.SuperviseLeaf), where the real agent puts itself
// (cgroup.Setup). carlos-edge.service is the unit the pre-claim egress
// rail reads as the agent's (agentUnit), and a process in the root of
// the agent's delegated subtree is "outside its own leaf": the rail then
// counts the box as not wholly nested and the registry source closes
// every allow (egress_rail_linux.go agentSubtreeOthers; root-runner run
// 1, both slices "" after a sweep). The probe's cgroup-ro check needs
// only the delegated cgroup.procs, which stays. It fails unless the rail
// finds nothing running outside the leaf.
func psEdgeStandIn(t *testing.T) {
	t.Helper()
	ixrEdgeStandIn(t)
	cg := egressShow(t, agentUnit, "ControlGroup")
	pid := egressShow(t, agentUnit, "MainPID")
	root := filepath.Join("/sys/fs/cgroup", strings.TrimPrefix(cg, "/"))
	leaf := filepath.Join(root, cgroup.SuperviseLeaf)
	if err := os.Mkdir(leaf, 0o755); err != nil {
		t.Fatal("the stand-in's supervise leaf:", err)
	}
	if err := os.WriteFile(filepath.Join(leaf, "cgroup.procs"), []byte(pid), 0o644); err != nil {
		t.Fatalf("move the stand-in (%s) into %s: %v", pid, leaf, err)
	}
	if reason, err := agentSubtreeOthers("/sys/fs/cgroup", cg); err != nil || reason != "" {
		t.Fatalf("the egress rail still counts the edge stand-in against the box: %q %v", reason, err)
	}
}

// wantEgressReport fails unless GET /egress reports the host's allow as
// want (bare addresses, sorted) with no state: the policy was read, the
// rail passed, and every slice of the copy holds it. A closed policy (the
// rail, an expiry) writes nothing and logs nothing; only the report says.
func (b *psBox) wantEgressReport(t *testing.T, step string, want ...string) {
	t.Helper()
	st, err := b.client.EgressStatus(t.Context())
	if err != nil {
		t.Fatal("GET /egress:", err)
	}
	rep := st.Hosts[psHost]
	if !slices.Equal(rep.Allowed, want) || rep.State != "" || len(rep.Refused) != 0 {
		t.Fatalf("%s: GET /egress for %s = %+v, want allowed %q and no state", step, psHost, rep, want)
	}
}

// wantAllow fails unless slice's IPAddressAllow, as systemd shows it, is
// exactly want (prefixes, in any order).
func (b *psBox) wantAllow(t *testing.T, step, slice string, want ...string) {
	t.Helper()
	got := strings.Fields(egressShow(t, slice, "IPAddressAllow"))
	slices.Sort(got)
	w := slices.Clone(want)
	slices.Sort(w)
	if !slices.Equal(got, w) {
		t.Fatalf("%s: %s IPAddressAllow = %q, want %q", step, slice, got, w)
	}
}

// psNoRuntimeDropInDir is nil when /run/systemd/system.control/<slice>.d
// does not exist; an empty directory is an error too, since a revert
// removes the directory, not only its files.
func psNoRuntimeDropInDir(slice string) error {
	dir := filepath.Join("/run/systemd/system.control", slice+".d")
	_, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s: %w", dir, err)
	}
	ents, _ := os.ReadDir(dir)
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return fmt.Errorf("%s exists, holding %q", dir, names)
}

// psNoSwap fails the test when the box has swap on: the worker slice's
// MemorySwapMax is its cap, so with swap the worker would page out rather
// than be OOM-killed at it.
func psNoSwap(t *testing.T) {
	t.Helper()
	raw, err := os.ReadFile("/proc/swaps")
	if err != nil {
		t.Fatal("/proc/swaps:", err)
	}
	if lines := strings.Split(strings.TrimSpace(string(raw)), "\n"); len(lines) > 1 {
		t.Fatalf("this box has swap on, which the OOM witness needs off:\n%s", raw)
	}
}

// psRuntimeDropIns lists the file names under
// /run/systemd/system.control/<slice>.d: what set-property --runtime left
// on the slice. Absent is nil.
func psRuntimeDropIns(t *testing.T, slice string) []string {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join("/run/systemd/system.control", slice+".d"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	slices.Sort(names)
	return names
}

// psCgroupFile reads a file of a slice's cgroup.
func psCgroupFile(t *testing.T, slice, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(psSliceDir(slice), name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(raw))
}

// psOOMKills is memory.events' oom_kill count for a slice: every OOM kill
// in its subtree.
func psOOMKills(t *testing.T, slice string) int {
	t.Helper()
	for _, line := range strings.Split(psCgroupFile(t, slice, "memory.events"), "\n") {
		if v, ok := strings.CutPrefix(line, "oom_kill "); ok {
			n, err := strconv.Atoi(v)
			if err != nil {
				t.Fatalf("%s memory.events oom_kill %q", slice, v)
			}
			return n
		}
	}
	t.Fatalf("%s memory.events has no oom_kill line", slice)
	return 0
}

// psMemoryDiag logs a slice's memory files, for a failing OOM witness.
func psMemoryDiag(t *testing.T, slice string) {
	t.Helper()
	for _, name := range []string{"memory.current", "memory.peak", "memory.max", "memory.high", "memory.swap.max", "memory.events", "memory.pressure"} {
		raw, err := os.ReadFile(filepath.Join(psSliceDir(slice), name))
		t.Logf("diag: %s %s: %q %v", slice, name, strings.TrimSpace(string(raw)), err)
	}
}
