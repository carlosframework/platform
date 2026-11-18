package host

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

type replicaPlacementWork struct {
	rec   provision.Record
	retry time.Time
	delay time.Duration
	done  bool
}

type replicaPlacementWorker struct {
	mu           sync.Mutex
	pending      map[string]replicaPlacementWork
	busy         bool
	stopped      bool
	wg           sync.WaitGroup
	ctx          context.Context
	cancel       context.CancelFunc
	box, dataDir string
	reg          *registry.Registry
	coordinator  *activator.CoordinationClient
	publisher    *statelessBindingPublisher
	quiet        func(string) bool
	empty        func(registry.Route) error
	retired      func(context.Context, replicas.Identity, uint64) error
}

var armedReplicaPlacement atomic.Pointer[replicaPlacementWorker]

func (w *replicaPlacementWorker) observe(rec provision.Record) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if a := rec.ReplicaAssignment; a == nil || (!a.Contains(w.box) && !slices.Contains(a.Retiring, w.box)) {
		delete(w.pending, rec.Host)
		return
	}
	if w.pending == nil {
		w.pending = map[string]replicaPlacementWork{}
	}
	old := w.pending[rec.Host]
	if old.rec.ReplicaAssignment == nil || old.rec.CreatedAt != rec.CreatedAt || old.rec.ReplicaAssignment.Revision != rec.ReplicaAssignment.Revision {
		old.retry = time.Time{}
		old.delay = 0
		old.done = false
	}
	old.rec = rec
	w.pending[rec.Host] = old
}

func (w *replicaPlacementWorker) tick() {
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
		w.run(w.ctx, time.Now())
	}()
}

func (w *replicaPlacementWorker) close() {
	w.mu.Lock()
	w.stopped = true
	w.mu.Unlock()
	w.cancel()
	w.wg.Wait()
}

func (w *replicaPlacementWorker) run(ctx context.Context, now time.Time) {
	w.mu.Lock()
	work := make([]replicaPlacementWork, 0, len(w.pending))
	for _, p := range w.pending {
		if !p.done && !now.Before(p.retry) {
			work = append(work, p)
		}
	}
	w.mu.Unlock()
	for _, p := range work {
		rec := p.rec
		a := rec.ReplicaAssignment
		if a == nil {
			continue
		}
		inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
		if err != nil {
			continue
		}
		id := replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: inc}
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		done := false
		// Serialize local removal/proof against reconcile minting a new lifetime.
		reconcileMu.Lock()
		rt, err := w.reg.Get(rec.Host)
		proven := false
		if err == nil && slices.Contains(a.Retiring, w.box) && rt == nil && w.quiet != nil && w.quiet(rec.Host) && w.empty != nil {
			proof := provision.RouteFor(rec, w.dataDir, "", false, nil)
			proven = w.empty(proof) == nil
		}
		reconcileMu.Unlock()
		if proven && w.retired != nil {
			err = w.retired(rctx, id, a.Revision)
			done = err == nil || errors.Is(err, replicas.ErrFenced)
		} else if err == nil && a.Contains(w.box) && rt != nil && rt.ReplicaIncarnation == inc && rt.ReplicaRevision == a.Revision && provision.ReplicaCoordinatorBox(&rec, now) == w.box && w.coordinator != nil {
			if _, err = w.coordinator.Acquire(rctx, id); err == nil && w.publisher != nil {
				// Acquire's new term reaches the publisher through the next record pass.
				// publishCurrent answers false with every error, so done alone
				// decides the retry. Like Acquire's, the error is not logged.
				done, _ = w.publisher.publishCurrent(rctx, rec, *rt)
			}
		}
		cancel()
		w.mu.Lock()
		current := w.pending[rec.Host]
		if current.rec.RecordSeq == rec.RecordSeq && current.rec.CreatedAt == rec.CreatedAt && current.rec.ReplicaAssignment != nil && current.rec.ReplicaAssignment.Revision == a.Revision {
			if done {
				current.done = true
				w.pending[rec.Host] = current
			} else {
				p.delay = min(max(p.delay*2, time.Second), time.Minute)
				p.retry = now.Add(p.delay)
				w.pending[rec.Host] = p
			}
		}
		w.mu.Unlock()
	}
}

func newReplicaPlacementWorker(ctx context.Context, reg *registry.Registry, svc *activator.Service, backend *activator.ExecBackend, publisher *statelessBindingPublisher, base, token, dataDir string) *replicaPlacementWorker {
	ctx, cancel := context.WithCancel(ctx)
	api := &replicaCoordinatorAPI{base: strings.TrimRight(base, "/"), fleet: publisher.fleet, box: publisher.box, token: token, client: &http.Client{Timeout: 30 * time.Second}}
	return &replicaPlacementWorker{ctx: ctx, cancel: cancel, reg: reg, box: publisher.box, dataDir: dataDir, coordinator: publisher.coordinator, publisher: publisher, quiet: svc.Quiesced, empty: backend.ReplicaRetirementEmpty, retired: api.retired}
}

func (a *replicaCoordinatorAPI) retired(ctx context.Context, id replicas.Identity, revision uint64) error {
	var reply replicas.Assignment
	return a.post(ctx, id, "coordinator", struct {
		Incarnation string `json:"incarnation"`
		Op          string `json:"op"`
		Revision    uint64 `json:"revision"`
	}{id.Incarnation, "retired", revision}, &reply)
}
