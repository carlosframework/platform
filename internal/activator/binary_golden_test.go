package activator

// INV-6: binary rows unchanged (rootfs apps Plan 3, "Invariants"). Each
// test here records what a binary row's start, health bound, host kill or
// sidecar answer is today and compares it byte for byte with a file under
// testdata/binary_golden, written once from main at Plan 3 Task 1. Plan 3
// adds rootfs arms beside these paths (N1); a binary row must not notice.
// A change to a golden file needs its own reason in review.
//
// A missing or differing golden fails. CARLOS_WRITE_BINARY_GOLDEN=1 writes
// the files instead (Task 1 only, or a reviewed binary change).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

const binaryGoldenDir = "testdata/binary_golden"

// writeBinaryGolden is read once, before any test here clears the
// environment (goldenEnv).
var writeBinaryGolden = os.Getenv("CARLOS_WRITE_BINARY_GOLDEN") == "1"

// checkBinaryGolden compares got with testdata/binary_golden/name.
func checkBinaryGolden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join(binaryGoldenDir, name)
	if writeBinaryGolden {
		if err := os.MkdirAll(binaryGoldenDir, 0o755); err != nil {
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
		t.Errorf("a binary row changed (INV-6): %s differs\n--- got\n%s\n--- want\n%s", path, got, want)
	}
}

// goldenPaths replaces the test's temporary roots with stable names, the
// longest first.
func goldenPaths(b []byte, roots map[string]string) []byte {
	keys := make([]string, 0, len(roots))
	for k := range roots {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
	s := string(b)
	for _, k := range keys {
		s = strings.ReplaceAll(s, k, roots[k])
	}
	return []byte(s)
}

// nestedRoots is nestedBackend's temporary roots: the opt dir and the root
// holding data and run.
func nestedRoots(b *ExecBackend) map[string]string {
	return map[string]string{b.OptDir: "$OPT", filepath.Dir(b.DataDir): "$ROOT"}
}

// goldenEnv gives the agent a fixed environment for the rest of t, so a
// launch that inherits it (childEnv) is the same on every machine: the
// whole environment is cleared and these set, and restored after. With
// TMPDIR cleared, call it after t's temporary directories are made.
func goldenEnv(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", "/agent/bin") // and t may not run in parallel
	saved := os.Environ()
	t.Cleanup(func() {
		os.Clearenv()
		for _, kv := range saved {
			if k, v, ok := strings.Cut(kv, "="); ok {
				os.Setenv(k, v)
			}
		}
	})
	os.Clearenv()
	for _, kv := range [][2]string{{"PATH", "/agent/bin"}, {"HOME", "/agent"}, {"LANG", "C.UTF-8"}, {"CARLOS_AGENT_ONLY", "stripped"}} {
		os.Setenv(kv[0], kv[1])
	}
}

// goldenControl is fakeControl with the binary verbs that name a build or
// a limit recorded in full: Cmd, CmdExe, StartGenExe and StopGen.
type goldenControl struct {
	fakeGenControl
	mu    sync.Mutex
	verbs []string
}

func newGoldenControl(ctl *fakeControl) *goldenControl {
	return &goldenControl{fakeGenControl: fakeGenControl{ctl}}
}

func (g *goldenControl) note(s string) {
	g.mu.Lock()
	g.verbs = append(g.verbs, s)
	g.mu.Unlock()
}

// record is the verbs recorded in full, then every call fakeControl itself
// recorded, so a call this file does not expect shows too.
func (g *goldenControl) record() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return strings.Join(g.verbs, "\n") + "\n--- fakeControl\n" + strings.Join(g.callList(), "\n") + "\n"
}

func (g *goldenControl) Cmd(ctx context.Context, host string, max int64) (instancectl.StartResponse, error) {
	g.note(fmt.Sprintf("Cmd host=%s memory_max=%d", host, max))
	return g.fakeControl.Cmd(ctx, host, max)
}

func (g *goldenControl) CmdExe(_ context.Context, host string, max int64, x instancectl.StagedExe) (instancectl.StartResponse, error) {
	g.note(fmt.Sprintf("CmdExe host=%s memory_max=%d exe=%+v", host, max, x))
	return instancectl.StartResponse{Unit: instancectl.UnitName(instancectl.RoleCmd, host), Sandbox: "systemd", InvocationID: g.cmdInv}, g.cmdErr
}

func (g *goldenControl) StartGenExe(ctx context.Context, host string, n uint64, max int64, x instancectl.StagedExe) (instancectl.StartResponse, error) {
	g.note(fmt.Sprintf("StartGenExe host=%s gen=%d memory_max=%d exe=%+v", host, n, max, x))
	return g.fakeGenControl.StartGenExe(ctx, host, n, max, x)
}

