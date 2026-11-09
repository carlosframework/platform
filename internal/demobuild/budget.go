package demobuild

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
)

// budgetSlice holds every native and gVisor build unit.
const budgetSlice = "carlos-demo-builds.slice"

// errBudgetPending marks a deferral: the budget change waits for running
// work. Build retries it until the job's deadline (budgetRetry apart); every
// other ErrBuild stays a build failure.
var errBudgetPending = errors.New("build budget change pending")

// budgetRetry is how long Build waits between admission attempts while a
// budget change is pending.
var budgetRetry = 2 * time.Second

// reconcileBudget runs before a build is admitted. It is the only place a
// build budget reaches the kernel after the slice was first started.
//
// systemd sets a slice's cgroup limits when the slice starts. daemon-reload
// after the adopt pass re-renders the unit (a sandbox switch, a concurrency
// change) updates systemd's view only, and the running slice keeps its old
// limits (root-runner witness, systemd 257). So, when the kernel limits
// differ from the rendered budget:
//   - with builds, snapshots or purges running, or anything left in the
//     slice, the build is deferred (ErrBuild, retryable): a running build
//     never has its budget changed under it;
//   - otherwise the empty slice is stopped, and the next build unit starts
//     it again on the budget systemd now has loaded.
//
// A slice whose loaded configuration is itself stale (no adopt pass since
// host.env changed) fails assertBudget first and is left alone: stopping it
// would only restart it on the same stale budget.
func (w *Worker) reconcileBudget(ctx context.Context) error {
	if err := w.assertBudget(ctx); err != nil {
		return err
	}
	n, family := cap(w.slots), w.SandboxFamily()
	if ok, err := kernelBudgetMatches(n, family); err != nil || ok {
		return err
	}
	// Builds hold buildPurge for reading; snapshots and purges hold it
	// outright. Holding it here means none of them is in flight in this
	// process, and processLock means no other worker process exists.
	if !w.buildPurge.TryLock() {
		return fmt.Errorf("%w: %w: waits for running builds", ErrBuild, errBudgetPending)
	}
	defer w.buildPurge.Unlock()
	if ok, err := kernelBudgetMatches(n, family); err != nil || ok {
		return err
	}
	populated, err := budgetSlicePopulated()
	if err != nil {
		return err
	}
	if populated {
		return fmt.Errorf("%w: %w: waits for an empty build slice", ErrBuild, errBudgetPending)
	}
	jobs, err := systemctl(ctx, "list-jobs", "--no-legend", "--no-pager")
	if err != nil {
		return err
	}
	// Absence needs the whole job list: one the capture may have cut at its
	// limit could hide a queued build start, so it defers like a busy slice.
	if len(jobs) >= systemctlCaptureLimit {
		return fmt.Errorf("%w: %w: job list too long to prove nothing is queued", ErrBuild, errBudgetPending)
	}
	for _, line := range strings.Split(jobs, "\n") {
		if f := strings.Fields(line); len(f) >= 2 && (f[1] == budgetSlice || strings.HasPrefix(f[1], "carlos-demo-build@") || strings.HasPrefix(f[1], "carlos-demo-build-gvisor@")) {
			return fmt.Errorf("%w: %w: waits for queued %s", ErrBuild, errBudgetPending, f[1])
		}
	}
	if _, err := systemctl(ctx, "stop", budgetSlice); err != nil {
		return err
	}
	out, err := systemctl(ctx, "show", budgetSlice, "-p", "ActiveState")
	if err != nil {
		return err
	}
	if state := showProperties(out)["ActiveState"]; state != "inactive" {
		return fmt.Errorf("%w: build slice %s after stop", ErrBuild, state)
	}
	return nil
}

// kernelBudgetMatches compares the build slice's cgroup limits with the
// budget for n slots of family. No cgroup (the slice is not running) is a
// match: the next start applies whatever systemd has loaded.
func kernelBudgetMatches(n int, family execsandbox.Family) (bool, error) {
	p := SlicePropertiesFor(n, family)
	if p == nil {
		return false, ErrBuild
	}
	if _, err := os.Lstat(buildCgroupRoot); errors.Is(err, os.ErrNotExist) {
		return true, nil
	} else if err != nil {
		return false, err
	}
	want := map[string]string{
		"memory.max":      strconv.FormatInt(p["MemoryMax"], 10),
		"memory.swap.max": "0",
		"pids.max":        strconv.FormatInt(p["TasksMax"], 10),
		"cpu.max":         strconv.FormatInt(p["CPUQuota"]*1000, 10) + " 100000",
	}
	for name, value := range want {
		b, err := os.ReadFile(filepath.Join(buildCgroupRoot, name))
		if err != nil {
			return false, err
		}
		if strings.TrimSpace(string(b)) != value {
			return false, nil
		}
	}
	return true, nil
}

// budgetSlicePopulated reads the slice's cgroup.events. No cgroup is empty.
func budgetSlicePopulated() (bool, error) {
	b, err := os.ReadFile(filepath.Join(buildCgroupRoot, "cgroup.events"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "populated" {
			return f[1] != "0", nil
		}
	}
	return false, fmt.Errorf("%w: build slice cgroup.events has no populated line", ErrBuild)
}
