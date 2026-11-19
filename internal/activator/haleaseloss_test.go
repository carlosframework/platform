package activator

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

type lossTestRep struct {
	Rep
	haRep
	lost    atomic.Bool
	entered chan struct{}
	unblock chan struct{}
}

func (r *lossTestRep) Err() error {
	if r.lost.Load() {
		return lease.ErrSpent
	}
	return r.Rep.Err()
}
func (r *lossTestRep) Finish(ctx context.Context) (uint64, error) {
	close(r.entered)
	<-r.unblock
	return r.haRep.Finish(ctx)
}
func (r *lossTestRep) Abandon(ctx context.Context) {
	r.Rep.(interface{ Abandon(context.Context) }).Abandon(ctx)
}

func lostTestEntry(t *testing.T) (*haSvc, *actEntry, *lossTestRep) {
	t.Helper()
	s, e := haServiceEntry(t, "shop.example.com")
	s.rt.HA = true
	if err := s.b.Registry.Upsert(s.rt); err != nil {
		t.Fatal(err)
	}
	fresh, err := s.b.Registry.Get(s.rt.Host)
	if err != nil {
		t.Fatal(err)
	}
	s.rt = *fresh
	r := &lossTestRep{Rep: e.rep, haRep: e.rep.(haRep), entered: make(chan struct{}), unblock: make(chan struct{})}
	s.a.mu.Lock()
	e.route = s.rt
	e.rep = r
	s.a.mu.Unlock()
	r.lost.Store(true)
	t.Cleanup(func() {
		select {
		case <-r.unblock:
		default:
			close(r.unblock)
		}
		s.a.lifeStop()
		s.a.haLoss.joined.Wait()
		s.a.mu.Lock()
		stopped := e.stopped
		s.a.mu.Unlock()
		if stopped != nil {
			select {
			case <-stopped:
			case <-time.After(10 * time.Second):
				t.Error("stop did not finish")
			}
		}
	})
	return s, e, r
}

func assertLostResponse(t *testing.T, s *haSvc) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	req := httptest.NewRequest("GET", "http://shop.example.com/", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	var proxied atomic.Bool
	start := time.Now()
	s.a.ServeHTTP(w, req, s.rt, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { proxied.Store(true) }))
	if time.Since(start) >= time.Second || w.Code != 503 || w.Header().Get("Retry-After") != "10" || w.Header().Get("X-Carlos-Holder") != "none" || w.Body.String() != edge.HAUnavailableMessage+"\n" || proxied.Load() {
		t.Errorf("loss answer after %s: status=%d headers=%v body=%q proxy=%v", time.Since(start), w.Code, w.Header(), w.Body.String(), proxied.Load())
	}
}

func TestHALostLeaseAnswersImmediately(t *testing.T) {
	for _, stopping := range []bool{false, true} {
		for _, hop := range []bool{false, true} {
			t.Run(map[bool]string{false: "awake", true: "stopping"}[stopping]+map[bool]string{false: "/ordinary", true: "/hop"}[hop], func(t *testing.T) {
				if hop {
					asForwarded(t)
				}
				s, e, r := lostTestEntry(t)
				if stopping {
					s.a.mu.Lock()
					s.a.beginStopLocked(e, StopLeaseLost)
					s.a.mu.Unlock()
					select {
					case <-r.entered:
					case <-time.After(5 * time.Second):
						t.Fatal("stop did not enter Finish")
					}
				}
				before := lockGets(s.b, s.rt)
				assertLostResponse(t, s)
				s.a.mu.Lock()
				inflight := e.inflight
				current := s.a.entries[s.rt.Host]
				s.a.mu.Unlock()
				if inflight != 0 || current != e || lockGets(s.b, s.rt) != before {
					t.Fatal("refusal entered accounting or re-woke")
				}
				if d, ok := s.a.ForwardTargetFromMemory(s.rt, nil); !ok || !d.Unavailable {
					t.Errorf("memory forward: %+v %v", d, ok)
				}
				if d := s.a.ForwardTarget(context.Background(), s.rt, nil); !d.Unavailable {
					t.Errorf("forward: %+v", d)
				}
			})
		}
	}
}

