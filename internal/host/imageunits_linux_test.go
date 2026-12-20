package host

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A changed CARLOS_IMAGE_SLOTS touches no unit but the helper socket. One
// adopt pass re-renders it and reloads systemd, without starting it (only
// image-ensure does); a pass whose reload failed is put right by the next,
// from systemd's own word that its loaded unit is older than the file.
func TestAdoptPassRendersChangedSlots(t *testing.T) {
	root := t.TempDir()
	etc, opt := filepath.Join(root, "etc"), filepath.Join(root, "opt/carlos")
	unitDir := filepath.Join(etc, "systemd/system")
	for _, dir := range []string{unitDir, filepath.Join(etc, "carlos")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	envPath := filepath.Join(etc, "carlos/host.env")
	writeEnv := func(slots string) {
		t.Helper()
		if err := os.WriteFile(envPath, []byte("CARLOS_ASSET_CACHE=1\nCARLOS_IMAGE_RESIZE=1\nCARLOS_IMAGE_SLOTS="+slots+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeEnv("2")
	settings, err := readClaimUnitSettings(envPath)
	if err != nil || settings.imageSlots != 2 {
		t.Fatalf("settings: %+v %v", settings, err)
	}
	for _, name := range systemUnitFiles {
		raw, err := unitsFS.ReadFile("units/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(unitDir, name), claimUnitContent(name, raw, settings), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	needReload := "no"
	probe := func(args ...string) (string, error) {
		switch {
		case args[0] == "show" && args[1] == imageSocketUnit:
			return "NeedDaemonReload=" + needReload + "\n", nil
		case args[0] == "show":
			return "", nil
		case args[1] == dbReadSocketUnit && args[0] == "is-active":
			return "inactive", systemctlExit(3)
		case args[1] == dbReadSocketUnit:
			return "disabled", systemctlExit(1)
		case args[0] == "is-active":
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
			needReload = "no"
		}
		return "", nil
	}
	lock := filepath.Join(systemRootDir(opt), systemLockFile)
	socket := func() string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(unitDir, imageSocketUnit))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	reloaded := func() bool {
		return slices.ContainsFunc(calls, func(a []string) bool { return len(a) == 1 && a[0] == "daemon-reload" })
	}
	startsTheSocket := func() bool {
		return slices.ContainsFunc(calls, func(a []string) bool {
			return slices.Contains(a, imageSocketUnit) && a[0] != "enable"
		})
	}

	ensureSystemUnits(etc, lock, call, probe, t.Logf)
	if len(calls) != 0 {
		t.Fatalf("an armed box changed units: %v", calls)
	}

	writeEnv("4")
	ensureSystemUnits(etc, lock, call, probe, t.Logf)
	if !strings.Contains(socket(), "\nMaxConnections=4\n") || !reloaded() || startsTheSocket() {
		t.Fatalf("after the change: calls %v, socket\n%s", calls, socket())
	}
	calls = nil
	ensureSystemUnits(etc, lock, call, probe, t.Logf)
	if len(calls) != 0 {
		t.Fatalf("a converged box changed units again: %v", calls)
	}

	// The reload fails: the file is right and systemd is not.
	writeEnv("3")
	reloadFails = true
	calls = nil
	ensureSystemUnits(etc, lock, call, probe, t.Logf)
	if !strings.Contains(socket(), "\nMaxConnections=3\n") {
		t.Fatalf("failed-reload pass did not write the socket:\n%s", socket())
	}
	needReload = "yes"
	reloadFails = false
	calls = nil
	ensureSystemUnits(etc, lock, call, probe, t.Logf)
	if !reloaded() || startsTheSocket() {
		t.Fatalf("pass after a failed reload: %v", calls)
	}
	calls = nil
	ensureSystemUnits(etc, lock, call, probe, t.Logf)
	if len(calls) != 0 {
		t.Fatalf("converged box changed units again: %v", calls)
	}
}
