package activator

import (
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
)

func newOpenSaveRig(t *testing.T) *checkpointRig {
	t.Helper()
	dir := t.TempDir()
	r := newCheckpointRig(t, registry.PlacementTarget("pi"))
	t.Cleanup(lease.SetOpenSaveDirForTest(dir))
	return r
}

func (r *checkpointRig) wantOpenSave(t *testing.T, when string, want bool) {
	t.Helper()
	open, on, err := lease.OpenSaves()
	if err != nil || !on || (len(open) == 1) != want || want && open[0].DBPath != r.rt.DBPath {
		t.Fatalf("%s: open saves %+v (on %v, %v), want one: %v", when, open, on, err, want)
	}
}

func (r *checkpointRig) wantRunning(t *testing.T, when string, want int) {
	t.Helper()
	if n := r.a.InstancesRunning(); n != want {
		t.Fatalf("%s: %d running, want %d", when, n, want)
	}
}

// A stopped instance whose last upload has not landed still has an open save,
// though its process is gone: a machine ended now would lose the write (#457).
func TestOpenSaveOfAnUnprovenCheckpoint(t *testing.T) {
	r := newOpenSaveRig(t)
	r.wantOpenSave(t, "before the wake", false)
	e := r.wake(t)
	r.wantOpenSave(t, "awake", true)
	r.wantRunning(t, "awake", 1)
	heal := r.fx.FailReplicaPuts(r.prefix)
	appendRow(t, r.rt.DBPath)
	stopped := r.stop(e)
	awaitCh(t, r.kept, "the stop was not kept pending")
	if !e.proc.Exited() {
		t.Fatal("the process is still running")
	}
	r.wantOpenSave(t, "stopped, unsaved", true)
	r.wantRunning(t, "stopped, unsaved", 0)
	heal()
	r.a.sweepOnce()
	awaitCh(t, stopped, "the stop did not finish once the bucket healed")
	r.wantOpenSave(t, "saved", false)
}

// A checkpoint given up over a lost lease ends the stop and forgets the
// instance. Its open save stays.
func TestOpenSaveOfAnAbandonedCheckpoint(t *testing.T) {
	r := newOpenSaveRig(t)
	e := r.wake(t)
	t.Cleanup(r.fx.FailReplicaPuts(r.prefix))
	appendRow(t, r.rt.DBPath)
	lease.LoseLeaseForTest(e.rep.(*lease.Replicator), errors.New("renewal: AccessDenied"))
	select {
	case <-r.stop(e):
	case <-time.After(30 * time.Second):
		t.Fatal("the stop never finished")
	}
	r.a.mu.Lock()
	left := len(r.a.entries)
	r.a.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d entries left: the checkpoint was not abandoned", left)
	}
	r.wantOpenSave(t, "abandoned", true)
}

// A wake that failed after its replica started has a save to finish too.
func TestOpenSaveOfAFailedWake(t *testing.T) {
	r := newOpenSaveRig(t)
	rep, heal := r.retainedCheckpoint(t)
	r.a.sweepOnce()
	if err := closedWith(t, rep.closed, "reaper"); !errors.Is(err, lease.ErrCheckpointUnproven) {
		t.Fatalf("the reaper's close = %v, want an unproven checkpoint", err)
	}
	r.assertCheckpointKept(t, rep) // the reaper is done with it: the next sweep tries again
	r.wantOpenSave(t, "kept failed wake", true)
	r.wantRunning(t, "kept failed wake", 0)
	r.assertHealedRelease(t, rep, heal)
	r.wantOpenSave(t, "released", false)
}
