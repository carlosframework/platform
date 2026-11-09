//go:build linux && rootrunner

package host

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
)

func gvisorCaptureUnit(t *testing.T, kind, state, unit string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; {
		out, err := gvisorCommand(5*time.Second, "systemctl", "show", "--no-pager", unit)
		if err != nil {
			t.Fatal(out, err)
		}
		p := gvisorProperties(out)
		if state != "active" || p["ActiveState"] == "active" && p["MainPID"] != "0" && p["MainPID"] != "" {
			fmt.Printf("TASK9_CAPTURE %s-%s.show %s\n", kind, state, base64.StdEncoding.EncodeToString([]byte(out)))
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("capture never active: %s", out)
		}
		time.Sleep(10 * time.Millisecond)
	}
	for suffix, args := range map[string][]string{
		"all.show": {"show", "--all", "--no-pager", unit},
		"cat":      {"cat", "--no-pager", unit},
	} {
		out, err := gvisorCommand(5*time.Second, "systemctl", args...)
		if err != nil {
			t.Fatal(out, err)
		}
		fmt.Printf("TASK9_CAPTURE %s-%s.%s %s\n", kind, state, suffix, base64.StdEncoding.EncodeToString([]byte(out)))
	}
}

func TestRootGVisorSystemdCapture(t *testing.T) {
	t.Run("run", func(t *testing.T) {
		f := newGVisorLifecycle(t)
		real := f.server.Systemctl
		f.server.Systemctl = func(ctx context.Context, args ...string) (string, error) {
			kind := ""
			if len(args) == 2 && args[0] == "start" {
				if args[1] == "carlos-instance-gvisor-probe.service" {
					kind = "probe"
				}
				if args[1] == instancectl.GVisorUnitName(gvisorFixtureHost) {
					kind = "run"
				}
			}
			if kind != "" {
				gvisorCaptureUnit(t, kind, "before", args[1])
			}
			out, err := real(ctx, args...)
			if kind != "" && err == nil {
				gvisorCaptureUnit(t, kind, "active", args[1])
			}
			return out, err
		}
		f.probe()
		unit := f.startRun()
		f.stopRun(unit)
	})
	t.Run("build", func(t *testing.T) {
		f := newGVisorLifecycle(t)
		f.probe()
		for _, name := range []string{"carlos-demo-build-gvisor@.service", "carlos-demo-build@.service", "carlos-demo-builds.slice"} {
			raw, err := unitsFS.ReadFile("units/" + name)
			if err != nil {
				t.Fatal(err)
			}
			f.install(name, raw)
		}
		if out, err := gvisorCommand(10*time.Second, "systemctl", "daemon-reload"); err != nil {
			t.Fatal(out, err)
		}
		if out, err := gvisorCommand(10*time.Second, "systemctl", "set-property", "--runtime", "carlos-demo-builds.slice", "MemoryMax=1107296256", "MemorySwapMax=0", "TasksMax=192", "CPUQuota=50%"); err != nil {
			t.Fatal(out, err)
		}
		path := "/opt/carlos/task9-build.test"
		if err := os.WriteFile(path, gvisorDecodeHelper(t, gvisorBuildGzip), 0755); err != nil {
			t.Fatal(err)
		}
		out, err := gvisorCommand(5*time.Minute, path, "-test.v", "-test.run=^TestRootGVisorBuildSystemdCaptureAdapter$", "-test.count=1", "-test.timeout=5m")
		fmt.Print(out)
		if err != nil || !strings.Contains(out, "--- PASS: TestRootGVisorBuildSystemdCaptureAdapter") {
			t.Fatalf("capture adapter: %v", err)
		}
	})
}
