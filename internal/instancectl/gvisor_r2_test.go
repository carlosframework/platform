package instancectl

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
)

func TestReadyHostEnvironmentProblemByMode(t *testing.T) {
	for _, mode := range []execsandbox.Effective{execsandbox.EffectiveSystemd, execsandbox.EffectiveGVisor} {
		t.Run(string(mode), func(t *testing.T) {
			s, _ := gvisorStartFixture(t)
			s.SandboxEffective = mode
			s.SandboxEnvironment = func() error { return errors.New("EXEC-SANDBOX-CONFIG: /etc/carlos/host.env: unreadable") }
			calls := 0
			s.Systemctl = func(context.Context, ...string) (string, error) {
				calls++
				return "", errors.New("must not query systemd")
			}
			for _, probeReady := range []bool{true, false} {
				s.report.Ready = probeReady
				rep, ready := s.Ready()
				want := mode == execsandbox.EffectiveSystemd && probeReady
				if ready != want || rep.Ready != want {
					t.Fatalf("ready=%v report=%+v want=%v", ready, rep, want)
				}
				if rep.ExecSandbox == nil || rep.ExecSandbox.Ready || !strings.Contains(rep.ExecSandbox.Blocked, "/etc/carlos/host.env") {
					t.Fatalf("missing environment diagnostic: %+v", rep.ExecSandbox)
				}
				status := http.StatusServiceUnavailable
				if ready {
					status = http.StatusOK
				}
				client := sandboxReportClient(t, status, rep, mode)
				if err := client.Ready(t.Context()); (err == nil) != want {
					t.Fatalf("agent Ready=%v want=%v", err, want)
				}
				state, _ := client.SandboxStatus(t.Context())
				if state.Blocked != rep.ExecSandbox.Blocked || state.Ready {
					t.Fatalf("agent lost diagnostic: %+v", state)
				}
			}
			if calls != 0 {
				t.Fatalf("systemctl calls=%d", calls)
			}
		})
	}
}

func TestNativeStopGVisorFilesGate(t *testing.T) {
	for _, state := range []string{"absent", "empty parents", "other host", "bundle", "skeleton", "symlink", "unreadable"} {
		for _, failProof := range []bool{false, true} {
			t.Run(state+map[bool]string{false: "/clean", true: "/proof-fails"}[failProof], func(t *testing.T) {
				s, calls := sandboxStopServer(t)
				root := t.TempDir()
				s.sandboxBundleRoot, s.sandboxRootfsRoot = filepath.Join(root, "bundles"), filepath.Join(root, "skeletons")
				for _, dir := range []string{s.sandboxBundleRoot, s.sandboxRootfsRoot} {
					if state != "absent" {
						if err := os.Mkdir(dir, 0700); err != nil {
							t.Fatal(err)
						}
					}
				}
				switch state {
				case "bundle", "skeleton", "other host":
					dir, id := s.sandboxBundleRoot, "run-demo.example"
					if state == "skeleton" {
						dir = s.sandboxRootfsRoot
					}
					if state == "other host" {
						id = "run-other.example"
					}
					if err := os.Mkdir(filepath.Join(dir, id), 0700); err != nil {
						t.Fatal(err)
					}
				case "symlink":
					if err := os.Symlink("missing", filepath.Join(s.sandboxBundleRoot, "run-demo.example")); err != nil {
						t.Fatal(err)
					}
				case "unreadable":
					s.sandboxBundleRoot = filepath.Join(root, "file")
					if err := os.WriteFile(s.sandboxBundleRoot, nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
				removed := false
				s.removeSandbox = func(string) error {
					if s.legacyStopping["demo.example"] == 0 {
						t.Error("cleanup outside fence")
					}
					removed = true
					return nil
				}
				base := s.Systemctl
				s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
					if s.legacyStopping["demo.example"] == 0 {
						t.Error("stop outside fence")
					}
					out, err := base(ctx, args...)
					if args[0] == "show" && failProof {
						return "", errors.New("proof unavailable")
					}
					return out, err
				}
				w := httptest.NewRecorder()
				s.handleStop(w, httptest.NewRequest("POST", "/stop?host=demo.example&role=run", nil))
				full := state == "bundle" || state == "skeleton" || state == "symlink"
				want := http.StatusNoContent
				if state == "unreadable" || full && failProof {
					want = http.StatusBadGateway
				}
				if w.Code != want {
					t.Fatalf("stop=%d %s want=%d calls=%v", w.Code, w.Body, want, *calls)
				}
				if full {
					joined := strings.Join(*calls, "\n")
					for _, unit := range []string{UnitName(RoleRun, "demo.example"), GVisorUnitName("demo.example")} {
						if !strings.Contains(joined, "show -p "+runProofProperties+" "+unit) {
							t.Fatalf("missing proof: %v", *calls)
						}
					}
					if removed == failProof {
						t.Fatalf("removed=%v proof failed=%v", removed, failProof)
					}
				} else if state != "unreadable" {
					if len(*calls) != 1 || (*calls)[0] != "stop "+UnitName(RoleRun, "demo.example") || removed {
						t.Fatalf("native stop diverged from main: %v removed=%v", *calls, removed)
					}
				}
			})
		}
	}
}

func TestNativeStopFailureAndJoinTimeoutKeepMainPath(t *testing.T) {
	for _, joinTimeout := range []bool{false, true} {
		t.Run(map[bool]string{false: "stop failure", true: "join timeout"}[joinTimeout], func(t *testing.T) {
			s := &Server{legacyJoin: time.Millisecond}
			if joinTimeout {
				_, finish, err := s.beginLegacyStart(t.Context(), "demo.example", s.nextConnSeq())
				if err != nil {
					t.Fatal(err)
				}
				defer finish()
			}
			calls := 0
			s.Systemctl = func(_ context.Context, args ...string) (string, error) {
				calls++
				if len(args) != 2 || args[0] != "stop" || args[1] != UnitName(RoleRun, "demo.example") {
					t.Fatalf("extra proof: %v", args)
				}
				return "control unavailable", errors.New("exit status 1")
			}
			w := httptest.NewRecorder()
			s.handleStop(w, httptest.NewRequest("POST", "/stop?host=demo.example&role=run", nil))
			if w.Code != http.StatusBadGateway || calls != 1 {
				t.Fatalf("stop=%d %s calls=%d", w.Code, w.Body, calls)
			}
			if !joinTimeout && w.Body.String() != "stop: control unavailable exit status 1\n" {
				t.Fatalf("main error changed: %q", w.Body.String())
			}
		})
	}
}
