package activator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/carlosframework/platform/internal/instancectl"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

func TestStatelessBinaryArguments(t *testing.T) {
	b := &ExecBackend{ServedPools: eligibleSharedPools}
	rt := testRoute("shop.example.com")
	rt.DBPath = "/data/old.db"
	if got, want := b.statelessArgv(rt, "/opt/shop", "/run/shop.sock"), []string{"/opt/shop", "--socket", "/run/shop.sock"}; !slices.Equal(got, want) {
		t.Fatalf("argv = %q, want %q", got, want)
	}
}

func TestStatelessCurrentRechecksLaunchInputs(t *testing.T) {
	began := testRoute("shop.example.com")
	began.Account, began.App, began.Assigned = "bab", "shop", "assignment"
	began.CreatedAt = 1
	rec := provision.Record{Account: began.Account, App: began.App, Host: began.Host, CreatedAt: time.Unix(1, 0), FleetBox: "box-a", FleetBoxAt: began.Assigned}
	facts, err := RecordFactsOf(rec)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithReplicaReleaseObservation(context.Background(), facts, replicas.Build{Version: "v1", Digest: "canonical"}, true)
	for _, tc := range []struct {
		name string
		edit func(*registry.Route, *provision.Record)
	}{
		{"unchanged", func(*registry.Route, *provision.Record) {}},
		{"assignment", func(r *registry.Route, _ *provision.Record) { r.Assigned = "new" }},
		{"record moved", func(_ *registry.Route, r *provision.Record) { r.FleetBox = "box-b" }},
		{"lifetime", func(_ *registry.Route, r *provision.Record) { r.CreatedAt = r.CreatedAt.Add(time.Second) }},
		{"record channel", func(_ *registry.Route, r *provision.Record) { r.Channel = "edge" }},
		{"record environment", func(_ *registry.Route, r *provision.Record) { r.Environment = "preview" }},
		{"record runtime", func(_ *registry.Route, r *provision.Record) { r.Runtime = registry.RuntimeRootfsV1 }},
		{"channel", func(r *registry.Route, _ *provision.Record) { r.Channel = "edge" }},
		{"environment", func(r *registry.Route, _ *provision.Record) { r.Environment = "preview" }},
		{"socket", func(r *registry.Route, _ *provision.Record) { r.Socket += ".new" }},
		{"database path", func(r *registry.Route, _ *provision.Record) { r.DBPath += ".new" }},
		{"route recreated", func(r *registry.Route, _ *provision.Record) { r.CreatedAt++ }},
		{"mode projection", func(r *registry.Route, _ *provision.Record) { r.Stateless = !r.Stateless }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now, current := began, rec
			tc.edit(&now, &current)
			a := &Service{Routes: startupRoutes{now.Host: now}, Fleet: FleetWake{Mode: FleetWakeCheck, Label: "box-a", Record: func(context.Context, registry.Route) (*provision.Record, error) { return &current, nil }}}
			observed, err := a.statelessObservation(ctx, began, release.StagedIdentity{Version: "v1"}, "canonical")
			if err == nil {
				err = a.statelessFinalRecord(observed, began)
			}
			if (err == nil) != (tc.name == "unchanged") {
				t.Fatalf("current check = %v", err)
			}
		})
	}
	a := &Service{Routes: startupRoutes{began.Host: began}}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := a.statelessCurrent(canceled, began); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled check = %v", err)
	}
}

func TestStatelessCurrentRequiresFreshEvidence(t *testing.T) {
	rt := testRoute("shop.example.com")
	rt.Account, rt.App = "bab", "shop"
	facts, err := RecordFactsOf(provision.Record{Account: rt.Account, App: rt.App, Host: rt.Host, CreatedAt: time.Unix(1, 0)})
	if err != nil {
		t.Fatal(err)
	}
	a := &Service{Routes: startupRoutes{rt.Host: rt}}
	reads := 0
	a.cfg.Record = func(context.Context, registry.Route) (RecordFacts, error) { reads++; return facts, nil }
	a.cfg.ReplicaRecord = func(context.Context, registry.Route) (RecordFacts, error) { return facts, nil }
	id := release.StagedIdentity{Version: "v1"}
	ctx, err := a.statelessObservation(context.Background(), rt, id, "canonical")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if err := a.statelessCurrent(ctx, rt); err != nil {
			t.Fatal(err)
		}
	}
	if reads != 0 {
		t.Fatalf("read before final exec: %d", reads)
	}
	ctx = a.withStatelessFinalCheck(ctx, rt)
	for i := 0; i < 5; i++ {
		if err := runExecGate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if reads != 1 {
		t.Fatalf("record reads=%d, want 1", reads)
	}
	if err := a.statelessCurrent(context.Background(), rt); err == nil {
		t.Fatal("missing observation accepted")
	}
	if reads != 1 {
		t.Fatal("missing observation performed a record read")
	}
	a.cfg.Record = func(context.Context, registry.Route) (RecordFacts, error) {
		return RecordFacts{}, errors.New("unreadable")
	}
	if err := a.statelessFinalRecord(ctx, rt); err == nil {
		t.Fatal("new attempt accepted unreadable record")
	}
	a.cfg.Record = nil
	if err := a.statelessFinalRecord(ctx, rt); err == nil {
		t.Fatal("absent record source accepted")
	}
	a.Routes = nil
	if err := a.statelessCurrent(ctx, rt); err == nil {
		t.Fatal("absent registry accepted")
	}
}

