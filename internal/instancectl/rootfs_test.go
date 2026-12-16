//go:build linux

package instancectl

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/version"
)

// The rootfs start path's fixture: a staged image and its root-written
// manifest sibling under a version store, a Server whose registry view says
// the host is a rootfs row, and a model of systemd behind fakeCtl.dynamic
// that hands out invocations on start, tracks each unit's ActiveState, and
// answers the post-start property show for any unit a test did not answer
// explicitly. Explicit fakeCtl.answers always win over the model.

const (
	rootfsHost = "shop.example.com"
	rootfsAcct = "acme"
	rootfsApp  = "shop"
	rootfsVer  = "v1"
)

// rootfsShared is what a restarted control service keeps: the directories
// on disk and systemd (the fake and its model).
type rootfsShared struct {
	opt, exe, dropins, cgroup, resolv string
	ctl                               *fakeCtl

	mu          sync.Mutex
	seq         int
	invocations map[string]string
	active      map[string]bool
	// loaded is, per unit, whether its jit drop-in existed at the last
	// daemon-reload; loadedModel makes MemoryDenyWriteExecute follow it
	// (f.loadedJIT) instead of the file on disk.
	loaded      map[string]bool
	loadedModel bool
}

type rootfsBox struct {
	t          *testing.T
	srv        *Server
	ctl        *fakeCtl
	ts         *httptest.Server
	host       string
	imagePath  string
	image      []byte
	digest     string
	resolvConf string
	manifest   release.Manifest
	shared     *rootfsShared
}

