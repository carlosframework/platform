//go:build linux

package activator

// Plan 6 Task 7a (Plan 3 Task 12's run half, without --version): carlos
// run on a rootfs row, through the real control handler
// (rootfsCtlHarness). The run's argv reaches root as the image's argv, its
// launch file carries only the composed environment, and its unit is
// polled, stopped and proven gone as the rootfs cmd unit. Not parallel:
// the tests set the agent's PATH or shrink package bounds.
//
// The harness starts a real rootfs image only where the box platform is
// linux-arm64 (release's manifest rule names rootfs-linux-arm64 alone, and
// root resolves the image for its own platform). On another platform the
// request is still sent and checked, and root's refusal of the image is
// checked as a refusal; the tests that need a running unit say so and
// skip.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const rootfsGoldenDir = "testdata/rootfs_golden"

// writeRootfsGolden writes the goldens instead of reading them: once, on
// the code before Task 7a's refactor of startRootfsCmd.
var writeRootfsGolden = os.Getenv("CARLOS_WRITE_ROOTFS_GOLDEN") == "1"

func checkRootfsGolden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join(rootfsGoldenDir, name)
	if writeRootfsGolden {
		if err := os.MkdirAll(rootfsGoldenDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("golden %s: %v", path, err)
	}
	if string(got) != string(want) {
		t.Errorf("the release's start changed: %s differs\n--- got\n%s\n--- want\n%s", path, got, want)
	}
}

// TestStartReleaseIsUnchanged: StartRelease's /cmd (its query, and no
// body) and the launch.cmd.json it writes (Process "release") are byte for
// byte what they were before startRootfsCmd took a rootfsCmdLaunch. The
// goldens were written from 3fd3c3a4.
func TestStartReleaseIsUnchanged(t *testing.T) {
	h := newRootfsCtlHarness(t)
	h.runProbes()
	id := stageRootfsWithProcesses(t, h.eb, "v2", map[string]release.Process{
		release.ProcessWeb:     {Command: []string{"/app/serve"}, WorkingDir: "/app"},
		release.ProcessRelease: {Command: []string{"/app/migrate"}, WorkingDir: "/app"},
	})
	env := map[string]string{"CARLOS_SOCKET": h.rt.Socket, "CARLOS_DB": h.eb.pathsFor(h.rt).dbPath, "SHOP_MODE": "live"}
	u, _ := h.eb.StartRelease(context.Background(), h.rt, id, env, io.Discard)
	if cu, ok := u.(*cmdUnit); ok && cu != nil {
		cu.io.out.Close()
		cu.io.errs.Close()
	}
	roots := nestedRoots(h.eb)
	cmds := h.cmdRequests()
	if len(cmds) != 1 {
		t.Fatalf("%d /cmd requests, want one", len(cmds))
	}
	var lines []string
	for k, vs := range cmds[0].query {
		for _, v := range vs {
			lines = append(lines, k+"="+v)
		}
	}
	sort.Strings(lines)
	got := fmt.Sprintf("query\n%s\nbody %q\n", strings.Join(lines, "\n"), cmds[0].body)
	checkRootfsGolden(t, "start_release.cmd", goldenPaths([]byte(got), roots))
	raw, err := os.ReadFile(filepath.Join(provision.InstanceDir(h.eb.DataDir, h.rt.Host), instancectl.LaunchFileName(instancectl.RoleCmd)))
	if err != nil {
		t.Fatal(err)
	}
	var l instancectl.Launch
	if err := json.Unmarshal(raw, &l); err != nil || l.Process != release.ProcessRelease {
		t.Fatalf("launch.cmd.json %s (%v), want process release", raw, err)
	}
	checkRootfsGolden(t, "start_release.launch.cmd.json", goldenPaths(raw, roots))
}

// harnessStartsImages reports whether the harness's root can start a
// rootfs image on this box.
func harnessStartsImages() bool { return release.BoxPlatform() == "linux-arm64" }

// runSpecIn is a run's spec on the harness's row: its run directory where
// checkCmdRunDir wants it, and buffers for its streams.
func (h *rootfsCtlHarness) runSpecIn(id string, args ...string) CmdSpec {
	dir := filepath.Join(h.eb.pathsFor(h.rt).dataDir, CmdRunDirName, id)
	return CmdSpec{RunID: id, RunDir: dir, Args: args, Stdout: &syncBuffer{}, Stderr: &syncBuffer{}}
}