type statelessWakeBackend struct {
	*wakeRelBackend
	workers *fakeWorkerBackend
}

func (b *statelessWakeBackend) LaunchRootfsWorker(ctx context.Context, rt registry.Route, name string, g Gen, p Proc) (Proc, error) {
	return b.workers.LaunchRootfsWorker(ctx, rt, name, g, p)
}
func (b *statelessWakeBackend) RootfsWorkerGone(ctx context.Context, rt registry.Route, name string) error {
	return b.workers.RootfsWorkerGone(ctx, rt, name)
}

func wireStatelessRig(r *wakeRelRig) *replicaReleaseStore {
	store := &replicaReleaseStore{held: newOwnedLease(time.Now().Add(time.Hour), false)}
	r.a.Coordinator = store
	r.a.ObserveReplicaRelease = ObservedReplicaRelease
	r.a.ReplicaDeployID = func(_ replicas.Identity, target replicas.Build, _ *replicas.Deploy) (string, error) {
		return "deploy-" + target.Version, nil
	}
	r.a.StorageDeclaration = func(context.Context, registry.Route, release.StagedIdentity) (bool, string, error) {
		return true, "canonical", nil
	}
	r.a.cfg.ReplicaRecord = func(context.Context, registry.Route) (RecordFacts, error) {
		facts, err := RecordFactsOf(provision.Record{Account: r.rt.Account, App: r.rt.App, Host: r.rt.Host, CreatedAt: time.Unix(1, 0)})
		facts.ReplicaDeploy = store.snapshot()
		return facts, err
	}
	r.a.cfg.Record = func(ctx context.Context, rt registry.Route) (RecordFacts, error) {
		return r.a.cfg.ReplicaRecord(ctx, rt)
	}
	return store
}

func TestStatelessWakeHasNoDatabaseWork(t *testing.T) {
	r := newWakeRelRig(t)
	wireStatelessRig(r)
	workers := &fakeWorkerBackend{killBackend: &killBackend{fakeBackend: r.b.fakeBackend}}
	r.a.backend = &statelessWakeBackend{r.b, workers}
	r.b.procs["v2"] = map[string]release.Process{
		release.ProcessWeb: {Command: []string{"serve"}},
		"mail":             {Command: []string{"mail"}},
		"jobs":             {Command: []string{"jobs"}},
	}
	r.b.restoreFresh = true
	r.rt.Seed = `["seed"]`
	r.routes.set(r.rt)
	if err := waitErr(t, r.wake(r.a)); err != nil {
		t.Fatal(err)
	}
	r.a.rootfsTick()
	waitFor(t, "declared workers", func() bool { return workers.alive() == 2 })
	acquireCalls, restoreCalls, _ := r.b.counts()
	seedCalls := r.b.seedCount()
	r.b.mu.Lock()
	replicateCalls := len(r.b.syncIntervals)
	r.b.mu.Unlock()
	for _, ev := range r.b.events() {
		if ev == "replicate" {
			replicateCalls++
		}
	}
	// TestStatelessWakeHasNoDatabaseWork
	if acquireCalls != 0 || restoreCalls != 0 || seedCalls != 0 || replicateCalls != 0 {
		t.Fatal("stateless wake used database machinery")
	}
	r.a.mu.Lock()
	e := r.a.entries[r.rt.Host]
	valid := e != nil && e.gen.Stateless && e.rep == nil && e.proc != nil
	r.a.mu.Unlock()
	if !valid {
		t.Fatal("stateless generation missing or owns a serving replica")
	}
	entries, err := os.ReadDir(filepath.Dir(r.rt.DBPath))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() != filepath.Base(r.rt.Socket) {
			t.Fatalf("database/marker write: %s", entry.Name())
		}
	}
}

