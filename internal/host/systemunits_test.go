package host

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureSystemUnitsInstallsAndArmsWhatIsMissing(t *testing.T) {
	etc := t.TempDir()
	os.MkdirAll(filepath.Join(etc, "systemd", "system"), 0o755)
	lockPath := filepath.Join(t.TempDir(), "lock")
	var calls []string
	systemctl := func(args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		switch args[0] {
		case "is-active":
			return "inactive\n", nil
		case "is-enabled":
			return "disabled\n", nil
		}
		return "", nil
	}
	ensureSystemUnits(etc, lockPath, systemctl, t.Logf)
	for _, u := range []string{"carlos-system-update.path", "carlos-system-update.service", "carlos-system-recover.service"} {
		if _, err := os.Stat(filepath.Join(etc, "systemd", "system", u)); err != nil {
			t.Errorf("%s not installed", u)
		}
	}
	joined := strings.Join(calls, "\n")
	for _, want := range []string{"daemon-reload", "enable carlos-system-update.path carlos-system-recover.service", "start carlos-system-update.path"} {
		if !strings.Contains(joined, want) {
			t.Errorf("calls lack %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "start carlos-system-recover.service") || strings.Contains(joined, "start carlos-system-update.service") {
		t.Fatal("a service was started")
	}
	// All present and armed: no writes, no systemctl beyond the two checks.
	calls = nil
	systemctl2 := func(args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		switch args[0] {
		case "is-active":
			return "active\n", nil
		case "is-enabled":
			return "enabled\n", nil
		}
		return "", nil
	}
	ensureSystemUnits(etc, lockPath, systemctl2, t.Logf)
	if len(calls) != 2 {
		t.Fatalf("an armed box got %v", calls)
	}
}

func TestEnsureSystemUnitsLeavesAConcurrentApplyAlone(t *testing.T) {
	etc := t.TempDir()
	os.MkdirAll(filepath.Join(etc, "systemd", "system"), 0o755)
	lockPath := filepath.Join(t.TempDir(), "lock")
	// Hold the lock as `carlos system apply` would.
	held, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := flockExclusiveNonblock(held); err != nil {
		t.Skipf("flock unsupported on this platform: %v", err)
	}
	var calls []string
	systemctl := func(args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		return "", nil
	}
	ensureSystemUnits(etc, lockPath, systemctl, t.Logf)
	if len(calls) != 0 {
		t.Fatalf("a locked-out pass called systemctl: %v", calls)
	}
	for _, u := range []string{"carlos-system-update.path", "carlos-system-update.service", "carlos-system-recover.service"} {
		if _, err := os.Stat(filepath.Join(etc, "systemd", "system", u)); err == nil {
			t.Errorf("%s was installed by a locked-out pass", u)
		}
	}
}

func TestEnsureSystemUnitsTrustsNoBrokenSystemctl(t *testing.T) {
	etc := t.TempDir()
	os.MkdirAll(filepath.Join(etc, "systemd", "system"), 0o755)
	lockPath := filepath.Join(t.TempDir(), "lock")
	systemctl := func(args ...string) (string, error) {
		return "", errors.New("systemctl: command not found")
	}
	ensureSystemUnits(etc, lockPath, systemctl, t.Logf)
	for _, u := range []string{"carlos-system-update.path", "carlos-system-update.service", "carlos-system-recover.service"} {
		if _, err := os.Stat(filepath.Join(etc, "systemd", "system", u)); err == nil {
			t.Errorf("%s was installed despite systemctl being unavailable", u)
		}
	}
}