// noBinaryCmdUnit fails t if root was asked anything about the binary cmd
// unit of the harness's row.
func (h *rootfsCtlHarness) noBinaryCmdUnit(t *testing.T) {
	t.Helper()
	binary := instancectl.UnitName(instancectl.RoleCmd, h.rt.Host)
	for _, c := range h.callsLike("") {
		if strings.Contains(c, binary) {
			t.Errorf("root was asked about the binary cmd unit: %q", c)
		}
	}
}

// listenersClosed fails t if either of the run's stream listeners still
// accepts a connection.
func (h *rootfsCtlHarness) listenersClosed(t *testing.T) {
	t.Helper()
	for _, name := range []string{string(instancectl.RoleCmd), cmdErrSocket} {
		path := h.eb.logSocketNamed(h.rt.Host, name)
		if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
			c.Close()
			t.Errorf("the %s listener %s still accepts", name, path)
		}
	}
}

// TestRootfsRunRunsArgsInTheImage: StartCmd on a rootfs row sends root the
// serving image and the member's arguments exactly as given (no live-link
// prefix) as /cmd's argv, at the row's tier; writes a schema-2
// launch.cmd.json naming process "cmd" with no argv and the composed
// environment only; and never names the binary cmd unit.
func TestRootfsRunRunsArgsInTheImage(t *testing.T) {
	t.Setenv("PATH", "/agent/bin")
	h := newRootfsCtlHarness(t)
	h.runProbes()
	id, err := h.eb.BuildIdentity(h.rt, "v1")
	if err != nil {
		t.Fatal(err)
	}
	spec := h.runSpecIn("run_a", "bin/rails", "db:seed", "--trace")
	spec.serving = stagedExeOf(id)
	spec.genEnv = map[string]string{"SHOP_MODE": "live", "CARLOS_SOCKET": "/tenant/elsewhere.sock", "CARLOS_CONTROL_SOCKET": "/x", "CARLOS_PURGE": "header"}
	u, err := h.eb.StartCmd(context.Background(), h.rt, spec)

	cmds := h.cmdRequests()
	if len(cmds) != 1 {
		t.Fatalf("%d /cmd requests, want one (StartCmd: %v)", len(cmds), err)
	}
	q := cmds[0].query
	if q.Get("runtime") != "rootfs" || q.Get("image") != id.StagedPath || q.Get("version") != "v1" || q.Get("digest") != id.Digest || q.Has("process") {
		t.Fatalf("/cmd query %v, want the serving image %+v and no process", q, id)
	}
	if want := fmt.Sprint(h.eb.tier(h.rt).MemoryMax); q.Get("memory_max") != want {
		t.Errorf("/cmd memory_max %q, want the row's tier %s", q.Get("memory_max"), want)
	}
	want, _ := json.Marshal(map[string][]string{"argv": spec.Args})
	if !bytes.Equal(cmds[0].body, want) {
		t.Fatalf("/cmd body %s, want %s: the member's arguments exactly", cmds[0].body, want)
	}
	for _, a := range spec.Args {
		if strings.HasPrefix(a, "/opt/carlos/live/") {
			t.Errorf("the argv carries a live-link prefix: %q", a)
		}
	}

	l := readLaunchNamed(t, h.eb, h.rt, instancectl.LaunchFileName(instancectl.RoleCmd))
	if l.Schema != instancectl.LaunchSchemaRootfs || l.Runtime != registry.RuntimeRootfsV1 || l.Process != "cmd" || len(l.Argv) != 0 {
		t.Fatalf("launch.cmd.json schema %d runtime %q process %q argv %q; want schema %d, rootfs, cmd, no argv",
			l.Schema, l.Runtime, l.Process, l.Argv, instancectl.LaunchSchemaRootfs)
	}
	for _, want := range []string{"CARLOS_SOCKET=" + h.rt.Socket, "CARLOS_DB=" + h.eb.pathsFor(h.rt).dbPath, "CARLOS_RUN_ID=run_a", "CARLOS_RUN_DIR=" + spec.RunDir, "SHOP_MODE=live"} {
		if !slices.Contains(l.Env, want) {
			t.Errorf("launch env lacks %s:\n%s", want, strings.Join(l.Env, "\n"))
		}
	}
	for _, kv := range l.Env {
		k, _, _ := strings.Cut(kv, "=")
		if k == "PATH" || k == "CARLOS_CONTROL_SOCKET" || k == "CARLOS_PURGE" || kv == "CARLOS_SOCKET=/tenant/elsewhere.sock" {
			t.Errorf("launch env carries %s", kv)
		}
	}
	h.noBinaryCmdUnit(t)

	unit := instancectl.RootfsUnitName(instancectl.RoleCmd, h.rt.Host)
	if !harnessStartsImages() {
		// Root refuses the image itself here (see the file comment): a
		// refusal, nothing started, no unit handed back.
		if !errors.Is(err, instancectl.ErrStagedImage) || !errors.Is(err, errRootfsRefused) || u != nil {
			t.Fatalf("on %s: StartCmd = %v, %v; want root's staged-image refusal, marked, and no unit", release.BoxPlatform(), u, err)
		}
		if starts := h.callsLike("start --no-block " + unit); len(starts) != 0 {
			t.Fatalf("a refused /cmd started %v", starts)
		}
		return
	}
	if err != nil {
		t.Fatalf("StartCmd: %v", err)
	}
	if starts := h.callsLike("start --no-block " + unit); len(starts) != 1 {
		t.Fatalf("root's starts %v, want %s once", h.callsLike("start "), unit)
	}
	raw, err := os.ReadFile(filepath.Join(instancectl.RootfsExeDir(h.srv.ExeRoot, provision.InstanceID(h.rt.Host), instancectl.RoleCmd), "launch.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rl instancectl.RootfsLaunch
	if err := json.Unmarshal(raw, &rl); err != nil {
		t.Fatal(err)
	}
	if rl.Process != "cmd" || !slices.Equal(rl.Argv, spec.Args) || rl.Version != "v1" || !strings.EqualFold(rl.Digest, id.Digest) {
		t.Fatalf("root's launch %+v, want process cmd, argv %q, build v1 at %s", rl, spec.Args, id.Digest)
	}
	h.release(unit)
	if err := u.StopAndSettle(context.Background()); err != nil {
		t.Fatalf("StopAndSettle once the unit ended: %v", err)
	}
	h.noBinaryCmdUnit(t)
}

// TestRootfsRunNeedsTheServingImage: a rootfs run names its image or does
// not start. With none it is refused (errNoCmdExe), and with a partial one
// (errPartialStagedIdentity), both marked; in both nothing is asked of
// root, no launch file is written and no listener is left.
func TestRootfsRunNeedsTheServingImage(t *testing.T) {
	h := newRootfsCtlHarness(t)
	h.runProbes()
	id, err := h.eb.BuildIdentity(h.rt, "v1")
	if err != nil {
		t.Fatal(err)
	}
	partial := stagedExeOf(id)
	partial.Digest = ""
	for _, c := range []struct {
		name    string
		serving *instancectl.StagedExe
		want    error
	}{{"no image", nil, errNoCmdExe}, {"a partial identity", partial, errPartialStagedIdentity}} {
		t.Run(c.name, func(t *testing.T) {
			spec := h.runSpecIn("run_a", "true")
			spec.serving, spec.genEnv = c.serving, map[string]string{}
			u, err := h.eb.StartCmd(context.Background(), h.rt, spec)
			if !errors.Is(err, c.want) || !errors.Is(err, errRootfsRefused) || u != nil {
				t.Fatalf("StartCmd = %v, %v; want %v, marked, and no unit", u, err, c.want)
			}
			if n := len(h.cmdRequests()); n != 0 {
				t.Fatalf("%d /cmd requests, want none", n)
			}
			if _, err := os.Stat(filepath.Join(provision.InstanceDir(h.eb.DataDir, h.rt.Host), instancectl.LaunchFileName(instancectl.RoleCmd))); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("launch.cmd.json: %v, want none written", err)
			}
			for _, name := range []string{string(instancectl.RoleCmd), cmdErrSocket} {
				if _, err := os.Stat(h.eb.logSocketNamed(h.rt.Host, name)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("the %s listener's socket: %v, want none", name, err)
				}
			}
		})
	}
}

// TestRootfsRunRefusedByRootIsARefusal: root answers /cmd 503 (its
// readiness, a probe flipping), then 403 (its image check): each is a
// refusal, marked errRootfsRefused, with no unit handed back, both stream
// listeners closed, and nothing started (INV-4).
func TestRootfsRunRefusedByRootIsARefusal(t *testing.T) {
	h := newRootfsCtlHarness(t)
	h.runProbes()
	id, err := h.eb.BuildIdentity(h.rt, "v1")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		status int
		want   error
	}{{http.StatusServiceUnavailable, instancectl.ErrStartRefused}, {http.StatusForbidden, instancectl.ErrStagedImage}} {
		t.Run(fmt.Sprint(c.status), func(t *testing.T) {
			h.mu.Lock()
			h.cmdStatus = c.status
			h.mu.Unlock()
			spec := h.runSpecIn("run_a", "true")
			spec.serving, spec.genEnv = stagedExeOf(id), map[string]string{}
			u, err := h.eb.StartCmd(context.Background(), h.rt, spec)
			if !errors.Is(err, errRootfsRefused) || !errors.Is(err, c.want) || u != nil {
				t.Fatalf("StartCmd = %v, %v; want a marked %v and no unit", u, err, c.want)
			}
			if v := verdictOf(err); v != gateNoOwnership {
				t.Fatalf("verdictOf = %d, want gateNoOwnership", v)
			}
			h.listenersClosed(t)
			if starts := h.callsLike("start --no-block"); len(starts) != 0 {
				t.Fatalf("a refused /cmd started %v", starts)
			}
		})
	}
	if n := len(h.cmdRequests()); n != 2 {
		t.Fatalf("%d /cmd requests, want the two refused", n)
	}
}