func TestHALostLatchSurvivesEntryRemoval(t *testing.T) {
	s, e, r := lostTestEntry(t)
	s.failMarkerPuts(100)
	s.a.mu.Lock()
	s.a.beginStopLocked(e, StopLeaseLost)
	s.a.mu.Unlock()
	close(r.unblock)
	select {
	case <-e.stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("stop did not finish")
	}
	if len(lease.PendingObligations()) != 1 {
		t.Fatal("missing owed marker")
	}
	assertLostResponse(t, s)
}

func TestHALostLeaseRecoversOnlyAfterFreshAcquire(t *testing.T) {
	s, e, r := lostTestEntry(t)
	s.a.mu.Lock()
	s.a.beginStopLocked(e, StopLeaseLost)
	s.a.mu.Unlock()
	assertLostResponse(t, s)
	r.lost.Store(false) // a late healthy observation cannot clear the loss
	assertLostResponse(t, s)
	close(r.unblock)
	select {
	case <-e.stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("stop did not finish")
	}
	// The first recovery must use the conditional acquire after the release.
	assertLostResponse(t, s)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		s.a.mu.Lock()
		n := s.a.entries[s.rt.Host]
		recovered := n != nil && n != e && n.state == actAwake && servingError(n) == nil
		s.a.mu.Unlock()
		if recovered {
			writes := lockWriteLogOf(s)
			if len(writes) < 3 || !isMarker(writes[len(writes)-2]) || !isHAHeld(writes[len(writes)-1], s.b.self()) {
				t.Fatalf("recovery did not acquire after marker: %v", writes)
			}
			done, err := s.a.beginRequest(context.Background(), s.rt)
			if err != nil {
				t.Fatal(err)
			}
			done()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("fresh healthy acquisition did not recover")
}

func finishLostTestEntry(t *testing.T, s *haSvc, e *actEntry, r *lossTestRep) {
	t.Helper()
	s.a.mu.Lock()
	s.a.beginStopLocked(e, StopLeaseLost)
	s.a.mu.Unlock()
	close(r.unblock)
	select {
	case <-e.stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("stop did not finish")
	}
}

func assertLossLatched(t *testing.T, s *haSvc) {
	t.Helper()
	s.a.mu.Lock()
	err := s.a.haLeaseRefusalLocked(s.rt)
	s.a.mu.Unlock()
	if !errors.Is(err, ErrHALeaseUnavailable) {
		t.Fatalf("loss gate = %v", err)
	}
}

func recoverLostTestHost(t *testing.T, s *haSvc) *actEntry {
	t.Helper()
	s.a.retryHALostHost(s.rt)
	s.a.haLoss.joined.Wait()
	s.a.mu.Lock()
	defer s.a.mu.Unlock()
	e := s.a.entries[s.rt.Host]
	if e == nil || e.state != actAwake || servingError(e) != nil || s.a.haLeaseRefusalLocked(s.rt) != nil {
		t.Fatal("fresh acquisition did not recover the host")
	}
	return e
}

func TestHALostLeaseRecoversOnlyAfterFreshAcquireTemporaryS3Failure(t *testing.T) {
	s, e, r := lostTestEntry(t)
	s.failMarkerPuts(2) // the release, then the first recovery's settlement
	finishLostTestEntry(t, s, e, r)
	clk := &fakeClock{t: time.Now()}
	s.a.now = clk.now
	s.a.retryHALostHost(s.rt)
	s.a.haLoss.joined.Wait()
	assertLossLatched(t, s)
	if len(lease.PendingObligations()) != 1 {
		t.Fatal("failed settlement discarded the obligation")
	}
	before := len(s.fx.Requests())
	s.a.retryHALostHost(s.rt)
	s.a.haLoss.joined.Wait()
	if len(s.fx.Requests()) != before {
		t.Fatal("retried before 10 seconds")
	}
	clk.advance(10 * time.Second)
	n := recoverLostTestHost(t, s)
	if n == e {
		t.Fatal("reused lost entry")
	}
	writes := lockWriteLogOf(s)
	if len(writes) < 3 || !isMarker(writes[len(writes)-2]) || !isHAHeld(writes[len(writes)-1], s.b.self()) {
		t.Fatal("recovery skipped the marker or acquire")
	}
	// A delayed old callback must neither poison nor delete the successor.
	s.a.mu.Lock()
	s.a.latchHALossLocked(e)
	s.a.mu.Unlock()
	s.a.mu.Lock()
	current := s.a.entries[s.rt.Host]
	refusal := s.a.haLeaseRefusalLocked(s.rt)
	s.a.mu.Unlock()
	if current != n || refusal != nil {
		t.Fatal("old stop changed the successor")
	}
}

func TestHALostLeaseRecoversOnlyAfterFreshAcquireRestart(t *testing.T) {
	s, e, r := lostTestEntry(t)
	s.failMarkerPuts(2)
	finishLostTestEntry(t, s, e, r)
	s2 := s.restart(t)
	// Loaded obligations close the fast gate even though no entry survived.
	assertLostResponse(t, s2)
	s2.a.haLoss.joined.Wait()
	assertLossLatched(t, s2)
	if len(lease.PendingObligations()) != 1 {
		t.Fatal("restart lost the owed marker")
	}
	clk := &fakeClock{t: time.Now().Add(11 * time.Second)}
	s2.a.now = clk.now
	recoverLostTestHost(t, s2)
}

func TestHALostLeaseRecoversOnlyAfterFreshAcquireForeignLease(t *testing.T) {
	lostForeignLease(t, func(t *testing.T, expires time.Time) []byte { return leaseBody(t, heldByB, expires) })
}

// Storage generations: a foreign holder's generations lock (carlos_generation)
// is foreign exactly as its ordinary lock is.
func TestHALostLeaseRecoversOnlyAfterFreshAcquireForeignGenerationsLease(t *testing.T) {
	lostForeignLease(t, func(t *testing.T, expires time.Time) []byte { return formatHeld(t, true, heldByB, expires) })
}

func lostForeignLease(t *testing.T, foreign func(t *testing.T, expires time.Time) []byte) {
	s, e, r := lostTestEntry(t)
	finishLostTestEntry(t, s, e, r)
	putLockFor(t, s.b, s.rt, foreign(t, time.Now().Add(-time.Minute)))
	clk := &fakeClock{t: time.Now()}
	s.a.now = clk.now
	before := len(lockWriteLogOf(s))
	s.a.retryHALostHost(s.rt)
	s.a.haLoss.joined.Wait()
	assertLossLatched(t, s)
	if len(lockWriteLogOf(s)) != before {
		t.Fatal("foreign expiry authorized an acquire")
	}
	reads := len(s.fx.Requests())
	clk.advance(11 * time.Second)
	s.a.retryHALostHosts()
	s.a.haLoss.joined.Wait()
	if len(s.fx.Requests()) != reads {
		t.Error("expired foreign holder polled without a new request")
	}
	// A live foreign holder permits forwarding, without opening local service.
	clk.advance(11 * time.Second)
	putLockFor(t, s.b, s.rt, foreign(t, time.Now().Add(time.Minute)))
	s.a.retryHALostHost(s.rt)
	s.a.haLoss.joined.Wait()
	assertLossLatched(t, s)
	if d, ok := s.a.ForwardTargetFromMemory(s.rt, nil); !ok || d.Ref != "b" || d.Unavailable {
		t.Fatalf("foreign forward=%+v, %v", d, ok)
	}
	assertLostResponse(t, s)
	clk.advance(11 * time.Second)
	putLockFor(t, s.b, s.rt, foreign(t, time.Now().Add(-time.Minute)))
	s.a.retryHALostHost(s.rt)
	s.a.haLoss.joined.Wait()
	if d, ok := s.a.ForwardTargetFromMemory(s.rt, nil); !ok || !d.Unavailable {
		t.Fatalf("expired foreign holder reused a stale live hint: %+v", d)
	}
}

func TestHALostLeaseRecoversOnlyAfterFreshAcquirePoolWithdrawal(t *testing.T) {
	s, e, r := lostTestEntry(t)
	finishLostTestEntry(t, s, e, r)
	original := s.b.ServedPools
	s.b.ServedPools = func() edgesfile.PoolEvidence { return edgesfile.PoolEvidence(`["another-pool"]`) }
	before := len(s.fx.Requests())
	s.a.retryHALostHost(s.rt)
	s.a.haLoss.joined.Wait()
	assertLossLatched(t, s)
	assertLostResponse(t, s)
	if len(s.fx.Requests()) != before {
		t.Fatal("pool withdrawal attempted recovery")
	}
	s.b.ServedPools = original
	recoverLostTestHost(t, s)
}

func TestHALostLeaseRecoversOnlyAfterFreshAcquireNewLifetime(t *testing.T) {
	s, e, r := lostTestEntry(t)
	finishLostTestEntry(t, s, e, r)
	h := haFixOf(s.b)
	h.mu.Lock()
	rec := h.records[s.rt.Host]
	rec.CreatedAt = rec.CreatedAt.Add(time.Hour)
	h.records[s.rt.Host] = rec
	h.mu.Unlock()
	s.b.Lifetimes.Merge(map[string]provision.Record{s.rt.Host: rec})
	assertLossLatched(t, s)
	n := recoverLostTestHost(t, s)
	acquired, ok := s.b.haAcquired(s.rt.Host)
	if !ok || acquired.entry.ID == h.lifetime || n == e {
		t.Fatal("recovery used the old record lifetime")
	}
}

func TestHALostLeaseRecoveryAttemptAndShutdown(t *testing.T) {
	s, e, r := lostTestEntry(t)
	finishLostTestEntry(t, s, e, r)
	old := readHolderLock
	entered := make(chan struct{})
	finished := make(chan struct{})
	readHolderLock = func(ctx context.Context, _, _, _ string) (hafresh.View, error) {
		defer close(finished)
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 2*time.Second {
			t.Error("discovery missing the 2-second attempt bound")
		}
		close(entered)
		<-ctx.Done()
		return hafresh.View{}, ctx.Err()
	}
	t.Cleanup(func() { readHolderLock = old })
	s.a.retryHALostHost(s.rt)
	<-entered
	for i := 0; i < 20; i++ {
		s.a.retryHALostHost(s.rt)
	}
	s.a.mu.Lock()
	workers := s.a.haLoss.workers
	s.a.mu.Unlock()
	if workers != 1 {
		t.Fatalf("%d concurrent workers for one host", workers)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	s.a.Shutdown(ctx)
	select {
	case <-finished:
	default:
		t.Fatal("Shutdown did not join the recovery")
	}
	assertLossLatched(t, s)
}

func TestHALostLatchPrecedesHealthyShortcut(t *testing.T) {
	s, e, r := lostTestEntry(t)
	r.lost.Store(false)
	s.a.mu.Lock()
	s.a.latchHALossLocked(e)
	s.a.mu.Unlock()
	assertLostResponse(t, s)
	if d, ok := s.a.ForwardTargetFromMemory(s.rt, nil); !ok || !d.Unavailable {
		t.Fatalf("healthy shortcut bypassed loss: %+v %v", d, ok)
	}
}

func TestHALostOrdinaryStopStillWaits(t *testing.T) {
	s, e, r := lostTestEntry(t)
	r.lost.Store(false)
	s.a.mu.Lock()
	s.a.beginStopLocked(e, StopIdle)
	s.a.mu.Unlock()
	<-r.entered
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := s.a.beginRequest(ctx, s.rt)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ordinary idle stop = %v", err)
	}
	s.a.mu.Lock()
	latched := s.a.haLoss.hosts[s.rt.Host] != nil
	s.a.mu.Unlock()
	if latched {
		t.Fatal("ordinary idle stop latched a loss")
	}
}

func TestHALostLeaseRecoveryAcquireBudget(t *testing.T) {
	s, e, r := lostTestEntry(t)
	finishLostTestEntry(t, s, e, r)
	old := acquireHALease
	called := false
	acquireHALease = func(ctx context.Context, bucket, prefix, region string, base hafresh.Marker, p hafresh.Proofs, opts lease.AcquireOptions) (*lease.Held, error) {
		called = true
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 2*time.Second {
			t.Error("acquire missing the shared 2-second budget")
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	t.Cleanup(func() { acquireHALease = old })
	s.a.retryHALostHost(s.rt)
	s.a.haLoss.joined.Wait()
	if !called {
		t.Fatal("did not use the normal HA acquire path")
	}
	assertLossLatched(t, s)
}

type lostDiscoveryBackend struct{ Backend }

func (lostDiscoveryBackend) self() hafresh.Self { return hafresh.Self{Ref: "a", IID: "i-a"} }
func (lostDiscoveryBackend) readHolderView(ctx context.Context, _ registry.Route) (hafresh.View, error) {
	<-ctx.Done()
	return hafresh.View{}, ctx.Err()
}

func TestHALostLeaseRecoveryWorkersBounded(t *testing.T) {
	a := New(Config{}, lostDiscoveryBackend{}, nil)
	a.haLoss.hosts = make(map[string]*haLeaseLoss)
	a.Routes = withdrawalLookup(func(host string) (*registry.Route, error) {
		return &registry.Route{Host: host, HA: true, Kind: "instance"}, nil
	})
	for i := 0; i < haLossWorkers+1; i++ {
		rt := registry.Route{Host: fmt.Sprintf("host%d.example.com", i), HA: true, Kind: "instance"}
		a.mu.Lock()
		a.haLoss.hosts[rt.Host] = &haLeaseLoss{route: rt}
		a.mu.Unlock()
		a.retryHALostHost(rt)
	}
	a.mu.Lock()
	workers := a.haLoss.workers
	pending := len(a.haLoss.hosts)
	a.mu.Unlock()
	a.lifeStop()
	a.haLoss.joined.Wait()
	if workers != haLossWorkers || pending != haLossWorkers+1 {
		t.Fatalf("workers=%d pending=%d; bounded workers must not evict safety state", workers, pending)
	}
}

func TestHALostLeaseDuringOrdinaryStop(t *testing.T) {
	s, e, r := lostTestEntry(t)
	r.lost.Store(false)
	s.a.mu.Lock()
	s.a.beginStopLocked(e, StopIdle)
	s.a.mu.Unlock()
	<-r.entered
	r.lost.Store(true)
	assertLostResponse(t, s)
}

func TestHALostRecoveryShutdownDoesNotWaitForWake(t *testing.T) {
	s, e, r := lostTestEntry(t)
	finishLostTestEntry(t, s, e, r)
	entered, unblock := make(chan struct{}), make(chan struct{})
	old := acquireHALease
	acquireHALease = func(ctx context.Context, bucket, prefix, region string, base hafresh.Marker, p hafresh.Proofs, opts lease.AcquireOptions) (*lease.Held, error) {
		close(entered)
		<-unblock
		return nil, context.Canceled
	}
	defer func() { close(unblock); s.a.haLoss.joined.Wait(); acquireHALease = old }()
	other := &actEntry{host: "other.example.com", route: registry.Route{Host: "other.example.com", Kind: "instance"}, state: actAwake, proc: &fakeProc{}, rep: &fakeRep{}}
	s.a.mu.Lock()
	s.a.putEntryLocked(other.host, other)
	s.a.mu.Unlock()
	s.a.retryHALostHost(s.rt)
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() { s.a.Shutdown(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Error("Shutdown waited for recovery wake beyond its context")
	}
	s.a.mu.Lock()
	stopped := other.stopped
	s.a.mu.Unlock()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Error("blocked recovery delayed the other host's stop")
	}
}

func TestHALostRecoveryNoDemandNoS3(t *testing.T) {
	s, e, r := lostTestEntry(t)
	finishLostTestEntry(t, s, e, r)
	before := len(s.fx.Requests())
	s.a.retryHALostHosts()
	s.a.haLoss.joined.Wait()
	if got := len(s.fx.Requests()); got != before {
		t.Fatalf("no requests: S3 calls=%d", got-before)
	}
	putLockFor(t, s.b, s.rt, leaseBody(t, heldByB, time.Now().Add(time.Hour)))
	clk := &fakeClock{t: time.Now()}
	s.a.now = clk.now
	s.a.retryHALostHost(s.rt)
	s.a.haLoss.joined.Wait()
	before = len(s.fx.Requests())
	for range 12 {
		clk.advance(10 * time.Second)
		s.a.retryHALostHosts()
		s.a.haLoss.joined.Wait()
	}
	if got := len(s.fx.Requests()); got != before {
		t.Fatalf("foreign holder without new demand: S3 calls=%d", got-before)
	}
	s.a.retryHALostHost(s.rt)
	s.a.haLoss.joined.Wait()
	if len(s.fx.Requests()) <= before {
		t.Fatal("new request did not retry discovery")
	}
}

func TestHALostRecoveryParksChangedRoutes(t *testing.T) {
	for _, change := range []string{"deleted", "disabled", "moved", "lifetime", "pool", "lookup error"} {
		t.Run(change, func(t *testing.T) {
			s, e, r := lostTestEntry(t)
			finishLostTestEntry(t, s, e, r)
			current := s.rt
			s.a.Routes = withdrawalLookup(func(string) (*registry.Route, error) {
				switch change {
				case "deleted":
					return nil, nil
				case "lookup error":
					return nil, errors.New("registry unavailable")
				}
				return &current, nil
			})
			switch change {
			case "disabled":
				s.a.SetDisabledFor(func(registry.Route) bool { return true })
			case "moved":
				current.Moved = true
			case "lifetime":
				current.Incarnation++
			case "pool":
				current.Pool = "elsewhere"
			}
			before := len(s.fx.Requests())
			s.a.retryHALostHost(s.rt)
			s.a.haLoss.joined.Wait()
			if got := len(s.fx.Requests()); got != before {
				t.Errorf("changed route performed %d S3 calls", got-before)
			}
			assertLossLatched(t, s)
		})
	}
}

func TestHALostQueuedStopWaiterRefusesOnLoss(t *testing.T) {
	s, e, r := lostTestEntry(t)
	r.lost.Store(false)
	s.a.mu.Lock()
	s.a.beginStopLocked(e, StopIdle)
	s.a.mu.Unlock()
	<-r.entered
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		s.a.ServeHTTP(w, httptest.NewRequest("GET", "http://shop.example.com/", nil).WithContext(ctx), s.rt, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("proxied") }))
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("ordinary stop did not wait")
	case <-time.After(30 * time.Millisecond):
	}
	r.lost.Store(true)
	assertLostResponse(t, s)
	select {
	case <-done:
		if w.Code != 503 || w.Header().Get("Retry-After") != "10" || w.Header().Get("X-Carlos-Holder") != "none" || w.Body.String() != edge.HAUnavailableMessage+"\n" {
			t.Errorf("queued loss response: %d %v %q", w.Code, w.Header(), w.Body.String())
		}
	case <-time.After(time.Second):
		cancel()
		<-done
		t.Fatal("queued waiter did not wake at loss latch")
	}
}

