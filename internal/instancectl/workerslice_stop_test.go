//go:build linux

package instancectl

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/provision"
)

// The canonical worker slices of the fixture's copy, written out so these
// tests do not lean on the helpers they check: the DECODED instance ID
// and the worker name, escaped once, together.
var canonicalWorkerSlice = map[string]string{
	"sidekiq":   `carlos-instances-shop\x2da.example.com:sidekiq.slice`,
	"mail-jobs": `carlos-instances-shop\x2da.example.com:mail\x2djobs.slice`,
}

// writeEvents writes dir/cgroup.events, making dir.
func writeEvents(t *testing.T, dir string, populated bool) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	v := "populated 0\nfrozen 0\n"
	if populated {
		v = "populated 1\nfrozen 0\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte(v), 0o644); err != nil {
		t.Fatal(err)
	}
}

// workerSliceDir is the cgroup directory of worker's canonical slice, and
// workerGroupDir its unit's group there.
func (f *rootfsBox) workerSliceDir(worker string) string {
	return filepath.Join(f.srv.CgroupRoot, "carlos.slice", "carlos-instances.slice", canonicalWorkerSlice[worker])
}

func (f *rootfsBox) workerGroupDir(worker string) string {
	return filepath.Join(f.workerSliceDir(worker), WorkerUnitName(f.host, worker))
}