func TestStatelessEveryEnvironment(t *testing.T) {
	b := &ExecBackend{ServedPools: eligibleSharedPools, Region: "region"}
	rt := testRoute("shop.example.com")
	rt.Stateless = true
	env := map[string]string{"CARLOS_DB": "user-override", "KEEP": "yes"}
	for name, got := range map[string]map[string]string{
		"web":        storageVars(rt, rootfsVars(b.agentOwnedVars(rt, "control", env, true), "socket", "old-db")),
		"release":    b.rootfsReleaseVars(rt, env, "old-db"),
		"worker":     b.rootfsWorkerVars(rt, Gen{Stateless: true}, "old-db", env, false),
		"run":        b.rootfsCmdVars(rt, env, "old-db", "run", "dir"),
		"tty":        b.rootfsTTYVars(rt, env, "old-db", "session", "xterm"),
		"binary":     b.agentOwnedVars(rt, "control", env, true),
		"binary run": b.cmdVars(rt, env, "old-db", "run", "dir"),
		"binary tty": b.ttyVars(rt, env, "old-db", "session", "xterm"),
	} {
		if _, ok := got["CARLOS_DB"]; ok {
			t.Errorf("%s retained CARLOS_DB", name)
		}
		if got["KEEP"] != "yes" {
			t.Errorf("%s lost user env", name)
		}
	}
}

func TestStatelessBinaryArgumentsAtExec(t *testing.T) {
	t.Run("flat", func(t *testing.T) {
		b := testExecBackend(t)
		b.FlatLayoutChosen = func() bool { return true }
		b.RunDirOverride = t.TempDir()
		host := "shop.example.com"
		stageLive(t, b, host, "v1")
		marker := filepath.Join(t.TempDir(), "argv")
		exe := filepath.Join(b.OptDir, "versions", "v2", "app")
		if err := os.MkdirAll(filepath.Dir(exe), 0755); err != nil {
			t.Fatal(err)
		}
		if err := writeExecutable(exe, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > '"+marker+"'\nexec sleep 30\n"), 0755); err != nil {
			t.Fatal(err)
		}
		rt := registry.Route{Host: host, Kind: "instance", DBPath: filepath.Join(b.DataDir, host+".db"), Socket: filepath.Join(b.RunDirOverride, host+".sock")}
		g, p, err := b.StartStaged(context.Background(), rt, Gen{N: 5, Build: "v2", StagedPath: exe, Stateless: true})
		if err != nil {
			t.Fatal(err)
		}
		defer p.Stop(context.Background())
		argv := waitForFileContent(t, marker, 2*time.Second)
		if strings.Contains(argv, "--db") || !strings.Contains(argv, "--socket") || !strings.Contains(argv, g.Socket) {
			t.Fatalf("argv=%q", argv)
		}
	})
	t.Run("nested", func(t *testing.T) {
		ctl := &fakeControl{inv: "inv1"}
		unit := &fakeUnit{}
		unit.set("active", "inv1", true, true)
		ctl.stopHook = func(string, instancectl.Role) { unit.set("inactive", "inv1", false, false) }
		b, rt := nestedBackend(t, ctl, unit)
		b.GenContainment = true
		b.Control = newGoldenControl(ctl)
		_, p, err := b.StartStaged(context.Background(), rt, Gen{N: 7, Build: "v2", StagedPath: "/opt/carlos/versions/v2/shop", Digest: strings.Repeat("c", 64), Stateless: true})
		if err != nil {
			t.Fatal(err)
		}
		defer p.Stop(context.Background())
		launch := readLaunchNamed(t, b, rt, instancectl.GenLaunchFileName(7))
		if len(launch.Argv) != 3 || launch.Argv[1] != "--socket" {
			t.Fatalf("argv=%q", launch.Argv)
		}
		for _, v := range launch.Env {
			if strings.HasPrefix(v, "CARLOS_DB=") {
				t.Fatal("binary has database environment")
			}
		}
	})
}

