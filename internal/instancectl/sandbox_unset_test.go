package instancectl

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
)

// TestDemoBoxUnsetSandboxRefusesAdmission (gVisor flagship plan, slice
// 2.1): root's control service built the way runWithClaim builds it, from a
// demo box's environment that names no sandbox (or says auto), admits no
// demo start and no build, and its /ready says the sandbox is unset. The
// same box with an explicit systemd passes the sandbox gate.
func TestDemoBoxUnsetSandboxRefusesAdmission(t *testing.T) {
	for _, mode := range []string{"", "auto", "systemd"} {
		t.Run("mode="+mode, func(t *testing.T) {
			env := map[string]string{"CARLOS_DEMO_BOX": "1", "CARLOS_DEMO_ACCOUNT": "demo", "CARLOS_DEMO_FLEET": "demo", "CARLOS_DEMO_DOMAIN": "demo.example", "CARLOS_EXEC_SANDBOX": mode}
			get := func(k string) string { return env[k] }
			settings := SandboxSettingsFromEnvironment(get)
			cfg, _, err := ControlConfig(get, settings)
			if err != nil {
				t.Fatalf("control configuration refused: %v", err)
			}
			s := &Server{SandboxConfigured: settings.Configured, SandboxEffective: settings.Effective, SandboxConfigErr: settings.Err, DemoBox: cfg.BoxMode(), DemoConfig: cfg}
			h := s.Handler()
			unset := mode != "systemd"
			for _, door := range []struct{ method, path string }{
				{"POST", "/start?host=bright-otter-42.demo.example&role=run"},
				{"POST", "/demo-build"},
				{"GET", "/demo-build/ready"},
			} {
				w := httptest.NewRecorder()
				h.ServeHTTP(w, httptest.NewRequest(door.method, door.path, strings.NewReader("{}")))
				refused := w.Code == http.StatusServiceUnavailable && strings.Contains(w.Body.String(), execsandbox.ErrUnset.Error())
				if refused != unset {
					t.Fatalf("%s %s: %d %q; want refused as unset %v", door.method, door.path, w.Code, w.Body, unset)
				}
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", "/ready", nil))
			var rep ProbeReport
			if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil || rep.ExecSandbox == nil {
				t.Fatalf("/ready: %d %s %v", w.Code, w.Body, err)
			}
			if unset {
				if w.Code != http.StatusServiceUnavailable || rep.ExecSandbox.Configured != execsandbox.Unset || rep.ExecSandbox.Ready || rep.ExecSandbox.Blocked != execsandbox.ErrUnset.Error() {
					t.Fatalf("/ready: %d %+v; want not ready, configured unset", w.Code, *rep.ExecSandbox)
				}
				if _, err := s.SandboxBuildFamily(context.Background()); !errors.Is(err, execsandbox.ErrUnset) {
					t.Fatalf("build family: %v", err)
				}
			} else if rep.ExecSandbox.Configured != execsandbox.Systemd || rep.ExecSandbox.Blocked == execsandbox.ErrUnset.Error() {
				t.Fatalf("/ready: %+v; want configured systemd", *rep.ExecSandbox)
			}
		})
	}
}
