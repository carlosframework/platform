package host

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

// Process sizes in the status cell and the committed figure (#1743, spec
// §6.5, §6.7): each worker's own slice is read back from cgroupfs, beside
// web's cell, against the row's process_sizes column.

const workerCellHost = "shop-a.example.com"

// workerSliceDir is host's worker slice under root, as instance-control
// lays it out: a sibling of the copy's slice.
func workerSliceDir(root, host, worker string) string {
	return filepath.Join(root, filepath.Dir(instancectl.SliceControlGroup(host)), instancectl.WorkerSliceName(host, worker))
}

// writeWorkerSlice lays out worker's own slice of host's copy with the
// given memory.max ("" for none written; "unreadable" for a file that
// cannot be read) and cgroup.events.
func writeWorkerSlice(t *testing.T, root, host, worker, memoryMax string, populated bool) {
	t.Helper()
	dir := workerSliceDir(root, host, worker)
	switch memoryMax {
	case "":
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	case "unreadable":
		// A directory where the file should be: the read fails, and not
		// as a file that is absent.
		if err := os.MkdirAll(filepath.Join(dir, "memory.max"), 0o755); err != nil {
			t.Fatal(err)
		}
	default:
		writeMemoryMax(t, dir, memoryMax)
	}
	events := "populated 0\nfrozen 0\n"
	if populated {
		events = "populated 1\nfrozen 0\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte(events), 0o644); err != nil {
		t.Fatal(err)
	}
}

// awakeAt12g is an awake nested copy whose web runs at 12g, as wanted.
func awakeAt12g(t *testing.T, root, host string) activator.SizeState {
	t.Helper()
	unit := instancectl.UnitName(instancectl.RoleRun, host)
	writeMemoryMax(t, filepath.Join(root, instancectl.SliceControlGroup(host)), strconv.FormatInt(12<<30, 10))
	writeMemoryMax(t, filepath.Join(root, instancectl.SliceControlGroup(host), unit), "max")
	return activator.SizeState{Unit: unit, Sandbox: execsandbox.FamilySystemd, Want: mustSizeNamed(t, "12g")}
}

func rootfsRoute(host, processSizes string) registry.Route {
	return registry.Route{Host: host, Kind: "instance", Runtime: registry.RuntimeRootfsV1, ProcessSizes: processSizes}
}

func TestRowSizeCellWithWorkers(t *testing.T) {
	t.Parallel()
	const (
		gib12 = "12884901888"
		gib8  = "8589934592"
	)
	for _, c := range []struct {
		name      string
		column    string
		memoryMax string // the worker slice's memory.max; "-" for no slice
		populated bool
		shared    bool // WorkerShared
		want      string
	}{
		{"in force as wanted", "sidekiq=12g", gib12, true, false, "12g sidekiq:12g"},
		{"a changed size waits for the next start", "sidekiq=12g", gib8, true, false, "12g sidekiq:8g>12g"},
		{"no slice while a size is named", "sidekiq=12g", "-", false, false, "12g sidekiq:shared"},
		{"cleared while it runs in its slice", "", gib12, true, false, "12g sidekiq:12g>shared"},
		{"a reverted residue", "", "max", false, false, "12g"},
		{"unreadable", "sidekiq=12g", "unreadable", true, false, "12g sidekiq:?"},
		{"plain", "", "-", false, false, "12g"},
		// Beyond the brief's table.
		{"an idle residue after a clear", "", gib12, false, false, "12g"},
		{"the running worker is shared beside a residue", "sidekiq=12g", gib12, false, true, "12g sidekiq:shared"},
		{"a reverted residue while a size is named", "sidekiq=12g", "max", false, false, "12g sidekiq:shared"},
		{"a size this box does not know runs shared", "sidekiq=2g", "-", false, false, "12g sidekiq:shared"},
		{"a size this box does not know, still capped", "sidekiq=2g", gib12, true, false, "12g sidekiq:12g>shared"},
		{"a limit that is no fleet size", "sidekiq=12g", "1073741824", true, false, "12g sidekiq:?"},
		{"a column that does not parse", "sidekiq", "-", false, false, "12g"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			st := awakeAt12g(t, root, workerCellHost)
			if c.memoryMax != "-" {
				writeWorkerSlice(t, root, workerCellHost, "sidekiq", c.memoryMax, c.populated)
			}
			svc := &fakeSizeStater{states: map[string]activator.SizeState{workerCellHost: st},
				shared: map[string]bool{workerCellHost + "/sidekiq": c.shared}}
			src := &sizeSource{svc: svc, cgroupRoot: root}
			got, sandbox := rowSizeCell(src, rootfsRoute(workerCellHost, c.column), activator.LayoutNested)
			if got != c.want {
				t.Errorf("cell = %q, want %q", got, c.want)
			}
			if sandbox != string(execsandbox.FamilySystemd) {
				t.Errorf("sandbox = %q, want systemd", sandbox)
			}
		})
	}
}