// plantResidue leaves what a capped start leaves behind it for worker: the
// slice's runtime drop-in directory under the control directory, and the
// slice's cgroup, empty.
func (f *rootfsBox) plantResidue(t *testing.T, worker string) (slice string) {
	t.Helper()
	slice = canonicalWorkerSlice[worker]
	dir := filepath.Join(f.srv.ControlDir, slice+".d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "50-MemoryMax.conf"), []byte("[Slice]\nMemoryMax=12884901888\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeEvents(t, f.workerSliceDir(worker), false)
	return slice
}

// workerFilesKept reports whether worker's drop-in is still on disk.
func (f *rootfsBox) workerFilesKept(worker string) bool {
	_, err := os.Stat(filepath.Join(f.srv.DropInDir, WorkerUnitName(f.host, worker)+".d", DropInName))
	return err == nil
}

// postWithin is f.post that fails the test when the handler has not
// answered in time: a handler parked on a lock it already holds.
func (f *rootfsBox) postWithin(t *testing.T, path string, q url.Values) (int, string) {
	t.Helper()
	done := make(chan httpAnswer, 1)
	go func() {
		status, body := f.post(t, path, q)
		done <- httpAnswer{status, body}
	}()
	select {
	case a := <-done:
		return a.status, a.body
	case <-time.After(20 * time.Second):
		t.Fatalf("POST %s did not answer: the handler is parked", path)
		return 0, ""
	}
}

// workerStopQuery is a rootfs worker's /stop query.
func (f *rootfsBox) workerStopQuery(worker string) url.Values {
	return url.Values{"host": {f.host}, "runtime": {"rootfs"}, "role": {string(RoleWorker)}, "worker": {worker}}
}

// Spec §9, goal 5 (Astra P2): the stop of a worker that never had a slice
// of its own makes the systemctl calls and gives the answer it did before
// process sizes. The golden was captured from this test at the parent
// commit (f11dc9321); UPDATE_WORKER_STOP_GOLDEN=1 rewrites it, which only
// a deliberate change of the plain stop should need.
func TestOrdinaryWorkerStopIsByteIdentical(t *testing.T) {
	f := processSizeBox(t)
	f.warm(t)
	unit := WorkerUnitName(f.host, "sidekiq")
	if status, body := f.post(t, "/start", f.workerQuery("sidekiq", cgroup.TierChildren.MemoryMax)); status != 200 {
		t.Fatalf("worker start: %d %s", status, body)
	}
	f.ctl.reset()
	status, body := f.post(t, "/stop", f.workerStopQuery("sidekiq"))
	got := "# systemctl\n" + strings.Join(f.ctl.snapshot(), "\n") + "\n# answer\n" + strconv.Itoa(status) + " " + body + "\n"
	golden := filepath.Join("testdata", "worker_stop_plain.golden")
	if os.Getenv("UPDATE_WORKER_STOP_GOLDEN") != "" {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("an ordinary worker stop changed:\n%s\nwant\n%s", got, want)
	}
	if _, err := os.Stat(filepath.Join(f.srv.DropInDir, unit+".d")); err == nil {
		t.Error("the stopped worker kept its drop-in directory")
	}
}

// Spec §6.5, the termination-proofs row: a capped worker's group is under
// its own slice, so a proof that read only the copy's slice path and
// systemd's (empty) answer would hold while the worker still ran.
func TestStopCappedWorkerProvesTheWorkerSlicePath(t *testing.T) {
	for _, worker := range []string{"sidekiq", "mail-jobs"} {
		t.Run(worker, func(t *testing.T) {
			f, _ := cappedWorkerBox(t, allowOneSource)
			f.srv.cgroupWaitBudget = 50 * time.Millisecond
			_, slice := f.answerCappedStart(t, worker)
			if slice != canonicalWorkerSlice[worker] {
				t.Fatalf("the worker slice is %s, want %s", slice, canonicalWorkerSlice[worker])
			}
			if status, body := f.post(t, "/start", f.cappedQuery(worker)); status != 200 {
				t.Fatalf("capped start: %d %s", status, body)
			}
			// systemd reports the unit inactive (the model, after the stop)
			// and no control group; the copy-slice path is absent.
			if _, err := os.Stat(filepath.Join(f.srv.CgroupRoot, parentSlices, SliceName(f.host), WorkerUnitName(f.host, worker))); err == nil {
				t.Fatal("fixture: the copy-slice path exists")
			}
			writeEvents(t, f.workerGroupDir(worker), true)
			status, body := f.post(t, "/stop", f.workerStopQuery(worker))
			if status != statusGenUnproven || !strings.Contains(body, "termination unproven") {
				t.Fatalf("a stop with the worker slice's group populated answered %d %s, want %d", status, body, statusGenUnproven)
			}
			if !f.workerFilesKept(worker) {
				t.Fatal("the files of a worker still running in its slice were removed")
			}
			f.ctl.mustNotHaveCall(t, "revert")
			writeEvents(t, f.workerGroupDir(worker), false)
			if status, body := f.post(t, "/stop", f.workerStopQuery(worker)); status != 204 {
				t.Fatalf("a stop with the group empty answered %d %s", status, body)
			}
			if f.workerFilesKept(worker) {
				t.Error("the proven worker kept its files")
			}
		})
	}
}

// The proof reads the worker-slice path whatever the setting says: a
// server that was never sent a worker_memory_max (a cleared setting, a
// restarted service) still finds a worker running in a slice of its own.
func TestStopAfterClearStillProvesTheWorkerSlice(t *testing.T) {
	for _, worker := range []string{"sidekiq", "mail-jobs"} {
		t.Run(worker, func(t *testing.T) {
			f := processSizeBox(t)
			f.srv.cgroupWaitBudget = 50 * time.Millisecond
			f.warm(t)
			if status, body := f.post(t, "/start", f.workerQuery(worker, cgroup.TierChildren.MemoryMax)); status != 200 {
				t.Fatalf("worker start: %d %s", status, body)
			}
			writeEvents(t, f.workerGroupDir(worker), true)
			status, body := f.post(t, "/stop", f.workerStopQuery(worker))
			if status != statusGenUnproven || !strings.Contains(body, "termination unproven") {
				t.Fatalf("a stop with the worker slice's group populated answered %d %s, want %d", status, body, statusGenUnproven)
			}
			if !f.workerFilesKept(worker) {
				t.Fatal("the files of a worker still running in its slice were removed")
			}
			writeEvents(t, f.workerGroupDir(worker), false)
			if status, body := f.post(t, "/stop", f.workerStopQuery(worker)); status != 204 {
				t.Fatalf("a stop with the group empty answered %d %s", status, body)
			}
			if f.workerFilesKept(worker) {
				t.Error("the proven worker kept its files")
			}
		})
	}
}

// Both sweeps build the copy's slice from the unit's name; a worker in a
// slice of its own is seen all the same (C22, C23).
func TestLeftoverSweepSeesAWorkerInItsSlice(t *testing.T) {
	const worker = "mail-jobs"
	box := func(t *testing.T) (*rootfsBox, string) {
		f := processSizeBox(t)
		f.srv.cgroupWaitBudget = 50 * time.Millisecond
		f.warm(t)
		if status, body := f.post(t, "/start", f.workerQuery(worker, cgroup.TierChildren.MemoryMax)); status != 200 {
			t.Fatalf("worker start: %d %s", status, body)
		}
		writeEvents(t, f.workerGroupDir(worker), true)
		return f, WorkerUnitName(f.host, worker)
	}
	t.Run("POST sweep", func(t *testing.T) {
		f, unit := box(t)
		f.ctl.set("list-units", unit+" loaded active running\n")
		f.ctl.set("list-jobs", "")
		status, body := f.post(t, "/sweep", nil)
		if status != 502 || !strings.Contains(body, "processes remain") {
			t.Fatalf("a sweep past a worker running in its slice answered %d %s", status, body)
		}
		if !f.workerFilesKept(worker) {
			t.Fatal("POST /sweep removed the files of a worker running in its slice")
		}
		writeEvents(t, f.workerGroupDir(worker), false)
		if status, body := f.post(t, "/sweep", nil); status != 200 {
			t.Fatalf("a sweep with the group empty answered %d %s", status, body)
		}
		if f.workerFilesKept(worker) {
			t.Error("POST /sweep kept the files of a proven worker")
		}
	})
	t.Run("leftover sweep", func(t *testing.T) {
		f, unit := box(t)
		f.ctl.set("show -p ActiveState --value "+unit, "inactive\n")
		f.srv.sweepGenLeftovers(context.Background(), nil)
		if !f.workerFilesKept(worker) {
			t.Fatal("the leftover sweep removed the files of a worker running in its slice")
		}
		writeEvents(t, f.workerGroupDir(worker), false)
		f.srv.sweepGenLeftovers(context.Background(), nil)
		if f.workerFilesKept(worker) {
			t.Error("the leftover sweep kept the files of a proven worker")
		}
	})
}

// Spec §6.6: at a proven stop of a worker with residue, its slice is
// reverted, then stopped, and its due file goes. A slice that is populated
// or unreadable is left exactly as it is.
func TestRevertThenStopAtProvenWorkerStop(t *testing.T) {
	const worker = "sidekiq"
	box := func(t *testing.T) (f *rootfsBox, unit, slice, due string) {
		f, _ = cappedWorkerBox(t, allowOneSource)
		due = t.TempDir()
		f.srv.Egress.DueDir = due
		unit, _ = f.answerCappedStart(t, worker)
		if status, body := f.post(t, "/start", f.cappedQuery(worker)); status != 200 {
			t.Fatalf("capped start: %d %s", status, body)
		}
		slice = f.plantResidue(t, worker)
		f.srv.Egress.keepDueRevoke(slice)
		if _, ok := readDueFile(t, due, slice); !ok {
			t.Fatal("fixture: no due file for the worker slice")
		}
		f.ctl.reset()
		return f, unit, slice, due
	}
	proof := func(unit string) []string {
		return []string{"show -p ActiveState --value " + unit, "show -p ControlGroup --value " + unit}
	}
	t.Run("stop", func(t *testing.T) {
		f, unit, slice, due := box(t)
		if status, body := f.post(t, "/stop", f.workerStopQuery(worker)); status != 204 {
			t.Fatalf("stop: %d %s", status, body)
		}
		want := append(append([]string{"stop " + unit}, proof(unit)...), "revert "+slice, "stop "+slice)
		if got := f.ctl.snapshot(); !reflect.DeepEqual(got, want) {
			t.Errorf("the stop's calls:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if _, ok := readDueFile(t, due, slice); ok {
			t.Error("the worker slice's due file outlived its teardown")
		}
		if f.workerFilesKept(worker) {
			t.Error("the proven worker kept its files")
		}
		if !f.srv.Egress.copyLockFree(f.host) {
			t.Error("the copy's lock is still held after the stop")
		}
	})
	t.Run("POST sweep", func(t *testing.T) {
		f, unit, slice, due := box(t)
		f.ctl.set("list-units", unit+" loaded active running\n")
		f.ctl.set("list-jobs", "")
		if status, body := f.post(t, "/sweep", nil); status != 200 {
			t.Fatalf("sweep: %d %s", status, body)
		}
		f.ctl.mustHaveCallsInOrder(t, "stop "+unit, "show -p ControlGroup --value "+unit, "revert "+slice, "stop "+slice)
		if _, ok := readDueFile(t, due, slice); ok {
			t.Error("the worker slice's due file outlived its teardown")
		}
	})
	t.Run("leftover sweep", func(t *testing.T) {
		f, unit, slice, due := box(t)
		f.ctl.set("show -p ActiveState --value "+unit, "inactive\n")
		f.srv.sweepGenLeftovers(context.Background(), nil)
		// The sweep's own look at the unit's state, then the proof.
		want := append(append([]string{"show -p ActiveState --value " + unit}, proof(unit)...), "revert "+slice, "stop "+slice)
		if got := f.ctl.snapshot(); !reflect.DeepEqual(got, want) {
			t.Errorf("the leftover sweep's calls:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if _, ok := readDueFile(t, due, slice); ok {
			t.Error("the worker slice's due file outlived its teardown")
		}
		if f.workerFilesKept(worker) {
			t.Error("the leftover sweep kept the files of a proven worker")
		}
	})
	for name, plant := range map[string]func(t *testing.T, f *rootfsBox){
		"populated": func(t *testing.T, f *rootfsBox) { writeEvents(t, f.workerSliceDir(worker), true) },
		"unreadable": func(t *testing.T, f *rootfsBox) {
			events := filepath.Join(f.workerSliceDir(worker), "cgroup.events")
			if err := os.Remove(events); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(events, 0o755); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, unit, slice, due := box(t)
			plant(t, f)
			// The worker's own group is gone, so the unit is proven and
			// its files go; the slice holds something else, or cannot be
			// read, and is not touched.
			if status, body := f.post(t, "/stop", f.workerStopQuery(worker)); status != 204 {
				t.Fatalf("stop: %d %s", status, body)
			}
			want := append([]string{"stop " + unit}, proof(unit)...)
			if got := f.ctl.snapshot(); !reflect.DeepEqual(got, want) {
				t.Errorf("the stop's calls:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			if _, ok := readDueFile(t, due, slice); !ok {
				t.Error("the due file of a slice that was not torn down is gone")
			}
		})
	}
	// A revert that fails stops nothing and forgets nothing: the residue
	// is still there for the next trigger.
	t.Run("revert fails", func(t *testing.T) {
		f, _, slice, due := box(t)
		f.ctl.fail["revert "+slice] = errors.New("exit status 1")
		if status, body := f.post(t, "/stop", f.workerStopQuery(worker)); status != 204 {
			t.Fatalf("stop: %d %s", status, body)
		}
		f.ctl.mustHaveCall(t, "revert "+slice)
		f.ctl.mustNotHaveCall(t, "stop "+slice)
		if _, ok := readDueFile(t, due, slice); !ok {
			t.Error("the due file of a slice whose revert failed is gone")
		}
	})
}

// Fable P2-1: a capped start whose unit lands in the wrong slice ends it
// through the start's own proof, under the copy's lock it already holds.
// It reverts nothing, so it never asks for that lock again.
func TestMisplacedCappedStartReturns(t *testing.T) {
	f, _ := cappedWorkerBox(t, allowOneSource)
	unit, slice := f.answerCappedStart(t, "sidekiq")
	f.plantResidue(t, "sidekiq")
	elsewhere := "/carlos.slice/carlos-instances.slice/" + SliceName(f.host) + "/" + unit
	f.ctl.set(rootfsPostStartShow+" "+unit, "InvocationID="+strings.Repeat("ab", 16)+"\nSlice="+SliceName(f.host)+"\nControlGroup="+elsewhere+"\nMemoryDenyWriteExecute=yes\n")
	status, body := f.postWithin(t, "/start", f.cappedQuery("sidekiq"))
	if status != 502 || !strings.Contains(body, "not serving "+unit) {
		t.Fatalf("a misplaced capped start answered %d %s, want 502", status, body)
	}
	if !f.srv.Egress.copyLockFree(f.host) {
		t.Error("the copy's lock is still held after the misplaced start")
	}
	f.ctl.mustHaveCall(t, "stop "+unit)
	f.ctl.mustNotHaveCall(t, "revert")
	f.ctl.mustNotHaveCall(t, "stop "+slice)
	if f.workerFilesKept("sidekiq") {
		t.Error("the misplaced worker kept its files")
	}
}

// A capped start that systemd refuses abandons the unit and reverts
// nothing: the next start rewrites the slice or reverts it.
func TestFailedCappedStartDoesNotRevert(t *testing.T) {
	f, _ := cappedWorkerBox(t, allowOneSource)
	unit, slice := f.answerCappedStart(t, "sidekiq")
	f.plantResidue(t, "sidekiq")
	f.ctl.fail["start "+unit] = errors.New("exit status 1")
	status, body := f.postWithin(t, "/start", f.cappedQuery("sidekiq"))
	if status != 502 {
		t.Fatalf("a failed capped start answered %d %s, want 502", status, body)
	}
	f.ctl.mustHaveCallsInOrder(t, "start "+unit, "kill --signal=SIGKILL "+unit)
	f.ctl.mustNotHaveCall(t, "revert")
	f.ctl.mustNotHaveCall(t, "stop "+slice)
	if !f.srv.Egress.copyLockFree(f.host) {
		t.Error("the copy's lock is still held after the failed start")
	}
	if f.workerFilesKept("sidekiq") {
		t.Error("the abandoned worker kept its files")
	}
}

// The setting was cleared: an uncapped start that finds the worker's old
// slice reverts and stops it before anything of the start is laid out, and
// refuses when something still runs there.
func TestUncappedStartRevertsAResidualSlice(t *testing.T) {
	f, _ := cappedWorkerBox(t, allowOneSource)
	unit := WorkerUnitName(f.host, "sidekiq")
	slice := f.plantResidue(t, "sidekiq")
	if status, body := f.postWithin(t, "/start", f.workerQuery("sidekiq", size4g)); status != 200 {
		t.Fatalf("an uncapped start over an empty residual slice: %d %s", status, body)
	}
	f.ctl.mustHaveCallsInOrder(t, "revert "+slice, "stop "+slice, "start "+unit)
	if calls := f.ctl.snapshot(); calls[0] != "revert "+slice || calls[1] != "stop "+slice {
		t.Errorf("the start's first calls are %q, want the revert and the stop of %s", calls[:2], slice)
	}
	got, err := os.ReadFile(filepath.Join(f.srv.DropInDir, unit+".d", DropInName))
	if err != nil || !strings.Contains(string(got), "Slice="+SliceName(f.host)+"\n") {
		t.Errorf("the uncapped worker's drop-in does not name the copy's slice: %v\n%s", err, got)
	}
	if !f.srv.Egress.copyLockFree(f.host) {
		t.Error("the copy's lock is still held after the start")
	}

	t.Run("populated", func(t *testing.T) {
		f, _ := cappedWorkerBox(t, allowOneSource)
		unit := WorkerUnitName(f.host, "sidekiq")
		slice := f.plantResidue(t, "sidekiq")
		writeEvents(t, f.workerSliceDir("sidekiq"), true)
		status, body := f.postWithin(t, "/start", f.workerQuery("sidekiq", size4g))
		if status != 409 || !strings.Contains(body, slice) {
			t.Fatalf("an uncapped start over a populated residual slice answered %d %s, want 409", status, body)
		}
		f.ctl.mustNotHaveCall(t, "revert")
		f.ctl.mustNotHaveCall(t, "stop")
		f.ctl.mustNotHaveCall(t, "start "+unit)
		if f.workerFilesKept("sidekiq") {
			t.Error("the refused start wrote a drop-in")
		}
	})
	t.Run("revert fails", func(t *testing.T) {
		f, _ := cappedWorkerBox(t, allowOneSource)
		unit := WorkerUnitName(f.host, "sidekiq")
		slice := f.plantResidue(t, "sidekiq")
		f.ctl.fail["revert "+slice] = errors.New("exit status 1")
		status, body := f.postWithin(t, "/start", f.workerQuery("sidekiq", size4g))
		if status != 502 || !strings.Contains(body, slice) {
			t.Fatalf("an uncapped start whose revert failed answered %d %s, want 502", status, body)
		}
		f.ctl.mustNotHaveCall(t, "start "+unit)
	})
}

func TestUncappedStartWithNoResidueMakesNoRevert(t *testing.T) {
	f, _ := cappedWorkerBox(t, allowOneSource)
	if status, body := f.post(t, "/start", f.workerQuery("sidekiq", size4g)); status != 200 {
		t.Fatalf("uncapped start: %d %s", status, body)
	}
	f.ctl.mustNotHaveCall(t, "revert")
	f.ctl.mustNotHaveCall(t, "stop")
	f.srv.Egress.mu.Lock()
	_, locked := f.srv.Egress.busy[SliceName(f.host)]
	f.srv.Egress.mu.Unlock()
	if locked {
		t.Error("an uncapped start with no residue took the copy's lock")
	}
}

// The revert runs only under the hold of the worker's own unit.
func TestRevertNeedsTheUnitHold(t *testing.T) {
	f, _ := cappedWorkerBox(t, allowOneSource)
	slice := f.plantResidue(t, "sidekiq")
	unit := WorkerUnitName(f.host, "sidekiq")
	want := errRootfsUnitNotHeld(unit).Error()
	other, ok := f.srv.tryHoldRootfsUnit(WorkerUnitName(f.host, "mail-jobs"))
	if !ok {
		t.Fatal("fixture: mail-jobs' unit is held")
	}
	defer other.release()
	released, ok := f.srv.tryHoldRootfsUnit(unit)
	if !ok {
		t.Fatal("fixture: sidekiq's unit is held")
	}
	released.release()
	for name, hold := range map[string]*rootfsUnitHold{"another unit's hold": other, "no hold": nil, "a released hold": released} {
		if err := f.srv.revertWorkerSlice(context.Background(), hold, f.host, "sidekiq"); err == nil || err.Error() != want {
			t.Errorf("revertWorkerSlice with %s: %v, want %q", name, err, want)
		}
		unlock := f.srv.Egress.LockCopy(f.host)
		err := f.srv.revertWorkerSliceLocked(context.Background(), hold, f.host, "sidekiq")
		unlock()
		if err == nil || err.Error() != want {
			t.Errorf("revertWorkerSliceLocked with %s: %v, want %q", name, err, want)
		}
	}
	f.ctl.mustNotHaveCall(t, "revert")
	f.ctl.mustNotHaveCall(t, "stop")
	// And under the unit's own hold it runs.
	hold, ok := f.srv.tryHoldRootfsUnit(unit)
	if !ok {
		t.Fatal("fixture: sidekiq's unit is held")
	}
	defer hold.release()
	if err := f.srv.revertWorkerSlice(context.Background(), hold, f.host, "sidekiq"); err != nil {
		t.Fatal(err)
	}
	f.ctl.mustHaveCallsInOrder(t, "revert "+slice, "stop "+slice)
}

// Residue is the slice's runtime drop-in directory or its cgroup: either
// one, and neither is no residue. Looking makes no systemctl call.
func TestWorkerSliceResidue(t *testing.T) {
	f := processSizeBox(t)
	f.ctl.reset()
	if f.srv.workerSliceResidue(f.host, "mail-jobs") {
		t.Error("a worker that never had a slice shows residue")
	}
	dropins := filepath.Join(f.srv.ControlDir, canonicalWorkerSlice["mail-jobs"]+".d")
	if err := os.MkdirAll(dropins, 0o755); err != nil {
		t.Fatal(err)
	}
	if !f.srv.workerSliceResidue(f.host, "mail-jobs") {
		t.Error("a runtime drop-in directory is not residue")
	}
	if err := os.Remove(dropins); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(f.workerSliceDir("mail-jobs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !f.srv.workerSliceResidue(f.host, "mail-jobs") {
		t.Error("the slice's cgroup is not residue")
	}
	if f.srv.workerSliceResidue(f.host, "sidekiq") {
		t.Error("another worker's slice is this worker's residue")
	}
	if n := f.ctl.callCount(); n != 0 {
		t.Errorf("looking for residue made %d systemctl calls", n)
	}
}

// The sweeps know a worker unit by its instance ID, which for a long host
// is a hash and names no host. An instance ID is its own instance ID, so
// the revert keyed by it acts on the slice the capped start made.
func TestRevertOfACopyKnownByItsInstanceID(t *testing.T) {
	long := strings.Repeat("a", 60) + ".example.com"
	iid := provision.InstanceID(long)
	if iid == long || provision.InstanceID(iid) != iid {
		t.Fatalf("fixture: InstanceID(%q) = %q, and of that %q", long, iid, provision.InstanceID(iid))
	}
	f, _ := cappedWorkerBox(t, allowOneSource)
	slice := WorkerSliceName(long, "mail-jobs")
	if err := os.MkdirAll(filepath.Join(f.srv.ControlDir, slice+".d"), 0o755); err != nil {
		t.Fatal(err)
	}
	unit := WorkerUnitName(long, "mail-jobs")
	if esc, name, ok := ParseWorkerUnitName(unit); !ok || name != "mail-jobs" || esc != Escape(iid) {
		t.Fatalf("fixture: %s parses as %q %q %v", unit, esc, name, ok)
	}
	hold, ok := f.srv.tryHoldRootfsUnit(unit)
	if !ok {
		t.Fatal("fixture: the unit is held")
	}
	f.srv.revertStoppedWorkerSlice(context.Background(), hold, unit)
	hold.release()
	f.ctl.mustHaveCallsInOrder(t, "revert "+slice, "stop "+slice)
	if !f.srv.Egress.copyLockFree(long) {
		t.Error("the copy's lock is still held")
	}
	// A unit that is no worker's is left alone.
	f.ctl.reset()
	gen := RootfsGenUnitName(f.host, 2)
	hold, _ = f.srv.tryHoldRootfsUnit(gen)
	f.srv.revertStoppedWorkerSlice(context.Background(), hold, gen)
	hold.release()
	if n := f.ctl.callCount(); n != 0 {
		t.Errorf("a generation's stop made %d teardown calls", n)
	}
}

// ForgetSlice is for a worker slice that is going away; a copy's slice
// keeps what it owes.
func TestForgetSliceIgnoresACopysSlice(t *testing.T) {
	due := t.TempDir()
	copySlice := SliceName(egressHost)
	e := newEgressAsserter(newEgressCtl(), staticSource(EgressPolicy{}, nil))
	e.DueDir = due
	e.keepDueRevoke(copySlice)
	unlock := e.LockCopy(egressHost)
	e.ForgetSlice(copySlice)
	unlock()
	if e.dueOf(copySlice) != dueRevoke {
		t.Error("ForgetSlice dropped a copy's slice's due")
	}
	if _, ok := readDueFile(t, due, copySlice); !ok {
		t.Error("ForgetSlice removed a copy's slice's due file")
	}
}
