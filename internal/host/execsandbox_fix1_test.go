package host

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
)

func TestSandboxFix1ControlMarkerRestarts(t *testing.T) {
	raw, err := unitsFS.ReadFile("units/" + claimControlUnit)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		cfg     claimUnitSettings
		restart bool
	}{
		{"ordinary", claimUnitSettings{}, false},
		{"claims", claimUnitSettings{enabled: true, data: "/data", opt: "/opt/carlos"}, true},
		{"demo", claimUnitSettings{demo: demo.Config{Account: "demo", Fleet: "dev", Domain: "demo.example"}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := claimUnitContent(claimControlUnit, raw, tc.cfg)
			after := append(bytes.Clone(before), []byte("# next revision\n")...)
			calls := 0
			if err := restartClaimControl("unused", before, after, func(...string) (string, error) { calls++; return "", nil }); err != nil {
				t.Fatal(err)
			}
			if (calls != 0) != tc.restart {
				t.Fatalf("restart calls=%d", calls)
			}
			if bytes.Contains(before, []byte(claimControlUnset)) == tc.cfg.enabled {
				t.Fatal("claim environment masking does not match rendering")
			}
			if claimControlRendered(before) != tc.restart {
				t.Fatal("rendering marker")
			}
			if strings.Count(string(before), claimControlEnvironment) != 1 {
				t.Fatal("host.env must load exactly once")
			}
		})
	}
	if claimControlChanged(bytes.ReplaceAll(raw, []byte(claimControlEnvironment), nil), raw) {
		t.Fatal("ordinary upgrade restarted control")
	}
}

func TestSandboxFix1MalformedControlInstallers(t *testing.T) {
	raw, err := unitsFS.ReadFile("units/" + claimControlUnit)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"ordinary", "claims", "demo", "historical claims"} {
		for _, installer := range []string{"bootstrap", "apply", "repair"} {
			t.Run(mode+"/"+installer, func(t *testing.T) {
				root := t.TempDir()
				etc := filepath.Join(root, "etc")
				unitDir := filepath.Join(etc, "systemd/system")
				cfg := claimUnitSettings{}
				if mode == "claims" || mode == "historical claims" {
					cfg = claimUnitSettings{enabled: true, data: "/data", opt: "/opt/carlos"}
				}
				if mode == "demo" {
					cfg.demo = demo.Config{Account: "demo", Fleet: "dev", Domain: "demo.example"}
				}
				before := claimUnitContent(claimControlUnit, raw, cfg)
				if mode == "historical claims" {
					before = bytes.ReplaceAll(before, []byte(claimControlMarker), nil)
				}
				before = append(bytes.Clone(before), []byte("# installed revision\n")...)
				write := func(path string, b []byte) {
					t.Helper()
					if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, b, 0644); err != nil {
						t.Fatal(err)
					}
				}
				write(filepath.Join(unitDir, claimControlUnit), before)
				write(filepath.Join(etc, "carlos/host.env"), []byte("CARLOS_HOST_CLAIM=1\nOTHER='unterminated\n"))
				switch installer {
				case "bootstrap":
					if err := bootstrap(root, nil); err != nil {
						t.Fatal(err)
					}
				case "apply":
					f := newApplyFixture(t, "stable", "v1.0.0")
					f.a.etcDir = etc
					staged := t.TempDir()
					if err := bootstrap(staged, nil); err != nil {
						t.Fatal(err)
					}
					if err := f.a.installUnits(t.Context(), staged, nil); err != nil {
						t.Fatal(err)
					}
				case "repair":
					ensureSystemUnits(etc, filepath.Join(root, "lock"), func(...string) (string, error) { return "", nil }, func(...string) (string, error) { return "inactive\n", nil }, t.Logf)
				}
				got, err := os.ReadFile(filepath.Join(unitDir, claimControlUnit))
				if err != nil {
					t.Fatal(err)
				}
				if mode != "ordinary" {
					if !bytes.Equal(got, before) {
						t.Fatal("lost installed claim/demo unit")
					}
					return
				}
				if !bytes.Equal(got, raw) {
					t.Fatal("ordinary unit was frozen instead of repaired")
				}
				if !bytes.Contains(got, []byte("\nUnsetEnvironment=CARLOS_HOST_CLAIM\n")) {
					t.Fatal("flag-off rendering can enter claims through host.env")
				}
			})
		}
	}
}

