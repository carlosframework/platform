package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/registry"
)

func TestDemoPolicyRoundTrip(t *testing.T) {
	root := t.TempDir()
	cfg := demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com"}
	if err := installDemoUnits(root, cfg); err != nil {
		t.Fatal(err)
	}
	for _, unit := range []string{"carlos-instance@.service", "carlos-instance-gen@.service"} {
		raw, err := os.ReadFile(filepath.Join(root, "etc/systemd/system", unit+".d/90-carlos-demo.conf"))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"PrivateNetwork=yes", "TemporaryFileSystem=/run:ro /var:ro", "InaccessiblePaths=\nInaccessiblePaths=/etc/carlos -/run/carlos-control -/run/carlos-mailer -/etc/carlos-mailer -/run/carlos-pusher -/etc/carlos-pusher -/run/carlos-image -/etc/carlos-inference -/var/lib/carlos-inference -/run/carlos-inference", "RestrictAddressFamilies=\nRestrictAddressFamilies=AF_UNIX", "IPAddressAllow=\n", "IPAddressDeny=any", "MemoryMax=268435456", "CPUWeight=50", "CPUQuota=50%", "IOWeight=50"} {
			if !strings.Contains(string(raw), want) {
				t.Fatalf("missing %q in %s", want, raw)
			}
		}
	}
	ordinary := t.TempDir()
	if err := installDemoUnits(ordinary, demo.Config{}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(ordinary)
	if err != nil || len(entries) != 0 {
		t.Fatalf("ordinary install: %v %v", entries, err)
	}
}

