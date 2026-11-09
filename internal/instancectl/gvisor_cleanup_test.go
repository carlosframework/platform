package instancectl

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
)

// Read-only capture on docs-t1, systemd 257.13-1~deb13u1, 2026-11-09:
// systemctl show carlos-instance-gvisor-probe.service -p
// LoadState,ActiveState,SubState,InvocationID,MainPID,ControlPID,Job,ControlGroup,Result,ExecMainCode,ExecMainStatus
// The template is not installed on this host. Run 20261109T051322-4b775f
// recorded inactive/dead, empty InvocationID, Result=success, ExecMainStatus=0
// and "Service has no ExecStart=, ExecStop=, or SuccessAction=. Refusing."
// The bad-setting variant below is a model of that commandless template,
// not a claim that the runner captured every field in this local fixture.
const systemd257ProbeAbsent = `MainPID=0
ControlPID=0
Result=success
ExecMainCode=0
ExecMainStatus=0
ControlGroup=
LoadState=not-found
ActiveState=inactive
SubState=dead
Job=
InvocationID=
`

func TestGVisorCleanupCommandless257(t *testing.T) {
	for _, load := range []string{"not-found", "bad-setting", "loaded"} {
		for _, kind := range []string{"probe", "run"} {
			t.Run(kind+"/"+load, func(t *testing.T) {
				s := &Server{CgroupRoot: t.TempDir(), SandboxEffective: execsandbox.EffectiveGVisor}
				removed := false
				s.removeSandbox = func(string) error { removed = true; return nil }
				s.Systemctl = func(_ context.Context, args ...string) (string, error) {
					if args[0] != "show" {
						return "commandless unit cannot stop", errors.New("exit status 5")
					}
					return strings.Replace(systemd257ProbeAbsent, "LoadState=not-found", "LoadState="+load, 1), nil
				}
				var err error
				if kind == "probe" {
					err = s.finishGVisorProbe(t.Context())
				} else {
					err = s.stopRunFamilies(t.Context(), "demo.example")
				}
				if err != nil || !removed {
					t.Fatalf("cleanup: %v removed=%v", err, removed)
				}
			})
		}
	}
}

func TestGVisorCleanupRetainsUnprovenState(t *testing.T) {
	for _, fault := range []string{"show-error", "job", "main", "control", "populated", "stop-error"} {
		t.Run(fault, func(t *testing.T) {
			s := &Server{CgroupRoot: t.TempDir()}
			s.removeSandbox = func(string) error { t.Fatal("removed unproven state"); return nil }
			s.Systemctl = func(_ context.Context, args ...string) (string, error) {
				if args[0] == "stop" {
					return "", errors.New("stop failed")
				}
				out := systemd257ProbeAbsent
				switch fault {
				case "show-error":
					return out, errors.New("show failed")
				case "missing-job":
					out = strings.ReplaceAll(out, "Job=\n", "")
				case "job":
					out = strings.ReplaceAll(out, "Job=\n", "Job=123\n")
				case "main":
					out = strings.ReplaceAll(out, "MainPID=0", "MainPID=123")
				case "control":
					out = strings.ReplaceAll(out, "ControlPID=0", "ControlPID=123")
				case "stop-error":
					out = strings.ReplaceAll(out, "ActiveState=inactive", "ActiveState=active")
				}
				return out, nil
			}
			if fault == "populated" {
				p := filepath.Join(s.CgroupRoot, parentSlices, gvisorProbeUnit)
				if err := os.MkdirAll(p, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(p, "cgroup.events"), []byte("populated 1\n"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.finishGVisorProbe(t.Context()); err == nil {
				t.Fatal("accepted unproven cleanup")
			}
		})
	}
}

func TestGVisorRunExitDiagnosticsOnly(t *testing.T) {
	for _, fields := range []string{"ExecMainCode=0\nExecMainStatus=0\n", "ExecMainCode=\nExecMainStatus=\n", ""} {
		t.Run(fields, func(t *testing.T) {
			s := &Server{CgroupRoot: t.TempDir()}
			out := strings.Replace(systemd257ProbeAbsent, "ExecMainCode=0\nExecMainStatus=0\n", fields, 1)
			s.Systemctl = func(context.Context, ...string) (string, error) { return out, nil }
			if err := s.stopAndProveRun(t.Context(), "demo.example", GVisorUnitName("demo.example")); err != nil {
				t.Fatal(err)
			}
			out = strings.Replace(out, "ControlPID=0", "ControlPID=12", 1)
			if err := s.stopAndProveRun(t.Context(), "demo.example", GVisorUnitName("demo.example")); err == nil {
				t.Fatal("exit diagnostics hid live control process")
			}
		})
	}
}
