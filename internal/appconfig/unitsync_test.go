package appconfig

import (
	"context"
	"crypto/ecdh"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// fakeUnits is the UnitOps seam with everything recorded: what was probed,
// reloaded and restarted, and what the probe answers.
type fakeUnits struct {
	anchor string // the faked filesystem root the trusted reader walks from
	root   string
	base   string
	decl   string // the named-units.json this pass reads
	states map[string]UnitState
	// onProbe, when set, runs after each probe with its ordinal (1 for the
	// rail probe, 2 for the post-reload probe): the hook a mid-pass
	// witness changes the declaration file from.
	onProbe func(call int)
	// declared accumulates stampDeclared's entries.
	declared   []Declaration
	probeErr   error
	reloadErr  error
	restartErr map[string]error
	lockErr    error
	probed     [][]string
	reloads    int
	restarted  []string
}

func newFakeUnits(t *testing.T) *fakeUnits {
	t.Helper()
	// The anchor as provisioning leaves "/": 0755 (t.TempDir follows the
	// umask, and a group-writable anchor is rightly refused).
	anchor := t.TempDir()
	if err := os.Chmod(anchor, 0o755); err != nil {
		t.Fatal(err)
	}
	f := &fakeUnits{anchor: anchor, root: filepath.Join(anchor, "systemd", "system"), base: filepath.Join(anchor, "carlos", "units"),
		decl: filepath.Join(anchor, "carlos", "named-units.json"), states: map[string]UnitState{}, restartErr: map[string]error{}}
	// The directories as provisioning makes them: 0755, owned by the
	// owner of the anchor (root in production, the test user here).
	for _, d := range []string{f.root, f.base} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// declare writes the declaration file as root would at provisioning, in
// the shape the release path reads (internal/host/proofnamed.go): one
// entry per host/account/app/unit, with the fields this reader ignores
// (addr, health) present on the first so the shape is the one on main.
func (f *fakeUnits) declare(t *testing.T, entries ...Declaration) {
	t.Helper()
	f.declRaw(t, declarationsJSON(entries...))
}

func declarationsJSON(entries ...Declaration) string {
	var b strings.Builder
	b.WriteString(`{"schema":1,"units":[`)
	for i, e := range entries {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"host":%q,"app":%q,"unit":%q`, e.Host, e.App, e.Unit)
		if e.Account != "" {
			fmt.Fprintf(&b, `,"account":%q`, e.Account)
		}
		if i == 0 {
			b.WriteString(`,"addr":"127.0.0.1:8451","health":{"path":"/ready"}`)
		}
		b.WriteString("}")
	}
	b.WriteString("]}")
	return b.String()
}

func (f *fakeUnits) declRaw(t *testing.T, body string) {
	t.Helper()
	if err := os.WriteFile(f.decl, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeUnits) undeclare(t *testing.T) {
	t.Helper()
	if err := os.Remove(f.decl); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

// loaded answers the probe for a healthy unit whose effective env list is
// exactly carlos's two files, the base file then the bundle — the steady
// state after a successful pass (console config design §4.1).
func (f *fakeUnits) loaded(unit, envDir, host string) {
	f.states[unit] = UnitState{ID: unit, LoadState: "loaded", EnvFiles: []string{baseEnvPath(f.base, unit), filepath.Join(envDir, host+".env")}}
}

// writeBase writes the unit's base file as root would at provisioning.
func (f *fakeUnits) writeBase(t *testing.T, unit, body string) {
	t.Helper()
	if err := os.WriteFile(baseEnvPath(f.base, unit), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeUnits) ops() *UnitOps {
	return &UnitOps{
		DropInRoot:     f.root,
		BaseEnvDir:     f.base,
		NamedUnitsPath: f.decl,
		trustedRoot:    f.anchor,
		Lock: func() (func(), error) {
			if f.lockErr != nil {
				return nil, f.lockErr
			}
			return func() {}, nil
		},
		Probe: func(units []string) (map[string]UnitState, error) {
			f.probed = append(f.probed, append([]string(nil), units...))
			if f.onProbe != nil {
				f.onProbe(len(f.probed))
			}
			if f.probeErr != nil {
				return nil, f.probeErr
			}
			out := map[string]UnitState{}
			for _, u := range units {
				if st, ok := f.states[u]; ok {
					out[u] = st
				} else {
					out[u] = UnitState{ID: u, LoadState: "not-found"}
				}
			}
			return out, nil
		},
		Reload: func() error { f.reloads++; return f.reloadErr },
		Restart: func(unit string) error {
			f.restarted = append(f.restarted, unit)
			return f.restartErr[unit]
		},
	}
}

// unitKit: a store with one configured app "relay" (LOG_LEVEL=debug), a
// registry, an env dir and the secrets key.
func unitKit(t *testing.T) (ctx context.Context, s release.Store, reg *registry.Registry, envDir string, priv *ecdh.PrivateKey) {
	t.Helper()
	s = release.NewDirStore(t.TempDir())
	ctx = context.Background()
	reg = testRegistry(t)
	envDir = t.TempDir()
	p, _, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	priv, err = ParsePrivateKey(p, "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	if err := SetEnv(ctx, s, "bab", "relay", map[string]string{"LOG_LEVEL": "debug"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	return
}

func upsertStamped(t *testing.T, reg *registry.Registry, host, unit string, mut func(*registry.Route)) {
	t.Helper()
	rt := registry.Route{Host: host, Kind: "instance", App: "relay", Account: "bab",
		Status: "ready", Addr: "127.0.0.1:8451", Unit: unit}
	if mut != nil {
		mut(&rt)
	}
	if err := reg.Upsert(rt); err != nil {
		t.Fatalf("Upsert %s: %v", host, err)
	}
}

// stampDeclared upserts a stamped route AND declares it (bab/relay), the
// state every delivery test needs; a test of the declaration itself uses
// upsertStamped alone. Each call rewrites the declaration file with every
// host declared so far.
func stampDeclared(t *testing.T, f *fakeUnits, reg *registry.Registry, host, unit string, mut func(*registry.Route)) {
	t.Helper()
	upsertStamped(t, reg, host, unit, mut)
	f.declared = append(f.declared, Declaration{Host: host, Account: "bab", App: "relay", Unit: unit})
	f.declare(t, f.declared...)
}

func noHostRestart(t *testing.T) func(string) error {
	return func(h string) error {
		t.Fatalf("host-keyed restart called for %s; a stamped route restarts by unit", h)
		return nil
	}
}

func TestSyncUnitsPreparesAStampedRoute(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.states["relay.service"] = UnitState{ID: "relay.service", LoadState: "loaded"}
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)

	if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, noHostRestart(t), nil, f.ops()); err != nil {
		t.Fatalf("SyncUnits: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(envDir, "relay.example.com.env"))
	if err != nil || string(got) != "LOG_LEVEL=debug\nCARLOS_PURGE=header\n" {
		t.Fatalf("env file = %q, %v", got, err)
	}
	cur, exists, marked, _ := readDropIn(f.ops(), "relay.service")
	if !exists || !marked || string(cur) != string(renderDropIn(envDir, f.base, "relay.service", "relay.example.com")) {
		t.Fatalf("drop-in exists=%v marked=%v body=%q", exists, marked, cur)
	}
	if len(f.probed) < 1 || strings.Join(f.probed[0], ",") != "relay.service" {
		t.Fatalf("probed = %v, want [[relay.service]] first", f.probed)
	}
}

func TestSyncUnitsWithNilOpsSkipsStampedRoutes(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	upsertStamped(t, reg, "relay.example.com", "relay.service", nil)
	out := captureStdout(t, func() {
		if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, noHostRestart(t), nil, nil); err != nil {
			t.Fatalf("SyncUnits: %v", err)
		}
	})
	if _, err := os.Stat(filepath.Join(envDir, "relay.example.com.env")); !os.IsNotExist(err) {
		t.Fatal("a pass with no unit ops must not render for a stamped route")
	}
	if !strings.Contains(out, "relay.example.com") || !strings.Contains(out, "no unit ops") {
		t.Fatalf("expected a skip line naming the host, got %q", out)
	}
}

func TestSyncUnitsDoesNothingWithoutTheLock(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.lockErr = errors.New("held elsewhere")
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	if err := reg.Upsert(registry.Route{Host: "km.example.com", Kind: "instance", App: "relay", Account: "bab",
		Status: "ready", Backing: registry.BackingUnit}); err != nil {
		t.Fatal(err)
	}
	restarted := 0
	if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, func(string) error { restarted++; return nil }, nil, f.ops()); err != nil {
		t.Fatalf("SyncUnits: %v", err)
	}
	ents, _ := os.ReadDir(envDir)
	if len(ents) != 0 || restarted != 0 || len(f.probed) != 0 {
		t.Fatalf("a pass that cannot lock must touch nothing: files=%d restarts=%d probes=%d", len(ents), restarted, len(f.probed))
	}
}

func TestSyncUnitsRefusesBadShapesNamesAndHosts(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	for _, u := range []string{"sock.service", "hib.service", "carlos-app@.service", "carlos-.service", "alias.service", "gone.service"} {
		f.states[u] = UnitState{ID: u, LoadState: "loaded"}
	}
	f.states["alias.service"] = UnitState{ID: "real.service", LoadState: "loaded"}
	f.states["gone.service"] = UnitState{ID: "gone.service", LoadState: "not-found"}
	stampDeclared(t, f, reg, "sock.example.com", "sock.service", func(r *registry.Route) { r.Socket = "/run/x.sock"; r.Addr = "" })
	stampDeclared(t, f, reg, "hib.example.com", "hib.service", func(r *registry.Route) { r.Hibernate = true })
	stampDeclared(t, f, reg, "tmpl.example.com", "carlos-app@.service", nil)
	stampDeclared(t, f, reg, "pref.example.com", "carlos-.service", nil)
	stampDeclared(t, f, reg, "alias.example.com", "alias.service", nil)
	stampDeclared(t, f, reg, "gone.example.com", "gone.service", nil)

	out := captureStdout(t, func() {
		if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, noHostRestart(t), nil, f.ops()); err != nil {
			t.Fatalf("SyncUnits: %v", err)
		}
	})
	ents, _ := os.ReadDir(envDir)
	if len(ents) != 0 {
		t.Fatalf("refused routes must render nothing, got %v", ents)
	}
	if dirs, _ := os.ReadDir(f.root); len(dirs) != 0 {
		t.Fatalf("refused routes must get no drop-in directory, got %v", dirs)
	}
	for _, want := range []string{"sock.example.com", "hib.example.com", "tmpl.example.com", "pref.example.com",
		"alias.example.com", "real.service", "gone.example.com"} {
		if !strings.Contains(out, want) {
			t.Errorf("refusal output lacks %q:\n%s", want, out)
		}
	}
	// Only the routes that passed the shape and name rails reach the probe.
	if len(f.probed) != 1 || strings.Join(f.probed[0], ",") != "alias.service,gone.service" {
		t.Fatalf("probed = %v, want the two rail-passing units", f.probed)
	}
}

func TestSyncUnitsRefusesTwoRoutesOnOneUnit(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.states["relay.service"] = UnitState{ID: "relay.service", LoadState: "loaded"}
	stampDeclared(t, f, reg, "a.example.com", "relay.service", nil)
	upsertStamped(t, reg, "b.example.com", "relay.service", nil)
	out := captureStdout(t, func() {
		if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, noHostRestart(t), nil, f.ops()); err != nil {
			t.Fatalf("SyncUnits: %v", err)
		}
	})
	if ents, _ := os.ReadDir(envDir); len(ents) != 0 {
		t.Fatalf("neither route may be delivered, got %v", ents)
	}
	if !strings.Contains(out, "a.example.com") || !strings.Contains(out, "b.example.com") {
		t.Fatalf("both hosts must be named:\n%s", out)
	}
}

func TestSyncUnitsRefusesAnUnmarkedDropIn(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.states["relay.service"] = UnitState{ID: "relay.service", LoadState: "loaded"}
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	os.MkdirAll(dropInDir(f.root, "relay.service"), 0o755)
	foreign := []byte("[Service]\nEnvironmentFile=/x\n")
	os.WriteFile(filepath.Join(dropInDir(f.root, "relay.service"), DropInFile), foreign, 0o644)
	out := captureStdout(t, func() {
		if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, noHostRestart(t), nil, f.ops()); err != nil {
			t.Fatalf("SyncUnits: %v", err)
		}
	})
	cur, _, _, _ := readDropIn(f.ops(), "relay.service")
	if string(cur) != string(foreign) {
		t.Fatal("an unmarked file must never be replaced")
	}
	if hasPending(f.root, "relay.service") {
		t.Fatal("no marker may be written for a blocked route")
	}
	if !strings.Contains(out, "not carlos's file") {
		t.Fatalf("expected the blocked line, got %q", out)
	}
}

func TestSyncUnitsWritesMarkerBeforeFiles(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.states["relay.service"] = UnitState{ID: "relay.service", LoadState: "loaded"}
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	// Make the env dir unwritable so the env write fails after the marker.
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	os.Chmod(envDir, 0o500)
	t.Cleanup(func() { os.Chmod(envDir, 0o700) })
	out := captureStdout(t, func() {
		if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, noHostRestart(t), nil, f.ops()); err != nil {
			t.Fatalf("SyncUnits: %v", err)
		}
	})
	if !hasPending(f.root, "relay.service") {
		t.Fatal("the marker records intent before mutation and must survive a failed write")
	}
	if len(f.restarted) != 0 {
		t.Fatal("a failed preparation must not restart")
	}
	if !strings.Contains(out, "relay.example.com") {
		t.Fatalf("expected a failure line, got %q", out)
	}
}

func TestSyncUnitsCarlosAppRoutesUnchanged(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	if err := reg.Upsert(registry.Route{Host: "km.example.com", Kind: "instance", App: "relay", Account: "bab",
		Status: "ready", Backing: registry.BackingUnit}); err != nil {
		t.Fatal(err)
	}
	var restarted []string
	if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, func(h string) error { restarted = append(restarted, h); return nil }, nil, f.ops()); err != nil {
		t.Fatalf("SyncUnits: %v", err)
	}
	if len(restarted) != 1 || restarted[0] != "km.example.com" {
		t.Fatalf("restarted = %v, want [km.example.com]", restarted)
	}
	if len(f.probed) != 0 || len(f.restarted) != 0 {
		t.Fatal("a carlos-app@ route must not touch the unit ops")
	}
}

// syncOnce runs one pass and returns its output.
func syncOnce(t *testing.T, ctx context.Context, reg *registry.Registry, s release.Store, priv *ecdh.PrivateKey, envDir string, f *fakeUnits) string {
	t.Helper()
	return captureStdout(t, func() {
		if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, noHostRestart(t), nil, f.ops()); err != nil {
			t.Fatalf("SyncUnits: %v", err)
		}
	})
}

func TestSyncUnitsReloadsVerifiesRestartsAndClears(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)

	syncOnce(t, ctx, reg, s, priv, envDir, f)
	if f.reloads != 1 {
		t.Fatalf("reloads = %d, want 1", f.reloads)
	}
	if len(f.restarted) != 1 || f.restarted[0] != "relay.service" {
		t.Fatalf("restarted = %v, want [relay.service]", f.restarted)
	}
	if hasPending(f.root, "relay.service") {
		t.Fatal("marker must be cleared after a successful restart")
	}
	// Post-reload verification probes the marked unit again.
	if len(f.probed) != 2 {
		t.Fatalf("probed = %v, want the rail probe and the post-reload probe", f.probed)
	}

	// Steady state: nothing happens.
	f.reloads, f.restarted = 0, nil
	syncOnce(t, ctx, reg, s, priv, envDir, f)
	if f.reloads != 0 || len(f.restarted) != 0 {
		t.Fatalf("second pass: reloads=%d restarted=%v, want none", f.reloads, f.restarted)
	}

	// A config change marks and restarts again.
	if err := SetEnv(ctx, s, "bab", "relay", map[string]string{"LOG_LEVEL": "info"}); err != nil {
		t.Fatal(err)
	}
	syncOnce(t, ctx, reg, s, priv, envDir, f)
	if f.reloads != 1 || len(f.restarted) != 1 {
		t.Fatalf("after change: reloads=%d restarted=%v", f.reloads, f.restarted)
	}
}

func TestSyncUnitsReloadFailureKeepsMarkerAndRetries(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	f.reloadErr = errors.New("busy")
	syncOnce(t, ctx, reg, s, priv, envDir, f)
	if len(f.restarted) != 0 || !hasPending(f.root, "relay.service") {
		t.Fatalf("reload failure: restarted=%v pending=%v", f.restarted, hasPending(f.root, "relay.service"))
	}
	f.reloadErr = nil
	syncOnce(t, ctx, reg, s, priv, envDir, f)
	if len(f.restarted) != 1 || hasPending(f.root, "relay.service") {
		t.Fatalf("retry with identical bytes: restarted=%v pending=%v", f.restarted, hasPending(f.root, "relay.service"))
	}
}

func TestSyncUnitsRestartFailureKeepsMarkerAndRetries(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	f.restartErr["relay.service"] = errors.New("exit 1")
	syncOnce(t, ctx, reg, s, priv, envDir, f)
	if !hasPending(f.root, "relay.service") {
		t.Fatal("restart failure must keep the marker")
	}
	delete(f.restartErr, "relay.service")
	f.restarted = nil
	syncOnce(t, ctx, reg, s, priv, envDir, f)
	if len(f.restarted) != 1 || hasPending(f.root, "relay.service") {
		t.Fatalf("retry: restarted=%v pending=%v", f.restarted, hasPending(f.root, "relay.service"))
	}
}

func TestSyncUnitsVerificationMismatchBlocks(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	syncOnce(t, ctx, reg, s, priv, envDir, f) // delivered, cleared: the unit is carlos's now
	f.restarted = nil
	// A config change marks the unit; after the reload the effective list
	// has a legacy file first, which a later drop-in re-added. "Ends with
	// carlos's files" is not enough.
	f.states["relay.service"] = UnitState{ID: "relay.service", LoadState: "loaded",
		EnvFiles: []string{"/data/relay.example.com.config.env", baseEnvPath(f.base, "relay.service"), filepath.Join(envDir, "relay.example.com.env")}}
	if err := SetEnv(ctx, s, "bab", "relay", map[string]string{"LOG_LEVEL": "info"}); err != nil {
		t.Fatal(err)
	}
	out := syncOnce(t, ctx, reg, s, priv, envDir, f)
	if len(f.restarted) != 0 || !hasPending(f.root, "relay.service") {
		t.Fatalf("mismatch: restarted=%v pending=%v", f.restarted, hasPending(f.root, "relay.service"))
	}
	if !strings.Contains(out, "blocked") || !strings.Contains(out, "/data/relay.example.com.config.env") {
		t.Fatalf("expected a blocked line naming the actual list, got %q", out)
	}
}

func TestSyncUnitsDriftIsReportedEveryPassAndNeverRestarted(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	syncOnce(t, ctx, reg, s, priv, envDir, f) // delivered, cleared
	f.restarted, f.reloads = nil, 0
	// An operator's later drop-in took the list back.
	f.states["relay.service"] = UnitState{ID: "relay.service", LoadState: "loaded", EnvFiles: []string{"/etc/other.env"}}
	out := syncOnce(t, ctx, reg, s, priv, envDir, f)
	if len(f.restarted) != 0 || f.reloads != 0 {
		t.Fatalf("drift must not restart or reload: restarted=%v reloads=%d", f.restarted, f.reloads)
	}
	if !strings.Contains(out, "blocked") || !strings.Contains(out, "/etc/other.env") {
		t.Fatalf("expected a drift line naming the actual list, got %q", out)
	}
	if hasPending(f.root, "relay.service") {
		t.Fatal("drift writes no marker")
	}
}

func TestSyncUnitsRefusedRouteKeepsAnEarlierMarker(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	f.reloadErr = errors.New("busy")
	syncOnce(t, ctx, reg, s, priv, envDir, f) // marker left behind
	f.reloadErr = nil
	// Now the route is refused (a second route names the unit).
	upsertStamped(t, reg, "b.example.com", "relay.service", nil)
	syncOnce(t, ctx, reg, s, priv, envDir, f)
	if len(f.restarted) != 0 || !hasPending(f.root, "relay.service") {
		t.Fatalf("refused route: restarted=%v pending=%v, want no restart and the marker kept", f.restarted, hasPending(f.root, "relay.service"))
	}
}

func TestSyncUnitsUnreadableDropInKeepsMarker(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	syncOnce(t, ctx, reg, s, priv, envDir, f) // delivered, cleared

	// Make the drop-in unreadable with something other than not-exist: a
	// directory in its place. os.ReadFile on a directory errors without
	// os.IsNotExist, exactly the case readDropIn's caller must not treat
	// as "reaped".
	dropInPath := filepath.Join(dropInDir(f.root, "relay.service"), DropInFile)
	if err := os.Remove(dropInPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dropInPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writePending(f.root, "relay.service"); err != nil {
		t.Fatal(err)
	}
	f.restarted = nil
	// The route is refused this pass (a second route names the unit), so
	// the only path that could clear or keep the marker is the drop-in
	// read at the top of the loop.
	upsertStamped(t, reg, "b.example.com", "relay.service", nil)
	out := syncOnce(t, ctx, reg, s, priv, envDir, f)
	if len(f.restarted) != 0 || !hasPending(f.root, "relay.service") {
		t.Fatalf("unreadable drop-in: restarted=%v pending=%v, want no restart and the marker kept", f.restarted, hasPending(f.root, "relay.service"))
	}
	if !strings.Contains(out, "read drop-in") {
		t.Fatalf("expected a read-drop-in failure line, got %q", out)
	}
}

// Invariant A, reaping: a drop-in is removed only when no declaration
// names its unit any more, with the reload owed recorded first (codex
// R3-2). Clearing the registry stamp, or deleting the row, stops delivery
// with a reason and removes nothing.
func TestSyncUnitsReapsOnlyWhenTheDeclarationGoes(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	syncOnce(t, ctx, reg, s, priv, envDir, f)
	f.reloads, f.restarted = 0, nil

	// Clear the stamp: the drop-in stays, nothing reloads, the pass says
	// the declared unit has no deliverable route.
	if err := reg.SetUnit("relay.example.com", ""); err != nil {
		t.Fatal(err)
	}
	out := syncOnce(t, ctx, reg, s, priv, envDir, f)
	if _, exists, marked, _ := readDropIn(f.ops(), "relay.service"); !exists || !marked {
		t.Fatal("clearing the registry stamp removed a declared unit's drop-in")
	}
	if f.reloads != 0 || len(f.restarted) != 0 || hasPending(f.root, "relay.service") {
		t.Fatalf("clearing the stamp: reloads=%d restarted=%v pending=%v", f.reloads, f.restarted, hasPending(f.root, "relay.service"))
	}
	if !strings.Contains(out, "relay.service") || !strings.Contains(out, "drop-in stays") {
		t.Fatalf("expected the declared-but-unrouted line, got %q", out)
	}
	// Delete the row: the same.
	if err := reg.Delete("relay.example.com"); err != nil {
		t.Fatal(err)
	}
	out = syncOnce(t, ctx, reg, s, priv, envDir, f)
	if _, exists, _, _ := readDropIn(f.ops(), "relay.service"); !exists || f.reloads != 0 || !strings.Contains(out, "drop-in stays") {
		t.Fatalf("deleting the row: exists=%v reloads=%d out=%q", exists, f.reloads, out)
	}

	// Remove the declaration: reaped, marker first, reload owed; a failed
	// reload keeps the marker; a good one clears it without a restart.
	f.undeclare(t)
	f.reloadErr = errors.New("busy")
	syncOnce(t, ctx, reg, s, priv, envDir, f)
	if _, exists, _, _ := readDropIn(f.ops(), "relay.service"); exists {
		t.Fatal("drop-in must be removed once no declaration names the unit")
	}
	if !hasPending(f.root, "relay.service") {
		t.Fatal("the reload owed must be recorded when the reload fails")
	}
	if len(f.restarted) != 0 {
		t.Fatal("an undeclared unit is never restarted")
	}
	f.reloadErr = nil
	syncOnce(t, ctx, reg, s, priv, envDir, f)
	if hasPending(f.root, "relay.service") || len(f.restarted) != 0 {
		t.Fatalf("after a good reload: pending=%v restarted=%v", hasPending(f.root, "relay.service"), f.restarted)
	}
	if _, err := os.Stat(dropInDir(f.root, "relay.service")); err != nil {
		t.Fatal("the directory is never removed")
	}
}

// A declaration file that cannot be read is no authority to remove
// anything.
func TestSyncUnitsUnreadableDeclarationsReapNothing(t *testing.T) {
	// An invalid file and an EMPTY file alike (round 4 P2: empty is a
	// file, not absence; absence alone declares nothing).
	for name, body := range map[string]string{"not json": "not json", "empty": ""} {
		t.Run(name, func(t *testing.T) {
			ctx, s, reg, envDir, priv := unitKit(t)
			f := newFakeUnits(t)
			ensureDropInDir(f.ops(), "relay.service")
			writeDropIn(f.root, "relay.service", renderDropIn(envDir, f.base, "relay.service", "relay.example.com"))
			f.declRaw(t, body)
			out := syncOnce(t, ctx, reg, s, priv, envDir, f)
			if _, exists, _, _ := readDropIn(f.ops(), "relay.service"); !exists || !strings.Contains(out, "nothing reaped") {
				t.Fatalf("exists=%v out=%q", exists, out)
			}
		})
	}
}

func TestSyncUnitsReaperNeverRemovesUnmarkedOrSymlinked(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	os.MkdirAll(dropInDir(f.root, "foreign.service"), 0o755)
	foreign := []byte("[Service]\nEnvironmentFile=/x\n")
	os.WriteFile(filepath.Join(dropInDir(f.root, "foreign.service"), DropInFile), foreign, 0o644)
	elsewhere := t.TempDir()
	os.WriteFile(filepath.Join(elsewhere, DropInFile), renderDropIn(envDir, f.base, "linked.service", "h"), 0o644)
	os.Symlink(elsewhere, dropInDir(f.root, "linked.service"))
	// One unrelated carlos-app@ route so the route list is not empty.
	if err := reg.Upsert(registry.Route{Host: "km.example.com", Kind: "instance", App: "relay", Account: "bab",
		Status: "ready", Backing: registry.BackingUnit}); err != nil {
		t.Fatal(err)
	}
	if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, func(string) error { return nil }, nil, f.ops()); err != nil {
		t.Fatal(err)
	}
	if cur, _, _, _ := readDropIn(f.ops(), "foreign.service"); string(cur) != string(foreign) {
		t.Fatal("unmarked file touched")
	}
	if _, err := os.Stat(filepath.Join(elsewhere, DropInFile)); err != nil {
		t.Fatal("file behind a symlinked directory removed")
	}
	if f.reloads != 0 {
		t.Fatal("nothing carlos owned changed; no reload")
	}
}

func TestSyncUnitsEmptyRegistryReapsNoDeclaredDropIn(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	ensureDropInDir(f.ops(), "relay.service")
	writeDropIn(f.root, "relay.service", renderDropIn(envDir, f.base, "relay.service", "relay.example.com"))
	f.declare(t, Declaration{Host: "relay.example.com", Account: "bab", App: "relay", Unit: "relay.service"})
	if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, func(string) error { return nil }, nil, f.ops()); err != nil {
		t.Fatal(err)
	}
	if _, exists, _, _ := readDropIn(f.ops(), "relay.service"); !exists {
		t.Fatal("a declared unit's drop-in stays whatever the registry says")
	}
}

func TestSyncUnitsReStampMovesTheDropIn(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("a.service", envDir, "relay.example.com")
	f.loaded("b.service", envDir, "relay.example.com")
	stampDeclared(t, f, reg, "relay.example.com", "a.service", nil)
	syncOnce(t, ctx, reg, s, priv, envDir, f)
	if err := reg.SetUnit("relay.example.com", "b.service"); err != nil {
		t.Fatal(err)
	}
	// A re-stamp needs a declaration too (invariant A): the row alone is
	// refused, the OLD unit's drop-in survives (round 2 P1-2), and nothing
	// reloads.
	f.reloads = 0
	out := syncOnce(t, ctx, reg, s, priv, envDir, f)
	if _, exists, _, _ := readDropIn(f.ops(), "b.service"); exists || !strings.Contains(out, "registry row alone") {
		t.Fatalf("a re-stamp root cannot bind was delivered: exists=%v out=%q", exists, out)
	}
	if _, exists, marked, _ := readDropIn(f.ops(), "a.service"); !exists || !marked {
		t.Fatal("a refused re-stamp removed the old unit's drop-in")
	}
	if f.reloads != 0 || hasPending(f.root, "a.service") {
		t.Fatalf("a refused re-stamp reloaded: reloads=%d pending=%v", f.reloads, hasPending(f.root, "a.service"))
	}
	f.declare(t, Declaration{Host: "relay.example.com", Account: "bab", App: "relay", Unit: "b.service"})
	f.restarted, f.reloads = nil, 0
	// Declared for b.service now: the pass reaps a.service's drop-in (no
	// declaration names it) and, because that drop-in still named the
	// host's env file when the pass planned, refuses to rewrite the file
	// this pass (census R3-E1); the next pass delivers.
	out = syncOnce(t, ctx, reg, s, priv, envDir, f)
	if _, exists, _, _ := readDropIn(f.ops(), "a.service"); exists {
		t.Fatal("old unit's drop-in must be reaped")
	}
	if !strings.Contains(out, "still loaded by a.service's drop-in") || f.reloads != 1 || len(f.restarted) != 0 {
		t.Fatalf("first pass after the move: reloads=%d restarted=%v out=%q", f.reloads, f.restarted, out)
	}
	f.restarted = nil
	syncOnce(t, ctx, reg, s, priv, envDir, f)
	if _, exists, marked, _ := readDropIn(f.ops(), "b.service"); !exists || !marked {
		t.Fatal("new unit's drop-in must be written")
	}
	if len(f.restarted) != 1 || f.restarted[0] != "b.service" {
		t.Fatalf("restarted = %v, want [b.service] only", f.restarted)
	}
	if hasPending(f.root, "a.service") || hasPending(f.root, "b.service") {
		t.Fatal("both markers must be cleared after one good reload and restart")
	}
}

func TestEnvFilesMatch(t *testing.T) {
	base, want := "/etc/carlos/units/u.service.base.env", "/etc/carlos/apps/h.env"
	if !envFilesMatch([]string{base, want}, base, want) {
		t.Fatal("exactly the two paths in order must pass")
	}
	// One file alone, the two reversed, a third before, between or after,
	// and nothing at all: none is the list the drop-in wrote (console
	// config design §4.1: exactly these two paths, in this order).
	for _, bad := range [][]string{nil, {}, {want}, {base}, {want, base}, {"/x", base, want}, {base, "/x", want}, {base, want, "/x"}, {"/x"}} {
		if envFilesMatch(bad, base, want) {
			t.Fatalf("%v must not match", bad)
		}
	}
}

// TestSyncUnitsRefusesToResetAnUnmanagedEnvFileAway is the unmanaged-file
// guard (console config design §4.1, §11): a unit loading an environment
// file that is neither its base file nor the bundle is blocked BEFORE any
// drop-in is written, the block names the path, and it is refused every
// pass until the operator moves the values; nothing is written, reloaded
// or restarted meanwhile.
func TestSyncUnitsRefusesToResetAnUnmanagedEnvFileAway(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	// The console as provisioned by hand: a drop-in of its own naming two
	// files, one of which is also carlos's bundle path.
	f.states["console.service"] = UnitState{ID: "console.service", LoadState: "loaded",
		EnvFiles: []string{"/etc/console/hand.env", filepath.Join(envDir, "console.example.com.env")}}
	stampDeclared(t, f, reg, "console.example.com", "console.service", nil)
	for pass := 1; pass <= 2; pass++ {
		out := syncOnce(t, ctx, reg, s, priv, envDir, f)
		if !strings.Contains(out, "console.example.com") || !strings.Contains(out, "blocked") || !strings.Contains(out, "/etc/console/hand.env") {
			t.Fatalf("pass %d: expected a blocked line naming /etc/console/hand.env, got %q", pass, out)
		}
		if strings.Contains(out, "console.example.com.env)") || strings.Contains(out, "console.example.com.env,") {
			t.Fatalf("pass %d: the bundle path is one of the two managed paths and must not be named as foreign: %q", pass, out)
		}
		if ents, _ := os.ReadDir(envDir); len(ents) != 0 {
			t.Fatalf("pass %d: blocked route rendered %v", pass, ents)
		}
		if dirs, _ := os.ReadDir(f.root); len(dirs) != 0 {
			t.Fatalf("pass %d: blocked route got a drop-in directory: %v", pass, dirs)
		}
		if f.reloads != 0 || len(f.restarted) != 0 {
			t.Fatalf("pass %d: reloads=%d restarted=%v, want none", pass, f.reloads, f.restarted)
		}
	}
	// The operator moved the values into the base file and removed the
	// hand drop-in: the unit now loads exactly carlos's two paths and the
	// route converges on the next pass.
	f.writeBase(t, "console.service", "CONSOLE_DB=/data/console.db\n")
	f.loaded("console.service", envDir, "console.example.com")
	syncOnce(t, ctx, reg, s, priv, envDir, f)
	if _, exists, marked, _ := readDropIn(f.ops(), "console.service"); !exists || !marked {
		t.Fatal("drop-in not written once the unit loads only managed files")
	}
	if len(f.restarted) != 1 || f.restarted[0] != "console.service" || hasPending(f.root, "console.service") {
		t.Fatalf("after the fix: restarted=%v pending=%v", f.restarted, hasPending(f.root, "console.service"))
	}
}

// A unit whose only environment file is already carlos's bundle path (the
// SSM-era hand drop-in #114 §1 describes) or none at all is not blocked by
// the guard: both lists are made only of the two managed paths.
func TestSyncUnitsGuardAdmitsAUnitLoadingOnlyManagedPaths(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.states["a.service"] = UnitState{ID: "a.service", LoadState: "loaded", EnvFiles: []string{filepath.Join(envDir, "a.example.com.env")}}
	f.states["b.service"] = UnitState{ID: "b.service", LoadState: "loaded"}
	stampDeclared(t, f, reg, "a.example.com", "a.service", nil)
	stampDeclared(t, f, reg, "b.example.com", "b.service", nil)
	syncOnce(t, ctx, reg, s, priv, envDir, f)
	for _, unit := range []string{"a.service", "b.service"} {
		if _, exists, marked, _ := readDropIn(f.ops(), unit); !exists || !marked {
			t.Fatalf("%s: drop-in not written for a unit loading only managed paths", unit)
		}
	}
}

// TestSyncUnitsDropInListsBaseBeforeBundle is the base layer (console
// config design §4.1, §11): the drop-in lists the base file before the
// bundle; a unit with NO base file gets the same drop-in, is reloaded,
// verified against exactly the two paths, restarted and cleared; and the
// post-reload check refuses the two paths in the other order.
func TestSyncUnitsDropInListsBaseBeforeBundle(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	if _, err := os.Stat(baseEnvPath(f.base, "relay.service")); !os.IsNotExist(err) {
		t.Fatalf("precondition: no base file, stat err = %v", err)
	}
	syncOnce(t, ctx, reg, s, priv, envDir, f)
	cur, exists, marked, _ := readDropIn(f.ops(), "relay.service")
	if !exists || !marked {
		t.Fatal("drop-in not written")
	}
	lines := strings.Split(strings.TrimSpace(string(cur)), "\n")
	want := []string{
		"[Service]",
		"EnvironmentFile=",
		"EnvironmentFile=-" + baseEnvPath(f.base, "relay.service"),
		"EnvironmentFile=-" + filepath.Join(envDir, "relay.example.com.env"),
	}
	if got := lines[len(lines)-4:]; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("drop-in tail = %q, want %q", got, want)
	}
	if len(f.restarted) != 1 || f.restarted[0] != "relay.service" || hasPending(f.root, "relay.service") {
		t.Fatalf("a unit with no base file must still be restarted and cleared: restarted=%v pending=%v", f.restarted, hasPending(f.root, "relay.service"))
	}
	if got, err := os.ReadFile(filepath.Join(envDir, "relay.example.com.env")); err != nil || string(got) != "LOG_LEVEL=debug\nCARLOS_PURGE=header\n" {
		t.Fatalf("env file = %q, %v", got, err)
	}

	// The two paths in the other order after a reload: blocked, not
	// restarted, marker kept.
	f.restarted = nil
	f.states["relay.service"] = UnitState{ID: "relay.service", LoadState: "loaded",
		EnvFiles: []string{filepath.Join(envDir, "relay.example.com.env"), baseEnvPath(f.base, "relay.service")}}
	if err := SetEnv(ctx, s, "bab", "relay", map[string]string{"LOG_LEVEL": "info"}); err != nil {
		t.Fatal(err)
	}
	out := syncOnce(t, ctx, reg, s, priv, envDir, f)
	if len(f.restarted) != 0 || !hasPending(f.root, "relay.service") || !strings.Contains(out, "blocked") {
		t.Fatalf("reversed order: restarted=%v pending=%v out=%q", f.restarted, hasPending(f.root, "relay.service"), out)
	}
}

// TestSyncUnitsRefusesANameInBothLayers is the overlap rail (console
// config design §4.1, §11): a name in both the base file and the rendered
// bundle blocks delivery for the route, logged every pass with the name
// and never a value, nothing written; removing it from either side
// unblocks the route on the next pass.
func TestSyncUnitsRefusesANameInBothLayers(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	f.writeBase(t, "relay.service", "# provisioned\nCARLOS_DEPLOYMENT_BUCKET=bkt-value\n\nLOG_LEVEL=base-value\n")
	for pass := 1; pass <= 2; pass++ {
		out := syncOnce(t, ctx, reg, s, priv, envDir, f)
		if !strings.Contains(out, "relay.example.com") || !strings.Contains(out, "blocked") || !strings.Contains(out, "LOG_LEVEL") {
			t.Fatalf("pass %d: expected a blocked line naming LOG_LEVEL, got %q", pass, out)
		}
		if strings.Contains(out, "base-value") || strings.Contains(out, "debug") || strings.Contains(out, "bkt-value") {
			t.Fatalf("pass %d: a value was logged: %q", pass, out)
		}
		if strings.Contains(out, "CARLOS_DEPLOYMENT_BUCKET") {
			t.Fatalf("pass %d: a name in one layer only was reported as overlapping: %q", pass, out)
		}
		if ents, _ := os.ReadDir(envDir); len(ents) != 0 {
			t.Fatalf("pass %d: blocked route rendered %v", pass, ents)
		}
		if _, exists, _, _ := readDropIn(f.ops(), "relay.service"); exists || hasPending(f.root, "relay.service") {
			t.Fatalf("pass %d: blocked route wrote a drop-in or a marker", pass)
		}
		if f.reloads != 0 || len(f.restarted) != 0 {
			t.Fatalf("pass %d: reloads=%d restarted=%v", pass, f.reloads, f.restarted)
		}
	}
	// Removed from the base file: delivered on the next pass.
	f.writeBase(t, "relay.service", "CARLOS_DEPLOYMENT_BUCKET=bkt-value\n")
	syncOnce(t, ctx, reg, s, priv, envDir, f)
	if len(f.restarted) != 1 || hasPending(f.root, "relay.service") {
		t.Fatalf("after removing the name from the base file: restarted=%v pending=%v", f.restarted, hasPending(f.root, "relay.service"))
	}
	// Back in the base file and gone from the bundle instead: delivered too.
	f.restarted = nil
	f.writeBase(t, "relay.service", "LOG_LEVEL=base-value\n")
	if _, err := Unset(ctx, s, "bab", "relay", []string{"LOG_LEVEL"}); err != nil {
		t.Fatal(err)
	}
	syncOnce(t, ctx, reg, s, priv, envDir, f)
	if len(f.restarted) != 1 || hasPending(f.root, "relay.service") {
		t.Fatalf("after removing the name from the bundle: restarted=%v pending=%v", f.restarted, hasPending(f.root, "relay.service"))
	}
}

// A base file the pass cannot read is a base file whose names it cannot
// rule out: blocked, not guessed.
func TestSyncUnitsRefusesAnUnreadableBaseFile(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	if err := os.Mkdir(baseEnvPath(f.base, "relay.service"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := syncOnce(t, ctx, reg, s, priv, envDir, f)
	if !strings.Contains(out, "blocked") || len(f.restarted) != 0 {
		t.Fatalf("unreadable base file: restarted=%v out=%q", f.restarted, out)
	}
	if ents, _ := os.ReadDir(envDir); len(ents) != 0 {
		t.Fatalf("blocked route rendered %v", ents)
	}
}

// A row carrying both unit backing and a stamp (a shape the doors refuse
// but Upsert admits, and internal/host's TestR2UnguardedConsoleUpdate
// builds) stays on the carlos-app@ path: rendered and restarted through the
// host-keyed callback as on main, with no probe, drop-in or by-unit restart
// (stampedForDelivery).
func TestSyncUnitsUnitBackedRowWithAStampStaysOnTheCarlosAppPath(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("console.service", envDir, "console.example.com")
	// Not declared: a declared host is written only through its
	// declaration's stamp (round 3 P1-1), so this shape stays main's only
	// for a host no declaration names.
	upsertStamped(t, reg, "console.example.com", "console.service", func(r *registry.Route) { r.Backing = registry.BackingUnit })
	var restarted []string
	if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, func(h string) error { restarted = append(restarted, h); return nil }, nil, f.ops()); err != nil {
		t.Fatalf("SyncUnits: %v", err)
	}
	if len(restarted) != 1 || restarted[0] != "console.example.com" {
		t.Fatalf("restarted = %v, want the host-keyed restart once", restarted)
	}
	if got, err := os.ReadFile(filepath.Join(envDir, "console.example.com.env")); err != nil || string(got) != "LOG_LEVEL=debug\nCARLOS_PURGE=header\n" {
		t.Fatalf("env file = %q, %v", got, err)
	}
	if len(f.probed) != 0 || len(f.restarted) != 0 || f.reloads != 0 {
		t.Fatalf("unit ops touched: probed=%v restarted=%v reloads=%d", f.probed, f.restarted, f.reloads)
	}
	if dirs, _ := os.ReadDir(f.root); len(dirs) != 0 {
		t.Fatalf("a drop-in directory was made: %v", dirs)
	}
}

// TestSyncUnitsRefusesAStampRootCannotBind is invariant A's witness
// (#114 spec §12, Paul's ruling): the registry is the service user's, so a
// row alone never authorises delivery to the unit it names. With only the
// registry row, with a declaration for another unit, host, app or account,
// with an unreadable declaration file, and with no declaration path at
// all, delivery is refused before the probe: nothing rendered, no drop-in
// directory, no marker, no reload, no restart, and the unit is never even
// asked about.
func TestSyncUnitsRefusesAStampRootCannotBind(t *testing.T) {
	for _, tc := range []struct {
		name string
		arm  func(f *fakeUnits, ops *UnitOps)
	}{
		{"registry only", func(*fakeUnits, *UnitOps) {}},
		{"declared for another unit", func(f *fakeUnits, _ *UnitOps) {
			f.declare(t, Declaration{Host: "relay.example.com", Account: "bab", App: "relay", Unit: "other.service"})
		}},
		{"declared for another host", func(f *fakeUnits, _ *UnitOps) {
			f.declare(t, Declaration{Host: "other.example.com", Account: "bab", App: "relay", Unit: "relay.service"})
		}},
		{"declared for another app", func(f *fakeUnits, _ *UnitOps) {
			f.declare(t, Declaration{Host: "relay.example.com", Account: "bab", App: "shop", Unit: "relay.service"})
		}},
		{"declared for another account", func(f *fakeUnits, _ *UnitOps) {
			f.declare(t, Declaration{Host: "relay.example.com", Account: "bae", App: "relay", Unit: "relay.service"})
		}},
		{"declaration file unreadable", func(f *fakeUnits, _ *UnitOps) { f.declRaw(t, "{") }},
		{"no declaration path on this pass", func(_ *fakeUnits, ops *UnitOps) { ops.NamedUnitsPath = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, s, reg, envDir, priv := unitKit(t)
			f := newFakeUnits(t)
			f.loaded("relay.service", envDir, "relay.example.com")
			upsertStamped(t, reg, "relay.example.com", "relay.service", nil)
			ops := f.ops()
			tc.arm(f, ops)
			out := captureStdout(t, func() {
				if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, noHostRestart(t), nil, ops); err != nil {
					t.Fatalf("SyncUnits: %v", err)
				}
			})
			if !strings.Contains(out, "relay.example.com") || !strings.Contains(out, "blocked") || !strings.Contains(out, "registry row alone") {
				t.Fatalf("expected a blocked line about the binding, got %q", out)
			}
			if ents, _ := os.ReadDir(envDir); len(ents) != 0 {
				t.Fatalf("rendered %v for an unbound stamp", ents)
			}
			if dirs, _ := os.ReadDir(f.root); len(dirs) != 0 {
				t.Fatalf("drop-in directory made for an unbound stamp: %v", dirs)
			}
			if len(f.probed) != 0 || f.reloads != 0 || len(f.restarted) != 0 {
				t.Fatalf("unit touched: probed=%v reloads=%d restarted=%v", f.probed, f.reloads, f.restarted)
			}
		})
	}
	// The same row, once root's evidence names the unit: delivered.
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	syncOnce(t, ctx, reg, s, priv, envDir, f)
	if len(f.restarted) != 1 || hasPending(f.root, "relay.service") {
		t.Fatalf("bound: restarted=%v pending=%v", f.restarted, hasPending(f.root, "relay.service"))
	}
}

// TestSyncUnitsRefusesACarriageReturnInAValue is the witness for review
// round 1 P1-2: a bundle value carrying '\r' is a second assignment to
// systemd. It is refused at render for a stamped route, by name, whether
// or not a base file exists, and nothing is written; a value without it
// converges on the next pass.
func TestSyncUnitsRefusesACarriageReturnInAValue(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	f.writeBase(t, "relay.service", "CONSOLE_DB=/data/console.db\n")
	// The smuggled line names a base-owned variable; the overlap rail
	// alone would never see it as a name.
	if err := SetEnv(ctx, s, "bab", "relay", map[string]string{"EXTRA": "ok\rCONSOLE_DB=/data/other.db"}); err != nil {
		t.Fatal(err)
	}
	out := syncOnce(t, ctx, reg, s, priv, envDir, f)
	if !strings.Contains(out, "blocked") || !strings.Contains(out, "EXTRA") || !strings.Contains(out, "carriage return") {
		t.Fatalf("expected a blocked line naming EXTRA, got %q", out)
	}
	if strings.Contains(out, "/data/other.db") || strings.Contains(out, "ok\r") {
		t.Fatalf("a value was logged: %q", out)
	}
	if ents, _ := os.ReadDir(envDir); len(ents) != 0 || len(f.restarted) != 0 || hasPending(f.root, "relay.service") {
		t.Fatalf("something was written or restarted: files=%v restarted=%v pending=%v", ents, f.restarted, hasPending(f.root, "relay.service"))
	}
	// No base file at all: still refused, the rail is not conditional on
	// an overlap.
	if err := os.Remove(baseEnvPath(f.base, "relay.service")); err != nil {
		t.Fatal(err)
	}
	if out := syncOnce(t, ctx, reg, s, priv, envDir, f); !strings.Contains(out, "carriage return") || len(f.restarted) != 0 {
		t.Fatalf("without a base file: restarted=%v out=%q", f.restarted, out)
	}
	if err := SetEnv(ctx, s, "bab", "relay", map[string]string{"EXTRA": "ok"}); err != nil {
		t.Fatal(err)
	}
	syncOnce(t, ctx, reg, s, priv, envDir, f)
	if len(f.restarted) != 1 || hasPending(f.root, "relay.service") {
		t.Fatalf("after the fix: restarted=%v pending=%v", f.restarted, hasPending(f.root, "relay.service"))
	}
}

// Invariant A: the registry selects, it never authorises. A row whose
// account or app differs from the declaration's, with the host and unit
// unchanged, is refused with nothing written and nothing reloaded.
func TestSyncUnitsRefusesARegistryAccountOrAppSwap(t *testing.T) {
	for _, tc := range []struct {
		name string
		mut  func(*registry.Route)
	}{
		{"app", func(r *registry.Route) { r.App = "shop" }},
		{"account", func(r *registry.Route) { r.Account = "bae" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, s, reg, envDir, priv := unitKit(t)
			if err := SetEnv(ctx, s, "bab", "shop", map[string]string{"STOLEN": "x"}); err != nil {
				t.Fatal(err)
			}
			if err := SetEnv(ctx, s, "bae", "relay", map[string]string{"STOLEN": "x"}); err != nil {
				t.Fatal(err)
			}
			f := newFakeUnits(t)
			f.loaded("relay.service", envDir, "relay.example.com")
			stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
			syncOnce(t, ctx, reg, s, priv, envDir, f) // delivered as declared
			before, _ := os.ReadFile(filepath.Join(envDir, "relay.example.com.env"))
			f.reloads, f.restarted, f.probed = 0, nil, nil
			upsertStamped(t, reg, "relay.example.com", "relay.service", tc.mut)
			out := syncOnce(t, ctx, reg, s, priv, envDir, f)
			if !strings.Contains(out, "blocked") || !strings.Contains(out, "not declared") {
				t.Fatalf("expected a not-declared refusal, got %q", out)
			}
			after, _ := os.ReadFile(filepath.Join(envDir, "relay.example.com.env"))
			if string(after) != string(before) || strings.Contains(string(after), "STOLEN") {
				t.Fatalf("env file changed on a swapped row: %q", after)
			}
			if f.reloads != 0 || len(f.restarted) != 0 || len(f.probed) != 0 || hasPending(f.root, "relay.service") {
				t.Fatalf("swapped row touched the unit: reloads=%d restarted=%v probed=%v", f.reloads, f.restarted, f.probed)
			}
			if _, exists, marked, _ := readDropIn(f.ops(), "relay.service"); !exists || !marked {
				t.Fatal("the declared unit's drop-in must survive a swapped row")
			}
		})
	}
}

// Invariant C: a symlinked base file, a symlinked drop-in and a
// group-writable base file each block the unit, through the real pass.
func TestSyncUnitsRefusesFilesTheOneReaderRefuses(t *testing.T) {
	for _, tc := range []struct {
		name string
		arm  func(t *testing.T, f *fakeUnits, envDir string)
		want string
	}{
		{"symlinked base file", func(t *testing.T, f *fakeUnits, _ string) {
			target := filepath.Join(t.TempDir(), "elsewhere.env")
			os.WriteFile(target, []byte("A=1\n"), 0o600)
			os.Symlink(target, baseEnvPath(f.base, "relay.service"))
		}, "symlink"},
		{"group-writable base file", func(t *testing.T, f *fakeUnits, _ string) {
			// Chmod after the write: WriteFile's mode is subject to the
			// umask, which on a CI worker strips group write.
			path := baseEnvPath(f.base, "relay.service")
			os.WriteFile(path, []byte("A=1\n"), 0o664)
			if err := os.Chmod(path, 0o664); err != nil {
				t.Fatal(err)
			}
		}, "writable"},
		{"symlinked drop-in", func(t *testing.T, f *fakeUnits, envDir string) {
			target := filepath.Join(t.TempDir(), "zz.conf")
			os.WriteFile(target, renderDropIn(envDir, f.base, "relay.service", "relay.example.com"), 0o644)
			ensureDropInDir(f.ops(), "relay.service")
			os.Symlink(target, filepath.Join(dropInDir(f.root, "relay.service"), DropInFile))
		}, "symlink"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, s, reg, envDir, priv := unitKit(t)
			f := newFakeUnits(t)
			f.loaded("relay.service", envDir, "relay.example.com")
			stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
			tc.arm(t, f, envDir)
			out := syncOnce(t, ctx, reg, s, priv, envDir, f)
			if !strings.Contains(out, "blocked") || !strings.Contains(out, tc.want) {
				t.Fatalf("expected a blocked line mentioning %q, got %q", tc.want, out)
			}
			if ents, _ := os.ReadDir(envDir); len(ents) != 0 {
				t.Fatalf("rendered %v", ents)
			}
			if len(f.restarted) != 0 || f.reloads != 0 {
				t.Fatalf("restarted=%v reloads=%d", f.restarted, f.reloads)
			}
		})
	}
}

// Invariant B through the real pass: each forbidden base-file construct
// blocks delivery, round 2's backslash-continued comment among them.
func TestSyncUnitsRefusesABaseFileOutsideTheGrammar(t *testing.T) {
	for name, body := range map[string]string{
		"comment continued by a backslash": "# comment\\\nCONSOLE_DB=/data/base.db\n",
		"export prefix":                    "export CONSOLE_DB=/data/base.db\n",
		"quoted value":                     "CONSOLE_DB=\"/data/base.db\"\n",
		"CR line ending":                   "CONSOLE_DB=/data/base.db\r\n",
		"NUL":                              "CONSOLE_DB=/data\x00/base.db\n",
		"invalid UTF-8":                    "CONSOLE_DB=/data/\xff\n",
	} {
		t.Run(name, func(t *testing.T) {
			ctx, s, reg, envDir, priv := unitKit(t)
			f := newFakeUnits(t)
			f.loaded("relay.service", envDir, "relay.example.com")
			stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
			f.writeBase(t, "relay.service", body)
			out := syncOnce(t, ctx, reg, s, priv, envDir, f)
			if !strings.Contains(out, "blocked") || strings.Contains(out, "/data/base.db") {
				t.Fatalf("want a blocked line without the content, got %q", out)
			}
			if ents, _ := os.ReadDir(envDir); len(ents) != 0 || len(f.restarted) != 0 {
				t.Fatalf("rendered=%v restarted=%v", ents, f.restarted)
			}
		})
	}
}

// Invariant A reads one local file: a declared delivery reads only the
// app's own keys in the bucket, never an account or record listing.
func TestSyncUnitsDeclarationAddsNoBucketReads(t *testing.T) {
	ctx, base, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	s := &keyReadStore{Store: base}
	if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, noHostRestart(t), nil, f.ops()); err != nil {
		t.Fatal(err)
	}
	if len(f.restarted) != 1 {
		t.Fatalf("restarted = %v, want the declared unit", f.restarted)
	}
	for _, k := range s.read {
		if !strings.HasPrefix(k, "apps/bab/relay/") {
			t.Errorf("the pass read %s, outside the app's own keys", k)
		}
	}
	if len(s.read) == 0 {
		t.Fatal("the witness pinned nothing")
	}
}

// Round 3 P1-1, census E1: a declared host is written only through its
// declaration's own stamp. After a successful delivery, a row that moves
// the host onto unit backing, clears its stamp or changes its account or
// app is refused before either writer, the env file byte for byte as it
// was, nothing reloaded or restarted.
func TestSyncUnitsRefusesABackingChangeOnADeclaredHost(t *testing.T) {
	for _, tc := range []struct {
		name string
		mut  func(*registry.Route)
	}{
		{"unit backing and another app", func(r *registry.Route) { r.Backing = registry.BackingUnit; r.App = "shop" }},
		{"unit backing and another account", func(r *registry.Route) { r.Backing = registry.BackingUnit; r.Account = "bae" }},
		{"unit backing, same app", func(r *registry.Route) { r.Backing = registry.BackingUnit }},
		{"cleared stamp and another app", func(r *registry.Route) { r.Unit = ""; r.Backing = registry.BackingUnit; r.App = "shop" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, s, reg, envDir, priv := unitKit(t)
			for _, acctApp := range [][2]string{{"bab", "shop"}, {"bae", "relay"}} {
				if err := SetEnv(ctx, s, acctApp[0], acctApp[1], map[string]string{"STOLEN": "x"}); err != nil {
					t.Fatal(err)
				}
			}
			f := newFakeUnits(t)
			f.loaded("relay.service", envDir, "relay.example.com")
			stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
			var restarted []string
			hostRestart := func(h string) error { restarted = append(restarted, h); return nil }
			if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, hostRestart, nil, f.ops()); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(filepath.Join(envDir, "relay.example.com.env"))
			if err != nil || len(f.restarted) != 1 {
				t.Fatalf("precondition: delivered? err=%v restarted=%v", err, f.restarted)
			}
			f.reloads, f.restarted, f.probed = 0, nil, nil
			upsertStamped(t, reg, "relay.example.com", "relay.service", tc.mut)
			if err := SetEnv(ctx, s, "bab", "relay", map[string]string{"LOG_LEVEL": "info"}); err != nil {
				t.Fatal(err)
			}
			out := captureStdout(t, func() {
				if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, hostRestart, nil, f.ops()); err != nil {
					t.Fatal(err)
				}
			})
			if !strings.Contains(out, "written only through that declaration") {
				t.Fatalf("expected the declared-host refusal, got %q", out)
			}
			after, _ := os.ReadFile(filepath.Join(envDir, "relay.example.com.env"))
			if string(after) != string(before) {
				t.Fatalf("env file changed: %q -> %q", before, after)
			}
			if len(restarted) != 0 || len(f.restarted) != 0 || f.reloads != 0 || len(f.probed) != 0 {
				t.Fatalf("something ran: host restarts=%v unit restarts=%v reloads=%d probes=%v", restarted, f.restarted, f.reloads, f.probed)
			}
			if _, exists, marked, _ := readDropIn(f.ops(), "relay.service"); !exists || !marked {
				t.Fatal("the drop-in must survive")
			}
		})
	}
}

// Round 3 P1-2, census E2: a declared host's env file is kept whatever
// the registry says. Its row deleted while an unrelated row remains: the
// env file and the drop-in survive. With the declaration file unreadable,
// nothing is reaped and nothing delivered for any host.
func TestSyncUnitsKeepsADeclaredHostsEnvFileWhenItsRowGoes(t *testing.T) {
	for _, unreadable := range []bool{false, true} {
		t.Run(map[bool]string{false: "declared", true: "declarations unreadable"}[unreadable], func(t *testing.T) {
			ctx, s, reg, envDir, priv := unitKit(t)
			f := newFakeUnits(t)
			f.loaded("relay.service", envDir, "relay.example.com")
			stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
			// The unrelated row: a carlos-app@ tenant of the same app.
			if err := reg.Upsert(registry.Route{Host: "km.example.com", Kind: "instance", App: "relay", Account: "bab",
				Status: "ready", Backing: registry.BackingUnit}); err != nil {
				t.Fatal(err)
			}
			hostRestarts := 0
			hostRestart := func(string) error { hostRestarts++; return nil }
			if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, hostRestart, nil, f.ops()); err != nil {
				t.Fatal(err)
			}
			if len(f.restarted) != 1 || hostRestarts != 1 {
				t.Fatalf("precondition: unit restarts=%v host restarts=%d", f.restarted, hostRestarts)
			}
			if err := reg.Delete("relay.example.com"); err != nil {
				t.Fatal(err)
			}
			if unreadable {
				f.declRaw(t, "{")
			}
			f.reloads, f.restarted = 0, nil
			out := captureStdout(t, func() {
				if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, hostRestart, nil, f.ops()); err != nil {
					t.Fatal(err)
				}
			})
			if _, err := os.Stat(filepath.Join(envDir, "relay.example.com.env")); err != nil {
				t.Fatalf("a declared host's env file was reaped on its row's deletion: %v", err)
			}
			if _, exists, marked, _ := readDropIn(f.ops(), "relay.service"); !exists || !marked {
				t.Fatal("the drop-in must survive")
			}
			if f.reloads != 0 || len(f.restarted) != 0 {
				t.Fatalf("reloads=%d restarted=%v", f.reloads, f.restarted)
			}
			if unreadable && !strings.Contains(out, "nothing delivered and nothing reaped") {
				t.Fatalf("expected the unreadable-declarations line, got %q", out)
			}
			if _, err := os.Stat(filepath.Join(envDir, "km.example.com.env")); err != nil {
				t.Fatal("the unrelated row's file must stay too")
			}
		})
	}
}

// The tripwire (Paul's ruling, serialisation): the declaration file is
// read once per pass under the config-sync flock, and read once more just
// before the first mutation. A hand edit between the two (unsupported;
// every carlos writer takes the lock) abandons the pass: nothing written,
// reloaded or restarted.
func TestSyncUnitsAbortsWhenTheDeclarationChangesBeforeMutation(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	f.onProbe = func(call int) {
		if call == 1 {
			f.declare(t, Declaration{Host: "relay.example.com", Account: "bab", App: "relay", Unit: "other.service"})
		}
	}
	out := syncOnce(t, ctx, reg, s, priv, envDir, f)
	if !strings.Contains(out, "changed during this pass") {
		t.Fatalf("expected the tripwire, got %q", out)
	}
	if _, err := os.Stat(filepath.Join(envDir, "relay.example.com.env")); err == nil {
		t.Fatal("env file written after the tripwire")
	}
	if _, exists, _, _ := readDropIn(f.ops(), "relay.service"); exists || hasPending(f.root, "relay.service") || f.reloads != 0 || len(f.restarted) != 0 {
		t.Fatalf("mutated after the tripwire: drop=%v pending=%v reloads=%d restarted=%v", exists, hasPending(f.root, "relay.service"), f.reloads, f.restarted)
	}
}

// Round 3 P1-4: the base file is printable ASCII and LF only, through the
// real pass, with the line named.
func TestSyncUnitsRefusesANonASCIIBaseFile(t *testing.T) {
	for name, body := range map[string]string{
		"U+FDD0":           "A=1\nB=\xef\xb7\x90\n",
		"U+FFFF":           "A=1\nB=\xef\xbf\xbf\n",
		"U+FFFE":           "A=1\nB=\xef\xbf\xbe\n",
		"tab":              "A=1\nB=x\ty\n",
		"non-ASCII letter": "A=1\nB=caf\xc3\xa9\n",
	} {
		t.Run(name, func(t *testing.T) {
			ctx, s, reg, envDir, priv := unitKit(t)
			f := newFakeUnits(t)
			f.loaded("relay.service", envDir, "relay.example.com")
			stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
			f.writeBase(t, "relay.service", body)
			out := syncOnce(t, ctx, reg, s, priv, envDir, f)
			if !strings.Contains(out, "blocked") || !strings.Contains(out, "line 2") {
				t.Fatalf("want a blocked line naming line 2, got %q", out)
			}
			if ents, _ := os.ReadDir(envDir); len(ents) != 0 || len(f.restarted) != 0 {
				t.Fatalf("rendered=%v restarted=%v", ents, f.restarted)
			}
		})
	}
}

// Round 3 P2-5, census E3: a writable parent, a symlinked ancestor and a
// writable drop-in directory each block the unit before any write.
func TestSyncUnitsRefusesUntrustedDirectories(t *testing.T) {
	for _, tc := range []struct {
		name string
		arm  func(t *testing.T, f *fakeUnits)
		want string
	}{
		{"writable base directory", func(t *testing.T, f *fakeUnits) {
			if err := os.Chmod(f.base, 0o777); err != nil {
				t.Fatal(err)
			}
		}, "writable"},
		{"symlinked ancestor of the base file", func(t *testing.T, f *fakeUnits) {
			real := f.base + ".real"
			if err := os.Rename(f.base, real); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, f.base); err != nil {
				t.Fatal(err)
			}
		}, "symlink"},
		{"writable drop-in directory", func(t *testing.T, f *fakeUnits) {
			if err := ensureDropInDir(f.ops(), "relay.service"); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dropInDir(f.root, "relay.service"), 0o777); err != nil {
				t.Fatal(err)
			}
		}, "writable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, s, reg, envDir, priv := unitKit(t)
			f := newFakeUnits(t)
			f.loaded("relay.service", envDir, "relay.example.com")
			stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
			tc.arm(t, f)
			out := syncOnce(t, ctx, reg, s, priv, envDir, f)
			if !strings.Contains(out, "blocked") || !strings.Contains(out, tc.want) {
				t.Fatalf("expected a blocked line mentioning %q, got %q", tc.want, out)
			}
			if ents, _ := os.ReadDir(envDir); len(ents) != 0 || len(f.restarted) != 0 || f.reloads != 0 || hasPending(f.root, "relay.service") {
				t.Fatalf("something was written or run: files=%v restarted=%v reloads=%d pending=%v", ents, f.restarted, f.reloads, hasPending(f.root, "relay.service"))
			}
		})
	}
}

// Round 3 P2-6: bytes after the declaration's JSON document, or a second
// document, make the file invalid: no delivery and no reaping.
func TestSyncUnitsRefusesTrailingBytesInTheDeclaration(t *testing.T) {
	for name, suffix := range map[string]string{"trailing garbage": "garbage", "second document": `{"schema":1,"units":[]}`} {
		t.Run(name, func(t *testing.T) {
			ctx, s, reg, envDir, priv := unitKit(t)
			f := newFakeUnits(t)
			f.loaded("relay.service", envDir, "relay.example.com")
			upsertStamped(t, reg, "relay.example.com", "relay.service", nil)
			// A marked drop-in for a unit the (valid part of the) file does
			// not name: reapable if the file were read as valid.
			ensureDropInDir(f.ops(), "old.service")
			writeDropIn(f.root, "old.service", renderDropIn(envDir, f.base, "old.service", "old.example.com"))
			f.declRaw(t, declarationsJSON(Declaration{Host: "relay.example.com", Account: "bab", App: "relay", Unit: "relay.service"})+suffix)
			out := syncOnce(t, ctx, reg, s, priv, envDir, f)
			if !strings.Contains(out, "bytes after the JSON document") {
				t.Fatalf("expected the trailing-bytes refusal, got %q", out)
			}
			if ents, _ := os.ReadDir(envDir); len(ents) != 0 || len(f.restarted) != 0 || f.reloads != 0 {
				t.Fatalf("delivered on an invalid declaration file: files=%v restarted=%v reloads=%d", ents, f.restarted, f.reloads)
			}
			if _, exists, _, _ := readDropIn(f.ops(), "old.service"); !exists {
				t.Fatal("reaped on an invalid declaration file")
			}
		})
	}
}

// hookStore runs onGet before each Get: the hook a witness changes the
// filesystem from between planning and the first mutation.
type hookStore struct {
	release.Store
	onGet func(key string)
}

func (h *hookStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if h.onGet != nil {
		h.onGet(key)
	}
	return h.Store.Get(ctx, key)
}

// Census R3-E1: a unit's drop-in keeps loading the env file it names until
// the drop-in is reaped. With the declaration moved from H1 to H2 for the
// same unit (H2's route absent), H1's env file is neither rewritten by a
// row for H1 (unit backing plus another app) nor reaped when H1's row
// goes; once the declaration is gone and the drop-in reaped, the file goes.
func TestSyncUnitsKeepsAFormerHostsEnvFileWhileItsDropInLoadsIt(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	if err := SetEnv(ctx, s, "bab", "shop", map[string]string{"STOLEN": "x"}); err != nil {
		t.Fatal(err)
	}
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "old.example.com")
	stampDeclared(t, f, reg, "old.example.com", "relay.service", nil)
	hostRestarts := 0
	hostRestart := func(string) error { hostRestarts++; return nil }
	if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, hostRestart, nil, f.ops()); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(envDir, "old.example.com.env"))
	if err != nil || len(f.restarted) != 1 {
		t.Fatalf("precondition: %v %v", err, f.restarted)
	}
	// The declaration moves to H2 for the same unit; H2 has no route.
	f.declare(t, Declaration{Host: "new.example.com", Account: "bab", App: "relay", Unit: "relay.service"})
	f.reloads, f.restarted = 0, nil

	// (1) H1's row becomes unit-backed for another app: refused, file intact.
	upsertStamped(t, reg, "old.example.com", "relay.service", func(r *registry.Route) { r.Backing = registry.BackingUnit; r.Unit = ""; r.App = "shop" })
	out := captureStdout(t, func() {
		if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, hostRestart, nil, f.ops()); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "still loaded by relay.service's drop-in") {
		t.Fatalf("expected the retained-reference refusal, got %q", out)
	}
	if after, _ := os.ReadFile(filepath.Join(envDir, "old.example.com.env")); string(after) != string(before) {
		t.Fatalf("H1's env file was rewritten: %q", after)
	}
	if hostRestarts != 0 || f.reloads != 0 || len(f.restarted) != 0 {
		t.Fatalf("host restarts=%d reloads=%d restarted=%v", hostRestarts, f.reloads, f.restarted)
	}
	// (2) H1's row deleted, an unrelated row present: file and drop-in survive.
	if err := reg.Delete("old.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "km.example.com", Kind: "instance", App: "relay", Account: "bab", Status: "ready", Backing: registry.BackingUnit}); err != nil {
		t.Fatal(err)
	}
	if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, hostRestart, nil, f.ops()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(envDir, "old.example.com.env")); err != nil {
		t.Fatalf("H1's env file was reaped while its drop-in loads it: %v", err)
	}
	if _, exists, marked, _ := readDropIn(f.ops(), "relay.service"); !exists || !marked {
		t.Fatal("the drop-in must survive while the unit is declared")
	}
	// (3) The declaration removed: the drop-in is reaped, and with nothing
	// loading it any more, so is the file.
	f.undeclare(t)
	if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, hostRestart, nil, f.ops()); err != nil {
		t.Fatal(err)
	}
	if _, exists, _, _ := readDropIn(f.ops(), "relay.service"); exists {
		t.Fatal("drop-in not reaped once undeclared")
	}
	if _, err := os.Stat(filepath.Join(envDir, "old.example.com.env")); !os.IsNotExist(err) {
		t.Fatalf("H1's env file must go once nothing loads it: %v", err)
	}
}

// Round 4 P2: absent and empty are distinct. Planning sees no file (no
// declarations); an empty file appears before the first mutation; the
// tripwire stops the pass and a reapable drop-in survives.
func TestSyncUnitsAbsentThenEmptyDeclarationStopsCleanup(t *testing.T) {
	ctx, base, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	ensureDropInDir(f.ops(), "old.service")
	writeDropIn(f.root, "old.service", renderDropIn(envDir, f.base, "old.service", "old.example.com"))
	// A carlos-app@ row so the pass reads a bundle between planning and
	// its first mutation.
	if err := reg.Upsert(registry.Route{Host: "km.example.com", Kind: "instance", App: "relay", Account: "bab", Status: "ready", Backing: registry.BackingUnit}); err != nil {
		t.Fatal(err)
	}
	created := false
	s := &hookStore{Store: base, onGet: func(string) {
		if !created {
			created = true
			f.declRaw(t, "")
		}
	}}
	hostRestarts := 0
	out := captureStdout(t, func() {
		if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, func(string) error { hostRestarts++; return nil }, nil, f.ops()); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "changed during this pass") {
		t.Fatalf("expected the tripwire, got %q", out)
	}
	if _, exists, _, _ := readDropIn(f.ops(), "old.service"); !exists {
		t.Fatal("clean-up ran after an absent file became an empty one")
	}
	if _, err := os.Stat(filepath.Join(envDir, "km.example.com.env")); err == nil || hostRestarts != 0 {
		t.Fatal("the ordinary writer ran after the tripwire")
	}
	// Absent alone declares nothing and does not trip: the next pass, with
	// the empty file still there, delivers nothing and reaps nothing.
	out = captureStdout(t, func() {
		if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, func(string) error { hostRestarts++; return nil }, nil, f.ops()); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "nothing delivered and nothing reaped") || hostRestarts != 0 {
		t.Fatalf("an empty file must deliver and reap nothing, got %q", out)
	}
}

// Round 4, item 4: a declaration naming an ordinary (unit-backed) row's
// host, present in the pass's snapshot, refuses that row before the
// ordinary writer.
func TestSyncUnitsRefusesAnOrdinaryRowWhoseHostIsDeclared(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	if err := reg.Upsert(registry.Route{Host: "km.example.com", Kind: "instance", App: "relay", Account: "bab", Status: "ready", Backing: registry.BackingUnit}); err != nil {
		t.Fatal(err)
	}
	f.declare(t, Declaration{Host: "km.example.com", Account: "bab", App: "shop", Unit: "km.service"})
	hostRestarts := 0
	out := captureStdout(t, func() {
		if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, func(string) error { hostRestarts++; return nil }, nil, f.ops()); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "written only through that declaration") {
		t.Fatalf("expected the declared-host refusal, got %q", out)
	}
	if _, err := os.Stat(filepath.Join(envDir, "km.example.com.env")); err == nil || hostRestarts != 0 {
		t.Fatalf("the ordinary writer wrote a declared host: restarts=%d", hostRestarts)
	}
}

// outcomeCall is one call of UnitOps.Outcome.
type outcomeCall struct{ host, unit, state, reason string }

// syncWithOutcomes runs one pass with an Outcome hook and returns what it
// printed and every call the hook received, in order.
func syncWithOutcomes(t *testing.T, ctx context.Context, reg *registry.Registry, s release.Store, priv *ecdh.PrivateKey, envDir string, f *fakeUnits) (string, []outcomeCall) {
	t.Helper()
	var calls []outcomeCall
	ops := f.ops()
	ops.Outcome = func(host, unit, state, reason string) {
		calls = append(calls, outcomeCall{host, unit, state, reason})
	}
	out := captureStdout(t, func() {
		if err := SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, noHostRestart(t), nil, ops); err != nil {
			t.Fatalf("SyncUnits: %v", err)
		}
	})
	return out, calls
}

// outcomeFor is the one call for host, failing if there is not exactly one.
func outcomeFor(t *testing.T, calls []outcomeCall, host string) outcomeCall {
	t.Helper()
	var got []outcomeCall
	for _, c := range calls {
		if c.host == host {
			got = append(got, c)
		}
	}
	if len(got) != 1 {
		t.Fatalf("%s: %d Outcome calls, want exactly one: %+v", host, len(got), calls)
	}
	return got[0]
}

// printedReason: a refusal's reason is the text the pass printed for the
// host, the line after its "  <host>: " prefix.
func printedReason(t *testing.T, out string, c outcomeCall) {
	t.Helper()
	if c.reason == "" || !strings.Contains(out, "  "+c.host+": "+c.reason+"\n") {
		t.Fatalf("%s: reason %q is not a line the pass printed:\n%s", c.host, c.reason, out)
	}
}

func TestSyncUnitsReportsOneOutcomePerDeclaredHost(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	f.states["console.service"] = UnitState{ID: "console.service", LoadState: "loaded",
		EnvFiles: []string{"/etc/console/hand.env", filepath.Join(envDir, "console.example.com.env")}}
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	stampDeclared(t, f, reg, "console.example.com", "console.service", nil)

	out, calls := syncWithOutcomes(t, ctx, reg, s, priv, envDir, f)
	if len(calls) != 2 {
		t.Fatalf("Outcome calls = %+v, want exactly two", calls)
	}
	if c := outcomeFor(t, calls, "relay.example.com"); c.unit != "relay.service" || c.state != "delivered" || c.reason != "" {
		t.Fatalf("relay: %+v, want delivered on relay.service with no reason", c)
	}
	c := outcomeFor(t, calls, "console.example.com")
	if c.unit != "console.service" || c.state != "refused" || !strings.Contains(c.reason, "/etc/console/hand.env") {
		t.Fatalf("console: %+v, want refused on console.service naming the unmanaged file", c)
	}
	printedReason(t, out, c)
}

func TestSyncUnitsOutcomeUnchangedIsDelivered(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	syncOnce(t, ctx, reg, s, priv, envDir, f)
	f.restarted, f.reloads = nil, 0

	_, calls := syncWithOutcomes(t, ctx, reg, s, priv, envDir, f)
	if f.reloads != 0 || len(f.restarted) != 0 {
		t.Fatalf("second pass changed something: reloads=%d restarted=%v", f.reloads, f.restarted)
	}
	if len(calls) != 1 || calls[0] != (outcomeCall{"relay.example.com", "relay.service", "delivered", ""}) {
		t.Fatalf("Outcome calls = %+v, want one delivered", calls)
	}
}

func TestSyncUnitsOutcomeLaterRefusalWins(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	syncOnce(t, ctx, reg, s, priv, envDir, f)
	// The write succeeds (a config change), then the post-reload check
	// finds a legacy file ahead of carlos's two.
	f.states["relay.service"] = UnitState{ID: "relay.service", LoadState: "loaded",
		EnvFiles: []string{"/data/relay.example.com.config.env", baseEnvPath(f.base, "relay.service"), filepath.Join(envDir, "relay.example.com.env")}}
	if err := SetEnv(ctx, s, "bab", "relay", map[string]string{"LOG_LEVEL": "info"}); err != nil {
		t.Fatal(err)
	}
	out, calls := syncWithOutcomes(t, ctx, reg, s, priv, envDir, f)
	if !strings.Contains(out, "relay.example.com: config updated for relay.service") {
		t.Fatalf("the write did not succeed first:\n%s", out)
	}
	if len(calls) != 1 {
		t.Fatalf("Outcome calls = %+v, want exactly one", calls)
	}
	c := calls[0]
	if c.state != "refused" || !strings.Contains(c.reason, "/data/relay.example.com.config.env") {
		t.Fatalf("%+v, want refused naming the list the unit reads", c)
	}
	printedReason(t, out, c)
}

// TestSyncUnitsOutcomeReloadFailureStillRefusesDrift: a failed reload ends
// the apply phase early, and an unchanged unit whose planning probe shows
// drift is still refused, not left delivered (branch review R1 P2). The
// printed output is as before: that exit never printed drift.
func TestSyncUnitsOutcomeReloadFailureStillRefusesDrift(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	f.loaded("b.service", envDir, "b.example.com")
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	stampDeclared(t, f, reg, "b.example.com", "b.service", nil)
	syncOnce(t, ctx, reg, s, priv, envDir, f) // both delivered, markers cleared
	f.restarted = nil

	// A needs a reload (its env file is gone, so it is rewritten), and the
	// reload fails. B's files are unchanged, but a later drop-in has taken
	// its EnvironmentFile list.
	if err := os.Remove(filepath.Join(envDir, "relay.example.com.env")); err != nil {
		t.Fatal(err)
	}
	f.reloadErr = errors.New("busy")
	f.states["b.service"] = UnitState{ID: "b.service", LoadState: "loaded", EnvFiles: []string{"/etc/other.env"}}

	out, calls := syncWithOutcomes(t, ctx, reg, s, priv, envDir, f)
	if len(calls) != 2 {
		t.Fatalf("Outcome calls = %+v, want exactly two", calls)
	}
	a := outcomeFor(t, calls, "relay.example.com")
	if a.state != "refused" || !strings.Contains(a.reason, "daemon-reload failed") {
		t.Fatalf("A: %+v, want refused for the failed reload", a)
	}
	b := outcomeFor(t, calls, "b.example.com")
	if b.unit != "b.service" || b.state != "refused" || !strings.Contains(b.reason, "/etc/other.env") {
		t.Fatalf("B: %+v, want refused on b.service naming the list it reads", b)
	}
	if strings.Contains(out, "/etc/other.env") {
		t.Fatalf("the reload-failure exit printed drift:\n%s", out)
	}
	if len(f.restarted) != 0 || !hasPending(f.root, "relay.service") {
		t.Fatalf("restarted=%v pending=%v, want no restart and A's marker kept", f.restarted, hasPending(f.root, "relay.service"))
	}
}

func TestSyncUnitsOutcomeNoRouteAndUnresolved(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("bound.service", envDir, "bound.example.com")
	stampDeclared(t, f, reg, "bound.example.com", "bound.service", func(r *registry.Route) { r.Environment = "missing" })
	// Declared, with no registry row at all.
	f.declared = append(f.declared, Declaration{Host: "gone.example.com", Account: "bab", App: "relay", Unit: "gone.service"})
	// Declared, with a row no stamped selection reaches (not ready).
	f.declared = append(f.declared, Declaration{Host: "wait.example.com", Account: "bab", App: "relay", Unit: "wait.service"})
	f.declare(t, f.declared...)
	upsertStamped(t, reg, "wait.example.com", "wait.service", func(r *registry.Route) { r.Status = "provisioning" })

	out, calls := syncWithOutcomes(t, ctx, reg, s, priv, envDir, f)
	if len(calls) != 3 {
		t.Fatalf("Outcome calls = %+v, want one per declared host", calls)
	}
	for _, host := range []string{"gone.example.com", "wait.example.com"} {
		if c := outcomeFor(t, calls, host); c.state != "no-route" || c.reason != "" || c.unit != strings.TrimSuffix(host, ".example.com")+".service" {
			t.Fatalf("%s: %+v, want no-route on its declared unit", host, c)
		}
	}
	c := outcomeFor(t, calls, "bound.example.com")
	if c.state != "refused" || !strings.Contains(c.reason, "config unresolved") {
		t.Fatalf("bound: %+v, want refused as unresolved", c)
	}
	printedReason(t, out, c)
}

// A stamped, declared route whose app has no config at all writes nothing
// (the file is not ours to touch); it is refused, not delivered.
func TestSyncUnitsOutcomeNeverConfiguredIsRefused(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("quiet.service", envDir, "quiet.example.com")
	upsertStamped(t, reg, "quiet.example.com", "quiet.service", func(r *registry.Route) { r.App = "quiet" })
	f.declare(t, Declaration{Host: "quiet.example.com", Account: "bab", App: "quiet", Unit: "quiet.service"})

	_, calls := syncWithOutcomes(t, ctx, reg, s, priv, envDir, f)
	if len(calls) != 1 || calls[0].state != "refused" || !strings.Contains(calls[0].reason, "bab/quiet") {
		t.Fatalf("Outcome calls = %+v, want one refused naming bab/quiet", calls)
	}
	if _, err := os.Stat(filepath.Join(envDir, "quiet.example.com.env")); !os.IsNotExist(err) {
		t.Fatal("a never-configured route must get no env file")
	}
}

// The tripwire abandons the pass before any mutation: every declared host
// is refused with the reason printed.
func TestSyncUnitsOutcomeTripwireRefusesEveryDeclaredHost(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	f.onProbe = func(call int) {
		if call == 1 {
			f.declare(t, Declaration{Host: "relay.example.com", Account: "bab", App: "relay", Unit: "other.service"})
		}
	}
	out, calls := syncWithOutcomes(t, ctx, reg, s, priv, envDir, f)
	if len(calls) != 1 || calls[0].state != "refused" || !strings.Contains(calls[0].reason, "changed during this pass") {
		t.Fatalf("Outcome calls = %+v, want one refused with the tripwire's reason", calls)
	}
	if !strings.Contains(out, "  config sync: "+calls[0].reason+"\n") {
		t.Fatalf("reason %q is not the printed tripwire line:\n%s", calls[0].reason, out)
	}
}

// With the declaration file unreadable no host is known to be declared,
// so nothing is reported; with no lock, nothing was planned.
func TestSyncUnitsOutcomeNothingWithoutDeclarationsOrLock(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	f.declRaw(t, "not json")
	if _, calls := syncWithOutcomes(t, ctx, reg, s, priv, envDir, f); len(calls) != 0 {
		t.Fatalf("unreadable declarations: Outcome calls = %+v, want none", calls)
	}
	f.declare(t, f.declared...)
	f.lockErr = errors.New("held elsewhere")
	if _, calls := syncWithOutcomes(t, ctx, reg, s, priv, envDir, f); len(calls) != 0 {
		t.Fatalf("no lock: Outcome calls = %+v, want none", calls)
	}
}

func TestSyncUnitsOutcomeNilIsSafe(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	f.states["console.service"] = UnitState{ID: "console.service", LoadState: "loaded", EnvFiles: []string{"/etc/console/hand.env"}}
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	stampDeclared(t, f, reg, "console.example.com", "console.service", nil)
	f.declared = append(f.declared, Declaration{Host: "gone.example.com", Account: "bab", App: "relay", Unit: "gone.service"})
	f.declare(t, f.declared...)
	if f.ops().Outcome != nil {
		t.Fatal("the fake's ops must leave Outcome nil for this test")
	}
	syncOnce(t, ctx, reg, s, priv, envDir, f)
	if len(f.restarted) != 1 || f.restarted[0] != "relay.service" || hasPending(f.root, "relay.service") {
		t.Fatalf("restarted=%v pending=%v, want relay.service delivered as before", f.restarted, hasPending(f.root, "relay.service"))
	}
	if _, err := os.Stat(filepath.Join(envDir, "console.example.com.env")); !os.IsNotExist(err) {
		t.Fatal("the refused route must get no env file")
	}
}

// TestSyncUnitsGatedRestartRetriesAfterAdmission is the real config-sync
// composition under a managed box's root gate (internal/host
// managedGatedUnitOps refuses Restart while root has not admitted the box):
// while joining the named unit's restart is refused, nothing runs and the
// pending marker stays; once admitted the next pass restarts it and clears.
func TestSyncUnitsGatedRestartRetriesAfterAdmission(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	f := newFakeUnits(t)
	f.loaded("relay.service", envDir, "relay.example.com")
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)
	joining := true
	ops := f.ops()
	restart := ops.Restart
	ops.Restart = func(unit string) error {
		if joining {
			return errors.New("managed box is joining its fleet: root has not admitted it")
		}
		return restart(unit)
	}
	pass := func() {
		captureStdout(t, func() {
			_ = SyncUnits(ctx, reg, s, testKeys(t, priv, nil), envDir, noHostRestart(t), nil, ops)
		})
	}
	pass()
	if len(f.restarted) != 0 || !hasPending(f.root, "relay.service") {
		t.Fatalf("joining: restarted=%v pending=%v", f.restarted, hasPending(f.root, "relay.service"))
	}
	pass()
	if len(f.restarted) != 0 || !hasPending(f.root, "relay.service") {
		t.Fatal("joining: a second pass restarted or dropped the owed restart")
	}
	joining = false
	pass()
	if len(f.restarted) != 1 || f.restarted[0] != "relay.service" || hasPending(f.root, "relay.service") {
		t.Fatalf("admitted: restarted=%v pending=%v", f.restarted, hasPending(f.root, "relay.service"))
	}
}