// Several workers are sorted by name, each after web's cell; another
// copy's worker slice is not this copy's.
func TestRowSizeCellSortsWorkers(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	st := awakeAt12g(t, root, workerCellHost)
	writeWorkerSlice(t, root, workerCellHost, "sidekiq", "12884901888", true)
	writeWorkerSlice(t, root, workerCellHost, "mail-jobs", "8589934592", true)
	writeWorkerSlice(t, root, "shop-b.example.com", "sidekiq", "4294967296", true)
	svc := &fakeSizeStater{states: map[string]activator.SizeState{workerCellHost: st}}
	src := &sizeSource{svc: svc, cgroupRoot: root}
	got, _ := rowSizeCell(src, rootfsRoute(workerCellHost, "sidekiq=12g,mail-jobs=8g"), activator.LayoutNested)
	if want := "12g mail-jobs:8g sidekiq:12g"; got != want {
		t.Errorf("cell = %q, want %q", got, want)
	}
	// Asleep, or not nested: no worker cells, as no web cell.
	if got, _ := rowSizeCell(src, rootfsRoute("shop-c.example.com", "sidekiq=12g"), activator.LayoutNested); got != "-" {
		t.Errorf("asleep cell = %q, want -", got)
	}
	if got, _ := rowSizeCell(src, rootfsRoute(workerCellHost, "sidekiq=12g"), activator.LayoutFlat); got != "-" {
		t.Errorf("flat cell = %q, want -", got)
	}
}

// workerSizeCells is "" for a copy with no process size and no worker
// slice: the plain row's cell is the one it always was.
func TestWorkerSizeCellsPlainIsEmpty(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	awakeAt12g(t, root, workerCellHost)
	never := func(string) bool { t.Error("WorkerShared asked about a copy with no process size"); return false }
	if got := workerSizeCells(root, rootfsRoute(workerCellHost, ""), never); got != "" {
		t.Errorf("plain cells = %q, want none", got)
	}
	// With no parent slice at all, as on a box with no nested copy.
	if got := workerSizeCells(t.TempDir(), registry.Route{Host: workerCellHost, Kind: "instance"}, never); got != "" {
		t.Errorf("plain cells, no parent = %q, want none", got)
	}
}

func TestSizeCommittedCountsWorkerSizes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const (
		awake   = "shop-a.example.com" // 12g, sidekiq=12g
		asleep  = "shop-b.example.com" // sidekiq=12g, asleep
		cleared = "shop-c.example.com" // 12g, no column, its worker still capped at 8g
		unknown = "shop-d.example.com" // 12g, a size this box does not know
	)
	states := map[string]activator.SizeState{}
	for _, h := range []string{awake, cleared, unknown} {
		states[h] = awakeAt12g(t, root, h)
	}
	writeWorkerSlice(t, root, cleared, "sidekiq", "8589934592", true)
	src := &sizeSource{svc: &fakeSizeStater{states: states}, cgroupRoot: root}

	for _, c := range []struct {
		name string
		rt   registry.Route
		want int64
	}{
		{"awake", rootfsRoute(awake, "sidekiq=12g"), 24576},
		{"asleep", rootfsRoute(asleep, "sidekiq=12g"), 0},
		{"cleared while it runs capped", rootfsRoute(cleared, ""), 12288 + 8192},
		{"a size this box does not know", rootfsRoute(unknown, "sidekiq=2g"), 12288},
	} {
		got := sizeCommittedMiB(src, []registry.Route{c.rt})
		if got == nil || *got != c.want {
			t.Errorf("%s: committed = %v, want %d", c.name, got, c.want)
		}
	}
}
