package host

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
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
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rollout"
	"github.com/carlosframework/platform/internal/status"
)

// syncLog is the process log captured for a witness: the activator and
// the rollout log their lines through the standard logger.
type syncLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *syncLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// switchLease is plannedLease with the safety deadline a stateful
// rootfs release runs under.
type switchLease struct{ plannedLease }

func (switchLease) Err() error                    { return nil }
func (switchLease) Lost() <-chan struct{}         { return nil }
func (switchLease) SafeUntil() (time.Time, error) { return time.Now().Add(time.Hour), nil }

type switchBackend struct{ *failedReleaseBackend }

func (switchBackend) Acquire(context.Context, registry.Route) (activator.Lease, error) {
	return switchLease{}, nil
}

func captureSyncLog(t *testing.T) *syncLog {
	t.Helper()
	l := &syncLog{}
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(l)
	t.Cleanup(func() { log.SetOutput(prevOut); log.SetFlags(prevFlags) })
	return l
}

// TestStatefulToStatelessSwitchProductionWiring is F11 (#511): an
// always-on rootfs app on a stateful build A switches to a stateless build
// C whose release passes, while requests keep arriving. The box writes its
// build state before every exec (the release's included), as the agent
// wires it, and its replica record observation is the reconcile pass's
// index (replicaRecordFacts), which has not yet read the release's
// committed phase, as on a real box between two passes.
func TestStatefulToStatelessSwitchProductionWiring(t *testing.T) {
	statefulToStatelessSwitch(t, false)
}

// TestStatefulToStatelessFailedReleaseHolds is F11's negative case: B's
// release fails, so A keeps serving (F10), the rollout holds B and says
// why, and no wake is refused.
func TestStatefulToStatelessFailedReleaseHolds(t *testing.T) {
	statefulToStatelessSwitch(t, true)
}

