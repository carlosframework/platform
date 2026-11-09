package demobuild

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
)

// budgetFixture: a worker with one slot in family, a fake build slice cgroup
// holding kernel limits for kernelFamily, and a fake systemctl whose loaded
// budget is the rendered one for loadedFamily.
type budgetFixture struct {
	w       *Worker
	calls   []string
	jobs    string
	active  string
	stopErr error
}

func newBudgetFixture(t *testing.T, family, loadedFamily execsandbox.Family, kernelFamily execsandbox.Family, populated bool) *budgetFixture {
	t.Helper()
	f := &budgetFixture{active: "inactive"}
	f.w = &Worker{family: family, slots: make(chan struct{}, 1)}
	oldRoot, oldCtl := buildCgroupRoot, systemctl
	t.Cleanup(func() { buildCgroupRoot, systemctl = oldRoot, oldCtl })
	buildCgroupRoot = filepath.Join(t.TempDir(), "carlos-demo-builds.slice")
	if kernelFamily != "" {
		if err := os.MkdirAll(buildCgroupRoot, 0o755); err != nil {
			t.Fatal(err)
		}
		k := SlicePropertiesFor(1, kernelFamily)
		pop := "0"
		if populated {
			pop = "1"
		}
		for name, v := range map[string]string{
			"memory.max": strconv.FormatInt(k["MemoryMax"], 10), "memory.swap.max": "0",
			"pids.max": strconv.FormatInt(k["TasksMax"], 10), "cpu.max": "50000 100000",
			"cgroup.events": "populated " + pop + "\nfrozen 0\n",
		} {
			if err := os.WriteFile(filepath.Join(buildCgroupRoot, name), []byte(v+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	loaded := SlicePropertiesFor(1, loadedFamily)
	systemctl = func(_ context.Context, args ...string) (string, error) {
		f.calls = append(f.calls, strings.Join(args, " "))
		switch {
		case args[0] == "show" && strings.Contains(strings.Join(args, " "), "MemoryMax"):
			return "MemoryMax=" + strconv.FormatInt(loaded["MemoryMax"], 10) + "\nMemorySwapMax=0\nTasksMax=" + strconv.FormatInt(loaded["TasksMax"], 10) + "\nCPUQuotaPerSecUSec=500ms\n", nil
		case args[0] == "show":
			return "ActiveState=" + f.active + "\n", nil
		case args[0] == "list-jobs":
			return f.jobs, nil
		case args[0] == "stop":
			if f.stopErr != nil {
				return "", f.stopErr
			}
			// Stopping the slice removes its cgroup.
			if err := os.RemoveAll(buildCgroupRoot); err != nil {
				t.Fatal(err)
			}
		}
		return "", nil
	}
	return f
}

func (f *budgetFixture) stopped() bool {
	for _, c := range f.calls {
		if c == "stop "+budgetSlice {
			return true
		}
	}
	return false
}

func TestReconcileBudget(t *testing.T) {
	gv, sd := execsandbox.FamilyGVisor, execsandbox.FamilySystemd
	for _, tc := range []struct {
		name               string
		family, loaded, kn execsandbox.Family
		populated, busy    bool
		jobs               string
		active             string
		stopErr            error
		wantErr, wantStop  bool
	}{
		{name: "kernel matches", family: gv, loaded: gv, kn: gv},
		{name: "slice not running", family: gv, loaded: gv},
		{name: "stale kernel, empty slice is stopped", family: gv, loaded: gv, kn: sd, wantStop: true},
		{name: "stale kernel back to systemd", family: sd, loaded: sd, kn: gv, wantStop: true},
		{name: "stale config is left for adopt", family: gv, loaded: sd, kn: sd, wantErr: true},
		{name: "builds running defer", family: gv, loaded: gv, kn: sd, busy: true, wantErr: true},
		{name: "populated slice defers", family: gv, loaded: gv, kn: sd, populated: true, wantErr: true},
		{name: "queued build defers", family: gv, loaded: gv, kn: sd, jobs: "12 carlos-demo-build@aa_1.service start waiting\n", wantErr: true},
		{name: "queued slice job defers", family: gv, loaded: gv, kn: sd, jobs: "13 carlos-demo-builds.slice stop running\n", wantErr: true},
		{name: "truncated job list defers", family: gv, loaded: gv, kn: sd, jobs: strings.Repeat("1 other.service start waiting\n", systemctlCaptureLimit/30+1), wantErr: true},
		{name: "stop fails", family: gv, loaded: gv, kn: sd, stopErr: errors.New("bus"), wantErr: true, wantStop: true},
		{name: "still active after stop", family: gv, loaded: gv, kn: sd, active: "active", wantErr: true, wantStop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBudgetFixture(t, tc.family, tc.loaded, tc.kn, tc.populated)
			f.jobs, f.stopErr = tc.jobs, tc.stopErr
			if tc.active != "" {
				f.active = tc.active
			}
			if tc.busy {
				f.w.buildPurge.RLock()
				defer f.w.buildPurge.RUnlock()
			}
			err := f.w.reconcileBudget(context.Background())
			if (err != nil) != tc.wantErr {
				t.Fatalf("err %v, calls %v", err, f.calls)
			}
			if tc.wantErr && !errors.Is(err, ErrBuild) && tc.stopErr == nil {
				t.Fatalf("a deferral must be a retryable DEMO-BUILD: %v", err)
			}
			pending := tc.busy || tc.populated || tc.jobs != ""
			if errors.Is(err, errBudgetPending) != pending {
				t.Fatalf("pending=%v for %v", errors.Is(err, errBudgetPending), err)
			}
			if f.stopped() != tc.wantStop {
				t.Fatalf("stopped=%v, calls %v", f.stopped(), f.calls)
			}
			if !tc.wantStop && tc.stopErr == nil {
				for _, c := range f.calls {
					if strings.HasPrefix(c, "stop") || strings.HasPrefix(c, "set-property") {
						t.Fatalf("changed the slice: %v", f.calls)
					}
				}
			}
		})
	}
}

// A pending budget change keeps the job waiting, not failed: Build retries
// admission until the job's deadline. Any other admission error fails at once.
func TestBuildWaitsOutPendingBudget(t *testing.T) {
	old := budgetRetry
	budgetRetry = 5 * time.Millisecond
	t.Cleanup(func() { budgetRetry = old })
	pending := fmt.Errorf("%w: %w: test", ErrBuild, errBudgetPending)

	w, j, priv, src := workerFixture(t)
	tries := 0
	w.admit = func(context.Context) error {
		if tries++; tries < 3 {
			return pending
		}
		return nil
	}
	ran := false
	w.run = func(context.Context, string, Lock) (BuildOutput, error) { ran = true; return BuildOutput{}, nil }
	wire, _ := SignJob(priv, j)
	if _, err := w.Build(context.Background(), wire, bytes.NewReader(src)); err != nil || !ran || tries != 3 {
		t.Fatalf("err=%v ran=%v tries=%d", err, ran, tries)
	}

	w, j, priv, src = workerFixture(t)
	w.admit = func(context.Context) error { return pending }
	w.run = func(context.Context, string, Lock) (BuildOutput, error) {
		t.Fatal("ran while pending")
		return BuildOutput{}, nil
	}
	wire, _ = SignJob(priv, j)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := w.Build(ctx, wire, bytes.NewReader(src)); !errors.Is(err, errBudgetPending) {
		t.Fatalf("a budget still pending at the deadline: %v", err)
	}

	w, j, priv, src = workerFixture(t)
	calls := 0
	w.admit = func(context.Context) error { calls++; return ErrBuild }
	wire, _ = SignJob(priv, j)
	if _, err := w.Build(context.Background(), wire, bytes.NewReader(src)); !errors.Is(err, ErrBuild) || calls != 1 {
		t.Fatalf("a real admission failure must not retry: %v after %d", err, calls)
	}
}
