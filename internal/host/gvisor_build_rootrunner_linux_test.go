//go:build linux && rootrunner

package host

import (
	"os"
	"strings"
	"testing"
	"time"
)

var gvisorBuildGzip string

func TestRootGVisorBuild(t *testing.T) {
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
	// The embedded adapter is compiled from demobuild's tagged _test.go files.
	// It calls private production methods without adding any production seam.
	out, err := gvisorCommand(5*time.Minute, path, "-test.v", "-test.run=^TestRootGVisorBuildAdapter$", "-test.count=1", "-test.timeout=5m")
	t.Log(out)
	if err != nil || strings.Contains(out, "--- SKIP:") || !strings.Contains(out, "--- PASS: TestRootGVisorBuildAdapter") {
		t.Fatalf("production build adapter: %v", err)
	}
}

func TestRootGVisorHardening(t *testing.T) {
	t.Run("run", TestRootGVisorTrampoline)
	t.Run("probe", func(t *testing.T) { f := newGVisorLifecycle(t); f.probe() })
	t.Run("build", TestRootGVisorBuild)
}
