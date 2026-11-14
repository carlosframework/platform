package activator

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
)

// Fleet record labels R2 at shutdown (release manager ruling 8a3d302, the
// M1 cut). Shutdown never tears down an unproven fleet checkpoint: no
// abandonment, no store close, and nothing on its path that can wait on
// litestream or the bucket. It names every checkpoint still unresolved
// (C45, once per host) from memory and returns; the lease runs to its TTL,
// and a CloseProven still in flight is left alone.

// holdCloseProven holds the next CloseProven at the seam set installs
// (lease.SetCloseProvenDBSyncHookForTest or
// lease.SetCloseProvenReplicaSyncHookForTest): entered closes once a call
// is held there, and it goes on once release is called, at the latest as
// the test ends. Later calls pass.
func holdCloseProven(t *testing.T, set func(func()) func()) (entered chan struct{}, release func()) {
	t.Helper()
	entered, gate := make(chan struct{}), make(chan struct{})
	var once, closeOnce sync.Once
	release = func() { closeOnce.Do(func() { close(gate) }) }
	t.Cleanup(set(func() {
		held := false
		once.Do(func() { held = true })
		if held {
			close(entered)
			<-gate
		}
	}))
	t.Cleanup(release) // runs first: the held call goes on before the seam goes
	return entered, release
}

// awaitCh waits for ch to close or receive; the timeout is only a
// deadlock watchdog.
func awaitCh[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(30 * time.Second):
		t.Fatal(what)
	}
}

// exitAtEnd abandons rep when the test ends, as the agent's exit ends its
// renewal: Shutdown leaves it running. Registered before any hold, so it
// runs after the held call has gone on.
func exitAtEnd(t *testing.T, rep Rep) {
	t.Helper()
	ab, ok := rep.(interface{ Abandon(context.Context) })
	if !ok {
		t.Fatalf("the replica is %T", rep)
	}
	t.Cleanup(func() {
		done, cancel := context.WithCancel(context.Background())
		cancel()
		ab.Abandon(done)
	})
}

// assertLockKept checks lock.json is still in the bucket and was never
// DELETEd.
func (r *checkpointRig) assertLockKept(t *testing.T) {
	t.Helper()
	if r.fx.LockBody(r.prefix) == nil {
		t.Fatal("lock.json is gone: the lease was released over an unproven checkpoint")
	}
	lockKey := r.prefix + "/lock.json"
	for _, req := range r.fx.Requests() {
		if req == "DELETE "+lockKey {
			t.Fatal("lock.json was DELETEd over an unproven checkpoint")
		}
	}
}

// assertLeftToTTL checks Shutdown left the checkpoint's lease to its TTL
// without tearing anything down: lock.json kept and never DELETEd, and the
// replicator still renewing (Shutdown neither abandoned nor closed it).
func (r *checkpointRig) assertLeftToTTL(t *testing.T, rep Rep) {
	t.Helper()
	r.assertLockKept(t)
	if err := rep.Err(); err != nil {
		t.Fatalf("the replicator no longer renews after Shutdown (%v): Shutdown tore it down", err)
	}
}

// assertC45Once checks C45 names the host at shutdown, once, and that no
// other C45 was logged.
func (r *checkpointRig) assertC45Once(t *testing.T) {
	t.Helper()
	logged := r.log.String()
	if n := strings.Count(logged, "activator: ERROR: shutdown: "+r.rt.Host+": "+c45Text); n != 1 {
		t.Fatalf("C45 naming %s at shutdown logged %d times, want once:\n%s", r.rt.Host, n, logged)
	}
	if n := strings.Count(logged, c45Text); n != 1 {
		t.Fatalf("C45 logged %d times in all, want once:\n%s", n, logged)
	}
}