func rootfsFixture(t *testing.T) *rootfsBox {
	t.Helper()
	root := t.TempDir()
	sh := &rootfsShared{
		opt: filepath.Join(root, "opt"), exe: filepath.Join(root, "exe"), dropins: filepath.Join(root, "dropins"),
		cgroup: filepath.Join(root, "cgroup"), resolv: filepath.Join(root, "resolv.conf"),
		ctl:         &fakeCtl{answers: map[string]string{}, fail: map[string]error{}},
		invocations: map[string]string{}, active: map[string]bool{}, loaded: map[string]bool{},
	}
	for _, d := range []string{sh.exe, sh.dropins, sh.cgroup} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(sh.resolv, []byte("nameserver 10.0.0.2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newRootfsBox(t, sh)
	// The staged image and its root-written sibling.
	f.image = []byte("squashfs image of shop v1, a few bytes stand in for the real thing")
	f.imagePath = release.VersionPath(sh.opt, rootfsAcct, rootfsVer, rootfsApp)
	f.digest = writeStaged(t, f.imagePath, string(f.image))
	f.manifest = release.Manifest{Schema: 1, App: rootfsApp, Version: rootfsVer, Kind: release.KindRootfs,
		Artifacts: map[string]release.Artifact{release.RootfsArtifactKey: {File: release.RootfsArtifactFile, SHA256: f.digest, Size: int64(len(f.image))}},
		Processes: map[string]release.Process{
			release.ProcessWeb:     {Command: []string{"/app/serve"}, WorkingDir: "/app", Env: map[string]string{"PATH": "/app/bin:/usr/local/bundle/bin:/usr/bin", "RAILS_ENV": "production"}},
			"jobs":                 {Command: []string{"/app/jobs"}},
			release.ProcessRelease: {Command: []string{"/app/migrate"}, WorkingDir: "/app", Env: map[string]string{"PATH": "/app/bin:/usr/bin"}},
			release.ProcessConsole: {Command: []string{"/app/bin/rails", "console"}, WorkingDir: "/app", Env: map[string]string{"PATH": "/app/bin:/usr/bin"}},
		}}
	f.restageManifest(t, func(*release.Manifest) {})
	return f
}

// newRootfsFixture builds the Server over shared, as the first fixture does
// and as f.restart does for a restarted control service. The box platform
// is pinned to the one rootfs manifests name.
func newRootfsBox(t *testing.T, sh *rootfsShared) *rootfsBox {
	t.Helper()
	old := boxPlatform
	boxPlatform = func() string { return "linux-arm64" }
	t.Cleanup(func() { boxPlatform = old })
	f := &rootfsBox{t: t, ctl: sh.ctl, host: rootfsHost, shared: sh, resolvConf: "nameserver 10.0.0.2\n"}
	// The binary probe's output, as a passing run leaves it, so a test
	// that runs the probes reaches the rootfs one.
	probeOut := filepath.Join(t.TempDir(), "probe.out")
	if err := os.WriteFile(probeOut, []byte(`{"ready":true,"lines":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	probes := t.TempDir()
	f.srv = &Server{
		Systemctl:      sh.ctl.run,
		PeerOK:         func(net.Conn) error { return nil },
		CgroupRoot:     sh.cgroup,
		ProbeOut:       probeOut,
		ProbeImageFile: filepath.Join(probes, "probe", "rootfs.squashfs"),
		RootfsProbeOut: filepath.Join(probes, "rootfs-probe.out"),
		FixtureOK:      func() error { return nil },
		ProbeEvery:     time.Hour,
		Logf:           t.Logf,
		Build:          version.Build,
		ExeRoot:        sh.exe,
		OptDir:         sh.opt,
		DropInDir:      sh.dropins,
		ControlDir:     filepath.Join(filepath.Dir(sh.cgroup), "system.control"),
		ResolvConf:     sh.resolv,
		HostApp: func(host string) (string, string, error) {
			if host != rootfsHost {
				return "", "", errors.New("no such route")
			}
			return rootfsAcct, rootfsApp, nil
		},
		HostRuntime: func(host string) (string, error) {
			if host != rootfsHost {
				return "", errors.New("no such route")
			}
			return registry.RuntimeRootfsV1, nil
		},
		LocalAddrs: func() ([]netip.Prefix, error) { return []netip.Prefix{netip.MustParsePrefix("172.31.7.19/32")}, nil },
	}
	f.srv.cmdPollEvery, f.srv.cmdWaitBound, f.srv.cmdStartBound = 5*time.Millisecond, 300*time.Millisecond, 300*time.Millisecond
	f.srv.cgroupWaitBudget = time.Second
	// Both probes have passed on this boot.
	f.srv.mu.Lock()
	f.srv.report, f.srv.probed = ProbeReport{Ready: true, Lines: []VerdictLine{{Check: "pid1", Verdict: "ok"}}}, true
	f.srv.mu.Unlock()
	f.srv.setRootfsReport(ProbeReport{Ready: true, Lines: []VerdictLine{{Check: "root-image", Verdict: "ok"}}})
	sh.ctl.mu.Lock()
	sh.ctl.dynamic = f.model
	sh.ctl.mu.Unlock()
	f.ts = httptest.NewServer(f.srv.Handler())
	t.Cleanup(f.ts.Close)
	return f
}

// restart is a new control service over the same disk and the same
// systemd: it knows nothing of the reloads the old one did.
func (f *rootfsBox) restart(t *testing.T) *rootfsBox {
	t.Helper()
	n := newRootfsBox(t, f.shared)
	n.image, n.imagePath, n.digest, n.manifest = f.image, f.imagePath, f.digest, f.manifest
	return n
}

// model is the fixture's systemd. It defers to an explicit answer when a
// test set one for the exact call.
func (f *rootfsBox) model(args []string) (string, bool) {
	line := strings.Join(args, " ")
	if f.ctl.hasAnswer(line) {
		return "", false
	}
	sh := f.shared
	sh.mu.Lock()
	defer sh.mu.Unlock()
	unit := args[len(args)-1]
	switch {
	case args[0] == "start":
		sh.seq++
		sh.invocations[unit] = fmt.Sprintf("%032x", sh.seq)
		sh.active[unit] = true
		return "", true
	case args[0] == "stop":
		sh.active[unit] = false
		return "", true
	case args[0] == "daemon-reload":
		entries, _ := os.ReadDir(sh.dropins)
		for _, e := range entries {
			u, ok := strings.CutSuffix(e.Name(), ".d")
			if !ok {
				continue
			}
			_, err := os.Stat(filepath.Join(sh.dropins, e.Name(), JITDropInName))
			sh.loaded[u] = err == nil
		}
		return "", true
	case strings.HasPrefix(line, "show -p InvocationID --value "):
		return sh.invocations[unit] + "\n", true
	case strings.HasPrefix(line, "show -p ActiveState --value "):
		if sh.active[unit] {
			return "active\n", true
		}
		return "inactive\n", true
	case strings.HasPrefix(line, rootfsPostStartShow+" "):
		return "InvocationID=" + sh.invocations[unit] + "\nSlice=" + SliceName(f.host) + "\nControlGroup=/carlos.slice/carlos-instances.slice/" + SliceName(f.host) + "/" + unit + "\nMemoryDenyWriteExecute=" + f.mdweLocked(unit) + "\n", true
	case strings.HasPrefix(line, rootfsViewShow+" "):
		unit = args[len(args)-2]
		return rootfsViewAnswer(f.host, unit, true), true
	}
	return "", false
}

// mdweLocked is the model's effective MemoryDenyWriteExecute for unit: with
// loadedModel, what the unit was loaded with at the last daemon-reload
// (systemd.unit(5)); otherwise the file on disk right now.
func (f *rootfsBox) mdweLocked(unit string) string {
	var jit bool
	if f.shared.loadedModel {
		jit = f.shared.loaded[unit]
	} else {
		_, err := os.Stat(filepath.Join(f.shared.dropins, unit+".d", JITDropInName))
		jit = err == nil
	}
	if jit {
		return "no"
	}
	return "yes"
}

// loadedJIT switches the model to systemd's real rule: a loaded unit's
// configuration changes only on daemon-reload.
func (f *rootfsBox) loadedJIT(t *testing.T) {
	t.Helper()
	f.shared.mu.Lock()
	f.shared.loadedModel = true
	f.shared.mu.Unlock()
}

// rootfsViewAnswer is systemd's answer to the rootfsView show for a gen or
// worker unit: the unit's block, then the host slice's (which carries no
// tier, so tierSet is false). applied gives the slice and the RootImage the
// drop-in names and NeedDaemonReload=no; otherwise the unit sits in -.slice.
func rootfsViewAnswer(host, unit string, applied bool) string {
	max := strconv.FormatInt(cgroup.TierChildren.MemoryMax, 10)
	high := strconv.FormatInt(cgroup.HighOf(cgroup.TierChildren.MemoryMax), 10)
	tier := "MemoryMax=" + max + "\nMemoryHigh=" + high + "\nMemorySwapMax=" + max + "\n"
	block := "Slice=-.slice\nRootImage=\nNeedDaemonReload=yes\n" + tier
	if applied {
		block = "Slice=" + SliceName(host) + "\nRootImage=" + rootImageOf(unit) + "\nNeedDaemonReload=no\n" + tier
	}
	return block + "\nSlice=carlos-instances.slice\nNeedDaemonReload=no\nMemoryMax=infinity\nMemoryHigh=infinity\nMemorySwapMax=infinity\nCPUWeight=100\nCPUQuotaPerSecUSec=infinity\nIOWeight=100\n"
}

// rootImageOf is the RootImage= a gen or worker drop-in writes for unit.
func rootImageOf(unit string) string {
	if esc, n, ok := ParseRootfsGenUnitName(unit); ok {
		iid, _ := Unescape(esc)
		return "/run/carlos-control/exe/" + GenKeyOf(iid, n) + "/rootfs/run/image"
	}
	if esc, name, ok := ParseWorkerUnitName(unit); ok {
		iid, _ := Unescape(esc)
		return "/run/carlos-control/exe/" + WorkerKeyOf(iid, name) + "/rootfs/worker/image"
	}
	return ""
}

// do issues one request to the real handler. A query key "_argv" is the
// JSON body a /cmd carries (cmdQuery puts it there).
func (f *rootfsBox) do(t *testing.T, method, path string, q url.Values) (int, string) {
	t.Helper()
	var body io.Reader
	if q != nil {
		if argv := q.Get("_argv"); argv != "" {
			body = strings.NewReader(argv)
			q = cloneValues(q)
			q.Del("_argv")
		}
	}
	u := f.ts.URL + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequest(method, u, body)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := f.ts.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(b))
}

func (f *rootfsBox) post(t *testing.T, path string, q url.Values) (int, string) {
	t.Helper()
	return f.do(t, http.MethodPost, path, q)
}

func (f *rootfsBox) get(t *testing.T, path string, q url.Values, out any) int {
	t.Helper()
	status, body := f.do(t, http.MethodGet, path, q)
	if out != nil && status == 200 {
		if err := json.Unmarshal([]byte(body), out); err != nil {
			t.Fatalf("GET %s: %v: %s", path, err, body)
		}
	}
	return status
}

func cloneValues(q url.Values) url.Values {
	out := url.Values{}
	for k, v := range q {
		out[k] = append([]string(nil), v...)
	}
	return out
}

// client is the agent-side Client dialled at the fixture's server.
func (f *rootfsBox) client(t *testing.T) *Client {
	t.Helper()
	addr := f.ts.Listener.Addr().String()
	return &Client{Path: addr, Dial: func(ctx context.Context, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}}
}

func (f *rootfsBox) img(process string) StagedImage {
	return StagedImage{Path: f.imagePath, Version: rootfsVer, Digest: f.digest, Process: process}
}

func (f *rootfsBox) startQuery(role Role, process string, gen uint64) url.Values {
	q := url.Values{"host": {f.host}, "role": {string(role)}, "memory_max": {strconv.FormatInt(cgroup.TierChildren.MemoryMax, 10)},
		"runtime": {"rootfs"}, "image": {f.imagePath}, "version": {rootfsVer}, "digest": {f.digest}, "process": {process}}
	if gen > 0 {
		q.Set("gen", strconv.FormatUint(gen, 10))
	}
	return q
}

func (f *rootfsBox) cmdQuery(process string, argv []string) url.Values {
	q := url.Values{"host": {f.host}, "memory_max": {strconv.FormatInt(cgroup.TierChildren.MemoryMax, 10)},
		"runtime": {"rootfs"}, "image": {f.imagePath}, "version": {rootfsVer}, "digest": {f.digest}}
	if process != "" {
		q.Set("process", process)
	}
	if argv != nil {
		b, _ := json.Marshal(map[string]any{"argv": argv})
		q.Set("_argv", string(b))
	}
	return q
}

// restageManifest writes the staged sibling from a mutated copy of the
// fixture's manifest, as root's adopt pass staged it.
func (f *rootfsBox) restageManifest(t *testing.T, mut func(m *release.Manifest)) {
	t.Helper()
	raw, _ := json.Marshal(f.manifest)
	var m release.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	mut(&m)
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := release.StageManifest(f.shared.opt, rootfsAcct, rootfsVer, rootfsApp, raw); err != nil {
		t.Fatal(err)
	}
}

// symlinkVersionDir puts a symlink on the image's path: versions/v1 becomes
// a link to the moved directory.
func (f *rootfsBox) symlinkVersionDir(t *testing.T) {
	t.Helper()
	dir := filepath.Join(f.shared.opt, "versions", rootfsVer)
	if err := os.Rename(dir, dir+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir+".real", dir); err != nil {
		t.Fatal(err)
	}
}

// rewriteImage replaces the image's bytes in place (same inode and size)
// and moves its mtime on, so only the cache's mtime check can see it.
func (f *rootfsBox) rewriteImage(t *testing.T, data []byte) {
	t.Helper()
	if err := os.WriteFile(f.imagePath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(f.imagePath, later, later); err != nil {
		t.Fatal(err)
	}
}

// countReads returns a reader of how many times the image has been hashed
// since this call.
func (f *rootfsBox) countReads(t *testing.T) func() int {
	t.Helper()
	before := f.srv.imageDigests.hashed()
	return func() int { return f.srv.imageDigests.hashed() - before }
}

func (f *rootfsBox) readLaunch(t *testing.T, dir string) RootfsLaunch {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, RootfsExeLaunch))
	if err != nil {
		t.Fatalf("launch.json: %v", err)
	}
	var l RootfsLaunch
	if err := json.Unmarshal(raw, &l); err != nil {
		t.Fatalf("launch.json: %v: %s", err, raw)
	}
	return l
}

// populate writes the host slice's cgroup.events as slicePopulated reads it.
func (f *rootfsBox) populate(t *testing.T, populated bool) {
	t.Helper()
	ev := filepath.Join(f.srv.CgroupRoot, parentSlices, SliceName(f.host), "cgroup.events")
	if err := os.MkdirAll(filepath.Dir(ev), 0o755); err != nil {
		t.Fatal(err)
	}
	v := "populated 0\nfrozen 0\n"
	if populated {
		v = "populated 1\nfrozen 0\n"
	}
	if err := os.WriteFile(ev, []byte(v), 0o644); err != nil {
		t.Fatal(err)
	}
}

// warm makes one successful run start, so the reload a fresh Server owes
// is behind us, and forgets the calls it made.
func (f *rootfsBox) warm(t *testing.T) {
	t.Helper()
	if status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0)); status != 200 {
		t.Fatalf("warm start: %d %s", status, body)
	}
	f.ctl.mustHaveCall(t, "daemon-reload")
	f.ctl.reset()
}

// answerView answers the rootfsView show for unit explicitly.
func (f *rootfsBox) answerView(t *testing.T, unit string, applied bool) {
	t.Helper()
	f.ctl.set(rootfsViewShow+" "+unit+" "+SliceName(f.host), rootfsViewAnswer(f.host, unit, applied))
}

func (f *rootfsBox) plantJITDropIn(t *testing.T, unit string) {
	t.Helper()
	dir := filepath.Join(f.srv.DropInDir, unit+".d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, JITDropInName), []byte(JITDropIn), 0o644); err != nil {
		t.Fatal(err)
	}
}

// answerStart answers one role's start path reads explicitly: the view
// show for a gen or worker (applied) and the post-start show, with
// MemoryDenyWriteExecute=no when jit.
func (f *rootfsBox) answerStart(t *testing.T, unit string, jit bool) {
	t.Helper()
	if rootImageOf(unit) != "" {
		f.answerView(t, unit, true)
	}
	mdwe := "yes"
	if jit {
		mdwe = "no"
	}
	f.ctl.set(rootfsPostStartShow+" "+unit, "InvocationID="+strings.Repeat("ab", 16)+"\nSlice="+SliceName(f.host)+"\nControlGroup=/carlos.slice/carlos-instances.slice/"+SliceName(f.host)+"/"+unit+"\nMemoryDenyWriteExecute="+mdwe+"\n")
}

func (f *rootfsBox) unitFor(role string) string {
	switch role {
	case "gen":
		return RootfsGenUnitName(f.host, 2)
	case "worker":
		return WorkerUnitName(f.host, "jobs")
	case "cmd":
		return RootfsUnitName(RoleCmd, f.host)
	case "tty":
		return RootfsUnitName(RoleTTY, f.host)
	}
	return RootfsUnitName(RoleRun, f.host)
}

func (f *rootfsBox) keyFor(role string) string {
	switch role {
	case "gen":
		return GenKey(f.host, 2)
	case "worker":
		return WorkerKey(f.host, "jobs")
	}
	return provision.InstanceID(f.host)
}

func roleOf(role string) Role {
	switch role {
	case "worker":
		return RoleWorker
	case "cmd":
		return RoleCmd
	case "tty":
		return RoleTTY
	}
	return RoleRun
}

func (f *rootfsBox) startRole(t *testing.T, role string) (int, string) {
	t.Helper()
	switch role {
	case "gen":
		return f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 2))
	case "worker":
		q := f.startQuery(RoleWorker, "jobs", 0)
		q.Set("worker", "jobs")
		return f.post(t, "/start", q)
	case "cmd":
		return f.post(t, "/cmd", f.cmdQuery("release", nil))
	case "tty":
		return f.post(t, "/tty", f.cmdQuery(release.ProcessConsole, nil))
	}
	return f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0))
}

func (f *rootfsBox) stopRole(t *testing.T, role string) (int, string) {
	t.Helper()
	q := url.Values{"host": {f.host}, "runtime": {"rootfs"}, "role": {string(roleOf(role))}}
	switch role {
	case "gen":
		q.Set("gen", "2")
	case "worker":
		q.Set("worker", "jobs")
	}
	return f.post(t, "/stop", q)
}

// tmpFile is a new file holding content.
func (f *rootfsBox) tmpFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "out")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// verdictOf is the named line's verdict in rep, or "".
func verdictOf(rep ProbeReport, check string) string {
	for _, l := range rep.Lines {
		if l.Check == check {
			return l.Verdict
		}
	}
	return ""
}

// The fake's assertions over its recorded calls, by leading prefix.

func (f *fakeCtl) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeCtl) mustHaveCall(t *testing.T, prefix string) {
	t.Helper()
	if !ctlCalled(f, prefix) {
		t.Errorf("no systemctl call starts with %q:\n%s", prefix, f.joined())
	}
}

func (f *fakeCtl) mustNotHaveCall(t *testing.T, prefix string) {
	t.Helper()
	if ctlCalled(f, prefix) {
		t.Errorf("a systemctl call starts with %q:\n%s", prefix, f.joined())
	}
}

func (f *fakeCtl) mustHaveCallsInOrder(t *testing.T, prefixes ...string) {
	t.Helper()
	f.mustHaveCallsInOrderFrom(t, 0, prefixes...)
}

// mustHaveCallsInOrderFrom finds each prefix after the one before it, over
// calls[from:].
func (f *fakeCtl) mustHaveCallsInOrderFrom(t *testing.T, from int, prefixes ...string) {
	t.Helper()
	calls := f.snapshot()
	if from > len(calls) {
		from = len(calls)
	}
	calls = calls[from:]
	i := 0
	for _, p := range prefixes {
		for i < len(calls) && !strings.HasPrefix(calls[i], p) {
			i++
		}
		if i == len(calls) {
			t.Errorf("calls from %d lack %q in order %v:\n%s", from, p, prefixes, strings.Join(calls, "\n"))
			return
		}
		i++
	}
}

func (f *fakeCtl) mustNotHaveCallFrom(t *testing.T, from int, prefix string) {
	t.Helper()
	calls := f.snapshot()
	if from > len(calls) {
		from = len(calls)
	}
	for _, c := range calls[from:] {
		if strings.HasPrefix(c, prefix) {
			t.Errorf("a systemctl call after %d starts with %q:\n%s", from, prefix, strings.Join(calls, "\n"))
			return
		}
	}
}

func (f *fakeCtl) callCount() int { return len(f.snapshot()) }

func TestRootfsStartLaysOutRootsLaunchAndStartsTheRootfsUnit(t *testing.T) {
	f := rootfsFixture(t)
	status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0))
	if status != 200 {
		t.Fatalf("start: %d %s", status, body)
	}
	unit := RootfsUnitName(RoleRun, f.host)
	f.ctl.mustHaveCall(t, "start "+unit)
	f.ctl.mustNotHaveCall(t, "start "+UnitName(RoleRun, f.host))
	f.ctl.mustHaveCallsInOrder(t, "start "+unit, rootfsPostStartShow+" "+unit)
	var resp StartResponse
	if err := json.Unmarshal([]byte(body), &resp); err != nil || len(resp.InvocationID) != 32 {
		t.Errorf("response %s: %v", body, err)
	}
	dir := RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleRun)
	if target, err := os.Readlink(filepath.Join(dir, RootfsExeImage)); err != nil || target != f.imagePath {
		t.Errorf("image link = %q, %v", target, err)
	}
	l := f.readLaunch(t, dir)
	if l.Schema != RootfsLaunchSchema || l.Host != f.host || l.Process != release.ProcessWeb || !reflect.DeepEqual(l.Argv, []string{"/app/serve"}) || l.Version != rootfsVer || !strings.EqualFold(l.Digest, f.digest) || l.WorkingDir != "/app" || l.Env["RAILS_ENV"] != "production" || l.JIT {
		t.Errorf("launch = %+v", l)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, RootfsExeResolv)); string(b) != f.resolvConf {
		t.Errorf("resolv.conf copy = %q", b)
	}
	if fi, _ := os.Stat(filepath.Join(dir, RootfsExeLaunch)); fi.Mode().Perm() != 0o644 {
		t.Errorf("launch.json mode %o", fi.Mode().Perm())
	}
	// A run unit is a template unit: no generation drop-in, and no jit one
	// for a release that declares none.
	if entries, err := os.ReadDir(filepath.Join(f.srv.DropInDir, unit+".d")); err == nil && len(entries) > 0 {
		t.Errorf("a run start wrote drop-ins: %v", entries)
	}
}

// C4: the command comes from the root-written staged manifest and nowhere
// else. A process the manifest does not declare, a manifest that is not a
// rootfs one, an image whose digest is not the manifest's, a path that is
// not the host's own staged copy, and a row that is not a rootfs row are
// each refused with 403 before anything is laid out or started.
func TestRootfsStartRefusals(t *testing.T) {
	cases := []struct {
		name  string
		mut   func(t *testing.T, f *rootfsBox)
		query func(f *rootfsBox) url.Values
		want  string
	}{
		{"undeclared process", nil, func(f *rootfsBox) url.Values { return f.startQuery(RoleRun, "cron", 0) }, "cron is not a process this release declares"},
		{"worker asked as web", nil, func(f *rootfsBox) url.Values { return f.startQuery(RoleRun, "jobs", 0) }, "run role is web"},
		{"no process", nil, func(f *rootfsBox) url.Values { return f.startQuery(RoleRun, "", 0) }, "run role is web"},
		{"binary manifest", func(t *testing.T, f *rootfsBox) {
			f.restageManifest(t, func(m *release.Manifest) {
				m.Kind = "binary"
				m.Artifacts = map[string]release.Artifact{"linux-arm64": m.Artifacts[release.RootfsArtifactKey]}
				m.Processes = nil
			})
		}, nil, "is a binary, not a rootfs image"},
		{"digest not the manifest's", func(t *testing.T, f *rootfsBox) {
			f.restageManifest(t, func(m *release.Manifest) {
				a := m.Artifacts[release.RootfsArtifactKey]
				a.SHA256 = strings.Repeat("0", 64)
				m.Artifacts[release.RootfsArtifactKey] = a
			})
		}, nil, "digest"},
		{"bytes not the digest", func(t *testing.T, f *rootfsBox) { f.rewriteImage(t, []byte(strings.Repeat("x", len(f.image)))) }, nil, "digest"},
		{"another app's image", nil, func(f *rootfsBox) url.Values {
			q := f.startQuery(RoleRun, release.ProcessWeb, 0)
			q.Set("image", release.VersionPath(f.srv.OptDir, rootfsAcct, rootfsVer, "blog"))
			return q
		}, "is not shop.example.com's staged v1"},
		{"a symlink in the path", func(t *testing.T, f *rootfsBox) { f.symlinkVersionDir(t) }, nil, "symlink"},
		{"not a rootfs row", func(t *testing.T, f *rootfsBox) { f.srv.HostRuntime = func(string) (string, error) { return "", nil } }, nil, "is not a rootfs instance on this box"},
		{"no registry view", func(t *testing.T, f *rootfsBox) { f.srv.HostRuntime = nil }, nil, "no registry view"},
		{"missing sibling", func(t *testing.T, f *rootfsBox) {
			if err := os.Remove(release.StagedManifestPath(f.srv.OptDir, rootfsAcct, rootfsVer, rootfsApp)); err != nil {
				t.Fatal(err)
			}
		}, nil, "staged manifest"},
		{"image without runtime", nil, func(f *rootfsBox) url.Values {
			q := f.startQuery(RoleRun, release.ProcessWeb, 0)
			q.Del("runtime")
			return q
		}, "runtime"},
		{"runtime without image", nil, func(f *rootfsBox) url.Values {
			q := f.startQuery(RoleRun, release.ProcessWeb, 0)
			q.Del("image")
			q.Del("version")
			q.Del("digest")
			return q
		}, "image"},
		{"an exe beside the image", nil, func(f *rootfsBox) url.Values {
			q := f.startQuery(RoleRun, release.ProcessWeb, 0)
			q.Set("exe", f.imagePath)
			return q
		}, "exe"},
		{"a sidecar from an image", nil, func(f *rootfsBox) url.Values { return f.startQuery(RoleSidecar, release.ProcessWeb, 0) }, "sidecar"},
		{"a worker without its name", nil, func(f *rootfsBox) url.Values { return f.startQuery(RoleWorker, "jobs", 0) }, "worker"},
		{"a worker not declared", nil, func(f *rootfsBox) url.Values {
			q := f.startQuery(RoleWorker, "cron", 0)
			q.Set("worker", "cron")
			return q
		}, "cron is not a process this release declares"},
		{"a worker named web", nil, func(f *rootfsBox) url.Values {
			q := f.startQuery(RoleWorker, "web", 0)
			q.Set("worker", "web")
			return q
		}, "worker"},
		{"a worker whose process is another", nil, func(f *rootfsBox) url.Values {
			q := f.startQuery(RoleWorker, "release", 0)
			q.Set("worker", "jobs")
			return q
		}, "jobs"},
		{"a bad version", nil, func(f *rootfsBox) url.Values {
			q := f.startQuery(RoleRun, release.ProcessWeb, 0)
			q.Set("version", "../v1")
			return q
		}, "version"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := rootfsFixture(t)
			if c.mut != nil {
				c.mut(t, f)
			}
			q := f.startQuery(RoleRun, release.ProcessWeb, 0)
			if c.query != nil {
				q = c.query(f)
			}
			status, body := f.post(t, "/start", q)
			if status != 403 && status != 400 {
				t.Fatalf("status %d, want 403 or 400: %s", status, body)
			}
			if !strings.Contains(body, c.want) {
				t.Errorf("body %q lacks %q", body, c.want)
			}
			for _, call := range f.ctl.snapshot() {
				if strings.HasPrefix(call, "start ") || strings.HasPrefix(call, "set-property") || strings.HasPrefix(call, "daemon-reload") {
					t.Errorf("systemctl %q ran after a refusal", call)
				}
			}
			for _, role := range []Role{RoleRun, RoleWorker} {
				for _, key := range []string{provision.InstanceID(f.host), WorkerKey(f.host, "jobs"), WorkerKey(f.host, "cron")} {
					if _, err := os.Stat(RootfsExeDir(f.srv.ExeRoot, key, role)); err == nil {
						t.Errorf("exe layout %s/%s written after a refusal", key, role)
					}
				}
			}
		})
	}
}

func TestRootfsStartRefusesWhileTheRootfsProbeHasNotPassed(t *testing.T) {
	f := rootfsFixture(t)
	f.srv.setRootfsReport(ProbeReport{Ready: false, Lines: []VerdictLine{{Check: "root-image", Verdict: "fail", Detail: "ext4"}}})
	status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0))
	if status != 503 || !strings.Contains(body, "this box has not passed the rootfs isolation probe on this boot (root-image)") {
		t.Fatalf("status %d body %q", status, body)
	}
	f.ctl.mustNotHaveCall(t, "start ")
	if _, err := os.Stat(RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleRun)); err == nil {
		t.Error("exe layout written while the probe has not passed")
	}
	// The binary probe counts too: a box that is not nested-ready cannot be
	// rootfs-ready, and the report says which probe is the reason.
	f.srv.setRootfsReport(ProbeReport{Ready: true, Lines: []VerdictLine{{Check: "root-image", Verdict: "ok"}}})
	f.srv.mu.Lock()
	f.srv.report = ProbeReport{Ready: false, Lines: []VerdictLine{{Check: "pid1", Verdict: "fail", Detail: "pid=4242"}}}
	f.srv.mu.Unlock()
	if status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0)); status != 503 || !strings.Contains(body, "(nested)") {
		t.Fatalf("binary probe failing: %d %q", status, body)
	}
	rep, ok := f.srv.ReadyRootfs()
	if ok || len(rep.Lines) == 0 || rep.Lines[0].Check != "nested" || rep.Lines[0].Verdict != "fail" || !strings.Contains(rep.Lines[0].Detail, "pid1") {
		t.Errorf("ReadyRootfs with the binary probe failing = %+v, %v", rep, ok)
	}
	if status, body := f.get(t, RootfsReadyPath, nil, nil), ""; status != 503 {
		t.Errorf("GET %s: %d %s", RootfsReadyPath, status, body)
	}
}

func TestRootfsDigestIsCachedByIdentityAndRehashedOnChange(t *testing.T) {
	f := rootfsFixture(t)
	reads := f.countReads(t)
	if _, err := f.srv.validateStagedImage(f.host, RoleRun, f.img(release.ProcessWeb)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.validateStagedImage(f.host, RoleRun, f.img(release.ProcessWeb)); err != nil {
		t.Fatal(err)
	}
	if n := reads(); n != 1 {
		t.Errorf("the image was read %d times for two validations; the cache should make it one", n)
	}
	// A rewritten file (same inode, same size, new mtime) is hashed again
	// and refused.
	f.rewriteImage(t, []byte(strings.Repeat("x", len(f.image))))
	if _, err := f.srv.validateStagedImage(f.host, RoleRun, f.img(release.ProcessWeb)); !errors.Is(err, ErrStagedImage) {
		t.Fatalf("changed image accepted from the cache: %v", err)
	}
	if n := reads(); n != 2 {
		t.Errorf("the rewritten image was not hashed again: %d reads", n)
	}
}

// Preflight 2.11: a worker start whose view already applies starts with no
// daemon-reload (wake latency); one whose view does not apply reloads once,
// re-reads, and starts nothing when it still does not apply.
func TestRootfsWorkerStartWritesItsDropInAndProvesIt(t *testing.T) {
	f := rootfsFixture(t)
	f.warm(t)
	unit := WorkerUnitName(f.host, "jobs")
	f.answerStart(t, unit, false)
	q := f.startQuery(RoleWorker, "jobs", 0)
	q.Set("worker", "jobs")
	status, body := f.post(t, "/start", q)
	if status != 200 {
		t.Fatalf("worker start: %d %s", status, body)
	}
	got, err := os.ReadFile(filepath.Join(f.srv.DropInDir, unit+".d", DropInName))
	if err != nil || string(got) != WorkerDropIn(f.host, "jobs", cgroup.TierChildren) {
		t.Errorf("drop-in:\n%s\n%v", got, err)
	}
	f.ctl.mustHaveCallsInOrder(t, rootfsViewShow+" "+unit, "start "+unit)
	f.ctl.mustNotHaveCall(t, "daemon-reload")
	if strings.Contains(string(got), "MemoryMax=") {
		t.Error("a worker drop-in caps memory; workers share the host slice's tier")
	}
	dir := RootfsExeDir(f.srv.ExeRoot, WorkerKey(f.host, "jobs"), RoleWorker)
	if l := f.readLaunch(t, dir); l.Process != "jobs" || !reflect.DeepEqual(l.Argv, []string{"/app/jobs"}) {
		t.Errorf("worker launch = %+v", l)
	}
	// The drop-in that does not apply: one reload, a second look, no start.
	f2 := rootfsFixture(t)
	f2.warm(t)
	f2.answerView(t, unit, false)
	q = f2.startQuery(RoleWorker, "jobs", 0)
	q.Set("worker", "jobs")
	if status, body := f2.post(t, "/start", q); status != 502 || !strings.Contains(body, "did not apply") {
		t.Errorf("a drop-in that did not apply answered %d %s", status, body)
	}
	f2.ctl.mustHaveCallsInOrder(t, rootfsViewShow, "daemon-reload", rootfsViewShow)
	f2.ctl.mustNotHaveCall(t, "start "+unit)
	if _, err := os.Stat(filepath.Join(f2.srv.ExeRoot, WorkerKey(f2.host, "jobs"))); err == nil {
		t.Error("the refused worker kept its exe layout")
	}
	if _, err := os.Stat(filepath.Join(f2.srv.DropInDir, unit+".d")); err == nil {
		t.Error("the refused worker kept its drop-in")
	}
}

// Task 4's carry: a gen or worker template has no RootImage= without its
// drop-in, so the view must show the drop-in's image, not only its slice.
func TestRootfsGenStartRefusesAViewWithoutItsRootImage(t *testing.T) {
	f := rootfsFixture(t)
	f.warm(t)
	unit := RootfsGenUnitName(f.host, 2)
	answer := strings.Replace(rootfsViewAnswer(f.host, unit, true), "RootImage="+rootImageOf(unit), "RootImage=", 1)
	f.ctl.set(rootfsViewShow+" "+unit+" "+SliceName(f.host), answer)
	if status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 2)); status != 502 || !strings.Contains(body, "did not apply") {
		t.Fatalf("a view with no RootImage answered %d %s", status, body)
	}
	f.ctl.mustHaveCall(t, "daemon-reload")
	f.ctl.mustNotHaveCall(t, "start "+unit)
	if _, err := os.Stat(filepath.Join(f.srv.ExeRoot, GenKey(f.host, 2))); err == nil {
		t.Error("the refused generation kept its exe layout")
	}
}

// Preflight 1.1: role=worker is a rootfs role only. Through Handler(), every
// binary verb answers 400 to it and no systemctl call runs.
func TestBinaryVerbsRefuseTheWorkerRole(t *testing.T) {
	f := rootfsFixture(t)
	for _, c := range []struct{ method, path string }{{"POST", "/start"}, {"POST", "/seed"}, {"POST", "/stop"}, {"POST", "/reset"}, {"POST", "/cmd"}, {"GET", "/cmd/" + f.host}} {
		q := url.Values{"host": {f.host}, "role": {"worker"}, "worker": {"jobs"}, "memory_max": {strconv.FormatInt(cgroup.TierChildren.MemoryMax, 10)}, "invocation": {"x"}}
		// The parser's own refusal, naming what is missing: a later guard
		// (UnitName answering "") would refuse too, but without the reason.
		status, body := f.do(t, c.method, c.path, q)
		if status != 400 || !strings.Contains(body, "worker") || !strings.Contains(body, "runtime=rootfs") {
			t.Errorf("%s %s role=worker: %d %s, want 400 naming runtime=rootfs", c.method, c.path, status, body)
		}
		// A worker name without the role is refused the same way.
		q.Del("role")
		if status, body := f.do(t, c.method, c.path, q); status != 400 || !strings.Contains(body, "worker") || !strings.Contains(body, "runtime=rootfs") {
			t.Errorf("%s %s worker= without role: %d %s, want 400 naming runtime=rootfs", c.method, c.path, status, body)
		}
	}
	if n := f.ctl.callCount(); n != 0 {
		t.Errorf("systemctl ran: %v", f.ctl.snapshot())
	}
}

// Preflight 1.2: sweepGenLeftovers judges a rootfs generation's exe dir by
// the rootfs gen unit. A rootfs gen 2 whose stop failed (in the failed map
// under RootfsGenUnitName) keeps <ExeRoot>/<GenKey>/ whole (image link,
// launch.json, resolv.conf); the same dir with the rootfs gen unit inactive
// and its cgroup empty is removed; a binary gen dir beside it keeps today's
// behaviour.
func TestSweepKeepsAStuckRootfsGenerationsExeDir(t *testing.T) {
	plant := func(t *testing.T, f *rootfsBox) (rootfsDir, binaryDir string) {
		t.Helper()
		launch := RootfsLaunch{Schema: RootfsLaunchSchema, Host: f.host, Process: release.ProcessWeb, Argv: []string{"/app/serve"}, Version: rootfsVer, Digest: f.digest}
		if err := f.srv.ensureRootfsExe(GenKey(f.host, 2), RoleRun, f.imagePath, launch); err != nil {
			t.Fatal(err)
		}
		if err := f.srv.ensureGenExe(f.host, 3); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(f.srv.ExeRoot, GenKey(f.host, 2)), filepath.Join(f.srv.ExeRoot, GenKey(f.host, 3))
	}
	whole := func(t *testing.T, dir string) {
		t.Helper()
		for _, name := range []string{RootfsExeImage, RootfsExeLaunch, RootfsExeResolv} {
			if _, err := os.Lstat(filepath.Join(dir, RootfsExeDirName, string(RoleRun), name)); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
	// Stuck: the rootfs gen unit's stop failed, so its exe dir stays whole.
	f := rootfsFixture(t)
	rootfsDir, binaryDir := plant(t, f)
	stuck := RootfsGenUnitName(f.host, 2)
	f.ctl.set("list-units", stuck+" loaded active running\n")
	f.ctl.set("list-jobs", "")
	f.ctl.fail["stop "+stuck] = errors.New("exit status 1")
	status, body := f.post(t, "/sweep", nil)
	if status != 502 {
		t.Fatalf("sweep with a stuck unit: %d %s", status, body)
	}
	var out SweepResponse
	if err := json.Unmarshal([]byte(body), &out); err != nil || out.Failed[stuck] == "" {
		t.Fatalf("sweep response %s: %v", body, err)
	}
	whole(t, rootfsDir)
	if _, err := os.Stat(binaryDir); err == nil {
		t.Error("the inactive binary generation's exe dir survived the sweep")
	}
	// Gone: the rootfs gen unit is inactive and its cgroup empty, so the
	// dir goes with the binary one; a worker's leftover directory goes the
	// same way, judged by its worker unit.
	f = rootfsFixture(t)
	rootfsDir, binaryDir = plant(t, f)
	workerDir := filepath.Join(f.srv.ExeRoot, WorkerKey(f.host, "jobs"))
	if err := os.MkdirAll(filepath.Join(workerDir, RootfsExeDirName, string(RoleWorker)), 0o755); err != nil {
		t.Fatal(err)
	}
	f.ctl.set("list-units", "")
	f.ctl.set("list-jobs", "")
	if status, body := f.post(t, "/sweep", nil); status != 200 {
		t.Fatalf("sweep: %d %s", status, body)
	}
	f.ctl.mustHaveCall(t, "show -p ActiveState --value "+stuck)
	f.ctl.mustHaveCall(t, "show -p ActiveState --value "+WorkerUnitName(f.host, "jobs"))
	f.ctl.mustNotHaveCall(t, "show -p ActiveState --value "+GenUnitName(f.host, 2))
	for _, dir := range []string{rootfsDir, binaryDir, workerDir} {
		if _, err := os.Stat(dir); err == nil {
			t.Errorf("%s survived the sweep of an inactive unit", dir)
		}
	}
	// A worker whose stop failed keeps its directory, as a generation does.
	f = rootfsFixture(t)
	workerDir = filepath.Join(f.srv.ExeRoot, WorkerKey(f.host, "jobs"))
	if err := os.MkdirAll(filepath.Join(workerDir, RootfsExeDirName, string(RoleWorker)), 0o755); err != nil {
		t.Fatal(err)
	}
	f.ctl.set("list-units", WorkerUnitName(f.host, "jobs")+" loaded active running\n")
	f.ctl.set("list-jobs", "")
	f.ctl.fail["stop "+WorkerUnitName(f.host, "jobs")] = errors.New("exit status 1")
	if status, _ := f.post(t, "/sweep", nil); status != 502 {
		t.Fatalf("sweep with a stuck worker: %d", status)
	}
	if _, err := os.Stat(workerDir); err != nil {
		t.Errorf("the stuck worker's directory went: %v", err)
	}
	// A rootfs gen whose unit still runs (populated cgroup) keeps its dir.
	f = rootfsFixture(t)
	rootfsDir, _ = plant(t, f)
	f.ctl.set("list-units", "")
	f.ctl.set("list-jobs", "")
	ev := filepath.Join(f.srv.CgroupRoot, parentSlices, SliceName(f.host), stuck, "cgroup.events")
	if err := os.MkdirAll(filepath.Dir(ev), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ev, []byte("populated 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if status, body := f.post(t, "/sweep", nil); status != 200 {
		t.Fatalf("sweep: %d %s", status, body)
	}
	whole(t, rootfsDir)
}

// Preflight 2.14: only a path under systemd's image root is the image's.
func TestRootfsStartMapsOnlyImagePathsToTheImageSentence(t *testing.T) {
	f := rootfsFixture(t)
	unit := RootfsUnitName(RoleRun, f.host)
	f.ctl.fail["start "+unit] = errors.New("exit status 1")
	f.ctl.set("start "+unit, "Failed to set up mount namespacing: /run/carlos-control/exe/shop.example.com/rootfs/run/resolv.conf: No such file or directory\n")
	status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0))
	if status != 502 || strings.Contains(body, "the image has no") || !strings.Contains(body, "/run/carlos-control/exe") {
		t.Fatalf("a missing bind source: %d %q, want a raw 502 naming the host path", status, body)
	}
}

func TestRootfsMountFailure(t *testing.T) {
	for _, c := range []struct {
		out  string
		path string
		ok   bool
	}{
		{"Failed to set up mount namespacing: /run/systemd/mount-rootfs/etc/resolv.conf: No such file or directory\n", "/etc/resolv.conf", true},
		{"Job failed. ... /run/systemd/mount-rootfs/opt/carlos: No such file or directory", "/opt/carlos", true},
		{"Failed to set up mount namespacing: /run/carlos-control/exe/x/rootfs/run/resolv.conf: No such file or directory", "", false},
		{"Failed to set up mount namespacing: /run/systemd/mount-rootfs/data: Permission denied", "", false},
		{"", "", false},
		{"/run/systemd/mount-rootfs/: No such file or directory", "", false},
	} {
		if path, ok := rootfsMountFailure(c.out); path != c.path || ok != c.ok {
			t.Errorf("rootfsMountFailure(%q) = %q, %v; want %q, %v", c.out, path, ok, c.path, c.ok)
		}
	}
}

// C5: a unit systemd placed outside the host slice is ended, not served.
func TestRootfsStartStopsAUnitOutsideTheHostSlice(t *testing.T) {
	f := rootfsFixture(t)
	unit := RootfsUnitName(RoleRun, f.host)
	f.ctl.set(rootfsPostStartShow, "InvocationID="+strings.Repeat("ab", 16)+"\nSlice=system.slice\nControlGroup=/system.slice/"+unit+"\nMemoryDenyWriteExecute=yes\n")
	status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0))
	if status != 502 || !strings.Contains(body, "slice") {
		t.Fatalf("status %d body %q", status, body)
	}
	f.ctl.mustHaveCallsInOrder(t, "start "+unit, rootfsPostStartShow+" "+unit, "stop "+unit)
	// A worker placed in another, valid group: stopped, that group empty,
	// its files go with it.
	f = rootfsFixture(t)
	worker := WorkerUnitName(f.host, "jobs")
	f.answerView(t, worker, true)
	f.ctl.set(rootfsPostStartShow+" "+worker, "InvocationID="+strings.Repeat("ab", 16)+"\nSlice=system.slice\nControlGroup=/system.slice/"+worker+"\nMemoryDenyWriteExecute=yes\n")
	q := f.startQuery(RoleWorker, "jobs", 0)
	q.Set("worker", "jobs")
	if status, body := f.post(t, "/start", q); status != 502 || !strings.Contains(body, "slice") {
		t.Fatalf("worker outside its slice: %d %q", status, body)
	}
	f.ctl.mustHaveCall(t, "stop "+worker)
	if _, err := os.Stat(filepath.Join(f.srv.ExeRoot, WorkerKey(f.host, "jobs"))); err == nil {
		t.Error("the stopped worker kept its exe layout")
	}
	// A worker whose reported group is not a clean cgroup path: its
	// termination cannot be proven, so its files stay and the answer says
	// so (task 11 fix E2; this case removed them before).
	f = rootfsFixture(t)
	f.answerView(t, worker, true)
	f.ctl.set(rootfsPostStartShow+" "+worker, "InvocationID="+strings.Repeat("ab", 16)+"\nSlice="+SliceName(f.host)+"\nControlGroup=/carlos.slice/carlos-instances.slice/"+SliceName(f.host)+"/../"+worker+"\nMemoryDenyWriteExecute=yes\n")
	q = f.startQuery(RoleWorker, "jobs", 0)
	q.Set("worker", "jobs")
	if status, body := f.post(t, "/start", q); status != statusGenUnproven || !strings.Contains(body, "termination unproven") {
		t.Fatalf("worker with an invalid group path: %d %q, want %d and termination unproven", status, body, statusGenUnproven)
	}
	f.ctl.mustHaveCall(t, "stop "+worker)
	if _, err := os.Stat(filepath.Join(f.srv.ExeRoot, WorkerKey(f.host, "jobs"))); err != nil {
		t.Errorf("a worker whose stop is unproven lost its exe layout: %v", err)
	}
}

func TestRootfsCmdTakesAProcessOrAnArgvNeverBoth(t *testing.T) {
	f := rootfsFixture(t)
	// A declared process (the release process, Plan 3's caller).
	status, body := f.post(t, "/cmd", f.cmdQuery("release", nil))
	if status != 200 {
		t.Fatalf("cmd release: %d %s", status, body)
	}
	var resp StartResponse
	if err := json.Unmarshal([]byte(body), &resp); err != nil || len(resp.InvocationID) != 32 {
		t.Errorf("response %s: %v", body, err)
	}
	l := f.readLaunch(t, RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleCmd))
	if l.Process != "release" || !reflect.DeepEqual(l.Argv, []string{"/app/migrate"}) || l.WorkingDir != "/app" || l.Env["PATH"] != "/app/bin:/usr/bin" {
		t.Errorf("release launch = %+v", l)
	}
	f.ctl.mustHaveCallsInOrder(t, "start --no-block "+RootfsUnitName(RoleCmd, f.host), rootfsPostStartShow+" "+RootfsUnitName(RoleCmd, f.host))
	f.ctl.mustNotHaveCall(t, "start --no-block "+UnitName(RoleCmd, f.host))
	// An operator argv (carlos run). Astra R1 finding 7: it keeps its argv
	// and inherits web's env and working_dir, so a relative command resolves
	// where the app's own process would run it (/app/bin/rails, Task 6's
	// rule) and a bare name resolves along the image's own PATH
	// (/usr/local/bundle/bin), never from / or the default path.
	f = rootfsFixture(t)
	if status, body := f.post(t, "/cmd", f.cmdQuery("", []string{"bin/rails", "db:migrate:status"})); status != 200 {
		t.Fatalf("cmd argv: %d %s", status, body)
	}
	l = f.readLaunch(t, RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleCmd))
	if l.Process != "cmd" || !reflect.DeepEqual(l.Argv, []string{"bin/rails", "db:migrate:status"}) {
		t.Errorf("argv launch = %+v", l)
	}
	if l.WorkingDir != "/app" || l.Env["PATH"] != "/app/bin:/usr/local/bundle/bin:/usr/bin" || l.Env["RAILS_ENV"] != "production" {
		t.Errorf("an explicit argv did not inherit web's working_dir and env: %+v", l)
	}
	// A worker's one-off run through cmd.
	f = rootfsFixture(t)
	if status, body := f.post(t, "/cmd", f.cmdQuery("jobs", nil)); status != 200 {
		t.Fatalf("cmd jobs: %d %s", status, body)
	}
	for _, bad := range []struct {
		process string
		argv    []string
		want    string
	}{{"", nil, "process"}, {"release", []string{"x"}, "process"}, {release.ProcessWeb, nil, "web"}, {"", []string{""}, "argv"}, {"cron", nil, "cron is not a process this release declares"}} {
		f := rootfsFixture(t)
		status, body := f.post(t, "/cmd", f.cmdQuery(bad.process, bad.argv))
		if status != 400 && status != 403 {
			t.Errorf("cmd process=%q argv=%v answered %d", bad.process, bad.argv, status)
		}
		if !strings.Contains(body, bad.want) {
			t.Errorf("cmd process=%q argv=%v: %q lacks %q", bad.process, bad.argv, body, bad.want)
		}
		f.ctl.mustNotHaveCall(t, "start")
	}
	// A body over the bound is refused before anything runs.
	f = rootfsFixture(t)
	q := f.cmdQuery("", nil)
	q.Set("_argv", `{"argv":["`+strings.Repeat("a", 65<<10)+`"]}`)
	if status, _ := f.post(t, "/cmd", q); status != 400 && status != 413 {
		t.Errorf("an oversized argv body answered %d", status)
	}
	f.ctl.mustNotHaveCall(t, "start")
}

func TestRootfsStartMapsAMissingMountPointToItsPath(t *testing.T) {
	f := rootfsFixture(t)
	unit := RootfsUnitName(RoleRun, f.host)
	f.ctl.fail["start "+unit] = errors.New("exit status 1")
	f.ctl.set("start "+unit, "Job for carlos-instance-rootfs@shop.example.com.service failed. See \"systemctl status\" ... Failed to set up mount namespacing: /run/systemd/mount-rootfs/etc/resolv.conf: No such file or directory\n")
	status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0))
	if status != 502 || !strings.Contains(body, "the image has no /etc/resolv.conf, which the instance needs; rebuild it with carlos ship") {
		t.Fatalf("status %d body %q", status, body)
	}
}

func TestRootfsSweepCoversTheRootfsTemplatesAndTheirFiles(t *testing.T) {
	f := rootfsFixture(t)
	w := WorkerUnitName(f.host, "jobs")
	g := RootfsGenUnitName(f.host, 2)
	c := RootfsUnitName(RoleCmd, f.host)
	f.ctl.set("list-units", RootfsUnitName(RoleRun, f.host)+" loaded active running\n"+w+" loaded active running\n"+g+" loaded failed failed\n"+c+" loaded active exited\n")
	f.ctl.set("list-jobs", "")
	f.ctl.set("show -p ActiveState --value", "inactive\n")
	// Worker, generation and cmd layouts, planted as a start would, each
	// with a jit drop-in.
	for _, key := range []string{WorkerKey(f.host, "jobs"), GenKey(f.host, 2)} {
		if err := os.MkdirAll(filepath.Join(f.srv.ExeRoot, key, RootfsExeDirName), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleCmd), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, unit := range []string{RootfsUnitName(RoleRun, f.host), w, g, c} {
		f.plantJITDropIn(t, unit)
	}
	status, body := f.post(t, "/sweep", nil)
	if status != 200 {
		t.Fatalf("sweep: %d %s", status, body)
	}
	for _, unit := range []string{RootfsUnitName(RoleRun, f.host), w, g, c} {
		f.ctl.mustHaveCall(t, "stop "+unit)
		if _, err := os.Stat(filepath.Join(f.srv.DropInDir, unit+".d", JITDropInName)); err == nil {
			t.Errorf("%s kept its jit drop-in through the sweep", unit)
		}
	}
	for _, key := range []string{WorkerKey(f.host, "jobs"), GenKey(f.host, 2)} {
		if _, err := os.Stat(filepath.Join(f.srv.ExeRoot, key)); err == nil {
			t.Errorf("exe directory %s survived the sweep", key)
		}
	}
	if _, err := os.Stat(RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleCmd)); err == nil {
		t.Error("the rootfs cmd layout survived the sweep")
	}
	// Review Focus 4: the list-units glob must name the rootfs prefixes.
	listed := false
	for _, call := range f.ctl.snapshot() {
		if strings.HasPrefix(call, "list-units") {
			listed = true
			for _, p := range []string{UnitPrefixRootfs, UnitPrefixRootfsGen, UnitPrefixRootfsWorker, UnitPrefixRootfsCmd} {
				if !strings.Contains(call, p+"*.service") {
					t.Errorf("sweep does not list %s", p)
				}
			}
		}
	}
	if !listed {
		t.Error("no list-units call")
	}
	// Removing a unit's jit drop-in leaves the next rootfs start a reload.
	if !f.srv.jitReloadOwed() {
		t.Error("the sweep removed jit drop-ins without marking a reload owed")
	}
}

// Task 11 fix F3 (Astra census escalation 5): both sweep paths prove a
// rootfs unit gone as a stop does, through the control group
// systemd reports too. A misplaced rootfs generation, inactive with its
// host-slice cgroup absent but its reported group still populated, keeps
// its drop-in directory and exe layout, whether /sweep stops it or the
// leftover sweep finds it inactive; with that group emptied both go.
func TestRootfsSweepKeepsTheFilesOfAUnitWhoseReportedGroupIsPopulated(t *testing.T) {
	plant := func(t *testing.T, f *rootfsBox, unit string) (exeDir, dropDir string) {
		t.Helper()
		launch := RootfsLaunch{Schema: RootfsLaunchSchema, Host: f.host, Process: release.ProcessWeb, Argv: []string{"/app/serve"}, Version: rootfsVer, Digest: f.digest}
		if err := f.srv.ensureRootfsExe(GenKey(f.host, 2), RoleRun, f.imagePath, launch); err != nil {
			t.Fatal(err)
		}
		if err := f.srv.writeDropIn(unit, DropInName, RootfsGenDropIn(f.host, 2, cgroup.TierChildren)); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(f.srv.ExeRoot, GenKey(f.host, 2)), filepath.Join(f.srv.DropInDir, unit+".d")
	}
	// The group systemd reports: outside the host slice, populated.
	misplaced := func(t *testing.T, f *rootfsBox, unit string, populated bool) {
		t.Helper()
		cg := "/carlos.slice/elsewhere.slice/" + unit
		f.ctl.set("show -p ControlGroup --value "+unit, cg+"\n")
		dir := filepath.Join(f.srv.CgroupRoot, cg)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		state := "populated 0\nfrozen 0\n"
		if populated {
			state = "populated 1\nfrozen 0\n"
		}
		if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte(state), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
	for _, listed := range []bool{true, false} {
		for _, populated := range []bool{true, false} {
			f := rootfsFixture(t)
			f.srv.cgroupWaitBudget = 100 * time.Millisecond
			unit := RootfsGenUnitName(f.host, 2)
			exeDir, dropDir := plant(t, f, unit)
			if listed {
				f.ctl.set("list-units", unit+" loaded active running\n")
			} else {
				f.ctl.set("list-units", "")
			}
			f.ctl.set("list-jobs", "")
			f.ctl.set("show -p ActiveState --value "+unit, "inactive\n")
			misplaced(t, f, unit, populated)
			status, body := f.post(t, "/sweep", nil)
			kept := exists(exeDir) && exists(dropDir)
			gone := !exists(exeDir) && !exists(dropDir)
			switch {
			case populated && !kept:
				t.Errorf("listed=%v: the sweep removed the files of %s while its reported group is populated (%d %s)", listed, unit, status, body)
			case populated && listed && status != 502:
				t.Errorf("listed=%v: sweep answered %d %s, want 502 naming the unit", listed, status, body)
			case !populated && !gone:
				t.Errorf("listed=%v: the files of %s survived with its reported group empty (%d %s)", listed, unit, status, body)
			}
		}
	}
}

// Task 11 fix E2, the invariant over every removal path: root removes a
// rootfs unit's files (layout, launch file, drop-ins, links) only through
// removeRootfsUnitFiles, after one proof: the unit inactive or failed, its
// host-slice cgroup and the control group systemd reports both empty. Each
// row below drives one path that removes files with the reported group
// populated, so termination is unproven, and requires every file the
// path would take to stay. A path that removed on its own evidence (the
// expected cgroup only, or none) fails its row.
func TestEveryRootfsRemovalPathKeepsTheFilesOfAnUnprovenUnit(t *testing.T) {
	populatedElsewhere := func(t *testing.T, f *rootfsBox, unit string) {
		t.Helper()
		cg := "/carlos.slice/elsewhere.slice/" + unit
		f.ctl.set("show -p ControlGroup --value "+unit, cg+"\n")
		dir := filepath.Join(f.srv.CgroupRoot, cg)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated 1\nfrozen 0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	launch := func(f *rootfsBox, process string) RootfsLaunch {
		return RootfsLaunch{Schema: RootfsLaunchSchema, Host: f.host, Process: process, Argv: []string{"/app/serve"}, Version: rootfsVer, Digest: f.digest}
	}
	plant := func(t *testing.T, f *rootfsBox, key string, role Role, unit string) []string {
		t.Helper()
		if err := f.srv.ensureRootfsExe(key, role, f.imagePath, launch(f, release.ProcessWeb)); err != nil {
			t.Fatal(err)
		}
		f.plantJITDropIn(t, unit)
		return []string{RootfsExeDir(f.srv.ExeRoot, key, role), filepath.Join(f.srv.DropInDir, unit+".d", JITDropInName)}
	}
	gen := func(f *rootfsBox) string { return RootfsGenUnitName(f.host, 2) }
	worker := func(f *rootfsBox) string { return WorkerUnitName(f.host, "jobs") }
	workerQuery := func(f *rootfsBox) url.Values {
		q := f.startQuery(RoleWorker, "jobs", 0)
		q.Set("worker", "jobs")
		return q
	}
	workerFiles := func(f *rootfsBox) []string {
		return []string{RootfsExeDir(f.srv.ExeRoot, WorkerKey(f.host, "jobs"), RoleWorker)}
	}
	for _, c := range []struct {
		name string
		// run drives the path and answers the files it must leave.
		run func(t *testing.T, f *rootfsBox) (status int, keep []string)
	}{
		{"stop generation", func(t *testing.T, f *rootfsBox) (int, []string) {
			keep := plant(t, f, GenKey(f.host, 2), RoleRun, gen(f))
			populatedElsewhere(t, f, gen(f))
			st, _ := f.post(t, "/stop", url.Values{"host": {f.host}, "role": {"run"}, "runtime": {"rootfs"}, "gen": {"2"}})
			return st, keep
		}},
		{"kill generation", func(t *testing.T, f *rootfsBox) (int, []string) {
			keep := plant(t, f, GenKey(f.host, 2), RoleRun, gen(f))
			populatedElsewhere(t, f, gen(f))
			st, _ := f.post(t, "/stop", url.Values{"host": {f.host}, "role": {"run"}, "runtime": {"rootfs"}, "gen": {"2"}, "kill": {"1"}})
			return st, keep
		}},
		{"stop worker", func(t *testing.T, f *rootfsBox) (int, []string) {
			keep := plant(t, f, WorkerKey(f.host, "jobs"), RoleWorker, worker(f))
			populatedElsewhere(t, f, worker(f))
			st, _ := f.post(t, "/stop", url.Values{"host": {f.host}, "role": {"worker"}, "worker": {"jobs"}, "runtime": {"rootfs"}})
			return st, keep
		}},
		{"stop cmd", func(t *testing.T, f *rootfsBox) (int, []string) {
			unit := RootfsUnitName(RoleCmd, f.host)
			keep := plant(t, f, provision.InstanceID(f.host), RoleCmd, unit)
			populatedElsewhere(t, f, unit)
			st, _ := f.post(t, "/stop", url.Values{"host": {f.host}, "role": {"cmd"}, "runtime": {"rootfs"}})
			return st, keep
		}},
		{"stop run", func(t *testing.T, f *rootfsBox) (int, []string) {
			unit := RootfsUnitName(RoleRun, f.host)
			f.plantJITDropIn(t, unit)
			populatedElsewhere(t, f, unit)
			st, _ := f.post(t, "/stop", url.Values{"host": {f.host}, "role": {"run"}, "runtime": {"rootfs"}})
			return st, []string{filepath.Join(f.srv.DropInDir, unit+".d", JITDropInName)}
		}},
		{"sweep, listed", func(t *testing.T, f *rootfsBox) (int, []string) {
			keep := plant(t, f, GenKey(f.host, 2), RoleRun, gen(f))
			populatedElsewhere(t, f, gen(f))
			f.ctl.set("list-units", gen(f)+" loaded active running\n")
			f.ctl.set("list-jobs", "")
			st, _ := f.post(t, "/sweep", nil)
			return st, keep
		}},
		{"sweep, leftover", func(t *testing.T, f *rootfsBox) (int, []string) {
			keep := plant(t, f, GenKey(f.host, 2), RoleRun, gen(f))
			populatedElsewhere(t, f, gen(f))
			f.ctl.set("list-units", "")
			f.ctl.set("list-jobs", "")
			f.post(t, "/sweep", nil)
			return http.StatusBadGateway, keep
		}},
		{"abandon after a failed generation start", func(t *testing.T, f *rootfsBox) (int, []string) {
			populatedElsewhere(t, f, gen(f))
			f.ctl.fail["start "+gen(f)] = errors.New("exit status 1")
			st, _ := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 2))
			return st, []string{RootfsExeDir(f.srv.ExeRoot, GenKey(f.host, 2), RoleRun), filepath.Join(f.srv.DropInDir, gen(f)+".d", DropInName)}
		}},
		{"misplaced after start", func(t *testing.T, f *rootfsBox) (int, []string) {
			f.answerView(t, worker(f), true)
			populatedElsewhere(t, f, worker(f))
			f.ctl.set(rootfsPostStartShow+" "+worker(f), "InvocationID="+strings.Repeat("ab", 16)+"\nSlice=system.slice\nControlGroup=/system.slice/"+worker(f)+"\nMemoryDenyWriteExecute=yes\n")
			st, _ := f.post(t, "/start", workerQuery(f))
			return st, workerFiles(f)
		}},
		{"post-start query failed", func(t *testing.T, f *rootfsBox) (int, []string) {
			f.answerView(t, worker(f), true)
			populatedElsewhere(t, f, worker(f))
			f.ctl.fail[rootfsPostStartShow+" "+worker(f)] = errors.New("exit status 1")
			st, _ := f.post(t, "/start", workerQuery(f))
			return st, workerFiles(f)
		}},
		{"failed start while an older invocation runs", func(t *testing.T, f *rootfsBox) (int, []string) {
			f.answerView(t, worker(f), true)
			populatedElsewhere(t, f, worker(f))
			f.ctl.fail["daemon-reload"] = errors.New("exit status 1")
			st, _ := f.post(t, "/start", workerQuery(f))
			return st, workerFiles(f)
		}},
		{"failed cmd start while an older invocation runs", func(t *testing.T, f *rootfsBox) (int, []string) {
			unit := RootfsUnitName(RoleCmd, f.host)
			populatedElsewhere(t, f, unit)
			f.ctl.fail["daemon-reload"] = errors.New("exit status 1")
			st, _ := f.post(t, "/cmd", f.cmdQuery("release", nil))
			return st, []string{RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleCmd)}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := rootfsFixture(t)
			f.srv.cgroupWaitBudget = 100 * time.Millisecond
			status, keep := c.run(t, f)
			if status/100 == 2 {
				t.Errorf("answered %d for an unproven termination", status)
			}
			for _, p := range keep {
				if _, err := os.Lstat(p); err != nil {
					t.Errorf("removed on unproven termination: %s (%v)", p, err)
				}
			}
		})
	}
}

// Task 11 fix E2a: a binary and a rootfs generation of one host and one
// number share <ExeRoot>/<GenKey(host, n)>. Binary removal (a binary
// /stop of that generation, the binary sweep's leftover drop-in) takes only
// the binary entries (app, live) and never the rootfs layout, which goes
// only through the rootfs proof; here that proof fails (the rootfs unit's
// reported group is populated), so rootfs/run stays whole.
func TestBinaryRemovalNeverTakesARootfsLayoutOfTheSameGeneration(t *testing.T) {
	setup := func(t *testing.T) (*rootfsBox, string) {
		t.Helper()
		f := rootfsFixture(t)
		f.srv.cgroupWaitBudget = 100 * time.Millisecond
		launch := RootfsLaunch{Schema: RootfsLaunchSchema, Host: f.host, Process: release.ProcessWeb, Argv: []string{"/app/serve"}, Version: rootfsVer, Digest: f.digest}
		if err := f.srv.ensureRootfsExe(GenKey(f.host, 2), RoleRun, f.imagePath, launch); err != nil {
			t.Fatal(err)
		}
		if err := f.srv.ensureGenExe(f.host, 2); err != nil {
			t.Fatal(err)
		}
		if err := f.srv.writeGenDropIn(f.host, 2, cgroup.TierChildren); err != nil {
			t.Fatal(err)
		}
		rootfsUnit := RootfsGenUnitName(f.host, 2)
		cg := "/carlos.slice/elsewhere.slice/" + rootfsUnit
		f.ctl.set("show -p ControlGroup --value "+rootfsUnit, cg+"\n")
		if err := os.MkdirAll(filepath.Join(f.srv.CgroupRoot, cg), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.srv.CgroupRoot, cg, "cgroup.events"), []byte("populated 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return f, RootfsExeDir(f.srv.ExeRoot, GenKey(f.host, 2), RoleRun)
	}
	whole := func(t *testing.T, dir string) {
		t.Helper()
		for _, name := range []string{RootfsExeImage, RootfsExeLaunch, RootfsExeResolv} {
			if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
				t.Errorf("the rootfs layout lost %s: %v", name, err)
			}
		}
	}
	t.Run("binary stop", func(t *testing.T) {
		f, dir := setup(t)
		if status, body := f.post(t, "/stop", url.Values{"host": {f.host}, "role": {"run"}, "gen": {"2"}}); status != 204 {
			t.Fatalf("binary stop: %d %s", status, body)
		}
		f.ctl.mustHaveCall(t, "stop "+GenUnitName(f.host, 2))
		whole(t, dir)
		if _, err := os.Lstat(filepath.Join(f.srv.ExeRoot, GenKey(f.host, 2), "app")); err == nil {
			t.Error("the binary generation's own app link survived its stop")
		}
	})
	t.Run("binary sweep", func(t *testing.T) {
		f, dir := setup(t)
		f.ctl.set("list-units", "")
		f.ctl.set("list-jobs", "")
		f.post(t, "/sweep", nil)
		whole(t, dir)
		if _, err := os.Stat(filepath.Join(f.srv.DropInDir, GenUnitName(f.host, 2)+".d")); err == nil {
			t.Error("the binary generation's leftover drop-in survived the sweep")
		}
	})
}

// Task 11 fix E2c: a rootfs cmd stop whose ActiveState query fails, or
// whose unit is still active, answers 502 with its layout kept, never 204
// (cleanCmdExe goes through the error-preserving proof).
func TestRootfsCmdStopIsUnprovenOnAFailedOrActiveStateQuery(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(f *rootfsBox, unit string)
	}{
		{"query fails", func(f *rootfsBox, unit string) {
			f.ctl.fail["show -p ActiveState --value "+unit] = errors.New("exit status 1")
		}},
		{"still active", func(f *rootfsBox, unit string) {
			f.ctl.set("show -p ActiveState --value "+unit, "active\n")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := rootfsFixture(t)
			f.srv.cgroupWaitBudget = 100 * time.Millisecond
			unit := RootfsUnitName(RoleCmd, f.host)
			launch := RootfsLaunch{Schema: RootfsLaunchSchema, Host: f.host, Process: release.ProcessRelease, Argv: []string{"/app/migrate"}, Version: rootfsVer, Digest: f.digest}
			if err := f.srv.ensureRootfsExe(provision.InstanceID(f.host), RoleCmd, f.imagePath, launch); err != nil {
				t.Fatal(err)
			}
			c.setup(f, unit)
			status, body := f.post(t, "/stop", url.Values{"host": {f.host}, "role": {"cmd"}, "runtime": {"rootfs"}})
			if status != http.StatusBadGateway || !strings.Contains(body, "termination unproven") {
				t.Errorf("rootfs cmd stop: %d %q, want 502 termination unproven", status, body)
			}
			if _, err := os.Stat(RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleCmd)); err != nil {
				t.Errorf("the cmd layout went on an unproven stop: %v", err)
			}
		})
	}
}

// Task 11 fix W1: a start that fails before systemctl start, on a reused
// unit still running from an earlier invocation, looks once and answers at
// once, files kept: it never waits the proof's budget, which outlasts a
// cancelling /stop's join and the agent's control deadline.
func TestRootfsStartFailingBeforeStartDoesNotWaitOnAnActiveUnit(t *testing.T) {
	f := rootfsFixture(t)
	f.srv.cgroupWaitBudget = 5 * time.Second
	worker := WorkerUnitName(f.host, "jobs")
	f.answerView(t, worker, true)
	f.ctl.set("show -p ActiveState --value "+worker, "active\n")
	f.ctl.fail["daemon-reload"] = errors.New("exit status 1")
	q := f.startQuery(RoleWorker, "jobs", 0)
	q.Set("worker", "jobs")
	began := time.Now()
	status, body := f.post(t, "/start", q)
	if took := time.Since(began); took > time.Second {
		t.Errorf("the failed start took %s, want one look (under 1s; the proof budget is 5s)", took)
	}
	if status/100 == 2 {
		t.Fatalf("a failed start answered %d %s", status, body)
	}
	if _, err := os.Stat(RootfsExeDir(f.srv.ExeRoot, WorkerKey(f.host, "jobs"), RoleWorker)); err != nil {
		t.Errorf("the running worker's layout went: %v", err)
	}
	f.ctl.mustNotHaveCall(t, "start "+worker)
}

// Astra R1 finding 6: a termination verb carries runtime=rootfs and no
// image, and the parser takes it; an image on a termination verb is a 400.
func TestRootfsStopPicksTheRootfsUnit(t *testing.T) {
	f := rootfsFixture(t)
	for _, c := range []struct {
		role   Role
		worker string
		gen    string
		unit   string
	}{{RoleRun, "", "", RootfsUnitName(RoleRun, f.host)}, {RoleWorker, "jobs", "", WorkerUnitName(f.host, "jobs")}, {RoleCmd, "", "", RootfsUnitName(RoleCmd, f.host)}, {RoleRun, "", "3", RootfsGenUnitName(f.host, 3)}} {
		q := url.Values{"host": {f.host}, "role": {string(c.role)}, "runtime": {"rootfs"}}
		if c.worker != "" {
			q.Set("worker", c.worker)
		}
		if c.gen != "" {
			q.Set("gen", c.gen)
		}
		f.plantJITDropIn(t, c.unit)
		for _, verb := range []string{"/stop", "/reset"} {
			if status, body := f.post(t, verb, q); status != 204 {
				t.Errorf("%s %s: %d %s", verb, c.unit, status, body)
			}
		}
		f.ctl.mustHaveCall(t, "stop "+c.unit)
		f.ctl.mustHaveCall(t, "reset-failed "+c.unit)
		if c.role != RoleWorker {
			f.ctl.mustNotHaveCall(t, "stop "+UnitName(c.role, f.host))
		}
		if _, err := os.Stat(filepath.Join(f.srv.DropInDir, c.unit+".d", JITDropInName)); err == nil {
			t.Errorf("the stop of %s left its jit drop-in", c.unit)
		}
		for _, field := range []string{"image", "version", "digest", "process"} {
			with := cloneValues(q)
			with.Set(field, "x")
			if status, body := f.post(t, "/stop", with); status != 400 || !strings.Contains(body, field) {
				t.Errorf("stop with %s: %d %s, want 400", field, status, body)
			}
		}
	}
	// A stopped rootfs cmd unit loses its layout; a stopped worker its key
	// directory.
	launch := RootfsLaunch{Schema: RootfsLaunchSchema, Host: f.host, Process: "release", Argv: []string{"/app/migrate"}, Version: rootfsVer, Digest: f.digest}
	if err := f.srv.ensureRootfsExe(provision.InstanceID(f.host), RoleCmd, f.imagePath, launch); err != nil {
		t.Fatal(err)
	}
	if err := f.srv.ensureRootfsExe(WorkerKey(f.host, "jobs"), RoleWorker, f.imagePath, launch); err != nil {
		t.Fatal(err)
	}
	f.post(t, "/stop", url.Values{"host": {f.host}, "role": {"cmd"}, "runtime": {"rootfs"}})
	if _, err := os.Stat(RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleCmd)); err == nil {
		t.Error("rootfs/cmd layout survived the stop")
	}
	f.post(t, "/stop", url.Values{"host": {f.host}, "role": {"worker"}, "worker": {"jobs"}, "runtime": {"rootfs"}})
	if _, err := os.Stat(filepath.Join(f.srv.ExeRoot, WorkerKey(f.host, "jobs"))); err == nil {
		t.Error("the worker's exe directory survived the stop")
	}
	// The run unit's standing layout stays, as the binary host's does.
	f.post(t, "/stop", url.Values{"host": {f.host}, "role": {"run"}, "runtime": {"rootfs"}})
	// A binary stop still picks the binary unit, and a bad runtime is a 400.
	if status, _ := f.post(t, "/stop", url.Values{"host": {f.host}, "role": {"run"}}); status != 204 {
		t.Errorf("binary stop: %d", status)
	}
	f.ctl.mustHaveCall(t, "stop "+UnitName(RoleRun, f.host))
	if status, body := f.post(t, "/stop", url.Values{"host": {f.host}, "role": {"run"}, "runtime": {"oci"}}); status != 400 || !strings.Contains(body, "runtime") {
		t.Errorf("runtime=oci: %d %s", status, body)
	}
	if status, body := f.post(t, "/sweep", url.Values{"runtime": {"rootfs"}}); status != 200 {
		t.Errorf("sweep ignores a runtime: %d %s", status, body)
	}
}

// Astra R1 finding 1, control side: with the ROOTFS cmd unit running under
// invocation X and the binary cmd unit inactive under another, the status
// poll with runtime=rootfs reports running, the poll without it reports
// gone (it is the binary unit's), and the stop with runtime=rootfs ends the
// rootfs unit. All through the real handler and the real parser.
func TestRootfsCmdStatusAndStopFollowTheRootfsUnit(t *testing.T) {
	f := rootfsFixture(t)
	x, y := strings.Repeat("ab", 16), strings.Repeat("cd", 16)
	fields := "show -p InvocationID,ActiveState,SubState,Result,ExecMainStatus,ExecMainCode "
	f.ctl.set(fields+RootfsUnitName(RoleCmd, f.host), "InvocationID="+x+"\nActiveState=active\nSubState=running\nResult=success\nExecMainStatus=0\nExecMainCode=0\n")
	f.ctl.set(fields+UnitName(RoleCmd, f.host), "InvocationID="+y+"\nActiveState=inactive\nSubState=dead\nResult=success\nExecMainStatus=0\nExecMainCode=exited\n")
	f.srv.cmdWaitBound = 50 * time.Millisecond
	var st CmdStatus
	status := f.get(t, "/cmd/"+f.host, url.Values{"invocation": {x}, "runtime": {"rootfs"}}, &st)
	if status != 200 || st.State != CmdRunning {
		t.Fatalf("rootfs poll: %d %+v, want running", status, st)
	}
	status = f.get(t, "/cmd/"+f.host, url.Values{"invocation": {x}}, &st)
	if status != 200 || st.State != CmdGone {
		t.Fatalf("binary poll of a rootfs invocation: %d %+v, want gone (it is another unit)", status, st)
	}
	if status := f.get(t, "/cmd/"+f.host, url.Values{"invocation": {x}, "runtime": {"rootfs"}, "image": {f.imagePath}}, &st); status != 400 {
		t.Errorf("a status poll with an image answered %d", status)
	}
	if status, body := f.post(t, "/stop", url.Values{"host": {f.host}, "role": {"cmd"}, "runtime": {"rootfs"}}); status != 204 {
		t.Fatalf("stop: %d %s", status, body)
	}
	f.ctl.mustHaveCall(t, "stop "+RootfsUnitName(RoleCmd, f.host))
	f.ctl.mustNotHaveCall(t, "stop "+UnitName(RoleCmd, f.host))
}

// The cmd poll is the cmd role's alone (task 11 fix F2): a role field
// naming any other role is a 400 on either runtime, before any unit is
// shown, so runtime=rootfs&role=worker with no worker= never polls the
// rootfs cmd unit as if it were a worker's. role=cmd, or no role, polls.
func TestCmdStatusRefusesARoleOtherThanCmd(t *testing.T) {
	f := rootfsFixture(t)
	x := strings.Repeat("ab", 16)
	fields := "show -p InvocationID,ActiveState,SubState,Result,ExecMainStatus,ExecMainCode "
	f.ctl.set(fields+RootfsUnitName(RoleCmd, f.host), "InvocationID="+x+"\nActiveState=active\nSubState=running\nResult=success\nExecMainStatus=0\nExecMainCode=0\n")
	f.srv.cmdWaitBound = 50 * time.Millisecond
	var st CmdStatus
	for _, rt := range []string{"rootfs", ""} {
		for _, role := range []string{"worker", "run", "seed", "sidecar", "tty", "nonsense"} {
			q := url.Values{"invocation": {x}, "role": {role}}
			if rt != "" {
				q.Set("runtime", rt)
			}
			before := len(f.ctl.snapshot())
			if status := f.get(t, "/cmd/"+f.host, q, &st); status != 400 {
				t.Errorf("runtime=%q role=%s: the cmd poll answered %d, want 400", rt, role, status)
			}
			for _, c := range f.ctl.snapshot()[before:] {
				if strings.HasPrefix(c, "show") {
					t.Errorf("runtime=%q role=%s: a refused poll showed a unit: %s", rt, role, c)
				}
			}
		}
	}
	if status := f.get(t, "/cmd/"+f.host, url.Values{"invocation": {x}, "runtime": {"rootfs"}, "role": {"cmd"}}, &st); status != 200 || st.State != CmdRunning {
		t.Errorf("role=cmd rootfs poll: %d %+v, want running", status, st)
	}
}

// Astra R1 finding 5: a generation, worker or cmd start never lowers a
// populated host slice (the swap may have raised it for the overlap); a
// gen-0 run start always sets it.
func TestRootfsGenStartLeavesAPopulatedSliceAlone(t *testing.T) {
	setsTier := func(calls []string) bool {
		for _, c := range calls {
			if strings.HasPrefix(c, "set-property") && strings.Contains(c, "MemoryMax=") {
				return true
			}
		}
		return false
	}
	// Populated: the generation start leaves the limit alone.
	f := rootfsFixture(t)
	f.populate(t, true)
	if status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 2)); status != 200 {
		t.Fatalf("gen start: %d %s", status, body)
	}
	if setsTier(f.ctl.snapshot()) {
		t.Error("a generation start lowered a populated slice's limit (the swap's raised parent)")
	}
	raw, err := os.ReadFile(filepath.Join(f.srv.DropInDir, RootfsGenUnitName(f.host, 2)+".d", DropInName))
	if err != nil || string(raw) != RootfsGenDropIn(f.host, 2, cgroup.TierChildren) {
		t.Errorf("gen drop-in = %q, %v", raw, err)
	}
	// Cold: the generation start sets it, as startGen does.
	f = rootfsFixture(t)
	f.populate(t, false)
	if status, _ := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 2)); status != 200 || !setsTier(f.ctl.snapshot()) {
		t.Error("a generation start on a cold slice did not set the tier")
	}
	// Cold but the slice already carries the tier: no set-property.
	f = rootfsFixture(t)
	f.populate(t, false)
	unit := RootfsGenUnitName(f.host, 2)
	sh := cgroup.SharesOf(cgroup.TierChildren)
	max := strconv.FormatInt(cgroup.TierChildren.MemoryMax, 10)
	withTier := strings.SplitN(rootfsViewAnswer(f.host, unit, true), "\n\n", 2)[0] + "\n\nSlice=carlos-instances.slice\nNeedDaemonReload=no\nMemoryMax=" + max + "\nMemoryHigh=" + strconv.FormatInt(cgroup.HighOf(cgroup.TierChildren.MemoryMax), 10) + "\nMemorySwapMax=" + max + "\nCPUWeight=" + strconv.Itoa(sh.CPUWeight) + "\nCPUQuotaPerSecUSec=" + cpuQuotaShown(sh.CPUQuotaPercent) + "\nIOWeight=" + strconv.Itoa(sh.IOWeight) + "\n"
	f.ctl.set(rootfsViewShow+" "+unit+" "+SliceName(f.host), withTier)
	if status, _ := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 2)); status != 200 || setsTier(f.ctl.snapshot()) {
		t.Error("a generation start on a slice already at the tier set it again")
	}
	// Populated: a worker start and a cmd start leave it alone too.
	f = rootfsFixture(t)
	f.populate(t, true)
	q := f.startQuery(RoleWorker, "jobs", 0)
	q.Set("worker", "jobs")
	if status, body := f.post(t, "/start", q); status != 200 || setsTier(f.ctl.snapshot()) {
		t.Errorf("a worker start on a populated slice: %d %s, set-property %v", status, body, setsTier(f.ctl.snapshot()))
	}
	f = rootfsFixture(t)
	f.populate(t, true)
	if status, body := f.post(t, "/cmd", f.cmdQuery("release", nil)); status != 200 || setsTier(f.ctl.snapshot()) {
		t.Errorf("a cmd start on a populated slice: %d %s, set-property %v", status, body, setsTier(f.ctl.snapshot()))
	}
	// Populated, gen 0: a run start sets it (a cold instance's own start).
	f = rootfsFixture(t)
	f.populate(t, true)
	if status, _ := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0)); status != 200 || !setsTier(f.ctl.snapshot()) {
		t.Error("a gen-0 run start did not set the tier")
	}
}

// R11, C10: a release that declares jit starts without
// MemoryDenyWriteExecute through root's per-start drop-in, in every role;
// one that does not keeps the line, and a stale jit drop-in is removed
// before its start. Each case first makes one successful start (f.warm), so
// the fresh Server's owed reload is spent and the daemon-reload asserted
// below is the one the changed jit file causes (preflight 2.13).
func TestRootfsJITReleaseStartsWithoutMDWEAndANonJITWithIt(t *testing.T) {
	for _, role := range []string{"run", "gen", "worker", "cmd"} {
		for _, jit := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/jit=%v", role, jit), func(t *testing.T) { rootfsJITStartCase(t, role, jit) })
		}
	}
}

// R11: a session of a jit release runs without MemoryDenyWriteExecute, like
// every other process of it, through Plan 2's own start path: the same
// assertions as the cmd role's, so the two cannot drift.
func TestRootfsTTYStartFollowsTheReleasesJIT(t *testing.T) {
	for _, jit := range []bool{true, false} {
		t.Run(fmt.Sprintf("jit=%v", jit), func(t *testing.T) { rootfsJITStartCase(t, "tty", jit) })
	}
}

// rootfsJITStartCase is one role's jit start: the drop-in written for a jit
// release and removed for a non-jit one, the reload before the start, the
// launch's jit, the post-start check passing on the effective property, and
// a second start reloading only when a stop removed a jit drop-in.
func rootfsJITStartCase(t *testing.T, role string, jit bool) {
	t.Helper()
	oneShot := role == "cmd" || role == "tty" || role == "worker"
	f := rootfsFixture(t)
	f.warm(t)
	f.restageManifest(t, func(m *release.Manifest) { m.JIT = jit })
	unit := f.unitFor(role)
	// A stale drop-in from an earlier jit release of this app.
	if !jit {
		f.plantJITDropIn(t, unit)
	}
	f.answerStart(t, unit, jit)
	if status, body := f.startRole(t, role); status != 200 {
		t.Fatalf("start: %d %s", status, body)
	}
	_, err := os.Stat(filepath.Join(f.srv.DropInDir, unit+".d", JITDropInName))
	if jit && err != nil {
		t.Errorf("jit release: no %s for %s", JITDropInName, unit)
	}
	if !jit && err == nil {
		t.Errorf("non-jit release: %s left for %s", JITDropInName, unit)
	}
	if jit {
		if got, _ := os.ReadFile(filepath.Join(f.srv.DropInDir, unit+".d", JITDropInName)); string(got) != JITDropIn {
			t.Errorf("jit drop-in:\n%s", got)
		}
	}
	f.ctl.mustHaveCallsInOrder(t, "daemon-reload", "start")
	f.ctl.mustHaveCall(t, rootfsPostStartShow+" "+unit)
	l := f.readLaunch(t, RootfsExeDir(f.srv.ExeRoot, f.keyFor(role), roleOf(role)))
	if l.JIT != jit {
		t.Errorf("launch.json jit = %v", l.JIT)
	}
	// A second start that changes no file does not reload (wake
	// latency). A cmd, tty or worker unit must be stopped first (a
	// loaded one is refused), and a stop of a jit unit deletes its jit
	// drop-in, which the next start owes a reload for.
	mark := f.ctl.callCount()
	if oneShot {
		if status, body := f.stopRole(t, role); status != 204 {
			t.Fatalf("stop: %d %s", status, body)
		}
	}
	if status, body := f.startRole(t, role); status != 200 {
		t.Fatalf("second start: %d %s", status, body)
	}
	if jit && oneShot {
		f.ctl.mustHaveCallsInOrderFrom(t, mark, "daemon-reload", "start")
	} else {
		f.ctl.mustNotHaveCallFrom(t, mark, "daemon-reload")
	}
	// The effective-property check is the same one: a session whose loaded
	// MemoryDenyWriteExecute disagrees with the release is stopped, 502.
	if role == "tty" {
		if status, body := f.stopRole(t, role); status != 204 {
			t.Fatalf("stop: %d %s", status, body)
		}
		f.answerStart(t, unit, !jit)
		if status, body := f.startRole(t, role); status != 502 || !strings.Contains(body, "MemoryDenyWriteExecute") {
			t.Errorf("a session whose effective property disagrees: %d %s, want 502", status, body)
		}
	}
}

// C10: the effective property is checked after every start; a unit whose
// MemoryDenyWriteExecute does not match the release's jit is stopped and
// the start answered 502, in both directions.
func TestRootfsJITMismatchStopsTheUnit(t *testing.T) {
	for _, c := range []struct {
		jit       bool
		effective string
	}{{true, "yes"}, {false, "no"}} {
		f := rootfsFixture(t)
		f.restageManifest(t, func(m *release.Manifest) { m.JIT = c.jit })
		unit := RootfsUnitName(RoleRun, f.host)
		f.ctl.set(rootfsPostStartShow, "InvocationID="+strings.Repeat("ab", 16)+"\nSlice="+SliceName(f.host)+"\nControlGroup=/carlos.slice/carlos-instances.slice/"+SliceName(f.host)+"/"+unit+"\nMemoryDenyWriteExecute="+c.effective+"\n")
		status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0))
		if status != 502 || !strings.Contains(body, "MemoryDenyWriteExecute") {
			t.Fatalf("jit=%v effective=%s: %d %s", c.jit, c.effective, status, body)
		}
		f.ctl.mustHaveCall(t, "stop "+unit)
		if _, err := os.Stat(filepath.Join(f.srv.DropInDir, unit+".d", JITDropInName)); err == nil {
			t.Error("the jit drop-in survived a stopped start")
		}
		// The loaded configuration was stale, so the retry reloads.
		if !f.srv.jitReloadOwed() {
			t.Error("a mismatch did not leave a reload owed")
		}
	}
}

// Spec §5.11 "who decides": jit comes from the root-staged manifest and
// nowhere else. A jit field in the query changes nothing.
func TestRootfsJITComesOnlyFromTheStagedManifest(t *testing.T) {
	f := rootfsFixture(t) // manifest: jit false
	unit := RootfsUnitName(RoleRun, f.host)
	f.answerStart(t, unit, false)
	q := f.startQuery(RoleRun, release.ProcessWeb, 0)
	q.Set("jit", "1")
	if status, body := f.post(t, "/start", q); status != 200 {
		t.Fatalf("start: %d %s", status, body)
	}
	if _, err := os.Stat(filepath.Join(f.srv.DropInDir, unit+".d", JITDropInName)); err == nil {
		t.Error("a query field turned jit on")
	}
	if l := f.readLaunch(t, RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleRun)); l.JIT {
		t.Error("launch.json says jit for a manifest that does not")
	}
}

// Astra R2 finding 1: cleanup deletes the jit drop-in without a reload, so
// the next non-jit start of the same unit name finds nothing to remove.
// systemd keeps the unit loaded with MemoryDenyWriteExecute=no until a
// reload (systemd.unit(5)); without one the post-start check would stop a
// healthy non-jit release. f.loadedJIT models exactly that: the effective
// property changes only on daemon-reload.
func TestRootfsNonJITStartAfterJITCleanupReloads(t *testing.T) {
	for _, role := range []string{"run", "worker", "cmd"} {
		t.Run(role, func(t *testing.T) { rootfsNonJITAfterJITCase(t, role) })
	}
}

// Astra R2 finding 1 for sessions: the tty unit's name is reused across
// sessions, so a non-jit session after a jit one is the same stale-load
// case, covered by the same owed reload.
func TestRootfsTTYNonJITSessionAfterAJITOneReloads(t *testing.T) {
	rootfsNonJITAfterJITCase(t, "tty")
}

// rootfsNonJITAfterJITCase is one role's jit start, its stop (which removes
// the jit drop-in and does not reload), then a non-jit start of the same
// unit name, on the loaded-configuration model: it must reload before it
// starts, and pass the post-start check with MemoryDenyWriteExecute=yes.
func rootfsNonJITAfterJITCase(t *testing.T, role string) {
	t.Helper()
	f := rootfsFixture(t)
	f.loadedJIT(t)
	unit := f.unitFor(role)
	f.restageManifest(t, func(m *release.Manifest) { m.JIT = true })
	if status, body := f.startRole(t, role); status != 200 {
		t.Fatalf("jit start: %d %s", status, body)
	}
	mark := f.ctl.callCount()
	if status, body := f.stopRole(t, role); status != 204 {
		t.Fatalf("stop: %d %s", status, body)
	}
	f.ctl.mustNotHaveCallFrom(t, mark, "daemon-reload")
	if _, err := os.Stat(filepath.Join(f.srv.DropInDir, unit+".d", JITDropInName)); err == nil {
		t.Fatal("the stop left the jit drop-in")
	}
	mark = f.ctl.callCount()
	f.restageManifest(t, func(m *release.Manifest) { m.JIT = false })
	if status, body := f.startRole(t, role); status != 200 {
		t.Fatalf("non-jit start after cleanup: %d %s (it started on the cached jit setting)", status, body)
	}
	f.ctl.mustHaveCallsInOrderFrom(t, mark, "daemon-reload", "start")
	if got := f.mdwe(unit); got != "yes" {
		t.Errorf("the non-jit start runs with MemoryDenyWriteExecute=%s", got)
	}
}

// mdwe is the model's effective MemoryDenyWriteExecute for unit now.
func (f *rootfsBox) mdwe(unit string) string {
	f.shared.mu.Lock()
	defer f.shared.mu.Unlock()
	return f.mdweLocked(unit)
}

// The owed reload is cleared only by a reload that succeeds. After a jit
// start and its stop: daemon-reload fails once, so the non-jit start answers
// 502 and no "start" follows; the next start reloads and answers 200. A new
// Server over the same DropInDir and the same loaded model (a restarted
// control service) reloads before its first rootfs start although no file
// changed.
func TestRootfsJITReloadStaysOwedUntilItSucceeds(t *testing.T) {
	f := rootfsFixture(t)
	f.loadedJIT(t)
	unit := RootfsUnitName(RoleRun, f.host)
	f.restageManifest(t, func(m *release.Manifest) { m.JIT = true })
	if status, body := f.startRole(t, "run"); status != 200 {
		t.Fatalf("jit start: %d %s", status, body)
	}
	if status, body := f.stopRole(t, "run"); status != 204 {
		t.Fatalf("stop: %d %s", status, body)
	}
	f.restageManifest(t, func(m *release.Manifest) { m.JIT = false })
	f.ctl.mu.Lock()
	f.ctl.fail["daemon-reload"] = errors.New("exit status 1")
	f.ctl.mu.Unlock()
	mark := f.ctl.callCount()
	if status, body := f.startRole(t, "run"); status != 502 || !strings.Contains(body, "daemon-reload") {
		t.Fatalf("start with a failing reload: %d %s", status, body)
	}
	f.ctl.mustHaveCallsInOrderFrom(t, mark, "daemon-reload")
	f.ctl.mustNotHaveCallFrom(t, mark, "start "+unit)
	if !f.srv.jitReloadOwed() {
		t.Fatal("a failed reload cleared the owed state")
	}
	f.ctl.mu.Lock()
	delete(f.ctl.fail, "daemon-reload")
	f.ctl.mu.Unlock()
	mark = f.ctl.callCount()
	if status, body := f.startRole(t, "run"); status != 200 {
		t.Fatalf("start after the reload recovers: %d %s", status, body)
	}
	f.ctl.mustHaveCallsInOrderFrom(t, mark, "daemon-reload", "start "+unit)
	if f.srv.jitReloadOwed() {
		t.Error("a successful reload left the owed state")
	}
	// The next start changes nothing and reloads nothing.
	if status, body := f.stopRole(t, "run"); status != 204 {
		t.Fatalf("stop: %d %s", status, body)
	}
	mark = f.ctl.callCount()
	if status, body := f.startRole(t, "run"); status != 200 {
		t.Fatalf("ordinary start: %d %s", status, body)
	}
	f.ctl.mustNotHaveCallFrom(t, mark, "daemon-reload")
	// A restarted control service cannot know what systemd holds loaded, so
	// it reloads once before its first rootfs start.
	if status, body := f.stopRole(t, "run"); status != 204 {
		t.Fatalf("stop: %d %s", status, body)
	}
	f2 := f.restart(t)
	if !f2.srv.jitReloadOwed() {
		t.Fatal("a fresh control service owes no reload")
	}
	mark = f2.ctl.callCount()
	if status, body := f2.startRole(t, "run"); status != 200 {
		t.Fatalf("first start after a restart: %d %s", status, body)
	}
	f2.ctl.mustHaveCallsInOrderFrom(t, mark, "daemon-reload", "start "+unit)
}

// A removal that lands while a reload runs stays owed: the reload began
// before it, so systemd may still hold the removed drop-in's unit loaded.
func TestRootfsJITRemovalDuringAReloadStaysOwed(t *testing.T) {
	f := rootfsFixture(t)
	f.ctl.mu.Lock()
	f.ctl.before = map[string]func(){"daemon-reload": func() { f.srv.removeJITDropIn(WorkerUnitName(f.host, "jobs")) }}
	f.ctl.mu.Unlock()
	f.plantJITDropIn(t, WorkerUnitName(f.host, "jobs"))
	if err := f.srv.jitDaemonReload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !f.srv.jitReloadOwed() {
		t.Error("a removal during the reload was counted as reloaded")
	}
	if err := f.srv.jitDaemonReload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.srv.jitReloadOwed() {
		t.Error("the second reload did not clear the owed state")
	}
}

func TestRootfsVerbsAnswer503UnderClaimControl(t *testing.T) {
	f := rootfsFixture(t)
	f.srv.ClaimStop = http.NotFoundHandler()
	for _, path := range []string{"/start", "/stop", "/reset", "/cmd"} {
		if status, _ := f.post(t, path, f.startQuery(RoleRun, release.ProcessWeb, 0)); status != 503 {
			t.Errorf("%s under claim control answered %d", path, status)
		}
	}
	if status := f.get(t, "/cmd/"+f.host, url.Values{"invocation": {"x"}, "runtime": {"rootfs"}}, nil); status != 503 {
		t.Errorf("GET /cmd under claim control answered %d", status)
	}
	// /ready/rootfs is not claim-aware, like /ready.
	if status := f.get(t, RootfsReadyPath, nil, nil); status != 200 {
		t.Errorf("GET %s under claim control answered %d", RootfsReadyPath, status)
	}
	f.ctl.mustNotHaveCall(t, "start ")
}

// Astra R1 finding 6: every client verb reaches the REAL parser. The
// client is wired to f.srv.Handler() over httptest, so a verb whose query
// the parser refuses fails here, not on a box. Preflight 1.8: a 403 from
// root (here, a digest the manifest does not name) comes back from
// StartRootfs, StartRootfsWorker and CmdRootfs as an error that errors.Is
// ErrStagedImage.
func TestClientRootfsVerbsReachTheRealParser(t *testing.T) {
	f := rootfsFixture(t)
	c := f.client(t)
	ctx := context.Background()
	inv, err := c.StartRootfs(ctx, f.host, 0, cgroup.TierChildren.MemoryMax, f.img(release.ProcessWeb))
	if err != nil || len(inv.InvocationID) != 32 {
		t.Fatalf("StartRootfs: %q %v", inv, err)
	}
	f.ctl.mustHaveCall(t, "start "+RootfsUnitName(RoleRun, f.host))
	if inv, err := c.StartRootfs(ctx, f.host, 3, cgroup.TierChildren.MemoryMax, f.img(release.ProcessWeb)); err != nil || len(inv.InvocationID) != 32 {
		t.Fatalf("StartRootfs gen 3: %q %v", inv, err)
	}
	f.ctl.mustHaveCall(t, "start "+RootfsGenUnitName(f.host, 3))
	if inv, err := c.StartRootfsWorker(ctx, f.host, "jobs", cgroup.TierChildren.MemoryMax, f.img("jobs")); err != nil || len(inv.InvocationID) != 32 {
		t.Fatalf("StartRootfsWorker: %q %v", inv, err)
	}
	f.ctl.mustHaveCall(t, "start "+WorkerUnitName(f.host, "jobs"))
	for _, c2 := range []struct {
		role   Role
		gen    uint64
		worker string
		unit   string
	}{{RoleRun, 0, "", RootfsUnitName(RoleRun, f.host)}, {RoleRun, 3, "", RootfsGenUnitName(f.host, 3)}, {RoleWorker, 0, "jobs", WorkerUnitName(f.host, "jobs")}, {RoleCmd, 0, "", RootfsUnitName(RoleCmd, f.host)}} {
		if err := c.StopRootfs(ctx, f.host, c2.role, c2.gen, c2.worker, false); err != nil {
			t.Errorf("StopRootfs(%s, %d, %q): %v", c2.role, c2.gen, c2.worker, err)
		}
		f.ctl.mustHaveCall(t, "stop "+c2.unit)
	}
	inv, err = c.CmdRootfs(ctx, f.host, cgroup.TierChildren.MemoryMax, StagedImage{Path: f.imagePath, Version: rootfsVer, Digest: f.digest, Argv: []string{"bin/rails", "db:migrate:status"}})
	if err != nil || len(inv.InvocationID) != 32 {
		t.Fatalf("CmdRootfs: %q %v", inv, err)
	}
	f.ctl.set("show -p InvocationID,ActiveState,SubState,Result,ExecMainStatus,ExecMainCode "+RootfsUnitName(RoleCmd, f.host), "InvocationID="+inv.InvocationID+"\nActiveState=inactive\nSubState=dead\nResult=success\nExecMainStatus=0\nExecMainCode=exited\n")
	if st, err := c.CmdStatusRootfs(ctx, f.host, inv.InvocationID); err != nil || st.State != CmdDone {
		t.Errorf("CmdStatusRootfs = %+v, %v", st, err)
	}
	if st, err := c.CmdStatus(ctx, f.host, inv.InvocationID); err != nil || st.State != CmdGone {
		t.Errorf("CmdStatus (the binary unit) = %+v, %v, want gone", st, err)
	}
	// Preflight 1.8: root's 403 is ErrStagedImage on the three launch verbs.
	bad := StagedImage{Path: f.imagePath, Version: rootfsVer, Digest: strings.Repeat("0", 64), Process: release.ProcessWeb}
	if _, err := c.StartRootfs(ctx, f.host, 0, cgroup.TierChildren.MemoryMax, bad); !errors.Is(err, ErrStagedImage) {
		t.Errorf("StartRootfs with a bad digest: %v, want ErrStagedImage", err)
	}
	bad.Process = "jobs"
	if _, err := c.StartRootfsWorker(ctx, f.host, "jobs", cgroup.TierChildren.MemoryMax, bad); !errors.Is(err, ErrStagedImage) {
		t.Errorf("StartRootfsWorker with a bad digest: %v, want ErrStagedImage", err)
	}
	bad.Process = "release"
	if err := c.StopRootfs(ctx, f.host, RoleCmd, 0, "", false); err != nil {
		t.Fatalf("StopRootfs(cmd): %v", err)
	}
	if _, err := c.CmdRootfs(ctx, f.host, cgroup.TierChildren.MemoryMax, bad); !errors.Is(err, ErrStagedImage) {
		t.Errorf("CmdRootfs with a bad digest: %v, want ErrStagedImage", err)
	}
	// A 400 is not ErrStagedImage: the request was malformed, not refused.
	if _, err := c.StartRootfs(ctx, f.host, 0, cgroup.TierChildren.MemoryMax, StagedImage{Path: f.imagePath, Version: "../v1", Digest: f.digest, Process: release.ProcessWeb}); err == nil || errors.Is(err, ErrStagedImage) {
		t.Errorf("StartRootfs with a bad version: %v, want a plain error", err)
	}
	// ReadyRootfs: nil on 204, *NotReadyError carrying the report on 503
	// (mirror TestClientReadyIsNilOn204AndCarriesTheReportOn503).
	if err := c.ReadyRootfs(ctx); err != nil {
		t.Errorf("ReadyRootfs with both probes green: %v", err)
	}
	f.srv.setRootfsReport(ProbeReport{Ready: false, Lines: []VerdictLine{{Check: "root-image", Verdict: "fail"}}})
	var nr *NotReadyError
	if err := c.ReadyRootfs(ctx); !errors.As(err, &nr) || len(nr.Report.Lines) == 0 || nr.Report.Lines[0].Check != "root-image" {
		t.Errorf("ReadyRootfs with a failing rootfs probe: %v", err)
	}
	f.srv.setRootfsReport(ProbeReport{Ready: true})
	c.Build = "other"
	var stale *StaleBuildError
	if err := c.ReadyRootfs(ctx); !errors.As(err, &stale) {
		t.Errorf("ReadyRootfs from another build: %v, want StaleBuildError", err)
	}
}

func TestRootfsDropInTexts(t *testing.T) {
	host := "bill-2.example.com"
	wantGen := `# Written by carlos instance-control for one generation; removed when it stops (zero-downtime plan 2).
[Service]
Slice=carlos-instances-bill\x2d2.example.com.slice
BindPaths=/data/instances/bill-2.example.com /run/carlos/instances/bill-2.example.com
ReadWritePaths=/data/instances/bill-2.example.com /run/carlos/instances/bill-2.example.com
WorkingDirectory=/data/instances/bill-2.example.com
RootImage=/run/carlos-control/exe/bill-2.example.com@7/rootfs/run/image
BindReadOnlyPaths=/run/carlos-control/exe/bill-2.example.com@7/rootfs/run/launch.json:/opt/carlos/launch.json /run/carlos-control/exe/bill-2.example.com@7/rootfs/run/resolv.conf:/etc/resolv.conf
StandardOutput=file:/run/carlos/logs/bill-2.example.com@7.run.sock
MemoryMax=1073741824
MemoryHigh=966367638
MemorySwapMax=1073741824
`
	if got := RootfsGenDropIn(host, 7, cgroup.TierChildren); got != wantGen {
		t.Errorf("RootfsGenDropIn =\n%s\nwant\n%s", got, wantGen)
	}
	wantWorker := `# Written by carlos instance-control for one rootfs worker; removed when it stops (rootfs apps plan 2).
[Service]
Slice=carlos-instances-bill\x2d2.example.com.slice
BindPaths=/data/instances/bill-2.example.com /run/carlos/instances/bill-2.example.com
ReadWritePaths=/data/instances/bill-2.example.com /run/carlos/instances/bill-2.example.com
WorkingDirectory=/data/instances/bill-2.example.com
RootImage=/run/carlos-control/exe/bill-2.example.com@jobs/rootfs/worker/image
BindReadOnlyPaths=/run/carlos-control/exe/bill-2.example.com@jobs/rootfs/worker/launch.json:/opt/carlos/launch.json /run/carlos-control/exe/bill-2.example.com@jobs/rootfs/worker/resolv.conf:/etc/resolv.conf
StandardOutput=file:/run/carlos/logs/bill-2.example.com@jobs.worker.sock
`
	if got := WorkerDropIn(host, "jobs", cgroup.TierChildren); got != wantWorker {
		t.Errorf("WorkerDropIn =\n%s\nwant\n%s", got, wantWorker)
	}
	for _, body := range []string{wantGen, wantWorker} {
		if strings.Count(body, "\nSlice=") != 1 || strings.Contains(body, "IPAddressAllow") {
			t.Errorf("drop-in has not exactly one Slice= line, or an allow:\n%s", body)
		}
	}
	if JITDropIn != "# Written by carlos instance-control for one start of a release that declares jit (rootfs apps design §5.11); every start rewrites or removes it.\n[Service]\nMemoryDenyWriteExecute=no\n" {
		t.Errorf("JITDropIn = %q", JITDropIn)
	}
}

// The hash a validation records is the file's, so a later image at the
// same path with other bytes is never vouched for from the cache.
func TestRootfsDigestOfAnotherFileAtTheSamePathIsRehashed(t *testing.T) {
	f := rootfsFixture(t)
	if _, err := f.srv.validateStagedImage(f.host, RoleRun, f.img(release.ProcessWeb)); err != nil {
		t.Fatal(err)
	}
	other := []byte("a different image, renamed into place")
	tmp := f.imagePath + ".tmp"
	if err := os.WriteFile(tmp, other, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, f.imagePath); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(other)
	if _, err := f.srv.validateStagedImage(f.host, RoleRun, f.img(release.ProcessWeb)); !errors.Is(err, ErrStagedImage) {
		t.Fatalf("a replaced image was vouched for: %v", err)
	}
	img := f.img(release.ProcessWeb)
	img.Digest = hex.EncodeToString(sum[:])
	// Its own digest, but the manifest's is the old one: still refused.
	if _, err := f.srv.validateStagedImage(f.host, RoleRun, img); !errors.Is(err, ErrStagedImage) || !strings.Contains(err.Error(), "digest") {
		t.Fatalf("an image the manifest does not name was vouched for: %v", err)
	}
}

// Fix round 1, finding 1: the C5/C10 refusal takes a unit's files only once
// the unit is proven gone: the stop succeeded, systemd reports it inactive,
// and the control group the show reported (a misplaced unit's own, never
// one under the host slice) is absent or empty. A stop that fails, or a
// cgroup that stays populated, keeps the files and says so: a generation
// or worker answers statusGenUnproven, which the client reads as
// ErrGenUnproven; a run unit a 502 naming the unproven termination.
func TestRootfsMisplacedUnitIsRemovedOnlyWhenProvenGone(t *testing.T) {
	misplaced := func(f *rootfsBox, unit string) string {
		return "InvocationID=" + strings.Repeat("ab", 16) + "\nSlice=system.slice\nControlGroup=/system.slice/" + unit + "\nMemoryDenyWriteExecute=no\n"
	}
	// Run unit, jit release (so a jit drop-in exists), stop fails: 502 naming
	// the unproven termination, the layout and the jit drop-in kept, a
	// reload owed all the same.
	f := rootfsFixture(t)
	f.restageManifest(t, func(m *release.Manifest) { m.JIT = true })
	unit := RootfsUnitName(RoleRun, f.host)
	f.ctl.set(rootfsPostStartShow+" "+unit, misplaced(f, unit))
	f.ctl.fail["stop "+unit] = errors.New("exit status 1")
	// systemd reads the unit inactive all the same (the stop job failed for
	// another reason): the failed stop alone must keep the files.
	f.ctl.set("show -p ActiveState --value "+unit, "inactive\n")
	status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0))
	if status != 502 || !strings.Contains(body, "termination unproven") || !strings.Contains(body, "slice") {
		t.Fatalf("stop failed: %d %q", status, body)
	}
	for _, p := range []string{filepath.Join(f.srv.DropInDir, unit+".d", JITDropInName), filepath.Join(RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleRun), RootfsExeLaunch)} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s went although the stop was not proven: %v", p, err)
		}
	}
	if !f.srv.jitReloadOwed() {
		t.Error("no reload owed after a stale MemoryDenyWriteExecute")
	}
	// Run unit, stop succeeds but the reported control group stays populated:
	// unproven too.
	f = rootfsFixture(t)
	f.restageManifest(t, func(m *release.Manifest) { m.JIT = true })
	f.srv.cgroupWaitBudget = 100 * time.Millisecond
	f.ctl.set(rootfsPostStartShow+" "+unit, misplaced(f, unit))
	ev := filepath.Join(f.srv.CgroupRoot, "system.slice", unit, "cgroup.events")
	if err := os.MkdirAll(filepath.Dir(ev), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ev, []byte("populated 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0)); status != 502 || !strings.Contains(body, "termination unproven") {
		t.Fatalf("populated cgroup: %d %q", status, body)
	}
	f.ctl.mustHaveCall(t, "stop "+unit)
	if _, err := os.Stat(filepath.Join(f.srv.DropInDir, unit+".d", JITDropInName)); err != nil {
		t.Errorf("the jit drop-in went although processes remain: %v", err)
	}
	// The same, once the cgroup empties: proven, files taken, a plain 502.
	if err := os.WriteFile(ev, []byte("populated 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0)); status != 502 || strings.Contains(body, "unproven") {
		t.Fatalf("empty cgroup: %d %q", status, body)
	}
	if _, err := os.Stat(filepath.Join(f.srv.DropInDir, unit+".d", JITDropInName)); err == nil {
		t.Error("the jit drop-in survived a proven stop")
	}
	// Generation, stop fails: statusGenUnproven, drop-in and exe directory
	// kept; through the client it is ErrGenUnproven. A worker the same.
	for _, c := range []struct {
		name string
		unit string
		dir  string
		call func(f *rootfsBox) error
	}{
		{"gen", RootfsGenUnitName(f.host, 2), GenKey(f.host, 2), func(f *rootfsBox) error {
			_, err := f.client(t).StartRootfs(context.Background(), f.host, 2, cgroup.TierChildren.MemoryMax, f.img(release.ProcessWeb))
			return err
		}},
		{"worker", WorkerUnitName(f.host, "jobs"), WorkerKey(f.host, "jobs"), func(f *rootfsBox) error {
			_, err := f.client(t).StartRootfsWorker(context.Background(), f.host, "jobs", cgroup.TierChildren.MemoryMax, f.img("jobs"))
			return err
		}},
	} {
		f := rootfsFixture(t)
		f.ctl.set(rootfsPostStartShow+" "+c.unit, misplaced(f, c.unit))
		f.ctl.fail["stop "+c.unit] = errors.New("exit status 1")
		f.ctl.set("show -p ActiveState --value "+c.unit, "inactive\n")
		err := c.call(f)
		if !errors.Is(err, ErrGenUnproven) || !strings.Contains(err.Error(), "termination unproven") {
			t.Fatalf("%s: %v, want ErrGenUnproven", c.name, err)
		}
		if _, err := os.Stat(filepath.Join(f.srv.DropInDir, c.unit+".d", DropInName)); err != nil {
			t.Errorf("%s: drop-in went although the stop failed: %v", c.name, err)
		}
		if _, err := os.Stat(filepath.Join(f.srv.ExeRoot, c.dir)); err != nil {
			t.Errorf("%s: exe directory went although the stop failed: %v", c.name, err)
		}
		// With the stop working, the files go and the answer is a 502 the
		// client does not read as unproven.
		delete(f.ctl.fail, "stop "+c.unit)
		if err := c.call(f); err == nil || errors.Is(err, ErrGenUnproven) {
			t.Fatalf("%s with a working stop: %v, want a plain refusal", c.name, err)
		}
		if _, err := os.Stat(filepath.Join(f.srv.ExeRoot, c.dir)); err == nil {
			t.Errorf("%s: exe directory survived a proven stop", c.name)
		}
	}
}

// Fix round 1, finding 2: the 503 names the first check that is not ok,
// so a service with no probe image (the production stub, "unverified")
// says so rather than "not yet run".
func TestRootfsPreflightNamesTheFirstFailingCheck(t *testing.T) {
	f := rootfsFixture(t)
	f.srv.setRootfsReport(ProbeReport{Ready: false, Lines: []VerdictLine{{Check: "root-image", Verdict: "ok"}, {Check: "rootfs-probe", Verdict: "unverified", Detail: "no probe image on this service"}}})
	if status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0)); status != 503 || !strings.Contains(body, "(rootfs-probe)") {
		t.Fatalf("unverified line: %d %q", status, body)
	}
	// The production stub itself.
	f.srv.ProbeImage = nil
	f.srv.runRootfsProbe(context.Background())
	if status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0)); status != 503 || !strings.Contains(body, "(rootfs-probe)") {
		t.Fatalf("stub report: %d %q", status, body)
	}
	// A fresh service that has not probed at all.
	f.srv.mu.Lock()
	f.srv.rootfsProbed = false
	f.srv.mu.Unlock()
	if status, body := f.post(t, "/start", f.startQuery(RoleRun, release.ProcessWeb, 0)); status != 503 || !strings.Contains(body, "(rootfs-probe)") {
		t.Fatalf("not probed: %d %q", status, body)
	}
}

// Fix round 1, finding 4: a worker's drop-in is written only when its bytes
// change. A second identical start leaves the file's mtime alone (systemd
// would otherwise report NeedDaemonReload for the loaded unit); a file
// whose bytes differ is rewritten.
func TestRootfsWorkerDropInIsWrittenOnlyWhenItsBytesChange(t *testing.T) {
	f := rootfsFixture(t)
	unit := WorkerUnitName(f.host, "jobs")
	q := f.startQuery(RoleWorker, "jobs", 0)
	q.Set("worker", "jobs")
	if status, body := f.post(t, "/start", q); status != 200 {
		t.Fatalf("first start: %d %s", status, body)
	}
	path := filepath.Join(f.srv.DropInDir, unit+".d", DropInName)
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, past, past); err != nil {
		t.Fatal(err)
	}
	// The unit is stopped by its stop verb between starts in production; here
	// the stop would remove the drop-in, so the second start is made with
	// the unit still loaded, which is exactly when the mtime matters.
	if status, body := f.post(t, "/start", q); status != 200 {
		t.Fatalf("second start: %d %s", status, body)
	}
	if fi, err := os.Stat(path); err != nil || !fi.ModTime().Equal(past) {
		t.Errorf("an identical drop-in was rewritten: mtime %v, %v", fi.ModTime(), err)
	}
	// Bytes that differ (a drop-in from an older build) are replaced.
	if err := os.WriteFile(path, []byte(WorkerDropIn(f.host, "jobs", cgroup.TierChildren)+"MemoryMax=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if status, body := f.post(t, "/start", q); status != 200 {
		t.Fatalf("third start: %d %s", status, body)
	}
	if got, _ := os.ReadFile(path); string(got) != WorkerDropIn(f.host, "jobs", cgroup.TierChildren) {
		t.Errorf("a stale drop-in was not rewritten:\n%s", got)
	}
}

// Fix round 1, finding 5, under task 11 fix E6: two starts of the same
// worker (its name is reused) run one after the other under the unit's
// lock, and the leftover sweep refuses while either holds it. Start B is
// issued while start A is inside its systemctl start: it waits. The sweep
// run meanwhile, with systemd (the model) told the unit is inactive,
// leaves the files. A finishes, B runs whole, and the files are B's.
func TestOverlappingWorkerStartsKeepTheSecondStartsFiles(t *testing.T) {
	f := rootfsFixture(t)
	unit := WorkerUnitName(f.host, "jobs")
	q := f.startQuery(RoleWorker, "jobs", 0)
	q.Set("worker", "jobs")
	b := make(chan httpAnswer, 1)
	f.ctl.mu.Lock()
	f.ctl.before = map[string]func(){"start": func() {
		go func() {
			status, body := f.post(t, "/start", q)
			b <- httpAnswer{status, body}
		}()
		select {
		case a := <-b:
			t.Errorf("start B ran whole inside start A's systemctl start: %d %s", a.status, a.body)
			b <- a
		case <-time.After(300 * time.Millisecond):
		}
		f.ctl.set("show -p ActiveState --value "+unit, "inactive\n")
		f.srv.sweepGenLeftovers(context.Background(), nil)
	}}
	f.ctl.mu.Unlock()
	if status, body := f.post(t, "/start", q); status != 200 {
		t.Fatalf("start A: %d %s", status, body)
	}
	select {
	case a := <-b:
		if a.status != 200 {
			t.Fatalf("start B after start A: %d %s", a.status, a.body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("start B did not finish once start A had")
	}
	for _, p := range []string{filepath.Join(f.srv.DropInDir, unit+".d", DropInName), filepath.Join(RootfsExeDir(f.srv.ExeRoot, WorkerKey(f.host, "jobs"), RoleWorker), RootfsExeLaunch)} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s was swept while a start of the unit was in flight: %v", p, err)
		}
	}
	// With both starts done, the same sweep takes the inactive unit's files.
	f.srv.sweepGenLeftovers(context.Background(), nil)
	if _, err := os.Stat(filepath.Join(f.srv.ExeRoot, WorkerKey(f.host, "jobs"))); err == nil {
		t.Error("the sweep left an inactive worker's files once no start was in flight")
	}
}

// httpAnswer is a handler's answer carried out of a goroutine.
type httpAnswer struct {
	status int
	body   string
}

// Task 11 fix E6, the proof-to-removal boundary: a start of the unit
// issued once its termination is proven, before the raw removal, waits for
// the removal (the lock), then lays the unit out afresh and starts it. It
// never runs inside that window, where the removal would then take the
// files of the unit it just started. For a worker and a generation.
func TestAStartIssuedBetweenProofAndRemovalWaitsForTheRemoval(t *testing.T) {
	for _, role := range []string{"worker", "gen"} {
		t.Run(role, func(t *testing.T) {
			f := rootfsFixture(t)
			unit, key := f.unitFor(role), f.keyFor(role)
			launch := RootfsLaunch{Schema: RootfsLaunchSchema, Host: f.host, Process: release.ProcessWeb, Argv: []string{"/app/serve"}, Version: rootfsVer, Digest: f.digest}
			if role == "worker" {
				launch.Process = "jobs"
			}
			// An earlier invocation's files; systemd (the model) reports the
			// unit inactive, so the stop's proof passes.
			if err := f.srv.ensureRootfsExe(key, roleOf(role), f.imagePath, launch); err != nil {
				t.Fatal(err)
			}
			image := filepath.Join(RootfsExeDir(f.srv.ExeRoot, key, roleOf(role)), RootfsExeImage)
			started := make(chan httpAnswer, 1)
			var once sync.Once
			f.srv.rootfsProvenHook = func(u string) {
				if u != unit {
					return
				}
				once.Do(func() {
					go func() {
						status, body := f.startRole(t, role)
						started <- httpAnswer{status, body}
					}()
					select {
					case a := <-started:
						t.Errorf("a start of %s ran whole between its termination proof and its removal: %d %s", unit, a.status, a.body)
						started <- a
					case <-time.After(300 * time.Millisecond):
					}
				})
			}
			if status, body := f.stopRole(t, role); status != 204 {
				t.Fatalf("stop: %d %s", status, body)
			}
			select {
			case a := <-started:
				if a.status != 200 {
					t.Fatalf("the start after the removal: %d %s", a.status, a.body)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the start did not finish once the removal had")
			}
			if _, err := os.Lstat(image); err != nil {
				t.Errorf("the started unit's layout is gone (%v): the removal ran after the start laid it out", err)
			}
		})
	}
}

// Task 11 fix E6, the other order: a stop of the unit issued while a start
// of it is in flight (inside the start's systemctl start) refuses,
// unproven, naming the start, and leaves the layout the start is about to
// run from. For a worker and a generation; the cmd unit's start and stop
// are already serialised by the host's cmd lock, and the generation-zero
// run unit by the legacy start fence (legacystart_test.go).
func TestAStopDuringAStartOfTheSameUnitRefusesAndKeepsItsFiles(t *testing.T) {
	for _, role := range []string{"worker", "gen"} {
		t.Run(role, func(t *testing.T) {
			f := rootfsFixture(t)
			unit, key := f.unitFor(role), f.keyFor(role)
			image := filepath.Join(RootfsExeDir(f.srv.ExeRoot, key, roleOf(role)), RootfsExeImage)
			f.ctl.mu.Lock()
			f.ctl.before = map[string]func(){"start": func() {
				status, body := f.stopRole(t, role)
				if status != statusGenUnproven || !strings.Contains(body, "a start or removal of it is in flight") {
					t.Errorf("a stop during the start: %d %q, want %d naming the start in flight", status, body, statusGenUnproven)
				}
				if _, err := os.Lstat(image); err != nil {
					t.Errorf("the stop took the layout of a unit whose start is in flight: %v", err)
				}
			}}
			f.ctl.mu.Unlock()
			if status, body := f.startRole(t, role); status != 200 {
				t.Fatalf("start: %d %s", status, body)
			}
			if _, err := os.Lstat(image); err != nil {
				t.Errorf("the started unit's layout is gone: %v", err)
			}
			// With the start done, the same stop is proven and takes the files.
			f.ctl.set("show -p ActiveState --value "+unit, "inactive\n")
			if status, body := f.stopRole(t, role); status != 204 {
				t.Fatalf("stop after the start: %d %s", status, body)
			}
			if _, err := os.Lstat(image); err == nil {
				t.Error("the stop after the start left the layout")
			}
		})
	}
}

// Task 11 fix E2a-reverse: the rootfs remover is symmetric with the binary
// one. A binary and a rootfs generation of one host and one number share
// <ExeRoot>/<GenKey>; a rootfs stop takes only rootfs/ and the rootfs
// unit's drop-in directory, leaves the binary generation's app link and
// live directory, and leaves the key's directory while they are there. The
// binary stop that follows takes its own entries and then the empty key.
func TestRootfsRemovalNeverTakesABinaryLayoutOfTheSameGeneration(t *testing.T) {
	f := rootfsFixture(t)
	launch := RootfsLaunch{Schema: RootfsLaunchSchema, Host: f.host, Process: release.ProcessWeb, Argv: []string{"/app/serve"}, Version: rootfsVer, Digest: f.digest}
	if err := f.srv.ensureRootfsExe(GenKey(f.host, 2), RoleRun, f.imagePath, launch); err != nil {
		t.Fatal(err)
	}
	if err := f.srv.ensureGenExe(f.host, 2); err != nil {
		t.Fatal(err)
	}
	if err := f.srv.writeGenDropIn(f.host, 2, cgroup.TierChildren); err != nil {
		t.Fatal(err)
	}
	f.plantJITDropIn(t, RootfsGenUnitName(f.host, 2))
	keyDir := filepath.Join(f.srv.ExeRoot, GenKey(f.host, 2))
	if status, body := f.post(t, "/stop", url.Values{"host": {f.host}, "role": {"run"}, "runtime": {"rootfs"}, "gen": {"2"}}); status != 204 {
		t.Fatalf("rootfs stop: %d %s", status, body)
	}
	for _, p := range []string{filepath.Join(keyDir, "app"), filepath.Join(keyDir, "live"), filepath.Join(f.srv.DropInDir, GenUnitName(f.host, 2)+".d", DropInName)} {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("the rootfs stop took the binary generation's %s: %v", p, err)
		}
	}
	for _, p := range []string{filepath.Join(keyDir, RootfsExeDirName), filepath.Join(f.srv.DropInDir, RootfsGenUnitName(f.host, 2)+".d")} {
		if _, err := os.Lstat(p); err == nil {
			t.Errorf("the rootfs stop left its own %s", p)
		}
	}
	if status, body := f.post(t, "/stop", url.Values{"host": {f.host}, "role": {"run"}, "gen": {"2"}}); status != 204 {
		t.Fatalf("binary stop: %d %s", status, body)
	}
	if _, err := os.Lstat(keyDir); err == nil {
		t.Error("both generations stopped, the shared key directory is still there")
	}
}

// Task 11 fix L4: the proof takes only a hold the two acquisitions made,
// still recorded as the unit's holder. One built by hand, one pointing at
// the live entry without being its holder, one for another unit, and one
// already released are refused with the files kept; the live hold is
// taken.
func TestAFabricatedOrReleasedHoldIsRefusedByTheProof(t *testing.T) {
	f := rootfsFixture(t)
	f.srv.cgroupWaitBudget = 100 * time.Millisecond
	unit := WorkerUnitName(f.host, "jobs")
	real, ok := f.srv.tryHoldRootfsUnit(unit)
	if !ok {
		t.Fatal("the first hold was refused")
	}
	other, _ := f.srv.tryHoldRootfsUnit(RootfsGenUnitName(f.host, 2))
	defer other.release()
	// Another server's live hold of the same unit name, and a detached
	// entry that records its own fabricated hold as the holder (final
	// review L4): neither is this server's live entry.
	g := rootfsFixture(t)
	foreign, ok := g.srv.tryHoldRootfsUnit(unit)
	if !ok {
		t.Fatal("the other server's hold was refused")
	}
	defer foreign.release()
	detachedEntry := &rootfsUnitLock{sem: make(chan struct{}, 1)}
	detached := &rootfsUnitHold{unit: unit, entry: detachedEntry, s: f.srv}
	detachedEntry.holder.Store(detached)
	for name, hold := range map[string]*rootfsUnitHold{
		"nil":              nil,
		"by hand":          {unit: unit},
		"live entry":       {unit: unit, entry: real.entry, s: f.srv},
		"another unit's":   other,
		"another server's": foreign,
		"detached entry":   detached,
	} {
		removed := false
		err := f.srv.removeRootfsUnitFiles(context.Background(), hold, f.host, unit, func() { removed = true })
		if err == nil || !strings.Contains(err.Error(), "removed only under its lock") || removed {
			t.Errorf("%s hold: err = %v, removed = %v; want a refusal and the files kept", name, err, removed)
		}
	}
	removed := false
	if err := f.srv.removeRootfsUnitFiles(context.Background(), real, f.host, unit, func() { removed = true }); err != nil || !removed {
		t.Errorf("the live hold: err = %v, removed = %v", err, removed)
	}
	real.release()
	removed = false
	if err := f.srv.removeRootfsUnitFiles(context.Background(), real, f.host, unit, func() { removed = true }); err == nil || removed {
		t.Errorf("a released hold: err = %v, removed = %v; want a refusal", err, removed)
	}
	real.release() // a second release is nothing
}

// Task 11 fix L2: a lock entry lives while something holds or waits for
// it and goes with the last of them, so the map does not grow by one per
// generation the box has ever started.
func TestRootfsUnitLockEntriesGoWithTheirLastHolder(t *testing.T) {
	f := rootfsFixture(t)
	if n := f.srv.rootfsLockCount(); n != 0 {
		t.Fatalf("%d entries before anything ran", n)
	}
	for _, role := range []string{"worker", "gen", "cmd"} {
		if status, body := f.startRole(t, role); status != 200 {
			t.Fatalf("start %s: %d %s", role, status, body)
		}
		f.ctl.set("show -p ActiveState --value "+f.unitFor(role), "inactive\n")
		if status, body := f.stopRole(t, role); status != 204 {
			t.Fatalf("stop %s: %d %s", role, status, body)
		}
		if n := f.srv.rootfsLockCount(); n != 0 {
			t.Errorf("%d entries after %s's start and stop, want none", n, role)
		}
	}
	hold, ok := f.srv.tryHoldRootfsUnit(f.unitFor("worker"))
	if !ok || f.srv.rootfsLockCount() != 1 {
		t.Fatalf("held: ok = %v, entries = %d, want one", ok, f.srv.rootfsLockCount())
	}
	hold.release()
	if n := f.srv.rootfsLockCount(); n != 0 {
		t.Errorf("%d entries after the release, want none", n)
	}
}

// rootfsLockRefs is how many holds and waits unit's lock entry has now
// (zero when it has no entry): a test orders a waiter against a holder by
// it.
func (s *Server) rootfsLockRefs(unit string) int {
	s.rootfsLocksMu.Lock()
	defer s.rootfsLocksMu.Unlock()
	if e := s.rootfsLocks[unit]; e != nil {
		return e.refs
	}
	return 0
}

// Task 11 fix L3: a start waiting for the unit's lock gives up when its
// request ends first, before any layout: start B, issued while start A is
// inside its systemctl start and whose request ends while it waits for the
// lock, never starts the unit, so systemd sees exactly one start.
//
// The order is explicit (#420): A goes on only once B's handler has seen
// its request end and dropped its reference. A client deadline alone
// raced the server noticing the hang-up: when A's release woke B first, B
// took the lock with a live context and started the unit again.
func TestAStartWhoseRequestEndsWhileWaitingForTheLockLaysNothingOut(t *testing.T) {
	f := rootfsFixture(t)
	unit := WorkerUnitName(f.host, "jobs")
	q := f.startQuery(RoleWorker, "jobs", 0)
	q.Set("worker", "jobs")
	waitRefs := func(want int, what string) bool {
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
			if f.srv.rootfsLockRefs(unit) == want {
				return true
			}
		}
		t.Errorf("the unit's lock never had %d references (%s); it has %d", want, what, f.srv.rootfsLockRefs(unit))
		return false
	}
	f.ctl.mu.Lock()
	f.ctl.before = map[string]func(){"start": func() {
		ctx, cancel := context.WithCancel(context.Background())
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.ts.URL+"/start?"+q.Encode(), nil)
		if err != nil {
			cancel()
			t.Error(err)
			return
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			if resp, err := f.ts.Client().Do(req); err == nil {
				resp.Body.Close()
				t.Errorf("start B answered %d while start A held the unit's lock", resp.StatusCode)
			}
		}()
		defer func() { cancel(); <-done }()
		if !waitRefs(2, "A's hold and B's wait") {
			return
		}
		cancel()
		<-done
		waitRefs(1, "B saw its request end and let go")
	}}
	f.ctl.mu.Unlock()
	if status, body := f.post(t, "/start", q); status != 200 {
		t.Fatalf("start A: %d %s", status, body)
	}
	// A start B that ignored its context would take the lock now, lay the
	// unit out again and ask systemd about it (its view show) before the
	// cancelled-request check stopped it short of systemctl start: so
	// nothing at all may happen for the unit after A answered.
	launch := filepath.Join(RootfsExeDir(f.srv.ExeRoot, WorkerKey(f.host, "jobs"), RoleWorker), RootfsExeLaunch)
	before, err := os.Stat(launch)
	if err != nil {
		t.Fatal(err)
	}
	calls := f.ctl.callCount()
	time.Sleep(300 * time.Millisecond)
	if after := f.ctl.callCount(); after != calls {
		t.Errorf("%d systemctl calls after start A answered, want none: a start whose request ended while it waited must do nothing:\n%s", after-calls, strings.Join(f.ctl.snapshot()[calls:], "\n"))
	}
	if now, err := os.Stat(launch); err != nil || !now.ModTime().Equal(before.ModTime()) || !os.SameFile(before, now) {
		t.Errorf("the worker's launch file was written again after start A answered: a start whose request ended while it waited laid the unit out")
	}
	starts := 0
	for _, c := range f.ctl.snapshot() {
		if c == "start "+unit {
			starts++
		}
	}
	if starts != 1 {
		t.Errorf("systemd saw %d starts of %s, want one", starts, unit)
	}
	if n := f.srv.rootfsLockCount(); n != 0 {
		t.Errorf("%d lock entries left, want none (the waiter dropped its reference)", n)
	}
}

// Final review L3: a request that has already ended takes no hold, even
// when the lock is free (a select with both cases ready may pick either),
// so a start whose client has gone before the lock lays nothing out: on
// the lock itself, and through the start and cmd handlers, whose request
// is cancelled (the client leaves) during the preflight, before the hold.
func TestAnEndedRequestTakesNoHoldAndLaysNothingOut(t *testing.T) {
	f := rootfsFixture(t)
	unit := WorkerUnitName(f.host, "jobs")
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for i := 0; i < 200; i++ {
		if hold, err := f.srv.holdRootfsUnit(cancelled, unit); err == nil {
			hold.release()
			t.Fatalf("iteration %d: an ended request took the free lock", i)
		}
	}
	if n := f.srv.rootfsLockCount(); n != 0 {
		t.Errorf("%d lock entries after the refusals, want none", n)
	}
	if hold, ok := f.srv.tryHoldRootfsUnit(unit); !ok {
		t.Fatal("the lock is not free after the refusals")
	} else {
		hold.release()
	}
	// Through the handlers: the client leaves while root is in the
	// preflight (HostApp, which validateStagedImage asks), before the hold.
	// The start must lay nothing out and ask systemd nothing; ten rounds,
	// since a hold that checked only inside its select would get lucky
	// about half the time.
	hostApp := f.srv.HostApp
	var leave func()
	f.srv.HostApp = func(host string) (string, string, error) {
		if leave != nil {
			leave()
			time.Sleep(50 * time.Millisecond) // the server notices the closed connection
		}
		return hostApp(host)
	}
	for _, c := range []struct {
		role   string
		layout string
	}{
		{"worker", RootfsExeDir(f.srv.ExeRoot, WorkerKey(f.host, "jobs"), RoleWorker)},
		{"cmd", RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleCmd)},
	} {
		for round := 0; round < 10; round++ {
			ctx, cancelReq := context.WithCancel(context.Background())
			leave = cancelReq
			var q url.Values
			path := "/start"
			if c.role == "cmd" {
				path, q = "/cmd", f.cmdQuery("release", nil)
			} else {
				q = f.startQuery(RoleWorker, "jobs", 0)
				q.Set("worker", "jobs")
			}
			calls := f.ctl.callCount()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.ts.URL+path+"?"+q.Encode(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if resp, err := f.ts.Client().Do(req); err == nil {
				resp.Body.Close()
				t.Fatalf("%s round %d: the request answered %d after its client left", c.role, round, resp.StatusCode)
			}
			cancelReq()
			time.Sleep(50 * time.Millisecond) // the handler finishes refusing
			if _, err := os.Lstat(c.layout); err == nil {
				t.Fatalf("%s round %d: the layout was written for a request that had ended", c.role, round)
			}
			for _, call := range f.ctl.snapshot()[calls:] {
				if strings.HasPrefix(call, "start ") || strings.HasPrefix(call, "daemon-reload") {
					t.Fatalf("%s round %d: systemd was asked %q for a request that had ended", c.role, round, call)
				}
			}
		}
	}
	leave = nil
	if n := f.srv.rootfsLockCount(); n != 0 {
		t.Errorf("%d lock entries left, want none", n)
	}
}

// Task 11 fix L1: a removal that panics between its proof and its raw
// removal (here through the test hook; net/http recovers the handler)
// releases the unit's lock all the same, so the next start of the unit is
// not blocked forever behind a hold nobody will release.
func TestAPanicDuringARemovalLeavesTheUnitsLockFree(t *testing.T) {
	f := rootfsFixture(t)
	unit := WorkerUnitName(f.host, "jobs")
	launch := RootfsLaunch{Schema: RootfsLaunchSchema, Host: f.host, Process: "jobs", Argv: []string{"/app/jobs"}, Version: rootfsVer, Digest: f.digest}
	if err := f.srv.ensureRootfsExe(WorkerKey(f.host, "jobs"), RoleWorker, f.imagePath, launch); err != nil {
		t.Fatal(err)
	}
	armed := true
	f.srv.rootfsProvenHook = func(u string) {
		if u == unit && armed {
			armed = false
			panic("the removal's files() path failed")
		}
	}
	q := url.Values{"host": {f.host}, "runtime": {"rootfs"}, "role": {"worker"}, "worker": {"jobs"}}
	req, err := http.NewRequest(http.MethodPost, f.ts.URL+"/stop?"+q.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := f.ts.Client().Do(req); err == nil {
		resp.Body.Close()
		if resp.StatusCode/100 == 2 {
			t.Fatalf("the stop whose removal panicked answered %d", resp.StatusCode)
		}
	}
	if n := f.srv.rootfsLockCount(); n != 0 {
		t.Errorf("%d lock entries after the panic, want none", n)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	sq := f.startQuery(RoleWorker, "jobs", 0)
	sq.Set("worker", "jobs")
	req, err = http.NewRequestWithContext(ctx, http.MethodPost, f.ts.URL+"/start?"+sq.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := f.ts.Client().Do(req)
	if err != nil {
		t.Fatalf("the start after the panicking removal did not finish: %v (the unit's lock was left held)", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("the start after the panicking removal: %d %s", resp.StatusCode, b)
	}
}

// The rootfs probe runs after the binary one, from an image built once per
// service start, through the probe's own rootfs exe layout (the image,
// root's launch and the box's addresses), never with the jit drop-in, and
// /ready/rootfs needs both probes to pass.
func TestRunProbeRunsTheRootfsProbeAndReadyRootfsNeedsBoth(t *testing.T) {
	f := rootfsFixture(t)
	built := 0
	f.srv.ProbeImage = func(dst string) error { built++; return os.WriteFile(dst, []byte("squashfs"), 0o644) }
	f.srv.ProbeOut, f.srv.RootfsProbeOut = f.tmpFile(t, `{"ready":true,"lines":[]}`), f.tmpFile(t, `{"ready":true,"lines":[{"check":"root-image","verdict":"ok"}]}`)
	f.srv.RunProbe(context.Background())
	f.srv.RunProbe(context.Background())
	if built != 1 {
		t.Errorf("probe image built %d times per service start, want 1", built)
	}
	f.ctl.mustHaveCall(t, "start "+RootfsProbeUnit)
	f.ctl.mustHaveCallsInOrder(t, "start "+probeUnit, "start "+RootfsProbeUnit)
	dir := RootfsExeDir(f.srv.ExeRoot, ProbeDirName, RoleRun)
	if !exists(filepath.Join(dir, RootfsExeImage)) || !exists(filepath.Join(dir, RootfsExeLaunch)) || !exists(filepath.Join(dir, ProbeBoxAddrsName)) {
		t.Error("the probe's rootfs exe layout is missing (image, launch.json, box-addrs)")
	}
	if target, err := os.Readlink(filepath.Join(dir, RootfsExeImage)); err != nil || target != f.srv.ProbeImageFile {
		t.Errorf("image link -> %q (%v), want the probe image %s", target, err, f.srv.ProbeImageFile)
	}
	var launch RootfsLaunch
	raw, _ := os.ReadFile(filepath.Join(dir, RootfsExeLaunch))
	if err := json.Unmarshal(raw, &launch); err != nil || launch.Schema != RootfsLaunchSchema || launch.Host != ProbeDirName || launch.Digest != sha256Hex("squashfs") || launch.JIT {
		t.Errorf("probe launch = %+v (%v)", launch, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, ProbeBoxAddrsName)); string(b) != "172.31.7.19\n" {
		t.Errorf("probe box-addrs = %q", b)
	}
	if _, err := os.Stat(filepath.Join(f.srv.DropInDir, RootfsProbeUnit+".d", JITDropInName)); err == nil {
		t.Error("the probe unit got the jit drop-in; it must prove the default (R11)")
	}
	if _, ok := f.srv.ReadyRootfs(); !ok {
		t.Fatal("not rootfs-ready with both probes green")
	}
	// The binary probe failing takes rootfs readiness with it.
	os.WriteFile(f.srv.ProbeOut, []byte(`{"ready":false,"lines":[{"check":"pid1","verdict":"fail"}]}`), 0o644)
	f.srv.RunProbe(context.Background())
	rep, ok := f.srv.ReadyRootfs()
	if ok || rep.Lines[0].Check != "nested" {
		t.Errorf("rootfs ready with the binary probe failing: %v %+v", ok, rep.Lines)
	}
	// The rootfs probe failing a line is not ready, whatever its ready says.
	os.WriteFile(f.srv.ProbeOut, []byte(`{"ready":true,"lines":[]}`), 0o644)
	os.WriteFile(f.srv.RootfsProbeOut, []byte(`{"ready":true,"lines":[{"check":"root-image","verdict":"ok"},{"check":"cgroup-strict","verdict":"fail"}]}`), 0o644)
	f.srv.RunProbe(context.Background())
	if rep, ok := f.srv.ReadyRootfs(); ok || verdictOf(rep, "cgroup-strict") != "fail" {
		t.Errorf("a failing rootfs line left the box ready: %+v", rep.Lines)
	}
	// A probe unit that cannot start (no squashfs on this kernel) is a fail line, never a default.
	f2 := rootfsFixture(t)
	f2.srv.ProbeImage = f.srv.ProbeImage
	f2.ctl.fail["start "+RootfsProbeUnit] = errors.New("exit status 1")
	f2.ctl.answers["start "+RootfsProbeUnit] = "Failed to mount squashfs\n"
	f2.srv.RunProbe(context.Background())
	if rep, ok := f2.srv.ReadyRootfs(); ok || verdictOf(rep, "rootfs-probe-unit") != "fail" {
		t.Errorf("a probe unit that failed to start left the box ready: %+v", rep.Lines)
	}
}

// What the rootfs probe needs before its unit can start: an image, and
// the box's addresses for the box-addrs bind. Without either the unit is
// not started (its RootImage= or a bind source would be missing) and the
// line says why. An unreadable or unparsable report is a fail line too.
func TestRootfsProbeFailsWithoutWhatItsUnitBinds(t *testing.T) {
	f := rootfsFixture(t)
	f.srv.ProbeImage = func(string) error { return errors.New("disk full") }
	f.srv.RunProbe(context.Background())
	if rep, ok := f.srv.ReadyRootfs(); ok || verdictOf(rep, "probe-image") != "fail" {
		t.Errorf("no probe image yet ready: %+v", rep.Lines)
	}
	f.ctl.mustNotHaveCall(t, "start "+RootfsProbeUnit)

	f = rootfsFixture(t)
	f.srv.ProbeImage = func(dst string) error { return os.WriteFile(dst, []byte("squashfs"), 0o644) }
	f.srv.LocalAddrs = func() ([]netip.Prefix, error) { return nil, errors.New("fib_trie: permission denied") }
	f.srv.runRootfsProbe(context.Background()) // RunProbe would stop at resolver-allow, which reads the same addresses
	if rep, ok := f.srv.ReadyRootfs(); ok || verdictOf(rep, "box-addrs") != "fail" {
		t.Errorf("no box-addrs yet ready: %+v", rep.Lines)
	}
	f.ctl.mustNotHaveCall(t, "start "+RootfsProbeUnit)

	f = rootfsFixture(t)
	f.srv.ProbeImage = func(dst string) error { return os.WriteFile(dst, []byte("squashfs"), 0o644) }
	f.srv.RunProbe(context.Background()) // the fixture's rootfs output file does not exist
	if rep, ok := f.srv.ReadyRootfs(); ok || verdictOf(rep, "rootfs-probe-output") != "fail" {
		t.Errorf("no rootfs report yet ready: %+v", rep.Lines)
	}
	os.WriteFile(f.srv.RootfsProbeOut, nil, 0o644) // truncated by a probe that died before printing
	f.srv.RunProbe(context.Background())
	if rep, ok := f.srv.ReadyRootfs(); ok || verdictOf(rep, "rootfs-probe-output") != "fail" {
		t.Errorf("an empty rootfs report yet ready: %+v", rep.Lines)
	}
	// A report that says ready but holds no line, or no ok root-image line,
	// is not the probe image's verdict.
	os.WriteFile(f.srv.RootfsProbeOut, []byte(`{"ready":true,"lines":[]}`), 0o644)
	f.srv.RunProbe(context.Background())
	if rep, ok := f.srv.ReadyRootfs(); ok || verdictOf(rep, "rootfs-probe-output") != "fail" {
		t.Errorf("a report with no lines yet ready: %+v", rep.Lines)
	}
	os.WriteFile(f.srv.RootfsProbeOut, []byte(`{"ready":true,"lines":[{"check":"pid1","verdict":"ok"}]}`), 0o644)
	f.srv.RunProbe(context.Background())
	if rep, ok := f.srv.ReadyRootfs(); ok || verdictOf(rep, "root-image") != "fail" {
		t.Errorf("a report with no root-image line yet ready: %+v", rep.Lines)
	}
	os.WriteFile(f.srv.RootfsProbeOut, []byte(`{"ready":true,"lines":[{"check":"root-image","verdict":"unverified"}]}`), 0o644)
	f.srv.RunProbe(context.Background())
	if _, ok := f.srv.ReadyRootfs(); ok {
		t.Error("a report whose root-image line is not ok yet ready")
	}

	// The probe's exe layout cannot be written: probe-exe, and no start.
	f = rootfsFixture(t)
	f.srv.ProbeImage = func(dst string) error { return os.WriteFile(dst, []byte("squashfs"), 0o644) }
	if err := os.MkdirAll(f.srv.ExeRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.srv.ExeRoot, ProbeDirName), nil, 0o644); err != nil { // a file where the probe's directory goes
		t.Fatal(err)
	}
	f.srv.runRootfsProbe(context.Background())
	if rep, ok := f.srv.ReadyRootfs(); ok || verdictOf(rep, "probe-exe") != "fail" {
		t.Errorf("no probe exe layout yet ready: %+v", rep.Lines)
	}
	f.ctl.mustNotHaveCall(t, "start "+RootfsProbeUnit)
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// The rootfs /tty start is Plan 2's rootfs /cmd branch on the tty role's
// unit and layout (D3): a declared process (console) or an argv body,
// validated and resolved by the same rule; web is refused.
func TestRootfsRowStartsTheRootfsTTYUnit(t *testing.T) {
	f := rootfsFixture(t)
	unit := RootfsUnitName(RoleTTY, f.host)
	status, body := f.post(t, "/tty", f.cmdQuery(release.ProcessConsole, nil))
	if status != 200 {
		t.Fatalf("tty console: %d %s", status, body)
	}
	var resp StartResponse
	if err := json.Unmarshal([]byte(body), &resp); err != nil || len(resp.InvocationID) != 32 {
		t.Errorf("response %s: %v", body, err)
	}
	f.ctl.mustHaveCallsInOrder(t, "start --no-block "+unit, rootfsPostStartShow+" "+unit)
	for _, other := range []string{UnitName(RoleTTY, f.host), UnitName(RoleCmd, f.host), RootfsUnitName(RoleCmd, f.host)} {
		f.ctl.mustNotHaveCall(t, "start --no-block "+other)
	}
	ttyDir := RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleTTY)
	l := f.readLaunch(t, ttyDir)
	if l.Process != release.ProcessConsole || !reflect.DeepEqual(l.Argv, []string{"/app/bin/rails", "console"}) || l.Host != f.host || l.Digest != f.digest {
		t.Errorf("console launch = %+v", l)
	}
	if got, err := os.Readlink(filepath.Join(ttyDir, RootfsExeImage)); err != nil || got != f.imagePath {
		t.Errorf("rootfs/tty/image = %q (%v)", got, err)
	}
	if exists(RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleCmd)) {
		t.Error("a session's start laid out rootfs/cmd/")
	}
	// An argv body (carlos run -it): the cmd launch shape.
	f = rootfsFixture(t)
	if status, body := f.post(t, "/tty", f.cmdQuery("", []string{"bin/rails", "db:migrate:status"})); status != 200 {
		t.Fatalf("tty argv: %d %s", status, body)
	}
	l = f.readLaunch(t, RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleTTY))
	if l.Process != "cmd" || !reflect.DeepEqual(l.Argv, []string{"bin/rails", "db:migrate:status"}) {
		t.Errorf("argv launch = %+v", l)
	}
	// The refusals are the cmd role's, before anything starts.
	for _, bad := range []struct {
		process string
		argv    []string
		status  int
		want    string
	}{{release.ProcessWeb, nil, 403, "web is the run role's process, not a tty's"}, {"", nil, 400, "process"}, {release.ProcessConsole, []string{"x"}, 400, "process"}, {"cron", nil, 403, "cron is not a process this release declares"}} {
		f := rootfsFixture(t)
		status, body := f.post(t, "/tty", f.cmdQuery(bad.process, bad.argv))
		if status != bad.status || !strings.Contains(body, bad.want) {
			t.Errorf("tty process=%q argv=%v: %d %q, want %d with %q", bad.process, bad.argv, status, body, bad.status, bad.want)
		}
		f.ctl.mustNotHaveCall(t, "start")
		if exists(RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleTTY)) {
			t.Errorf("tty process=%q argv=%v: a refused session laid out rootfs/tty/", bad.process, bad.argv)
		}
	}
	// A binary row is never started from an image.
	f = rootfsFixture(t)
	f.srv.HostRuntime = func(string) (string, error) { return "", nil }
	if status, _ := f.post(t, "/tty", f.cmdQuery(release.ProcessConsole, nil)); status != 403 {
		t.Errorf("a rootfs session on a binary row answered %d, want 403", status)
	}
	f.ctl.mustNotHaveCall(t, "start")
	// process= on a binary request (no runtime) is refused.
	if status, body := f.post(t, "/tty", url.Values{"host": {f.host}, "memory_max": {strconv.FormatInt(cgroup.TierChildren.MemoryMax, 10)}, "process": {release.ProcessConsole}}); status != 400 {
		t.Errorf("a binary session naming a process answered %d %s, want 400", status, body)
	}
}

// Rev 2 P1-2: a declared process keeps its own env and working directory;
// an argv with the same command gets web's.
func TestRootfsTTYDeclaredProcessKeepsItsEnvAndDir(t *testing.T) {
	f := rootfsFixture(t)
	f.restageManifest(t, func(m *release.Manifest) {
		m.Processes[release.ProcessWeb] = release.Process{Command: []string{"/app/bin/rails", "console"}, WorkingDir: "/app", Env: map[string]string{"PATH": "/app/bin:/usr/bin", "RAILS_ENV": "production"}}
		m.Processes[release.ProcessConsole] = release.Process{Command: []string{"/app/bin/rails", "console"}, WorkingDir: "/srv/console", Env: map[string]string{"PATH": "/srv/console/bin:/usr/bin", "RAILS_ENV": "console"}}
	})
	dir := RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), RoleTTY)
	if status, body := f.post(t, "/tty", f.cmdQuery(release.ProcessConsole, nil)); status != 200 {
		t.Fatalf("tty console: %d %s", status, body)
	}
	l := f.readLaunch(t, dir)
	if l.Process != release.ProcessConsole || l.WorkingDir != "/srv/console" || l.Env["RAILS_ENV"] != "console" || l.Env["PATH"] != "/srv/console/bin:/usr/bin" {
		t.Errorf("console launch = %+v, want the console's env and working_dir", l)
	}
	if status, body := f.stopRole(t, "tty"); status != 204 {
		t.Fatalf("stop: %d %s", status, body)
	}
	if status, body := f.post(t, "/tty", f.cmdQuery("", []string{"/app/bin/rails", "console"})); status != 200 {
		t.Fatalf("tty argv: %d %s", status, body)
	}
	l = f.readLaunch(t, dir)
	if l.Process != "cmd" || l.WorkingDir != "/app" || l.Env["RAILS_ENV"] != "production" || l.Env["PATH"] != "/app/bin:/usr/bin" {
		t.Errorf("argv launch = %+v, want web's env and working_dir", l)
	}
}

// A session's stop names the rootfs tty unit, takes rootfs/tty/ and the
// unit's jit drop-in through the proof, and leaves rootfs/cmd/ alone.
func TestRootfsTTYStopNamesTheTTYUnit(t *testing.T) {
	f := rootfsFixture(t)
	ttyUnit, cmdUnit := RootfsUnitName(RoleTTY, f.host), RootfsUnitName(RoleCmd, f.host)
	if status, body := f.startRole(t, "cmd"); status != 200 {
		t.Fatalf("cmd: %d %s", status, body)
	}
	if status, body := f.startRole(t, "tty"); status != 200 {
		t.Fatalf("tty beside a running cmd: %d %s", status, body)
	}
	if status, body := f.startRole(t, "tty"); status != 409 {
		t.Fatalf("tty while tty runs: %d %s, want 409", status, body)
	}
	f.plantJITDropIn(t, ttyUnit)
	f.plantJITDropIn(t, cmdUnit)
	iid := provision.InstanceID(f.host)
	q := url.Values{"host": {f.host}, "role": {"tty"}, "runtime": {"rootfs"}}
	if status, body := f.post(t, "/stop", q); status != 204 {
		t.Fatalf("stop: %d %s", status, body)
	}
	if status, body := f.post(t, "/reset", q); status != 204 {
		t.Fatalf("reset: %d %s", status, body)
	}
	f.ctl.mustHaveCall(t, "stop "+ttyUnit)
	f.ctl.mustHaveCall(t, "reset-failed "+ttyUnit)
	for _, other := range []string{cmdUnit, UnitName(RoleTTY, f.host), UnitName(RoleCmd, f.host)} {
		f.ctl.mustNotHaveCall(t, "stop "+other)
		f.ctl.mustNotHaveCall(t, "reset-failed "+other)
	}
	if exists(RootfsExeDir(f.srv.ExeRoot, iid, RoleTTY)) {
		t.Error("rootfs/tty/ survived the session's stop")
	}
	if exists(filepath.Join(f.srv.DropInDir, ttyUnit+".d", JITDropInName)) {
		t.Error("the tty unit's jit drop-in survived its stop")
	}
	if !exists(RootfsExeDir(f.srv.ExeRoot, iid, RoleCmd)) {
		t.Error("a session's stop removed rootfs/cmd/")
	}
	if !exists(filepath.Join(f.srv.DropInDir, cmdUnit+".d", JITDropInName)) {
		t.Error("a session's stop removed the cmd unit's jit drop-in")
	}
	// And the cmd stop leaves a session's layout alone.
	if status, body := f.startRole(t, "tty"); status != 200 {
		t.Fatalf("tty again: %d %s", status, body)
	}
	if status, body := f.stopRole(t, "cmd"); status != 204 {
		t.Fatalf("cmd stop: %d %s", status, body)
	}
	if exists(RootfsExeDir(f.srv.ExeRoot, iid, RoleCmd)) {
		t.Error("rootfs/cmd/ survived the command's stop")
	}
	if !exists(RootfsExeDir(f.srv.ExeRoot, iid, RoleTTY)) {
		t.Error("a command's stop removed rootfs/tty/")
	}
	// An unproven tty stop keeps its files and answers 502.
	f.ctl.set("show -p ActiveState --value "+ttyUnit, "active\n")
	f.srv.cgroupWaitBudget = 50 * time.Millisecond
	if status, body := f.post(t, "/stop", q); status != 502 || !strings.Contains(body, "termination unproven") {
		t.Errorf("an unproven tty stop: %d %s, want 502", status, body)
	}
	if !exists(RootfsExeDir(f.srv.ExeRoot, iid, RoleTTY)) {
		t.Error("an unproven tty stop removed rootfs/tty/")
	}
}

// PF-7 on the rootfs branch: a rootfs cmd start held mid-flight does not
// hold up a rootfs session's start on the same host.
func TestRootfsTTYAndCmdLocksAreSeparate(t *testing.T) {
	f := rootfsFixture(t)
	f.warm(t)
	entered, release := holdStart(t, f.ctl)
	cmdDone := make(chan int, 1)
	go func() { s, _ := f.startRole(t, "cmd"); cmdDone <- s }()
	awaitEntered(t, entered)
	ttyDone := make(chan int, 1)
	go func() { s, _ := f.startRole(t, "tty"); ttyDone <- s }()
	select {
	case code := <-ttyDone:
		if code != 200 {
			t.Errorf("rootfs tty beside a held rootfs cmd start: %d", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a rootfs session start waited behind a rootfs cmd start's lock")
	}
	release()
	if code := <-cmdDone; code != 200 {
		t.Errorf("the held rootfs cmd start: %d", code)
	}
}

// PF-6: the fifth verb. The rootfs session poll reads the rootfs tty unit
// and never the binary tty unit or either cmd unit.
func TestTTYStatusRootfsPollsTheRootfsTTYUnit(t *testing.T) {
	f := rootfsFixture(t)
	c := f.client(t)
	ctx := context.Background()
	x := strings.Repeat("ab", 16)
	fields := cmdShowAll + " "
	f.ctl.set(fields+RootfsUnitName(RoleTTY, f.host), "InvocationID="+x+"\nActiveState=inactive\nSubState=dead\nResult=success\nExecMainStatus=0\nExecMainCode=exited\n")
	for _, other := range []string{UnitName(RoleTTY, f.host), UnitName(RoleCmd, f.host), RootfsUnitName(RoleCmd, f.host)} {
		f.ctl.set(fields+other, "InvocationID="+x+"\nActiveState=active\nSubState=running\nResult=success\nExecMainStatus=0\nExecMainCode=0\n")
	}
	f.srv.cmdWaitBound = 50 * time.Millisecond
	st, err := c.TTYStatusRootfs(ctx, f.host, x)
	if err != nil || st.State != CmdDone {
		t.Fatalf("TTYStatusRootfs = %+v, %v, want done", st, err)
	}
	f.ctl.mustHaveCall(t, fields+RootfsUnitName(RoleTTY, f.host))
	for _, other := range []string{UnitName(RoleTTY, f.host), UnitName(RoleCmd, f.host), RootfsUnitName(RoleCmd, f.host)} {
		f.ctl.mustNotHaveCall(t, fields+other)
	}
	// The other three verbs each read their own unit.
	for _, c2 := range []struct {
		poll func() (CmdStatus, error)
		unit string
	}{
		{func() (CmdStatus, error) { return c.TTYStatus(ctx, f.host, x) }, UnitName(RoleTTY, f.host)},
		{func() (CmdStatus, error) { return c.CmdStatus(ctx, f.host, x) }, UnitName(RoleCmd, f.host)},
		{func() (CmdStatus, error) { return c.CmdStatusRootfs(ctx, f.host, x) }, RootfsUnitName(RoleCmd, f.host)},
	} {
		f.ctl.reset()
		if st, err := c2.poll(); err != nil || st.State != CmdRunning {
			t.Errorf("poll of %s = %+v, %v, want running", c2.unit, st, err)
		}
		f.ctl.mustHaveCall(t, fields+c2.unit)
	}
}

// Every tty client verb reaches the real parser, and root's 403 on the
// rootfs session start is ErrStagedImage, as CmdRootfs's is.
func TestClientTTYRootfsReachesTheRealParser(t *testing.T) {
	f := rootfsFixture(t)
	c := f.client(t)
	ctx := context.Background()
	img := f.img(release.ProcessConsole)
	inv, err := c.TTYRootfs(ctx, f.host, cgroup.TierChildren.MemoryMax, img)
	if err != nil || len(inv.InvocationID) != 32 {
		t.Fatalf("TTYRootfs: %q %v", inv, err)
	}
	f.ctl.mustHaveCall(t, "start --no-block "+RootfsUnitName(RoleTTY, f.host))
	if err := c.StopRootfs(ctx, f.host, RoleTTY, 0, "", false); err != nil {
		t.Fatalf("StopRootfs(tty): %v", err)
	}
	f.ctl.mustHaveCall(t, "stop "+RootfsUnitName(RoleTTY, f.host))
	if inv, err := c.TTYRootfs(ctx, f.host, cgroup.TierChildren.MemoryMax, StagedImage{Path: f.imagePath, Version: rootfsVer, Digest: f.digest, Argv: []string{"bin/rails", "console"}}); err != nil || len(inv.InvocationID) != 32 {
		t.Fatalf("TTYRootfs argv: %q %v", inv, err)
	}
	if err := c.StopRootfs(ctx, f.host, RoleTTY, 0, "", false); err != nil {
		t.Fatalf("StopRootfs(tty): %v", err)
	}
	bad := img
	bad.Digest = strings.Repeat("0", 64)
	if _, err := c.TTYRootfs(ctx, f.host, cgroup.TierChildren.MemoryMax, bad); !errors.Is(err, ErrStagedImage) {
		t.Errorf("TTYRootfs with a bad digest: %v, want ErrStagedImage", err)
	}
	web := img
	web.Process = release.ProcessWeb
	if _, err := c.TTYRootfs(ctx, f.host, cgroup.TierChildren.MemoryMax, web); !errors.Is(err, ErrStagedImage) {
		t.Errorf("TTYRootfs of web: %v, want ErrStagedImage", err)
	}
	both := img
	both.Argv = []string{"x"}
	if _, err := c.TTYRootfs(ctx, f.host, cgroup.TierChildren.MemoryMax, both); !errors.Is(err, ErrStartRefused) {
		t.Errorf("TTYRootfs with a process and an argv: %v, want ErrStartRefused (400)", err)
	}
}

// The sweep lists both tty templates and takes each one's files: the
// binary session's tty-app and tty-live, the rootfs session's rootfs/tty/
// and its jit drop-in.
func TestSweepCoversTTYUnits(t *testing.T) {
	f := rootfsFixture(t)
	const binHost = "blog.example.com"
	binTTY, rootTTY := UnitName(RoleTTY, binHost), RootfsUnitName(RoleTTY, f.host)
	f.ctl.set("list-units", binTTY+" loaded active running\n"+rootTTY+" loaded active running\n")
	f.ctl.set("list-jobs", "")
	f.ctl.set("show -p ActiveState --value", "inactive\n")
	binIID, iid := provision.InstanceID(binHost), provision.InstanceID(f.host)
	if err := ensureExeAs(f.srv.ExeRoot, binIID, filepath.Join(LiveDir, binHost), binHost, TTYExeApp, TTYExeLive); err != nil {
		t.Fatal(err)
	}
	if err := ensureExeAs(f.srv.ExeRoot, binIID, filepath.Join(LiveDir, binHost), binHost, CmdExeApp, CmdExeLive); err != nil {
		t.Fatal(err)
	}
	for _, role := range []Role{RoleTTY, RoleCmd} {
		if err := os.MkdirAll(RootfsExeDir(f.srv.ExeRoot, iid, role), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.plantJITDropIn(t, rootTTY)
	status, body := f.post(t, "/sweep", nil)
	if status != 200 {
		t.Fatalf("sweep: %d %s", status, body)
	}
	f.ctl.mustHaveCall(t, "stop "+binTTY)
	f.ctl.mustHaveCall(t, "stop "+rootTTY)
	for _, name := range []string{TTYExeApp, TTYExeLive} {
		if _, err := os.Lstat(filepath.Join(f.srv.ExeRoot, binIID, name)); !os.IsNotExist(err) {
			t.Errorf("%s survived the sweep (%v)", name, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(f.srv.ExeRoot, binIID, CmdExeApp)); err != nil {
		t.Errorf("the sweep of a session took cmd-app: %v", err)
	}
	if exists(RootfsExeDir(f.srv.ExeRoot, iid, RoleTTY)) {
		t.Error("rootfs/tty/ survived the sweep")
	}
	if !exists(RootfsExeDir(f.srv.ExeRoot, iid, RoleCmd)) {
		t.Error("the sweep of a session took rootfs/cmd/")
	}
	if exists(filepath.Join(f.srv.DropInDir, rootTTY+".d", JITDropInName)) {
		t.Error("the rootfs session's jit drop-in survived the sweep")
	}
	listed := false
	for _, call := range f.ctl.snapshot() {
		if strings.HasPrefix(call, "list-units") {
			listed = true
			for _, p := range []string{UnitPrefixTTY, UnitPrefixRootfsTTY, UnitPrefixCmd, UnitPrefixRootfsCmd} {
				if !strings.Contains(call, p+"*.service") {
					t.Errorf("sweep does not list %s", p)
				}
			}
		}
	}
	if !listed {
		t.Error("no list-units call")
	}
}

// Plan 6 Task 7a (Call A1): the lease's kill of a one-shot unit. /stop with
// runtime=rootfs, a one-shot role and kill=1 kills the role's rootfs unit
// outright (SIGKILL, then stop), waits for its cgroup to empty, and only
// then removes its layout: 204. A cgroup that stays populated answers
// statusGenUnproven with the layout kept.
func TestRootfsOneShotStopKills(t *testing.T) {
	for _, role := range []string{"cmd", "tty"} {
		t.Run(role, func(t *testing.T) {
			f := rootfsFixture(t)
			f.srv.cgroupWaitBudget = 100 * time.Millisecond
			unit := RootfsUnitName(roleOf(role), f.host)
			if status, body := f.startRole(t, role); status != 200 {
				t.Fatalf("start %s: %d %s", role, status, body)
			}
			dir := RootfsExeDir(f.srv.ExeRoot, provision.InstanceID(f.host), roleOf(role))
			if !exists(dir) {
				t.Fatalf("no layout for the %s unit", role)
			}
			q := url.Values{"host": {f.host}, "role": {role}, "runtime": {"rootfs"}, "kill": {"1"}}

			// Populated: the kill is unproven and the layout stays.
			ev := filepath.Join(f.srv.CgroupRoot, parentSlices, SliceName(f.host), unit, "cgroup.events")
			if err := os.MkdirAll(filepath.Dir(ev), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(ev, []byte("populated 1\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			from := len(f.ctl.snapshot())
			if status, body := f.post(t, "/stop", q); status != statusGenUnproven || !strings.Contains(body, "termination unproven") {
				t.Fatalf("an unproven kill: %d %s, want %d", status, body, statusGenUnproven)
			}
			f.ctl.mustHaveCallsInOrderFrom(t, from, "kill --signal=SIGKILL "+unit, "stop "+unit)
			if !exists(dir) {
				t.Fatal("an unproven kill removed the layout")
			}

			// The cgroup empty, but systemd still reports the unit active:
			// the layout's proof refuses, and a kill's answer says so as
			// statusGenUnproven, the layout kept.
			if err := os.WriteFile(ev, []byte("populated 0\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			f.ctl.set("show -p ActiveState --value "+unit, "active\n")
			if status, body := f.post(t, "/stop", q); status != statusGenUnproven || !strings.Contains(body, "termination unproven") {
				t.Fatalf("a kill whose unit still reads active: %d %s, want %d", status, body, statusGenUnproven)
			}
			if !exists(dir) {
				t.Fatal("a kill whose unit still reads active removed the layout")
			}
			f.ctl.set("show -p ActiveState --value "+unit, "inactive\n")

			// Proven: the same kill removes it.
			from = len(f.ctl.snapshot())
			if status, body := f.post(t, "/stop", q); status != http.StatusNoContent {
				t.Fatalf("a proven kill: %d %s, want 204", status, body)
			}
			f.ctl.mustHaveCallsInOrderFrom(t, from, "kill --signal=SIGKILL "+unit, "stop "+unit)
			if exists(dir) {
				t.Fatal("the layout survived a proven kill")
			}
			for _, other := range []string{UnitName(roleOf(role), f.host), RootfsGenUnitName(f.host, 2)} {
				f.ctl.mustNotHaveCall(t, "kill --signal=SIGKILL "+other)
			}
		})
	}
}

// kill=1 stays off every other stop: a rootfs worker's, a binary one-shot
// role's, and the run unit's with no generation are 400; a generation's
// stop takes it as before.
func TestKillStaysOffTheOtherStops(t *testing.T) {
	f := rootfsFixture(t)
	for _, q := range []url.Values{
		{"host": {f.host}, "role": {"worker"}, "worker": {"jobs"}, "runtime": {"rootfs"}, "kill": {"1"}},
		{"host": {f.host}, "role": {"cmd"}, "kill": {"1"}},
		{"host": {f.host}, "role": {"tty"}, "kill": {"1"}},
		{"host": {f.host}, "role": {"run"}, "kill": {"1"}},
		{"host": {f.host}, "role": {"run"}, "runtime": {"rootfs"}, "kill": {"1"}},
		{"host": {f.host}, "role": {"cmd"}, "runtime": {"rootfs"}, "kill": {"true"}},
	} {
		before := len(f.ctl.snapshot())
		if status, body := f.post(t, "/stop", q); status != http.StatusBadRequest || !strings.Contains(body, "kill=1 belongs to a generation stop only") {
			t.Errorf("%v: %d %s, want 400", q, status, body)
		}
		if calls := f.ctl.snapshot()[before:]; len(calls) != 0 {
			t.Errorf("%v: a refused stop asked systemd %v", q, calls)
		}
	}
	if status, body := f.post(t, "/stop", url.Values{"host": {f.host}, "role": {"run"}, "gen": {"3"}, "kill": {"1"}}); status == http.StatusBadRequest {
		t.Errorf("a generation's kill: %d %s, want it taken", status, body)
	}
	f.ctl.mustHaveCall(t, "kill --signal=SIGKILL "+GenUnitName(f.host, 3))
}

// The client types an unproven one-shot kill as ErrGenUnproven, as it does
// a generation's or a worker's; an unproven plain stop of the cmd unit
// stays a plain error.
func TestStopRootfsTypesAnUnprovenOneShotKill(t *testing.T) {
	f := rootfsFixture(t)
	f.srv.cgroupWaitBudget = 100 * time.Millisecond
	c := f.client(t)
	ctx := context.Background()
	if status, body := f.startRole(t, "cmd"); status != 200 {
		t.Fatalf("cmd: %d %s", status, body)
	}
	unit := RootfsUnitName(RoleCmd, f.host)
	ev := filepath.Join(f.srv.CgroupRoot, parentSlices, SliceName(f.host), unit, "cgroup.events")
	if err := os.MkdirAll(filepath.Dir(ev), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ev, []byte("populated 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := c.StopRootfs(ctx, f.host, RoleCmd, 0, "", true); !errors.Is(err, ErrGenUnproven) {
		t.Fatalf("an unproven one-shot kill: %v, want ErrGenUnproven", err)
	}
	f.ctl.set("show -p ActiveState --value "+unit, "active\n")
	if err := c.StopRootfs(ctx, f.host, RoleCmd, 0, "", false); err == nil || errors.Is(err, ErrGenUnproven) {
		t.Fatalf("an unproven plain cmd stop: %v, want a plain error", err)
	}
}
