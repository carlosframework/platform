package activator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// stagedFake is fakeBackend with spec §7.9's capability. It records which
// build each worker spawn asked for (nil = "what the live link names") and
// reports a synthetic identity, so a test can tell builds apart without real
// files.
type stagedFake struct {
	*fakeBackend
	smu  sync.Mutex
	onto []*release.StagedIdentity
	// failNextStaged, when set, is what the next spawn onto a named build
	// (onto != nil) returns instead of a child, once: the backend refusing a
	// recycle.
	failNextStaged error
}

func fakeIdentity(ver string) release.StagedIdentity {
	return release.StagedIdentity{Version: ver, StagedPath: "/opt/carlos/versions/" + ver + "/app", Digest: "sha-of-" + ver}
}

func (b *stagedFake) StartWorkerStaged(ctx context.Context, rt registry.Route, env map[string]string, onto *release.StagedIdentity) (Proc, release.StagedIdentity, error) {
	b.smu.Lock()
	if onto != nil {
		c := *onto
		b.onto = append(b.onto, &c)
	} else {
		b.onto = append(b.onto, nil)
	}
	fail := b.failNextStaged
	if onto != nil {
		b.failNextStaged = nil
	}
	b.smu.Unlock()
	if onto != nil && fail != nil {
		return nil, release.StagedIdentity{}, fail
	}
	// ExecBackend's contract with the activator's before-exec hook (ruling
	// R19 item 3): the hook runs with the identity about to be "exec'd", and
	// a hook error means no child.
	id := fakeIdentity(b.fakeBackend.liveVerNow())
	if onto != nil {
		id = *onto
	}
	if err := runBeforeExec(ctx, id); err != nil {
		return nil, release.StagedIdentity{}, err
	}
	// And the caller's exec gate at the start, after the publication (Astra
	// R3 §5 item 4): ExecBackend asks it at the cgroup manager's start.
	if err := runExecGate(ctx); err != nil {
		return nil, release.StagedIdentity{}, err
	}
	p, ver, err := b.fakeBackend.StartWorker(ctx, rt, env)
	if err != nil {
		return p, release.StagedIdentity{}, err
	}
	if onto != nil {
		return p, *onto, nil
	}
	return p, fakeIdentity(ver), nil
}

// liveVerNow is the version the fake's next exec from the live link would
// report, as StartWorker computes it.
func (b *fakeBackend) liveVerNow() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.execVerFn != nil {
		return b.execVerFn()
	}
	return b.workerSpawnVer
}

func (b *stagedFake) calls() []*release.StagedIdentity {
	b.smu.Lock()
	defer b.smu.Unlock()
	return append([]*release.StagedIdentity(nil), b.onto...)
}

