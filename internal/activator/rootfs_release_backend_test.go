//go:build linux

package activator

// Group R, R1a: the release's backend half through the real control
// handler (rootfsCtlHarness). StartRelease starts the build's release
// process in the rootfs cmd unit from the staged image, and the cmdUnit it
// hands back polls and proves that unit gone, never the binary cmd unit.
// Root starts a rootfs image only on linux-arm64 [pf R0.4], so the tests
// that need the unit running skip elsewhere (needRootfsStart); what the
// agent sends and root's refusals are checked on every platform. R1b adds
// the operation (runRelease) over a Service on the same harness.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rolloutwords"
)

// releaseProcs is a build declaring web and a release process.
func releaseProcs() map[string]release.Process {
	return map[string]release.Process{
		release.ProcessWeb:     {Command: []string{"/app/serve"}, WorkingDir: "/app"},
		release.ProcessRelease: {Command: []string{"/app/bin/rails", "db:migrate"}, WorkingDir: "/app", TimeoutSec: 120},
	}
}

// releaseHarness is the harness with its probes passed, live on v1, and
// build v2 staged declaring a release process; it answers v2's identity
// and the environment ReleaseEnv composes for the row.
func releaseHarness(t *testing.T) (*rootfsCtlHarness, release.StagedIdentity, map[string]string) {
	t.Helper()
	h := newRootfsCtlHarness(t)
	h.runProbes()
	id := stageRootfsWithProcesses(t, h.eb, "v2", releaseProcs())
	env, err := h.eb.ReleaseEnv(context.Background(), h.rt)
	if err != nil {
		t.Fatalf("ReleaseEnv: %v", err)
	}
	return h, id, env
}

// needRootfsStart skips t where root cannot start a rootfs image [pf R0.4].
func needRootfsStart(t *testing.T) {
	t.Helper()
	if p := release.BoxPlatform(); p != "linux-arm64" {
		t.Skipf("root starts a rootfs image only on linux-arm64 (a rootfs manifest names %s alone); this box is %s", release.RootfsArtifactKey, p)
	}
}

// shrinkCmdBounds shrinks the cgroup wait and the streams' accept grace for
// a test that settles a cmd unit. Not parallel: both are package vars.
func shrinkCmdBounds(t *testing.T) {
	t.Helper()
	oldEmpty, oldGrace := roleEmptyBound, cmdAcceptGrace
	roleEmptyBound, cmdAcceptGrace = 200*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { roleEmptyBound, cmdAcceptGrace = oldEmpty, oldGrace })
}

// settleAtEnd stops and proves u gone when the test ends.
func settleAtEnd(t *testing.T, h *rootfsCtlHarness, u CmdUnit) {
	t.Cleanup(func() {
		h.release(instancectl.RootfsUnitName(instancectl.RoleCmd, h.rt.Host))
		if err := u.StopAndSettle(context.Background()); err != nil {
			t.Errorf("settling the release unit at the end: %v", err)
		}
	})
}

// noBinaryCmdUnit fails t if any systemctl call named the binary cmd unit.
func noBinaryCmdUnit(t *testing.T, h *rootfsCtlHarness) {
	t.Helper()
	bin := instancectl.UnitName(instancectl.RoleCmd, h.rt.Host)
	for _, c := range h.callsLike("") {
		if strings.Contains(c, bin) || strings.Contains(c, "carlos-instance-cmd@") {
			t.Errorf("systemctl was asked about the binary cmd unit: %q", c)
		}
	}
}

