package activator

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// A new binary resident (stateless, not hibernating, never served) whose
// row is at the flat paths is not started as an exec child on a box that
// did not choose flat: Start and StartGen refuse it as fenced, and no
// child runs. The same row starts once the box has chosen flat, once it
// has served (a legacy resident's restart), or when it hibernates (not a
// resident at all): those reach the stateless secrets gate instead. The row is the production projection
// (provision.RouteFor on a non-hibernating record, marked stateless as
// staging marks it), not a hand-shaped route.
func TestExecBackendRefusesANewFlatBinaryResident(t *testing.T) {
	b := testExecBackend(t)
	b.RunDirOverride = shortRunDir(t)
	host := "shop.example.com"
	off := false
	rec := provision.Record{Account: "bab", App: "shop", Host: host, Channel: "canary/test", Hibernate: &off, CreatedAt: time.Unix(1, 0)}
	// Minted on a box whose intent is not nested: the flat paths, as an
	// unflagged socket route's, with the socket under the test's run dir.
	rt := provision.RouteFor(rec, b.DataDir, "", false, nil)
	rt.Socket = filepath.Join(b.RunDirOverride, host+".sock")
	rt.Stateless = true // SeedStateless at staging
	if !statelessResident(rt) || rt.ServingVersion != "" {
		t.Fatalf("fixture is not a never-served binary resident: %+v", rt)
	}
	if l, why := b.Layout(rt); l != LayoutFlat {
		t.Fatalf("fixture classifies %q (%s), want flat", l, why)
	}
	stageRecordingLiveFullEnv(t, b, host, "v1")
	refused := func(name string, rt registry.Route) {
		t.Helper()
		if _, _, err := b.Start(context.Background(), rt); !errors.Is(err, ErrFenced) {
			t.Fatalf("%s: Start = %v, want the fenced refusal", name, err)
		}
		if _, _, err := b.StartGen(context.Background(), rt, 1, false); !errors.Is(err, ErrFenced) {
			t.Fatalf("%s: StartGen = %v, want the fenced refusal", name, err)
		}
	}
	// Past the layout refusal, a stateless row meets the next gate, its
	// shared secrets (errStatelessSecretsWaiting): proof the layout did
	// not refuse it. The fixture delivers no config, so no child runs.
	started := func(name string, rt registry.Route) {
		t.Helper()
		if _, _, err := b.Start(context.Background(), rt); errors.Is(err, ErrFenced) || !errors.Is(err, errStatelessSecretsWaiting) {
			t.Fatalf("%s: Start = %v, want to pass the layout refusal", name, err)
		}
		if _, _, err := b.StartGen(context.Background(), rt, 1, false); errors.Is(err, ErrFenced) || !errors.Is(err, errStatelessSecretsWaiting) {
			t.Fatalf("%s: StartGen = %v, want to pass the layout refusal", name, err)
		}
	}
	refused("no FlatLayoutChosen wired", rt)
	b.FlatLayoutChosen = func() bool { return false }
	refused("box has not chosen flat", rt)
	foreign := rt
	foreign.Socket = tmpSock(t)
	if l, _ := b.Layout(foreign); l != LayoutForeign {
		t.Fatalf("foreign fixture classifies %q", l)
	}
	refused("foreign paths", foreign)

	served := rt
	served.ServingVersion = "v1"
	started("a resident that has served", served)
	sleeper := rt
	sleeper.Hibernate = true
	started("a hibernating row", sleeper)
	b.FlatLayoutChosen = func() bool { return true }
	started("the box chose flat", rt)
}

// neverServedFlatRow is the production projection of a new binary resident
// on a box that did not choose flat: provision.RouteFor on a non-hibernating
// record, minted at the flat paths, marked stateless as staging marks it.
func neverServedFlatRow(t *testing.T, b *ExecBackend, host string) registry.Route {
	t.Helper()
	off := false
	rec := provision.Record{Account: "bab", App: "shop", Host: host, Channel: "canary/test", Hibernate: &off, CreatedAt: time.Unix(1, 0)}
	rt := provision.RouteFor(rec, b.DataDir, "", false, nil)
	rt.Socket = filepath.Join(b.RunDirOverride, host+".sock")
	rt.Stateless = true
	if !statelessResident(rt) || rt.ServingVersion != "" || rt.GoodVersion != "" {
		t.Fatalf("fixture is not a never-served binary resident: %+v", rt)
	}
	return rt
}

// noLaunchArtifacts fails t if a launch of rt got any further than the
// layout refusal: the per-instance env file (the admin token), a control
// socket or any socket at the generation's path.
func noLaunchArtifacts(t *testing.T, b *ExecBackend, rt registry.Route, n uint64) {
	t.Helper()
	p := b.pathsFor(rt)
	for _, path := range []string{p.envFile, rt.Socket, rt.Socket + ".control", b.flatGenSocket(rt.Host, n), b.flatGenSocket(rt.Host, n) + ".control"} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("%s exists after the refused launch (err %v)", path, err)
		}
	}
}

