package activator

// Rootfs apps Plan 3, Group W, Task W1a: the agent's half of a rootfs
// worker. A worker of a rootfs generation starts from that generation's
// image with that generation's environment, is observed, stopped and
// proven gone through the rootfs worker unit, and through nothing else.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// workerUnits is per-unit systemd and cgroup state for the worker tests.
// A unit not set is inactive, not loaded and has no cgroup. stopEmpties
// makes a stop of a role leave that role's units inactive and empty, as a
// proven stop by root does.
type workerUnits struct {
	mu          sync.Mutex
	m           map[string]workerUnitState
	read        []string // every unit whose cgroup was read
	stopEmpties bool
	// main is a unit's ExecMainCode and ExecMainStatus, with the
	// invocation they belong to (setMain); a unit not set has none.
	main map[string][3]string
}

type workerUnitState struct {
	active, inv string
	populated   bool
}

func newWorkerUnits() *workerUnits {
	return &workerUnits{m: map[string]workerUnitState{}, stopEmpties: true}
}

func (u *workerUnits) set(unit, active, inv string, populated bool) {
	u.mu.Lock()
	u.m[unit] = workerUnitState{active, inv, populated}
	u.mu.Unlock()
}

func (u *workerUnits) state(_ context.Context, unit string) (string, string, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	s, ok := u.m[unit]
	if !ok {
		return "inactive", "", nil
	}
	return s.active, s.inv, nil
}

// setMain sets what systemd holds of unit's main process: the invocation,
// ExecMainCode and ExecMainStatus.
func (u *workerUnits) setMain(unit, inv, code, status string) {
	u.mu.Lock()
	if u.main == nil {
		u.main = map[string][3]string{}
	}
	u.main[unit] = [3]string{inv, code, status}
	u.mu.Unlock()
}

// mainExit is the fake UnitMainExit: an unset unit answers as systemd
// does for one that never ran, code and status 0. The clean-exit policy is
// the one the unit's template ships (shippedSuccessExitStatus), as systemd
// would load it.
func (u *workerUnits) mainExit(_ context.Context, unit string) (MainExit, error) {
	policy, err := shippedSuccessExitStatus(unit)
	if err != nil {
		return MainExit{}, err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	m, ok := u.main[unit]
	if !ok {
		return MainExit{Code: "0", Status: "0", SuccessExitStatus: policy}, nil
	}
	return MainExit{Invocation: m[0], Code: m[1], Status: m[2], SuccessExitStatus: policy}, nil
}

// shippedSuccessExitStatus is the SuccessExitStatus= of the template unit
// is an instance of, read from the unit files the platform ships
// (internal/host/units); "" when the template declares none.
func shippedSuccessExitStatus(unit string) (string, error) {
	at := strings.Index(unit, "@")
	if at < 0 {
		return "", fmt.Errorf("%s is not a template's instance", unit)
	}
	raw, err := os.ReadFile(filepath.Join("..", "host", "units", unit[:at+1]+".service"))
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if v, ok := strings.CutPrefix(line, "SuccessExitStatus="); ok {
			return strings.TrimSpace(v), nil
		}
	}
	return "", nil
}

func (u *workerUnits) events(_ string, unit string) (bool, bool, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.read = append(u.read, unit)
	s := u.m[unit]
	return s.populated, s.populated, nil
}

func (u *workerUnits) readUnits() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.read)
}

// stopped is the fake control's stop hook: a worker stop empties every
// worker unit, any other stop every other unit.
func (u *workerUnits) stopped(_ string, role instancectl.Role) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.stopEmpties {
		return
	}
	for name, s := range u.m {
		if strings.HasPrefix(name, instancectl.UnitPrefixRootfsWorker) == (role == instancectl.RoleWorker) {
			u.m[name] = workerUnitState{"inactive", s.inv, false}
		}
	}
}

// newWorkerBackend is newRootfsBackend with generations on and per-unit
// state: every rootfs gate passes and acme/shop is staged.
func newWorkerBackend(t *testing.T) (*ExecBackend, *fakeControl, registry.Route, *workerUnits) {
	t.Helper()
	b, ctl := newRootfsBackend(t)
	b.GenContainment = true
	units := newWorkerUnits()
	b.UnitState, b.CgroupEvents, b.UnitMainExit = units.state, units.events, units.mainExit
	ctl.stopHook = units.stopped
	return b, ctl, rootfsRoute(b), units
}

// startWorkerWeb starts rootfs web generation 7 of acme/shop v2 through
// the real backend, envFile as the instance's own file, and returns its
// handle and generation.
func startWorkerWeb(t *testing.T, b *ExecBackend, ctl *fakeControl, rt registry.Route, units *workerUnits, envFile string) (*unitProc, Gen) {
	t.Helper()
	writeInstanceEnv(t, b, rt, envFile)
	id := stagedRootfsIdentity(t, b, "v2")
	sock := nestedGenSocketIn(b.pathsFor(rt).runDir, 7)
	units.set(instancectl.RootfsGenUnitName(rt.Host, 7), "active", "inv1", true)
	ctl.onStart = serveHealthy(t, sock)
	p, g, err := b.StartGenExe(context.Background(), rt, 7, true, id)
	if err != nil {
		t.Fatalf("StartGenExe: %v", err)
	}
	t.Cleanup(func() { p.Stop(context.Background()) }) //nolint:errcheck
	if g.Build != "v2" || g.StagedPath != id.StagedPath || g.Digest != id.Digest || g.Control != sock+".control" {
		t.Fatalf("web generation = %+v", g)
	}
	return p.(*unitProc), g
}

// stagedWorkerGen is generation 7 of acme/shop v2 as a Gen, staged, for a
// test whose web handle is not a started one.
func stagedWorkerGen(t *testing.T, b *ExecBackend, rt registry.Route) Gen {
	t.Helper()
	id := stagedRootfsIdentity(t, b, "v2")
	sock := nestedGenSocketIn(b.pathsFor(rt).runDir, 7)
	return Gen{N: 7, Socket: sock, Control: sock + ".control", Build: id.Version, StagedPath: id.StagedPath, Digest: id.Digest, Tier: b.GenTier(rt, id.Version)}
}

