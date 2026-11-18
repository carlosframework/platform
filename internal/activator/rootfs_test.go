package activator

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
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const (
	rootfsTestHost = "shop.example.com"
	rootfsTestAcct = "acme"
	rootfsTestApp  = "shop"
)

// newRootfsBackend is nestedBackend with a rootfs image staged for
// shop.example.com (acme/shop v1, with a rootfs manifest sibling) and its
// live link pointed at it, both rootfs gates passing, and a fake unit that
// goes inactive and empty once either stop verb is called. It has no files
// store, so the row's secrets are not escrowed (durability 3a's pre-3a
// path): these tests launch without a lease, and escrow_test.go covers
// the escrow.
func newRootfsBackend(t *testing.T) (*ExecBackend, *fakeControl) {
	t.Helper()
	ctl := &fakeControl{inv: "inv1"}
	unit := &fakeUnit{}
	unit.set("active", "inv1", true, true)
	ctl.stopHook = func(string, instancectl.Role) { unit.set("inactive", "inv1", false, false) }
	b, _ := nestedBackend(t, ctl, unit)
	b.RootfsOK = func(context.Context) error { return nil }
	b.RootfsPlacement = func(context.Context, registry.Route) error { return nil }
	b.ControlGroup = func(context.Context, string) (string, error) { return "", nil }
	stageRootfsImage(t, b, "v1", release.KindRootfs)
	pointLive(t, b, rootfsTestHost, release.VersionPath(b.OptDir, rootfsTestAcct, "v1", rootfsTestApp))
	return b, ctl
}

// stageRootfsImage stages acme/shop at ver with a manifest sibling of
// kind naming its digest, as root's staging leaves it.
func stageRootfsImage(t *testing.T, b *ExecBackend, ver, kind string) string {
	t.Helper()
	body := []byte("squashfs image of shop " + ver)
	if err := release.StageArtifact(b.OptDir, rootfsTestAcct, ver, rootfsTestApp, body); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	m := release.Manifest{Schema: 1, App: rootfsTestApp, Version: ver, Kind: kind}
	if kind == release.KindRootfs {
		m.Artifacts = map[string]release.Artifact{release.RootfsArtifactKey: {File: release.RootfsArtifactFile, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body))}}
		m.Processes = map[string]release.Process{release.ProcessWeb: {Command: []string{"/app/serve"}}}
	} else {
		m.Artifacts = map[string]release.Artifact{"linux-arm64": {File: rootfsTestApp, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body))}}
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := release.StageManifest(b.OptDir, rootfsTestAcct, ver, rootfsTestApp, raw); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(sum[:])
}

func pointLive(t *testing.T, b *ExecBackend, host, target string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(b.liveLink(host)), 0o755); err != nil {
		t.Fatal(err)
	}
	os.Remove(b.liveLink(host))
	if err := os.Symlink(target, b.liveLink(host)); err != nil {
		t.Fatal(err)
	}
}

// nestedRoute is a nested row of host on b's test layout.
func nestedRoute(b *ExecBackend, host string) registry.Route {
	return registry.Route{Host: host, Kind: "instance", Hibernate: true,
		DBPath: provision.NestedDBPath(b.DataDir, host),
		Socket: filepath.Join(b.RunDirOverride, "instances", provision.InstanceID(host), "app.sock")}
}

func rootfsRoute(b *ExecBackend) registry.Route {
	rt := nestedRoute(b, rootfsTestHost)
	rt.Runtime = registry.RuntimeRootfsV1
	rt.App, rt.Account, rt.Version = rootfsTestApp, rootfsTestAcct, "v1"
	return rt
}

// serveHealthy is an onStart that binds sock and answers 200, where the
// app's own bind would happen.
func serveHealthy(t *testing.T, sock string) func() {
	return func() { t.Cleanup(serveOK(t, sock)) }
}

func writeInstanceEnv(t *testing.T, b *ExecBackend, rt registry.Route, body string) {
	t.Helper()
	dir := provision.InstanceDir(b.DataDir, rt.Host)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, rt.Host+".env"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readLaunchFile(t *testing.T, b *ExecBackend, rt registry.Route, role instancectl.Role) instancectl.Launch {
	t.Helper()
	return readLaunchNamed(t, b, rt, instancectl.LaunchFileName(role))
}

func readLaunchNamed(t *testing.T, b *ExecBackend, rt registry.Route, name string) instancectl.Launch {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(provision.InstanceDir(b.DataDir, rt.Host), name))
	if err != nil {
		t.Fatal(err)
	}
	var l instancectl.Launch
	if err := json.Unmarshal(raw, &l); err != nil {
		t.Fatal(err)
	}
	return l
}

// plainCtl is a Control and nothing more: no rootfs half.
type plainCtl struct{ Control }

func plainControl(c Control) Control { return plainCtl{c} }

