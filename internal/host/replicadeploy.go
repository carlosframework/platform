package host

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/rollout"
)

// replicaDeployClient reports one swap transition through the console's
// authenticated fleet transport (POST .../deploy). The console writes the
// record under its record lock; a box never writes the bucket for a swap.
type replicaDeployClient interface {
	Transition(context.Context, replicas.Identity, replicas.DeployChange) (replicas.Deploy, error)
}

// Transition is the fleet adapter of replicaDeployClient.
func (a *replicaCoordinatorAPI) Transition(ctx context.Context, id replicas.Identity, change replicas.DeployChange) (replicas.Deploy, error) {
	var reply replicas.Deploy
	err := a.post(ctx, id, "deploy", struct {
		Incarnation string `json:"incarnation"`
		replicas.DeployChange
	}{id.Incarnation, change}, &reply)
	return reply, err
}

// heldTerms is the part of the coordination client the worker reads: the
// term this process holds for a lifetime, without a request.
type heldTerms interface {
	HeldTerm(replicas.Identity) string
}

// termAcquirer is the coordination client's acquire, which the worker
// uses only to take back a term its released attempt still needs.
type termAcquirer interface {
	Acquire(context.Context, replicas.Identity) (replicas.Authority, error)
}

type replicaDeployWork struct {
	rec   provision.Record
	retry time.Time
	delay time.Duration
}

// replicaDeployWorker drives the swap after a passed release from the
// records the reconcile pass already observed (Note) on the agent's existing
// fast tick (Pass). It has no poller of its own. On the coordinator it
// orders the copies, grants one permit at a time and closes the deploy;
// on the permit's box it sends the ACK once the box's step has its answer
// (step). The step itself runs on the box's rollout scheduler.
type replicaDeployWorker struct {
	mu      sync.Mutex
	client  replicaDeployClient
	box     string
	terms   heldTerms
	pending map[string]replicaDeployWork
	busy    bool
	stopped bool
	wg      sync.WaitGroup
	ctx     context.Context
	cancel  context.CancelFunc
	now     func() time.Time
	// step is this box's answer to its permit on a record: ok once the
	// scheduler's permitted step (activator.ReplicaSwap) has one, switched
	// only after that step proved the switch (replicaStepOf). Nil, or no
	// answer yet: the permit stays open and nothing is sent.
	step func(provision.Record) (rollout.ReplicaAnswer, bool)
	// acquire takes the coordinator term back for a released attempt
	// whose remaining swaps need it (replicaRecovery).
	acquire termAcquirer
	// drive runs the record's release with no process swap
	// (rollout.Manager.DriveReplicaRelease), once per host at a time
	// (driving), off the pass.
	drive   func(context.Context, provision.Record) error
	driving map[string]bool
}

var armedReplicaDeploy atomic.Pointer[replicaDeployWorker]

func newReplicaDeployWorker(client replicaDeployClient, box string, svc *activator.Service) *replicaDeployWorker {
	ctx, cancel := context.WithCancel(context.Background())
	w := &replicaDeployWorker{client: client, box: box, ctx: ctx, cancel: cancel, now: time.Now}
	if svc != nil {
		w.terms, _ = svc.Coordinator.(heldTerms)
		w.acquire, _ = svc.Coordinator.(termAcquirer)
	}
	return w
}

// Note keeps the newest observed record of each assigned host that has a
// deploy. A record older than the one the worker already holds, for the
// same lifetime, is ignored, so a reply the worker applied is not undone.
func (w *replicaDeployWorker) Note(rec provision.Record) {
	w.mu.Lock()
	defer w.mu.Unlock()
	a, d := rec.ReplicaAssignment, rec.ReplicaDeploy
	if a == nil || d == nil || !a.Contains(w.box) {
		delete(w.pending, rec.Host)
		return
	}
	if w.pending == nil {
		w.pending = map[string]replicaDeployWork{}
	}
	old, ok := w.pending[rec.Host]
	if ok && old.rec.CreatedAt.Equal(rec.CreatedAt) && old.rec.ReplicaDeploy.ID == d.ID && old.rec.ReplicaDeploy.Revision > d.Revision {
		return
	}
	if !ok || old.rec.ReplicaDeploy.Revision != d.Revision || old.rec.ReplicaDeploy.ID != d.ID {
		old.retry, old.delay = time.Time{}, 0
	}
	old.rec = rec
	w.pending[rec.Host] = old
}

// holds reports whether the worker has host pending, state a record
// observation of host can clear (replicaWatched). A nil worker holds
// nothing.
func (w *replicaDeployWorker) holds(host string) bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.pending[host]
	return ok
}

// tick starts one background Pass unless one is running; the fast tick
// calls it and never waits on the console.
func (w *replicaDeployWorker) tick() {
	w.mu.Lock()
	if w.stopped || w.busy || len(w.pending) == 0 {
		w.mu.Unlock()
		return
	}
	w.busy = true
	w.wg.Add(1)
	w.mu.Unlock()
	go func() {
		defer w.wg.Done()
		defer func() { w.mu.Lock(); w.busy = false; w.mu.Unlock() }()
		w.Pass(w.ctx)
	}()
}