func TestReleaseRunsInTheCmdUnitFromTheNewImage(t *testing.T) {
	shrinkCmdBounds(t)
	t.Setenv("PATH", "/agent/bin")
	h, id, env := releaseHarness(t)
	live := release.VersionPath(h.eb.OptDir, rootfsTestAcct, "v1", rootfsTestApp)
	u, err := h.eb.StartRelease(context.Background(), h.rt, id, env, io.Discard)

	// What the agent sent and wrote, on every platform: the POST /cmd names
	// B's image with the release process at the row's tier, and the launch
	// file is schema 2 with the composed environment alone.
	cmds := h.cmdRequests()
	if len(cmds) != 1 {
		t.Fatalf("POST /cmd sent %d times, want once", len(cmds))
	}
	q := cmds[0].query
	if q.Get("runtime") != "rootfs" || q.Get("image") != id.StagedPath || q.Get("version") != "v2" || q.Get("digest") != id.Digest || q.Get("process") != release.ProcessRelease {
		t.Errorf("POST /cmd query %v, want B's image, version, digest and process release", q)
	}
	if q.Get("image") == live {
		t.Errorf("POST /cmd names the live link's build %s", live)
	}
	if want := strconv.FormatInt(h.eb.tier(h.rt).MemoryMax, 10); q.Get("memory_max") != want {
		t.Errorf("POST /cmd memory_max %q, want the row's tier %s", q.Get("memory_max"), want)
	}
	if len(cmds[0].body) != 0 {
		t.Errorf("POST /cmd carries a body %q: a declared process has no argv", cmds[0].body)
	}
	l := readLaunchFile(t, h.eb, h.rt, instancectl.RoleCmd)
	if l.Schema != instancectl.LaunchSchemaRootfs || l.Process != release.ProcessRelease || len(l.Argv) != 0 || l.Runtime != registry.RuntimeRootfsV1 {
		t.Errorf("launch.cmd.json schema %d process %q argv %q runtime %q, want schema %d, release, no argv", l.Schema, l.Process, l.Argv, l.Runtime, instancectl.LaunchSchemaRootfs)
	}
	lenv := envMap(t, l.Env)
	if lenv["CARLOS_DB"] != provision.NestedDBPath(h.eb.DataDir, h.rt.Host) || lenv["CARLOS_SOCKET"] != h.rt.Socket {
		t.Errorf("CARLOS_DB %q CARLOS_SOCKET %q, want the nested database and the row's socket %q", lenv["CARLOS_DB"], lenv["CARLOS_SOCKET"], h.rt.Socket)
	}
	for _, k := range []string{"CARLOS_CONTROL_SOCKET", "CARLOS_PURGE", "CARLOS_RUN_ID", "CARLOS_RUN_DIR", "PATH"} {
		if v, ok := lenv[k]; ok {
			t.Errorf("the release's launch file carries %s=%q", k, v)
		}
	}
	if !slices.Equal(l.Env, rootfsLaunchEnv(env)) {
		t.Errorf("launch env %q, want rootfsLaunchEnv of ReleaseEnv's", l.Env)
	}

	needRootfsStart(t)
	if err != nil || u == nil {
		t.Fatalf("StartRelease = %v, %v", u, err)
	}
	settleAtEnd(t, h, u)
	unit := instancectl.RootfsUnitName(instancectl.RoleCmd, h.rt.Host)
	if starts := h.callsLike("start "); !slices.Contains(starts, "start --no-block "+unit) {
		t.Errorf("systemctl starts %q, want %s", starts, unit)
	}
	noBinaryCmdUnit(t, h)
	// Root's resolved launch, in the unit's exe layout: B's image, B's
	// version and digest, the release process's own command.
	dir := instancectl.RootfsExeDir(h.srv.ExeRoot, provision.InstanceID(h.rt.Host), instancectl.RoleCmd)
	if target, err := os.Readlink(filepath.Join(dir, instancectl.RootfsExeImage)); err != nil || target != id.StagedPath {
		t.Errorf("the cmd unit's image is %q (%v), want B's %s", target, err, id.StagedPath)
	}
	raw, err := os.ReadFile(filepath.Join(dir, instancectl.RootfsExeLaunch))
	if err != nil {
		t.Fatal(err)
	}
	var rl instancectl.RootfsLaunch
	if err := json.Unmarshal(raw, &rl); err != nil {
		t.Fatal(err)
	}
	if rl.Process != release.ProcessRelease || rl.Version != "v2" || !strings.EqualFold(rl.Digest, id.Digest) || !slices.Equal(rl.Argv, releaseProcs()[release.ProcessRelease].Command) {
		t.Errorf("root's launch %+v, want B's release process", rl)
	}
}

