package activator

import (
	"os"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/lease"
)

// An edge reload leaves a worker whose row is gone running, and it is still
// counted (#457).
func TestInstancesRunningCountsAWorkerWithNoRow(t *testing.T) {
	a, _, _, _ := testActivator(t, 15*time.Minute)
	if n := a.InstancesRunning(); n != 0 {
		t.Fatalf("%d running before anything started", n)
	}
	rt := testWorkerRoute("bot.x.internal")
	rt.Hibernate = false
	if err := a.WakeWorker(rt); err != nil {
		t.Fatal(err)
	}
	a.RetireExcept(map[string]bool{})
	if n := a.InstancesRunning(); n != 1 {
		t.Fatalf("%d running, want the worker", n)
	}
}

// A copy set aside for another assignment keeps its mark: the database that
// takes its place is not the one whose changes were never saved.
func TestSetAsideCopyKeepsItsOpenSave(t *testing.T) {
	t.Cleanup(lease.SetOpenSaveDirForTest(t.TempDir()))
	b := testExecBackend(t)
	rt := fleetRoute(b, assignB, true)
	localCopy(t, rt.DBPath, assignA)
	if err := lease.CopyOpenSave(rt.DBPath, rt.DBPath+".x"); err != nil {
		t.Fatal(err)
	}
	if open, _, err := lease.OpenSaves(); err != nil || len(open) != 0 {
		t.Fatalf("a copy with no mark was given one: %+v, %v", open, err)
	}
	// The mark a wake under the first assignment left. The copy's WAL and
	// index are not real ones, so it is started without them.
	for _, s := range []string{"-wal", "-shm"} {
		if err := os.Remove(rt.DBPath + s); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := lease.ProtectStart(rt.DBPath); err != nil {
		t.Fatal(err)
	}
	was, _, err := lease.OpenSaves()
	if err != nil || len(was) != 1 {
		t.Fatalf("open saves %+v, %v", was, err)
	}
	if err := b.reconcileAssignment(rt, rt.DBPath); err != nil {
		t.Fatal(err)
	}
	open, _, err := lease.OpenSaves()
	if err != nil {
		t.Fatal(err)
	}
	here := 0
	for _, o := range open {
		if _, err := os.Stat(o.DBPath); err == nil {
			here++
			if o.DBPath == rt.DBPath || !o.Since.Equal(was[0].Since) {
				t.Fatalf("the set-aside copy's mark: %+v, was %+v", o, was[0])
			}
		}
	}
	if here != 1 {
		t.Fatalf("%d of the marks %+v name a file that is there, want the set-aside copy's", here, open)
	}
}