func (w *replicaDeployWorker) close() {
	w.mu.Lock()
	w.stopped = true
	w.mu.Unlock()
	w.cancel()
	w.wg.Wait()
}

// replicaDeployStep is the coordinator's next transition for rec, decided
// only from the durable record: a lost reply is reconciled by reading the
// record again, never by repeating a step the record already shows.
func replicaDeployStep(rec provision.Record, box, term string) (replicas.DeployChange, bool) {
	d, a, c := rec.ReplicaDeploy, rec.ReplicaAssignment, rec.Coordinator
	if d == nil || a == nil || c == nil || term == "" || c.Box != box || c.Term != term || d.Phase != "released" || d.Swap.Halted || d.Swap.ActiveBox != "" {
		return replicas.DeployChange{}, false
	}
	change := replicas.DeployChange{ID: d.ID, Term: term, Box: box, Revision: d.Revision, Target: d.Target}
	switch next := d.Swap.NextSwapBox(); {
	case len(d.Swap.Order) == 0:
		change.Op = "order"
	case next != "" && !a.Contains(next):
		// The box left the assignment after the order was made. The writer
		// would refuse its permit, so the deploy stops here, durably; an
		// explicit retry starts a new attempt over the current members.
		change.Op = "halt"
	case next != "":
		change.Op, change.Grant = "permit", next
	default:
		change.Op = "done"
	}
	return change, true
}

// replicaRecovery is the coordinator's tick duty for rec when no swap
// transition is due (#511 final wave, item 2), decided only from the
// durable record and the term this process holds, and only on the box the
// record names as its coordinator now (provision.ReplicaCoordinatorBox):
//
//   - "drive": a pending or releasing attempt, whose initiating operation
//     may be gone (lost term, interrupted, agent restart), or an explicit
//     retry not yet consumed. The release path retakes pending, closes
//     releasing as unknown, or consumes the retry, whether or not this
//     copy needs a process swap (a coordinator that already serves the
//     target still consumes a retry). A release in flight here is left
//     alone (ReplicaReleaseBusy).
//   - "acquire": a released attempt with swaps remaining whose coordinator
//     term this process does not hold (lost past its TTL, or never
//     taken by this agent): it takes the term back, so ordering, permits
//     and done go on.
//
// "" otherwise. It adds no polling: the worker runs it on the fast tick,
// from the records the reconcile pass observed, with the same backoff as
// a refused transition.
func replicaRecovery(rec provision.Record, box, term string, now time.Time) string {
	d, a := rec.ReplicaDeploy, rec.ReplicaAssignment
	if d == nil || a == nil || !a.Contains(box) || provision.ReplicaCoordinatorBox(&rec, now) != box {
		return ""
	}
	switch {
	case d.Phase == "pending" || d.Phase == "releasing":
		return "drive"
	case replicas.RetryRequested(d) && replicas.Retryable(d):
		return "drive"
	case d.Phase == "released" && !d.Swap.Halted && d.Swap.ActiveBox == "" && (rec.Coordinator == nil || term == "" || rec.Coordinator.Term != term):
		return "acquire"
	}
	return ""
}

// recover runs replicaRecovery's duty for rec: an acquire inline (one
// request, which the client's own retry window bounds), a drive in the
// background, at most one per host.
func (w *replicaDeployWorker) recover(ctx context.Context, rec provision.Record, id replicas.Identity, duty string) {
	switch duty {
	case "acquire":
		if w.acquire == nil {
			return
		}
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		// The new term reaches the record, and so replicaDeployStep,
		// through the next reconcile pass.
		_, _ = w.acquire.Acquire(rctx, id)
		cancel()
	case "drive":
		if w.drive == nil {
			return
		}
		w.mu.Lock()
		if w.stopped || w.driving[rec.Host] {
			w.mu.Unlock()
			return
		}
		if w.driving == nil {
			w.driving = map[string]bool{}
		}
		w.driving[rec.Host] = true
		w.wg.Add(1)
		w.mu.Unlock()
		go func() {
			defer w.wg.Done()
			defer func() { w.mu.Lock(); delete(w.driving, rec.Host); w.mu.Unlock() }()
			_ = w.drive(w.ctx, rec)
		}()
	}
}

// replicaAnswer is box's ACK of its permit on rec, once step has the
// answer of the box's permitted step: Switched only when that step proved
// the switch (the new generation healthy through its settle window, the
// workers handed over, every older generation's stop proven), not switched
// when the successor failed and the incumbent kept serving, which halts the
// deploy. No answer, no ACK: the permit stays open, so no next permit is
// granted. A halted permit is answered the same way, which resolves it.
//
// A switch whose new workers failed is acknowledged as switched with
// WorkersFailed: the permit resolves and the deploy halts, so a worker
// failure never leaves a permit open.
func replicaAnswer(rec provision.Record, box string, step func(provision.Record) (rollout.ReplicaAnswer, bool)) (replicas.DeployChange, bool) {
	d := rec.ReplicaDeploy
	if step == nil || d == nil || d.Swap.ActiveBox != box || d.Phase != "released" {
		return replicas.DeployChange{}, false
	}
	answer, ok := step(rec)
	if !ok {
		return replicas.DeployChange{}, false
	}
	return replicas.DeployChange{Op: "ack", ID: d.ID, Box: box, Revision: d.Revision, Target: d.Target, Permit: d.Swap.Permit, Switched: answer.Switched, WorkersFailed: answer.Switched && answer.WorkersFailed, WebFailed: answer.Switched && answer.WebFailed}, true
}

