package host

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rollout"
	"github.com/carlosframework/platform/internal/status"
)

type failedReleaseGates struct{ *activator.ExecBackend }
type failedReleaseBackend struct {
	*plannedBackend
	failedReleaseGates
	relMu    sync.Mutex
	releases []string
	unknown  bool
}

func (b *failedReleaseBackend) Processes(rt registry.Route, id release.StagedIdentity) (map[string]release.Process, error) {
	return map[string]release.Process{release.ProcessWeb: {Command: []string{"web"}}, release.ProcessRelease: {Command: []string{"release"}}}, nil
}
func (b *failedReleaseBackend) ReleaseEnv(context.Context, registry.Route) (map[string]string, error) {
	return nil, nil
}
func (b *failedReleaseBackend) StartRelease(ctx context.Context, _ registry.Route, id release.StagedIdentity, _ map[string]string, _ io.Writer) (activator.CmdUnit, error) {
	if err := activator.RunExecGate(ctx); err != nil {
		return nil, err
	}
	b.relMu.Lock()
	b.releases = append(b.releases, id.Version)
	b.relMu.Unlock()
	exit := "0"
	if id.Version == "B" {
		exit = "3"
	}
	return failedReleaseUnit{exit: exit, unknown: b.unknown && id.Version == "B"}, nil
}
func (b *failedReleaseBackend) releaseBuilds() []string {
	b.relMu.Lock()
	defer b.relMu.Unlock()
	return slices.Clone(b.releases)
}

type failedReleaseUnit struct {
	exit    string
	unknown bool
}

func (failedReleaseUnit) Invocation() string { return "release-invocation" }
func (u failedReleaseUnit) Poll(context.Context) (instancectl.CmdStatus, error) {
	if u.unknown {
		return instancectl.CmdStatus{State: instancectl.CmdGone}, nil
	}
	result := "success"
	if u.exit != "0" {
		result = "exit-code"
	}
	return instancectl.CmdStatus{State: instancectl.CmdDone, InvocationID: u.Invocation(), Code: "exited", Status: u.exit, Result: result}, nil
}
func (failedReleaseUnit) StopAndSettle(context.Context) error { return nil }
func (failedReleaseUnit) Terminal() activator.Terminal        { return nil }
func (b *failedReleaseBackend) StartGenExe(ctx context.Context, rt registry.Route, n uint64, _ bool, id release.StagedIdentity) (activator.Proc, activator.Gen, error) {
	g, p, err := b.StartStaged(ctx, rt, activator.Gen{N: n, Build: id.Version, StagedPath: id.StagedPath, Digest: id.Digest})
	return p, g, err
}

type failedReleaseEvents struct {
	mu     sync.Mutex
	starts int
	t      *testing.T
}

func (*failedReleaseEvents) App(string, string, string, string) {}
func (e *failedReleaseEvents) Event(_, _, _, _, msg string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.t.Log(msg)
	if strings.Contains(msg, "starting build B (") {
		e.starts++
	}
}
func (e *failedReleaseEvents) count() int { e.mu.Lock(); defer e.mu.Unlock(); return e.starts }

func TestStatelessFailedReleaseHeldProductionWiring(t *testing.T) {
	statelessReleaseHeldProductionWiring(t, false)
}

func TestStatelessUnknownReleaseHeldProductionWiring(t *testing.T) {
	statelessReleaseHeldProductionWiring(t, true)
}