func TestReleasePollsTheRootfsCmdUnit(t *testing.T) {
	shrinkCmdBounds(t)
	h, id, env := releaseHarness(t)
	needRootfsStart(t)
	u, err := h.eb.StartRelease(context.Background(), h.rt, id, env, io.Discard)
	if err != nil || u == nil {
		t.Fatalf("StartRelease = %v, %v", u, err)
	}
	settleAtEnd(t, h, u)
	unit := instancectl.RootfsUnitName(instancectl.RoleCmd, h.rt.Host)
	type answer struct {
		st  instancectl.CmdStatus
		err error
	}
	done := make(chan answer, 1)
	go func() {
		st, err := u.Poll(context.Background())
		done <- answer{st, err}
	}()
	// A poll of the binary unit would answer CmdGone at once: the running
	// rootfs unit keeps root's long poll open.
	select {
	case a := <-done:
		t.Fatalf("the poll of the running release answered at once: %+v, %v", a.st, a.err)
	case <-time.After(400 * time.Millisecond):
	}
	if shows := h.callsLike("show -p InvocationID,ActiveState,SubState,Result,ExecMainStatus,ExecMainCode " + unit); len(shows) == 0 {
		t.Errorf("root never read %s's state; calls %q", unit, h.callsLike("show"))
	}
	noBinaryCmdUnit(t, h)
	h.finish(unit, "1", "3")
	select {
	case a := <-done:
		if a.err != nil || a.st.State != instancectl.CmdDone || a.st.Status != "3" || a.st.InvocationID != u.Invocation() {
			t.Errorf("the poll answered %+v, %v; want CmdDone with status 3 for %s", a.st, a.err, u.Invocation())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the open poll did not answer once the release exited")
	}
}

func TestReleaseStopProvesTheRootfsCmdUnitGone(t *testing.T) {
	shrinkCmdBounds(t)
	h, id, env := releaseHarness(t)
	needRootfsStart(t)
	u, err := h.eb.StartRelease(context.Background(), h.rt, id, env, io.Discard)
	if err != nil || u == nil {
		t.Fatalf("StartRelease = %v, %v", u, err)
	}
	settleAtEnd(t, h, u)
	unit := instancectl.RootfsUnitName(instancectl.RoleCmd, h.rt.Host)
	bin := instancectl.UnitName(instancectl.RoleCmd, h.rt.Host)
	// A unit that will not stop: its group stays populated 1. The binary
	// unit's group is absent, which would read as proven.
	h.setStuck(unit, true)
	err = u.StopAndSettle(context.Background())
	if err == nil {
		t.Fatalf("StopAndSettle proved %s gone while its group is populated", unit)
	}
	if !strings.Contains(err.Error(), "processes remained") {
		t.Errorf("the failed settle %v did not wait on %s's cgroup", err, unit)
	}
	if _, serr := os.Stat(h.cgroupDir(bin)); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("the binary cmd unit's cgroup exists (%v): the test proves nothing", serr)
	}
	if stops := h.callsLike("stop "); !slices.Contains(stops, "stop "+unit) {
		t.Errorf("systemctl stops %q, want %s", stops, unit)
	}
	noBinaryCmdUnit(t, h)
	// It lets go: the next attempt proves it.
	h.release(unit)
	if err := u.StopAndSettle(context.Background()); err != nil {
		t.Fatalf("StopAndSettle once %s's group is empty: %v", unit, err)
	}
	noBinaryCmdUnit(t, h)
}

// Root's answers given before systemctl start (/cmd's 503, then its 403)
// are refusals: no unit, never the build's failure, nothing started.
func TestReleaseRefusedByRootIsNotABuildFailure(t *testing.T) {
	h, id, env := releaseHarness(t)
	sockets := []string{h.eb.logSocketNamed(h.rt.Host, string(instancectl.RoleCmd)), h.eb.logSocketNamed(h.rt.Host, cmdErrSocket)}
	for _, status := range []int{503, 403} {
		h.mu.Lock()
		h.cmdStatus = status
		h.mu.Unlock()
		u, err := h.eb.StartRelease(context.Background(), h.rt, id, env, io.Discard)
		if u != nil {
			t.Errorf("/cmd %d: StartRelease returned a unit", status)
		}
		if !errors.Is(err, errRootfsRefused) || verdictOf(err) != gateNoOwnership {
			t.Errorf("/cmd %d: StartRelease = %v (verdict %d), want a marked refusal (gateNoOwnership)", status, err, verdictOf(err))
		}
		if status == 403 && !errors.Is(err, instancectl.ErrStagedImage) || status == 503 && !errors.Is(err, instancectl.ErrStartRefused) {
			t.Errorf("/cmd %d: %v, not typed as root's answer", status, err)
		}
		// The agent's own launch file stays as root's refusal left it, and
		// both stream listeners are closed.
		if files := h.launchFiles(); !slices.Equal(files, []string{instancectl.LaunchFileName(instancectl.RoleCmd)}) {
			t.Errorf("/cmd %d: launch files %q", status, files)
		}
		for _, s := range sockets {
			if _, serr := os.Stat(s); !errors.Is(serr, os.ErrNotExist) {
				t.Errorf("/cmd %d: the stream listener %s is still bound (%v)", status, s, serr)
			}
		}
	}
	if h.requested("POST /cmd") != 2 {
		t.Errorf("POST /cmd sent %d times, want 2", h.requested("POST /cmd"))
	}
	for _, c := range h.callsLike("start ") {
		if strings.Contains(c, "cmd@") {
			t.Errorf("systemctl started a cmd unit after root refused: %q", c)
		}
	}
}

