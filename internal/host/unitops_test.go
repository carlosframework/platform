package host

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/namedunits"
	"github.com/carlosframework/platform/internal/provision"
)

func TestParseSystemctlShowBatched(t *testing.T) {
	out := []byte("Id=relay.service\nLoadState=loaded\nEnvironmentFiles=/etc/carlos/apps/relay.example.com.env (ignore_errors=yes)\n" +
		"\n" +
		"Id=real.service\nLoadState=loaded\nEnvironmentFiles=/data/x.env (ignore_errors=no)\nEnvironmentFiles=/etc/carlos/apps/h.env (ignore_errors=yes)\n" +
		"\n" +
		"Id=gone.service\nLoadState=not-found\nEnvironmentFiles=\n")
	got, err := parseSystemctlShow(out, []string{"relay.service", "alias.service", "gone.service"})
	if err != nil {
		t.Fatal(err)
	}
	if st := got["relay.service"]; st.ID != "relay.service" || st.LoadState != "loaded" ||
		strings.Join(st.EnvFiles, ",") != "/etc/carlos/apps/relay.example.com.env" {
		t.Fatalf("relay: %+v", st)
	}
	// The second block was asked for as alias.service and answered as
	// real.service: keyed by the name asked, Id carries the canonical one.
	if st := got["alias.service"]; st.ID != "real.service" || strings.Join(st.EnvFiles, ",") != "/data/x.env,/etc/carlos/apps/h.env" {
		t.Fatalf("alias: %+v", st)
	}
	if st := got["gone.service"]; st.LoadState != "not-found" || len(st.EnvFiles) != 0 {
		t.Fatalf("gone: %+v", st)
	}
}

func TestParseSystemctlShowCountMismatchIsAnError(t *testing.T) {
	if _, err := parseSystemctlShow([]byte("Id=a.service\nLoadState=loaded\n"), []string{"a.service", "b.service"}); err == nil {
		t.Fatal("a short batch cannot be attributed positionally and must be an error")
	}
}

