package host

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/execsandbox"
)

// A demo build box switched from systemd to gVisor in host.env changes no
// unit but the build budget slice. One adopt pass must re-render it and
// reload systemd; before this, the pass returned as already armed and every
// gVisor build refused at its budget check (v0.34.35 dev witness).
func TestAdoptRerendersDemoBuildSliceOnSandboxFlip(t *testing.T) {
	root := t.TempDir()
	etc, opt := filepath.Join(root, "etc"), filepath.Join(root, "opt/carlos")
	unitDir := filepath.Join(etc, "systemd/system")
	for _, dir := range []string{unitDir, filepath.Join(etc, "carlos")} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	const demoEnv = "CARLOS_DEMO_BOX=1\nCARLOS_DEMO_ACCOUNT=shop\nCARLOS_DEMO_FLEET=demo\nCARLOS_DEMO_DOMAIN=example.com\nCARLOS_DEMO_BUILD_WORKER=1\nCARLOS_DEMO_BUILD_CONCURRENCY=1\nCARLOS_DEMO_TOOLCHAIN_DIR=/opt/demo-toolchain\n"
	envPath := filepath.Join(etc, "carlos/host.env")
	writeEnv := func(mode string) {
		t.Helper()
		if err := os.WriteFile(envPath, []byte("CARLOS_EXEC_SANDBOX="+mode+"\n"+demoEnv), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeEnv("systemd")
	settings, err := readClaimUnitSettings(envPath)
	if err != nil || !settings.demo.BuildWorker {
		t.Fatalf("settings: %+v %v", settings, err)
	}
	// An armed systemd-mode box: every unit as this build renders it.
	for _, name := range systemUnitFiles {
		raw, err := unitsFS.ReadFile("units/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(unitDir, name), claimUnitContent(name, raw, settings), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := installDemoUnitsIn(unitDir, settings.demo); err != nil {
		t.Fatal(err)
	}
	// systemd's loaded view of the slice: what the last successful
	// daemon-reload read from the file.
	var loaded string
	slicePath := filepath.Join(unitDir, demoBuildsSlice)
	load := func() {
		b, err := os.ReadFile(slicePath)
		if err != nil {
			t.Fatal(err)
		}
		loaded = ""
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "MemoryMax=") || strings.HasPrefix(line, "TasksMax=") {
				loaded += line + "\n"
			}
		}
	}
	load()
	probe := func(args ...string) (string, error) {
		if args[0] == "show" && args[1] == demoBuildsSlice {
			return loaded, nil
		}
		if args[1] == dbReadSocketUnit {
			if args[0] == "is-active" {
				return "inactive", systemctlExit(3)
			}
			return "disabled", systemctlExit(1)
		}
		if args[0] == "is-active" {
			return "active", nil
		}
		return "enabled", nil
	}
	var calls [][]string
	reloadFails := false
	call := func(args ...string) (string, error) {
		calls = append(calls, args)
		if len(args) == 1 && args[0] == "daemon-reload" {
			if reloadFails {
				return "", errors.New("daemon-reload failed")
			}
			load()
		}
		return "", nil
	}
	lock := filepath.Join(systemRootDir(opt), systemLockFile)
	want := func(family execsandbox.Family) string {
		p := demobuild.SlicePropertiesFor(1, family)
		return "MemoryMax=" + strconv.FormatInt(p["MemoryMax"], 10) + "\nMemorySwapMax=0\nTasksMax=" + strconv.FormatInt(p["TasksMax"], 10) + "\n"
	}
	if want(execsandbox.FamilySystemd) == want(execsandbox.FamilyGVisor) {
		t.Fatal("the two families size the slice alike; this test proves nothing")
	}
	readSlice := func() string {
		t.Helper()
		b, err := os.ReadFile(slicePath)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	ensureSystemUnits(etc, lock, call, probe, t.Logf)
	if len(calls) != 0 {
		t.Fatalf("armed systemd box changed units: %v", calls)
	}
	if !strings.Contains(readSlice(), want(execsandbox.FamilySystemd)) {
		t.Fatalf("baseline slice: %s", readSlice())
	}

	writeEnv("gvisor")
	ensureSystemUnits(etc, lock, call, probe, t.Logf)
	if got := readSlice(); !strings.Contains(got, want(execsandbox.FamilyGVisor)) {
		t.Fatalf("one pass after the flip left the slice at:\n%s", got)
	}
	if !slices.ContainsFunc(calls, func(a []string) bool { return len(a) == 1 && a[0] == "daemon-reload" }) {
		t.Fatalf("no daemon-reload after re-rendering the slice: %v", calls)
	}
	calls = nil
	ensureSystemUnits(etc, lock, call, probe, t.Logf)
	if len(calls) != 0 {
		t.Fatalf("second pass on the flipped box changed units again: %v", calls)
	}

	writeEnv("systemd")
	ensureSystemUnits(etc, lock, call, probe, t.Logf)
	if got := readSlice(); !strings.Contains(got, want(execsandbox.FamilySystemd)) {
		t.Fatalf("rollback pass left the slice at:\n%s", got)
	}

	// A pass that writes the slice but fails its reload leaves systemd on
	// the old budget. The next pass must notice from systemd's loaded view
	// (the file already matches) and reload again; then it goes quiet.
	writeEnv("gvisor")
	reloadFails = true
	calls = nil
	ensureSystemUnits(etc, lock, call, probe, t.Logf)
	if got := readSlice(); !strings.Contains(got, want(execsandbox.FamilyGVisor)) {
		t.Fatalf("failed-reload pass did not write the slice:\n%s", got)
	}
	if strings.Contains(loaded, "TasksMax=192") {
		t.Fatal("fixture: a failed reload changed the loaded view")
	}
	reloadFails = false
	calls = nil
	ensureSystemUnits(etc, lock, call, probe, t.Logf)
	if !slices.ContainsFunc(calls, func(a []string) bool { return len(a) == 1 && a[0] == "daemon-reload" }) {
		t.Fatalf("pass after a failed reload did not reload again: %v", calls)
	}
	if !strings.Contains(loaded, "TasksMax=192") {
		t.Fatalf("loaded view after the retry: %q", loaded)
	}
	calls = nil
	ensureSystemUnits(etc, lock, call, probe, t.Logf)
	if len(calls) != 0 {
		t.Fatalf("converged box changed units again: %v", calls)
	}

}
