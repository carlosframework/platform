package instancectl

import (
	"context"
	_ "embed"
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

// Captured read-only on docs-t1, systemd 257.13-1~deb13u1.
//
//go:embed testdata/systemd257/inactive.show
var systemd257Inactive string

//go:embed testdata/systemd257/native-not-found.show
var systemd257NativeAbsent string

//go:embed testdata/systemd257/gvisor-not-found.show
var systemd257GVisorAbsent string

//go:embed testdata/systemd257/running.show
var systemd257Running string

func systemd257Stopped(unit string) string {
	return strings.ReplaceAll(systemd257Inactive, "systemd-tmpfiles-clean.service", unit)
}

func sandboxStopServer(t *testing.T) (*Server, *[]string) {
	t.Helper()
	calls := []string{}
	s := &Server{CgroupRoot: t.TempDir(), sandboxBundleRoot: t.TempDir()}
	// The mode-switch cases retain the run bundle created before start.
	if err := os.Mkdir(filepath.Join(s.sandboxBundleRoot, "run-demo.example"), 0700); err != nil {
		t.Fatal(err)
	}
	s.Systemctl = func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		return systemd257Stopped(args[len(args)-1]), nil
	}
	s.removeSandbox = func(id string) error {
		if s.legacyStopping["demo.example"] == 0 {
			t.Error("cleanup outside start fence")
		}
		calls = append(calls, "remove "+id)
		return nil
	}
	return s, &calls
}

func TestGVisorStopLostResponse(t *testing.T) {
	s, calls := sandboxStopServer(t)
	sandboxStopActiveUntilStopped(s)
	ctx, finish, err := s.beginLegacyStart(context.Background(), "demo.example", s.nextConnSeq())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Systemctl(ctx, "start", GVisorUnitName("demo.example")); err != nil {
		t.Fatal(err)
	}
	finish() // A successful root submission whose response the client lost.
	// The root started the gVisor unit, but its response never reached the agent.
	// Cleanup has only the original host/role, including after a mode change.
	s.SandboxEffective = execsandbox.EffectiveSystemd
	s.SandboxConfigErr = execsandbox.ErrConfig
	w := httptest.NewRecorder()
	s.handleStop(w, httptest.NewRequest(http.MethodPost, "/stop?host=demo.example&role=run", nil))
	if w.Code != http.StatusNoContent {
		t.Fatalf("stop: %d %s", w.Code, w.Body)
	}
	joined := strings.Join(*calls, "\n")
	for _, unit := range []string{UnitName(RoleRun, "demo.example"), GVisorUnitName("demo.example")} {
		if !strings.Contains(joined, "stop "+unit) {
			t.Fatalf("not stopped: %s\n%s", unit, joined)
		}
	}
	if !strings.HasSuffix(joined, "remove run-demo.example") {
		t.Fatal(joined)
	}
}

func TestGVisorStopJoinTimeoutStopsBothWithoutCleanup(t *testing.T) {
	for _, rootfs := range []bool{false, true} {
		t.Run(map[bool]string{false: "binary", true: "rootfs"}[rootfs], func(t *testing.T) {
			s, calls := sandboxStopServer(t)
			sandboxStopActiveUntilStopped(s)
			s.legacyJoin = time.Millisecond
			_, finish, err := s.beginLegacyStart(context.Background(), "demo.example", s.nextConnSeq())
			if err != nil {
				t.Fatal(err)
			}
			defer finish()
			w := httptest.NewRecorder()
			path := "/stop?host=demo.example&role=run"
			if rootfs {
				path += "&runtime=rootfs"
			}
			s.handleStop(w, httptest.NewRequest(http.MethodPost, path, nil))
			if w.Code/100 == 2 {
				t.Fatal("join timeout was reported as proof")
			}
			joined := strings.Join(*calls, "\n")
			for _, unit := range []string{UnitName(RoleRun, "demo.example"), GVisorUnitName("demo.example")} {
				if !strings.Contains(joined, "stop "+unit) {
					t.Fatal(joined)
				}
			}
			if strings.Contains(joined, "remove ") {
				t.Fatal("removed files while start remained in flight")
			}
		})
	}
}