// Pass runs at most one transition per noted host.
func (w *replicaDeployWorker) Pass(ctx context.Context) {
	now := w.now()
	w.mu.Lock()
	work := make([]replicaDeployWork, 0, len(w.pending))
	for _, p := range w.pending {
		if !now.Before(p.retry) {
			work = append(work, p)
		}
	}
	w.mu.Unlock()
	for _, p := range work {
		rec := p.rec
		d := rec.ReplicaDeploy
		inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
		if err != nil || w.client == nil {
			continue
		}
		id := replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: inc}
		var (
			change replicas.DeployChange
			ok     bool
		)
		if d.Swap.ActiveBox == w.box {
			change, ok = replicaAnswer(rec, w.box, w.step)
		} else if w.terms != nil {
			term := w.terms.HeldTerm(id)
			change, ok = replicaDeployStep(rec, w.box, term)
			if duty := replicaRecovery(rec, w.box, term, now); !ok && duty != "" {
				w.recover(ctx, rec, id, duty)
				w.backoff(rec, now)
			}
		}
		if !ok {
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		next, err := w.client.Transition(rctx, id, change)
		cancel()
		w.mu.Lock()
		current, ok := w.pending[rec.Host]
		if ok && current.rec.CreatedAt.Equal(rec.CreatedAt) && current.rec.ReplicaDeploy.ID == d.ID && current.rec.ReplicaDeploy.Revision == d.Revision {
			if err == nil && next.ID == d.ID && next.Revision == d.Revision+1 {
				current.rec.ReplicaDeploy = &next
				current.retry, current.delay = time.Time{}, 0
			} else {
				// Wait for the next observed record rather than repeat blind.
				current.delay = min(max(current.delay*2, time.Second), time.Minute)
				current.retry = now.Add(current.delay)
			}
			w.pending[rec.Host] = current
		}
		w.mu.Unlock()
	}
}

// backoff waits before rec's host is looked at again, unless a newer
// record arrives first (Note resets it), as after a refused transition.
func (w *replicaDeployWorker) backoff(rec provision.Record, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	current, ok := w.pending[rec.Host]
	if !ok || !current.rec.CreatedAt.Equal(rec.CreatedAt) || current.rec.ReplicaDeploy.ID != rec.ReplicaDeploy.ID || current.rec.ReplicaDeploy.Revision != rec.ReplicaDeploy.Revision {
		return
	}
	current.delay = min(max(current.delay*2, time.Second), time.Minute)
	current.retry = now.Add(current.delay)
	w.pending[rec.Host] = current
}

// armedReplicaDrive is DriveReplicaRelease on the scheduler armed now,
// looked up per call, as armedReplicaStep is.
func armedReplicaDrive(ctx context.Context, rec provision.Record) error {
	if m := armedRollout(); m != nil {
		return m.DriveReplicaRelease(ctx, rec)
	}
	return nil
}

// replicaStepOf is the swap worker's step on a box whose rollout scheduler
// is m: the answer m's permitted step left for the record's permit
// (rollout.Manager.ReplicaOutcome). The step runs on the scheduler, so it
// keeps the slot, intent and failure book of any attempt.
func replicaStepOf(m *rollout.Manager) func(provision.Record) (rollout.ReplicaAnswer, bool) {
	return func(rec provision.Record) (rollout.ReplicaAnswer, bool) {
		if m == nil || rec.ReplicaDeploy == nil {
			return rollout.ReplicaAnswer{}, false
		}
		d := rec.ReplicaDeploy
		return m.ReplicaOutcome(rec.Host, d.ID, d.Swap.Permit)
	}
}

// armedReplicaStep is replicaStepOf over the scheduler armed now, looked
// up per call: the scheduler arms after the swap worker is built.
func armedReplicaStep(rec provision.Record) (rollout.ReplicaAnswer, bool) {
	return replicaStepOf(armedRollout())(rec)
}

// replicaObserved is the reconcile pass's one record observation fanned out
// (R7): to the placement worker, the swap worker and the rollout scheduler
// (which hands it to the activator as policy). None reads the store itself.
func replicaObserved(placement *replicaPlacementWorker, deploy *replicaDeployWorker, m *rollout.Manager) func(provision.Record) {
	return func(rec provision.Record) {
		if placement != nil {
			placement.observe(rec)
		}
		if deploy != nil {
			deploy.Note(rec)
		}
		if m != nil {
			m.NoteReplicaDeploy(rec)
		}
	}
}