// heldRep is a replica that records its close.
type heldRep struct {
	mu     sync.Mutex
	closed bool
}

func (r *heldRep) Err() error { return nil }
func (r *heldRep) Close(context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	return nil
}
func (r *heldRep) isClosed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed
}

type heldLease struct{ rep *heldRep }

func (l heldLease) Replicate(context.Context, string, time.Duration) (Rep, error) { return l.rep, nil }
func (heldLease) Release(context.Context) error                                   { return nil }

// runHarnessBackend is harnessBackend whose lease's replica records its
// close, so a test sees the replica held while a run is unproven.
type runHarnessBackend struct {
	*harnessBackend
	rep *heldRep
}

func (b *runHarnessBackend) Acquire(ctx context.Context, rt registry.Route) (Lease, error) {
	_, _ = b.harnessBackend.Acquire(ctx, rt)
	return heldLease{rep: b.rep}, nil
}

// awakeHarnessRow is a Service over the harness (harnessService's, with a
// replica that records its close), its startup sweep clean, and the row
// awake through its rootfs generation unit.
func awakeHarnessRow(t *testing.T, h *rootfsCtlHarness) (*Service, *runHarnessBackend, *fakeClock) {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	hb := &runHarnessBackend{harnessBackend: &harnessBackend{SplitBackend: productionBackend(t, h.eb)}, rep: &heldRep{}}
	a := New(Config{Bucket: "test-bucket", Idle: time.Hour}, hb, reg)
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	a.now = clk.now
	a.gens = true
	a.ArmRootfs()
	t.Cleanup(func() { a.Shutdown(context.Background()) })
	if err := reg.Upsert(h.rt); err != nil {
		t.Fatal(err)
	}
	if err := startupSweepFor(a, h); err != nil {
		t.Fatalf("startup sweep: %v", err)
	}
	h.serveGenerations()
	done, err := a.beginRequest(context.Background(), h.rt)
	if err != nil {
		t.Fatalf("wake: %v", err)
	}
	done()
	return a, hb, clk
}

