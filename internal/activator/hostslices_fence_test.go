package activator

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/registry"
)

// Review B P1-2. hostSlicesEvents lists a copy's slices once. That is
// sound only because nothing can add a slice between the listing and the
// grant: every root start comes from this agent, and the agent's entry
// for the host is gone, or its stop proven, before any grant reads the
// tree. These tests hold that fence: a worker start that passed its gate
// and is parked inside root, before root has made its slice, keeps every
// grant from being read, let alone given.

// parkAdmittedWorkerStart wakes r's host and holds the tick's start of
// its worker inside root: the start passed its gate (it is admitted) and
// root has not answered, so no slice of it exists yet. done closes when
// the start has ended; release lets root answer.
func parkAdmittedWorkerStart(t *testing.T, r *workerRig, worker string) (e *actEntry, done chan struct{}, release func()) {
	t.Helper()
	e = r.wakeOnly(t)
	done, release = parkWorkerStartOf(t, r, e, worker)
	return e, done, release
}

// parkWorkerStartOf is parkAdmittedWorkerStart on an entry already awake.
func parkWorkerStartOf(t *testing.T, r *workerRig, e *actEntry, worker string) (done chan struct{}, release func()) {
	t.Helper()
	block, entered := make(chan struct{}), make(chan string, 1)
	r.b.wmu.Lock()
	r.b.block, r.b.entered = block, entered
	r.b.wmu.Unlock()
	r.a.rootfsTick()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the worker's start never reached root")
	}
	r.a.mu.Lock()
	wk := e.rootfsWorkers[worker]
	if wk == nil || !wk.starting {
		r.a.mu.Unlock()
		t.Fatalf("worker %s is not starting", worker)
	}
	done = wk.startDone
	r.a.mu.Unlock()
	released := false
	release = func() {
		if released {
			return
		}
		released = true
		r.b.wmu.Lock()
		close(block)
		r.b.block = nil
		r.b.wmu.Unlock()
	}
	return done, release
}

// stillOwned fails unless the host's entry is e, with nothing released.
func stillOwned(t *testing.T, r *workerRig, e *actEntry, when string) {
	t.Helper()
	if r.a.Quiesced(r.host) {
		t.Fatalf("%s: the host reads quiesced with a worker start admitted", when)
	}
	r.a.mu.Lock()
	same := r.a.entries[r.host] == e
	r.a.mu.Unlock()
	if !same {
		t.Fatalf("%s: the host's entry was replaced with a worker start admitted", when)
	}
	if ev := r.b.events(); index(ev, "close", 0) >= 0 {
		t.Fatalf("%s: the lease was released with a worker start admitted: %v", when, ev)
	}
}

// stopReturned waits for e's stop to return: the entry is forgotten, and
// the stop's tail (it writes the generations file after that) has run, so
// nothing of it writes the test's directories once the test ends.
func stopReturned(t *testing.T, r *workerRig, e *actEntry) {
	t.Helper()
	select {
	case <-e.stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the stop did not return")
	}
	if !r.a.Quiesced(r.host) {
		t.Fatal("the stop returned and the host is not quiesced")
	}
}

// releasedAfterTheStart fails unless the lease went only after root
// answered the parked start and the worker it started was proven gone.
func releasedAfterTheStart(t *testing.T, r *workerRig, e *actEntry, worker string) {
	t.Helper()
	stopReturned(t, r, e)
	ev := r.b.events()
	returned, gone, closed := index(ev, "returned "+worker, 0), index(ev, "proven "+worker, 0), index(ev, "close", 0)
	if returned < 0 || gone < returned || closed < gone {
		t.Fatalf("order %v: want the start's return, then the worker proven gone, then the release", ev)
	}
}

