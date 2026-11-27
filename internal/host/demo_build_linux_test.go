//go:build linux

package host

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
)

func TestDemoBuildUnitContract(t *testing.T) {
	b, err := unitsFS.ReadFile("units/carlos-demo-build@.service")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{
		"DynamicUser=yes", "PrivateNetwork=yes", "RestrictAddressFamilies=AF_UNIX",
		"MemoryMax=1073741824", "MemorySwapMax=0", "TasksMax=128", "CPUQuota=50%", "CPUWeight=10",
		"RuntimeMaxSec=180", "TimeoutStopSec=5", "KillMode=control-group", "MemoryDenyWriteExecute=yes",
		"CapabilityBoundingSet=", "WorkingDirectory=/work/src",
		"ExecStart=/opt/carlos/demo-toolchain/bin/go build -mod=readonly -trimpath -buildvcs=false -o /work/out/app .",
	} {
		if !strings.Contains(s, "\n"+want+"\n") {
			t.Error(want)
		}
	}
	for _, list := range [][]string{enabledUnits, ensureSystemArmed} {
		for _, name := range list {
			if strings.HasPrefix(name, "carlos-demo-build") {
				t.Fatalf("builder armed: %s", name)
			}
		}
	}
	for _, problem := range demoHiddenRequiredPaths(s, "[Service]\nBindPaths=/fixture/work:/work\nBindReadOnlyPaths=/fixture/bundle:/opt/carlos/demo-toolchain /fixture/work/src:/work/src\n") {
		t.Error(problem)
	}
	if strings.Contains(s, "[Install]") {
		t.Fatal("builder enables itself")
	}
}

