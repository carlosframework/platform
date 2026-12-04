package host

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootstate"
)

// retentionBox is a demo box for the retention witnesses: a real registry,
// a real release store and version store, root's adopt pass as RunAdopt
// runs it (release.Pass inside demoRetention.around), and root generation
// pins from whatever source the test hands it.
type retentionBox struct {
	t        *testing.T
	store    release.Store
	pub      ed25519.PublicKey
	priv     ed25519.PrivateKey
	reg      *registry.Registry
	lister   routeLister
	opt      string
	data     string
	record   *rollbackDisk
	rootPins release.PinSource
	clock    time.Time
	restart  func(host string) error
}

var retentionDemo = demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com"}

func newRetentionBox(t *testing.T, opt string) *retentionBox {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	if opt == "" {
		opt = t.TempDir()
	}
	b := &retentionBox{t: t, store: release.NewDirStore(t.TempDir()), pub: pub, priv: priv, reg: restartTestRegistry(t),
		opt: opt, data: t.TempDir(), record: &rollbackDisk{dir: t.TempDir()}, clock: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC),
		rootPins: release.PinSourceFunc(func(context.Context, string) (release.StagedPaths, error) { return release.StagedPaths{}, nil })}
	b.lister = b.reg
	return b
}

// retention is productionDemoRetention with this box's paths.
func (b *retentionBox) retention(locked bool) *demoRetention {
	return &demoRetention{box: retentionDemo, reg: b.lister, optDir: b.opt, genPath: release.GenerationsPath(b.data),
		rootPins: b.rootPins, locked: locked, now: func() time.Time { return b.clock }, remove: instancefs.RemoveAllBeneath,
		logf: b.t.Logf, record: func() (rootstate.Store, error) { return b.record, nil }}
}

// demoPublicNames gives each test demo the public name the console would
// (demo.ValidPublicName): retention only ever selects those.
var demoPublicNames = map[string]string{"red": "amber-acorn-01", "blue": "azure-apple-02"}

func demoHost(name string) string    { return demoPublicNames[name] + "." + retentionDemo.Domain }
func demoAppName(name string) string { return demo.AppPrefix + demoPublicNames[name] }

// demoRow is the registry row the console's placement writes for a demo:
// a complete, valid descriptor (demo.Config.ValidateBinding).
func (b *retentionBox) demoRow(name string, hibernate bool) registry.Route {
	id := sha256.Sum256([]byte(name))
	return registry.Route{Host: demoHost(name), Kind: "instance", Account: retentionDemo.Account, App: demoAppName(name),
		Channel: "edge", Status: "ready", Hibernate: hibernate, Socket: provision.NestedSocket(demoHost(name)),
		DemoID: base64.RawURLEncoding.EncodeToString(id[:16]), DemoHost: demoHost(name), DemoLifetime: "24h",
		DemoExpiresAt: b.clock.Add(24 * time.Hour).Unix()}
}

func (b *retentionBox) addDemo(name string, hibernate bool) {
	b.t.Helper()
	if err := b.reg.Upsert(b.demoRow(name, hibernate)); err != nil {
		b.t.Fatal(err)
	}
}

func demoVer(n int) string { return fmt.Sprintf("v0.0.0-demo.%d", n) }

func (b *retentionBox) ship(acct, app, ver string) {
	b.t.Helper()
	plat := runtime.GOOS + "-" + runtime.GOARCH
	ctx := context.Background()
	m := release.Manifest{App: app, Version: ver, Kind: "binary", Artifacts: map[string]release.Artifact{plat: {}}}
	if err := release.Ship(ctx, b.store, acct, m, map[string][]byte{plat: []byte(app + " build " + ver)}); err != nil {
		b.t.Fatal(err)
	}
	if err := release.Promote(ctx, b.store, b.priv, acct, app, "edge", ver); err != nil {
		b.t.Fatal(err)
	}
}

// pass is one root adopt pass as RunAdopt runs it: hourly, or -stage-only.
func (b *retentionBox) pass(r *demoRetention, hourly bool) {
	b.t.Helper()
	ctx := context.Background()
	err := r.around(ctx, hourly, func(demo ...release.PassOption) error {
		return release.Pass(ctx, b.reg, b.store, b.pub, b.opt, b.restart, append([]release.PassOption{release.BakeDir(b.data)}, demo...)...)
	})()
	if err != nil {
		b.t.Fatalf("pass: %v", err)
	}
}

