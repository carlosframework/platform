package host

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/instancectl"
)

// The retired-generation census walks every child of
// carlos-instances.slice (rootgeneration_retired_linux.go), so it sees a
// unit under a worker slice with no change: a sibling of the copy's slice
// is one more child. A process there that the census cannot account for
// refuses, as one under the copy's slice does (process sizes spec §6.5).
func TestRetiredGenerationWalkSeesAWorkerSlice(t *testing.T) {
	const host = workerSliceTestHost
	for _, worker := range []string{"sidekiq", "mail-jobs"} {
		t.Run(worker, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "carlos.slice", "carlos-instances.slice")
			copySlice := filepath.Join(root, instancectl.SliceName(host))
			workerSlice := filepath.Join(root, instancectl.WorkerSliceName(host, worker))
			unit := filepath.Join(workerSlice, instancectl.WorkerUnitName(host, worker))
			for _, dir := range []string{root, copySlice, workerSlice, unit} {
				procsDir(t, dir, "")
			}
			if err := emptyGenerationGroups(t.Context(), root); err != nil {
				t.Fatalf("every slice empty: %v", err)
			}
			// Only the worker slice runs: the walk reports it.
			procsDir(t, unit, "42\n")
			if err := emptyGenerationGroups(t.Context(), root); err == nil {
				t.Fatal("a process under a worker slice was not reported")
			}
			// A worker slice with no kernel evidence is not empty either.
			if err := os.Remove(filepath.Join(unit, "cgroup.procs")); err != nil {
				t.Fatal(err)
			}
			if err := emptyGenerationGroups(t.Context(), root); err == nil {
				t.Fatal("a worker slice with no cgroup.procs read as empty")
			}
		})
	}
	// An absent parent is empty.
	if err := emptyGenerationGroups(t.Context(), filepath.Join(t.TempDir(), "carlos.slice", "carlos-instances.slice")); err != nil {
		t.Fatalf("absent parent: %v", err)
	}
	// A parent that cannot be walked is not.
	file := filepath.Join(t.TempDir(), "carlos-instances.slice")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := emptyGenerationGroups(t.Context(), filepath.Join(file, "x")); err == nil {
		t.Fatal("an unwalkable parent read as empty")
	}
}
