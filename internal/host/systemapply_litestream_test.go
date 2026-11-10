package host

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An apply that changes the replicator's unit file restarts a running
// replicator, so the new settings take effect; one that leaves the file as
// it was does not. Before this, daemon-reload loaded the new unit and the
// old process kept running with the old one (#802: LOG_LEVEL=warn shipped
// in v0.34.40, and the flagship kept logging at INFO).
func TestApplyRestartsTheReplicatorWhenItsUnitChanges(t *testing.T) {
	stage := t.TempDir()
	if err := bootstrap(stage, nil); err != nil {
		t.Fatal(err)
	}
	staged, err := os.ReadFile(filepath.Join(stage, "etc/systemd/system", litestreamUnit))
	if err != nil {
		t.Fatal(err)
	}
	const restart = "systemctl try-restart " + litestreamUnit
	restarts := func(calls []string) int {
		n := 0
		for _, c := range calls {
			if c == restart {
				n++
			}
		}
		return n
	}

	f := newApplyFixture(t, "stable", "v1.0.0")
	installed := filepath.Join(f.a.etcDir, "systemd/system", litestreamUnit)
	if err := os.MkdirAll(filepath.Dir(installed), 0o755); err != nil {
		t.Fatal(err)
	}
	old := strings.Replace(string(staged), "Environment=LOG_LEVEL=warn\n", "", 1)
	if old == string(staged) {
		t.Fatal("the staged unit carries no LOG_LEVEL line to take out; pick another difference")
	}
	if err := os.WriteFile(installed, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := f.a.installUnits(t.Context(), stage, nil); err != nil {
		t.Fatal(err)
	}
	if got := restarts(f.calls); got != 1 {
		t.Fatalf("changed unit: %d try-restarts of %s, want 1; calls:\n%s", got, litestreamUnit, strings.Join(f.calls, "\n"))
	}
	reload := -1
	for i, c := range f.calls {
		if c == "systemctl daemon-reload" {
			reload = i
		}
		if c == restart && (reload < 0 || i < reload) {
			t.Fatalf("try-restart before daemon-reload would restart onto the old unit; calls:\n%s", strings.Join(f.calls, "\n"))
		}
	}

	f.calls = nil
	if err := f.a.installUnits(t.Context(), stage, nil); err != nil {
		t.Fatal(err)
	}
	if got := restarts(f.calls); got != 0 {
		t.Fatalf("unchanged unit: %d try-restarts of %s, want 0", got, litestreamUnit)
	}
}

// A failed restart does not fail the apply: the build is good, and the
// unit's own Restart=always keeps trying.
func TestApplyGoesOnWhenTheReplicatorRestartFails(t *testing.T) {
	stage := t.TempDir()
	if err := bootstrap(stage, nil); err != nil {
		t.Fatal(err)
	}
	f := newApplyFixture(t, "stable", "v1.0.0")
	installed := filepath.Join(f.a.etcDir, "systemd/system", litestreamUnit)
	if err := os.MkdirAll(filepath.Dir(installed), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installed, []byte("[Service]\nExecStart=/bin/true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctl := f.a.ops.systemctl
	f.a.ops.systemctl = func(args ...string) (string, error) {
		if len(args) == 2 && args[0] == "try-restart" && args[1] == litestreamUnit {
			ctl(args...)
			return "", errors.New("Job for carlos-litestream.service failed")
		}
		return ctl(args...)
	}
	var logged []string
	f.a.ops.logf = func(format string, a ...any) { logged = append(logged, format) }
	if err := f.a.installUnits(t.Context(), stage, nil); err != nil {
		t.Fatalf("a failed replicator restart failed the apply: %v", err)
	}
	if !strings.Contains(strings.Join(f.calls, "\n"), "systemctl try-restart "+litestreamUnit) {
		t.Fatal("the changed unit was not try-restarted")
	}
	if !strings.Contains(strings.Join(logged, "\n"), "try-restart %s") {
		t.Fatalf("the failed restart was not logged: %q", logged)
	}
}