func TestStatelessFallbackUsesOwnManifest(t *testing.T) {
	for _, targetStateless := range []bool{false, true} {
		t.Run(fmt.Sprint(targetStateless), func(t *testing.T) {
			r := newWakeRelRig(t)
			wireStatelessRig(r)
			r.rt.Stateless = !targetStateless
			r.routes.set(r.rt)
			r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}}
			r.a.StorageDeclaration = func(_ context.Context, _ registry.Route, id release.StagedIdentity) (bool, string, error) {
				return (id.Version == "v2") == targetStateless, "canonical-" + id.Version, nil
			}
			r.a.genHealth = func(_ context.Context, g Gen) error {
				if g.Build == "v2" {
					return errors.New("unhealthy target")
				}
				return nil
			}
			if err := waitErr(t, r.wake(r.a)); err != nil {
				t.Fatal(err)
			}
			r.a.mu.Lock()
			g := r.a.entries[r.rt.Host].gen
			rep := r.a.entries[r.rt.Host].rep
			r.a.mu.Unlock()
			if g.Build != "v1" || g.Stateless == targetStateless || (rep == nil) != g.Stateless {
				t.Fatalf("fallback=%+v rep=%T", g, rep)
			}
			if n, restore, _ := r.b.counts(); n != 1 || restore != 1 {
				t.Fatalf("acquire=%d restore=%d", n, restore)
			}
		})
	}
}

func TestStatelessMovedBeforeSpawn(t *testing.T) {
	r := newWakeRelRig(t)
	wireStatelessRig(r)
	r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}}
	r.a.BeforeExec = func(context.Context, string, string) error {
		rt := r.routes.get(r.rt.Host)
		rt.Assigned = "moved"
		r.routes.set(rt)
		return nil
	}
	if err := waitErr(t, r.wake(r.a)); err == nil {
		t.Fatal("moved route served")
	}
	if starts := r.b.started(); len(starts) != 0 {
		t.Fatalf("started on old box: %+v", starts)
	}
}

func TestStatelessModeTransitionPreservesDatabase(t *testing.T) {
	for _, oldMode := range []bool{false, true} {
		t.Run(fmt.Sprint(oldMode), func(t *testing.T) {
			r := newWakeRelRig(t)
			wireStatelessRig(r)
			r.rt.Stateless = oldMode
			r.routes.set(r.rt)
			r.a.StorageDeclaration = func(_ context.Context, _ registry.Route, id release.StagedIdentity) (bool, string, error) {
				return (id.Version == "v1") == oldMode, "canonical-" + id.Version, nil
			}
			r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}}
			r.setPlan(WakePlan{Boot: r.good, Mode: ModeOverlap})
			files := map[string][]byte{}
			for _, suffix := range []string{"", "-wal", "-shm", ".assigned", ".first-boot", ".replica"} {
				path := r.rt.DBPath + suffix
				body := []byte("preserved " + suffix)
				if err := os.WriteFile(path, body, 0600); err != nil {
					t.Fatal(err)
				}
				files[path] = body
			}
			if err := waitErr(t, r.wake(r.a)); err != nil {
				t.Fatal(err)
			}
			r.a.mu.Lock()
			old := r.a.entries[r.rt.Host].proc.(*fakeProc)
			r.a.mu.Unlock()
			blocked := make(chan struct{})
			old.setStopGate(blocked)
			defer func() {
				select {
				case <-blocked:
				default:
					close(blocked)
				}
			}()
			result := make(chan SwapResult, 1)
			go func() {
				result <- r.a.Swap(context.Background(), Attempt{Host: r.rt.Host, Build: r.next.Version, StagedPath: r.next.StagedPath, Digest: r.next.Digest, Mode: ModeOverlap, SchedRev: 1}, func(string) uint64 { return 1 })
			}()
			waitFor(t, "old generation stop", func() bool { return old.stopEntered() > 0 || len(r.b.started()) > 1 })
			if len(r.b.started()) != 1 {
				t.Fatal("new storage mode started before old mode stopped")
			}
			close(blocked)
			select {
			case got := <-result:
				if got.Outcome != SwapDone {
					t.Fatalf("swap: %+v", got)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("transition did not finish")
			}
			r.a.mu.Lock()
			g := r.a.entries[r.rt.Host].gen
			r.a.mu.Unlock()
			if g.Stateless == oldMode || g.Build != "v2" {
				t.Fatalf("new mode=%+v", g)
			}
			for path, want := range files {
				got, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("database/marker changed: %s %v", path, err)
				}
			}
		})
	}
}