func workerLaunchPath(b *ExecBackend, rt registry.Route, name string) string {
	return filepath.Join(b.pathsFor(rt).dataDir, instancectl.WorkerLaunchFileName(name))
}

// socketBound reports whether something accepts on the unix socket path.
func socketBound(path string) bool {
	c, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func stopWorker(t *testing.T, p Proc) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := p.Stop(ctx); err != nil {
		t.Errorf("stop the worker: %v", err)
	}
}

func TestRootfsWorkerLaunchIsTheGenerationsEnv(t *testing.T) {
	t.Parallel()
	b, ctl, rt, units := newWorkerBackend(t)
	web, g := startWorkerWeb(t, b, ctl, rt, units, "SHOP_MODE=live\nCARLOS_SOCKET=/run/carlos/other.sock\n")
	if web.ctl == nil {
		t.Fatal("the web generation's control listener did not bind; this test needs it bound")
	}
	units.set(instancectl.WorkerUnitName(rt.Host, "jobs"), "active", "inv1", true)
	before := len(ctl.callList())
	wp, err := b.LaunchRootfsWorker(context.Background(), rt, "jobs", g, web)
	if err != nil {
		t.Fatalf("LaunchRootfsWorker: %v", err)
	}
	t.Cleanup(func() { stopWorker(t, wp) })
	want := fmt.Sprintf("start-rootfs-worker %s jobs memory_max=%d process=jobs version=%s", rt.Host, g.Tier.MemoryMax, g.Build)
	if calls := ctl.callList()[before:]; !slices.Equal(calls, []string{want}) {
		t.Fatalf("root was asked %q, want exactly %q", calls, want)
	}
	if img := ctl.lastRootfsImage(); img.Path != g.StagedPath || img.Digest != g.Digest || img.Version != g.Build || img.Process != "jobs" || len(img.Argv) != 0 {
		t.Errorf("image named to root = %+v, want the generation's with process jobs", img)
	}
	l := readLaunchNamed(t, b, rt, instancectl.WorkerLaunchFileName("jobs"))
	if l.Schema != instancectl.LaunchSchemaRootfs || l.Runtime != registry.RuntimeRootfsV1 || l.Process != "jobs" || l.Host != rt.Host || len(l.Argv) != 0 {
		t.Errorf("worker launch = %+v", l)
	}
	p := b.pathsFor(rt)
	if wantEnv := rootfsLaunchEnv(b.rootfsWorkerVars(rt, g, p.dbPath, web.LaunchEnv(), true)); !slices.Equal(l.Env, wantEnv) {
		t.Errorf("worker env:\n%s\nwant rootfsLaunchEnv(rootfsWorkerVars):\n%s", strings.Join(l.Env, "\n"), strings.Join(wantEnv, "\n"))
	}
	env := envMap(t, l.Env)
	if env["CARLOS_SOCKET"] != rt.Socket || env["CARLOS_CONTROL_SOCKET"] != g.Control || env["CARLOS_DB"] != rt.DBPath || env["SHOP_MODE"] != "live" {
		t.Errorf("socket %q control %q db %q mode %q; want %q, %q, %q, live", env["CARLOS_SOCKET"], env["CARLOS_CONTROL_SOCKET"], env["CARLOS_DB"], env["SHOP_MODE"], rt.Socket, g.Control, rt.DBPath)
	}
	// The web generation's own launch file, less its socket, is the
	// worker's, less its socket.
	webEnv := envMap(t, readLaunchNamed(t, b, rt, instancectl.GenLaunchFileName(7)).Env)
	if webEnv["CARLOS_SOCKET"] != g.Socket {
		t.Fatalf("web's socket %q, want %q", webEnv["CARLOS_SOCKET"], g.Socket)
	}
	delete(webEnv, "CARLOS_SOCKET")
	delete(env, "CARLOS_SOCKET")
	if !mapsEqual(webEnv, env) {
		t.Errorf("worker env less CARLOS_SOCKET:\n%v\nweb env less CARLOS_SOCKET:\n%v", env, webEnv)
	}

	// A web handle whose control listener never bound: no control socket
	// for the worker either.
	units.set(instancectl.WorkerUnitName(rt.Host, "mail"), "active", "inv1", true)
	unbound := &unitProc{launchEnv: web.LaunchEnv()}
	mp, err := b.LaunchRootfsWorker(context.Background(), rt, "mail", g, unbound)
	if err != nil {
		t.Fatalf("LaunchRootfsWorker beside an unbound listener: %v", err)
	}
	t.Cleanup(func() { stopWorker(t, mp) })
	menv := envMap(t, readLaunchNamed(t, b, rt, instancectl.WorkerLaunchFileName("mail")).Env)
	if v, ok := menv["CARLOS_CONTROL_SOCKET"]; ok {
		t.Errorf("CARLOS_CONTROL_SOCKET=%q for a listener that never bound", v)
	}
	if menv["SHOP_MODE"] != "live" || menv["CARLOS_SOCKET"] != rt.Socket {
		t.Errorf("mail env = %v", menv)
	}

	// No launch environment: refused, nothing prepared, root asked nothing.
	for name, w := range map[string]Proc{"a handle with no launch env": &unitProc{}, "not a launchEnvProc": bareProc{}, "nil": nil} {
		before := len(ctl.callList())
		p, err := b.LaunchRootfsWorker(context.Background(), rt, "cron", g, w)
		if p != nil || !errors.Is(err, errRootfsRefused) {
			t.Errorf("%s: LaunchRootfsWorker = %v, %v; want a refusal", name, p, err)
		}
		if calls := ctl.callList()[before:]; len(calls) != 0 {
			t.Errorf("%s: root was asked %q", name, calls)
		}
		if _, err := os.Stat(workerLaunchPath(b, rt, "cron")); !os.IsNotExist(err) {
			t.Errorf("%s: a launch file was written: %v", name, err)
		}
		if _, err := os.Stat(filepath.Dir(b.workerLogSocket(rt.Host, "cron"))); err == nil && socketBound(b.workerLogSocket(rt.Host, "cron")) {
			t.Errorf("%s: the worker's log listener was bound", name)
		}
	}
}