// The caller's exec gate is asked last, before root: a refusal sends no
// /cmd and returns no unit.
func TestReleaseExecGateRefusesAtTheLastMoment(t *testing.T) {
	h, id, env := releaseHarness(t)
	asked := 0
	gate := func() error { asked++; return errSwapLeaseLost }
	u, err := h.eb.StartRelease(withExecGate(context.Background(), gate), h.rt, id, env, io.Discard)
	var refused launchRefused
	if u != nil || !errors.As(err, &refused) || !errors.Is(err, errSwapLeaseLost) {
		t.Fatalf("StartRelease = %v, %v; want launchRefused over the gate's error and no unit", u, err)
	}
	if asked == 0 {
		t.Error("the exec gate was never asked")
	}
	if n := h.requested("POST /cmd"); n != 0 || len(h.cmdRequests()) != 0 {
		t.Errorf("POST /cmd sent %d times after the gate refused", n)
	}
	if _, err := os.Stat(filepath.Join(provision.InstanceDir(h.eb.DataDir, h.rt.Host), instancectl.LaunchFileName(instancectl.RoleCmd))); err != nil {
		t.Errorf("the gate was not the last step: no launch file before it (%v)", err)
	}
}

// Through the production composition (SplitBackend over the harness's
// ExecBackend): the release seam is found and reaches the exec half; a
// unit-backed row is refused by both methods, marked, before root.
func TestReleaseThroughTheProductionBackend(t *testing.T) {
	shrinkCmdBounds(t)
	h, id, _ := releaseHarness(t)
	var b Backend = productionBackend(t, h.eb)
	rb, ok := b.(ReleaseBackend)
	if !ok {
		t.Fatal("the production backend is not a ReleaseBackend")
	}
	env, err := rb.ReleaseEnv(context.Background(), h.rt)
	if err != nil || env["CARLOS_SOCKET"] != h.rt.Socket || env["CARLOS_ADMIN_TOKEN"] == "" {
		t.Fatalf("ReleaseEnv through SplitBackend = %v (socket %q), %v", sortedKeys(env), env["CARLOS_SOCKET"], err)
	}
	unitRow := h.rt
	unitRow.Backing = registry.BackingUnit
	if env, err := rb.ReleaseEnv(context.Background(), unitRow); env != nil || !errors.Is(err, errNoRootfsControl) || !errors.Is(err, errRootfsRefused) {
		t.Errorf("ReleaseEnv on a unit row = %v, %v; want a marked errNoRootfsControl", env, err)
	}
	if u, err := rb.StartRelease(context.Background(), unitRow, id, env, io.Discard); u != nil || !errors.Is(err, errNoRootfsControl) || !errors.Is(err, errRootfsRefused) {
		t.Errorf("StartRelease on a unit row = %v, %v; want a marked errNoRootfsControl", u, err)
	}
	if n := h.requested("POST /cmd"); n != 0 {
		t.Fatalf("a unit row's release reached root (%d POST /cmd)", n)
	}
	u, err := rb.StartRelease(context.Background(), h.rt, id, env, io.Discard)
	if n := h.requested("POST /cmd"); n != 1 {
		t.Fatalf("POST /cmd sent %d times through SplitBackend, want once", n)
	}
	if release.BoxPlatform() != "linux-arm64" {
		// Root refuses the image itself here (needRootfsStart): the exec
		// half was reached, and the refusal is marked.
		if u != nil || !errors.Is(err, instancectl.ErrStagedImage) || !errors.Is(err, errRootfsRefused) {
			t.Fatalf("StartRelease through SplitBackend on %s = %v, %v; want root's marked refusal", release.BoxPlatform(), u, err)
		}
		needRootfsStart(t)
	}
	if err != nil || u == nil {
		t.Fatalf("StartRelease through SplitBackend = %v, %v", u, err)
	}
	settleAtEnd(t, h, u)
}