func TestStatelessModeSourceVerification(t *testing.T) {
	for _, bad := range []string{"projection-only", "unreadable", "corrupt-artifact", "canonical-stateful", "canonical-stateless"} {
		t.Run(bad, func(t *testing.T) {
			r := newWakeRelRig(t)
			wireStatelessRig(r)
			r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}}
			store := release.NewDirStore(t.TempDir())
			data, err := os.ReadFile(r.next.StagedPath)
			if err != nil {
				t.Fatal(err)
			}
			platform := runtime.GOOS + "-" + runtime.GOARCH
			if bad != "projection-only" && bad != "unreadable" {
				m := release.Manifest{App: r.rt.App, Version: r.next.Version, Kind: "binary", Stateless: bad != "canonical-stateful", Artifacts: map[string]release.Artifact{platform: {File: "shop"}}}
				if err := release.Ship(context.Background(), store, r.rt.Account, m, map[string][]byte{platform: data}); err != nil {
					t.Fatal(err)
				}
			}
			if bad == "corrupt-artifact" {
				if err := os.WriteFile(r.next.StagedPath, []byte("changed"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			r.rt.Stateless = bad != "canonical-stateless"
			r.routes.set(r.rt)
			r.a.StorageDeclaration = func(ctx context.Context, rt registry.Route, id release.StagedIdentity) (bool, string, error) {
				return release.CanonicalStatelessDigest(ctx, store, rt.Account, rt.App, id)
			}
			err = waitErr(t, r.wake(r.a))
			valid := strings.HasPrefix(bad, "canonical-")
			if !valid {
				if !errors.Is(err, errStorageDeclaration) {
					t.Fatalf("want storage refusal, got %v", err)
				}
				if n, _, _ := r.b.counts(); n != 0 || len(r.b.started()) != 0 {
					t.Fatal("unverified mode reached database/start")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			r.a.mu.Lock()
			g := r.a.entries[r.rt.Host].gen
			r.a.mu.Unlock()
			if g.Stateless != (bad == "canonical-stateless") {
				t.Fatalf("projection overrode canonical declaration: %+v", g)
			}
		})
	}
}

func TestStatelessReleaseBeforeServeAndRestart(t *testing.T) {
	r := newWakeRelRig(t)
	store := wireStatelessRig(r)
	cold := r.wake(r.a)
	unit := r.nextUnit(t)
	if len(r.b.started()) != 0 {
		t.Fatal("web started before release")
	}
	if d := store.snapshot(); d == nil || d.Phase != "releasing" {
		t.Fatalf("release evidence=%+v", d)
	}
	unit.done("exited", "0", "success")
	if err := waitErr(t, cold); err != nil {
		t.Fatal(err)
	}
	id := store.snapshot().ID
	if len(r.b.releaseStarts()) != 1 || store.snapshot().Phase != "released" {
		t.Fatal("release did not run once")
	}
	r.a.Shutdown(context.Background())
	restarted := r.service(t)
	restarted.StorageDeclaration = r.a.StorageDeclaration
	restarted.cfg.Record = r.a.cfg.Record
	restarted.cfg.ReplicaRecord = r.a.cfg.ReplicaRecord
	restarted.ReplicaDeployID = r.a.ReplicaDeployID
	restarted.ObserveReplicaRelease = ObservedReplicaRelease
	restarted.Coordinator = store
	before := store.acquires
	if err := waitErr(t, r.wake(restarted)); err != nil {
		t.Fatal(err)
	}
	if store.snapshot().ID != id || len(r.b.releaseStarts()) != 1 || store.acquires != before {
		t.Fatal("restart changed ID, reran release, or acquired coordination for released evidence")
	}
}

func TestStatelessFailedReleaseKeepsOldBuild(t *testing.T) {
	for _, terminal := range []string{"failed", "unknown"} {
		t.Run(terminal, func(t *testing.T) {
			r := newWakeRelRig(t)
			store := wireStatelessRig(r)
			r.setPlan(WakePlan{Boot: r.good, Mode: ModeOverlap})
			if err := waitErr(t, r.wake(r.a)); err != nil {
				t.Fatal(err)
			}
			result := make(chan SwapResult, 1)
			attempt := Attempt{Host: r.rt.Host, Build: r.next.Version, StagedPath: r.next.StagedPath, Digest: r.next.Digest, Mode: ModeOverlap, SchedRev: 1}
			go func() { result <- r.a.Swap(context.Background(), attempt, func(string) uint64 { return 1 }) }()
			unit := r.nextUnit(t)
			before := store.acquires
			if err := waitErr(t, r.wake(r.a)); err != nil {
				t.Fatal(err)
			}
			if store.acquires != before {
				t.Fatal("serving request waited on coordination")
			}
			unit.done("exited", "7", "exit-code")
			select {
			case got := <-result:
				if got.Outcome == SwapDone {
					t.Fatalf("failed release served: %+v", got)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("release did not finish")
			}
			store.mu.Lock()
			store.d.Phase = terminal
			store.mu.Unlock()
			got := r.a.Swap(context.Background(), attempt, func(string) uint64 { return 1 })
			current, ok := r.a.Current(r.rt.Host)
			if got.Outcome == SwapDone || !ok || current.Build != "v1" || len(r.b.releaseStarts()) != 1 {
				t.Fatalf("terminal release replaced old build: %+v current=%+v", got, current)
			}
		})
	}
}

func TestStatelessReleaseBeforeSwap(t *testing.T) {
	for _, oldStateless := range []bool{false, true} {
		t.Run(fmt.Sprint(oldStateless), func(t *testing.T) {
			r := newWakeRelRig(t)
			store := wireStatelessRig(r)
			r.a.StorageDeclaration = func(_ context.Context, _ registry.Route, id release.StagedIdentity) (bool, string, error) {
				return id.Version == "v2" || oldStateless, "canonical-" + id.Version, nil
			}
			r.setPlan(WakePlan{Boot: r.good, Mode: ModeOverlap})
			if err := waitErr(t, r.wake(r.a)); err != nil {
				t.Fatal(err)
			}
			result := make(chan SwapResult, 1)
			go func() {
				result <- r.a.Swap(context.Background(), Attempt{Host: r.rt.Host, Build: r.next.Version, StagedPath: r.next.StagedPath, Digest: r.next.Digest, Mode: ModeOverlap, SchedRev: 1}, func(string) uint64 { return 1 })
			}()
			unit := r.nextUnit(t)
			if current, ok := r.a.Current(r.rt.Host); !ok || current.Build != "v1" {
				t.Fatalf("old build stopped before release: %+v", current)
			}
			if err := waitErr(t, r.wake(r.a)); err != nil {
				t.Fatal(err)
			}
			unit.done("exited", "0", "success")
			select {
			case got := <-result:
				if got.Outcome != SwapDone || !got.Gen.Stateless {
					t.Fatalf("swap=%+v", got)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("swap did not finish")
			}
			if len(r.b.releaseStarts()) != 1 || store.snapshot().Phase != "released" {
				t.Fatal("release reran or did not publish success")
			}
		})
	}
}

func TestStatelessMovedWhileReleaseWaits(t *testing.T) {
	r := newWakeRelRig(t)
	wireStatelessRig(r)
	pending := r.wake(r.a)
	unit := r.nextUnit(t)
	moved := r.routes.get(r.rt.Host)
	moved.Assigned = "moved"
	r.routes.set(moved)
	unit.done("exited", "0", "success")
	if err := waitErr(t, pending); err == nil {
		t.Fatal("moved build served")
	}
	if len(r.b.started()) != 0 {
		t.Fatal("web started on the old box")
	}
}

func TestStatelessUnprovenWakeRetainsLocalObligation(t *testing.T) {
	r := newWakeRelRig(t)
	wireStatelessRig(r)
	r.setPlan(WakePlan{Boot: r.next, Mode: ModeHold})
	r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}}
	r.a.genHealth = func(context.Context, Gen) error { return errors.New("failed health") }
	r.b.gmu.Lock()
	r.b.killErr = ErrStillRunning
	r.b.gmu.Unlock()
	if err := waitErr(t, r.wake(r.a)); err == nil {
		t.Fatal("unhealthy process served")
	}
	r.a.mu.Lock()
	obligation := r.a.unprovenWakes[r.rt.Host]
	r.a.mu.Unlock()
	if obligation == nil || !obligation.gen.Stateless || obligation.lease != nil || obligation.rep != nil {
		t.Fatalf("obligation=%+v", obligation)
	}
	if err := waitErr(t, r.wake(r.a)); !errors.Is(err, errWakeUnproven) {
		t.Fatalf("unproven wake replaced: %v", err)
	}
	r.b.gmu.Lock()
	r.b.killErr = nil
	r.b.gmu.Unlock()
	r.a.reapUnprovenWake(r.rt.Host, obligation)
	r.a.mu.Lock()
	pending := r.a.unprovenWakes[r.rt.Host] != nil
	r.a.mu.Unlock()
	if pending {
		t.Fatal("proof did not discharge obligation")
	}
}

func TestStatelessWakeUsesSelectionCarrier(t *testing.T) {
	r := newWakeRelRig(t)
	wireStatelessRig(r)
	r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}}
	r.plan.Declarations = []release.RuntimeSelection{{Identity: r.next, Stateless: true, ManifestDigest: "canonical"}}
	r.a.StorageDeclaration = func(context.Context, registry.Route, release.StagedIdentity) (bool, string, error) {
		t.Error("wake fetched a manifest already verified by its planner")
		return false, "", errStorageDeclaration
	}
	if err := waitErr(t, r.wake(r.a)); err != nil {
		t.Fatal(err)
	}
}

func TestStatelessSwapMissingRowKeepsRefusalOrder(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		oldMode, targetMode, disabled bool
		want                          error
	}{
		{"stateful", false, false, false, errReleaseRowChanged},
		{"stateful disabled", false, false, true, errReleaseTurnedOff},
		{"stateless", true, true, false, ErrFenced},
		{"to stateless", false, true, false, ErrFenced},
		{"from stateless", true, false, false, ErrFenced},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRelSwapFixture(t, true)
			f.committedRow(t)
			if err := f.reg.Delete(f.host); err != nil {
				t.Fatal(err)
			}
			f.a.mu.Lock()
			f.a.entries[f.host].gen.Stateless = tc.oldMode
			f.a.mu.Unlock()
			f.a.StorageDeclaration = func(context.Context, registry.Route, release.StagedIdentity) (bool, string, error) {
				return tc.targetMode, "canonical", nil
			}
			f.a.SetDisabledFor(func(registry.Route) bool { return tc.disabled })
			res := f.swapNoRelease(t, f.attempt(ModeOverlap))
			if res.Outcome != SwapAbandoned || res.Executed || !strings.Contains(res.Reason, tc.want.Error()) {
				t.Fatalf("Swap = %+v; want refusal %v before any execution", res, tc.want)
			}
			if n := f.rb.readCount(); n != 0 {
				t.Fatalf("read processes %d times after the row disappeared", n)
			}
			f.nothingAdmitted(t, tc.name)
		})
	}
}