// A stop's checkpoint is in flight (held before its replica sync) when
// Shutdown's budget ends: Shutdown names it and returns while the call is
// still held, the lease left as it is. Let go, the call carries on by
// itself.
func TestShutdownNamesAStopWhoseCheckpointIsInFlight(t *testing.T) {
	r := newCheckpointRig(t, registry.PlacementTarget("pi"))
	e := r.wake(t)
	rep := e.rep
	exitAtEnd(t, rep)
	appendRow(t, r.rt.DBPath)
	entered, release := holdCloseProven(t, lease.SetCloseProvenReplicaSyncHookForTest)
	stopped := r.stop(e)
	awaitCh(t, entered, "the stop's checkpoint never reached its replica sync")
	r.shutdownSpent(t)
	r.assertLeftToTTL(t, rep)
	r.assertC45Once(t)
	release()
	awaitCh(t, stopped, "the stop never finished once its checkpoint went on")
	r.assertC45Once(t)
}

// M1 review Astra N1: litestream's DB.Sync waits for the database's exec
// lock, which the background monitor can hold while it waits on a bucket
// LIST. A checkpoint held there (the seam stands in for that wait) must
// not keep Shutdown: nothing on its path waits for the sync. Shutdown
// returns before the hold is let go, and names the host.
func TestShutdownReturnsWhileACheckpointsDatabaseSyncIsHeld(t *testing.T) {
	r := newCheckpointRig(t, registry.PlacementTarget("pi"))
	e := r.wake(t)
	rep := e.rep
	exitAtEnd(t, rep)
	appendRow(t, r.rt.DBPath)
	entered, release := holdCloseProven(t, lease.SetCloseProvenDBSyncHookForTest)
	stopped := r.stop(e)
	awaitCh(t, entered, "the stop's checkpoint never reached its database sync")
	r.shutdownSpent(t)
	r.assertLeftToTTL(t, rep)
	r.assertC45Once(t)
	release()
	awaitCh(t, stopped, "the stop never finished once its database sync went on")
	r.assertC45Once(t)
}

// A stop kept pending over an unproven checkpoint is retried, and the
// retry is held, when Shutdown's budget ends: Shutdown names it once and
// returns. The retry, let go, answers unproven again and is left (the
// lease to its TTL), with no second C45 and no C44.
func TestShutdownNamesAStopKeptPendingOverItsCheckpoint(t *testing.T) {
	r := newCheckpointRig(t, registry.PlacementTarget("pi"))
	e := r.wake(t)
	rep := e.rep
	exitAtEnd(t, rep)
	t.Cleanup(r.fx.FailReplicaPuts(r.prefix))
	appendRow(t, r.rt.DBPath)
	r.stop(e)
	awaitCh(t, r.kept, "the stop was never kept pending")
	entered, release := holdCloseProven(t, lease.SetCloseProvenReplicaSyncHookForTest)
	r.a.sweepOnce() // the retry
	awaitCh(t, entered, "the sweep never retried the checkpoint")
	r.shutdownSpent(t)
	r.assertLeftToTTL(t, rep)
	r.assertC45Once(t)
	release()
	awaitCh(t, r.kept, "the retry was not left over its unproven checkpoint")
	r.assertLeftToTTL(t, rep)
	r.assertC45Once(t)
	if n := strings.Count(r.log.String(), c44Line); n != 1 {
		t.Fatalf("C44 logged %d times, want once (before Shutdown):\n%s", n, r.log.String())
	}
}