// outputs is every version the store holds an output of app at.
func (b *retentionBox) outputs(acct, app string) []string {
	b.t.Helper()
	entries, err := os.ReadDir(filepath.Join(b.opt, "versions"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		b.t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		for _, p := range []string{release.VersionPath(b.opt, acct, e.Name(), app), release.VersionPath(b.opt, acct, e.Name(), app) + ".manifest.json"} {
			if _, err := os.Lstat(p); err == nil {
				out = append(out, e.Name())
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

func (b *retentionBox) route(name string) registry.Route {
	b.t.Helper()
	rt, err := b.reg.Get(demoHost(name))
	if err != nil || rt == nil {
		b.t.Fatalf("route %s: %+v %v", name, rt, err)
	}
	return *rt
}

func (b *retentionBox) status() demoRetentionStatus {
	b.t.Helper()
	raw, err := b.record.Read(demoRetentionRecord)
	if err != nil {
		b.t.Fatalf("retention record: %v", err)
	}
	var s demoRetentionStatus
	if err := json.Unmarshal(raw, &s); err != nil {
		b.t.Fatal(err)
	}
	return s
}

func sameSet(got, want []string) bool {
	g, w := slices.Clone(got), slices.Clone(want)
	sort.Strings(g)
	sort.Strings(w)
	return slices.Equal(slices.Compact(g), slices.Compact(w))
}

// rowPins is the set of versions a route's own row pins.
func rowPins(rt registry.Route) []string {
	var out []string
	for _, v := range []string{rt.Version, rt.PrevVersion, rt.GoodVersion} {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// Sixty-one updates of one demo through the hourly pass: after each, the
// store holds the demo's row pins and nothing else, and at the end that is
// the live build and its rollback. An ordinary app in the same store keeps
// every build.
func TestDemoRetentionSixtyOneUpdatesKeepPinsAndOneRollback(t *testing.T) {
	b := newRetentionBox(t, "")
	b.addDemo("red", true)
	if err := b.reg.Upsert(registry.Route{Host: "blog.example.org", Kind: "instance", Account: "other", App: "blog", Channel: "edge", Status: "ready", Hibernate: true}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 61; i++ {
		b.ship("shop", demoAppName("red"), demoVer(i))
		b.ship("other", "blog", demoVer(i))
		b.pass(b.retention(true), true)
		rt := b.route("red")
		if rt.Version != demoVer(i) {
			t.Fatalf("update %d: route at %q", i, rt.Version)
		}
		if got := b.outputs("shop", demoAppName("red")); !sameSet(got, rowPins(rt)) {
			t.Fatalf("update %d: store holds %v, want the row's pins %v", i, got, rowPins(rt))
		}
	}
	if got, want := b.outputs("shop", demoAppName("red")), []string{demoVer(60), demoVer(61)}; !sameSet(got, want) {
		t.Fatalf("after 61 updates the demo keeps %v, want %v", got, want)
	}
	if got := b.outputs("other", "blog"); len(got) != 61 {
		t.Fatalf("the ordinary app kept %d builds, want all 61 (retention is demo-only)", len(got))
	}
	if s := b.status(); s.Outputs != 2 || s.Backlog != 0 || s.OutputBytes <= 0 {
		t.Fatalf("record = %+v", s)
	}
}

// Ten relayed updates in a row, each through a -stage-only pass and no
// hourly pass between them: the bound holds after every one.
func TestDemoRetentionSuccessiveRelayedUpdatesWithoutAnHourlyPass(t *testing.T) {
	b := newRetentionBox(t, "")
	b.addDemo("red", true)
	for i := 1; i <= 10; i++ {
		b.ship("shop", demoAppName("red"), demoVer(i))
		b.pass(b.retention(true), false)
		rt := b.route("red")
		if got := b.outputs("shop", demoAppName("red")); rt.Version != demoVer(i) || !sameSet(got, rowPins(rt)) || len(got) > 3 {
			t.Fatalf("relayed update %d: route %q, store %v, want %v", i, rt.Version, got, rowPins(rt))
		}
	}
}

// A -stage-only pass that adopted no demo version does not run retention;
// the hourly pass does, as the backstop.
func TestDemoRetentionRunsAfterAnAdoptionAndOnTheHourlyPass(t *testing.T) {
	b := newRetentionBox(t, "")
	b.addDemo("red", true)
	b.ship("shop", demoAppName("red"), demoVer(1))
	b.pass(b.retention(true), false)
	// A leftover nobody names, older than the live build.
	if err := release.StageArtifact(b.opt, "shop", "v0.0.0-demo.0", demoAppName("red"), []byte("old")); err != nil {
		t.Fatal(err)
	}
	b.pass(b.retention(true), false)
	if got := b.outputs("shop", demoAppName("red")); !slices.Contains(got, "v0.0.0-demo.0") {
		t.Fatalf("a stage-only pass that adopted nothing ran retention: %v", got)
	}
	b.pass(b.retention(true), true)
	if got := b.outputs("shop", demoAppName("red")); slices.Contains(got, "v0.0.0-demo.0") {
		t.Fatalf("the hourly backstop kept an unpinned build: %v", got)
	}
}

// A version staged and not yet adopted (the pass that staged it ended
// before it repointed, so no link names it) is in flight: retention keeps
// it, on the hourly pass and after another demo's adoption, until a later
// version of its app is staged and adopted.
func TestDemoRetentionKeepsAStagedNotYetAdoptedVersion(t *testing.T) {
	b := newRetentionBox(t, "")
	b.addDemo("red", true)
	b.addDemo("blue", true)
	for i := 1; i <= 2; i++ {
		b.ship("shop", demoAppName("red"), demoVer(i))
		b.pass(b.retention(true), true)
	}
	if err := release.StageArtifact(b.opt, "shop", demoVer(3), demoAppName("red"), []byte("staged, not adopted")); err != nil {
		t.Fatal(err)
	}
	b.pass(b.retention(true), true)
	b.ship("shop", demoAppName("blue"), demoVer(1))
	b.pass(b.retention(true), false)
	if b.route("blue").Version != demoVer(1) {
		t.Fatal("fixture: blue did not adopt")
	}
	if got := b.outputs("shop", demoAppName("red")); !slices.Contains(got, demoVer(3)) {
		t.Fatalf("the in-flight build was removed: %v", got)
	}
	b.ship("shop", demoAppName("red"), demoVer(4))
	b.pass(b.retention(true), false)
	rt := b.route("red")
	if got := b.outputs("shop", demoAppName("red")); rt.Version != demoVer(4) || !sameSet(got, rowPins(rt)) {
		t.Fatalf("superseded: route %q, store %v, want %v", rt.Version, got, rowPins(rt))
	}
}

// A version directory shared with an ordinary app (and another demo) loses
// only the retired demo's files: the directory and its other apps stay.
func TestDemoRetentionSharedVersionKeepsTheOtherApps(t *testing.T) {
	b := newRetentionBox(t, "")
	b.addDemo("red", true)
	b.addDemo("blue", true)
	if err := b.reg.Upsert(registry.Route{Host: "blog.example.org", Kind: "instance", Account: "shop", App: "blog", Channel: "edge", Status: "ready", Hibernate: true}); err != nil {
		t.Fatal(err)
	}
	b.ship("shop", demoAppName("red"), demoVer(1))
	b.ship("shop", demoAppName("blue"), demoVer(1))
	b.ship("shop", "blog", demoVer(1))
	// An ops-account app named like the demo account: <ver>/shop is a file.
	if err := release.StageArtifact(b.opt, "", "v9", "shop", []byte("ops")); err != nil {
		t.Fatal(err)
	}
	b.pass(b.retention(true), true)
	if got := b.outputs("shop", demoAppName("red")); !slices.Equal(got, []string{demoVer(1)}) {
		t.Fatalf("fixture: red holds %v", got)
	}
	// red moves on twice; v1 is now nobody's but blue's and blog's.
	for i := 2; i <= 3; i++ {
		b.ship("shop", demoAppName("red"), demoVer(i))
		b.pass(b.retention(true), true)
	}
	if got := b.outputs("shop", demoAppName("red")); slices.Contains(got, demoVer(1)) {
		t.Fatalf("red's v1 survived: %v", got)
	}
	for _, app := range []string{demoAppName("blue"), "blog"} {
		if got := b.outputs("shop", app); !slices.Contains(got, demoVer(1)) {
			t.Fatalf("%s lost its v1 with red's: %v", app, got)
		}
	}
	if _, err := os.Stat(filepath.Join(b.opt, "versions", demoVer(1))); err != nil {
		t.Fatalf("the shared version directory: %v", err)
	}
	if _, err := os.Stat(release.VersionPath(b.opt, "", "v9", "shop")); err != nil {
		t.Fatalf("the ops app: %v", err)
	}
	if s := b.status(); s.Reason != "" {
		t.Fatalf("record = %+v", s)
	}
}

// Every distinct pin of one demo route names a different build: Version,
// PrevVersion, GoodVersion, the settings pin, last_executed and the
// resolved target, plus a root generation pin on a seventh. All seven
// survive the hourly pass; the two older builds nothing names go.
func TestDemoRetentionDistinctPinValues(t *testing.T) {
	b := newRetentionBox(t, "")
	app := demoAppName("red")
	for i := 1; i <= 9; i++ {
		if err := release.StageArtifact(b.opt, "shop", demoVer(i), app, []byte("build")); err != nil {
			t.Fatal(err)
		}
	}
	b.addDemo("red", true)
	settings, err := json.Marshal(release.UpdateSettings{Updates: release.UpdatesManual, Pin: demoVer(6)})
	if err != nil {
		t.Fatal(err)
	}
	state := release.BuildStateCopy{Known: true, State: &release.BuildState{Schema: 1, Host: demoHost("red"), LastExecuted: demoVer(5),
		Resolved: &release.ResolvedRequest{ID: 1, Target: demoVer(4)}}}
	if err := b.reg.SetUpdateSettings(demoHost("red"), string(settings)); err != nil {
		t.Fatal(err)
	}
	if err := b.reg.SetBuildState(demoHost("red"), state.Column()); err != nil {
		t.Fatal(err)
	}
	if err := b.reg.SetVersions(demoHost("red"), demoVer(9), demoVer(8)); err != nil {
		t.Fatal(err)
	}
	if err := b.reg.SetGoodBuild(demoHost("red"), registry.GoodBuild{}, registry.GoodBuild{Version: demoVer(7)}); err != nil {
		t.Fatal(err)
	}
	if err := release.PointLive(context.Background(), nil, b.opt, demoHost("red"), "shop", demoVer(9), app); err != nil {
		t.Fatal(err)
	}
	root := release.VersionPath(b.opt, "shop", demoVer(3), app)
	b.rootPins = release.PinSourceFunc(func(context.Context, string) (release.StagedPaths, error) {
		return release.StagedPaths{root: true}, nil
	})
	rt := b.route("red")
	if rt.Version != demoVer(9) || rt.PrevVersion != demoVer(8) || rt.GoodVersion != demoVer(7) {
		t.Fatalf("row = %q %q %q", rt.Version, rt.PrevVersion, rt.GoodVersion)
	}
	b.pass(b.retention(true), true)
	want := []string{demoVer(3), demoVer(4), demoVer(5), demoVer(6), demoVer(7), demoVer(8), demoVer(9)}
	if got := b.outputs("shop", app); !sameSet(got, want) {
		t.Fatalf("store holds %v, want exactly the seven pinned %v", got, want)
	}
}

// A build that only the settings pin names survives.
func TestDemoRetentionKeepsASettingsOnlyPin(t *testing.T) {
	b := newRetentionBox(t, "")
	app := demoAppName("red")
	b.addDemo("red", true)
	b.ship("shop", app, demoVer(1))
	b.pass(b.retention(true), true)
	settings, _ := json.Marshal(release.UpdateSettings{Updates: release.UpdatesManual, Pin: demoVer(1)})
	if err := b.reg.SetUpdateSettings(demoHost("red"), string(settings)); err != nil {
		t.Fatal(err)
	}
	state := release.BuildStateCopy{Known: true, State: &release.BuildState{Schema: 1, Host: demoHost("red")}}
	if err := b.reg.SetBuildState(demoHost("red"), state.Column()); err != nil {
		t.Fatal(err)
	}
	for i := 2; i <= 4; i++ {
		b.ship("shop", app, demoVer(i))
		b.pass(b.retention(true), true)
	}
	if got := b.outputs("shop", app); !sameSet(got, []string{demoVer(1), demoVer(3), demoVer(4)}) {
		t.Fatalf("store holds %v, want the settings pin v1 kept beside v3 and v4", got)
	}
}

type failingLister struct{ err error }

func (f failingLister) List() ([]registry.Route, error) { return nil, f.err }

// Any pin source that does not read in full deletes nothing, and the record
// says why and how much is held beyond the bound.
func TestDemoRetentionUnreadableSourceDeletesNothing(t *testing.T) {
	for _, source := range []string{"registry", "live", "previous", "generations", "root", "settings"} {
		t.Run(source, func(t *testing.T) {
			b := newRetentionBox(t, "")
			app := demoAppName("red")
			b.addDemo("red", true)
			for i := 1; i <= 3; i++ {
				b.ship("shop", app, demoVer(i))
				b.pass(b.retention(true), true)
			}
			// v1 is beyond the bound again: an output nothing names.
			if err := release.StageArtifact(b.opt, "shop", demoVer(1), app, []byte("left over")); err != nil {
				t.Fatal(err)
			}
			before := b.outputs("shop", app)
			if len(before) != 3 {
				t.Fatalf("fixture: %v", before)
			}
			r := b.retention(true)
			switch source {
			case "registry":
				r.reg = failingLister{errors.New("registry busy")}
			case "live":
				if err := os.WriteFile(filepath.Join(b.opt, "live", "broken"), []byte("not a link"), 0o644); err != nil {
					t.Fatal(err)
				}
			case "previous":
				if err := os.MkdirAll(filepath.Join(b.opt, "previous"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(b.opt, "previous", "broken"), []byte("not a link"), 0o644); err != nil {
					t.Fatal(err)
				}
			case "generations":
				gen := release.GenerationsPath(b.data)
				if err := os.MkdirAll(filepath.Dir(gen), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(gen, []byte(`{"schema":1,"hosts":{"x`), 0o644); err != nil {
					t.Fatal(err)
				}
			case "root":
				r.rootPins = release.PinSourceFunc(func(context.Context, string) (release.StagedPaths, error) {
					return nil, errors.New("ledger unreadable")
				})
			case "settings":
				settings, _ := json.Marshal(release.UpdateSettings{Updates: release.UpdatesManual})
				if err := b.reg.SetUpdateSettings(demoHost("red"), string(settings)); err != nil {
					t.Fatal(err)
				}
			}
			res := r.run(context.Background())
			if res.err == nil {
				t.Fatal("an unreadable source was not reported")
			}
			if got := b.outputs("shop", app); !slices.Equal(got, before) {
				t.Fatalf("deleted with an incomplete pin set: %v -> %v", before, got)
			}
			if s := b.status(); s.Reason == "" || (source != "registry" && s.Backlog != 1) || s.BacklogSince.IsZero() {
				t.Fatalf("record = %+v", s)
			}
		})
	}
}

// Without the adopt pass lock, retention deletes nothing and the cleanup
// refuses the stage.
func TestDemoRetentionWithoutTheLockDeletesNothing(t *testing.T) {
	b := newRetentionBox(t, "")
	app := demoAppName("red")
	b.addDemo("red", true)
	for i := 1; i <= 4; i++ {
		b.ship("shop", app, demoVer(i))
		b.pass(b.retention(i < 4), true)
	}
	// The fourth pass had no lock: its cleanup refused v4's stage.
	if rt := b.route("red"); rt.Version != demoVer(3) {
		t.Fatalf("a stage ran without the lock: route at %q", rt.Version)
	}
	got := b.outputs("shop", app)
	if !sameSet(got, []string{demoVer(2), demoVer(3)}) {
		t.Fatalf("store = %v", got)
	}
	b.retention(false).run(context.Background())
	if again := b.outputs("shop", app); !slices.Equal(again, got) {
		t.Fatalf("an unlocked run deleted: %v -> %v", got, again)
	}
}

// A failed run (no lock), then another (an unreadable source), deletes
// nothing and reports a backlog that keeps its start; the next good run
// clears it.
func TestDemoRetentionBacklogAcrossFailedRuns(t *testing.T) {
	b := newRetentionBox(t, "")
	app := demoAppName("red")
	b.addDemo("red", true)
	// Four builds staged, v4 adopted over v3: v1 and v2 are beyond the bound.
	b.adoptedAt("red", 4, 3, 4)
	start := b.clock
	b.retention(false).run(context.Background())
	if s := b.status(); s.Backlog != 2 || !s.BacklogSince.Equal(start) {
		t.Fatalf("after the lock-less run: %+v", s)
	}
	b.clock = b.clock.Add(25 * time.Hour)
	r := b.retention(true)
	r.rootPins = release.PinSourceFunc(func(context.Context, string) (release.StagedPaths, error) { return nil, os.ErrPermission })
	r.run(context.Background())
	if s := b.status(); s.Backlog != 2 || !s.BacklogSince.Equal(start) || len(b.outputs("shop", app)) != 4 {
		t.Fatalf("after the unreadable-source run: %+v, store %v", s, b.outputs("shop", app))
	}
	b.clock = b.clock.Add(time.Hour)
	b.retention(true).run(context.Background())
	if s := b.status(); s.Backlog != 0 || !s.BacklogSince.IsZero() || s.Reason != "" {
		t.Fatalf("after the good run: %+v", s)
	}
	if got := b.outputs("shop", app); !sameSet(got, []string{demoVer(3), demoVer(4)}) {
		t.Fatalf("store = %v", got)
	}
}

// Three jobs for one demo each stage an output that is never adopted (the
// restart fails, so settlement fails). Before each next stage the previous
// leftover goes, so the store holds the pins plus at most one unadopted
// output after every step. A cleanup that cannot read a pin source refuses
// the stage and deletes nothing.
func TestDemoRetentionFailedOutputsDoNotAccumulate(t *testing.T) {
	b := newRetentionBox(t, "")
	app := demoAppName("red")
	b.addDemo("red", false)
	b.restart = func(string) error { return nil }
	b.ship("shop", app, demoVer(1))
	b.pass(b.retention(true), false)
	b.restart = func(string) error { return errors.New("did not come up") }
	for job := 2; job <= 4; job++ {
		b.ship("shop", app, demoVer(job))
		b.pass(b.retention(true), false)
		rt := b.route("red")
		got := b.outputs("shop", app)
		routes, err := b.reg.List()
		if err != nil {
			t.Fatal(err)
		}
		pins, _, _, err := b.retention(true).pinSet(context.Background(), routes, true)
		if err != nil {
			t.Fatal(err)
		}
		var loose []string
		for _, v := range got {
			if !pinned(pins, b.opt, demoOutput{demoAppKey: demoAppKey{"shop", app}, version: v}) {
				loose = append(loose, v)
			}
		}
		if rt.Version != demoVer(1) || len(loose) > 1 || !slices.Contains(got, demoVer(job)) {
			t.Fatalf("job %d: route %q, store %v (unadopted and unpinned %v)", job, rt.Version, got, loose)
		}
	}
	before := b.outputs("shop", app)
	r := b.retention(true)
	r.rootPins = release.PinSourceFunc(func(context.Context, string) (release.StagedPaths, error) { return nil, os.ErrPermission })
	b.ship("shop", app, demoVer(5))
	b.pass(r, false)
	if got := b.outputs("shop", app); !slices.Equal(got, before) {
		t.Fatalf("an unreadable pin source: store %v -> %v (want the stage refused and nothing deleted)", before, got)
	}
}

// The cleanup and retention touch only demo apps of this box's demo
// account, and nothing at all on a box that is not a demo box.
func TestDemoRetentionLeavesNonDemoBoxesAndAppsAlone(t *testing.T) {
	b := newRetentionBox(t, "")
	app := demoAppName("red")
	b.addDemo("red", true)
	for i := 1; i <= 4; i++ {
		b.ship("shop", app, demoVer(i))
		r := b.retention(true)
		r.box = demo.Config{}
		b.pass(r, true)
	}
	if got := b.outputs("shop", app); len(got) != 4 {
		t.Fatalf("a box that is not a demo box ran retention: %v", got)
	}
	if _, err := b.record.Read(demoRetentionRecord); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a non-demo box wrote the record: %v", err)
	}
}

// adoptedAt stages builds 1..staged of name's app and leaves the demo at
// live (adopted through its live link, the row naming live and prev), as
// a box would after those updates: the builds below prev are beyond the
// bound, and those above live were never adopted.
func (b *retentionBox) adoptedAt(name string, staged, prev, live int) {
	b.t.Helper()
	app := demoAppName(name)
	for i := 1; i <= staged; i++ {
		if err := release.StageArtifact(b.opt, retentionDemo.Account, demoVer(i), app, []byte("build "+demoVer(i))); err != nil {
			b.t.Fatal(err)
		}
	}
	if err := b.reg.SetVersions(demoHost(name), demoVer(live), demoVer(prev)); err != nil {
		b.t.Fatal(err)
	}
	for _, v := range []int{prev, live} {
		if err := release.PointLive(context.Background(), nil, b.opt, demoHost(name), retentionDemo.Account, demoVer(v), app); err != nil {
			b.t.Fatal(err)
		}
	}
}

// forgedLister is the registry with rows the service could write: a forged
// row replaces the real row of its host, or is added. Retention must read
// them as protection only.
type forgedLister struct {
	reg  routeLister
	rows []registry.Route
}

func (f forgedLister) List() ([]registry.Route, error) {
	rows, err := f.reg.List()
	added := slices.Clone(f.rows)
	for i, rt := range rows {
		for j, forged := range added {
			if forged.Host == rt.Host {
				rows[i] = forged
				added = slices.Delete(added, j, j+1)
				break
			}
		}
	}
	return append(rows, added...), err
}

// Registry rows are service-owned, so they may only add protection (Astra
// round 1 P1-2). What makes an output eligible is root's: the box's demo
// account from host.env and a tmp-demo- name it lists in its own store.
// A malformed descriptor, a second row running the app as something other
// than a demo, and a name that climbs out of the store select nothing.
func TestDemoRetentionRegistryRowsOnlyAddProtection(t *testing.T) {
	cases := []struct {
		name  string
		forge func(b *retentionBox) []registry.Route
		kept  bool
	}{
		{"valid demo row", func(b *retentionBox) []registry.Route { return nil }, false},
		{"malformed descriptor", func(b *retentionBox) []registry.Route {
			rt := b.route("red")
			rt.DemoID = "not-a-demo-id"
			return []registry.Route{rt}
		}, true},
		{"conflicting non-demo row", func(b *retentionBox) []registry.Route {
			rt := b.demoRow("red", true)
			rt.Host, rt.Socket = "shop.example.org", provision.NestedSocket("shop.example.org")
			rt.DemoID, rt.DemoHost, rt.DemoLifetime, rt.DemoExpiresAt = "", "", "", 0
			return []registry.Route{rt}
		}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := newRetentionBox(t, "")
			b.addDemo("red", true)
			b.adoptedAt("red", 4, 3, 4)
			if rows := c.forge(b); rows != nil {
				b.lister = forgedLister{reg: b.reg, rows: rows}
			}
			res := b.retention(true).run(context.Background())
			got := b.outputs("shop", demoAppName("red"))
			if c.kept && len(got) != 4 {
				t.Fatalf("a registry row made builds eligible: store %v (%+v)", got, res)
			}
			if !c.kept {
				if !sameSet(got, []string{demoVer(3), demoVer(4)}) {
					t.Fatalf("control: store %v, want v3 and v4 (%+v)", got, res)
				}
				return
			}
			// The app is held, not pinned: what it keeps beyond the bound is
			// backlog, the record names it and why, and its next stages are
			// refused, so successive updates do not grow the store.
			if s := b.status(); s.Backlog != 2 || !strings.Contains(s.Reason, demoAppName("red")) || s.BacklogSince.IsZero() {
				t.Fatalf("held app's record %+v", s)
			}
			for i := 5; i <= 7; i++ {
				b.ship("shop", demoAppName("red"), demoVer(i))
				b.pass(b.retention(true), false)
				if v, got := b.route("red").Version, b.outputs("shop", demoAppName("red")); v != demoVer(4) || len(got) != 4 {
					t.Fatalf("update %d of a held app: route %q, store %v (want the stage refused)", i, v, got)
				}
				if s := b.status(); s.Backlog != 2 || !strings.Contains(s.Reason, demoAppName("red")) {
					t.Fatalf("update %d: record %+v", i, s)
				}
			}
		})
	}
}

// A demo-marked row whose app climbs out of the version store makes root
// neither read nor count nor remove anything outside it: names come from
// root's listing of its own store, validated before any use.
func TestDemoRetentionTraversalNameReachesNothingOutsideTheStore(t *testing.T) {
	b := newRetentionBox(t, "")
	b.addDemo("red", true)
	b.adoptedAt("red", 4, 3, 4)
	outside := filepath.Join(b.opt, "outside")
	if err := os.WriteFile(outside, []byte("not a build"), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := b.demoRow("red", true)
	rt.Host, rt.DemoHost = "climb."+retentionDemo.Domain, "climb."+retentionDemo.Domain
	rt.App = demo.AppPrefix + "x/../../../../outside"
	rt.Version = demoVer(99)
	b.lister = forgedLister{reg: b.reg, rows: []registry.Route{rt}}
	r := b.retention(true)
	var removed []string
	r.onRemove = func(p string) { removed = append(removed, p) }
	res := r.run(context.Background())
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("the file outside the store: %v", err)
	}
	for _, p := range removed {
		if rel, err := filepath.Rel(filepath.Join(b.opt, "versions"), p); err != nil || strings.HasPrefix(rel, "..") {
			t.Fatalf("a removal outside the store: %s", p)
		}
	}
	if res.err != nil || res.outputs != 2 {
		t.Fatalf("retention counted or tried something outside the store: %+v", res)
	}
	if got := b.outputs("shop", demoAppName("red")); !sameSet(got, []string{demoVer(3), demoVer(4)}) {
		t.Fatalf("store %v", got)
	}
}

// The ops account keeps the pre-accounts layout (<ver>/<app>), shared with
// every ops app, and the console never places demos there. A demo box
// configured with it refuses loudly: every demo stage is refused and the
// retention record says why. Nothing is skipped silently.
func TestDemoRetentionRefusesADemoAccountOnTheOpsLayout(t *testing.T) {
	b := newRetentionBox(t, "")
	app := demoAppName("red")
	rt := b.demoRow("red", true)
	rt.Account = release.OpsAccount
	if err := b.reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	b.ship(release.OpsAccount, app, demoVer(1))
	// Already staged with the release's bytes: the pass would reuse it, not
	// write it, so the refusal must come before reuse.
	if err := release.StageArtifact(b.opt, release.OpsAccount, demoVer(1), app, []byte(app+" build "+demoVer(1))); err != nil {
		t.Fatal(err)
	}
	r := b.retention(true)
	r.box.Account = release.OpsAccount
	b.pass(r, false)
	if v := b.route("red").Version; v != "" {
		t.Fatalf("a demo build was adopted on the ops layout: route at %q", v)
	}
	err := r.beforeStage(context.Background(), release.VersionPath(b.opt, release.OpsAccount, demoVer(2), app))
	if err == nil || !strings.Contains(err.Error(), "ops account") {
		t.Fatalf("beforeStage = %v, want a refusal naming the ops account", err)
	}
	res := r.run(context.Background())
	if res.err == nil || !strings.Contains(b.status().Reason, "ops account") {
		t.Fatalf("retention did not refuse: %+v, record %+v", res, b.status())
	}
}

// A box upgraded with failed outputs already piled up: retention keeps the
// pins and the newest output never adopted, and removes the older pending
// ones under the lock. Pending names it cannot order are kept and counted
// as backlog.
func TestDemoRetentionPreExistingPendingOutputs(t *testing.T) {
	t.Run("ordered", func(t *testing.T) {
		b := newRetentionBox(t, "")
		b.addDemo("red", true)
		b.adoptedAt("red", 6, 2, 3)
		res := b.retention(true).run(context.Background())
		if got := b.outputs("shop", demoAppName("red")); !sameSet(got, []string{demoVer(2), demoVer(3), demoVer(6)}) {
			t.Fatalf("store %v, want the pins v2 and v3 and the newest pending v6 (%+v)", got, res)
		}
		if s := b.status(); s.Backlog != 0 || s.Outputs != 3 {
			t.Fatalf("record %+v", s)
		}
	})
	t.Run("unordered", func(t *testing.T) {
		b := newRetentionBox(t, "")
		b.addDemo("red", true)
		b.adoptedAt("red", 3, 2, 3)
		for _, v := range []string{"v8-custom", "v9-custom"} {
			if err := release.StageArtifact(b.opt, "shop", v, demoAppName("red"), []byte("build")); err != nil {
				t.Fatal(err)
			}
		}
		b.retention(true).run(context.Background())
		if got := b.outputs("shop", demoAppName("red")); !sameSet(got, []string{demoVer(2), demoVer(3), "v8-custom", "v9-custom"}) {
			t.Fatalf("store %v", got)
		}
		if s := b.status(); s.Backlog != 1 || s.BacklogSince.IsZero() {
			t.Fatalf("record %+v, want one pending output reported beyond the bound", s)
		}
	})
}

// BoxPins reports another app's unreadable settings references with the
// pins it did read (IncompleteRefsError). Retention keeps those pins and
// holds only the apps the error covers: another app's bad column does not
// stop the demo's retention; the demo's own stops its retention and
// refuses its next stage.
func TestDemoRetentionIncompleteReferencesStopOnlyTheirApp(t *testing.T) {
	manual, err := json.Marshal(release.UpdateSettings{Updates: release.UpdatesManual})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("another app", func(t *testing.T) {
		b := newRetentionBox(t, "")
		b.addDemo("red", true)
		b.addDemo("blue", true)
		b.adoptedAt("red", 4, 3, 4)
		if err := b.reg.Upsert(registry.Route{Host: "blog.example.org", Kind: "instance", Account: "other", App: "blog", Channel: "edge", Status: "ready"}); err != nil {
			t.Fatal(err)
		}
		for _, host := range []string{"blog.example.org", demoHost("blue")} {
			if err := b.reg.SetUpdateSettings(host, string(manual)); err != nil {
				t.Fatal(err)
			}
		}
		res := b.retention(true).run(context.Background())
		if got := b.outputs("shop", demoAppName("red")); !sameSet(got, []string{demoVer(3), demoVer(4)}) {
			t.Fatalf("another app's references stopped the demo's retention: store %v (%+v)", got, res)
		}
	})
	t.Run("its own", func(t *testing.T) {
		b := newRetentionBox(t, "")
		b.addDemo("red", true)
		b.adoptedAt("red", 4, 3, 4)
		if err := b.reg.SetUpdateSettings(demoHost("red"), string(manual)); err != nil {
			t.Fatal(err)
		}
		r := b.retention(true)
		res := r.run(context.Background())
		if got := b.outputs("shop", demoAppName("red")); len(got) != 4 {
			t.Fatalf("the demo's own unread references deleted builds: %v", got)
		}
		if s := b.status(); res.err == nil || s.Backlog != 2 || s.Reason == "" {
			t.Fatalf("result %+v, record %+v", res, s)
		}
		if err := r.beforeStage(context.Background(), release.VersionPath(b.opt, "shop", demoVer(5), demoAppName("red"))); err == nil {
			t.Fatal("the demo's next stage was not refused")
		}
	})
}

// The composition runAdoptUnderRootRelease uses: no retention on the narrow
// passes, locked only when the pass lock was taken, hourly unless
// -stage-only.
func TestAdoptPassRetentionFollowsTheModeAndTheLock(t *testing.T) {
	b := newRetentionBox(t, "")
	built := 0
	build := func(locked bool) *demoRetention { built++; return b.retention(locked) }
	lockErr := errors.New("lock file unavailable")
	for _, c := range []struct {
		name                            string
		configOnly, restartOnly, stage  bool
		lockErr                         error
		wantNil, wantLocked, wantHourly bool
	}{
		{name: "normal", wantLocked: true, wantHourly: true},
		{name: "stage-only", stage: true, wantLocked: true},
		{name: "lock failure", lockErr: lockErr, wantHourly: true},
		{name: "config-only", configOnly: true, wantNil: true},
		{name: "restart-only", restartOnly: true, wantNil: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			built = 0
			r, hourly := adoptPassRetention(c.configOnly, c.restartOnly, c.stage, c.lockErr, build)
			if c.wantNil {
				if r != nil || built != 0 {
					t.Fatalf("a narrow pass built retention: %v (%d)", r, built)
				}
				return
			}
			if r == nil || r.locked != c.wantLocked || hourly != c.wantHourly {
				t.Fatalf("retention %+v hourly %v", r, hourly)
			}
		})
	}
	// Without the lock it deletes nothing and refuses a demo stage.
	b.addDemo("red", true)
	b.adoptedAt("red", 4, 3, 4)
	r, _ := adoptPassRetention(false, false, false, lockErr, build)
	r.run(context.Background())
	if got := b.outputs("shop", demoAppName("red")); len(got) != 4 {
		t.Fatalf("retention without the lock deleted: %v", got)
	}
	if err := r.beforeStage(context.Background(), release.VersionPath(b.opt, "shop", demoVer(5), demoAppName("red"))); err == nil {
		t.Fatal("a stage without the lock was not refused")
	}
}

// The production orchestration (adoptPassAround around a real
// release.Pass) gates every demo adoption on the adopt pass lock before
// release processing reaches the output: the next build already staged
// with the release's bytes (reuse) or with other bytes (restage) is not
// adopted without the lock, and is with it. A -config-only or
// -restart-only composition builds no retention, so its pass is the plain
// release pass, as before (and production returns before it anyway).
func TestAdoptPassAroundGatesDemoAdoptionOnTheLock(t *testing.T) {
	app := demoAppName("red")
	lockErr := errors.New("lock file unavailable")
	release2 := []byte(app + " build " + demoVer(2))
	for _, c := range []struct {
		name                    string
		staged                  []byte
		configOnly, restartOnly bool
		lockErr                 error
		want                    string
	}{
		{name: "reuse without the lock", staged: release2, lockErr: lockErr, want: demoVer(1)},
		{name: "restage without the lock", staged: []byte("other bytes"), lockErr: lockErr, want: demoVer(1)},
		{name: "reuse with the lock", staged: release2, want: demoVer(2)},
		{name: "restage with the lock", staged: []byte("other bytes"), want: demoVer(2)},
		{name: "config-only", staged: release2, configOnly: true, lockErr: lockErr, want: demoVer(2)},
		{name: "restart-only", staged: release2, restartOnly: true, lockErr: lockErr, want: demoVer(2)},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newRetentionBox(t, "")
			b.addDemo("red", true)
			b.ship("shop", app, demoVer(1))
			b.pass(b.retention(true), true)
			b.ship("shop", app, demoVer(2))
			if err := release.StageArtifact(b.opt, "shop", demoVer(2), app, c.staged); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			err := adoptPassAround(ctx, c.configOnly, c.restartOnly, false, c.lockErr, b.retention, func(demo ...release.PassOption) error {
				return release.Pass(ctx, b.reg, b.store, b.pub, b.opt, b.restart, append([]release.PassOption{release.BakeDir(b.data)}, demo...)...)
			})()
			if err != nil {
				t.Fatal(err)
			}
			if v := b.route("red").Version; v != c.want {
				t.Fatalf("route at %q, want %q", v, c.want)
			}
			if got := b.outputs("shop", app); !slices.Contains(got, demoVer(2)) {
				t.Fatalf("v2's output is gone: %v", got)
			}
		})
	}
}

// A box whose host.env says it is a demo box but whose demo settings do not
// validate adopts no demo build at all: it cannot tell which are its demo
// outputs, so it neither bounds nor protects them.
func TestAdoptPassAroundRefusesDemoBuildsOnAMisconfiguredDemoBox(t *testing.T) {
	b := newRetentionBox(t, "")
	app := demoAppName("red")
	b.addDemo("red", true)
	b.ship("shop", app, demoVer(1))
	if err := release.StageArtifact(b.opt, "shop", demoVer(1), app, []byte(app+" build "+demoVer(1))); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	build := func(locked bool) *demoRetention {
		r := b.retention(locked)
		r.box, r.boxErr = demo.Config{}, demo.ErrConfig
		return r
	}
	if err := adoptPassAround(ctx, false, false, false, nil, build, func(demo ...release.PassOption) error {
		return release.Pass(ctx, b.reg, b.store, b.pub, b.opt, b.restart, append([]release.PassOption{release.BakeDir(b.data)}, demo...)...)
	})(); err != nil {
		t.Fatal(err)
	}
	if v := b.route("red").Version; v != "" {
		t.Fatalf("a misconfigured demo box adopted a demo build: %q", v)
	}
}

// Backlog is an accounting invariant, not a by-product of deletion: every
// output an app keeps above its bound (8 plus what generations reserve)
// counts, however it is pinned. Twelve outputs, the real row pinning the
// newest, three conflicting non-demo rows pinning the nine oldest through
// their Version, PrevVersion and GoodVersion: all twelve stay, the app is
// held and its stage refused, and the backlog is the four above the bound.
func TestDemoRetentionBacklogCountsAHeldAppsPinnedExcess(t *testing.T) {
	b := newRetentionBox(t, "")
	app := demoAppName("red")
	b.addDemo("red", true)
	b.adoptedAt("red", 12, 11, 12)
	var rows []registry.Route
	for i, host := range []string{"a.example.org", "b.example.org", "c.example.org"} {
		rt := b.demoRow("red", true)
		rt.Host, rt.Socket = host, provision.NestedSocket(host)
		rt.DemoID, rt.DemoHost, rt.DemoLifetime, rt.DemoExpiresAt = "", "", "", 0
		rt.Version, rt.PrevVersion, rt.GoodVersion = demoVer(3*i+1), demoVer(3*i+2), demoVer(3*i+3)
		rows = append(rows, rt)
	}
	b.lister = forgedLister{reg: b.reg, rows: rows}
	r := b.retention(true)
	r.run(context.Background())
	if got := b.outputs("shop", app); len(got) != 12 {
		t.Fatalf("store %v, want all twelve kept", got)
	}
	if s := b.status(); s.Backlog != 4 || s.BacklogSince.IsZero() || !strings.Contains(s.Reason, app) {
		t.Fatalf("record %+v, want backlog 4 (twelve kept, bound eight) and the hold named", s)
	}
	if err := r.beforeStage(context.Background(), release.VersionPath(b.opt, "shop", demoVer(13), app)); err == nil {
		t.Fatal("the held app's next stage was not refused")
	}
	published, err := readDemoBuilds(func() (rootstate.Store, error) { return b.record, nil })
	if want := []string{app + ": " + heldByRow}; err != nil || published.Backlog != 4 || !slices.Equal(published.Held, want) {
		t.Fatalf("published %+v (%v), want backlog 4 and held %v", published, err, want)
	}
}

// The accounting invariant, as a guard: whatever pins, holds, pending
// state and reservations the outputs carry, and whichever removals fail,
// the backlog is at least every app's kept outputs above its bound
// (demoOutputBound plus its reserved ones), and at least what retention
// should have removed and kept.
func TestDemoBacklogCoversEveryOutputAboveTheBound(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	sawOver := 0
	for trial := 0; trial < 2000; trial++ {
		var outs []demoOutput
		for app := 0; app < 3; app++ {
			n := rng.IntN(24)
			for v := 1; v <= n; v++ {
				o := demoOutput{demoAppKey: demoAppKey{"shop", fmt.Sprintf("app%d", app)}, version: demoVer(v)}
				o.pinned, o.inFlight, o.reserved = rng.IntN(2) == 0, rng.IntN(3) == 0, rng.IntN(5) == 0
				if rng.IntN(4) == 0 {
					o.held = heldByRow
				}
				outs = append(outs, o)
			}
		}
		remove, unremoved := planRemovals(outs)
		gone := map[int]bool{}
		for _, i := range remove {
			if rng.IntN(4) == 0 {
				unremoved[outs[i].app]++ // a removal that failed
				continue
			}
			gone[i] = true
		}
		var kept []demoOutput
		count, reserved := map[string]int{}, map[string]int{}
		for i, o := range outs {
			if gone[i] {
				continue
			}
			kept = append(kept, o)
			count[o.app]++
			if o.reserved {
				reserved[o.app]++
			}
		}
		backlog := demoBacklog(kept, unremoved)
		over, owed := 0, 0
		for app, n := range count {
			over += max(n-demoOutputBound-reserved[app], 0)
		}
		for _, n := range unremoved {
			owed += n
		}
		if over > 0 {
			sawOver++
		}
		if backlog < over || backlog < owed {
			t.Fatalf("trial %d: backlog %d, but %d outputs are above the bound and %d were not removed", trial, backlog, over, owed)
		}
		for i := range outs {
			if gone[i] && (outs[i].pinned || outs[i].held != "") {
				t.Fatalf("trial %d: removed a pinned or held output %+v", trial, outs[i])
			}
		}
	}
	if sawOver < 100 {
		t.Fatalf("only %d trials kept an app above its bound; the guard needs many", sawOver)
	}
}