func TestStatelessGoodRecoveryRechecksEvidence(t *testing.T) {
	for _, change := range []string{"unchanged", "good-version", "good-digest", "route-lifetime", "record-lifetime", "assignment"} {
		t.Run(change, func(t *testing.T) {
			r := newWakeRelRig(t)
			store := wireStatelessRig(r)
			r.rt.Version = r.next.Version
			r.rt.Stateless = true
			r.routes.set(r.rt)
			ctx, err := r.a.prepareStateless(context.Background(), r.rt, r.good, "canonical")
			if err != nil {
				t.Fatal(err)
			}
			if store.snapshot() != nil || store.acquires != 0 {
				t.Fatal("recovery started a deploy")
			}
			now := r.rt
			switch change {
			case "good-version":
				now.GoodVersion = "other"
			case "good-digest":
				now.GoodDigest = "other"
			case "route-lifetime":
				now.Incarnation++
			case "assignment":
				now.Assigned = "moved"
			case "record-lifetime":
				r.a.cfg.Record = func(context.Context, registry.Route) (RecordFacts, error) {
					return RecordFactsOf(provision.Record{Account: r.rt.Account, App: r.rt.App, Host: r.rt.Host, CreatedAt: time.Unix(2, 0)})
				}
			}
			r.routes.set(now)
			err = r.a.statelessFinalRecord(ctx, r.rt)
			if (err == nil) != (change == "unchanged") {
				t.Fatalf("final check: %v", err)
			}
		})
	}
}