// A failed fleet wake's first close (cleanupFailedWake) is in flight,
// held, when Shutdown's budget ends (M1 review Astra item 4): it is
// registered before it starts, so Shutdown names it and returns while it
// is held.
func TestShutdownNamesAFailedWakeWhoseFirstCloseIsInFlight(t *testing.T) {
	r := newCheckpointRig(t, registry.PlacementTarget("pi"))
	var rep signalRep
	r.a.retainDB = func(ctx context.Context, rt registry.Route, l Lease) (Rep, error) {
		got, err := retainDatabase(ctx, rt, l)
		if err != nil {
			return got, err
		}
		rep = signalRep{Replicator: got.(*lease.Replicator), closed: make(chan error, 8)}
		appendRow(t, rt.DBPath) // the boot's write
		return rep, errors.New("the wake failed after its replica started")
	}
	entered, release := holdCloseProven(t, lease.SetCloseProvenReplicaSyncHookForTest)
	woke := make(chan error, 1)
	go func() {
		_, err := r.a.beginRequest(context.Background(), r.rt)
		woke <- err
	}()
	awaitCh(t, entered, "the failed wake's close never reached its replica sync")
	r.shutdownSpent(t)
	r.assertLeftToTTL(t, rep)
	r.assertC45Once(t)
	release()
	if err := closedWith(t, rep.closed, "failed wake"); err != nil {
		t.Fatalf("the failed wake's close, let go over a healthy bucket = %v, want proven", err)
	}
	awaitCh(t, woke, "the failed wake never returned")
	r.assertC45Once(t)
}

// A failed wake kept over its unproven checkpoint (reapUnprovenWake) is
// retried, and the retry is held, when Shutdown's budget ends: Shutdown
// names it once and returns. The retry, let go, answers unproven and is
// left, the wake still retained.
func TestShutdownNamesAReapedWakeKeptUnproven(t *testing.T) {
	r := newCheckpointRig(t, registry.PlacementTarget("pi"))
	rep, _ := r.retainedCheckpoint(t)
	exitAtEnd(t, rep.Replicator)
	r.a.sweepOnce()
	if err := closedWith(t, rep.closed, "reaper"); !errors.Is(err, lease.ErrCheckpointUnproven) {
		t.Fatalf("the reaper's close = %v, want an unproven checkpoint (CloseProven)", err)
	}
	r.assertCheckpointKept(t, rep)
	entered, release := holdCloseProven(t, lease.SetCloseProvenReplicaSyncHookForTest)
	r.a.sweepOnce() // the retry
	awaitCh(t, entered, "the reaper never retried the checkpoint")
	r.shutdownSpent(t)
	r.assertLeftToTTL(t, rep)
	r.assertC45Once(t)
	release()
	if err := closedWith(t, rep.closed, "reaper retry"); !errors.Is(err, lease.ErrCheckpointUnproven) {
		t.Fatalf("the reaper's retry = %v, want an unproven checkpoint", err)
	}
	awaitCh(t, r.kept, "the retry was not left over its unproven checkpoint")
	r.assertLeftToTTL(t, rep)
	r.assertC45Once(t)
	r.a.mu.Lock()
	u := r.a.unprovenWakes[r.rt.Host]
	r.a.mu.Unlock()
	if u == nil {
		t.Fatal("the failed wake is no longer retained")
	}
}

// Shutdown begins a fleet stop whose checkpoint answers unproven: the stop
// is left, not torn down, and Shutdown returns within its budget without
// waiting on it, the host named (C45) and the lease left to its TTL.
func TestShutdownLeavesAnUnprovenStopToItsTTL(t *testing.T) {
	r := newCheckpointRig(t, registry.PlacementTarget("pi"))
	e := r.wake(t)
	rep := e.rep
	exitAtEnd(t, rep)
	t.Cleanup(r.fx.FailReplicaPuts(r.prefix))
	appendRow(t, r.rt.DBPath)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r.a.Shutdown(ctx)
	if ctx.Err() != nil {
		t.Fatalf("Shutdown ran out of time waiting on an unproven checkpoint:\n%s", r.log.String())
	}
	r.a.mu.Lock()
	p := e.proc
	r.a.mu.Unlock()
	if !p.Exited() {
		t.Fatal("the process is still running")
	}
	r.assertLeftToTTL(t, rep)
	r.assertC45Once(t)
	if strings.Contains(r.log.String(), c44Line) {
		t.Fatalf("Shutdown claimed to keep the lease until the checkpoint succeeds:\n%s", r.log.String())
	}
}