// ctxControl is the fake control with a StopRootfs that, like the real
// client's, fails on a context that has already ended.
type ctxControl struct{ *fakeControl }

func (c ctxControl) StopRootfs(ctx context.Context, host string, role instancectl.Role, gen uint64, worker string, kill bool) error {
	if err := ctx.Err(); err != nil {
		c.rec(fmt.Sprintf("stop-rootfs %s role=%s gen=%d worker=%s kill=%v", host, role, gen, worker, kill))
		return err
	}
	return c.fakeControl.StopRootfs(ctx, host, role, gen, worker, kill)
}

// bareProc is a Proc and nothing more: it kept no launch environment.
type bareProc struct{}

func (bareProc) Stop(context.Context) error { return nil }
func (bareProc) Exited() bool               { return false }

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func TestRootfsWorkerIdentity(t *testing.T) {
	t.Parallel()
	b, ctl, rt, units := newWorkerBackend(t)
	p := b.pathsFor(rt)
	for _, dir := range []string{p.dataDir, p.runDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The sidecar's env file, with a marker no worker may carry.
	if err := os.WriteFile(p.sidecarEnv, []byte("SIDECAR_MARKER=sidecar\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	records := map[string]bool{ // name -> cleared by prepareWorker(jobs)
		instancectl.WorkerExitRecordName("jobs", "old"):        true,
		instancectl.WorkerExitRecordName("jobs", "older"):      true,
		instancectl.WorkerExitRecordName("mail", "old"):        false,
		instancectl.GenExitRecordName(7, "old"):                false,
		instancectl.ExitRecordName(instancectl.RoleRun, "old"): false,
	}
	for name := range records {
		if err := os.WriteFile(filepath.Join(p.runDir, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pp, logs, err := b.prepareWorker(rt, "jobs")
	if err != nil {
		t.Fatalf("prepareWorker: %v", err)
	}
	if pp.dataDir != p.dataDir || pp.runDir != p.runDir {
		t.Errorf("paths = %+v", pp)
	}
	sock := b.workerLogSocket(rt.Host, "jobs")
	if want := filepath.Join(b.RunDirOverride, "logs", instancectl.WorkerKey(rt.Host, "jobs")+".worker.sock"); sock != want {
		t.Errorf("workerLogSocket under the override = %q, want %q", sock, want)
	}
	if !socketBound(sock) {
		t.Error("the worker's log listener is not bound at workerLogSocket")
	}
	logs.Close()
	if socketBound(sock) {
		t.Error("the log listener still accepts after Close")
	}
	if socketBound(rt.Socket+".control") || socketBound(nestedGenSocketIn(p.runDir, 7)+".control") {
		t.Error("prepareWorker bound a control listener")
	}
	for name, cleared := range records {
		_, err := os.Stat(filepath.Join(p.runDir, name))
		if gone := os.IsNotExist(err); gone != cleared {
			t.Errorf("record %s gone = %v, want %v", name, gone, cleared)
		}
	}
	if got, want := (&ExecBackend{ServedPools: eligibleSharedPools}).workerLogSocket(rt.Host, "jobs"), instancectl.WorkerLogSocket(rt.Host, "jobs"); got != want {
		t.Errorf("workerLogSocket = %q, want root's %q (WorkerDropIn's StandardOutput=)", got, want)
	}

	// The handle: its unit, its stop, its exit record's name.
	units.set(instancectl.WorkerUnitName(rt.Host, "jobs"), "active", "inv1", true)
	g := stagedWorkerGen(t, b, rt)
	wp, err := b.LaunchRootfsWorker(context.Background(), rt, "jobs", g, &fakeProc{})
	if err != nil {
		t.Fatalf("LaunchRootfsWorker: %v", err)
	}
	if env := envMap(t, readLaunchNamed(t, b, rt, instancectl.WorkerLaunchFileName("jobs")).Env); env["SIDECAR_MARKER"] != "" {
		t.Error("the sidecar's env file reached the worker's launch")
	}
	up := wp.(*unitProc)
	if up.unit != instancectl.WorkerUnitName(rt.Host, "jobs") || up.role != instancectl.RoleWorker || up.worker != "jobs" || up.gen != 0 {
		t.Errorf("handle unit %q role %s worker %q gen %d", up.unit, up.role, up.worker, up.gen)
	}
	if got, want := up.recordName(), instancectl.WorkerExitRecordName("jobs", "inv1"); got != want {
		t.Errorf("recordName = %q, want %q", got, want)
	}
	if up.ctl != nil {
		t.Error("the worker's handle holds a control listener")
	}
	stopWorker(t, wp)
	ctl.mustHaveCallPrefix(t, "stop-rootfs "+rt.Host+" role=worker gen=0 worker=jobs kill=false")
	noCallStarts(t, ctl, "stop "+rt.Host, "stopgen", "start "+rt.Host, "startgen")
	for _, c := range ctl.callList() {
		if strings.Contains(c, "role=worker") && strings.Contains(c, "kill=true") {
			t.Errorf("root was asked to kill a worker: %q", c)
		}
	}
	if !slices.Contains(units.readUnits(), instancectl.WorkerUnitName(rt.Host, "jobs")) {
		t.Errorf("the observer's proof read %v, not the worker unit", units.readUnits())
	}
	// The launch file is the Service's to remove, after RootfsWorkerGone.
	if _, err := os.Stat(workerLaunchPath(b, rt, "jobs")); err != nil {
		t.Errorf("the worker's launch file after the handle's stop: %v, want it kept", err)
	}

	// The names: a worker's is rootfsUnitFor's alone.
	if got := unitNameFor(rt, instancectl.RoleWorker, 0); got != "" {
		t.Errorf("unitNameFor(worker) = %q, want \"\"", got)
	}
	if got := rootfsUnitFor(rt, instancectl.RoleWorker, 0, "jobs"); got != instancectl.WorkerUnitName(rt.Host, "jobs") {
		t.Errorf("rootfsUnitFor(worker jobs) = %q", got)
	}
	for _, role := range []instancectl.Role{instancectl.RoleRun, instancectl.RoleCmd, instancectl.RoleWorker} {
		if got, want := rootfsUnitFor(rt, role, 0, ""), unitNameFor(rt, role, 0); got != want {
			t.Errorf("rootfsUnitFor(%s) = %q, want unitNameFor's %q", role, got, want)
		}
	}
	if got, want := rootfsUnitFor(rt, instancectl.RoleRun, 7, ""), instancectl.RootfsGenUnitName(rt.Host, 7); got != want {
		t.Errorf("rootfsUnitFor(run 7) = %q, want %q", got, want)
	}

	// The handle refuses a binary row and a name that is no worker's.
	binary := rt
	binary.Runtime = ""
	if up, err := b.newRootfsWorkerProc(binary, "jobs", p, instancectl.StartResponse{InvocationID: "inv1"}, nil); err == nil || up != nil {
		t.Errorf("newRootfsWorkerProc on a binary row = %v, %v", up, err)
	}
	for _, name := range []string{"", "web", "release", "../jobs", "Jobs", "jobs/x"} {
		if up, err := b.newRootfsWorkerProc(rt, name, p, instancectl.StartResponse{InvocationID: "inv1"}, nil); err == nil || up != nil {
			t.Errorf("newRootfsWorkerProc(%q) = %v, %v", name, up, err)
		}
		before := len(ctl.callList())
		if wp, err := b.LaunchRootfsWorker(context.Background(), rt, name, g, &fakeProc{}); wp != nil || !errors.Is(err, errRootfsRefused) {
			t.Errorf("LaunchRootfsWorker(%q) = %v, %v; want a refusal", name, wp, err)
		}
		if calls := ctl.callList()[before:]; len(calls) != 0 {
			t.Errorf("LaunchRootfsWorker(%q) asked root %q", name, calls)
		}
		if err := b.RootfsWorkerGone(context.Background(), rt, name); err == nil {
			t.Errorf("RootfsWorkerGone(%q) proved a name that is no worker's gone", name)
		}
	}
	if wp, err := b.LaunchRootfsWorker(context.Background(), binary, "jobs", g, &fakeProc{}); wp != nil || !errors.Is(err, errRootfsRefused) {
		t.Errorf("LaunchRootfsWorker on a binary row = %v, %v; want a refusal", wp, err)
	}
}

// Not parallel: it shrinks roleEmptyBound.
func TestRootfsWorkerStopAnswers(t *testing.T) {
	old := roleEmptyBound
	roleEmptyBound = 150 * time.Millisecond
	t.Cleanup(func() { roleEmptyBound = old })
	b, ctl, rt, units := newWorkerBackend(t)
	unit := instancectl.WorkerUnitName(rt.Host, "jobs")
	units.stopEmpties = false
	units.set(unit, "inactive", "inv1", false)
	stopAsk := "stop-rootfs " + rt.Host + " role=worker gen=0 worker=jobs kill=false"
	asks := func() int {
		n := 0
		for _, c := range ctl.callList() {
			if c == stopAsk {
				n++
			}
		}
		return n
	}

	// Root could not prove the stop (its in-flight refusal or an unproven
	// stop): unproven here, whatever the cgroup says.
	ctl.setStopRootfsErr(fmt.Errorf("%w: instance-control: HTTP 500: a start or removal of it is in flight", instancectl.ErrGenUnproven))
	if err := b.RootfsWorkerGone(context.Background(), rt, "jobs"); err == nil || !errors.Is(err, instancectl.ErrGenUnproven) {
		t.Errorf("RootfsWorkerGone over root's unproven stop = %v, want unproven", err)
	}
	// A plain 502 or a transport failure: unproven.
	ctl.setStopRootfsErr(errors.New("instance-control: HTTP 502: stop: timed out"))
	if err := b.RootfsWorkerGone(context.Background(), rt, "jobs"); err == nil {
		t.Error("RootfsWorkerGone over a 502 proved the worker gone")
	}
	// Root's nil and an empty cgroup: proven.
	ctl.setStopRootfsErr(nil)
	if err := b.RootfsWorkerGone(context.Background(), rt, "jobs"); err != nil {
		t.Errorf("RootfsWorkerGone with root's nil and an empty group = %v", err)
	}
	if !slices.Contains(units.readUnits(), unit) {
		t.Errorf("the proof read %v, not %s", units.readUnits(), unit)
	}
	// Root's nil and a populated cgroup: unproven once roleEmptyBound passes.
	units.set(unit, "inactive", "inv1", true)
	if err := b.RootfsWorkerGone(context.Background(), rt, "jobs"); err == nil {
		t.Error("RootfsWorkerGone proved a populated worker group gone")
	}
	// The caller's cancelled context does not cut the stop or the proof
	// short: root is asked on a context of its own (a control that honours
	// its context, as the real client does), and the group that empties a
	// little later is still waited for.
	b.Control = ctxControl{ctl}
	n := asks()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	go func() {
		time.Sleep(3 * b.ObservePoll)
		units.set(unit, "inactive", "inv1", false)
	}()
	if err := b.RootfsWorkerGone(ctx, rt, "jobs"); err != nil {
		t.Errorf("RootfsWorkerGone on a cancelled context = %v, want the stop and the proof to run anyway", err)
	}
	if asks() != n+1 {
		t.Errorf("root was asked %d stops on a cancelled context, want 1", asks()-n)
	}
	if asks() != 5 {
		t.Errorf("%d worker stops asked, want 5:\n%s", asks(), ctl.joined())
	}
	for _, c := range ctl.callList() {
		if strings.Contains(c, "kill=true") {
			t.Errorf("root was asked to kill: %q", c)
		}
	}
	noCallStarts(t, ctl, "stop "+rt.Host, "stopgen")

	// No rootfs half: unproven.
	nb, _, nrt, _ := newWorkerBackend(t)
	nb.Control = plainControl(nb.Control)
	if err := nb.RootfsWorkerGone(context.Background(), nrt, "jobs"); err == nil {
		t.Error("RootfsWorkerGone with no rootfs control proved the worker gone")
	}
}

func TestRootfsWorkerExitIsSilentToMembers(t *testing.T) {
	t.Parallel()
	t.Run("an exit with its record", func(t *testing.T) {
		t.Parallel()
		b, ctl, rt, units := newWorkerBackend(t)
		sink := &rootfsSink{}
		b.Logs = sink
		web, g := startWorkerWeb(t, b, ctl, rt, units, "")
		unit := instancectl.WorkerUnitName(rt.Host, "jobs")
		units.set(unit, "active", "inv1", true)
		wp, err := b.LaunchRootfsWorker(context.Background(), rt, "jobs", g, web)
		if err != nil {
			t.Fatal(err)
		}
		up := wp.(*unitProc)
		if _, ok := up.WorkerExit(); ok {
			t.Error("an exit record before the worker exited")
		}
		rec := instancectl.ExitRecord{Invocation: "inv1", Result: "exit-code", Code: "exited", Status: "3"}
		raw, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		recPath := filepath.Join(up.runDir, instancectl.WorkerExitRecordName("jobs", "inv1"))
		if err := os.WriteFile(recPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		units.set(unit, "inactive", "inv1", false)
		waitFor(t, "the worker to exit", wp.Exited)
		if msgs := sink.msgs(); len(msgs) != 0 {
			t.Errorf("a worker's exit told the member %q", msgs)
		}
		got, ok := up.WorkerExit()
		if !ok || got.Code != "exited" || got.Status != "3" || got.Result != "exit-code" {
			t.Errorf("WorkerExit = %+v, %v; want the record (status 3)", got, ok)
		}
		if _, err := os.Stat(recPath); !os.IsNotExist(err) {
			t.Errorf("the consumed exit record: %v, want it removed", err)
		}
		if _, err := os.Stat(workerLaunchPath(b, rt, "jobs")); err != nil {
			t.Errorf("the observer removed the worker's launch file: %v", err)
		}
		if web.Exited() {
			t.Fatal("the worker's exit ended the web generation")
		}
		// The web generation's exit still tells the member, as today.
		units.set(instancectl.RootfsGenUnitName(rt.Host, 7), "inactive", "inv1", false)
		waitFor(t, "web to exit", web.Exited)
		if msgs := sink.msgs(); !slices.Equal(msgs, []string{exitLine(instancectl.ExitRecord{}, false)}) {
			t.Errorf("web's exit told the member %q, want today's line", msgs)
		}
	})
	t.Run("restarted outside the activator", func(t *testing.T) {
		t.Parallel()
		b, ctl, rt, units := newWorkerBackend(t)
		sink := &rootfsSink{}
		b.Logs = sink
		units.stopEmpties = false
		unit := instancectl.WorkerUnitName(rt.Host, "jobs")
		units.set(unit, "active", "inv1", true)
		wp, err := b.LaunchRootfsWorker(context.Background(), rt, "jobs", stagedWorkerGen(t, b, rt), &fakeProc{})
		if err != nil {
			t.Fatal(err)
		}
		// A foreign invocation, outside the activator: stopped through the
		// worker unit, then proven by its empty group.
		units.set(unit, "active", "inv-foreign", true)
		waitFor(t, "the foreign worker invocation's stop", func() bool {
			return slices.Contains(ctl.callList(), "stop-rootfs "+rt.Host+" role=worker gen=0 worker=jobs kill=false")
		})
		if wp.Exited() {
			t.Fatal("exited while the foreign invocation's group is populated")
		}
		units.set(unit, "inactive", "inv-foreign", false)
		waitFor(t, "the worker to exit", wp.Exited)
		if msgs := sink.msgs(); len(msgs) != 0 {
			t.Errorf("a worker's foreign restart told the member %q", msgs)
		}
		if _, ok := wp.(*unitProc).WorkerExit(); ok {
			t.Error("an exit record for an invocation that was not ours")
		}
		noCallStarts(t, ctl, "stop "+rt.Host, "stopgen")
	})
	t.Run("replaced after stop", func(t *testing.T) {
		t.Parallel()
		b, ctl, rt, units := newWorkerBackend(t)
		sink := &rootfsSink{}
		b.Logs = sink
		unit := instancectl.WorkerUnitName(rt.Host, "jobs")
		units.set(unit, "active", "inv1", true)
		wp, err := b.LaunchRootfsWorker(context.Background(), rt, "jobs", stagedWorkerGen(t, b, rt), &fakeProc{})
		if err != nil {
			t.Fatal(err)
		}
		// Our stop is followed by a fresh invocation of the unit.
		ctl.stopHook = func(string, instancectl.Role) { units.set(unit, "activating", "inv2", true) }
		stopWorker(t, wp)
		if !wp.Exited() {
			t.Fatal("not exited after its replacement")
		}
		if msgs := sink.msgs(); len(msgs) != 0 {
			t.Errorf("a worker's replacement after stop told the member %q", msgs)
		}
		ctl.mustHaveCallPrefix(t, "stop-rootfs "+rt.Host+" role=worker gen=0 worker=jobs kill=false")
	})
}

// Task 11 end-to-end (#366): on systemd 257 with PrivatePIDs a SIGKILLed
// unit's ExecStopPost gets no EXIT_CODE or EXIT_STATUS, so its record says
// "success" with no code, while systemd still holds the main process's
// end (ExecMainCode=1, ExecMainStatus=137). An empty code is read from
// systemd, for the same invocation only, for a worker and for web alike.
func TestAnExitRecordWithNoCodeReadsSystemd(t *testing.T) {
	t.Parallel()
	noCode := instancectl.ExitRecord{Invocation: "inv1", Result: "success"}
	worker := func(t *testing.T, mainInv, code, status string) (instancectl.ExitRecord, bool) {
		t.Helper()
		b, ctl, rt, units := newWorkerBackend(t)
		sink := &rootfsSink{}
		b.Logs = sink
		web, g := startWorkerWeb(t, b, ctl, rt, units, "")
		unit := instancectl.WorkerUnitName(rt.Host, "jobs")
		units.set(unit, "active", "inv1", true)
		wp, err := b.LaunchRootfsWorker(context.Background(), rt, "jobs", g, web)
		if err != nil {
			t.Fatal(err)
		}
		up := wp.(*unitProc)
		raw, err := json.Marshal(noCode)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(up.runDir, instancectl.WorkerExitRecordName("jobs", "inv1")), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		units.setMain(unit, mainInv, code, status)
		units.set(unit, "inactive", "inv1", false)
		waitFor(t, "the worker to exit", wp.Exited)
		if msgs := sink.msgs(); len(msgs) != 0 {
			t.Errorf("a worker's exit told the member %q", msgs)
		}
		return up.WorkerExit()
	}
	for _, tc := range []struct {
		name, code, status string
		want               instancectl.ExitRecord
		status137          bool
	}{
		{"killed under PrivatePIDs: exited 137", "1", "137", instancectl.ExitRecord{Invocation: "inv1", Result: "exit-code", Code: "exited", Status: "137"}, true},
		{"killed by KILL", "2", "9", instancectl.ExitRecord{Invocation: "inv1", Result: "signal", Code: "killed", Status: "KILL"}, true},
		{"dumped by SEGV", "3", "11", instancectl.ExitRecord{Invocation: "inv1", Result: "core-dump", Code: "dumped", Status: "SEGV"}, false},
		{"a clean exit stays a success", "1", "0", instancectl.ExitRecord{Invocation: "inv1", Result: "success", Code: "exited", Status: "0"}, false},
		// Astra R1 P2: a stop's SIGTERM reaches the app through the
		// trampoline, which exits 143, a status the template counts clean.
		{"stopped by TERM through the trampoline: a success", "1", "143", instancectl.ExitRecord{Invocation: "inv1", Result: "success", Code: "exited", Status: "143"}, false},
		{"killed by TERM: a success", "2", "15", instancectl.ExitRecord{Invocation: "inv1", Result: "success", Code: "killed", Status: "TERM"}, false},
		{"no exit recorded", "0", "0", noCode, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := worker(t, "inv1", tc.code, tc.status)
			if !ok || got != tc.want {
				t.Fatalf("WorkerExit = %+v, %v; want %+v", got, ok, tc.want)
			}
			p := &fakeWorkerProc{}
			p.exit(got.Code, got.Status)
			if n, ok := workerExitStatus(p); tc.status137 && (!ok || n != 137) {
				t.Errorf("workerExitStatus = %d, %v; want 137", n, ok)
			}
		})
	}
	t.Run("another invocation's end is not ours", func(t *testing.T) {
		t.Parallel()
		got, ok := worker(t, "inv2", "1", "137")
		if !ok || got != noCode {
			t.Fatalf("WorkerExit = %+v, %v; want the record as written", got, ok)
		}
	})
	for _, tc := range []struct{ status, line, level string }{
		{"137", "instance exited: exit 137 (exit-code)", "warn"},
		{"143", "instance exited (exit 0)", "info"},
	} {
		t.Run("web exits "+tc.status, func(t *testing.T) {
			t.Parallel()
			webExit(t, noCode, tc.status, tc.line, tc.level)
		})
	}
}

// webExit ends rootfs web generation 7 with rec as its record and systemd's
// main exit 1/status, and checks the member's one line and its level.
func webExit(t *testing.T, rec instancectl.ExitRecord, status, line, level string) {
	t.Helper()
	{
		b, ctl, rt, units := newWorkerBackend(t)
		sink := &rootfsSink{}
		b.Logs = sink
		web, _ := startWorkerWeb(t, b, ctl, rt, units, "")
		raw, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(web.runDir, instancectl.GenExitRecordName(7, "inv1")), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		unit := instancectl.RootfsGenUnitName(rt.Host, 7)
		units.setMain(unit, "inv1", "1", status)
		units.set(unit, "inactive", "inv1", false)
		waitFor(t, "web to exit", web.Exited)
		if msgs := sink.msgs(); !slices.Equal(msgs, []string{line}) {
			t.Errorf("web's exit %s told the member %q, want %q", status, msgs, line)
		}
		sink.mu.Lock()
		defer sink.mu.Unlock()
		if len(sink.events) == 1 && sink.events[0].level != level {
			t.Errorf("web's exit %s at %q, want %s", status, sink.events[0].level, level)
		}
	}
}

// Astra R1 P2: an end rebuilt from systemd keeps the unit's own clean-exit
// policy, the SuccessExitStatus= of the template each record-reading unit
// is an instance of, and systemd's clean signals for a main process (HUP,
// INT, PIPE, TERM). SIGKILL's 137 and every other end stay failures.
func TestMainExitKeepsEachUnitsCleanExits(t *testing.T) {
	const host = "shop.example.com"
	noCode := instancectl.ExitRecord{Invocation: "inv1", Result: "success"}
	units := map[string]string{
		"run":         instancectl.UnitName(instancectl.RoleRun, host),
		"generation":  instancectl.GenUnitName(host, 7),
		"sidecar":     instancectl.UnitName(instancectl.RoleSidecar, host),
		"rootfs run":  instancectl.RootfsUnitName(instancectl.RoleRun, host),
		"rootfs gen":  instancectl.RootfsGenUnitName(host, 7),
		"rootfs work": instancectl.WorkerUnitName(host, "jobs"),
	}
	for kind, unit := range units {
		policy, err := shippedSuccessExitStatus(unit)
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		statuses := strings.Fields(policy)
		if len(statuses) == 0 {
			t.Fatalf("%s: %s's template declares no SuccessExitStatus=", kind, unit)
		}
		check := func(m MainExit, want instancectl.ExitRecord) {
			t.Helper()
			m.SuccessExitStatus = policy
			want.Invocation = "inv1"
			if got := withMainExit(noCode, m); got != want {
				t.Errorf("%s (%s) %s/%s = %+v, want %+v", kind, policy, m.Code, m.Status, got, want)
			}
		}
		for _, s := range statuses {
			check(MainExit{Code: "1", Status: s}, instancectl.ExitRecord{Result: "success", Code: "exited", Status: s})
		}
		for name, n := range map[string]string{"HUP": "1", "INT": "2", "PIPE": "13", "TERM": "15"} {
			check(MainExit{Code: "2", Status: n}, instancectl.ExitRecord{Result: "success", Code: "killed", Status: name})
		}
		check(MainExit{Code: "1", Status: "0"}, instancectl.ExitRecord{Result: "success", Code: "exited", Status: "0"})
		check(MainExit{Code: "1", Status: "137"}, instancectl.ExitRecord{Result: "exit-code", Code: "exited", Status: "137"})
		check(MainExit{Code: "1", Status: "1"}, instancectl.ExitRecord{Result: "exit-code", Code: "exited", Status: "1"})
		check(MainExit{Code: "2", Status: "9"}, instancectl.ExitRecord{Result: "signal", Code: "killed", Status: "KILL"})
		check(MainExit{Code: "3", Status: "15"}, instancectl.ExitRecord{Result: "core-dump", Code: "dumped", Status: "TERM"})
	}
	// The policy is what makes a status clean: none declared, 143 fails;
	// a signal the policy names by name is clean.
	if got := withMainExit(noCode, MainExit{Code: "1", Status: "143"}); got.Result != "exit-code" {
		t.Errorf("143 with no policy = %+v, want exit-code", got)
	}
	if got := withMainExit(noCode, MainExit{Code: "2", Status: "14", SuccessExitStatus: "129 SIGALRM"}); got.Result != "success" {
		t.Errorf("ALRM named by the policy = %+v, want success", got)
	}
	if got := withMainExit(noCode, MainExit{Code: "2", Status: "14", SuccessExitStatus: "129 130"}); got.Result != "signal" {
		t.Errorf("ALRM not named by the policy = %+v, want signal", got)
	}
}

func TestRootfsWorkerRefusalsStartNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(b *ExecBackend, ctl *fakeControl, g *Gen) context.Context
		// asked: root was asked to start (and refused before it started).
		asked     bool
		isRefusal func(error) bool
	}{
		{"a rootfs gate", func(b *ExecBackend, _ *fakeControl, _ *Gen) context.Context {
			b.RootfsOK = func(context.Context) error { return errors.New("root-image probe failed") }
			return context.Background()
		}, false, func(err error) bool { return errors.Is(err, errRootfsRefused) }},
		{"no rootfs control", func(b *ExecBackend, _ *fakeControl, _ *Gen) context.Context {
			b.Control = plainControl(b.Control)
			return context.Background()
		}, false, func(err error) bool { return errors.Is(err, errRootfsRefused) }},
		{"a partial identity", func(_ *ExecBackend, _ *fakeControl, g *Gen) context.Context {
			g.Digest = ""
			return context.Background()
		}, false, func(err error) bool { return errors.Is(err, errRootfsRefused) }},
		{"a binary staged under the row (RFS-2-C07)", func(b *ExecBackend, _ *fakeControl, g *Gen) context.Context {
			g.Build, g.Digest = "v3", stageRootfsImage(t, b, "v3", "binary")
			g.StagedPath = release.VersionPath(b.OptDir, rootfsTestAcct, "v3", rootfsTestApp)
			return context.Background()
		}, false, func(err error) bool {
			return errors.Is(err, errRootfsRefused) && strings.Contains(err.Error(), rootfsBinaryStagedText)
		}},
		{"the exec gate on ctx", func(*ExecBackend, *fakeControl, *Gen) context.Context {
			return withExecGate(context.Background(), func() error { return errors.New("the lease moved") })
		}, false, func(err error) bool { var r launchRefused; return errors.As(err, &r) }},
		{"root's 403 (ErrStagedImage)", func(_ *ExecBackend, ctl *fakeControl, _ *Gen) context.Context {
			ctl.startErr = fmt.Errorf("%w: instance-control: HTTP 403: digest", instancectl.ErrStagedImage)
			return context.Background()
		}, true, func(err error) bool {
			return errors.Is(err, errRootfsRefused) && errors.Is(err, instancectl.ErrStagedImage)
		}},
		{"root's pre-start refusal (ErrStartRefused)", func(_ *ExecBackend, ctl *fakeControl, _ *Gen) context.Context {
			ctl.startErr = fmt.Errorf("%w: instance-control: HTTP 503: not ready", instancectl.ErrStartRefused)
			return context.Background()
		}, true, func(err error) bool {
			return errors.Is(err, errRootfsRefused) && errors.Is(err, instancectl.ErrStartRefused)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, ctl, rt, units := newWorkerBackend(t)
			units.set(instancectl.WorkerUnitName(rt.Host, "jobs"), "active", "inv1", true)
			g := stagedWorkerGen(t, b, rt)
			ctx := tc.setup(b, ctl, &g)
			p, err := b.LaunchRootfsWorker(ctx, rt, "jobs", g, &fakeProc{})
			if p != nil || err == nil || !tc.isRefusal(err) {
				t.Fatalf("LaunchRootfsWorker = %v, %v; want the refusal", p, err)
			}
			if startMayHaveRun(p, err) {
				t.Errorf("a refusal reads as a start that may have run: %v", err)
			}
			asked := slices.ContainsFunc(ctl.callList(), func(c string) bool { return strings.HasPrefix(c, "start-rootfs-worker ") })
			if asked != tc.asked {
				t.Errorf("root asked to start = %v, want %v:\n%s", asked, tc.asked, ctl.joined())
			}
			noCallStarts(t, ctl, "stop-rootfs", "stop "+rt.Host)
			if _, err := os.Stat(workerLaunchPath(b, rt, "jobs")); !os.IsNotExist(err) {
				t.Errorf("the worker's launch file after a refusal: %v", err)
			}
			if socketBound(b.workerLogSocket(rt.Host, "jobs")) {
				t.Error("the worker's log listener is still bound after a refusal")
			}
		})
	}

	// Any other failure may have started the unit: a handle comes back
	// with the error, the files stay, and the caller's proof decides.
	t.Run("a 502 is no refusal", func(t *testing.T) {
		t.Parallel()
		b, ctl, rt, units := newWorkerBackend(t)
		unit := instancectl.WorkerUnitName(rt.Host, "jobs")
		units.set(unit, "active", "inv1", true)
		ctl.startErr = errors.New("instance-control: HTTP 502: start: failed")
		p, err := b.LaunchRootfsWorker(context.Background(), rt, "jobs", stagedWorkerGen(t, b, rt), &fakeProc{})
		if err == nil || p == nil || errors.Is(err, errRootfsRefused) || !startMayHaveRun(p, err) {
			t.Fatalf("LaunchRootfsWorker over a 502 = %v, %v; want a handle with an uncertain start", p, err)
		}
		if up := p.(*unitProc); up.unit != unit {
			t.Errorf("the handle watches %q, want %q", up.unit, unit)
		}
		if _, err := os.Stat(workerLaunchPath(b, rt, "jobs")); err != nil {
			t.Errorf("the launch file after a start that may have run: %v, want it kept", err)
		}
		if !socketBound(b.workerLogSocket(rt.Host, "jobs")) {
			t.Error("the log listener was closed under a unit that may be writing to it")
		}
		if err := b.RootfsWorkerGone(context.Background(), rt, "jobs"); err != nil {
			t.Fatalf("RootfsWorkerGone: %v", err)
		}
		stopWorker(t, p)
	})
}

func TestWorkersThroughTheProductionBackend(t *testing.T) {
	t.Parallel()
	eb, ctl, rt, units := newWorkerBackend(t)
	var b Backend = productionBackend(t, eb)
	wb, ok := b.(RootfsWorkerBackend)
	if !ok {
		t.Fatal("SplitBackend is not a RootfsWorkerBackend")
	}
	web, g := startWorkerWeb(t, eb, ctl, rt, units, "SHOP_MODE=live\n")
	units.set(instancectl.WorkerUnitName(rt.Host, "jobs"), "active", "inv1", true)
	wp, err := wb.LaunchRootfsWorker(context.Background(), rt, "jobs", g, web)
	if err != nil {
		t.Fatalf("LaunchRootfsWorker: %v", err)
	}
	ctl.mustHaveCallPrefix(t, "start-rootfs-worker "+rt.Host+" jobs ")
	if err := wb.RootfsWorkerGone(context.Background(), rt, "jobs"); err != nil {
		t.Fatalf("RootfsWorkerGone: %v", err)
	}
	ctl.mustHaveCallPrefix(t, "stop-rootfs "+rt.Host+" role=worker gen=0 worker=jobs kill=false")
	waitFor(t, "the worker's handle to see it gone", wp.Exited)
	stopWorker(t, wp)
	// The Service's removal, holding the proof: this worker's files only.
	p := eb.pathsFor(rt)
	keep := []string{instancectl.WorkerExitRecordName("mail", "x"), instancectl.GenExitRecordName(7, "x")}
	for _, name := range append([]string{instancectl.WorkerExitRecordName("jobs", "x")}, keep...) {
		if err := os.WriteFile(filepath.Join(p.runDir, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	eb.removeRootfsWorkerFiles(rt, "jobs")
	if _, err := os.Stat(workerLaunchPath(eb, rt, "jobs")); !os.IsNotExist(err) {
		t.Errorf("the worker's launch file after its removal: %v", err)
	}
	if _, err := os.Stat(filepath.Join(p.runDir, instancectl.WorkerExitRecordName("jobs", "x"))); !os.IsNotExist(err) {
		t.Errorf("the worker's exit record after its removal: %v", err)
	}
	for _, name := range keep {
		if _, err := os.Stat(filepath.Join(p.runDir, name)); err != nil {
			t.Errorf("%s went with the worker jobs: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(p.dataDir, instancectl.GenLaunchFileName(7))); err != nil {
		t.Errorf("the web generation's launch file went with the worker: %v", err)
	}

	// A unit-backed row: both refused, root asked nothing.
	unit := rt
	unit.Backing = registry.BackingUnit
	before := len(ctl.callList())
	if p, err := wb.LaunchRootfsWorker(context.Background(), unit, "jobs", g, web); p != nil || !errors.Is(err, errNoRootfsControl) || !errors.Is(err, errRootfsRefused) {
		t.Errorf("LaunchRootfsWorker on a unit row = %v, %v; want a marked errNoRootfsControl", p, err)
	}
	if err := wb.RootfsWorkerGone(context.Background(), unit, "jobs"); !errors.Is(err, errNoRootfsControl) || !errors.Is(err, errRootfsRefused) {
		t.Errorf("RootfsWorkerGone on a unit row = %v; want a marked errNoRootfsControl", err)
	}
	if calls := ctl.callList()[before:]; len(calls) != 0 {
		t.Errorf("root was asked %q for a unit-backed row", calls)
	}
}