func TestSandboxFix1ClaimServer(t *testing.T) {
	for _, mode := range []string{"invalid", "gvisor", "gvisor-demo"} {
		env := map[string]string{"CARLOS_HOST_CLAIM": "1", "CARLOS_EXEC_SANDBOX": mode}
		if mode == "gvisor-demo" {
			env["CARLOS_EXEC_SANDBOX"] = "gvisor"
			env["CARLOS_DEMO_BOX"] = "1"
			env["CARLOS_DEMO_ACCOUNT"] = "demo"
			env["CARLOS_DEMO_FLEET"] = "dev"
			env["CARLOS_DEMO_DOMAIN"] = "demo.example"
		}
		get := func(k string) string { return env[k] }
		settings := instancectl.SandboxSettingsFromEnvironment(get)
		cfg, claims, err := instancectl.ControlConfig(get, settings)
		if err != nil || !claims {
			t.Fatalf("claim server not selected: %v %v", claims, err)
		}
		ctx := context.WithValue(context.Background(), claimEntryKey{}, claimEntry{FlagRead: true, Enabled: true, Assembly: &ClaimAssembly{}})
		seen := []string{}
		claim := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen = append(seen, r.URL.Path); w.WriteHeader(204) })
		runClaimControl(ctx, nil, claim, func(_ []string, h, held http.Handler, _ func(string) (string, string, error), e *instancectl.EgressAsserter) {
			s := &instancectl.Server{DemoBox: cfg.BoxMode(), ClaimStop: h, SandboxConfigured: settings.Configured, SandboxEffective: settings.Effective, SandboxConfigErr: settings.Err}
			for _, path := range []string{"/claim/stop", "/claim/retire", "/claim/execution", "/claim/journal", "/claim/writers-stopped", "/claim/recovery-rebind"} {
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, httptest.NewRequest("POST", path, nil))
				if w.Code != 204 {
					t.Fatalf("%s: %d", path, w.Code)
				}
			}
			for _, path := range []string{"/stop", "/reset", "/sweep", "/parent", "/size", "/claim/launch"} {
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, httptest.NewRequest("POST", path, nil))
				if w.Code != 503 {
					t.Fatalf("%s: %d", path, w.Code)
				}
			}
		})
		if len(seen) != 6 {
			t.Fatal(seen)
		}
	}
}

func TestSandboxFix1DemoClaimsFatal(t *testing.T) {
	env := map[string]string{"CARLOS_DEMO_BOX": "1", "CARLOS_DEMO_ACCOUNT": "demo", "CARLOS_DEMO_FLEET": "dev", "CARLOS_DEMO_DOMAIN": "demo.example", "CARLOS_HOST_CLAIM": "1"}
	for _, mode := range []string{"invalid", "systemd", "auto", "gvisor"} {
		env["CARLOS_EXEC_SANDBOX"] = mode
		get := func(k string) string { return env[k] }
		s := instancectl.SandboxSettingsFromEnvironment(get)
		_, claims, err := instancectl.ControlConfig(get, s)
		if !claims || (err == nil) != (s.Err == execsandbox.ErrClaims) {
			t.Fatalf("%s: claims=%v err=%v sandbox=%v", mode, claims, err, s.Err)
		}
	}
}

func TestSandboxFix1SharedConfiguration(t *testing.T) {
	for _, mode := range []string{"", "auto", "systemd", "gvisor", "bad", " gvisor"} {
		for _, demoBox := range []bool{false, true} {
			for _, claims := range []bool{false, true} {
				env := map[string]string{"CARLOS_EXEC_SANDBOX": mode}
				if demoBox {
					env["CARLOS_DEMO_BOX"] = "1"
					env["CARLOS_DEMO_ACCOUNT"] = "demo"
					env["CARLOS_DEMO_FLEET"] = "dev"
					env["CARLOS_DEMO_DOMAIN"] = "demo.example"
				}
				if claims {
					env["CARLOS_HOST_CLAIM"] = "1"
				}
				reads := 0
				get := func(k string) string {
					if k == "CARLOS_EXEC_SANDBOX" {
						reads++
					}
					return env[k]
				}
				c, e, err := execSandboxConfig(get)
				if reads != 1 {
					t.Fatalf("agent resolved %d times", reads)
				}
				reads = 0
				s := instancectl.SandboxSettingsFromEnvironment(get)
				if reads != 1 || c != s.Configured || e != s.Effective || err != s.Err {
					t.Fatalf("root and agent differ: %s/%v/%v", mode, demoBox, claims)
				}
			}
		}
	}
}