// The tail every release goes through (finishStop) refuses while a worker
// start is admitted, and so does the retain-until-proven rule
// (releasable): the entry stays, so the host is not quiesced, and nothing
// that waits on Quiesced or on the entry's absence can read the tree.
func TestNoReleaseWhileAWorkerStartIsAdmitted(t *testing.T) {
	for _, worker := range []string{"sidekiq", "mail-jobs"} {
		t.Run(worker, func(t *testing.T) {
			r := newWorkerRig(t, workerHost(), worker)
			e, done, release := parkAdmittedWorkerStart(t, r, worker)
			defer release()

			if r.a.releasable(e) {
				t.Fatal("the entry reads releasable with a worker start admitted")
			}
			stillOwned(t, r, e, "after releasable")
			// Whatever reaches the tail, by whatever path.
			r.a.finishStop(e, &stopObservation{})
			stillOwned(t, r, e, "after finishStop")
			r.a.mu.Lock()
			pending := e.pendingStop
			e.pendingStop, e.stopOutcome = false, nil // the test's own call, undone
			r.a.mu.Unlock()
			if !pending {
				t.Fatal("finishStop did not keep the stop pending")
			}

			// A real stop joins the start, proves what it started, and
			// only then releases.
			if !r.a.Bounce(r.host) {
				t.Fatal("the bounce found no awake entry")
			}
			stillOwned(t, r, e, "after the stop began")
			release()
			<-done
			releasedAfterTheStart(t, r, e, worker)
		})
	}
}

// haFenceBackend is the worker rig's backend as an HA releaser: it
// counts the host-empty reads and logs each into the order log.
type haFenceBackend struct {
	*fakeWorkerBackend
	reads atomic.Int32
}

func (b *haFenceBackend) hostSliceEmpty(registry.Route) (bool, error) {
	b.reads.Add(1)
	b.record("host-slices-read")
	return true, nil
}
func (b *haFenceBackend) haReleaseBase(registry.Route) hafresh.Marker { return hafresh.Marker{V: 1} }
func (b *haFenceBackend) writeHARecord(registry.Route, hafresh.Marker, hostfiles.Baseline) error {
	return nil
}

// haFenceRep is the rig's replica as an HA one: its release is a marker.
type haFenceRep struct {
	Rep
	b *haFenceBackend
}

func (r haFenceRep) HA() bool                               { return true }
func (r haFenceRep) Finish(context.Context) (uint64, error) { return 1, nil }
func (r haFenceRep) ReleaseMarker(context.Context, hafresh.Marker) error {
	r.b.record("marker")
	return nil
}

// HA release: releaseHAClean reads the host's slices (hostSliceEmpty) and
// then writes the marker. With a worker start admitted it is not reached:
// no read, no marker. Once root has answered and the worker is proven
// gone, the read happens, after both, and the marker after the read.
func TestHAReleaseWaitsForAnAdmittedWorkerStart(t *testing.T) {
	const worker = "mail-jobs"
	r := newWorkerRig(t, workerHost(), worker)
	hb := &haFenceBackend{fakeWorkerBackend: r.b}
	r.a.backend = hb
	// The entry's replica becomes an HA one once it is awake: the wake's
	// own HA steps (the files publisher) are not what is under test.
	e := r.wakeOnly(t)
	r.a.mu.Lock()
	e.rep = haFenceRep{Rep: e.rep, b: hb}
	r.a.mu.Unlock()
	done, release := parkWorkerStartOf(t, r, e, worker)
	defer release()
	if _, ha := haEntryRep(e); !ha {
		t.Fatal("the rig's entry is not an HA one")
	}
	r.a.finishStop(e, &stopObservation{})
	r.a.mu.Lock()
	e.pendingStop, e.stopOutcome = false, nil
	r.a.mu.Unlock()
	if n := hb.reads.Load(); n != 0 {
		t.Fatalf("the host's slices were read %d times with a worker start admitted", n)
	}
	if !r.a.Bounce(r.host) {
		t.Fatal("the bounce found no awake entry")
	}
	if n := hb.reads.Load(); n != 0 || index(r.b.events(), "marker", 0) >= 0 {
		t.Fatalf("after the stop began: %d reads, events %v", n, r.b.events())
	}
	release()
	<-done
	stopReturned(t, r, e)
	ev := r.b.events()
	returned, gone := index(ev, "returned "+worker, 0), index(ev, "proven "+worker, 0)
	read, marker := index(ev, "host-slices-read", 0), index(ev, "marker", 0)
	if returned < 0 || gone < returned || read < gone || marker < read {
		t.Fatalf("order %v: want the start's return, the worker proven gone, the slices read, then the marker", ev)
	}
}