func TestGVisorStopJoinsPreparationBeforeCleanup(t *testing.T) {
	for _, phase := range []string{"preparation", "before-submit"} {
		t.Run(phase, func(t *testing.T) {
			s, calls := sandboxStopServer(t)
			// Exercise the shared original-run handler's preparation and final
			// assertion. The separate admission test covers gVisor exclusivity.
			s.DemoBox = true
			entered := make(chan struct{})
			base := s.Systemctl
			good := "Slice=" + SliceName("demo.example") + "\nPrivateNetwork=yes\nNetworkNamespacePath=\nJoinsNamespaceOf=\nTemporaryFileSystem=/run:ro /var:ro\nRestrictAddressFamilies=AF_UNIX\nIPAddressDeny=any\nIPAddressAllow=\nMemoryMax=268435456\nCPUWeight=50\nCPUQuotaPerSecUSec=500ms\nIOWeight=50\n"
			s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
				if phase == "preparation" && args[0] == "set-property" || phase == "before-submit" && args[0] == "show" && args[1] == SliceName("demo.example") {
					close(entered)
					<-ctx.Done() // Model an in-flight call which returns after cancellation.
				}
				out, err := base(ctx, args...)
				if args[0] == "show" && args[1] != "-p" {
					return good, nil
				}
				return out, err
			}
			start := httptest.NewRecorder()
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				s.handleStart(start, httptest.NewRequest(http.MethodPost, "/start?host=demo.example&role=run&memory_max=268435456", nil))
			}()
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("start never reached " + phase)
			}
			stopped := httptest.NewRecorder()
			s.handleStop(stopped, httptest.NewRequest(http.MethodPost, "/stop?host=demo.example&role=run", nil))
			<-ended
			if stopped.Code != http.StatusNoContent || start.Code != http.StatusConflict {
				t.Fatalf("start %d %s; stop %d %s", start.Code, start.Body, stopped.Code, stopped.Body)
			}
			for _, call := range *calls {
				if strings.HasPrefix(call, "start ") {
					t.Fatal("submitted after cancellation", call)
				}
			}
		})
	}
}

func TestGVisorStopProofFailure(t *testing.T) {
	for _, family := range []string{"native", "gvisor"} {
		for _, fault := range []string{"active", "job", "control", "main", "stop-post", "populated", "unreadable", "missing-property"} {
			t.Run(family+"/"+fault, func(t *testing.T) {
				s, calls := sandboxStopServer(t)
				unit := UnitName(RoleRun, "demo.example")
				if family == "gvisor" {
					unit = GVisorUnitName("demo.example")
				}
				base := s.Systemctl
				s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
					out, err := base(ctx, args...)
					if args[0] != "show" || args[len(args)-1] != unit {
						return out, err
					}
					switch fault {
					case "active":
						out = strings.ReplaceAll(out, "ActiveState=inactive", "ActiveState=active")
					case "job":
						out = strings.ReplaceAll(out, "Job=\n", "Job=123\n")
					case "control":
						out = strings.ReplaceAll(out, "ControlPID=0", "ControlPID=123")
					case "main":
						out = strings.ReplaceAll(out, "MainPID=0", "MainPID=123")
					case "stop-post":
						out = strings.NewReplacer("SubState=dead", "SubState=stop-post", "ActiveState=inactive", "ActiveState=deactivating", "ControlPID=0", "ControlPID=123").Replace(out)
					case "unreadable":
						return "", errors.New("unreadable")
					case "missing-property":
						out = strings.ReplaceAll(out, "MainPID=0\n", "")
					}
					return out, nil
				}
				if fault == "populated" {
					p := filepath.Join(s.CgroupRoot, parentSlices, SliceName("demo.example"), unit)
					if err := os.MkdirAll(p, 0755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(p, "cgroup.events"), []byte("populated 1\n"), 0644); err != nil {
						t.Fatal(err)
					}
				}
				w := httptest.NewRecorder()
				s.handleStop(w, httptest.NewRequest(http.MethodPost, "/stop?host=demo.example&role=run", nil))
				if w.Code/100 == 2 {
					t.Fatalf("unsafe proof accepted: %d", w.Code)
				}
				if strings.Contains(strings.Join(*calls, "\n"), "remove ") {
					t.Fatal("removed bundle on failed proof")
				}
			})
		}
	}
}

func TestGVisorStopOvertakesAcceptedStart(t *testing.T) {
	s, calls := sandboxStopServer(t)
	s.SandboxEffective = execsandbox.EffectiveGVisor
	seq := s.nextConnSeq()
	accepted, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	w := httptest.NewRecorder()
	go func() {
		defer close(done)
		req := httptest.NewRequest(http.MethodPost, "/start?host=demo.example&role=run&memory_max=268435456", nil)
		req = req.WithContext(context.WithValue(req.Context(), connSeqKey{}, seq))
		close(accepted)
		<-resume
		s.handleStart(w, req)
	}()
	<-accepted
	stop := httptest.NewRecorder()
	s.handleStop(stop, httptest.NewRequest(http.MethodPost, "/stop?host=demo.example&role=run", nil))
	close(resume)
	<-done
	if stop.Code != http.StatusNoContent || w.Code != http.StatusConflict {
		t.Fatalf("stop=%d start=%d", stop.Code, w.Code)
	}
	for _, call := range *calls {
		if strings.HasPrefix(call, "start ") {
			t.Fatal("overtaken handler submitted", call)
		}
	}
}

