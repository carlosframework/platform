package host

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/instancectl"
)

// The per-host metrics and process sizes (#1743, spec §6.5, §6.7): a
// capped worker runs in a slice of its own, a sibling of its copy's, and
// its use is the host's. nestedUnitReadings adds the units of each worker
// slice of the host to the host's one reading, from one listing of the
// parent per call.

// writeNestedUnit lays out one unit cgroup under slice in root with the
// given CPU, memory and IO.
func writeNestedUnit(t *testing.T, root, slice, unit string, cpuUsec, memBytes, rbytes int64) {
	t.Helper()
	dir := filepath.Join(root, slice, unit)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"cpu.stat":       "usage_usec " + strconv.FormatInt(cpuUsec, 10) + "\n",
		"memory.current": strconv.FormatInt(memBytes, 10) + "\n",
		"io.stat":        "259:0 rbytes=" + strconv.FormatInt(rbytes, 10) + " wbytes=0 rios=1 wios=0\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNestedUnitReadingsIncludeWorkerSlices(t *testing.T) {
	t.Parallel()
	const (
		host  = "shop-a.example.com"
		other = "shop-b.example.com"
	)
	run := instancectl.UnitName(instancectl.RoleRun, host)
	worker := instancectl.WorkerUnitName(host, "sidekiq")
	mailJobs := instancectl.WorkerUnitName(host, "mail-jobs")

	// Today's reading: the copy's slice alone.
	plain := t.TempDir()
	writeNestedUnit(t, plain, instancectl.SliceName(host), run, 1_000_000, 100<<20, 4096)
	before := nestedUnitReadings(plain, []string{host}, nestedStart{})[cgroup.ExecName(host)]
	want := readUnitRaw(filepath.Join(plain, instancectl.SliceName(host), run))
	if before.cpuUsec == nil || *before.cpuUsec != *want.cpuUsec || *before.memBytes != *want.memBytes || *before.readBytes != *want.readBytes {
		t.Fatalf("plain reading = %+v, want the run unit's own %+v", before, want)
	}

	// The same copy with two capped workers, and another copy's worker.
	root := t.TempDir()
	writeNestedUnit(t, root, instancectl.SliceName(host), run, 1_000_000, 100<<20, 4096)
	writeNestedUnit(t, root, instancectl.WorkerSliceName(host, "sidekiq"), worker, 2_000_000, 200<<20, 8192)
	writeNestedUnit(t, root, instancectl.WorkerSliceName(host, "mail-jobs"), mailJobs, 500_000, 50<<20, 0)
	writeNestedUnit(t, root, instancectl.WorkerSliceName(other, "sidekiq"), instancectl.WorkerUnitName(other, "sidekiq"), 9_000_000, 900<<20, 9)
	got := nestedUnitReadings(root, []string{host}, nestedStart{})
	r, ok := got[cgroup.ExecName(host)]
	if !ok {
		t.Fatalf("readings = %v, want one for %s", got, host)
	}
	if len(got) != 1 {
		t.Errorf("readings = %v, want only %s's: a worker slice is its host's, never a reading of its own", got, host)
	}
	if got := nestedInt(r.cpuUsec); got != "3500000" {
		t.Errorf("cpu = %s, want 3500000 (the copy's and its two workers')", got)
	}
	if got := nestedInt(r.memBytes); got != strconv.Itoa(350<<20) {
		t.Errorf("memory = %s, want %d", got, 350<<20)
	}
	if got := nestedInt(r.readBytes); got != "12288" {
		t.Errorf("read bytes = %s, want 12288", got)
	}
	if r.members == before.members {
		t.Errorf("members %q are the copy's alone; a worker unit's cgroup is a member", r.members)
	}

	// A worker slice with no copy slice beside it (the copy's units are
	// gone, a worker still runs) is still the host's.
	lone := t.TempDir()
	writeNestedUnit(t, lone, instancectl.WorkerSliceName(host, "sidekiq"), worker, 2_000_000, 200<<20, 8192)
	if r := nestedUnitReadings(lone, []string{host}, nestedStart{})[cgroup.ExecName(host)]; nestedInt(r.memBytes) != strconv.Itoa(200<<20) {
		t.Errorf("a worker slice alone reads memory %s, want its unit's %d", nestedInt(r.memBytes), 200<<20)
	}
}

// nestedInt prints a reading's field: its value, or "nil".
func nestedInt(p *int64) string {
	if p == nil {
		return "nil"
	}
	return strconv.FormatInt(*p, 10)
}