type lostCountingBackend struct {
	*fakeBackend
	reads atomic.Int32
}

func (b *lostCountingBackend) self() hafresh.Self { return hafresh.Self{Ref: "a", IID: "i-a"} }
func (b *lostCountingBackend) readHolderView(context.Context, registry.Route) (hafresh.View, error) {
	b.reads.Add(1)
	return hafresh.View{}, errors.New("S3 unavailable")
}

func TestHALostRecoveryMassLossAndDemandExpiry(t *testing.T) {
	b := &lostCountingBackend{fakeBackend: &fakeBackend{}}
	a := New(Config{}, b, nil)
	defer a.lifeStop()
	clk := &fakeClock{t: time.Now()}
	a.now = clk.now
	a.Routes = withdrawalLookup(func(host string) (*registry.Route, error) {
		return &registry.Route{Host: host, Kind: "instance", HA: true}, nil
	})
	a.haLoss.hosts = make(map[string]*haLeaseLoss)
	for i := range 100 {
		rt := registry.Route{Host: fmt.Sprintf("mass%d.example.com", i), Kind: "instance", HA: true}
		a.haLoss.hosts[rt.Host] = &haLeaseLoss{route: rt}
	}
	for range 3 {
		a.retryHALostHosts()
		a.haLoss.joined.Wait()
		clk.advance(time.Minute)
	}
	if b.reads.Load() != 0 {
		t.Fatalf("mass loss without traffic performed %d reads", b.reads.Load())
	}
	rt := a.haLoss.hosts["mass0.example.com"].route
	a.retryHALostHost(rt)
	a.haLoss.joined.Wait()
	if b.reads.Load() != 1 {
		t.Fatal("request did not start discovery")
	}
	clk.advance(61 * time.Second)
	for range 3 {
		a.retryHALostHosts()
		a.haLoss.joined.Wait()
		clk.advance(time.Minute)
	}
	if b.reads.Load() != 1 {
		t.Fatalf("expired demand kept polling: %d reads", b.reads.Load())
	}
	if b.acquires != 0 || b.starts != 0 {
		t.Fatal("mass loss woke an app")
	}
}