func TestDemoBuildInstallation(t *testing.T) {
	control, err := unitsFS.ReadFile("units/" + claimControlUnit)
	if err != nil {
		t.Fatal(err)
	}
	slice, err := unitsFS.ReadFile("units/carlos-demo-builds.slice")
	if err != nil {
		t.Fatal(err)
	}
	if got := claimUnitContent(claimControlUnit, control, claimUnitSettings{}); string(got) != string(control) {
		t.Fatal("off control changed")
	}
	for n := 1; n <= 4; n++ {
		cfg := claimUnitSettings{demo: demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com", BuildWorker: true, BuildConcurrency: n}}
		got := string(claimUnitContent(claimControlUnit, control, cfg))
		for _, want := range []string{"StateDirectory=carlos-demo-builds", "StateDirectoryMode=0700", "ReadWritePaths=/var/lib/carlos-demo-builds"} {
			if !strings.Contains(got, want) {
				t.Error(want)
			}
		}
		// F3: the build worker's control service holds one 32 MiB output
		// transfer at a time (demobuild.AwaitOutputTransfer). Its heap high
		// water is gated at 320 MiB (TestDemoBuildOutputTransferHeapHighWater;
		// measured 181 to 277 MiB), more than the base unit's 256M (#1291),
		// so the build worker keeps this cap and collector limit.
		if strings.Count(got, "\nMemoryMax=") != 1 || !strings.Contains(got, "\nMemoryMax=1073741824\nEnvironment=GOMEMLIMIT=768MiB\n") {
			t.Errorf("build worker control memory:\n%s", got)
		}
		got = string(claimUnitContent("carlos-demo-builds.slice", slice, cfg))
		if !strings.Contains(got, "MemoryMax="+strconv.FormatInt(int64(n)*1073741824, 10)+"\n") {
			t.Fatal(got)
		}
	}
	dir := t.TempDir()
	env := filepath.Join(dir, "host.env")
	if err := os.WriteFile(env, []byte("CARLOS_DEMO_BOX=1\nCARLOS_DEMO_ACCOUNT=shop\nCARLOS_DEMO_FLEET=demo\nCARLOS_DEMO_DOMAIN=example.com\nCARLOS_DEMO_BUILD_WORKER=1\nCARLOS_DEMO_BUILD_CONCURRENCY=3\nCARLOS_DEMO_TOOLCHAIN_DIR=/opt/demo-toolchain\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := readClaimUnitSettings(env)
	if err != nil || !cfg.demo.BuildWorker || cfg.demo.BuildConcurrency != 3 {
		t.Fatalf("root config: %+v %v", cfg, err)
	}
}

func TestDemoBuildIsolation(t *testing.T) {
	if os.Getenv("CARLOS_DEMO_KERNEL_WITNESS") != "1" {
		t.Skip("kernel witness outstanding: needs a designated systemd sandbox (not evidence)")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "nice", "-n", "10", "go", "test", ".", "-run", "^TestDemoBuildKernel$", "-count=1", "-v")
	cmd.Dir = "../demobuild"
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("kernel witness: %s: %v", out, err)
	}
	t.Log(string(out))
}

func TestDemoBuildAllInstallers(t *testing.T) {
	writeEnv := func(etc string, n int) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(etc, "carlos"), 0755); err != nil {
			t.Fatal(err)
		}
		raw := "CARLOS_DEMO_BOX=1\nCARLOS_DEMO_ACCOUNT=shop\nCARLOS_DEMO_FLEET=demo\nCARLOS_DEMO_DOMAIN=example.com\nCARLOS_DEMO_BUILD_WORKER=1\nCARLOS_DEMO_TOOLCHAIN_DIR=/opt/demo-toolchain\nCARLOS_DEMO_BUILD_CONCURRENCY=" + strconv.Itoa(n) + "\n"
		if err := os.WriteFile(filepath.Join(etc, "carlos/host.env"), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(etc string, n int) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(etc, "systemd/system/carlos-demo-builds.slice"))
		if err != nil || !strings.Contains(string(b), "MemoryMax="+strconv.FormatInt(int64(n)*1073741824, 10)+"\n") {
			t.Fatal("slice budget", string(b), err)
		}
	}
	stage := t.TempDir()
	writeEnv(filepath.Join(stage, "etc"), 1)
	if err := bootstrap(stage, nil); err != nil {
		t.Fatal(err)
	}
	check(filepath.Join(stage, "etc"), 1)
	f := newApplyFixture(t, "stable", "v1.0.0")
	writeEnv(f.a.etcDir, 3)
	if err := f.a.installUnits(t.Context(), stage, nil); err != nil {
		t.Fatal(err)
	}
	check(f.a.etcDir, 3)
	etc := t.TempDir()
	writeEnv(etc, 4)
	ctl := func(args ...string) (string, error) {
		if (args[0] == "enable" || args[0] == "start") && strings.Contains(strings.Join(args, " "), "carlos-demo-build") {
			t.Fatal("armed builder", args)
		}
		return "", nil
	}
	probe := func(args ...string) (string, error) {
		if args[1] == dbReadSocketUnit {
			if args[0] == "is-active" {
				return "inactive\n", systemctlExit(3)
			}
			return "disabled\n", systemctlExit(1)
		}
		if args[0] == "is-active" {
			return "active\n", nil
		}
		return "enabled\n", nil
	}
	ensureSystemUnits(etc, filepath.Join(t.TempDir(), "lock"), ctl, probe, t.Logf)
	check(etc, 4)
}

func TestGVisorBuildInstallation(t *testing.T) {
	for n := 1; n <= 4; n++ {
		path := filepath.Join(t.TempDir(), "host.env")
		raw := fmt.Sprintf("CARLOS_EXEC_SANDBOX=gvisor\nCARLOS_DEMO_BOX=1\nCARLOS_DEMO_ACCOUNT=shop\nCARLOS_DEMO_FLEET=demo\nCARLOS_DEMO_DOMAIN=example.com\nCARLOS_DEMO_BUILD_WORKER=1\nCARLOS_DEMO_BUILD_CONCURRENCY=%d\nCARLOS_DEMO_TOOLCHAIN_DIR=/opt/demo-toolchain\n", n)
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := readClaimUnitSettings(path)
		if err != nil {
			t.Fatal(err)
		}
		got := string(claimUnitContent("carlos-demo-builds.slice", nil, cfg))
		for _, line := range []string{fmt.Sprintf("MemoryMax=%d\n", n*1107296256), fmt.Sprintf("TasksMax=%d\n", n*192), fmt.Sprintf("CPUQuota=%d%%\n", n*50), "MemorySwapMax=0\n"} {
			if !strings.Contains(got, line) {
				t.Fatal(line, got)
			}
		}
	}
}
