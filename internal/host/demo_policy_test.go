package host

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/demo"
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
		for _, want := range []string{"PrivateNetwork=yes", "RestrictAddressFamilies=\nRestrictAddressFamilies=AF_UNIX", "IPAddressAllow=\n", "IPAddressDeny=any", "MemoryMax=268435456", "CPUWeight=50", "CPUQuota=50%", "IOWeight=50"} {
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
	if err := os.WriteFile(env, []byte("CARLOS_DEMO_ACCOUNT=shop\nCARLOS_DEMO_FLEET=demo\nCARLOS_DEMO_DOMAIN=example.com\n"), 0600); err != nil {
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
	if err := os.WriteFile(env, []byte("CARLOS_DEMO_FLEET=demo\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readClaimUnitSettings(env); err == nil {
		t.Fatal("partial config accepted")
	}
}

func TestDemoPolicyMalformedEnvironment(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host.env")
	if err := os.WriteFile(path, []byte("CARLOS_DEMO_ACCOUNT=shop\nCARLOS_DEMO_FLEET=\"demo\nCARLOS_DEMO_DOMAIN=example.com\n"), 0600); err != nil {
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
		if err := os.WriteFile(filepath.Join(etc, "carlos/host.env"), []byte("CARLOS_DEMO_ACCOUNT=shop\nCARLOS_DEMO_FLEET=demo\nCARLOS_DEMO_DOMAIN=example.com\n"), 0600); err != nil {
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
}