// Shutdown with a failed wake kept over its unproven checkpoint: the
// reaper's retry answers unproven and the wake is left, so Shutdown returns
// within its budget, the host named and the lease left to its TTL.
func TestShutdownLeavesAFailedWakesUnprovenCheckpoint(t *testing.T) {
	r := newCheckpointRig(t, registry.PlacementTarget("pi"))
	rep, _ := r.retainedCheckpoint(t)
	exitAtEnd(t, rep.Replicator)
	r.a.sweepOnce()
	if err := closedWith(t, rep.closed, "reaper"); !errors.Is(err, lease.ErrCheckpointUnproven) {
		t.Fatalf("the reaper's close = %v, want an unproven checkpoint (CloseProven)", err)
	}
	r.assertCheckpointKept(t, rep)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r.a.Shutdown(ctx)
	if ctx.Err() != nil {
		t.Fatalf("Shutdown ran out of time waiting on an unproven checkpoint:\n%s", r.log.String())
	}
	r.assertLeftToTTL(t, rep)
	r.assertC45Once(t)
}

// A stop's CloseProven has answered unproven and its handling is held when
// Shutdown's budget ends: Shutdown names it from memory and returns. The
// handling, let go, leaves the stop without a second C45, and without C44.
func TestShutdownNamesACheckpointBeforeItsOutcomeIsHandled(t *testing.T) {
	r := newCheckpointRig(t, registry.PlacementTarget("pi"))
	e := r.wake(t)
	rep := e.rep
	exitAtEnd(t, rep)
	t.Cleanup(r.fx.FailReplicaPuts(r.prefix))
	appendRow(t, r.rt.DBPath)
	returned, release := r.holdCheckpointReturn(t)
	r.stop(e)
	select {
	case err := <-returned:
		if !errors.Is(err, lease.ErrCheckpointUnproven) {
			t.Fatalf("CloseProven = %v, want ErrCheckpointUnproven", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("the stop's checkpoint never returned:\n%s", r.log.String())
	}
	r.shutdownSpent(t)
	r.assertLeftToTTL(t, rep)
	r.assertC45Once(t)
	release()
	awaitCh(t, r.kept, "the stop was not left once its handling went on")
	r.assertC45Once(t)
	if strings.Contains(r.log.String(), c44Line) {
		t.Fatalf("C44 promised to keep a lease Shutdown left to its TTL:\n%s", r.log.String())
	}
}

// CloseProven over a lost lease abandons the replicator itself (its
// unchanged outcome), and its handling, which names it, is held when
// Shutdown's budget ends: C45 is logged once in all, whichever names it,
// and the lock is never released.
func TestShutdownNamesALostLeaseAbandonmentOnce(t *testing.T) {
	r := newCheckpointRig(t, registry.PlacementTarget("pi"))
	e := r.wake(t)
	t.Cleanup(r.fx.FailReplicaPuts(r.prefix))
	appendRow(t, r.rt.DBPath)
	rep, ok := e.rep.(*lease.Replicator)
	if !ok {
		t.Fatalf("the entry's replica is %T", e.rep)
	}
	lockKey := r.prefix + "/lock.json"
	r.fx.FailNextMatching("PUT", 403, func(k string, _ []byte) bool { return k == lockKey })
	lease.LoseLeaseForTest(rep, errors.New("renewal: AccessDenied"))
	returned, release := r.holdCheckpointReturn(t)
	stopped := r.stop(e)
	select {
	case err := <-returned:
		if !errors.Is(err, lease.ErrCheckpointAbandoned) {
			t.Fatalf("CloseProven = %v, want ErrCheckpointAbandoned", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("the stop's checkpoint never returned:\n%s", r.log.String())
	}
	r.shutdownSpent(t)
	r.assertLockKept(t)
	r.assertC45Once(t)
	release()
	awaitCh(t, stopped, "the stop never finished once its handling went on")
	r.assertLockKept(t)
	r.assertC45Once(t)
}