func (g *goldenControl) StopGen(ctx context.Context, host string, n uint64, kill bool) error {
	g.note(fmt.Sprintf("StopGen host=%s gen=%d kill=%v", host, n, kill))
	return g.fakeGenControl.StopGen(ctx, host, n, kill)
}

// A binary nested row's StartCmd (cmdunit.go): launch.cmd.json's bytes and
// the cmd start root is asked for, on the live link (Control.Cmd) and on
// the serving generation's build (CmdExe).
func TestBinaryStartCmdLaunchGolden(t *testing.T) {
	for _, c := range []struct {
		name    string
		serving *instancectl.StagedExe
	}{
		{"live", nil},
		{"serving", &instancectl.StagedExe{Path: "/opt/carlos/versions/v2/blog", Version: "v2", Digest: strings.Repeat("c", 64)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctl := &fakeControl{cmdInv: "inv1"}
			b, rt := nestedBackend(t, ctl, &fakeUnit{})
			gc := newGoldenControl(ctl)
			b.Control = gc
			b.layoutFn = func(registry.Route) (Layout, string) { return LayoutNested, "" }
			dir := filepath.Join(provision.InstanceDir(b.DataDir, rt.Host), CmdRunDirName, "run_a")
			goldenEnv(t) // after the backend's temporary directories are made
			u, err := b.StartCmd(context.Background(), rt, CmdSpec{RunID: "run_a", Args: []string{"import", "--dry-run"}, RunDir: dir,
				Stdout: &syncBuffer{}, Stderr: &syncBuffer{}, serving: c.serving,
				genEnv: map[string]string{"CARLOS_ADMIN_TOKEN": "tok", "CARLOS_CONTROL_SOCKET": "/x", "SHOP_MODE": "live"}})
			if err != nil {
				t.Fatalf("StartCmd: %v", err)
			}
			cu := u.(*cmdUnit)
			cu.io.out.Close()
			cu.io.errs.Close()
			raw, err := os.ReadFile(filepath.Join(provision.InstanceDir(b.DataDir, rt.Host), "launch.cmd.json"))
			if err != nil {
				t.Fatal(err)
			}
			checkBinaryGolden(t, "start_cmd_"+c.name+".launch.cmd.json", goldenPaths(raw, nestedRoots(b)))
			checkBinaryGolden(t, "start_cmd_"+c.name+".calls", []byte(gc.record()))
		})
	}
}

// StartStaged (genbackend.go) on a binary nested row and a binary flat row:
// the returned Gen, and the start root is asked for (nested) or the argv
// the staged executable ran with (flat, which asks root nothing).
func TestBinaryStartStagedGolden(t *testing.T) {
	t.Run("nested", func(t *testing.T) {
		ctl := &fakeControl{inv: "inv1"}
		unit := &fakeUnit{}
		unit.set("active", "inv1", true, true)
		ctl.stopHook = func(string, instancectl.Role) { unit.set("inactive", "inv1", false, false) }
		b, rt := nestedBackend(t, ctl, unit)
		b.GenContainment = true
		gc := newGoldenControl(ctl)
		b.Control = gc
		g, proc, err := b.StartStaged(context.Background(), rt, Gen{N: 7, Build: "v2", StagedPath: "/opt/carlos/versions/v2/blog", Digest: strings.Repeat("c", 64)})
		if err != nil {
			t.Fatalf("StartStaged: %v", err)
		}
		calls := gc.record()
		if err := proc.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
		raw, err := json.MarshalIndent(g, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		checkBinaryGolden(t, "start_staged_nested.gen.json", append(goldenPaths(raw, nestedRoots(b)), '\n'))
		checkBinaryGolden(t, "start_staged_nested.calls", []byte(calls))
	})
	t.Run("flat", func(t *testing.T) {
		b := testExecBackend(t)
		b.RunDirOverride = t.TempDir()
		host := "blog.example.com"
		stageLive(t, b, host, "v1")
		marker := filepath.Join(t.TempDir(), "argv")
		v2 := filepath.Join(b.OptDir, "versions", "v2", "app")
		if err := os.MkdirAll(filepath.Dir(v2), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := writeExecutable(v2, []byte("#!/bin/sh\nprintf '%s\\n' \"$0\" \"$@\" > '"+marker+"'\nexec sleep 30\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		rt := registry.Route{Host: host, Kind: "instance", DBPath: filepath.Join(b.DataDir, host+".db"),
			Socket: filepath.Join(b.RunDirOverride, host+".sock")}
		g, proc, err := b.StartStaged(context.Background(), rt, Gen{N: 5, Build: "v2", StagedPath: v2})
		if err != nil {
			t.Fatalf("StartStaged: %v", err)
		}
		defer proc.Stop(context.Background()) //nolint:errcheck
		argv := waitForFileContent(t, marker, 2*time.Second)
		roots := map[string]string{b.OptDir: "$OPT", b.DataDir: "$DATA", b.RunDirOverride: "$RUN"}
		raw, err := json.MarshalIndent(g, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		checkBinaryGolden(t, "start_staged_flat.gen.json", append(goldenPaths(raw, roots), '\n'))
		checkBinaryGolden(t, "start_staged_flat.argv", goldenPaths([]byte(argv), roots))
	})
}

// serveAfter binds sock after delay and answers 200 from then on.
func serveAfter(t *testing.T, sock string, delay time.Duration) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(sock), 0o750); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-time.After(delay):
		case <-stop:
			return
		}
		ln, err := net.Listen("unix", sock)
		if err != nil {
			return
		}
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })}
		go func() { <-stop; srv.Close() }()
		srv.Serve(ln) //nolint:errcheck
	}()
	t.Cleanup(func() { close(stop); <-done })
}

