package instancectl

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
)

func TestGVisorProbePinChange(t *testing.T) {
	s, _ := gvisorStartFixture(t)
	if err := s.gvisorReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.gvisorIdentityTest = func() (string, error) { return "replacement-inode", nil }
	if err := s.gvisorReady(context.Background()); !errors.Is(err, errGVisorProbe) {
		t.Fatal(err)
	}
	s.gvisorIdentityTest = func() (string, error) { return "runtime-identity", nil }
	if err := s.gvisorReady(context.Background()); !errors.Is(err, errGVisorProbe) {
		t.Fatal("restored identity reused stale pass", err)
	}
}
func TestGVisorFamilyReadiness(t *testing.T) {
	for _, code := range []string{"RUNSC", "BASELINE", "DRAIN"} {
		t.Run(code, func(t *testing.T) {
			s, _ := gvisorStartFixture(t)
			want := errors.New("EXEC-SANDBOX-" + code)
			switch code {
			case "RUNSC":
				s.SandboxRunsc = func(context.Context) error { return want }
			case "BASELINE":
				s.SandboxBaseline = func() error { return want }
			case "DRAIN":
				base := s.Systemctl
				s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
					if args[0] == "list-jobs" {
						return "1 " + UnitName(RoleRun, "demo.example") + " start waiting", nil
					}
					return base(ctx, args...)
				}
			}
			err := s.gvisorReady(context.Background())
			if code == "DRAIN" {
				rep, ready := s.Ready()
				if ready {
					t.Fatal("drain accepted")
				}
				err = errors.New(rep.Lines[0].Detail)
			}
			if err == nil || !strings.Contains(err.Error(), want.Error()) {
				t.Fatalf("readiness %v", err)
			}
		})
	}
}
func TestGVisorDrain(t *testing.T) {
	for _, mode := range []execsandbox.Effective{execsandbox.EffectiveSystemd, execsandbox.EffectiveGVisor} {
		for _, state := range []string{"active", "populated", "queued", "gone"} {
			t.Run(string(mode)+"/"+state, func(t *testing.T) {
				s, _ := gvisorStartFixture(t)
				s.SandboxEffective = mode
				unit := UnitName(RoleRun, "demo.example")
				if mode == execsandbox.EffectiveSystemd {
					unit = GVisorUnitName("demo.example")
				}
				base := s.Systemctl
				s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
					if args[0] == "list-units" {
						return unit + " loaded inactive dead", nil
					}
					if args[0] == "list-jobs" && state == "queued" {
						return "42 " + unit + " start waiting", nil
					}
					if args[0] == "show" && strings.Contains(strings.Join(args, " "), runProofProperties) && args[len(args)-1] == unit {
						out := systemd257Stopped(unit)
						if state == "active" {
							out = strings.Replace(out, "ActiveState=inactive", "ActiveState=active", 1)
						}
						return out, nil
					}
					return base(ctx, args...)
				}
				if state == "populated" {
					dir := filepath.Join(s.CgroupRoot, parentSlices, SliceName("demo.example"), unit)
					os.MkdirAll(dir, 0755)
					os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated 1\n"), 0600)
				}
				err := s.assertSandboxDrain(context.Background())
				if (err == nil) != (state == "gone") {
					t.Fatalf("drain %v", err)
				}
				// A blocked readiness result does not remove the stop route.
				s.SandboxConfigErr = execsandbox.ErrRunsc
				s.Systemctl = base
				dir := filepath.Join(s.CgroupRoot, parentSlices, SliceName("demo.example"), unit)
				os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated 0\n"), 0600)
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, httptest.NewRequest("POST", "/stop?host=demo.example&role=run", nil))
				if w.Code != 204 {
					t.Fatalf("cleanup blocked %d %s", w.Code, w.Body)
				}
			})
		}
	}
}

func TestGVisorDispatchInventory(t *testing.T) {
	s, starts := gvisorStartFixture(t)
	request := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", path, nil)
		switch {
		case strings.HasPrefix(path, "/seed"):
			s.handleSeed(w, r)
		case strings.HasPrefix(path, "/cmd"):
			s.startOneShot(w, r, RoleCmd)
		case strings.HasPrefix(path, "/tty"):
			s.startOneShot(w, r, RoleTTY)
		default:
			s.handleStart(w, r)
		}
		return w
	}
	for _, path := range []string{"/seed", "/cmd", "/tty", "/start?host=demo.example&role=sidecar&memory_max=268435456", "/start?host=demo.example&role=run&gen=1&memory_max=268435456"} {
		w := request(path)
		if w.Code/100 == 2 {
			t.Fatalf("allowed %s", path)
		}
	}
	req := requestForGVisorRootfs()
	w := httptest.NewRecorder()
	s.startRootfs(w, httptest.NewRequest("POST", "/start", nil), req)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "ROOTFS") {
		t.Fatal(w.Body)
	}
	w = httptest.NewRecorder()
	s.startRootfsCmd(w, httptest.NewRequest("POST", "/cmd", nil), req, RoleCmd)
	if w.Code != 503 {
		t.Fatal(w.Body)
	}
	s.runRootfsProbe(context.Background())
	if _, ready := s.ReadyRootfs(); ready {
		t.Fatal("rootfs ready")
	}
	if err := s.writeGenDropIn("demo.example", 1, req.tier); !errors.Is(err, execsandbox.ErrRole) {
		t.Fatal(err)
	}
	units := ClaimUnits{SandboxEffective: execsandbox.EffectiveGVisor}
	if _, err := units.Start(context.Background(), ClaimUnit{}); !errors.Is(err, execsandbox.ErrClaims) {
		t.Fatal(err)
	}
	s.Egress = &EgressAsserter{}
	s.bindSandboxEgress()
	if err := s.Egress.RestartAllowed(context.Background()); !errors.Is(err, execsandbox.ErrUnsupported) {
		t.Fatal(err)
	}
	if starts() != 0 {
		t.Fatal("unsupported path submitted a start")
	}
	if family, err := s.SandboxBuildFamily(context.Background()); err != nil || family != execsandbox.FamilyGVisor {
		t.Fatalf("build selector %s %v", family, err)
	}
	s.DemoBuilder = sandboxTestBuilder{called: func() { t.Fatal("native build fallback") }}
	if err := s.initializeDemoBuilder(context.Background()); err == nil {
		t.Fatal("native builder admitted")
	}
}
func requestForGVisorRootfs() request {
	return request{host: "demo.example", role: RoleRun, runtime: runtimeRootfs}
}