func TestGVisorStopJoinsStart(t *testing.T) {
	s, _ := sandboxStopServer(t)
	s.SandboxEffective = execsandbox.EffectiveGVisor
	ctx, finish, err := s.beginLegacyStart(context.Background(), "demo.example", s.nextConnSeq())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.beginLegacyStart(context.Background(), "demo.example", s.nextConnSeq()); !errors.Is(err, execsandbox.ErrOverlap) {
		t.Fatalf("duplicate: %v", err)
	}
	joined := make(chan struct{})
	go func() { <-ctx.Done(); finish(); close(joined) }()
	release, err := s.fenceLegacyStarts(context.Background(), "demo.example")
	defer release()
	if err != nil {
		t.Fatal(err)
	}
	<-joined
}

func TestGVisorStopSystemd257Shapes(t *testing.T) {
	for _, load := range []string{"loaded", "not-found", "bad-setting", "error", "masked"} {
		for _, job := range []string{"", "0"} {
			t.Run(load+"/Job="+job, func(t *testing.T) {
				s, _ := sandboxStopServer(t)
				base := s.Systemctl
				s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
					out, err := base(ctx, args...)
					if args[0] == "show" && args[len(args)-1] == GVisorUnitName("demo.example") {
						if load == "not-found" {
							out = systemd257GVisorAbsent
						} else {
							out = strings.ReplaceAll(out, "LoadState=loaded", "LoadState="+load)
						}
					}
					return strings.ReplaceAll(out, "Job=\n", "Job="+job+"\n"), err
				}
				release, err := s.fenceLegacyStarts(context.Background(), "demo.example")
				if err != nil {
					t.Fatal(err)
				}
				defer release()
				if err := s.stopRunFamilies(context.Background(), "demo.example"); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestGVisorStopBothNotFound(t *testing.T) {
	s, calls := sandboxStopServer(t)
	s.SandboxEffective = execsandbox.EffectiveGVisor
	base := s.Systemctl
	s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
		out, err := base(ctx, args...)
		if args[0] == "show" {
			if args[len(args)-1] == UnitName(RoleRun, "demo.example") {
				out = systemd257NativeAbsent
			} else {
				out = systemd257GVisorAbsent
			}
		}
		return out, err
	}
	w := httptest.NewRecorder()
	s.handleStop(w, httptest.NewRequest(http.MethodPost, "/stop?host=demo.example&role=run", nil))
	if w.Code != http.StatusNoContent {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	for _, call := range *calls {
		if strings.HasPrefix(call, "stop ") {
			t.Fatal("stopped a not-found unit", call)
		}
	}
}

func TestGVisorStopInvalidIDStillStopsNative(t *testing.T) {
	s, calls := sandboxStopServer(t)
	sandboxStopActiveUntilStopped(s)
	if err := s.stopRunFamilies(context.Background(), "not/a/host"); err == nil {
		t.Fatal("invalid sibling accepted")
	}
	if !strings.Contains(strings.Join(*calls, "\n"), "stop "+UnitName(RoleRun, "not/a/host")) {
		t.Fatal("native cleanup skipped", *calls)
	}
}

func sandboxStopActiveUntilStopped(s *Server) {
	base := s.Systemctl
	stopped := map[string]bool{}
	s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
		out, err := base(ctx, args...)
		unit := args[len(args)-1]
		if args[0] == "stop" {
			stopped[unit] = true
		}
		if args[0] == "show" && !stopped[unit] {
			out = strings.ReplaceAll(out, "ActiveState=inactive", "ActiveState=active")
			out = strings.ReplaceAll(out, "SubState=dead", "SubState=running")
		}
		return out, err
	}
}

func TestGVisorSweepNativeTargetKeepsFence(t *testing.T) {
	s, calls := sandboxStopServer(t)
	s.SandboxEffective = execsandbox.EffectiveGVisor
	s.cgroupWaitBudget = 20 * time.Millisecond
	sandboxStopActiveUntilStopped(s)
	base := s.Systemctl
	s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
		switch args[0] {
		case "list-units":
			return UnitName(RoleRun, "demo.example") + " loaded active running\n", nil
		case "list-jobs":
			return "", nil
		}
		return base(ctx, args...)
	}
	w := httptest.NewRecorder()
	s.handleSweep(w, httptest.NewRequest(http.MethodPost, "/sweep", nil))
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body)
	}
	joined := strings.Join(*calls, "\n")
	for _, want := range []string{"stop " + UnitName(RoleRun, "demo.example"), "stop " + GVisorUnitName("demo.example"), "remove run-demo.example"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %s:\n%s", want, joined)
		}
	}
}
