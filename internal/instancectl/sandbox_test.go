package instancectl

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/execsandbox"
)

func TestSandboxIncompleteAdmission(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mode      execsandbox.Effective
		demo      bool
		configErr error
		want      string
	}{
		{"missing runtime", execsandbox.EffectiveGVisor, true, nil, "EXEC-SANDBOX-RUNSC"},
		{"ordinary box", execsandbox.EffectiveGVisor, false, nil, "EXEC-SANDBOX-UNSUPPORTED"},
		{"invalid ordinary", execsandbox.EffectiveSystemd, false, errors.New("EXEC-SANDBOX-CONFIG"), "EXEC-SANDBOX-CONFIG"},
		{"invalid demo", execsandbox.EffectiveSystemd, true, errors.New("EXEC-SANDBOX-CONFIG"), "EXEC-SANDBOX-CONFIG"},
		{"claims", execsandbox.EffectiveGVisor, true, errors.New("EXEC-SANDBOX-CLAIMS"), "EXEC-SANDBOX-CLAIMS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := &Server{CgroupRoot: t.TempDir(), removeSandbox: func(string) error { return nil }, SandboxBaseline: func() error { return nil }, DemoBuilder: sandboxTestBuilder{called: func() { calls++ }}, SandboxEffective: tc.mode, SandboxConfigErr: tc.configErr, DemoBox: tc.demo, Systemctl: func(_ context.Context, args ...string) (string, error) {
				calls++
				if args[0] == "show" {
					return systemd257Stopped(args[len(args)-1]), nil
				}
				return "", nil
			}, FixtureOK: func() error { calls++; return nil }, ProbeImage: func(string) error { calls++; return nil }}
			for _, path := range []string{"/start?host=demo.example&role=run", "/start?host=demo.example&role=sidecar", "/start?host=demo.example&role=run&gen=1", "/start?host=demo.example&runtime=rootfs", "/seed", "/cmd", "/tty", "/claim/launch", "/demo-build"} {
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, httptest.NewRequest("POST", path, nil))
				if w.Code != 503 || !strings.Contains(w.Body.String(), tc.want) {
					t.Errorf("%s: %d %s", path, w.Code, w.Body.String())
				}
			}
			for _, handler := range []func(http.ResponseWriter, *http.Request){s.handleDemoBuild, s.handleDemoBuildReady} {
				w := httptest.NewRecorder()
				handler(w, httptest.NewRequest("POST", "/demo-build", nil))
				if w.Code != 503 || !strings.Contains(w.Body.String(), tc.want) {
					t.Errorf("builder admission: %d %s", w.Code, w.Body.String())
				}
			}
			if err := s.initializeDemoBuilder(context.Background()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("builder initialization: %v", err)
			}
			s.RunProbe(context.Background())
			s.runRootfsProbe(context.Background())
			rep, ready := s.Ready()
			if ready || len(rep.Lines) == 0 || !strings.Contains(rep.Lines[0].Detail, tc.want) {
				t.Errorf("ready %+v", rep)
			}
			if calls != 0 {
				t.Fatalf("native effects: %d", calls)
			}
			for _, path := range []string{"/stop?host=demo.example&role=run", "/reset?host=demo.example&role=run", "/sweep"} {
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, httptest.NewRequest("POST", path, nil))
				if w.Code >= 400 || strings.Contains(w.Body.String(), "EXEC-SANDBOX") {
					t.Errorf("cleanup blocked: %s", w.Body.String())
				}
			}
			if calls == 0 {
				t.Fatal("cleanup did not reach systemctl")
			}
		})
	}
	t.Run("systemd callback unused", func(t *testing.T) {
		s := &Server{SandboxEffective: execsandbox.EffectiveSystemd, SandboxReady: func(context.Context) error { t.Fatal("systemd asked gvisor readiness"); return nil }}
		if err := s.sandboxAdmission(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("callback failure", func(t *testing.T) {
		s := &Server{SandboxBaseline: func() error { return nil }, SandboxRunsc: func(context.Context) error { return nil }, DemoBox: true, SandboxEffective: execsandbox.EffectiveGVisor, SandboxReady: func(context.Context) error { return errors.New("EXEC-SANDBOX-RUNSC: fixture") }}
		if err := s.sandboxAdmission(context.Background()); err == nil || !strings.Contains(err.Error(), "fixture") {
			t.Fatal(err)
		}
	})
}

type sandboxTestBuilder struct{ called func() }

func (b sandboxTestBuilder) Initialize(context.Context) error { b.called(); return nil }
func (b sandboxTestBuilder) Readiness(context.Context) (demobuild.WorkerReady, error) {
	b.called()
	return demobuild.WorkerReady{}, nil
}
func (b sandboxTestBuilder) GrantDeadline([]byte) (time.Time, error) {
	b.called()
	return time.Time{}, nil
}
func (b sandboxTestBuilder) Build(context.Context, []byte, io.Reader) (demobuild.BuildOutput, error) {
	b.called()
	return demobuild.BuildOutput{}, nil
}

func TestExecSandboxBaselineEveryReady(t *testing.T) {
	checks := 0
	s := &Server{DemoBox: true, SandboxEffective: execsandbox.EffectiveGVisor,
		SandboxBaseline: func() error {
			checks++
			if checks > 1 {
				return errors.New("EXEC-SANDBOX-BASELINE: journal")
			}
			return nil
		},
		SandboxRunsc: func(context.Context) error { return nil }, SandboxReady: func(context.Context) error { return nil }}
	s.Ready()
	rep, ready := s.Ready()
	if checks != 2 || ready || !strings.Contains(rep.Lines[0].Detail, "journal") {
		t.Fatalf("checks=%d ready=%v report=%+v", checks, ready, rep)
	}
}
