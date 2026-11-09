//go:build linux && rootrunner

package demobuild

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
)

// TestRootBuildBudgetReconcile: on real systemd, the build worker's
// reconciler brings an active build slice with a stale kernel budget to the
// loaded one, in both directions of a sandbox switch. It defers (retryable
// DEMO-BUILD) while anything runs in the slice and never touches a running
// one; once the slice is empty it stops it, and the next unit in the slice
// starts it on the new budget.
func TestRootBuildBudgetReconcile(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("needs root")
	}
	if _, err := os.Lstat(filepath.Join("/etc/systemd/system", budgetSlice)); err == nil {
		t.Fatal("refusing: a real build slice is installed here")
	}
	unitPath := filepath.Join("/run/systemd/system", budgetSlice)
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	install := func(family execsandbox.Family) {
		t.Helper()
		p := SlicePropertiesFor(1, family)
		body := "[Unit]\nDescription=carlos offline demo build budget\n\n[Slice]\nMemoryMax=" + strconv.FormatInt(p["MemoryMax"], 10) + "\nMemorySwapMax=0\nTasksMax=" + strconv.FormatInt(p["TasksMax"], 10) + "\nCPUQuota=" + strconv.FormatInt(p["CPUQuota"], 10) + "%\nCPUWeight=10\n"
		if err := os.WriteFile(unitPath, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		run("systemctl", "daemon-reload")
	}
	const sleeper = "carlos-rr-build-sleeper"
	startSleeper := func() {
		t.Helper()
		run("systemd-run", "--unit="+sleeper, "--slice="+budgetSlice, "--property=Type=exec", "/bin/sleep", "600")
		time.Sleep(500 * time.Millisecond)
	}
	stopSleeper := func() {
		t.Helper()
		run("systemctl", "stop", sleeper+".service")
		time.Sleep(500 * time.Millisecond)
	}
	kernel := func() string {
		t.Helper()
		var parts []string
		for _, f := range []string{"memory.max", "memory.swap.max", "pids.max", "cpu.max"} {
			b, err := os.ReadFile(filepath.Join(buildCgroupRoot, f))
			if err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			parts = append(parts, f+"="+strings.TrimSpace(string(b)))
		}
		return strings.Join(parts, " ")
	}
	t.Cleanup(func() {
		_ = exec.Command("systemctl", "stop", sleeper+".service", budgetSlice).Run()
		_ = os.Remove(unitPath)
		_ = exec.Command("systemctl", "daemon-reload").Run()
	})
	ctx := context.Background()

	install(execsandbox.FamilySystemd)
	startSleeper()
	if ok, err := kernelBudgetMatches(1, execsandbox.FamilySystemd); err != nil || !ok {
		t.Fatalf("baseline: %v %v (%s)", ok, err, kernel())
	}
	for _, step := range []struct{ from, to execsandbox.Family }{
		{execsandbox.FamilySystemd, execsandbox.FamilyGVisor},
		{execsandbox.FamilyGVisor, execsandbox.FamilySystemd},
	} {
		w := &Worker{family: step.to, slots: make(chan struct{}, 1)}
		install(step.to) // the adopt pass: file + daemon-reload
		before := kernel()
		t.Logf("%s -> %s, after reload only: %s", step.from, step.to, before)
		if ok, _ := kernelBudgetMatches(1, step.to); ok {
			t.Fatalf("reload alone moved the kernel budget; the witness premise is gone: %s", before)
		}

		// A build (here the sleeper) still runs in the slice: defer.
		err := w.reconcileBudget(ctx)
		if !errors.Is(err, ErrBuild) {
			t.Fatalf("busy slice: want a DEMO-BUILD deferral, got %v", err)
		}
		if kernel() != before || run("systemctl", "is-active", sleeper+".service") != "active" {
			t.Fatalf("busy slice was touched: %s", kernel())
		}
		t.Logf("busy slice deferred: %v", err)

		// The slice empties. systemd may re-apply the loaded budget itself
		// when the last unit leaves (seen on 257); either way the
		// reconciler must leave the slice on the loaded budget.
		stopSleeper()
		ok, _ := kernelBudgetMatches(1, step.to)
		t.Logf("slice emptied: kernel %s (already on the new budget: %v)", kernel(), ok)
		if err := w.reconcileBudget(ctx); err != nil {
			t.Fatalf("empty slice: %v", err)
		}
		// The stop branch on real systemd: an empty, active slice whose
		// kernel limits are stale (the state the reload left on the box).
		startSleeper()
		stopSleeper()
		old := SlicePropertiesFor(1, step.from)
		for name, v := range map[string]string{"memory.max": strconv.FormatInt(old["MemoryMax"], 10), "pids.max": strconv.FormatInt(old["TasksMax"], 10)} {
			if err := os.WriteFile(filepath.Join(buildCgroupRoot, name), []byte(v), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if ok, _ := kernelBudgetMatches(1, step.to); ok {
			t.Fatalf("could not stage stale limits: %s", kernel())
		}
		if err := w.reconcileBudget(ctx); err != nil {
			t.Fatalf("empty stale slice: %v", err)
		}
		if out, _ := exec.Command("systemctl", "is-active", budgetSlice).CombinedOutput(); strings.TrimSpace(string(out)) != "inactive" {
			t.Fatalf("empty stale slice not stopped: %s", out)
		}
		t.Logf("empty stale slice stopped")
		startSleeper()
		if ok, err := kernelBudgetMatches(1, step.to); err != nil || !ok {
			t.Fatalf("restarted slice: %v %v (%s)", ok, err, kernel())
		}
		t.Logf("restarted on the %s budget: %s", step.to, kernel())
		// Converged: a further admission check changes nothing.
		if err := w.reconcileBudget(ctx); err != nil || run("systemctl", "is-active", sleeper+".service") != "active" {
			t.Fatalf("converged slice: %v", err)
		}
	}
}