// stageArgv0Worker stages a worker build at <OptDir>/versions/<ver>/app that
// writes its own $0 to out and then sleeps, and points live/<host> at it. The
// version is in the script, so each build hashes differently.
func stageArgv0Worker(t *testing.T, b *ExecBackend, host, ver, out string) string {
	t.Helper()
	vdir := filepath.Join(b.OptDir, "versions", ver)
	if err := os.MkdirAll(vdir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(vdir, "app")
	script := "#!/bin/sh\n# build " + ver + "\nprintf '%s\\n' \"$0\" > '" + out + ".tmp' && mv '" + out + ".tmp' '" + out + "'\nexec sleep 30\n"
	if err := writeExecutable(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(b.OptDir, "live"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.Remove(b.liveLink(host))
	if err := os.Symlink(bin, b.liveLink(host)); err != nil {
		t.Fatal(err)
	}
	return bin
}

func workerRoute(host string) registry.Route {
	return registry.Route{Host: host, Kind: "sidecar", Args: `["sidecar","run"]`}
}

// Spec §7.9: the serving identity is the build captured at exec, so the exec
// must be of the file the identity names, never of live/<host>.
func TestExecBackendWorkerExecsTheStagedPathItResolved(t *testing.T) {
	b := testExecBackend(t)
	host := "bot.x.internal"
	out := filepath.Join(t.TempDir(), "argv0")
	bin := stageArgv0Worker(t, b, host, "v1", out)
	p, id, err := b.StartWorkerStaged(context.Background(), workerRoute(host), nil, nil)
	if err != nil {
		t.Fatalf("StartWorkerStaged: %v", err)
	}
	defer p.Stop(context.Background())
	if got := strings.TrimSpace(waitForFileContent(t, out, 5*time.Second)); got != bin {
		t.Fatalf("$0 = %q; want the staged path %q, never live/%s", got, bin, host)
	}
	sum, err := release.FileSHA256(bin)
	if err != nil {
		t.Fatal(err)
	}
	if want := (release.StagedIdentity{Version: "v1", StagedPath: bin, Digest: sum}); id != want {
		t.Fatalf("identity = %+v, want %+v", id, want)
	}
}

// Spec §7.9: a recycle execs the captured build even after root has
// repointed the link.
func TestExecBackendWorkerRecycleExecsTheCapturedBuildAfterARepoint(t *testing.T) {
	t.Parallel()
	b := testExecBackend(t)
	host := "bot.x.internal"
	out1 := filepath.Join(t.TempDir(), "argv0-v1")
	bin1 := stageArgv0Worker(t, b, host, "v1", out1)
	p1, id1, err := b.StartWorkerStaged(context.Background(), workerRoute(host), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	waitForFile(t, out1, 5*time.Second)
	p1.Stop(context.Background())
	os.Remove(out1)

	stageArgv0Worker(t, b, host, "v2", filepath.Join(t.TempDir(), "argv0-v2")) // root installs v2

	p2, id2, err := b.StartWorkerStaged(context.Background(), workerRoute(host), nil, &id1)
	if err != nil {
		t.Fatalf("recycle onto v1: %v", err)
	}
	defer p2.Stop(context.Background())
	if got := strings.TrimSpace(waitForFileContent(t, out1, 5*time.Second)); got != bin1 {
		t.Fatalf("recycle exec'd %q, want the captured %q", got, bin1)
	}
	if id2 != id1 {
		t.Fatalf("recycle reported %+v, want the captured %+v", id2, id1)
	}
}

// Spec §4.2: a recovery whose staged copy has changed is refused, and nothing
// runs.
func TestExecBackendWorkerRecycleRefusesAChangedStagedCopy(t *testing.T) {
	b := testExecBackend(t)
	host := "bot.x.internal"
	out := filepath.Join(t.TempDir(), "argv0")
	bin := stageArgv0Worker(t, b, host, "v1", out)
	p1, id1, err := b.StartWorkerStaged(context.Background(), workerRoute(host), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	waitForFile(t, out, 5*time.Second)
	p1.Stop(context.Background())
	os.Remove(out)
	if err := writeExecutable(bin, []byte("#!/bin/sh\n# tampered, and longer than the original\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	p2, _, err := b.StartWorkerStaged(context.Background(), workerRoute(host), nil, &id1)
	if !errors.Is(err, release.ErrStagedCopyChanged) {
		t.Fatalf("recycle onto changed bytes = %v, want ErrStagedCopyChanged", err)
	}
	if p2 != nil {
		p2.Stop(context.Background())
		t.Fatal("a refused recycle still spawned a child")
	}
}

func TestSplitBackendForwardsStagedWorkerStarts(t *testing.T) {
	exec := &stagedFake{fakeBackend: &fakeBackend{workerSpawnVer: "v1"}}
	sb := &SplitBackend{Exec: exec, Unit: &fakeBackend{workerSpawnVer: "u1"}}
	rt := testWorkerRoute("bot.x.internal")
	onto := fakeIdentity("v0")
	if _, id, err := sb.StartWorkerStaged(context.Background(), rt, nil, &onto); err != nil || id != onto {
		t.Fatalf("exec route: identity %+v, %v; want %+v forwarded", id, err, onto)
	}
	if calls := exec.calls(); len(calls) != 1 || calls[0] == nil || *calls[0] != onto {
		t.Fatalf("exec backend saw %v, want one call onto v0", calls)
	}
	unit := rt
	unit.Backing = registry.BackingUnit
	if _, id, err := sb.StartWorkerStaged(context.Background(), unit, nil, &onto); err != nil || id != (release.StagedIdentity{Version: "u1"}) {
		t.Fatalf("a backend without the capability: %+v, %v; want today's StartWorker answer", id, err)
	}
}

// Ruling R19 item 3: ExecBackend runs the activator's before-exec hook with
// the identity it resolved, before the child exists, and returns that same
// identity.
func TestExecBackendWorkerRunsTheBeforeExecHookFirst(t *testing.T) {
	b := testExecBackend(t)
	host := "bot.x.internal"
	out := filepath.Join(t.TempDir(), "argv0")
	stageArgv0Worker(t, b, host, "v1", out)
	var seen []release.StagedIdentity
	ctx := withBeforeExec(context.Background(), func(id release.StagedIdentity) error {
		if _, err := os.Stat(out); err == nil {
			t.Error("the child ran before the before-exec hook")
		}
		seen = append(seen, id)
		return nil
	})
	p, id, err := b.StartWorkerStaged(ctx, workerRoute(host), nil, nil)
	if err != nil {
		t.Fatalf("StartWorkerStaged: %v", err)
	}
	t.Cleanup(func() { p.Stop(context.Background()) })
	if len(seen) != 1 || seen[0] != id {
		t.Fatalf("hook saw %+v; want exactly the identity exec'd, %+v", seen, id)
	}
	waitForFile(t, out, 5*time.Second)
}

// Ruling R19 item 3: a before-exec hook that fails means no child, for a
// wake from the live link and for a recycle onto a captured build.
func TestExecBackendWorkerDoesNotExecWhenTheHookFails(t *testing.T) {
	t.Parallel()
	b := testExecBackend(t)
	host := "bot.x.internal"
	out := filepath.Join(t.TempDir(), "argv0")
	stageArgv0Worker(t, b, host, "v1", out)
	id, err := release.ResolveLive(b.OptDir, host)
	if err != nil {
		t.Fatal(err)
	}
	refuse := errors.New("publication failed")
	ctx := withBeforeExec(context.Background(), func(release.StagedIdentity) error { return refuse })
	for name, onto := range map[string]*release.StagedIdentity{"wake": nil, "recycle": &id} {
		p, _, err := b.StartWorkerStaged(ctx, workerRoute(host), nil, onto)
		if !errors.Is(err, refuse) || p != nil {
			t.Fatalf("%s: StartWorkerStaged = %v, %v; want no child and the hook's error", name, p, err)
		}
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(out); err == nil {
		t.Fatal("a child ran although the before-exec hook failed")
	}
}