// emptyCmdStream is a cmd stream that never connected, over a closed
// listener, so its Drain returns at once.
func emptyCmdStream(t *testing.T) *cmdStream {
	t.Helper()
	dir, err := os.MkdirTemp("", "cs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "s.sock"))
	if err != nil {
		t.Skipf("cannot bind here (%v)", err)
	}
	ln.Close()
	looped := make(chan struct{})
	close(looped)
	return &cmdStream{ln: ln, w: io.Discard, copied: make(chan struct{}), looped: looped}
}

func noCallStarts(t *testing.T, ctl *fakeControl, prefixes ...string) {
	t.Helper()
	for _, c := range ctl.callList() {
		for _, p := range prefixes {
			if strings.HasPrefix(c, p) {
				t.Errorf("unexpected call %q", c)
			}
		}
	}
}

func TestRootfsStartAsksRootForTheImageWithWebAndNeverTheBinaryStart(t *testing.T) {
	t.Parallel()
	b, ctl := newRootfsBackend(t)
	rt := rootfsRoute(b)
	ctl.onStart = serveHealthy(t, rt.Socket)
	p, ver, err := b.Start(context.Background(), rt)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer p.Stop(context.Background())
	img := ctl.lastRootfsImage()
	if img.Process != release.ProcessWeb || img.Version != "v1" || img.Path != release.VersionPath(b.OptDir, rootfsTestAcct, "v1", rootfsTestApp) || img.Digest == "" || len(img.Argv) != 0 {
		t.Errorf("image named to root = %+v", img)
	}
	if ver != "v1" {
		t.Errorf("spawn version %q", ver)
	}
	noCallStarts(t, ctl, "start "+rt.Host, "startgen", "startexe")
	if up := p.(*unitProc); up.unit != instancectl.RootfsUnitName(instancectl.RoleRun, rt.Host) {
		t.Errorf("proc watches %q", up.unit)
	}
}

// Spec §5.2: the web process gets its socket and database as environment,
// agent-owned, and its launch file names no argv. Nothing of the agent's
// own process environment rides along: the image's PATH is root's launch
// file's (Task 6's carry).
func TestRootfsLaunchFileCarriesSocketAndDBAndNoArgv(t *testing.T) {
	t.Setenv("PATH", "/agent/only/bin:"+os.Getenv("PATH"))
	t.Setenv("AGENT_ONLY_VAR", "box")
	b, ctl := newRootfsBackend(t)
	rt := rootfsRoute(b)
	// The tenant tries to redirect both through its own env file.
	writeInstanceEnv(t, b, rt, "CARLOS_DB=/etc/passwd\nCARLOS_SOCKET=/run/carlos/other.sock\nRAILS_ENV=production\n")
	ctl.onStart = serveHealthy(t, rt.Socket)
	p, _, err := b.Start(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Stop(context.Background())
	l := readLaunchFile(t, b, rt, instancectl.RoleRun)
	if l.Schema != instancectl.LaunchSchemaRootfs || l.Runtime != registry.RuntimeRootfsV1 || l.Process != release.ProcessWeb || len(l.Argv) != 0 || l.Host != rt.Host {
		t.Errorf("launch = %+v", l)
	}
	env := envMap(t, l.Env)
	if env["CARLOS_SOCKET"] != rt.Socket || env["CARLOS_DB"] != rt.DBPath {
		t.Errorf("agent-owned variables lost to the tenant's file: socket=%q db=%q", env["CARLOS_SOCKET"], env["CARLOS_DB"])
	}
	if env["RAILS_ENV"] != "production" || env["CARLOS_HOST"] != rt.Host || env["CARLOS_CONTROL_SOCKET"] != rt.Socket+".control" || len(env["CARLOS_ADMIN_TOKEN"]) < 20 {
		t.Errorf("env = %v", env)
	}
	if _, ok := env["PATH"]; ok {
		t.Errorf("the agent's PATH reached the rootfs launch: %q", env["PATH"])
	}
	if _, ok := env["AGENT_ONLY_VAR"]; ok {
		t.Error("the agent's own environment reached the rootfs launch")
	}
	if !slices.IsSorted(l.Env) {
		t.Errorf("env not one sorted entry per name: %v", l.Env)
	}
}

// The names rootfsVars owns are rootfsOwnedNames, and a tenant's PATH (its
// own choice) is kept.
func TestRootfsVarsOwnsExactlyItsNames(t *testing.T) {
	t.Parallel()
	got := rootfsVars(map[string]string{"PATH": "/app/bin", "CARLOS_DB": "x"}, "/s", "/d")
	var owned []string
	for k := range got {
		if k != "PATH" {
			owned = append(owned, k)
		}
	}
	sort.Strings(owned)
	want := slices.Clone(rootfsOwnedNames)
	sort.Strings(want)
	if !slices.Equal(owned, want) || got["CARLOS_SOCKET"] != "/s" || got["CARLOS_DB"] != "/d" || got["PATH"] != "/app/bin" {
		t.Errorf("rootfsVars = %v, owned %v", got, owned)
	}
	if env := rootfsLaunchEnv(got); !slices.Contains(env, "PATH=/app/bin") {
		t.Errorf("the tenant's own PATH was dropped: %v", env)
	}
}

// C1 from the agent: every gate refuses before root is asked, before any
// listener is bound, before a launch file is written, and before the live
// link is materialized (preflight 2.28: the Materialize hook relays a stage
// to root, so it is "asking root" too).
func TestRootfsStartRefusesBeforeRootOnEveryGate(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		mut  func(b *ExecBackend, rt *registry.Route)
		want string
	}{
		"no rootfs channel": {func(b *ExecBackend, _ *registry.Route) { b.Control = plainControl(b.Control) }, "cannot start a rootfs instance"},
		"rootfs probe failed": {func(b *ExecBackend, _ *registry.Route) {
			b.RootfsOK = func(context.Context) error { return errors.New("root-image fail") }
		}, "root-image fail"},
		"no rootfs gate": {func(b *ExecBackend, _ *registry.Route) { b.RootfsOK = nil }, "cannot start a rootfs instance"},
		"placement refused": {func(b *ExecBackend, _ *registry.Route) {
			b.RootfsPlacement = func(context.Context, registry.Route) error { return errors.New("rootfs placement refused: shared") }
		}, "shared"},
		"no placement gate":   {func(b *ExecBackend, _ *registry.Route) { b.RootfsPlacement = nil }, "cannot start a rootfs instance"},
		"claim control armed": {func(b *ExecBackend, _ *registry.Route) { b.Cfg.HostWrites.Enabled = true }, "claim"},
		"box not nested-ready": {func(b *ExecBackend, _ *registry.Route) {
			b.NestedOK = func() error { return errors.New("no isolation mounts") }
		}, "no isolation mounts"},
		"flat row": {func(b *ExecBackend, rt *registry.Route) {
			rt.DBPath, rt.Socket = provision.DefaultDBPath(b.DataDir, rt.Host), filepath.Join(b.RunDirOverride, rt.Host+".sock")
		}, "nested isolation"},
		"foreign row": {func(b *ExecBackend, rt *registry.Route) {
			rt.Socket = filepath.Join(b.RunDirOverride, "elsewhere.sock")
		}, "nested isolation"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, ctl := newRootfsBackend(t)
			rt := rootfsRoute(b)
			c.mut(b, &rt)
			if name == "flat row" {
				if l, _ := b.Layout(rt); l != LayoutFlat {
					t.Fatalf("the flat case is %s", l)
				}
			}
			os.Remove(b.liveLink(rt.Host)) // so LiveIdentity would have to materialize it
			materialized := 0
			b.Materialize = func(context.Context, string) error { materialized++; return errors.New("not in this test") }
			for _, start := range []func() error{
				func() error { _, _, err := b.Start(context.Background(), rt); return err },
				func() error { _, _, err := b.StartGen(context.Background(), rt, 2, true); return err },
				func() error {
					_, _, err := b.StartGenExe(context.Background(), rt, 3, true, release.StagedIdentity{Version: "v1", StagedPath: "/nowhere", Digest: "00"})
					return err
				},
			} {
				err := start()
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Fatalf("err = %v, want it to say %q", err, c.want)
				}
			}
			if calls := ctl.callList(); len(calls) != 0 {
				t.Errorf("root was asked: %v", calls)
			}
			if materialized != 0 {
				t.Errorf("the live link was materialized %d times before the gate", materialized)
			}
			if _, serr := os.Stat(provision.InstanceDir(b.DataDir, rt.Host)); serr == nil {
				t.Error("the instance directory was laid out (and so a launch file could be) before the gate")
			}
			if ln, lerr := net.Listen("unix", rt.Socket+".control"); lerr == nil {
				ln.Close()
			} else if !errors.Is(lerr, os.ErrNotExist) && !strings.Contains(lerr.Error(), "no such file") {
				t.Errorf("a control listener was bound: %v", lerr)
			}
		})
	}
}