func TestParseSystemctlShowSpaceSeparatedEnvFiles(t *testing.T) {
	// Some systemd versions print the list on one line.
	out := []byte("Id=a.service\nLoadState=loaded\nEnvironmentFiles=/x.env (ignore_errors=no) /y.env (ignore_errors=yes)\n")
	got, err := parseSystemctlShow(out, []string{"a.service"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got["a.service"].EnvFiles, ",") != "/x.env,/y.env" {
		t.Fatalf("EnvFiles = %v", got["a.service"].EnvFiles)
	}
}

// The production ops carry the base layer's directory (console config
// design §4.1): without it every drop-in would list a base file under the
// empty path.
func TestProductionUnitOpsNameTheBaseDir(t *testing.T) {
	ops := productionUnitOps("/etc/carlos/apps")
	if ops.BaseEnvDir != "/etc/carlos/units" || ops.DropInRoot != "/etc/systemd/system" {
		t.Fatalf("BaseEnvDir=%q DropInRoot=%q", ops.BaseEnvDir, ops.DropInRoot)
	}
}

// Invariant A reads one file, and it is the file the release path reads.
func TestProductionUnitOpsDeclarationIsTheReleasePathsFile(t *testing.T) {
	ops := productionUnitOps("/etc/carlos/apps")
	if ops.NamedUnitsPath != rootNamedUnits || rootNamedUnits != "/etc/carlos/named-units.json" {
		t.Fatalf("NamedUnitsPath = %q, want %q", ops.NamedUnitsPath, rootNamedUnits)
	}
}

// The declaration installer takes the config-sync flock a pass holds, so
// an install blocks until the pass releases it; it validates before it
// takes the lock, and the file lands atomically at 0644.
func TestInstallNamedUnitsWaitsForTheConfigSyncLock(t *testing.T) {
	noConsoleGuard(t)
	dir := t.TempDir()
	dst := filepath.Join(dir, "named-units.json")
	body := []byte(`{"schema":1,"units":[{"host":"relay.example.com","account":"bab","app":"relay","unit":"relay.service","addr":"127.0.0.1:8451","health":{"path":"/ready"}}]}`)
	if _, err := InstallNamedUnits(dir, dst, []byte(`{"schema":1,"units":[]}garbage`)); err == nil {
		t.Fatal("an invalid file was installed")
	}
	if err := appconfig.ValidateDeclarations(body); err != nil {
		t.Fatal(err)
	}
	unlock, err := lockConfigSync(dir + "/.sync")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := InstallNamedUnits(dir, dst, body); done <- err }()
	select {
	case err := <-done:
		t.Fatalf("install finished while the pass held the lock: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := os.Stat(dst); err == nil {
		t.Fatal("the file appeared while the lock was held")
	}
	unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("install did not proceed once the lock was released")
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != string(body) {
		t.Fatalf("installed = %q, %v", got, err)
	}
	if st, _ := os.Stat(dst); st.Mode().Perm() != 0o644 {
		t.Fatalf("mode = %o, want 0644", st.Mode().Perm())
	}
	if _, err := os.Stat(dst + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("temp file left behind")
	}
}

// The installer refuses what the release path's strict reading refuses:
// appconfig alone tolerates an unknown field and an entry without addr,
// and a file root then installed would cost the host its proof binding.
func TestInstallNamedUnitsRefusesWhatTheReleasePathRefuses(t *testing.T) {
	for name, body := range map[string]string{
		"unknown field": `{"schema":1,"units":[{"host":"a.example.com","app":"shop","unit":"shop.service","addr":"127.0.0.1:1","health":{"path":"/"},"extra":1}]}`,
		"no addr":       `{"schema":1,"units":[{"host":"a.example.com","app":"shop","unit":"shop.service","health":{"path":"/"}}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			noConsoleGuard(t)
			dir := t.TempDir()
			dst := filepath.Join(dir, "named-units.json")
			if _, err := InstallNamedUnits(dir, dst, []byte(body)); err == nil {
				t.Fatal("installed a file the release path refuses")
			}
			if _, err := os.Stat(dst); !os.IsNotExist(err) {
				t.Fatalf("dst exists after a refused install: %v", err)
			}
		})
	}
}

// noConsoleGuard makes the box's console-guard directory absent for one
// test, so an install never reads the machine's real /opt/carlos. The
// walk is a package variable: tests using it must not run in parallel.
func noConsoleGuard(t *testing.T) {
	t.Helper()
	prior := openConsoleGuardDir
	openConsoleGuardDir = func(string) (*os.File, error) { return nil, os.ErrNotExist }
	t.Cleanup(func() { openConsoleGuardDir = prior })
}

func TestCheckGuardRuleRefusesNonConsoleForGuardedHost(t *testing.T) {
	shopA := namedunits.Entry{Host: "a.example.com", App: "shop", Unit: "shop.service", Addr: "127.0.0.1:1", Health: &provision.Health{Path: "/"}}
	consoleA := namedunits.Entry{Host: "a.example.com", App: "console", Unit: "console.service", Addr: "127.0.0.1:8090", Health: &provision.Health{Path: "/healthz"}}
	shopB := namedunits.Entry{Host: "b.example.com", App: "shop", Unit: "shop-b.service", Addr: "127.0.0.1:2", Health: &provision.Health{Path: "/"}}
	if err := checkGuardRule([]namedunits.Entry{shopA, shopB}, "a.example.com", true); err == nil {
		t.Fatal("the guarded host was mapped to a non-console unit")
	}
	if err := checkGuardRule([]namedunits.Entry{consoleA, shopB}, "a.example.com", true); err != nil {
		t.Fatalf("the guarded host as console: %v", err)
	}
	accounted := consoleA
	accounted.Account = "bab"
	if err := checkGuardRule([]namedunits.Entry{accounted}, "a.example.com", true); err == nil {
		t.Fatal("the guarded console entry carried an account")
	}
	otherApp := consoleA
	otherApp.App = "shop"
	if err := checkGuardRule([]namedunits.Entry{otherApp}, "a.example.com", true); err == nil {
		t.Fatal("console.service under another app passed for the guarded host")
	}
	// Other hosts are not the guard's business, and an unguarded box has no rule.
	if err := checkGuardRule([]namedunits.Entry{shopB}, "a.example.com", true); err != nil {
		t.Fatalf("guarded host absent: %v", err)
	}
	if err := checkGuardRule([]namedunits.Entry{shopA, shopB}, "", false); err != nil {
		t.Fatalf("unguarded box: %v", err)
	}
}