// genHealthy (swap.go) and verdictFloorGate (wakeplan.go) bound a binary
// generation's health by spawnHealthTimeout, 30 s. With the bound shrunk,
// a socket that answers after it fails and one that answers before passes,
// and the first wake's verdict window is the bound.
func TestGenHealthyBoundBinary(t *testing.T) {
	var out strings.Builder
	fmt.Fprintf(&out, "spawnHealthTimeout %s\n", spawnHealthTimeout)
	oldBound, oldFloor := spawnHealthTimeout, firstWakeMinVerdict
	spawnHealthTimeout, firstWakeMinVerdict = time.Second, 50*time.Millisecond
	t.Cleanup(func() { spawnHealthTimeout, firstWakeMinVerdict = oldBound, oldFloor })
	dir, err := os.MkdirTemp("", "gh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	a := &Service{}
	for _, c := range []struct {
		name  string
		delay time.Duration
	}{{"answers before the bound", 50 * time.Millisecond}, {"answers after the bound", 2500 * time.Millisecond}} {
		sock := filepath.Join(dir, fmt.Sprintf("g%d.sock", c.delay.Milliseconds()))
		serveAfter(t, sock, c.delay)
		err := a.genHealthy(context.Background(), registry.Route{Host: "blog.example.com", Kind: "instance"}, Gen{N: 7, Socket: sock, Control: sock + ".control"})
		verdict := "healthy"
		if err != nil {
			verdict = "not healthy"
		}
		fmt.Fprintf(&out, "genHealthy, %s: %s\n", c.name, verdict)
	}
	var left time.Duration
	gate := verdictFloorGate(func() error { return nil }, time.Now().Add(time.Hour), healthBoundFor(registry.Route{Host: "blog.example.com", Kind: "instance"}), &left)
	err = gate()
	window := "bounded by spawnHealthTimeout"
	if err != nil || left > spawnHealthTimeout || left < spawnHealthTimeout-100*time.Millisecond {
		window = fmt.Sprintf("%s (err %v)", left, err)
	}
	fmt.Fprintf(&out, "verdictFloorGate window, health due in an hour: %s\n", window)
	checkBinaryGolden(t, "gen_healthy_bound.txt", []byte(out.String()))
}

// KillHost and EmptyHost (genbackend.go) on a binary row. What a unit test
// reaches: no delegation; a delegated root that is not cgroup v2 (the
// proof refused, never nil); and through EmptyHost's open seam an absent
// cgroup (nil), a kernel without cgroup.kill (the leader-only proof) and
// an open that fails; then KillHost through the same seam, and both verbs
// on a populated and an empty host cgroup the seam hands back. Killing a
// real populated cgroup needs a delegated cgroup v2:
// TestClaimContainmentCleanupRespawn's KillHost leg proves it under
// CARLOS_CLAIM_SPAWN_KERNEL=1.
func TestKillHostBinaryGolden(t *testing.T) {
	var out strings.Builder
	rt := registry.Route{Host: "blog.example.com", Kind: "instance"}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	answer := func(err error) string {
		if err == nil {
			return "nil"
		}
		for _, s := range []struct {
			name string
			err  error
		}{{"ErrNoDelegation", cgroup.ErrNoDelegation}, {"ErrNoKill", cgroup.ErrNoKill}, {"ErrStrictUnsupported", cgroup.ErrStrictUnsupported}, {"ErrNoCgroup", cgroup.ErrNoCgroup}} {
			if errors.Is(err, s.err) {
				return s.name
			}
		}
		return "error"
	}
	plain := testExecBackend(t)
	fmt.Fprintf(&out, "KillHost, no delegation: %s\n", answer(plain.KillHost(ctx, rt)))
	fmt.Fprintf(&out, "EmptyHost, no delegation: %s\n", answer(plain.EmptyHost(ctx, rt)))
	for _, c := range []struct {
		host    string
		present bool
	}{{"absent.example.com", false}, {"present.example.com", true}} {
		b, parent := delegatedBackend(t, c.host)
		if !c.present {
			if err := os.RemoveAll(parent); err != nil {
				t.Fatal(err)
			}
		}
		frt := registry.Route{Host: c.host, Kind: "instance"}
		fmt.Fprintf(&out, "KillHost, delegated fixture root, host cgroup present=%v: %s\n", c.present, answer(b.KillHost(ctx, frt)))
		fmt.Fprintf(&out, "EmptyHost, delegated fixture root, host cgroup present=%v: %s\n", c.present, answer(b.EmptyHost(ctx, frt)))
	}
	for _, c := range []struct {
		name string
		open error
	}{
		{"absent cgroup", cgroup.ErrNoCgroup},
		{"no cgroup.kill", fmt.Errorf("%w: open cgroup.kill: no such file or directory", cgroup.ErrNoKill)},
		{"open fails", errors.New("permission denied")},
	} {
		b := testExecBackend(t)
		var opened []string
		b.openHostCleanup = func(host string) (hostCleanup, error) {
			opened = append(opened, host)
			return nil, c.open
		}
		err := b.EmptyHost(ctx, rt)
		fmt.Fprintf(&out, "EmptyHost, %s: %s (opened %v)\n", c.name, answer(err), opened)
	}
	// Added before N1 changed KillHost (Task 1's carry): KillHost through
	// the same open seam, and both verbs on a host cgroup that is
	// populated (killed, then closed) or empty (KillHost kills it anyway;
	// EmptyHost only reads it).
	for _, c := range []struct {
		name string
		open error
	}{
		{"absent cgroup", cgroup.ErrNoCgroup},
		{"no cgroup.kill", fmt.Errorf("%w: open cgroup.kill: no such file or directory", cgroup.ErrNoKill)},
		{"open fails", errors.New("permission denied")},
	} {
		b := testExecBackend(t)
		var opened []string
		b.openHostCleanup = func(host string) (hostCleanup, error) {
			opened = append(opened, host)
			return nil, c.open
		}
		err := b.KillHost(ctx, rt)
		fmt.Fprintf(&out, "KillHost, %s: %s (opened %v)\n", c.name, answer(err), opened)
	}
	for _, populated := range []bool{true, false} {
		for _, verb := range []string{"KillHost", "EmptyHost"} {
			b := testExecBackend(t)
			hc := &goldenHostCgroup{populated: populated}
			var opened []string
			b.openHostCleanup = func(host string) (hostCleanup, error) {
				opened = append(opened, host)
				return hc, nil
			}
			var err error
			if verb == "KillHost" {
				err = b.KillHost(ctx, rt)
			} else {
				err = b.EmptyHost(ctx, rt)
			}
			fmt.Fprintf(&out, "%s, host cgroup populated=%v: %s (opened %v, killed %d, closed %d, populated after %v)\n",
				verb, populated, answer(err), opened, hc.killed, hc.closed, hc.populated)
		}
	}
	checkBinaryGolden(t, "kill_host.txt", []byte(out.String()))
}

// goldenHostCgroup is a host cgroup the open seam hands back: populated
// or not, emptied by its kill.
type goldenHostCgroup struct {
	populated      bool
	killed, closed int
}

func (c *goldenHostCgroup) Populated() (bool, error) { return c.populated, nil }
func (c *goldenHostCgroup) KillAndEmpty(context.Context) error {
	c.killed++
	c.populated = false
	return nil
}
func (c *goldenHostCgroup) Close() error { c.closed++; return nil }

// HasSidecar (backend_exec.go) on a binary row, flat and nested: a planted
// <host>-sidecar.env in the row's data directory answers true, none false.
func TestHasSidecarBinaryGolden(t *testing.T) {
	var out strings.Builder
	flat := testExecBackend(t)
	nested, nrt := nestedBackend(t, &fakeControl{}, &fakeUnit{})
	for _, c := range []struct {
		name string
		b    *ExecBackend
		rt   registry.Route
	}{{"flat", flat, testRoute("bots.example.com")}, {"nested", nested, nrt}} {
		fmt.Fprintf(&out, "%s, none planted: %v\n", c.name, c.b.HasSidecar(c.rt))
		dir := c.b.pathsFor(c.rt).dataDir
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, c.rt.Host+"-sidecar.env"), []byte("CARLOS_BASE=x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&out, "%s, %s-sidecar.env planted: %v\n", c.name, c.rt.Host, c.b.HasSidecar(c.rt))
	}
	checkBinaryGolden(t, "has_sidecar.txt", []byte(out.String()))
}