// Root's 403 (ErrStagedImage) is a clean refusal: nothing laid out or
// started, so no stop and nothing uncertain, and the control listener is
// closed (the socket path is free again).
func TestRootfsStartRefusesWhenRootRefusesTheImageAndCleansUp(t *testing.T) {
	t.Parallel()
	b, ctl := newRootfsBackend(t)
	ctl.startErr = fmt.Errorf("%w: digest", instancectl.ErrStagedImage)
	rt := rootfsRoute(b)
	_, _, err := b.Start(context.Background(), rt)
	if !errors.Is(err, instancectl.ErrStagedImage) {
		t.Fatalf("err = %v", err)
	}
	if legacyStartMayRun(err) || startMayHaveRun(nil, err) {
		t.Errorf("a 403 was treated as a start that may have run: %v", err)
	}
	noCallStarts(t, ctl, "stop")
	if ln, lerr := net.Listen("unix", rt.Socket+".control"); lerr != nil {
		t.Errorf("control listener still bound: %v", lerr)
	} else {
		ln.Close()
	}
}

// Any other failure of a rootfs start, a plain 502 included (root's
// "termination unproven" for a unit it found misplaced), may follow a
// start: generation 0 is marked for the wake cleanup's LegacyRunGone,
// never treated as a refusal.
func TestRootfsStartTreatsA502AsAStartThatMayHaveRun(t *testing.T) {
	t.Parallel()
	b, ctl := newRootfsBackend(t)
	ctl.startErr = errors.New("instance-control: HTTP 502: not serving the unit; termination unproven: stop: timed out")
	rt := rootfsRoute(b)
	_, _, err := b.Start(context.Background(), rt)
	if err == nil || errors.Is(err, instancectl.ErrStagedImage) {
		t.Fatalf("err = %v", err)
	}
	if !legacyStartMayRun(err) || !startMayHaveRun(nil, err) {
		t.Errorf("a 502 was not marked as a start that may have run: %v", err)
	}
}

// A generation's failed start is stopped through the rootfs verb and its
// cgroup proven empty; unproven, the error says so and nothing is
// released.
func TestRootfsGenerationStartFailureStopsAndProvesTheGeneration(t *testing.T) {
	old := roleEmptyBound
	roleEmptyBound = 60 * time.Millisecond
	t.Cleanup(func() { roleEmptyBound = old })
	for _, tc := range []struct {
		name string
		// rootUnproven: root's kill answered ErrGenUnproven (files kept);
		// populated: the agent's own read of the cgroup.
		rootUnproven, populated, proven bool
	}{
		{"proven", false, false, true},
		{"populated", false, true, false},
		{"root unproven", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, ctl := newRootfsBackend(t)
			b.GenContainment = true
			ctl.startErr = errors.New("instance-control: HTTP 502: start: failed")
			if tc.rootUnproven {
				ctl.stopGenErr = fmt.Errorf("%w: termination unproven", instancectl.ErrGenUnproven)
			}
			rt := rootfsRoute(b)
			genUnit := instancectl.RootfsGenUnitName(rt.Host, 4)
			var mu sync.Mutex
			var asked []string
			b.CgroupEvents = func(_, unit string) (bool, bool, error) {
				mu.Lock()
				asked = append(asked, unit)
				mu.Unlock()
				return true, tc.populated, nil
			}
			_, g, err := b.StartGen(context.Background(), rt, 4, true)
			if err == nil {
				t.Fatal("started")
			}
			ctl.mustHaveCallPrefix(t, "start-rootfs shop.example.com gen=4")
			// Killed outright, as killFailedGen's StopGen(..., true).
			ctl.mustHaveCallPrefix(t, "stop-rootfs shop.example.com role=run gen=4 worker= kill=true")
			noCallStarts(t, ctl, "stopgen")
			mu.Lock()
			if !tc.rootUnproven && (len(asked) == 0 || asked[0] != genUnit) {
				t.Errorf("proof asked about %v, want %s", asked, genUnit)
			}
			mu.Unlock()
			if g.N != 4 || g.Socket != nestedGenSocketIn(b.pathsFor(rt).runDir, 4) {
				t.Errorf("gen = %+v", g)
			}
			// Unproven, the wake keeps the lease (genStartUnproven, doWake's
			// w.genUnproven) and the generation's launch file stays.
			if got := genStartUnproven(err); got == tc.proven {
				t.Errorf("genStartUnproven = %v with the proof %v: %v", got, tc.proven, err)
			}
			launch := filepath.Join(b.pathsFor(rt).dataDir, instancectl.GenLaunchFileName(4))
			if _, serr := os.Stat(launch); (serr == nil) == tc.proven {
				t.Errorf("launch file present = %v with the proof %v", serr == nil, tc.proven)
			}
			if !startMayHaveRun(nil, err) || verdictOf(err) != gateProceed {
				t.Errorf("a start that may have run was classified as a refusal: %v", err)
			}
		})
	}
}

// Task 11 fix K2: the reaper's proof of a retained failed wake (and every
// other termination proof) kills through KillGen, which for a nested row
// used the binary generation unit; for a rootfs row that unit does not
// exist, its cgroup reads as absent, and a running rootfs generation would
// have been proven gone. KillGen now dispatches on the row's runtime to the
// rootfs kill and the rootfs unit's own cgroup evidence: the proof fails
// while the rootfs gen unit's group is populated, asks about that unit and
// never the binary one, and holds once that group is empty.
func TestTheReaperNeverProvesARootfsGenerationGoneThroughTheBinaryUnit(t *testing.T) {
	old := roleEmptyBound
	roleEmptyBound = 60 * time.Millisecond
	t.Cleanup(func() { roleEmptyBound = old })
	b, ctl := newRootfsBackend(t)
	b.GenContainment = true
	b.Control = fakeGenControl{ctl}
	rt := rootfsRoute(b)
	genUnit := instancectl.RootfsGenUnitName(rt.Host, 4)
	var mu sync.Mutex
	var asked []string
	populated := true
	b.CgroupEvents = func(_, unit string) (bool, bool, error) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, unit)
		if unit == genUnit {
			return true, populated, nil
		}
		return false, false, nil // the binary gen unit: absent
	}
	a := &Service{backend: b}
	// A retained failed wake with no process handle: the reaper's shape.
	if a.failedWakeStopped(rt, Gen{N: 4}, nil, LayoutNested) {
		t.Fatal("a rootfs generation whose unit's group is populated was proven gone")
	}
	ctl.mustHaveCallPrefix(t, "stop-rootfs shop.example.com role=run gen=4 worker= kill=true")
	noCallStarts(t, ctl, "stopgen")
	mu.Lock()
	if !slices.Contains(asked, genUnit) || slices.Contains(asked, instancectl.GenUnitName(rt.Host, 4)) {
		t.Errorf("the proof asked about %v, want the rootfs gen unit %s and never the binary one", asked, genUnit)
	}
	populated = false
	mu.Unlock()
	if !a.failedWakeStopped(rt, Gen{N: 4}, nil, LayoutNested) {
		t.Fatal("a rootfs generation whose unit's group is empty was not proven gone")
	}
	noCallStarts(t, ctl, "stopgen")
}