func statelessReleaseHeldProductionWiring(t *testing.T, unknown bool) {
	prev := activator.GenerationsEnabled()
	activator.SetGenerations(true)
	t.Cleanup(func() { activator.SetGenerations(prev) })
	resetRollout(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	dir := t.TempDir()
	opt := filepath.Join(dir, "opt")
	t.Setenv("CARLOS_OPT_DIR", opt)
	reg, err := registry.Open(filepath.Join(dir, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	store := release.NewDirStore(filepath.Join(dir, "store"))
	hibernate := false
	rec := provision.Record{Hibernate: &hibernate, Schema: 1, Account: "bab", App: "shop", Host: "shop.example.com", Channel: "edge", Runtime: registry.RuntimeRootfsV1, CreatedAt: time.Now().UTC()}
	if err := provision.CreateRecord(ctx, store, rec); err != nil {
		t.Fatal(err)
	}
	open := func(context.Context) (release.Store, error) { return store, nil }
	facts := haRecordFacts(open, nil)
	cfg := activator.Config{Bucket: "test", Idle: time.Hour, Record: facts, ReplicaRecord: func(ctx context.Context, rt registry.Route) (activator.RecordFacts, error) { return facts(ctx, rt) }}
	eb := &activator.ExecBackend{ServedPools: testSharedPoolEvidence, Cfg: cfg, DataDir: dir, OptDir: opt, RunDirOverride: filepath.Join(dir, "run"), Control: &rootfsWireControl{}, NestedOK: func() error { return nil }, RootfsOK: func(context.Context) error { return nil }, RootfsPlacement: func(context.Context, registry.Route) error { return nil }}
	be := &failedReleaseBackend{plannedBackend: &plannedBackend{socket: healthySocket(t)}, failedReleaseGates: failedReleaseGates{eb}, unknown: unknown}
	rt := registry.Route{Host: rec.Host, Account: rec.Account, App: rec.App, Kind: "instance", Status: "ready", Channel: rec.Channel, Runtime: rec.Runtime, CreatedAt: rec.CreatedAt.Unix(), Version: "A", Stateless: true, DBPath: provision.NestedDBPath(dir, rec.Host), Socket: filepath.Join(eb.RunDirOverride, "instances", provision.InstanceID(rec.Host), "app.sock")}
	for _, ver := range []string{"A", "B", "C"} {
		data := []byte("rootfs " + ver)
		if err := release.StageArtifact(opt, rec.Account, ver, rec.App, data); err != nil {
			t.Fatal(err)
		}
		path := release.VersionPath(opt, rec.Account, ver, rec.App)
		digest, err := release.FileSHA256(path)
		if err != nil {
			t.Fatal(err)
		}
		// The backend simulates rootfs processes; the canonical artifact uses
		// this test machine's architecture so the witness also runs on amd64.
		manifest := release.Manifest{Schema: 1, App: rec.App, Version: ver, Kind: "binary", Stateless: true, Artifacts: map[string]release.Artifact{release.BoxPlatform(): {File: "image.squashfs", SHA256: digest}}}
		raw, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Put(ctx, release.ManifestKey(rec.Account, rec.App, ver), raw, ""); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+".manifest.json", raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(rt.Socket), 0755); err != nil {
		t.Fatal(err)
	}
	coordinator := newCoordinatorClient(store, "", "", "box", "")
	defer closeReplicaCoordinator(coordinator)
	_, pub, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	events := &failedReleaseEvents{t: t}
	newRuntime := func() (*activator.Service, *rollout.Manager) {
		svc := activator.New(cfg, be, reg)
		svc.Routes = reg
		svc.MarkRootfsSwept()
		svc.Coordinator = coordinator
		svc.ObserveReplicaRelease = activator.ObservedReplicaRelease
		svc.StorageDeclaration = storageDeclaration(open)
		svc.Logs = events
		m := armRollout(ctx, overlapEnv(pub), svc, reg, dir, events, open)
		if m == nil {
			t.Fatal("rollout did not arm")
		}
		return svc, m
	}
	svc, m := newRuntime()
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		svc.Shutdown(cleanup)
		m.Close(cleanup)
	}()
	wait := func(what string, pred func() bool) {
		t.Helper()
		deadline := time.Now().Add(25 * time.Second)
		for time.Now().Before(deadline) {
			if pred() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out: %s; builds=%v releases=%v status=%+v", what, be.builds(), be.releaseBuilds(), m.Status())
	}
	request := func() {
		t.Helper()
		row, err := reg.Get(rt.Host)
		if err != nil || row == nil {
			t.Fatalf("route: %v", err)
		}
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "http://"+rt.Host+"/", nil).WithContext(ctx)
		svc.ServeHTTP(w, req, *row, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			builds := be.builds()
			if len(builds) == 0 {
				t.Error("no serving process")
				return
			}
			fmt.Fprint(w, builds[len(builds)-1])
		}))
		if w.Code != 200 || w.Body.String() != "A" {
			t.Fatalf("request: %d %s; builds=%v releases=%v", w.Code, w.Body.String(), be.builds(), be.releaseBuilds())
		}
	}
	request()
	wait("A good", func() bool { row, _ := reg.Get(rt.Host); return row.GoodVersion == "A" })
	install := func(ver string) {
		t.Helper()
		if err := reg.SetVersions(rt.Host, ver, ""); err != nil {
			t.Fatal(err)
		}
		rows, err := reg.List()
		if err != nil {
			t.Fatal(err)
		}
		m.Pass(rows)
	}
	install("B")
	wantReason := "release: " + (&activator.ReleaseError{Build: "B", Exit: 3}).Error()
	wantPhase, wantAttempts := "failed", 1
	if unknown {
		wantReason = "release: " + activator.ErrReplicaReleaseUnknown.Error()
		// The uncertain execution is abandoned once; the next attempt
		// observes the committed unknown phase and must hold it.
		wantPhase, wantAttempts = "unknown", 2
	}
	wait("B held", func() bool {
		report := m.Status()
		h := report.Hosts[rt.Host]
		app := report.Apps[rt.Account+"/"+rt.App]
		return h.HeldBy == "B" && h.Reason == status.ReasonRelease && app.Running == 0 && app.Queued == 0
	})
	book, err := rollout.OpenFailureBook(dir)
	if err != nil {
		t.Fatal(err)
	}
	failure, ok := book.Lookup(rt.Account, rt.App, "B")
	if !ok || failure.Reason != wantReason {
		t.Fatalf("failure: %+v, %v; want %s", failure, ok, wantReason)
	}
	t.Logf("held B: %s", wantReason)
	// Wait beyond the abandoned-attempt backoff while feeding real passes.
	until := time.Now().Add(17 * time.Second)
	for time.Now().Before(until) {
		install("B")
		time.Sleep(100 * time.Millisecond)
	}
	if got := be.releaseBuilds(); !slices.Equal(got, []string{"A", "B"}) {
		t.Fatalf("release retried: %v", got)
	}
	if got := events.count(); got != wantAttempts {
		t.Fatalf("rollout retried B %d times", got)
	}
	svc.Start()
	g, ok := svc.Current(rt.Host)
	if !ok {
		t.Fatal("A stopped after failed B")
	}
	be.mu.Lock()
	be.procs[g.N].exited.Store(true)
	be.mu.Unlock()
	wait("always-on rewakes A", func() bool { g, ok := svc.Current(rt.Host); return ok && g.Build == "A" && len(be.builds()) >= 2 })
	request()
	// Restart the agent after another exit. With no sweeper on the new
	// service, the request must wake A from the durable hold.
	g, _ = svc.Current(rt.Host)
	be.mu.Lock()
	be.procs[g.N].exited.Store(true)
	be.mu.Unlock()
	svc.Shutdown(ctx)
	m.Close(ctx)
	svc, m = newRuntime()
	request()
	if len(be.builds()) != 3 {
		t.Fatalf("request did not wake A: %v", be.builds())
	}
	if slices.Contains(be.builds(), "B") {
		t.Fatalf("B started: %v", be.builds())
	}
	if got := be.releaseBuilds(); !slices.Equal(got, []string{"A", "B"}) {
		t.Fatalf("recovery reran a release: %v", got)
	}
	current, err := provision.GetRecord(ctx, store, rec.Account, rec.App, rec.Host)
	if err != nil || current.ReplicaDeploy == nil || current.ReplicaDeploy.Phase != wantPhase || current.ReplicaDeploy.Target.Version != "B" {
		t.Fatalf("recovery replaced B's coordinator evidence: %+v %v", current, err)
	}
	install("C")
	wait("C good", func() bool { row, _ := reg.Get(rt.Host); return row.GoodVersion == "C" })
	if got := be.releaseBuilds(); !slices.Equal(got, []string{"A", "B", "C"}) {
		t.Fatalf("later deploy: %v", got)
	}
}