func TestDemoPolicyBoxEnvironment(t *testing.T) {
	root := t.TempDir()
	env := filepath.Join(root, "host.env")
	if err := os.WriteFile(env, []byte("CARLOS_DEMO_BOX=1\nCARLOS_DEMO_ACCOUNT=shop\nCARLOS_DEMO_FLEET=demo\nCARLOS_DEMO_DOMAIN=example.com\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := readClaimUnitSettings(env)
	if err != nil || !cfg.demo.BoxMode() {
		t.Fatalf("config %+v %v", cfg, err)
	}
	raw, err := unitsFS.ReadFile("units/" + claimControlUnit)
	if err != nil {
		t.Fatal(err)
	}
	rendered := claimUnitContent(claimControlUnit, raw, cfg)
	if !strings.Contains(string(rendered), claimControlEnvironment) {
		t.Fatal("root did not receive demo configuration")
	}
	if strings.Contains(string(rendered), "StateDirectory=carlos-claims") {
		t.Fatal("demo mode enabled claims machinery")
	}
	if err := os.WriteFile(env, []byte("CARLOS_DEMO_BOX=1\nCARLOS_DEMO_FLEET=demo\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readClaimUnitSettings(env); err == nil {
		t.Fatal("partial config accepted")
	}
}

func TestDemoPolicyMalformedEnvironment(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host.env")
	if err := os.WriteFile(path, []byte("CARLOS_DEMO_BOX=1\nCARLOS_DEMO_ACCOUNT=shop\nCARLOS_DEMO_FLEET=\"demo\nCARLOS_DEMO_DOMAIN=example.com\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readClaimUnitSettings(path); !errors.Is(err, demo.ErrConfig) {
		t.Fatalf("malformed demo configuration could use ordinary bootstrap fallback: %v", err)
	}
}

func TestDemoPolicyBoxInstallers(t *testing.T) {
	writeEnv := func(etc string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(etc, "carlos"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(etc, "carlos/host.env"), []byte("CARLOS_DEMO_BOX=1\nCARLOS_DEMO_ACCOUNT=shop\nCARLOS_DEMO_FLEET=demo\nCARLOS_DEMO_DOMAIN=example.com\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(etc string) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(etc, "systemd/system", claimControlUnit))
		if err != nil || !strings.Contains(string(raw), claimControlEnvironment) {
			t.Fatalf("root environment: %s %v", raw, err)
		}
		for _, unit := range []string{"carlos-instance@.service", "carlos-instance-gen@.service"} {
			raw, err := os.ReadFile(filepath.Join(etc, "systemd/system", unit+".d/90-carlos-demo.conf"))
			if err != nil || !strings.Contains(string(raw), "PrivateNetwork=yes") {
				t.Fatalf("%s: %s %v", unit, raw, err)
			}
		}
	}
	stage := t.TempDir()
	writeEnv(filepath.Join(stage, "etc"))
	if err := bootstrap(stage, nil); err != nil {
		t.Fatal(err)
	}
	check(filepath.Join(stage, "etc"))
	f := newApplyFixture(t, "stable", "v1.0.0")
	writeEnv(f.a.etcDir)
	if err := f.a.installUnits(t.Context(), stage, nil); err != nil {
		t.Fatal(err)
	}
	check(f.a.etcDir)
	etc := t.TempDir()
	writeEnv(etc)
	var calls []string
	ctl := func(args ...string) (string, error) { calls = append(calls, strings.Join(args, " ")); return "", nil }
	probe := func(args ...string) (string, error) {
		if args[1] == dbReadSocketUnit {
			if args[0] == "is-active" {
				return "inactive\n", systemctlExit(3)
			}
			return "disabled\n", systemctlExit(1)
		}
		if args[0] == "is-active" {
			return "active\n", nil
		}
		return "enabled\n", nil
	}
	lock := filepath.Join(t.TempDir(), "lock")
	ensureSystemUnits(etc, lock, ctl, probe, t.Logf)
	check(etc)
	calls = nil
	ensureSystemUnits(etc, lock, ctl, probe, t.Logf)
	if len(calls) != 0 {
		t.Fatalf("unchanged demo rewrote units: %v", calls)
	}

	if err := os.WriteFile(filepath.Join(etc, "carlos/host.env"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	ensureSystemUnits(etc, lock, ctl, probe, t.Logf)
	if !strings.Contains(strings.Join(calls, "\n"), "daemon-reload") {
		t.Fatalf("removed drop-ins not reloaded: %v", calls)
	}
	for _, unit := range []string{"carlos-instance@.service", "carlos-instance-gen@.service"} {
		if _, err := os.Stat(filepath.Join(etc, "systemd/system", unit+".d/90-carlos-demo.conf")); !os.IsNotExist(err) {
			t.Fatalf("disabled box kept drop-in: %v", err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(etc, "systemd/system", claimControlUnit))
	if err != nil || claimControlRendered(raw) {
		t.Fatalf("disabled box kept claim/demo rendering: %v", err)
	}
}

func TestDemoPolicyOrdinarySpawn(t *testing.T) {
	calls := 0
	hook := demoPolicyHook(func(string) string { return "" }, nil, nil, func(context.Context, string, string) error { calls++; return nil })
	if err := hook(t.Context(), "shop.example.com", "v1"); err != nil || calls != 1 {
		t.Fatalf("ordinary spawn %v calls %d", err, calls)
	}
}
func TestDemoPolicyRemoveDropIns(t *testing.T) {
	dir := t.TempDir()
	cfg := demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com"}
	if _, err := installDemoUnitsIn(dir, cfg); err != nil {
		t.Fatal(err)
	}
	changed, err := installDemoUnitsIn(dir, demo.Config{})
	if err != nil || !changed {
		t.Fatalf("remove changed=%v err=%v", changed, err)
	}
	for _, unit := range []string{"carlos-instance@.service", "carlos-instance-gen@.service"} {
		if _, err := os.Stat(filepath.Join(dir, unit+".d/90-carlos-demo.conf")); !os.IsNotExist(err) {
			t.Fatalf("drop-in remains: %v", err)
		}
	}
	if changed, err := installDemoUnitsIn(dir, demo.Config{}); changed || err != nil {
		t.Fatalf("second removal: %v %v", changed, err)
	}
}
func TestDemoPolicyUnrelatedMalformedEnvironment(t *testing.T) {
	for _, prefix := range []string{"# CARLOS_DEMO_BOX=1\n", "CARLOS_DEMO_BUILD_WORKER=1\n", "CARLOS_DEMO_ACCOUNT=shop\n", "CARLOS_DEMO_BOX=\n"} {
		path := filepath.Join(t.TempDir(), "host.env")
		if err := os.WriteFile(path, []byte(prefix+"UNRELATED=\"bad\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readClaimUnitSettings(path); err == nil || errors.Is(err, demo.ErrConfig) {
			t.Fatalf("%q: unrelated parse error reclassified: %v", prefix, err)
		}
	}
}

func TestDemoPolicyExistingRouteGate(t *testing.T) {
	for _, marker := range []registry.Route{{DemoID: "id"}, {DemoHost: "shop.example.com"}, {DemoExpiresAt: 1}, {DemoLifetime: "life"}} {
		called := false
		gate := demoRouteGate(func(string) string { return "" }, func(context.Context, registry.Route) error { called = true; return nil })
		if err := gate(t.Context(), marker); !errors.Is(err, demo.ErrPolicy) || called {
			t.Fatalf("marked route admitted: %v %v", err, called)
		}
		if !demoDisabledFor(func(string) string { return "" }, nil)(marker) {
			t.Fatal("marked route not disabled")
		}
	}
	calls := 0
	getenv := func(k string) string {
		return map[string]string{"CARLOS_DEMO_ACCOUNT": "shop", "CARLOS_DEMO_FLEET": "demo", "CARLOS_DEMO_DOMAIN": "example.com"}[k]
	}
	gate := demoRouteGate(getenv, func(context.Context, registry.Route) error { calls++; return nil })
	if err := gate(t.Context(), registry.Route{}); err != nil || calls != 1 {
		t.Fatalf("ordinary route: %v %d", err, calls)
	}
	if demoDisabledFor(getenv, func(registry.Route) bool { return false })(registry.Route{}) {
		t.Fatal("tuple disabled ordinary route")
	}
	if !demoDisabledFor(getenv, func(registry.Route) bool { return true })(registry.Route{}) {
		t.Fatal("lost existing disabled gate")
	}
	if demoPolicyHook(getenv, nil, nil, nil) != nil {
		t.Fatal("ordinary nil hook changed")
	}
}

func TestDemoPolicyConsoleTupleDoesNotConfigureBox(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host.env")
	if err := os.WriteFile(path, []byte("CARLOS_DEMO_ACCOUNT=shop\nCARLOS_DEMO_FLEET=demo\nCARLOS_DEMO_DOMAIN=example.com\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := readClaimUnitSettings(path)
	if err != nil || cfg.demo.BoxMode() {
		t.Fatalf("console tuple enabled box: %+v %v", cfg, err)
	}
	raw, err := unitsFS.ReadFile("units/" + claimControlUnit)
	if err != nil {
		t.Fatal(err)
	}
	if string(claimUnitContent(claimControlUnit, raw, cfg)) != string(raw) {
		t.Fatal("ordinary control unit changed")
	}
}

func TestDemoPolicyRemovalWarningsRetry(t *testing.T) {
	warnings := captureLogBuffer(t)
	for _, obstruction := range []string{"parent-file", "nonempty-drop-in-directory"} {
		t.Run(obstruction, func(t *testing.T) {
			dir := t.TempDir()
			badDir := filepath.Join(dir, "carlos-instance@.service.d")
			bad := filepath.Join(badDir, "90-carlos-demo.conf")
			if obstruction == "parent-file" {
				if err := os.WriteFile(badDir, nil, 0644); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.MkdirAll(bad, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(bad, "keep"), nil, 0644); err != nil {
					t.Fatal(err)
				}
			}
			goodDir := filepath.Join(dir, "carlos-instance-gen@.service.d")
			if err := os.Mkdir(goodDir, 0755); err != nil {
				t.Fatal(err)
			}
			good := filepath.Join(goodDir, "90-carlos-demo.conf")
			if err := os.WriteFile(good, []byte(demoNetworkDropIn), 0644); err != nil {
				t.Fatal(err)
			}
			warnings.Reset()
			changed, err := installDemoUnitsIn(dir, demo.Config{})
			if err != nil || !changed {
				t.Errorf("ordinary cleanup must continue: changed=%v err=%v", changed, err)
			}
			if !strings.Contains(warnings.String(), bad) || !strings.Contains(warnings.String(), "retry") {
				t.Errorf("missing path/retry warning: %q", warnings.String())
			}
			if _, err := os.Stat(good); !os.IsNotExist(err) {
				t.Errorf("other drop-in not removed: %v", err)
			}
			// An enabled demo box must still refuse an unreadable drop-in.
			if _, err := installDemoUnitsIn(dir, demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com"}); err == nil {
				t.Error("demo install ignored obstruction")
			}
			if err := os.RemoveAll(badDir); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(badDir, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(bad, []byte(demoNetworkDropIn), 0644); err != nil {
				t.Fatal(err)
			}
			warnings.Reset()
			if changed, err := installDemoUnitsIn(dir, demo.Config{}); err != nil || !changed {
				t.Fatalf("next pass did not retry: %v %v", changed, err)
			}
			if changed, err := installDemoUnitsIn(dir, demo.Config{}); err != nil || changed {
				t.Fatalf("absent drop-in: %v %v", changed, err)
			}
			if warnings.Len() != 0 {
				t.Errorf("successful/absent cleanup warned: %s", warnings)
			}
		})
	}
}

func TestDemoPolicyOrdinaryInstallersIgnoreRemovalFailure(t *testing.T) {
	obstruct := func(unitDir string) {
		t.Helper()
		if err := os.MkdirAll(unitDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(unitDir, "carlos-instance@.service.d"), nil, 0644); err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	obstruct(filepath.Join(root, "etc/systemd/system"))
	if err := bootstrap(root, nil); err != nil {
		t.Fatalf("ordinary bootstrap: %v", err)
	}

	stage := t.TempDir()
	if err := bootstrap(stage, nil); err != nil {
		t.Fatal(err)
	}
	f := newApplyFixture(t, "stable", "v1.0.0")
	obstruct(filepath.Join(f.a.etcDir, "systemd/system"))
	if err := f.a.installUnits(t.Context(), stage, nil); err != nil {
		t.Fatalf("ordinary apply: %v", err)
	}
}

type demoModeProbe struct {
	calls int
	err   error
}

func (p *demoModeProbe) ReadyDemo(context.Context) error { p.calls++; return p.err }
func TestDemoPolicyRequiresRootMode(t *testing.T) {
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if err := reg.Upsert(registry.Route{Host: "shop.example.com", DemoID: "demo"}); err != nil {
		t.Fatal(err)
	}
	getenv := func(k string) string {
		return map[string]string{"CARLOS_DEMO_BOX": "1", "CARLOS_DEMO_ACCOUNT": "shop", "CARLOS_DEMO_FLEET": "demo", "CARLOS_DEMO_DOMAIN": "example.com"}[k]
	}
	rootErr := errors.New("root is in ordinary mode")
	root := &demoModeProbe{err: rootErr}
	calls := 0
	hook := demoPolicyHook(getenv, reg, root, func(context.Context, string, string) error { calls++; return nil })
	for range 2 {
		if err := hook(t.Context(), "shop.example.com", "v1"); !errors.Is(err, rootErr) {
			t.Fatalf("missing root refusal: %v", err)
		}
	}
	if calls != 0 || root.calls != 2 {
		t.Fatalf("spawn=%d root probes=%d", calls, root.calls)
	}
	if err := demoPolicyHook(getenv, reg, nil, nil)(t.Context(), "shop.example.com", "v1"); !errors.Is(err, demo.ErrPolicy) {
		t.Fatalf("missing capability: %v", err)
	}
}