// TestRootfsRunPollsAndStopsTheRootfsUnit: a run started through
// Service.RunCmd on an awake rootfs entry, through the real control
// handler with no binary cmd unit anywhere. Its Poll reads the rootfs cmd
// unit (running, then done with its invocation once it ends). Its Stop
// sends "stop carlos-instance-rootfs-cmd@…" and is unproven while that
// unit's cgroup is populated. A Bounce keeps the stop pending, with the
// lease and replica held, until it empties.
func TestRootfsRunPollsAndStopsTheRootfsUnit(t *testing.T) {
	if !harnessStartsImages() {
		t.Skipf("the harness's root starts a rootfs image only on linux-arm64, and this box is %s", release.BoxPlatform())
	}
	old := roleEmptyBound
	roleEmptyBound = 300 * time.Millisecond
	t.Cleanup(func() { roleEmptyBound = old })
	h := newRootfsCtlHarness(t)
	h.runProbes()
	h.eb.ObservePoll = 20 * time.Millisecond
	a, hb, clk := awakeHarnessRow(t, h)
	host := h.rt.Host

	var settled atomic.Int32
	spec := h.runSpecIn("run_a", "bin/rails", "runner", "Shop.sync")
	spec.AfterSettled = func() { settled.Add(1) }
	run, err := a.RunCmd(context.Background(), h.rt, spec)
	if err != nil {
		t.Fatalf("RunCmd: %v", err)
	}
	unit := instancectl.RootfsUnitName(instancectl.RoleCmd, host)
	if len(h.callsLike("start --no-block "+unit)) != 1 {
		t.Fatalf("root's starts %v, want %s once", h.callsLike("start"), unit)
	}
	h.noBinaryCmdUnit(t)
	l := readLaunchNamed(t, h.eb, h.rt, instancectl.LaunchFileName(instancectl.RoleCmd))
	if !slices.Contains(l.Env, "CARLOS_SOCKET="+h.rt.Socket) {
		t.Fatalf("the run's CARLOS_SOCKET is not the canonical %s:\n%s", h.rt.Socket, strings.Join(l.Env, "\n"))
	}

	type polled struct {
		st  instancectl.CmdStatus
		err error
	}
	pollDone := make(chan polled, 1)
	go func() {
		st, err := run.Poll(context.Background())
		pollDone <- polled{st, err}
	}()
	select {
	case p := <-pollDone:
		t.Fatalf("Poll answered %+v (%v) while the rootfs cmd unit runs; the binary unit would read as gone", p.st, p.err)
	case <-time.After(400 * time.Millisecond):
	}

	h.setStuck(unit, true)
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := run.Stop(sctx); err == nil {
		t.Fatal("the run's Stop proved the rootfs cmd unit gone while its cgroup is populated")
	}
	cancel()
	if len(h.callsLike("stop "+unit)) == 0 {
		t.Fatalf("the run's Stop never reached %s", unit)
	}
	if !a.Bounce(host) {
		t.Fatal("Bounce found no awake entry")
	}
	waitFor(t, "the instance's stop to keep its unproven run", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		e := a.entries[host]
		return e != nil && e.pendingStop
	})
	if hb.rep.isClosed() || !a.hasEntry(host) || settled.Load() != 0 {
		t.Fatalf("while the run's unit was unproven: replica closed %v, entry %v, AfterSettled %d", hb.rep.isClosed(), a.hasEntry(host), settled.Load())
	}
	h.noBinaryCmdUnit(t)

	h.release(unit)
	select {
	case p := <-pollDone:
		if p.err != nil || p.st.State != instancectl.CmdDone || p.st.InvocationID != run.Invocation() {
			t.Fatalf("Poll after the unit ended = %+v, %v; want done for invocation %s", p.st, p.err, run.Invocation())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Poll did not answer once the rootfs cmd unit ended")
	}
	waitFor(t, "the sweep to prove the run gone and finish the stop", func() bool {
		clk.advance(time.Minute)
		a.sweepOnce()
		return !a.hasEntry(host)
	})
	if !hb.rep.isClosed() {
		t.Fatal("the stop finished without closing the replica")
	}
	run.Release()
	waitFor(t, "AfterSettled after the proof", func() bool { return settled.Load() >= 1 })
	time.Sleep(20 * time.Millisecond)
	if n := settled.Load(); n != 1 {
		t.Fatalf("AfterSettled ran %d times, want once after the proof", n)
	}
}