func TestStatelessFailedReleaseBeforeHoldKeepsRecovery(t *testing.T) {
	r := newWakeRelRig(t)
	store := wireStatelessRig(r)
	r.setPlan(WakePlan{Boot: r.good, Mode: ModeOverlap})
	if err := waitErr(t, r.wake(r.a)); err != nil {
		t.Fatal(err)
	}
	result := make(chan SwapResult, 1)
	at := Attempt{Host: r.rt.Host, Build: r.next.Version, StagedPath: r.next.StagedPath, Digest: r.next.Digest, Mode: ModeHold, SchedRev: 1}
	go func() { result <- r.a.Swap(context.Background(), at, func(string) uint64 { return 1 }) }()
	r.nextUnit(t).done("exited", "3", "exit-code")
	select {
	case res := <-result:
		if res.Outcome != SwapFailed || res.Mode != ModeOverlap || !res.Executed {
			t.Fatalf("failed release: %+v", res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("release did not settle")
	}
	if d := store.snapshot(); d == nil || d.Phase != "failed" {
		t.Fatalf("deploy: %+v", d)
	}
	res := r.a.Swap(context.Background(), at, func(string) uint64 { return 1 })
	if res.Outcome != SwapFailed || res.Mode != ModeOverlap || res.Executed {
		t.Fatalf("observed failure: %+v", res)
	}
	if g, ok := r.a.Current(r.rt.Host); !ok || g.Build != r.good.Version {
		t.Fatalf("incumbent: %+v %v", g, ok)
	}
}

func TestStatelessObservedUnknownReleaseIsHeld(t *testing.T) {
	r := newWakeRelRig(t)
	store := wireStatelessRig(r)
	r.setPlan(WakePlan{Boot: r.good, Mode: ModeOverlap})
	if err := waitErr(t, r.wake(r.a)); err != nil {
		t.Fatal(err)
	}
	facts, err := r.a.cfg.ReplicaRecord(context.Background(), r.rt)
	if err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	store.d = &replicas.Deploy{ID: "deploy-" + r.next.Version, Incarnation: facts.Identity.Incarnation, Target: replicas.Build{Version: r.next.Version, Digest: "canonical"}, Phase: "unknown"}
	store.mu.Unlock()
	at := Attempt{Host: r.rt.Host, Build: r.next.Version, StagedPath: r.next.StagedPath, Digest: r.next.Digest, Mode: ModeHold, SchedRev: 1}
	res := r.a.Swap(context.Background(), at, func(string) uint64 { return 1 })
	if res.Outcome != SwapFailed || res.Mode != ModeOverlap || res.Executed || res.Reason != "release: "+ErrReplicaReleaseUnknown.Error() {
		t.Fatalf("observed unknown: %+v", res)
	}
	if len(r.b.releaseStarts()) != 0 || store.snapshot().Phase != "unknown" {
		t.Fatal("unknown deploy reran or changed")
	}
	if g, ok := r.a.Current(r.rt.Host); !ok || g.Build != r.good.Version {
		t.Fatalf("incumbent: %+v %v", g, ok)
	}
}

// TestLabelledStatelessRowStartsOnTheNewBox (R3, #1008 option B; a pin):
// a stateless row the console relabelled onto this box (Assigned set,
// Moved true) starts its stateless generation with no database work. The
// moved-row start rule (an empty start refused) guards a database the box
// never had; a stateless generation has none to guard.
func TestLabelledStatelessRowStartsOnTheNewBox(t *testing.T) {
	r := newWakeRelRig(t)
	store := wireStatelessRig(r)
	r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}}
	r.rt.Region, r.rt.Assigned, r.rt.Moved = "fleet/pi", "2026-11-14T08:00:00.000000000Z", true
	r.routes.set(r.rt)
	// The record as the console's relabel left it: on this box, moved.
	r.a.Fleet = FleetWake{Mode: FleetWakeCheck, Fleet: "pi", Label: "pi-2", Record: func(_ context.Context, rt registry.Route) (*provision.Record, error) {
		return &provision.Record{Schema: 1, Host: rt.Host, Account: rt.Account, App: rt.App, Region: rt.Region,
			Channel: rt.Channel, Environment: rt.Environment, Runtime: rt.Runtime, CreatedAt: time.Unix(1, 0),
			FleetBox: "pi-2", FleetBoxAt: rt.Assigned, FleetBoxMoved: true, ReplicaDeploy: store.snapshot()}, nil
	}}
	if err := waitErr(t, r.wake(r.a)); err != nil {
		t.Fatalf("a moved stateless row did not start: %v", err)
	}
	acquires, restores, _ := r.b.counts()
	if acquires != 0 || restores != 0 || r.b.seedCount() != 0 {
		t.Fatalf("a moved stateless start did database work: acquire=%d restore=%d seed=%d", acquires, restores, r.b.seedCount())
	}
	if len(r.b.started()) == 0 {
		t.Fatal("a moved stateless row served without a start")
	}
	r.a.mu.Lock()
	e := r.a.entries[r.rt.Host]
	ok := e != nil && e.gen.Stateless && e.rep == nil && e.proc != nil
	r.a.mu.Unlock()
	if !ok {
		t.Fatal("the moved row's generation is not stateless, or owns a serving replica")
	}
}