// ---- R1b: the operation through the real control handler ---------------

// releaseHarnessService is a Service over the harness (harnessService)
// with build v2 staged declaring procs, an awake entry for the row (taken
// off again before the Service shuts down), its events captured, the
// generations file on disk, and a watchable lease an hour ahead [pf R1.2].
func releaseHarnessService(t *testing.T, procs map[string]release.Process) (*rootfsCtlHarness, *releaseRig) {
	t.Helper()
	shrinkCmdBounds(t)
	h := newRootfsCtlHarness(t)
	h.runProbes()
	id := stageRootfsWithProcesses(t, h.eb, "v2", procs)
	a, _, clk, _ := harnessService(t, h)
	sink := &rootfsSink{}
	a.Logs = sink
	a.GenerationsFile = filepath.Join(t.TempDir(), "generations.json")
	e := &actEntry{host: h.rt.Host, route: h.rt, state: actAwake}
	a.mu.Lock()
	a.entries[h.rt.Host] = e
	a.mu.Unlock()
	t.Cleanup(func() {
		a.mu.Lock()
		if a.entries[h.rt.Host] == e {
			delete(a.entries, h.rt.Host)
		}
		a.mu.Unlock()
	})
	return h, &releaseRig{a: a, clk: clk, e: e, rt: h.rt, id: id, sink: sink, held: newOwnedLease(time.Now().Add(time.Hour), false)}
}

// waitReleaseUnit waits for root to have started the rootfs cmd unit.
func waitReleaseUnit(t *testing.T, h *rootfsCtlHarness) string {
	t.Helper()
	unit := instancectl.RootfsUnitName(instancectl.RoleCmd, h.rt.Host)
	waitFor(t, "root to start "+unit, func() bool { return slices.Contains(h.callsLike("start "), "start --no-block "+unit) })
	return unit
}

func TestReleaseExitNonZero(t *testing.T) {
	h, r := releaseHarnessService(t, releaseProcs())
	needRootfsStart(t)
	ch := r.run(context.Background())
	unit := waitReleaseUnit(t, h)
	if r.record() == nil {
		t.Fatal("no record while the release runs")
	}
	h.finish(unit, "1", "3")
	res := wait(t, ch)
	var rerr *ReleaseError
	if !res.executed || !errors.As(res.err, &rerr) || rerr.Exit != 3 || rerr.Signal != "" || rerr.TimedOut {
		t.Fatalf("runRelease = %v, %v; want ReleaseError{Exit: 3}", res.executed, res.err)
	}
	if !slices.Contains(r.events(), fmt.Sprintf(rolloutwords.EventReleaseFailed, "v2", 3)) {
		t.Errorf("events %q, want C05", r.events())
	}
	if stops := h.callsLike("stop "); len(stops) != 1 || stops[0] != "stop "+unit {
		t.Errorf("systemctl stops %q, want one stop of %s", stops, unit)
	}
	noBinaryCmdUnit(t, h)
	r.noRecord(t, "after the proof")
}