// StartStaged is the production exec of a stateless binary resident (the
// activator's wake goes through startPinnedAt, never Start or StartGen), so
// the refusal holds there too, at the flat and the foreign paths, and
// nothing is prepared first: no admin token, no control socket, no child.
func TestExecBackendStartStagedRefusesANewFlatBinaryResident(t *testing.T) {
	b := testExecBackend(t)
	b.RunDirOverride = shortRunDir(t)
	host := "shop.example.com"
	rt := neverServedFlatRow(t, b, host)
	id := stagedID(t, t.TempDir(), "v1")
	gen := func(n uint64) Gen {
		return Gen{N: n, Build: "v1", StagedPath: id.StagedPath, Digest: id.Digest, Stateless: true}
	}
	foreign := rt
	foreign.Socket = tmpSock(t)
	if l, _ := b.Layout(foreign); l != LayoutForeign {
		t.Fatalf("foreign fixture classifies %q", l)
	}
	for _, tc := range []struct {
		name string
		rt   registry.Route
		want Layout
	}{{"flat", rt, LayoutFlat}, {"foreign", foreign, LayoutForeign}} {
		if l, why := b.Layout(tc.rt); l != tc.want {
			t.Fatalf("%s fixture classifies %q (%s)", tc.name, l, why)
		}
		for _, wired := range []func() bool{nil, func() bool { return false }} {
			b.FlatLayoutChosen = wired
			g, p, err := b.StartStaged(context.Background(), tc.rt, gen(3))
			if !errors.Is(err, ErrFenced) || p != nil {
				t.Fatalf("%s: StartStaged = %+v, %v, %v; want the fenced refusal and no process", tc.name, g, p, err)
			}
			if tc.want == LayoutFlat {
				noLaunchArtifacts(t, b, tc.rt, 3)
			}
			if _, err := os.Lstat(b.pathsFor(tc.rt).envFile); !os.IsNotExist(err) {
				t.Fatalf("%s: the refused launch wrote the instance env file (err %v)", tc.name, err)
			}
			if _, err := os.Lstat(tc.rt.Socket + ".control"); !os.IsNotExist(err) {
				t.Fatalf("%s: the refused launch bound a control socket (err %v)", tc.name, err)
			}
		}
	}

	// Past the layout refusal a stateless row meets the shared-secrets gate:
	// proof that a served legacy resident and an explicit flat choice are
	// not refused here either.
	passed := func(name string, rt registry.Route) {
		t.Helper()
		if _, _, err := b.StartStaged(context.Background(), rt, gen(4)); errors.Is(err, ErrFenced) || !errors.Is(err, errStatelessSecretsWaiting) {
			t.Fatalf("%s: StartStaged = %v, want to pass the layout refusal", name, err)
		}
	}
	b.FlatLayoutChosen = func() bool { return false }
	served := rt
	served.ServingVersion = "v1"
	passed("a resident that has served", served)
	good := rt
	good.GoodVersion = "v1"
	passed("a resident with a good build", good)
	b.FlatLayoutChosen = func() bool { return true }
	passed("the box chose flat", rt)
	// A foreign row has no shared-secrets gate before its exec: it reaches
	// the exec itself, which refuses the fixture's non-executable "build".
	if _, _, err := b.StartStaged(context.Background(), foreign, gen(5)); err != nil {
		var pe *os.PathError
		if !errors.As(err, &pe) || pe.Op != "fork/exec" || pe.Path != id.StagedPath {
			t.Fatalf("the box chose flat, foreign paths: StartStaged = %v, want to reach the exec", err)
		}
	} else {
		t.Fatal("the non-executable staged fixture unexpectedly launched")
	}
}

// realStagedBackend is the wake rig's backend whose StartStaged is the real
// ExecBackend's, reached as production reaches it (SplitBackend), and
// which keeps what it returned: the HTTP layer maps a failure, so the spy
// holds the error the launch actually refused with.
type realStagedBackend struct {
	*wakeRelBackend
	split *SplitBackend
	smu   sync.Mutex
	errs  []error
	procs int
}

func (b *realStagedBackend) StartStaged(ctx context.Context, rt registry.Route, g Gen) (Gen, Proc, error) {
	got, p, err := b.split.StartStaged(ctx, rt, g)
	b.smu.Lock()
	b.errs = append(b.errs, err)
	if p != nil {
		b.procs++
	}
	b.smu.Unlock()
	return got, p, err
}