func statefulToStatelessSwitch(t *testing.T, fail bool) {
	prev := activator.GenerationsEnabled()
	activator.SetGenerations(true)
	t.Cleanup(func() { activator.SetGenerations(prev) })
	resetRollout(t)
	logs := captureSyncLog(t)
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
	// The production observation: the reconcile pass's index, filled once
	// here and not again while the switch runs.
	index := &provision.LifetimeIndex{}
	reconcile := func() {
		t.Helper()
		cur, err := provision.GetRecord(ctx, store, rec.Account, rec.App, rec.Host)
		if err != nil {
			t.Fatal(err)
		}
		index.Replace(map[string]provision.Record{rec.Host: *cur})
	}
	reconcile()
	cfg := activator.Config{Bucket: "test", Idle: time.Hour, Record: facts, ReplicaRecord: replicaRecordFacts(index, facts)}
	eb := &activator.ExecBackend{ServedPools: testSharedPoolEvidence, Cfg: cfg, DataDir: dir, OptDir: opt, RunDirOverride: filepath.Join(dir, "run"), Control: &rootfsWireControl{}, NestedOK: func() error { return nil }, RootfsOK: func(context.Context) error { return nil }, RootfsPlacement: func(context.Context, registry.Route) error { return nil }}
	be := switchBackend{&failedReleaseBackend{plannedBackend: &plannedBackend{socket: healthySocket(t)}, failedReleaseGates: failedReleaseGates{eb}}}
	rt := registry.Route{Host: rec.Host, Account: rec.Account, App: rec.App, Kind: "instance", Status: "ready", Channel: rec.Channel, Runtime: rec.Runtime, CreatedAt: rec.CreatedAt.Unix(), Version: "A", DBPath: provision.NestedDBPath(dir, rec.Host), Socket: filepath.Join(eb.RunDirOverride, "instances", provision.InstanceID(rec.Host), "app.sock")}
	target := "C" // the backend's release of C passes
	if fail {
		target = "B" // and B's exits 3
	}
	for _, ver := range []string{"A", target} {
		data := []byte("rootfs " + ver)
		if err := release.StageArtifact(opt, rec.Account, ver, rec.App, data); err != nil {
			t.Fatal(err)
		}
		path := release.VersionPath(opt, rec.Account, ver, rec.App)
		digest, err := release.FileSHA256(path)
		if err != nil {
			t.Fatal(err)
		}
		// A is the stateful build; the target declares itself stateless.
		manifest := release.Manifest{Schema: 1, App: rec.App, Version: ver, Kind: "binary", Stateless: ver != "A", Artifacts: map[string]release.Artifact{release.BoxPlatform(): {File: "image.squashfs", SHA256: digest}}}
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
	svc := activator.New(cfg, be, reg)
	svc.Routes = reg
	svc.MarkRootfsSwept()
	// As the agent wires it: renewed by its own worker, and shared with the
	// backend's escrow check.
	coordinator.Start(ctx)
	svc.Coordinator = coordinator
	eb.Coordination = coordinator
	svc.ObserveReplicaRelease = activator.ObservedReplicaRelease
	svc.StorageDeclaration = storageDeclaration(open)
	svc.Logs = events
	// The box's build-state hook: every exec, a release's included, first
	// writes the build state, and with it the route's build-state column.
	bs := &buildStates{hibBucket: cfg.Bucket, prefix: func(h string) string { return activator.HibernatePrefix("", h) },
		storeFor: storesOf(map[string]release.Store{cfg.Bucket: release.NewDirStore(filepath.Join(dir, "hib"))}), reg: reg, optDir: opt, bakeDir: filepath.Join(dir, "bake"), now: time.Now}
	svc.BeforeExec = buildStateHook(bs, nil)
	m := armRollout(ctx, overlapEnv(pub), svc, reg, dir, events, open)
	if m == nil {
		t.Fatal("rollout did not arm")
	}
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
		t.Fatalf("timed out: %s; builds=%v releases=%v status=%+v\nlog:\n%s", what, be.builds(), be.releaseBuilds(), m.Status(), logs.String())
	}
	request := func() (int, string) {
		row, err := reg.Get(rt.Host)
		if err != nil || row == nil {
			return 0, fmt.Sprintf("route: %v", err)
		}
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "http://"+rt.Host+"/", nil).WithContext(ctx)
		svc.ServeHTTP(w, req, *row, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			builds := be.builds()
			if len(builds) == 0 {
				http.Error(w, "no serving process", http.StatusBadGateway)
				return
			}
			fmt.Fprint(w, builds[len(builds)-1])
		}))
		return w.Code, w.Body.String()
	}
	if code, body := request(); code != 200 || body != "A" {
		t.Fatalf("first request: %d %s", code, body)
	}
	wait("A good", func() bool { row, _ := reg.Get(rt.Host); return row.GoodVersion == "A" })
	svc.Start() // always-on: the sweep restarts an instance that is not running
	// Requests run through the whole switch, as the edge's would.
	var (
		reqMu   sync.Mutex
		answers []string
	)
	stop := make(chan struct{})
	done := make(chan struct{})
	var stopOnce sync.Once
	stopRequests := func() { stopOnce.Do(func() { close(stop) }); <-done }
	// Registered at once: a t.Fatal below must not leave the loop running.
	t.Cleanup(stopRequests)
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			code, body := request()
			reqMu.Lock()
			answers = append(answers, fmt.Sprintf("%d %s", code, strings.TrimSpace(body)))
			reqMu.Unlock()
			time.Sleep(20 * time.Millisecond)
		}
	}()
	if err := reg.SetVersions(rt.Host, target, ""); err != nil {
		t.Fatal(err)
	}
	rows, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	m.Pass(rows)
	if fail {
		wait("B held", func() bool {
			h := m.Status().Hosts[rt.Host]
			return h.HeldBy == "B" && h.Reason == status.ReasonRelease
		})
		// Past the hold: a later request still answers from A.
		time.Sleep(500 * time.Millisecond)
	} else {
		wait("C serving", func() bool {
			g, ok := svc.Current(rt.Host)
			row, _ := reg.Get(rt.Host)
			return ok && g.Build == "C" && g.Stateless && row.GoodVersion == "C"
		})
	}
	stopRequests()
	code, body := request()
	reqMu.Lock()
	got := append(slices.Clone(answers), fmt.Sprintf("%d %s", code, body))
	reqMu.Unlock()
	serving := "C"
	if fail {
		serving = "A"
	}
	for _, a := range got {
		if strings.Contains(a, "failed to wake") || !strings.HasPrefix(a, "200 ") {
			t.Errorf("a request during the switch was answered %q", a)
		}
	}
	if last := got[len(got)-1]; last != "200 "+serving {
		t.Errorf("after the switch: %q, want 200 %s", last, serving)
	}
	// The instance's process exits (a crash, an OOM) and the always-on sweep
	// starts it again. The serving build comes back with no new release.
	exit := func(build string) {
		t.Helper()
		g, ok := svc.Current(rt.Host)
		if !ok || g.Build != build {
			t.Fatalf("current: %+v %v, want %s", g, ok, build)
		}
		be.mu.Lock()
		be.procs[g.N].exited.Store(true)
		be.mu.Unlock()
		wait(build+" rewoken", func() bool { g2, ok := svc.Current(rt.Host); return ok && g2.N != g.N && g2.Build == build })
	}
	if fail {
		// F10: the failed build's hold keeps A's intent.
		exit("A")
		if code, body := request(); code != 200 || body != "A" {
			t.Errorf("after A's restart: %d %s", code, body)
		}
		if got := be.releaseBuilds(); !slices.Equal(got, []string{"A", "B"}) {
			t.Errorf("releases: %v, want [A B]", got)
		}
		if slices.Contains(be.builds(), "B") {
			t.Errorf("B started: %v", be.builds())
		}
		book, err := rollout.OpenFailureBook(dir)
		if err != nil {
			t.Fatal(err)
		}
		want := "release: " + (&activator.ReleaseError{Build: "B", Exit: 3}).Error()
		if failure, ok := book.Lookup(rt.Account, rt.App, "B"); !ok || failure.Reason != want {
			t.Errorf("failure: %+v %v; want %s", failure, ok, want)
		}
		if h := m.Status().Hosts[rt.Host]; h.HeldBy != "B" || h.Reason != status.ReasonRelease || h.Serving != "A" {
			t.Errorf("status: %+v", h)
		}
		cur, err := provision.GetRecord(ctx, store, rec.Account, rec.App, rec.Host)
		if err != nil || cur.ReplicaDeploy == nil || cur.ReplicaDeploy.Phase != "failed" || cur.ReplicaDeploy.Target.Version != "B" {
			t.Errorf("record: %+v %v", cur, err)
		}
	} else {
		// Still before the reconcile pass reads the passed release: the box's
		// observation has no attempt, and C exits. The rewake's begin is
		// refused with the record's passed attempt, which it adopts: C comes
		// back with no reconcile pass and no second release.
		exit("C")
		for _, line := range []string{"did not accept this release step", "did not confirm this release step", "no longer coordinating"} {
			if strings.Contains(logs.String(), line) {
				t.Errorf("the rewake was refused: %q", line)
			}
		}
		if code, body := request(); code != 200 || body != "C" {
			t.Errorf("after C's restart: %d %s", code, body)
		}
		exit("C")
		if got := be.releaseBuilds(); !slices.Equal(got, []string{"A", "C"}) {
			t.Errorf("releases: %v, want [A C]", got)
		}
		cur, err := provision.GetRecord(ctx, store, rec.Account, rec.App, rec.Host)
		if err != nil || cur.ReplicaDeploy == nil || cur.ReplicaDeploy.Phase != "released" || cur.ReplicaDeploy.Target.Version != "C" {
			t.Errorf("record: %+v %v", cur, err)
		}
	}
	out := logs.String()
	if strings.Contains(out, activator.ErrReplicaReleaseUnknown.Error()) {
		t.Errorf("logged the unknown-result line")
	}
	if !fail && strings.Contains(out, "abandoned") {
		t.Errorf("logged an abandoned attempt")
	}
	if t.Failed() {
		t.Logf("answers: %v\nbuilds: %v\nlog:\n%s", got, be.builds(), out)
	}
}