func TestReleaseTimesOut(t *testing.T) {
	procs := releaseProcs()
	rel := procs[release.ProcessRelease]
	rel.TimeoutSec = 1
	procs[release.ProcessRelease] = rel
	h, r := releaseHarnessService(t, procs)
	needRootfsStart(t)
	began := time.Now()
	ch := r.run(context.Background())
	unit := waitReleaseUnit(t, h)
	res := wait(t, ch)
	var rerr *ReleaseError
	if !errors.As(res.err, &rerr) || !rerr.TimedOut || rerr.Took != time.Second {
		t.Fatalf("runRelease = %v; want a timed-out ReleaseError at 1s", res.err)
	}
	if time.Since(began) < time.Second {
		t.Errorf("returned after %v, before its timeout", time.Since(began))
	}
	if stops := h.callsLike("stop "); !slices.Equal(stops, []string{"stop " + unit}) {
		t.Errorf("systemctl stops %q, want %s", stops, unit)
	}
	if ev, err := os.ReadFile(filepath.Join(h.cgroupDir(unit), "cgroup.events")); err != nil || !strings.Contains(string(ev), "populated 0") {
		t.Errorf("the unit's cgroup reads %q (%v), want proven empty", ev, err)
	}
	if !slices.Contains(r.events(), fmt.Sprintf(rolloutwords.EventReleaseTimedOut, "v2", "1s")) {
		t.Errorf("events %q, want C07", r.events())
	}
	noBinaryCmdUnit(t, h)
	r.noRecord(t, "after the proof")
}

func TestReleaseUnprovenKeepsTheRecord(t *testing.T) {
	h, r := releaseHarnessService(t, releaseProcs())
	needRootfsStart(t)
	ch := r.run(context.Background())
	unit := waitReleaseUnit(t, h)
	// A unit that will not stop: its group stays populated.
	h.setStuck(unit, true)
	h.finish(unit, "1", "0")
	res := wait(t, ch)
	if !errors.Is(res.err, errReleaseUnproven) || !res.executed {
		t.Fatalf("runRelease = %v, %v; want errReleaseUnproven", res.executed, res.err)
	}
	if o := classifyRelease(res.err, true); o != releaseUnproven {
		t.Errorf("classified %v, want unproven", o)
	}
	op := r.record()
	if op == nil {
		t.Fatal("the record went with its unit unproven")
	}
	r.a.mu.Lock()
	state := op.state
	r.a.mu.Unlock()
	if state != releaseNotProven {
		t.Errorf("record state %d, want releaseNotProven", state)
	}
	if !pinned(t, r.a, h.rt.Host, "v2") {
		t.Error("the persisted generations file does not name v2 while its unit is unproven")
	}
	if slices.ContainsFunc(r.events(), func(s string) bool { return strings.HasPrefix(s, "the release command of build v2 finished") }) {
		t.Errorf("C04 with the unit unproven: %q", r.events())
	}
	// The group empties; the sweep's pass proves it, and the record and
	// the pin go.
	h.release(unit)
	r.clk.advance(actStopTimeout)
	r.a.mu.Lock()
	r.a.finishPendingStops()
	r.a.mu.Unlock()
	waitFor(t, "the sweep's pass to prove the release unit", func() bool { return r.record() == nil })
	waitFor(t, "the pin to leave the generations file", func() bool { return !pinned(t, r.a, h.rt.Host, "v2") })
	if stops := h.callsLike("stop "); len(stops) < 2 || slices.ContainsFunc(stops, func(s string) bool { return s != "stop "+unit }) {
		t.Errorf("systemctl stops %q, want only %s, retried", stops, unit)
	}
	noBinaryCmdUnit(t, h)
}

// Through the real control handler on every platform: off linux-arm64 the
// staged manifest names no image this box can run, so the process read
// refuses (marked), root is never asked and no record is left; on
// linux-arm64 the release passes.
func TestReleaseThroughTheHarnessService(t *testing.T) {
	h, r := releaseHarnessService(t, releaseProcs())
	ch := r.run(context.Background())
	if release.BoxPlatform() != "linux-arm64" {
		res := wait(t, ch)
		if res.executed || !errors.Is(res.err, errRootfsRefused) || classifyRelease(res.err, false) != releaseRefused {
			t.Fatalf("runRelease on %s = %v, %v; want a marked refusal, refused", release.BoxPlatform(), res.executed, res.err)
		}
		if n := h.requested("POST /cmd"); n != 0 {
			t.Errorf("POST /cmd sent %d times after the refusal", n)
		}
		r.noRecord(t, "after root's refusal")
		if pinned(t, r.a, h.rt.Host, "v2") {
			t.Error("the generations file still names v2 after root's refusal")
		}
		needRootfsStart(t)
	}
	unit := waitReleaseUnit(t, h)
	h.finish(unit, "1", "0")
	if res := wait(t, ch); res.err != nil || !res.executed {
		t.Fatalf("runRelease = %v, %v; want a pass", res.executed, res.err)
	}
	r.noRecord(t, "after the pass")
}