// Replica retirement: the placement worker removes the route, waits for
// Service.Quiesced and only then calls ReplicaRetirementEmpty
// (host/replicaplacement.go). With a worker start admitted the retired
// entry is not quiesced, so the proof is not asked.
func TestReplicaRetirementWaitsForAnAdmittedWorkerStart(t *testing.T) {
	const worker = "sidekiq"
	r := newWorkerRig(t, workerHost(), worker)
	e, done, release := parkAdmittedWorkerStart(t, r, worker)
	defer release()
	asked := 0
	b := &ExecBackend{HostSlices: func(string) ([]string, error) { asked++; return nil, errors.New("asked") }}
	// The placement worker's gate, as it is written there.
	retire := func() bool {
		return r.a.Quiesced(r.host) && b.ReplicaRetirementEmpty(registry.Route{Host: r.host, Kind: "instance"}) == nil
	}
	// The route is gone: the entry is retired, as RetireExcept retires it.
	r.a.RetireExcept(map[string]bool{})
	if retire() || asked != 0 {
		t.Fatalf("retired with a worker start admitted (the proof was asked %d times)", asked)
	}
	stillOwned(t, r, e, "after the route was retired")
	release()
	<-done
	releasedAfterTheStart(t, r, e, worker)
}

// Pool withdrawal: its proof fences and stops, and reads the tree
// (poolWithdrawalEmpty) only once the host has no entry. With a worker
// start admitted it answers pending "stop" and reads nothing.
func TestPoolWithdrawalWaitsForAnAdmittedWorkerStart(t *testing.T) {
	const worker = "mail-jobs"
	r := newWorkerRig(t, workerHost(), worker)
	e, done, release := parkAdmittedWorkerStart(t, r, worker)
	defer release()
	asked := 0
	b := &ExecBackend{HostSlices: func(string) ([]string, error) { asked++; return nil, errors.New("asked") }}
	job := &poolWithdrawal{route: r.rt, owner: "pool-withdrawal/" + r.host}
	err := r.a.poolWithdrawalProof(context.Background(), b, job)
	if err == nil || !strings.Contains(err.Error(), "stop") || asked != 0 {
		t.Fatalf("poolWithdrawalProof with a worker start admitted = %v (the tree was listed %d times); want pending stop and no listing", err, asked)
	}
	stillOwned(t, r, e, "after the withdrawal's fence")
	release()
	<-done
	releasedAfterTheStart(t, r, e, worker)
	// The fence it installed stays: no worker start is admitted after it.
	r.a.mu.Lock()
	fenced := r.a.fences[r.host] != 0
	r.a.mu.Unlock()
	if !fenced {
		t.Fatal("the withdrawal's fence is not installed")
	}
}

// Offline move: the source step fences with FenceAndStopAs and reports
// Quiesced beside its process count; the flip and the park need both
// (host/movesoffline.go). With a worker start admitted the fence installs
// but the stop is unproven and the host is not quiesced, so a count of
// zero from the tree grants nothing.
func TestOfflineMoveFenceWaitsForAnAdmittedWorkerStart(t *testing.T) {
	const worker = "sidekiq"
	r := newWorkerRig(t, workerHost(), worker)
	e, done, release := parkAdmittedWorkerStart(t, r, worker)
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	_, err := r.a.FenceAndStopAs(ctx, r.host, 1, "offline-move/op")
	cancel()
	if !errors.Is(err, ErrStopUnproven) {
		t.Fatalf("FenceAndStopAs with a worker start admitted = %v, want ErrStopUnproven", err)
	}
	stillOwned(t, r, e, "after the move's fence")
	release()
	<-done
	releasedAfterTheStart(t, r, e, worker)
}

// After any of these fences, no new worker start is admitted: the gate
// asked under a.mu right before root is (workerGateLocked) refuses an
// entry that is not awake.
func TestNoWorkerStartIsAdmittedOnceTheStopBegan(t *testing.T) {
	const worker = "sidekiq"
	r := newWorkerRig(t, workerHost(), worker)
	e, done, release := parkAdmittedWorkerStart(t, r, worker)
	defer release()
	r.a.mu.Lock()
	wk := e.rootfsWorkers[worker]
	if err := r.a.workerGateLocked(e, wk); err != nil {
		r.a.mu.Unlock()
		t.Fatalf("the gate refuses an awake entry: %v", err)
	}
	r.a.beginStopLocked(e, StopRetired)
	err := r.a.workerGateLocked(e, wk)
	r.a.mu.Unlock()
	if err == nil {
		t.Fatal("the gate admits a worker start on a stopping entry")
	}
	release()
	<-done
	releasedAfterTheStart(t, r, e, worker)
}