// Final review I1, client through activator: the agent's own readiness
// passed, root answers a pre-start refusal (503: the probe failed between
// the agent's check and root's preflight, or claim control; 501: the
// service has no rootfs units). The real client types it ErrStartRefused,
// spawnRootfs marks it a refusal, nothing may have run, no stop is asked,
// and classifyStep records no failure of the build. A 502 stays a start
// that may have run.
func TestRootsPreStartRefusalIsNeverABuildFailure(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		body   string
		refuse bool
	}{
		{"503 not ready", http.StatusServiceUnavailable, "not starting the unit: this box has not passed the rootfs isolation probe on this boot (mdwe)", true},
		{"501 unconfigured", http.StatusNotImplemented, "not starting the unit: rootfs units are not configured on this service", true},
		{"502 may have run", http.StatusBadGateway, "start: exit status 1", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var mu sync.Mutex
			var requests []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				requests = append(requests, r.Method+" "+r.URL.Path)
				mu.Unlock()
				if r.Method == http.MethodPost && r.URL.Path == "/start" {
					http.Error(w, c.body, c.status)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer srv.Close()
			b, _ := newRootfsBackend(t)
			addr := srv.Listener.Addr().String()
			b.Control = &instancectl.Client{Path: addr, Dial: func(ctx context.Context, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
			}}
			rt := rootfsRoute(b)
			_, _, err := b.Start(context.Background(), rt)
			if err == nil {
				t.Fatal("started")
			}
			if got := errors.Is(err, instancectl.ErrStartRefused); got != c.refuse {
				t.Errorf("ErrStartRefused = %v, want %v: %v", got, c.refuse, err)
			}
			if got := errors.Is(err, errRootfsRefused); got != c.refuse {
				t.Errorf("errRootfsRefused = %v, want %v: %v", got, c.refuse, err)
			}
			if got := classifyStep(context.Background(), err) == stepFailed; got == c.refuse {
				t.Errorf("classifyStep records a build failure = %v, want %v: %v", got, !c.refuse, err)
			}
			if got := startMayHaveRun(nil, err) || legacyStartMayRun(err); got == c.refuse {
				t.Errorf("may have run = %v, want %v: %v", got, !c.refuse, err)
			}
			mu.Lock()
			defer mu.Unlock()
			starts, stops := 0, 0
			for _, r := range requests {
				switch r {
				case "POST /start":
					starts++
				case "POST /stop":
					stops++
				}
			}
			if starts != 1 || (c.refuse && stops != 0) {
				t.Errorf("root saw %d starts and %d stops (%v); a refusal asks for no stop", starts, stops, requests)
			}
		})
	}
}

