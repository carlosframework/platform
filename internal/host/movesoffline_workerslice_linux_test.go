package host

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/instancectl"
)

const workerSliceTestHost = "shop-a.example.com"

// procsDir makes a cgroup directory holding the given pids.
func procsDir(t *testing.T, dir string, pids string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"), []byte(pids), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The offline move's source reports stopped on a count of zero. A capped
// worker runs in a sibling of the copy's slice, so the count takes every
// slice of the copy physically present, whatever the setting says now
// (process sizes spec §6.5, anti-goal 2).
func TestOfflineMoveCountsWorkerSliceProcs(t *testing.T) {
	const host = workerSliceTestHost
	parentOf := func(root string) string {
		return filepath.Join(root, "carlos.slice", "carlos-instances.slice")
	}
	for _, worker := range []string{"sidekiq", "mail-jobs"} {
		t.Run(worker, func(t *testing.T) {
			execRoot, cgRoot := t.TempDir(), t.TempDir()
			procs := func(h string) (int, error) { return hostProcsEverySlice(execRoot, cgRoot, h) }

			// An absent parent slice: nothing has run here. Zero.
			if n, err := procs(host); err != nil || n != 0 {
				t.Fatalf("absent parent: %d, %v; want 0, nil", n, err)
			}

			parent := parentOf(cgRoot)
			copySlice := filepath.Join(parent, instancectl.SliceName(host))
			workerSlice := filepath.Join(parent, instancectl.WorkerSliceName(host, worker))
			unit := instancectl.WorkerUnitName(host, worker)
			procsDir(t, copySlice, "")
			procsDir(t, workerSlice, "")
			procsDir(t, filepath.Join(workerSlice, unit), "")
			// Another copy's slices, populated, are not this host's.
			procsDir(t, filepath.Join(parent, instancectl.SliceName("shop-b.example.com")), "9\n")
			procsDir(t, filepath.Join(parent, instancectl.WorkerSliceName("shop-b.example.com", worker)), "10\n")
			if n, err := procs(host); err != nil || n != 0 {
				t.Fatalf("every slice empty: %d, %v; want 0, nil", n, err)
			}

			// Only the worker slice runs (the setting may since have been
			// cleared: nothing here reads it). One process, counted once.
			procsDir(t, filepath.Join(workerSlice, unit), "4242\n")
			if n, err := procs(host); err != nil || n != 1 {
				t.Fatalf("only a worker: %d, %v; want 1, nil", n, err)
			}
			// The copy's slice alone would have said zero.
			if n, err := cgroup.HostProcs(execRoot, host, copySlice); err != nil || n != 0 {
				t.Fatalf("the copy's slice alone: %d, %v; want 0, nil", n, err)
			}

			// The flat exec cgroup counts once beside it.
			procsDir(t, filepath.Join(execRoot, cgroup.ExecName(host)), "7\n")
			if n, err := procs(host); err != nil || n != 2 {
				t.Fatalf("a worker and a flat process: %d, %v; want 2, nil", n, err)
			}
			// And web in the copy's slice.
			procsDir(t, filepath.Join(copySlice, instancectl.RootfsUnitName(instancectl.RoleRun, host)), "8\n")
			if n, err := procs(host); err != nil || n != 3 {
				t.Fatalf("web, a worker and a flat process: %d, %v; want 3, nil", n, err)
			}

			// A worker slice that cannot be read is an error, never zero.
			if err := os.Remove(filepath.Join(workerSlice, unit, "cgroup.procs")); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(workerSlice, unit, "cgroup.procs"), 0o755); err != nil {
				t.Fatal(err)
			}
			if n, err := procs(host); err == nil {
				t.Fatalf("an unreadable worker slice counted %d", n)
			}
		})
	}
}

// A parent slice that cannot be listed is an error, never zero.
func TestOfflineMoveProcsUnreadableParent(t *testing.T) {
	execRoot, cgRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(cgRoot, "carlos.slice"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cgRoot, "carlos.slice", "carlos-instances.slice"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if n, err := hostProcsEverySlice(execRoot, cgRoot, workerSliceTestHost); err == nil {
		t.Fatalf("an unlistable parent counted %d", n)
	}
	if dirs, err := hostSliceCgroups(cgRoot, workerSliceTestHost); err == nil {
		t.Fatalf("hostSliceCgroups = %q, nil; want an error", dirs)
	}
}

// hostSliceCgroups is the copy's slice, then each worker slice present.
func TestHostSliceCgroupsListsWorkerSlices(t *testing.T) {
	const host = workerSliceTestHost
	root := t.TempDir()
	parent := filepath.Join(root, "carlos.slice", "carlos-instances.slice")
	for _, name := range []string{
		instancectl.WorkerSliceName(host, "sidekiq"),
		instancectl.WorkerSliceName(host, "mail-jobs"),
		instancectl.WorkerSliceName("shop-b.example.com", "sidekiq"),
	} {
		if err := os.MkdirAll(filepath.Join(parent, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	got, err := hostSliceCgroups(root, host)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		filepath.Join(parent, instancectl.SliceName(host)),
		filepath.Join(parent, instancectl.WorkerSliceName(host, "mail-jobs")),
		filepath.Join(parent, instancectl.WorkerSliceName(host, "sidekiq")),
	}
	if len(got) != len(want) {
		t.Fatalf("hostSliceCgroups = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("hostSliceCgroups = %q, want %q", got, want)
		}
	}
}
