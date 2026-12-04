package instancectl

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
)

func TestGVisorFix1FailedRunReloadStop(t *testing.T) {
	s, _ := gvisorStartFixture(t)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, gvisorStartRequest(s))
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	base := s.Systemctl
	reloaded := false
	s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
		query := strings.Join(args, " ")
		if args[0] == "daemon-reload" {
			reloaded = true
			return "", nil
		}
		if args[0] == "show" && strings.Contains(query, runProofProperties) {
			return strings.ReplaceAll(strings.ReplaceAll(systemd257Stopped(args[len(args)-1]), "ActiveState=inactive", "ActiveState=failed"), "SubState=dead", "SubState=failed"), nil
		}
		if strings.Contains(query, "InvocationID,ExecStopPost") && reloaded {
			t.Error("termination queried discarded per-command status")
			return "InvocationID=1234567890abcdef1234567890abcdef\nExecStopPost=", nil
		}
		return base(ctx, args...)
	}
	s.Systemctl(t.Context(), "daemon-reload")
	removed := false
	s.removeSandbox = func(id string) error {
		if id != "run-demo.example" || s.legacyStopping["demo.example"] == 0 {
			t.Error("removal outside original-run fence")
		}
		removed = true
		return nil
	}
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest("POST", "/stop?host=demo.example&role=run", nil))
	if w.Code != 204 || !removed {
		t.Fatal(w.Code, w.Body, removed)
	}
}

func TestGVisorFix1NativeAdmissionNoDiscovery(t *testing.T) {
	for _, path := range []string{"/start", "/seed", "/cmd", "/tty", "/claim/launch"} {
		t.Run(path, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "not-a-cgroup-tree")
			if err := os.WriteFile(root, nil, 0600); err != nil {
				t.Fatal(err)
			}
			calls := 0
			s := &Server{SandboxEffective: execsandbox.EffectiveSystemd, CgroupRoot: root, Systemctl: func(context.Context, ...string) (string, error) { calls++; return "", nil }}
			reached := false
			handler := s.sandboxHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true; w.WriteHeader(204) }))
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest("POST", path, nil))
			if w.Code != 204 || !reached || calls != 0 {
				t.Fatalf("status=%d reached=%v discovery calls=%d", w.Code, reached, calls)
			}
		})
	}
}

func TestGVisorFix1RetainedBundleStart(t *testing.T) {
	s, starts := gvisorStartFixture(t)
	s.sandboxBundleRoot = t.TempDir()
	retained := filepath.Join(s.sandboxBundleRoot, "run-demo.example")
	if err := os.Mkdir(retained, 0700); err != nil {
		t.Fatal(err)
	}
	s.removeSandbox = func(string) error { return os.Remove(retained) }
	// The request goes through admission, as an accepted connection does.
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, gvisorStartRequest(s))
	if w.Code != 200 || starts() != 1 {
		t.Fatalf("start fenced itself: %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest("POST", "/stop?host=demo.example&role=run", nil))
	if w.Code != 204 {
		t.Fatal(w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, gvisorStartRequest(s))
	if w.Code != 200 || starts() != 2 {
		t.Fatal("start after fenced cleanup refused", w.Code, w.Body)
	}
}

func TestGVisorFix1ReadyDrainOnce(t *testing.T) {
	for _, mode := range []execsandbox.Effective{execsandbox.EffectiveSystemd, execsandbox.EffectiveGVisor} {
		t.Run(string(mode), func(t *testing.T) {
			s, _ := gvisorStartFixture(t)
			s.SandboxEffective = mode
			base := s.Systemctl
			lists, jobs := 0, 0
			s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
				if args[0] == "list-units" {
					lists++
					if mode == execsandbox.EffectiveSystemd {
						for _, arg := range args {
							if arg == "carlos-instance*.service" || arg == "carlos-demo-build*.service" {
								t.Error("native readiness listed native families")
							}
						}
					}
				}
				if args[0] == "list-jobs" {
					jobs++
				}
				return base(ctx, args...)
			}
			if rep, ok := s.Ready(); !ok {
				t.Fatal(rep)
			}
			want := 1
			if mode == execsandbox.EffectiveSystemd {
				want = 0
			}
			if lists != want || jobs != want {
				t.Fatalf("list-units=%d list-jobs=%d", lists, jobs)
			}
		})
	}
}

func TestGVisorFix1StaleStateRecipe(t *testing.T) {
	pin, err := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []Role{RoleRun, roleProbe} {
		host, id := "demo.example", "run-demo.example"
		if role == roleProbe {
			host, id = ProbeDirName, "probe"
		}
		source, err := gvisorDropIn(pin, host, role, gvisorTestLayout(t, host, role))
		if err != nil {
			t.Fatal(err)
		}
		want := "ExecStartPre=-" + execsandbox.RunscPath(pin) + " --root=/run/carlos-runsc/" + id + " delete -force " + id + "\n"
		run := "run "
		if role == RoleRun {
			run += execsandbox.RunscGuestLog + " " // F9: the guest's stdio is the log socket
		}
		start := "ExecStart=" + execsandbox.RunscPath(pin) + " --root=/run/carlos-runsc/" + id + " --ignore-cgroups --network=none --host-uds=create --overlay2=none --platform=systrap --directfs=true " + run + "--bundle /run/carlos-control/oci/" + id + " " + id + "\n"
		if !strings.Contains(source, start) {
			t.Fatalf("changed run recipe: %s", source)
		}
		if !strings.Contains(source, want) {
			t.Fatalf("missing stale-state recipe: %s", source)
		}
	}
}