func (b *realStagedBackend) launches() ([]error, int) {
	b.smu.Lock()
	defer b.smu.Unlock()
	return append([]error(nil), b.errs...), b.procs
}

// ResidentRefusalFixture is the real-Service fixture of the resident-wake
// regression, exported for the external layout test (which cannot be in this
// package: layout imports activator). It returns the Service whose resident
// wake of a never-served flat stateless row has already been refused (one
// settled resident tick through the real StartStaged), its registry (holding
// the staged row) and the real ExecBackend and row. Nothing is started.
func ResidentRefusalFixture(t *testing.T) (*Service, *registry.Registry, *ExecBackend, registry.Route) {
	svc, reg, eb, rt, spy := residentRefusalFixture(t)
	tickSettled(t, svc)
	if errs, procs := spy.launches(); len(errs) == 0 || procs != 0 {
		t.Fatalf("fixture: refusals %v, processes %d", errs, procs)
	}
	return svc, reg, eb, rt
}

func residentRefusalFixture(t *testing.T) (*Service, *registry.Registry, *ExecBackend, registry.Route, *realStagedBackend) {
	r := newWakeRelRig(t)
	wireStatelessRig(r)
	eb := testExecBackend(t)
	eb.RunDirOverride = shortRunDir(t)
	eb.FlatLayoutChosen = func() bool { return false }
	spy := &realStagedBackend{wakeRelBackend: r.b, split: &SplitBackend{Exec: eb}}
	r.a.backend = spy

	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	base := neverServedFlatRow(t, eb, "shop.example.com")
	base.Stateless = false // as minted: staging seeds it below
	if err := reg.Upsert(base); err != nil {
		t.Fatal(err)
	}
	store := release.NewDirStore(t.TempDir())
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	platform := runtime.GOOS + "-" + runtime.GOARCH
	manifest := release.Manifest{App: "shop", Version: "v1", Kind: "binary", Stateless: true, Artifacts: map[string]release.Artifact{platform: {File: "shop"}}}
	ctx := context.Background()
	if err := release.Ship(ctx, store, "bab", manifest, map[string][]byte{platform: []byte("binary")}); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(ctx, store, priv, "bab", "shop", "canary/test", "v1"); err != nil {
		t.Fatal(err)
	}
	opt := t.TempDir()
	if err := release.Pass(ctx, reg, store, pub, opt, nil); err != nil {
		t.Fatal(err)
	}
	fresh, err := reg.Get(base.Host)
	if err != nil || fresh == nil {
		t.Fatalf("staged row: %v %v", fresh, err)
	}
	r.rt = *fresh
	if !statelessResident(r.rt) || r.rt.ServingVersion != "" || r.rt.GoodVersion != "" {
		t.Fatalf("staging did not seed a never-served resident: %+v", r.rt)
	}
	if l, why := eb.Layout(r.rt); l != LayoutFlat {
		t.Fatalf("the staged row classifies %q (%s), want flat", l, why)
	}
	selection, err := release.CanonicalRuntimeSelection(ctx, store, "bab", "shop", "v1", release.VersionPath(opt, "bab", "v1", "shop"), true)
	if err != nil {
		t.Fatal(err)
	}
	r.setPlan(WakePlan{Boot: selection.Identity, Mode: ModeHold, Declarations: []release.RuntimeSelection{selection}})
	r.a.Routes, r.a.residentLister = reg, reg
	r.a.residentJitter = func() float64 { return 0 }
	return r.a, reg, eb, r.rt, spy
}

// The activator's own resident wake of a never-served stateless binary row
// (the row staging marked stateless after its flat mint) goes doWake ->
// doStatelessWake -> startPinnedAt -> SplitBackend.StartStaged ->
// ExecBackend.StartStaged -> spawnChildFrom. On a box that did not choose
// flat the launch is refused as fenced there, with no child, instance admin
// token or control socket made.
func TestResidentWakeRefusesANewFlatBinaryResident(t *testing.T) {
	a, _, eb, rt, spy := residentRefusalFixture(t)
	tickSettled(t, a)
	errs, procs := spy.launches()
	if len(errs) == 0 {
		t.Fatal("the resident wake never reached ExecBackend.StartStaged")
	}
	for _, err := range errs {
		if !errors.Is(err, ErrFenced) {
			t.Fatalf("ExecBackend.StartStaged = %v, want the fenced refusal", err)
		}
	}
	if procs != 0 || a.hasEntry(rt.Host) {
		t.Fatalf("a flat child ran: %d process(es), entry %v", procs, a.hasEntry(rt.Host))
	}
	// Refused before any exec: a start that did not happen, not an uncertain stop.
	if a.StopUncertain(rt.Host) {
		t.Fatal("the refused resident wake left an uncertain stop on record")
	}
	noLaunchArtifacts(t, eb, rt, 1)
}