func TestHALostRecoveryFailedPostCheckStopsEntry(t *testing.T) {
	s, e, r := lostTestEntry(t)
	finishLostTestEntry(t, s, e, r)
	var withdrawn atomic.Bool
	original := s.b.ServedPools
	s.b.ServedPools = func() edgesfile.PoolEvidence {
		if withdrawn.Load() {
			return edgesfile.PoolEvidence(`["another-pool"]`)
		}
		return original()
	}
	var recovered *actEntry
	s.a.wakeEnded = func(host string) {
		s.a.mu.Lock()
		recovered = s.a.entries[host]
		s.a.mu.Unlock()
		withdrawn.Store(true)
	}
	s.a.retryHALostHost(s.rt)
	s.a.haLoss.joined.Wait()
	if recovered == nil {
		t.Fatal("recovery did not wake")
	}
	s.a.mu.Lock()
	stopped := recovered.stopped
	why := recovered.stopWhy
	s.a.mu.Unlock()
	if stopped == nil || why != StopLeaseLost {
		t.Fatal("failed post-check left a refused entry awake")
	}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("failed recovery did not stop")
	}
	assertLossLatched(t, s)
}

func TestHALostRestartOutsidePoolForwardsAfterOwedRelease(t *testing.T) {
	for _, latched := range []bool{false, true} {
		t.Run(fmt.Sprint(latched), func(t *testing.T) {
			s, e, r := lostTestEntry(t)
			s.failMarkerPuts(1)
			finishLostTestEntry(t, s, e, r)
			s2 := s.restart(t)
			if len(lease.PendingObligations()) != 1 {
				t.Fatal("missing startup obligation")
			}
			if latched {
				s2.a.mu.Lock()
				_ = s2.a.haLeaseRefusalLocked(s2.rt)
				s2.a.mu.Unlock()
			}
			s2.b.ServedPools = func() edgesfile.PoolEvidence { return edgesfile.PoolEvidence(`["another-pool"]`) }
			s2.a.retryOwedMarkers()
			deadline := time.Now().Add(3 * time.Second)
			for s2.a.markers.running.Load() && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if s2.a.markers.running.Load() || len(lease.PendingObligations()) != 0 {
				t.Fatal("owed release did not settle")
			}
			putLockFor(t, s2.b, s2.rt, leaseBody(t, heldByB, time.Now().Add(time.Minute)))
			before := len(lockWriteLogOf(s2))
			if d := s2.a.ForwardTarget(t.Context(), s2.rt, nil); d.Ref != "b" || d.Unavailable {
				t.Fatalf("ineligible restarted ingress: %+v", d)
			}
			if len(lockWriteLogOf(s2)) != before || s2.a.entries[s2.rt.Host] != nil {
				t.Fatal("ineligible ingress acquired or woke locally")
			}
		})
	}
}