// Final review I3: a rootfs handle's observer uses the rootfs-aware cgroup
// evidence. A foreign invocation of the unit runs outside the host slice
// (root could not stop it: the expected cgroup is absent, the group systemd
// reports is populated) and the agent's own stop fails: the handle is not
// finalised, its launch file stays, and the stop is asked again. Once the
// stop succeeds and the reported group empties, the handle completes and
// the launch file goes.
func TestObserveKeepsARootfsHandleWhileTheReportedGroupIsPopulated(t *testing.T) {
	b, ctl := newRootfsBackend(t)
	b.GenContainment = true
	b.CgroupRoot = t.TempDir()
	rt := rootfsRoute(b)
	unit := instancectl.RootfsGenUnitName(rt.Host, 2)
	fake := &fakeUnit{}
	fake.set("active", "inv1", true, true)
	b.UnitState, b.CgroupEvents = fake.state, fake.events
	ctl.stopHook = nil
	ctl.onStart = serveHealthy(t, nestedGenSocketIn(b.pathsFor(rt).runDir, 2))
	stray := "/system.slice/" + unit
	b.ControlGroup = func(_ context.Context, u string) (string, error) {
		if u != unit {
			return "", nil
		}
		return stray, nil
	}
	events := filepath.Join(b.CgroupRoot, stray, "cgroup.events")
	if err := os.MkdirAll(filepath.Dir(events), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(events, []byte("populated 1\nfrozen 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p, _, err := b.StartGen(context.Background(), rt, 2, true)
	if err != nil {
		t.Fatal(err)
	}
	launch := filepath.Join(b.pathsFor(rt).dataDir, instancectl.GenLaunchFileName(2))
	if _, err := os.Stat(launch); err != nil {
		t.Fatal(err)
	}
	// The foreign invocation: outside the slice (the expected cgroup is
	// absent), its reported group populated, and the stop failing. The
	// stop is asked again while the failure persists.
	stops := func() int {
		n := 0
		for _, c := range ctl.callList() {
			if strings.HasPrefix(c, "stop-rootfs shop.example.com role=run gen=2") {
				n++
			}
		}
		return n
	}
	ctl.setStopRootfsErr(errors.New("instance-control: HTTP 502: stop: termination unproven"))
	fake.set("active", "inv-foreign", false, false)
	time.Sleep(300 * time.Millisecond)
	if p.Exited() {
		t.Fatal("the handle was finalised while the foreign invocation's reported group is populated and its stop failed")
	}
	if _, err := os.Stat(launch); err != nil {
		t.Fatalf("the generation's launch file went while termination is unproven: %v", err)
	}
	if n := stops(); n < 2 {
		t.Fatalf("%d stop attempts while the stop keeps failing, want the stop asked again", n)
	}
	// The stop succeeds (a further, successful retry) while the reported
	// group is still populated: the expected cgroup is absent, which the
	// old proof read as empty; the rootfs-aware evidence keeps the handle.
	before := stops()
	ctl.setStopRootfsErr(nil)
	time.Sleep(300 * time.Millisecond)
	if n := stops(); n <= before {
		t.Fatal("no successful retry of the stop once it could succeed")
	}
	if p.Exited() {
		t.Fatal("the handle was finalised on the absent expected cgroup while the reported group is populated")
	}
	if _, err := os.Stat(launch); err != nil {
		t.Fatalf("the generation's launch file went while the reported group is populated: %v", err)
	}
	settled := stops()
	time.Sleep(100 * time.Millisecond)
	if n := stops(); n != settled {
		t.Errorf("the stop was asked again after it succeeded (%d then %d)", settled, n)
	}
	// The reported group empties: proven.
	if err := os.WriteFile(events, []byte("populated 0\nfrozen 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for !p.Exited() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !p.Exited() {
		t.Fatal("the handle did not complete once the stop succeeded and the reported group emptied")
	}
	if _, err := os.Stat(launch); !os.IsNotExist(err) {
		t.Errorf("the launch file after the proof: %v", err)
	}
}

// Merge prep N1: a BINARY handle's observer behaves exactly as at main
// after a failed stop of a foreign invocation: one stop attempt, then the
// host slice's cgroup evidence decides, so an empty expected cgroup
// completes the handle without a further stop.
func TestBinaryObserverCompletesFromCgroupEvidenceAfterAFailedForeignStop(t *testing.T) {
	ctl := &fakeControl{inv: "inv1"}
	unit := &fakeUnit{}
	unit.set("active", "inv1", true, true)
	b, rt := nestedBackend(t, ctl, unit)
	b.ControlGroup = func(context.Context, string) (string, error) {
		t.Error("a binary handle asked for the reported control group")
		return "", nil
	}
	ctl.onStart = serveHealthy(t, rt.Socket)
	p, _, err := b.Start(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	ctl.mu.Lock()
	ctl.stopErr = errors.New("instance-control: HTTP 502: stop: timed out")
	ctl.mu.Unlock()
	unit.set("active", "inv-foreign", false, false)
	deadline := time.Now().Add(3 * time.Second)
	for !p.Exited() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !p.Exited() {
		t.Fatal("a binary handle stayed pending after a failed foreign stop with its cgroup empty; main completes it")
	}
	stops := 0
	for _, c := range ctl.callList() {
		if c == "stop h.example.com run" {
			stops++
		}
	}
	if stops != 1 {
		t.Errorf("%d binary stops, want exactly one (no retry on a binary handle)", stops)
	}
}

// Final review M2: KillGen dispatches on the row's runtime before the
// layout. A rootfs generation off the nested layout is refused by name,
// never proven gone by the absence of a binary child it never had, and root
// is asked nothing.
func TestKillGenRefusesARootfsGenerationOffTheNestedLayout(t *testing.T) {
	t.Parallel()
	b, ctl := newRootfsBackend(t)
	b.GenContainment = true
	b.Control = fakeGenControl{ctl}
	rt := rootfsRoute(b)
	rt.DBPath, rt.Socket = provision.DefaultDBPath(b.DataDir, rt.Host), filepath.Join(b.RunDirOverride, rt.Host+".sock")
	err := b.KillGen(context.Background(), rt, 3)
	if err == nil || !strings.Contains(err.Error(), "refusing to kill rootfs generation 3") || !strings.Contains(err.Error(), rootfsNotNestedText) {
		t.Fatalf("KillGen of a flat rootfs row = %v, want the rootfs refusal", err)
	}
	if errors.Is(err, errNoGenContainment) || errors.Is(err, cgroup.ErrNoDelegation) {
		t.Errorf("the refusal reads as a binary arm's answer: %v", err)
	}
	if calls := ctl.callList(); len(calls) != 0 {
		t.Errorf("root was asked: %v", calls)
	}
}

// R9: a rootfs row runs in the 1 GiB tier, and root is asked with it,
// whatever the build's own manifest tier would say.
func TestRootfsRowsGetTheChildrenTier(t *testing.T) {
	t.Parallel()
	b, ctl := newRootfsBackend(t)
	b.Tier = func(registry.Route) cgroup.Limit { return cgroup.TierDefault }
	b.TierOf = func(registry.Route, string) cgroup.Limit { return cgroup.TierDefault }
	rt := rootfsRoute(b)
	if got := b.GenTier(rt, "v1"); got != cgroup.TierChildren {
		t.Fatalf("GenTier = %+v, want TierChildren", got)
	}
	if got := b.tier(rt); got != cgroup.TierChildren {
		t.Fatalf("tier = %+v, want TierChildren", got)
	}
	if got := b.GenTier(nestedRoute(b, "blog.example.com"), "v1"); got != cgroup.TierDefault {
		t.Fatalf("a binary row's GenTier = %+v", got)
	}
	ctl.onStart = serveHealthy(t, rt.Socket)
	p, _, err := b.Start(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Stop(context.Background())
	ctl.mustHaveCallPrefix(t, fmt.Sprintf("start-rootfs shop.example.com gen=0 memory_max=%d", cgroup.TierChildren.MemoryMax))
}

func TestRootfsHealthBoundIs120Seconds(t *testing.T) {
	if rootfsHealthTimeout != 120*time.Second {
		t.Fatalf("rootfsHealthTimeout = %v", rootfsHealthTimeout)
	}
	// And a rootfs wake uses it: with a short override the wake fails with
	// the rootfs line, and the unit is stopped through the rootfs verb.
	old := rootfsHealthTimeout
	rootfsHealthTimeout = 200 * time.Millisecond
	t.Cleanup(func() { rootfsHealthTimeout = old })
	b, ctl := newRootfsBackend(t)
	rt := rootfsRoute(b)
	began := time.Now()
	_, _, err := b.Start(context.Background(), rt) // nothing serves the socket
	if err == nil || !strings.Contains(err.Error(), rootfsHealthText) {
		t.Fatalf("err = %v", err)
	}
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("the health wait took %s, not rootfsHealthTimeout", took)
	}
	ctl.mustHaveCallPrefix(t, "stop-rootfs shop.example.com role=run gen=0")
	noCallStarts(t, ctl, "stop shop.example.com")
}

func TestRootfsStopAndObserveUseTheRootfsUnitName(t *testing.T) {
	t.Parallel()
	b, ctl := newRootfsBackend(t)
	rt := rootfsRoute(b)
	ctl.onStart = serveHealthy(t, rt.Socket)
	p, _, err := b.Start(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctl.mustHaveCallPrefix(t, "stop-rootfs shop.example.com role=run gen=0")
	noCallStarts(t, ctl, "stop shop.example.com")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	before := len(ctl.callList())
	if err := b.LegacyRunGone(ctx, rt); err != nil {
		t.Errorf("LegacyRunGone: %v", err)
	}
	if calls := ctl.callList()[before:]; len(calls) != 1 || !strings.HasPrefix(calls[0], "stop-rootfs shop.example.com role=run gen=0") {
		t.Errorf("LegacyRunGone asked %v", calls)
	}
}

// Task 5's carry: root stops a rootfs unit it found outside the host
// slice, and when that stop is unproven the unit's processes are in the
// group systemd reports. The host-slice path names no cgroup at all
// (absent reads as empty), so the proof must read the reported group.
func TestRootfsLegacyRunGoneProvesTheReportedControlGroup(t *testing.T) {
	t.Parallel()
	b, _ := newRootfsBackend(t)
	rt := rootfsRoute(b)
	b.CgroupRoot = t.TempDir()
	unit := instancectl.RootfsUnitName(instancectl.RoleRun, rt.Host)
	stray := "/system.slice/" + unit
	var mu sync.Mutex
	askedCG := 0
	b.ControlGroup = func(_ context.Context, u string) (string, error) {
		mu.Lock()
		askedCG++
		mu.Unlock()
		if u != unit {
			t.Errorf("control group asked of %q", u)
		}
		return stray, nil
	}
	b.CgroupEvents = func(string, string) (bool, bool, error) { return false, false, nil } // the host-slice path: absent
	events := filepath.Join(b.CgroupRoot, stray, "cgroup.events")
	if err := os.MkdirAll(filepath.Dir(events), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(events, []byte("populated 1\nfrozen 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := b.LegacyRunGone(ctx, rt); err == nil || !strings.Contains(err.Error(), "processes remain") {
		t.Fatalf("LegacyRunGone with the reported group populated = %v", err)
	}
	if err := os.WriteFile(events, []byte("populated 0\nfrozen 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()
	if err := b.LegacyRunGone(ctx2, rt); err != nil {
		t.Fatalf("LegacyRunGone once the reported group is empty: %v", err)
	}
	// A binary row's proof is unchanged: systemd's group is never asked.
	mu.Lock()
	askedCG = 0
	mu.Unlock()
	brt := nestedRoute(b, "blog.example.com")
	if err := b.LegacyRunGone(ctx2, brt); err != nil {
		t.Fatalf("binary LegacyRunGone: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if askedCG != 0 {
		t.Errorf("a binary row's proof asked systemd's control group %d times", askedCG)
	}
}

// A control group that is not a clean absolute path is no evidence.
func TestRootfsUnitEventsRefusesAnUncleanControlGroup(t *testing.T) {
	t.Parallel()
	b, _ := newRootfsBackend(t)
	b.CgroupEvents = func(string, string) (bool, bool, error) { return false, false, nil }
	for _, cg := range []string{"system.slice/x.service", "/system.slice/../../etc", "/a//b"} {
		b.ControlGroup = func(context.Context, string) (string, error) { return cg, nil }
		if _, _, err := b.unitEvents(context.Background(), rootfsRoute(b), "u.service"); err == nil {
			t.Errorf("control group %q read as evidence", cg)
		}
	}
	b.ControlGroup = func(context.Context, string) (string, error) { return "", errors.New("systemctl failed") }
	if _, populated, err := b.unitEvents(context.Background(), rootfsRoute(b), "u.service"); err == nil || !populated {
		t.Errorf("an unreadable control group read as empty")
	}
}

// Astra R1 finding 1, agent side: a cmd unit of a rootfs row polls the
// rootfs cmd unit, stops it through the rootfs verb and proves THAT unit's
// cgroup empty. The fake cgroup reader records which unit it was asked
// about; the rootfs cmd unit's cgroup stays populated, the binary one's is
// empty, so a proof of the wrong unit would wrongly succeed.
func TestRootfsCmdUnitPollsStopsAndProvesTheRootfsUnit(t *testing.T) {
	b, ctl := newRootfsBackend(t)
	rt := rootfsRoute(b)
	var mu sync.Mutex
	var asked []string
	populated := map[string]bool{instancectl.RootfsUnitName(instancectl.RoleCmd, rt.Host): true}
	b.CgroupEvents = func(slice, unit string) (bool, bool, error) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, unit)
		return true, populated[unit], nil
	}
	old := roleEmptyBound
	roleEmptyBound = 50 * time.Millisecond
	t.Cleanup(func() { roleEmptyBound = old })
	ctl.cmdStatusRootfs = instancectl.CmdStatus{InvocationID: "inv-r", State: instancectl.CmdRunning}
	ctl.cmdStatus = instancectl.CmdStatus{InvocationID: "inv-r", State: instancectl.CmdGone} // what the BINARY unit's poll would say
	u := &cmdUnit{b: b, rt: rt, role: instancectl.RoleCmd, inv: "inv-r", io: oneShotIO{out: emptyCmdStream(t), errs: emptyCmdStream(t)}}
	st, err := u.Poll(context.Background())
	if err != nil || st.State != instancectl.CmdRunning {
		t.Fatalf("Poll = %+v, %v; want running from the rootfs unit", st, err)
	}
	ctl.mustHaveCallPrefix(t, "cmdstatus-rootfs shop.example.com inv-r")
	noCallStarts(t, ctl, "cmdstatus shop.example.com")
	if err := u.StopAndSettle(context.Background()); err == nil {
		t.Fatal("StopAndSettle proved a unit whose cgroup is still populated")
	}
	ctl.mustHaveCallPrefix(t, "stop-rootfs shop.example.com role=cmd gen=0")
	noCallStarts(t, ctl, "stop shop.example.com cmd")
	mu.Lock()
	if len(asked) == 0 || asked[0] != instancectl.RootfsUnitName(instancectl.RoleCmd, rt.Host) {
		t.Errorf("cgroup proof asked about %v, want the rootfs cmd unit", asked)
	}
	populated[instancectl.RootfsUnitName(instancectl.RoleCmd, rt.Host)] = false
	mu.Unlock()
	if err := u.StopAndSettle(context.Background()); err != nil {
		t.Fatalf("StopAndSettle once the rootfs unit's cgroup is empty: %v", err)
	}
	// A rootfs row whose control has no rootfs half gets an error, never
	// a poll of the binary unit.
	b2, ctl2 := newRootfsBackend(t)
	b2.Control = plainControl(ctl2)
	if _, err := (&cmdUnit{b: b2, rt: rootfsRoute(b2), role: instancectl.RoleCmd, inv: "inv-r"}).Poll(context.Background()); !errors.Is(err, errNoRootfsControl) {
		t.Errorf("Poll without a rootfs channel = %v", err)
	}
	if len(ctl2.callList()) != 0 {
		t.Errorf("calls without a rootfs channel: %v", ctl2.callList())
	}
	// A binary row's cmd unit is unchanged: binary poll, binary stop,
	// binary unit.
	brt := nestedRoute(b, "blog.example.com")
	ub := &cmdUnit{b: b, rt: brt, role: instancectl.RoleCmd, inv: "inv-b", io: oneShotIO{out: emptyCmdStream(t), errs: emptyCmdStream(t)}}
	ub.Poll(context.Background())
	ctl.mustHaveCallPrefix(t, "cmdstatus blog.example.com inv-b")
	mu.Lock()
	asked = nil
	mu.Unlock()
	if err := ub.StopAndSettle(context.Background()); err != nil {
		t.Fatalf("binary StopAndSettle: %v", err)
	}
	ctl.mustHaveCallPrefix(t, "stop blog.example.com cmd")
	mu.Lock()
	defer mu.Unlock()
	if len(asked) == 0 || asked[0] != instancectl.UnitName(instancectl.RoleCmd, brt.Host) {
		t.Errorf("binary cgroup proof asked about %v", asked)
	}
}

func TestBinaryRowsAreUntouchedByTheRootfsPath(t *testing.T) {
	t.Parallel()
	b, ctl := newRootfsBackend(t)
	b.RootfsOK = func(context.Context) error { t.Error("RootfsOK asked for a binary row"); return nil }
	b.RootfsPlacement = func(context.Context, registry.Route) error {
		t.Error("RootfsPlacement asked for a binary row")
		return nil
	}
	rt := nestedRoute(b, "blog.example.com")
	stageLive(t, b, rt.Host, "v1")
	ctl.onStart = serveHealthy(t, rt.Socket)
	p, _, err := b.Start(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Stop(context.Background())
	noCallStarts(t, ctl, "start-rootfs", "stop-rootfs")
	l := readLaunchFile(t, b, rt, instancectl.RoleRun)
	if l.Schema != instancectl.LaunchSchema || l.Runtime != "" || l.Process != "" || len(l.Argv) == 0 {
		t.Errorf("binary launch file changed shape: %+v", l)
	}
	if env := envMap(t, l.Env); env["CARLOS_SOCKET"] != "" || env["CARLOS_DB"] != "" {
		t.Errorf("a binary launch carries the rootfs variables: %v", env)
	}
	if up := p.(*unitProc); up.unit != instancectl.UnitName(instancectl.RoleRun, rt.Host) {
		t.Errorf("proc watches %q", up.unit)
	}
}

// StartGenExe on a recorded image: the gates, the digest, and the
// generation's own socket is the CARLOS_SOCKET the process is handed (Plan
// 3 D1). A changed image starts nothing.
func TestRootfsStartGenExeRunsTheRecordedImageOnItsOwnSocket(t *testing.T) {
	t.Parallel()
	b, ctl := newRootfsBackend(t)
	rt := rootfsRoute(b)
	sum := stageRootfsImage(t, b, "v2", release.KindRootfs)
	id := release.StagedIdentity{Version: "v2", StagedPath: release.VersionPath(b.OptDir, rootfsTestAcct, "v2", rootfsTestApp), Digest: sum}
	sock := nestedGenSocketIn(b.pathsFor(rt).runDir, 7)
	ctl.onStart = serveHealthy(t, sock)
	p, g, err := b.StartGenExe(context.Background(), rt, 7, true, id)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Stop(context.Background())
	if g.Socket != sock || g.Build != "v2" || g.StagedPath != id.StagedPath || g.Digest != sum || g.Tier != cgroup.TierChildren {
		t.Errorf("gen = %+v", g)
	}
	if img := ctl.lastRootfsImage(); img.Path != id.StagedPath || img.Version != "v2" || img.Digest != sum || img.Process != release.ProcessWeb {
		t.Errorf("image = %+v", img)
	}
	if env := envMap(t, readLaunchFile(t, b, rt, instancectl.RoleRun).Env); env["CARLOS_SOCKET"] != sock || env["CARLOS_CONTROL_SOCKET"] != sock+".control" {
		t.Errorf("CARLOS_SOCKET %q, control %q; want the generation's %q", env["CARLOS_SOCKET"], env["CARLOS_CONTROL_SOCKET"], sock)
	}

	b2, ctl2 := newRootfsBackend(t)
	changed := id
	changed.Digest = strings.Repeat("0", 64)
	if _, _, err := b2.StartGenExe(context.Background(), rootfsRoute(b2), 8, true, changed); !errors.Is(err, release.ErrStagedCopyChanged) {
		t.Fatalf("a changed image: %v", err)
	}
	if len(ctl2.callList()) != 0 {
		t.Errorf("root was asked for a changed image: %v", ctl2.callList())
	}
}

// RFS-2-C07 from the agent: a binary staged under a rootfs row is refused
// before anything is prepared or asked of root.
func TestRootfsStartRefusesABinaryStagedUnderARootfsRow(t *testing.T) {
	t.Parallel()
	b, ctl := newRootfsBackend(t)
	rt := rootfsRoute(b)
	stageRootfsImage(t, b, "v3", "binary")
	pointLive(t, b, rt.Host, release.VersionPath(b.OptDir, rootfsTestAcct, "v3", rootfsTestApp))
	_, _, err := b.Start(context.Background(), rt)
	if err == nil || !strings.Contains(err.Error(), rootfsBinaryStagedText) {
		t.Fatalf("err = %v", err)
	}
	if len(ctl.callList()) != 0 {
		t.Errorf("root was asked: %v", ctl.callList())
	}
	if _, serr := os.Stat(filepath.Join(provision.InstanceDir(b.DataDir, rt.Host), instancectl.LaunchFileName(instancectl.RoleRun))); serr == nil {
		t.Error("a launch file was written")
	}
}

// A rootfs row never reaches a binary launch: the binary unit starts
// (seed, sidecar, a swap's spawn) refuse it at nestedGate, and the flat
// seam refuses it with RFS-2-C01. A run (StartCmd) takes its rootfs arm.
// Nothing is asked of root.
func TestRootfsRowsNeverTakeABinaryLaunch(t *testing.T) {
	t.Parallel()
	b, ctl := newRootfsBackend(t)
	rt := rootfsRoute(b)
	rt.Seed = "seed"
	for name, start := range map[string]func() error{
		"seed":    func() error { return b.Seed(context.Background(), rt) },
		"sidecar": func() error { _, err := b.startSidecarUnit(context.Background(), rt); return err },
		"spawn": func() error {
			_, _, err := b.spawnUnitFrom(context.Background(), rt, rt.Socket, 0, nil, cgroup.Limit{})
			return err
		},
	} {
		if err := start(); !errors.Is(err, errRootfsBinaryLaunch) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A run (StartCmd) takes its rootfs arm since Plan 6 Task 7a, never
	// the binary one: with no image to name it is refused (errNoCmdExe,
	// marked) before anything is asked of root.
	_, err := b.StartCmd(context.Background(), rt, CmdSpec{RunID: "r1", RunDir: filepath.Join(provision.InstanceDir(b.DataDir, rt.Host), CmdRunDirName, "r1")})
	if !errors.Is(err, errNoCmdExe) || !errors.Is(err, errRootfsRefused) || errors.Is(err, errRootfsBinaryLaunch) {
		t.Errorf("cmd: %v, want the rootfs arm's errNoCmdExe, marked", err)
	}
	if len(ctl.callList()) != 0 {
		t.Errorf("root was asked: %v", ctl.callList())
	}
	built := false
	if _, _, err := b.spawnInCgroupGated(rt, cgroup.Limit{}, func() *exec.Cmd { built = true; return exec.Command("true") }, nil); err == nil || !strings.Contains(err.Error(), rootfsNotNestedText) || built {
		t.Errorf("the flat seam: %v (built %v)", err, built)
	}
}

// Fix round 1, item 2: a rootfs row's swap or hold on a box that refuses it
// is a refusal of the start, never a failure of the build. The swap's
// StartStaged takes its rootfs arm (Plan 3 N1), whose rootfsGates refuse
// on a box with no rootfs probe before root is asked; both modes are
// abandoned with nothing executed.
func TestARootfsSwapOrHoldOnARefusingBoxIsARefusal(t *testing.T) {
	t.Parallel()
	for _, mode := range []SwapMode{ModeOverlap, ModeHold} {
		t.Run(string(mode), func(t *testing.T) {
			f := newSwapFixture(t)
			b := newLaunchBackend(t, "nested", f.b)
			b.rt.Runtime = registry.RuntimeRootfsV1
			f.a.backend = b
			id := markerScript(t, t.TempDir(), "v2", filepath.Join(t.TempDir(), "v2.ran"))
			at := f.attempt(mode)
			at.StagedPath, at.Digest = id.StagedPath, id.Digest
			res := f.a.Swap(context.Background(), at, f.newest)
			if res.Outcome != SwapAbandoned || res.Executed {
				t.Fatalf("Swap = %+v, want abandoned with nothing executed", res)
			}
			b.ctl.mu.Lock()
			asked := len(b.ctl.got)
			b.ctl.mu.Unlock()
			if asked != 0 {
				t.Fatalf("root was asked to start %d units", asked)
			}
		})
	}
}

// Every refusal of a rootfs start, as the real backend returns it, is a
// refusal to verdictOf and classifyStep; root's 403 (ErrStagedImage) too.
func TestRootfsRefusalsAreNeverABuildFailure(t *testing.T) {
	t.Parallel()
	refusals := map[string]func(t *testing.T) error{
		"root's 403": func(t *testing.T) error {
			b, ctl := newRootfsBackend(t)
			ctl.startErr = fmt.Errorf("%w: digest", instancectl.ErrStagedImage)
			_, _, err := b.Start(context.Background(), rootfsRoute(b))
			return err
		},
		"C01 flat row": func(t *testing.T) error {
			b, _ := newRootfsBackend(t)
			rt := rootfsRoute(b)
			rt.DBPath, rt.Socket = provision.DefaultDBPath(b.DataDir, rt.Host), filepath.Join(b.RunDirOverride, rt.Host+".sock")
			_, _, err := b.Start(context.Background(), rt)
			return err
		},
		"probe failed": func(t *testing.T) error {
			b, _ := newRootfsBackend(t)
			b.RootfsOK = func(context.Context) error { return errors.New("root-image fail") }
			_, _, err := b.StartGenExe(context.Background(), rootfsRoute(b), 2, true, release.StagedIdentity{})
			return err
		},
		"placement refused": func(t *testing.T) error {
			b, _ := newRootfsBackend(t)
			b.RootfsPlacement = func(context.Context, registry.Route) error { return errors.New("this box is shared") }
			_, _, err := b.StartGen(context.Background(), rootfsRoute(b), 2, true)
			return err
		},
		"no rootfs channel": func(t *testing.T) error {
			b, _ := newRootfsBackend(t)
			b.Control = plainControl(b.Control)
			_, _, err := b.Start(context.Background(), rootfsRoute(b))
			return err
		},
		"C07 binary staged": func(t *testing.T) error {
			b, _ := newRootfsBackend(t)
			rt := rootfsRoute(b)
			stageRootfsImage(t, b, "v3", "binary")
			pointLive(t, b, rt.Host, release.VersionPath(b.OptDir, rootfsTestAcct, "v3", rootfsTestApp))
			_, _, err := b.Start(context.Background(), rt)
			return err
		},
		"binary launch path": func(t *testing.T) error {
			b, _ := newRootfsBackend(t)
			_, _, err := b.spawnUnitFrom(context.Background(), rootfsRoute(b), "", 0, nil, cgroup.Limit{})
			return err
		},
		"flat seam": func(t *testing.T) error {
			b, _ := newRootfsBackend(t)
			_, _, err := b.spawnInCgroupGated(rootfsRoute(b), cgroup.Limit{}, func() *exec.Cmd { return exec.Command("true") }, nil)
			return err
		},
	}
	for name, refuse := range refusals {
		err := refuse(t)
		if err == nil {
			t.Errorf("%s: no refusal", name)
			continue
		}
		if verdictOf(err) != gateNoOwnership || classifyStep(context.Background(), err) != stepStale {
			t.Errorf("%s: verdictOf %d, classifyStep %d, want a refusal: %v", name, verdictOf(err), classifyStep(context.Background(), err), err)
		}
	}
	for _, err := range []error{errNoRootfsControl, errRootfsBinaryLaunch, fmt.Errorf("x: %w", instancectl.ErrStagedImage)} {
		if verdictOf(err) != gateNoOwnership {
			t.Errorf("verdictOf(%v) = %d", err, verdictOf(err))
		}
	}
}

// Fix round 1, item 3: only the run role has generations.
func TestUnitNameForAGenerationIsTheRunRolesOnly(t *testing.T) {
	t.Parallel()
	rt := registry.Route{Host: rootfsTestHost, Runtime: registry.RuntimeRootfsV1}
	if got := unitNameFor(rt, instancectl.RoleRun, 3); got != instancectl.RootfsGenUnitName(rt.Host, 3) {
		t.Errorf("run gen 3 = %q", got)
	}
	for _, role := range []instancectl.Role{instancectl.RoleCmd, instancectl.RoleSeed, instancectl.RoleSidecar, instancectl.RoleWorker} {
		if got := unitNameFor(rt, role, 3); got != "" {
			t.Errorf("%s gen 3 = %q, want none", role, got)
		}
	}
	if got := unitNameFor(rt, instancectl.RoleCmd, 0); got != instancectl.RootfsUnitName(instancectl.RoleCmd, rt.Host) {
		t.Errorf("cmd = %q", got)
	}
}

// Fix round 1 (Astra P3): startRootfsRun's two refusals after the image
// check, a run whose generation kept no launch environment (errNoGenEnv)
// and a replica's run without its home's key (ErrReplicaKey), refuse
// before anything is laid out or asked of root: no launch file, no stream
// listener, no control request.
func TestRootfsRunRefusesWithoutEnvOrReplicaKey(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		replica bool
		env     map[string]string
		want    error
	}{
		{"no launch environment", false, nil, errNoGenEnv},
		{"a replica without its home's key", true, map[string]string{"SHOP_MODE": "live"}, ErrReplicaKey},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, ctl := newRootfsBackend(t)
			rt := rootfsRoute(b)
			rt.Replica = c.replica
			id := stagedRootfsIdentity(t, b, "v2")
			dir := filepath.Join(provision.InstanceDir(b.DataDir, rt.Host), CmdRunDirName, "r1")
			u, err := b.StartCmd(context.Background(), rt, CmdSpec{RunID: "r1", RunDir: dir, Args: []string{"true"},
				serving: stagedExeOf(id), genEnv: c.env})
			if !errors.Is(err, c.want) || u != nil {
				t.Fatalf("StartCmd = %v, %v; want %v and no unit", u, err, c.want)
			}
			if calls := ctl.callList(); len(calls) != 0 {
				t.Fatalf("root was asked: %v", calls)
			}
			if _, err := os.Stat(filepath.Join(provision.InstanceDir(b.DataDir, rt.Host), instancectl.LaunchFileName(instancectl.RoleCmd))); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("launch.cmd.json: %v, want none written", err)
			}
			for _, name := range []string{string(instancectl.RoleCmd), cmdErrSocket} {
				if _, err := os.Stat(b.logSocketNamed(rt.Host, name)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("the %s listener's socket: %v, want none", name, err)
				}
			}
		})
	}
}
