package activator

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// fenceTestRep is an HA entry's real replica with a test-controlled write
// fence: trip closes Fenced(), setErr is what the renewer has latched (Err,
// and its Lost channel), and Done closes as the replica ends (its Finish,
// Close or Abandon). Finish, ReleaseMarker and Close are counted; finishGate,
// when set, holds Finish until it closes.
type fenceTestRep struct {
	Rep
	haRep
	fenced, done, lost            chan struct{}
	fenceOnce, doneOnce, lostOnce sync.Once
	mu                            sync.Mutex
	err                           error
	finishes, markers, closes     atomic.Int32
	finishEntered, finishGate     chan struct{}
}

func newFenceTestRep(rep Rep) *fenceTestRep {
	return &fenceTestRep{Rep: rep, haRep: rep.(haRep), fenced: make(chan struct{}), done: make(chan struct{}),
		lost: make(chan struct{}), finishEntered: make(chan struct{})}
}

var _ writeFenceRep = (*fenceTestRep)(nil)

func (r *fenceTestRep) Fenced() <-chan struct{} { return r.fenced }
func (r *fenceTestRep) Done() <-chan struct{}   { return r.done }
func (r *fenceTestRep) FenceArmed() bool        { return true }

// Lost is the renewer's loss channel, as lease.Replicator.Lost: closed by
// setErr.
func (r *fenceTestRep) Lost() <-chan struct{} { return r.lost }

func (r *fenceTestRep) trip() { r.fenceOnce.Do(func() { close(r.fenced) }) }
func (r *fenceTestRep) end()  { r.doneOnce.Do(func() { close(r.done) }) }

func (r *fenceTestRep) setErr(err error) {
	r.mu.Lock()
	r.err = err
	r.mu.Unlock()
	r.lostOnce.Do(func() { close(r.lost) })
}

func (r *fenceTestRep) Err() error {
	r.mu.Lock()
	err := r.err
	r.mu.Unlock()
	if err != nil {
		return err
	}
	return r.Rep.Err()
}

func (r *fenceTestRep) Finish(ctx context.Context) (uint64, error) {
	if r.finishes.Add(1) == 1 {
		close(r.finishEntered)
	}
	if r.finishGate != nil {
		<-r.finishGate
	}
	txid, err := r.haRep.Finish(ctx)
	r.end()
	return txid, err
}

func (r *fenceTestRep) ReleaseMarker(ctx context.Context, m hafresh.Marker) error {
	r.markers.Add(1)
	return r.haRep.ReleaseMarker(ctx, m)
}

func (r *fenceTestRep) Close(ctx context.Context) error {
	r.closes.Add(1)
	err := r.Rep.Close(ctx)
	r.end()
	return err
}

func (r *fenceTestRep) Abandon(ctx context.Context) {
	r.Rep.(interface{ Abandon(context.Context) }).Abandon(ctx)
	r.end()
}

// haRouteOn marks s's route HA in the registry, as an HA row is, and gives
// e (when there is one) that route.
func haRouteOn(t *testing.T, s *haSvc, e *actEntry) {
	t.Helper()
	s.rt.HA = true
	if err := s.b.Registry.Upsert(s.rt); err != nil {
		t.Fatal(err)
	}
	fresh, err := s.b.Registry.Get(s.rt.Host)
	if err != nil {
		t.Fatal(err)
	}
	s.rt = *fresh
	if e != nil {
		s.a.mu.Lock()
		e.route = s.rt
		s.a.mu.Unlock()
	}
}

// fenceCleanup ends what a fenced entry leaves behind: the service's
// background work (a lost lease's recovery included) and the entry's stop.
func fenceCleanup(t *testing.T, s *haSvc, release func()) {
	t.Cleanup(func() {
		if release != nil {
			release()
		}
		if s.a.lifeStop != nil {
			s.a.lifeStop()
		}
		s.a.haLoss.joined.Wait()
		s.a.mu.Lock()
		var stops []chan struct{}
		for _, e := range s.a.entries {
			if e.stopped != nil {
				stops = append(stops, e.stopped)
			}
		}
		s.a.mu.Unlock()
		for _, c := range stops {
			select {
			case <-c:
			case <-time.After(10 * time.Second):
				t.Error("a stop did not finish")
			}
		}
	})
}

// fencedEntry is an awake HA entry whose replica is a fenceTestRep, with
// its write-fence watcher on it.
func fencedEntry(t *testing.T) (*haSvc, *actEntry, *fenceTestRep) {
	t.Helper()
	s, e := haServiceEntry(t, "shop.example.com")
	haRouteOn(t, s, e)
	r := newFenceTestRep(e.rep)
	s.a.mu.Lock()
	e.rep = r
	s.a.watchWriteFenceLocked(e, r)
	s.a.mu.Unlock()
	fenceCleanup(t, s, nil)
	return s, e, r
}

// retainFenceRep makes every wake of s start a fenceTestRep over its real
// replica (the retainDatabase seam). armed, when set, runs on each before
// the wake goes on. The reps arrive on the returned channel.
func retainFenceRep(s *haSvc, armed func(r *fenceTestRep)) <-chan *fenceTestRep {
	reps := make(chan *fenceTestRep, 4)
	s.a.retainDB = func(ctx context.Context, rt registry.Route, l Lease) (Rep, error) {
		rep, err := retainDatabase(ctx, rt, l)
		if err != nil {
			return rep, err
		}
		r := newFenceTestRep(rep)
		if armed != nil {
			armed(r)
		}
		reps <- r
		return r, nil
	}
	return reps
}

func waitFenced(t *testing.T, s *haSvc, e *actEntry) {
	t.Helper()
	waitFor(t, "the watcher to mark the entry", func() bool {
		s.a.mu.Lock()
		defer s.a.mu.Unlock()
		return e.writeFenced
	})
}

func waitClosed(t *testing.T, what string, c <-chan struct{}, d time.Duration) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(d):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// stoppedChan is e's current stop channel.
func stoppedChan(s *haSvc, e *actEntry) chan struct{} {
	s.a.mu.Lock()
	defer s.a.mu.Unlock()
	return e.stopped
}

func markerWrites(s *haSvc) int {
	n := 0
	for _, w := range s.lockWriteLog() {
		if isMarker(w) {
			n++
		}
	}
	return n
}

// assertOneRelease: the fenced entry's stop ran once and released once.
func assertOneRelease(t *testing.T, s *haSvc, r *fenceTestRep) {
	t.Helper()
	if f, m := r.finishes.Load(), r.markers.Load(); f != 1 || m != 1 {
		t.Errorf("Finish %d times, ReleaseMarker %d times; want one stop and one release", f, m)
	}
	if n := markerWrites(s); n != 1 {
		t.Errorf("%d marker writes to the lock, want 1", n)
	}
}

// The event answers new requests as a lost lease does, at once, even with
// nothing latched on the renewer: the writeFenced fast path.
func TestWriteFenceAnswersLikeALostLease(t *testing.T) {
	s, e, r := fencedEntry(t)
	r.trip()
	waitFenced(t, s, e)
	s.a.mu.Lock()
	health, why := servingError(e), e.stopWhy
	s.a.mu.Unlock()
	if !errors.Is(health, lease.ErrReplicaStale) {
		t.Fatalf("servingError = %v with nothing latched, want lease.ErrReplicaStale", health)
	}
	if why != StopLeaseLost {
		t.Fatalf("stop reason %q, want %q", why, StopLeaseLost)
	}
	assertLostResponse(t, s)
	waitClosed(t, "the stop", stoppedChan(s, e), 10*time.Second)
	assertOneRelease(t, s, r)
}

// Plan P1-2: the lease was already lost, and the entry already stopping on
// it, when the event lands. The watcher still marks the entry, and begins
// no second stop.
func TestWriteFenceActsAfterAnEarlierLoss(t *testing.T) {
	s, e, r := fencedEntry(t)
	r.finishGate = make(chan struct{})
	var gateOnce sync.Once
	open := func() { gateOnce.Do(func() { close(r.finishGate) }) }
	t.Cleanup(open)
	r.setErr(lease.ErrLost)
	s.a.mu.Lock()
	s.a.beginStopLocked(e, StopLeaseLost)
	first := e.stopped
	s.a.mu.Unlock()
	waitClosed(t, "the stop to reach Finish", r.finishEntered, 10*time.Second)
	r.trip()
	waitFenced(t, s, e)
	s.a.mu.Lock()
	why, now := e.stopWhy, e.stopped
	s.a.mu.Unlock()
	if why != StopLeaseLost || now != first {
		t.Fatalf("stop reason %q (want %q), second stop %v", why, StopLeaseLost, now != first)
	}
	open()
	waitClosed(t, "the stop", first, 10*time.Second)
	assertOneRelease(t, s, r)
}

// G6-1.4: a request and the watcher both see the event. Exactly one stop
// and one release, whichever acts first.
func TestWriteFenceRequestAndWatcherStopOnce(t *testing.T) {
	for _, order := range []string{"watcher-first", "request-first", "together"} {
		t.Run(order, func(t *testing.T) {
			s, e, r := fencedEntry(t)
			first := make(chan chan struct{}, 1)
			switch order {
			case "watcher-first":
				r.trip()
				waitFenced(t, s, e)
				first <- stoppedChan(s, e)
				assertLostResponse(t, s)
			case "request-first":
				// The renewer latched the event before the watcher ran
				// (tripFence latches ErrReplicaStale as it fires). The
				// request's stop is held in Finish until the watcher has
				// marked the entry: a stop that completed first would end
				// the replica, and a watcher woken by Done with no event
				// yet returns without marking.
				r.finishGate = make(chan struct{})
				var gateOnce sync.Once
				open := func() { gateOnce.Do(func() { close(r.finishGate) }) }
				t.Cleanup(open)
				r.setErr(lease.ErrReplicaStale)
				assertLostResponse(t, s)
				first <- stoppedChan(s, e)
				r.trip()
				waitFenced(t, s, e)
				open()
			case "together":
				// Finish is held as in request-first: the request's stop
				// may not end the replica before the event lands.
				r.finishGate = make(chan struct{})
				var gateOnce sync.Once
				open := func() { gateOnce.Do(func() { close(r.finishGate) }) }
				t.Cleanup(open)
				r.setErr(lease.ErrReplicaStale)
				answered := make(chan struct{})
				goTracked(func() {
					defer close(answered)
					assertLostResponse(t, s)
				})
				r.trip()
				<-answered
				waitFenced(t, s, e)
				first <- stoppedChan(s, e)
				open()
			}
			stop := <-first
			if stop == nil {
				t.Fatal("no stop began")
			}
			waitClosed(t, "the stop", stop, 10*time.Second)
			// A second stop, had one begun, has its own channel.
			waitClosed(t, "any later stop", stoppedChan(s, e), 10*time.Second)
			s.a.mu.Lock()
			why := e.stopWhy
			s.a.mu.Unlock()
			if why != StopLeaseLost {
				t.Errorf("stop reason %q, want %q", why, StopLeaseLost)
			}
			assertOneRelease(t, s, r)
		})
	}
}

// G6-2.3: the event lands while an ordinary stop is blocked in one of its
// waits. No second stop begins and the reason stays the idle stop's;
// admission answers 503 at once; once the wait ends the stop completes and
// releases once.
func TestWriteFenceDuringABlockedStop(t *testing.T) {
	cases := []struct {
		name string
		// block arranges the wait before the stop begins and returns
		// what reports it reached (closed) and its release.
		block func(t *testing.T, s *haSvc, e *actEntry) (reached <-chan struct{}, release func())
	}{
		{"start-done", func(t *testing.T, s *haSvc, e *actEntry) (<-chan struct{}, func()) {
			reached, startDone := make(chan struct{}), make(chan struct{})
			var once sync.Once
			s.a.mu.Lock()
			e.sidecarStarting, e.sidecarStartDone = true, startDone
			s.a.joinWaiting = func(_, what string) {
				if what == "sidecar start" {
					once.Do(func() { close(reached) })
				}
			}
			s.a.mu.Unlock()
			return reached, func() {
				s.a.mu.Lock()
				e.sidecarStarting, e.sidecarStartDone = false, nil
				s.a.mu.Unlock()
				close(startDone)
			}
		}},
		{"op-join", func(t *testing.T, s *haSvc, e *actEntry) (<-chan struct{}, func()) {
			reached := make(chan struct{})
			var once sync.Once
			m := &genMember{gen: Gen{N: 9, Build: "v2"}, role: roleRetiring, done: make(chan struct{})}
			s.a.mu.Lock()
			s.a.addMemberLocked(e, m)
			s.a.joinWaiting = func(_, what string) {
				if what == "operation set" {
					once.Do(func() { close(reached) })
				}
			}
			s.a.mu.Unlock()
			return reached, func() {
				s.a.mu.Lock()
				delete(e.ops.members, m.gen.N)
				s.a.mu.Unlock()
				close(m.done)
			}
		}},
		{"process-drain", func(t *testing.T, s *haSvc, e *actEntry) (<-chan struct{}, func()) {
			reached, drained := make(chan struct{}), make(chan struct{})
			var once sync.Once
			prev := s.ctl.stopHook
			s.ctl.stopHook = func(id string, role instancectl.Role) {
				once.Do(func() {
					close(reached)
					<-drained
				})
				if prev != nil {
					prev(id, role)
				}
			}
			return reached, func() { close(drained) }
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, e, r := fencedEntry(t)
			reached, release := c.block(t, s, e)
			var releaseOnce sync.Once
			end := func() { releaseOnce.Do(release) }
			t.Cleanup(end)
			s.a.mu.Lock()
			s.a.beginStopLocked(e, StopIdle)
			first := e.stopped
			s.a.mu.Unlock()
			waitClosed(t, "the stop to block", reached, 10*time.Second)
			r.trip()
			waitFenced(t, s, e)
			s.a.mu.Lock()
			why, now := e.stopWhy, e.stopped
			s.a.mu.Unlock()
			if why != StopIdle || now != first {
				t.Fatalf("stop reason %q (want %q), second stop %v", why, StopIdle, now != first)
			}
			if r.finishes.Load() != 0 {
				t.Fatal("the stop went past its wait")
			}
			assertLostResponse(t, s)
			end()
			waitClosed(t, "the stop", first, 10*time.Second)
			assertOneRelease(t, s, r)
		})
	}
}

// blockingFilesStore holds every GET and List while armed until its
// context ends (a store that does not answer).
type blockingFilesStore struct {
	release.Store
	armed   atomic.Bool
	entered chan struct{}
	quit    chan struct{} // the test's end: nothing stays held past it
	once    sync.Once
}

func (b *blockingFilesStore) hold(ctx context.Context) error {
	b.once.Do(func() { close(b.entered) })
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.quit:
		return errors.New("test over")
	}
}

func (b *blockingFilesStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if b.armed.Load() {
		return nil, "", b.hold(ctx)
	}
	return b.Store.Get(ctx, key)
}

func (b *blockingFilesStore) List(ctx context.Context, prefix string) ([]string, error) {
	if b.armed.Load() {
		return nil, b.hold(ctx)
	}
	return b.Store.List(ctx, prefix)
}

// Plan P1-5, Review Focus 4: the event lands while the wake is still
// opening its files publisher against a store that does not answer. The
// wake is cancelled and fails, its cleanup runs once, nobody begins a
// second stop, the host ends asleep, and the lock holds an unclean marker.
func TestWriteFenceDuringABlockedPublisherOpen(t *testing.T) {
	s := haService(t, "shop.example.com")
	store := &blockingFilesStore{Store: s.b.FilesStore, entered: make(chan struct{}), quit: make(chan struct{})}
	s.b.FilesStore = store
	t.Cleanup(func() { close(store.quit) })
	var wakeEntry atomic.Pointer[actEntry]
	reps := retainFenceRep(s, func(*fenceTestRep) {
		// The waking entry, as replication starts.
		s.a.mu.Lock()
		wakeEntry.Store(s.a.entries[s.rt.Host])
		s.a.mu.Unlock()
		// The open reads the manifest (a restore that staged no
		// publisher), and that read does not answer.
		s.b.haWakes.takeFiles(s.rt.Host)
		store.armed.Store(true)
	})
	fenceCleanup(t, s, nil)
	type result struct {
		e   *actEntry
		err error
	}
	woke := make(chan result, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	goTracked(func() {
		e, err := s.wakeForTest(ctx)
		woke <- result{e, err}
	})
	var r *fenceTestRep
	select {
	case r = <-reps:
	case <-time.After(10 * time.Second):
		t.Fatal("the wake never started replication")
	}
	waitClosed(t, "the publisher's open to block", store.entered, 10*time.Second)
	r.trip()
	// Only the read already held waits on: the cleanup's own calls pass.
	store.armed.Store(false)
	var res result
	select {
	case res = <-woke:
	case <-time.After(15 * time.Second):
		t.Fatal("the wake did not end after the event")
	}
	if res.err == nil {
		t.Fatal("the fenced wake succeeded")
	}
	e := wakeEntry.Load()
	if e == nil {
		t.Fatal("no wake entry seen")
	}
	s.a.mu.Lock()
	marked, began, current, unproven := e.writeFenced, e.stopped != nil, s.a.entries[s.rt.Host], s.a.unprovenWakes[s.rt.Host]
	s.a.mu.Unlock()
	if !marked {
		t.Error("the waking entry was not marked")
	}
	if began {
		t.Error("a stop began on the waking entry: two stop owners")
	}
	if current != nil || unproven != nil {
		t.Errorf("the host is not asleep: entry %v, retained wake %v", current != nil, unproven != nil)
	}
	if c, f := r.closes.Load(), r.finishes.Load(); c != 1 || f != 0 {
		t.Errorf("the replica closed %d times and finished %d times; want the failed wake's one close", c, f)
	}
	if v := s.lockView(t); v.Absent || v.Lock.Release == nil || v.Lock.Release.Clean {
		t.Errorf("want an unclean marker, the lock is %+v", v)
	}
	ended := make(chan struct{})
	goTracked(func() {
		s.a.fenceWatchers.Wait()
		close(ended)
	})
	waitClosed(t, "the watcher to end", ended, 5*time.Second)
}

// wakeDirect wakes s's host the way a request's begin does (one waking
// entry, then its wake), but synchronously and with no request after it:
// it returns once the wake goroutine's whole body has run, and nothing
// else has looked at the entry.
func wakeDirect(s *haSvc) *actEntry {
	e := &actEntry{host: s.rt.Host, route: s.rt, state: actWaking, ready: make(chan struct{})}
	s.a.mu.Lock()
	s.a.putEntryLocked(s.rt.Host, e)
	s.a.mu.Unlock()
	s.a.wake(e)
	return e
}

// F1: the event lands after doWake has returned and before the entry is
// awake, when cancelling the wake does nothing. The wake's own awake
// transition reads the mark and begins StopLeaseLost: with no request
// after the wake and the wake joined, the entry is already stopping. The
// unfenced control goes awake. Then one stop, one release, and 503.
func TestWriteFenceBetweenWakeAndAwake(t *testing.T) {
	for _, fenced := range []bool{false, true} {
		t.Run(map[bool]string{false: "control", true: "fenced"}[fenced], func(t *testing.T) {
			s := haService(t, "shop.example.com")
			reps := retainFenceRep(s, nil)
			fenceCleanup(t, s, nil)
			var r *fenceTestRep
			var once sync.Once
			s.a.wakeReturned = func(host string) {
				once.Do(func() {
					select {
					case r = <-reps:
					default:
						t.Fatal("the wake started no replica")
					}
					if !fenced {
						return
					}
					s.a.mu.Lock()
					e := s.a.entries[host]
					s.a.mu.Unlock()
					r.trip()
					// The watcher acts while the entry is still waking:
					// its cancel finds a wake that has already returned.
					waitFenced(t, s, e)
				})
			}
			e := wakeDirect(s)
			if r == nil {
				t.Fatal("the hook never ran")
			}
			s.a.mu.Lock()
			state, why, stop, marked, werr := e.state, e.stopWhy, e.stopped, e.writeFenced, e.err
			s.a.mu.Unlock()
			if werr != nil {
				t.Fatalf("the wake failed: %v", werr)
			}
			if !fenced {
				if state != actAwake || stop != nil || marked {
					t.Fatalf("control: state %v, stop began %v, marked %v; want awake", state, stop != nil, marked)
				}
				s.stopForTest(e)
				assertOneRelease(t, s, r)
				return
			}
			if state != actStopping || why != StopLeaseLost || stop == nil {
				t.Fatalf("after the wake: state %v, reason %q, stop began %v; want stopping on %q", state, why, stop != nil, StopLeaseLost)
			}
			haRouteOn(t, s, nil)
			assertLostResponse(t, s)
			waitClosed(t, "the stop", stop, 10*time.Second)
			assertOneRelease(t, s, r)
		})
	}
}

// servedAnswer is one member request's answer through ServeHTTP.
type servedAnswer struct {
	code    int
	header  http.Header
	body    string
	proxied bool
}

func serveRequest(s *haSvc, ctx context.Context) servedAnswer {
	req := httptest.NewRequest("GET", "http://shop.example.com/", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	var proxied atomic.Bool
	s.a.ServeHTTP(w, req, s.rt, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { proxied.Store(true) }))
	return servedAnswer{code: w.Code, header: w.Header(), body: w.Body.String(), proxied: proxied.Load()}
}

func assertLostAnswer(t *testing.T, a servedAnswer) {
	t.Helper()
	if a.code != 503 || a.header.Get("Retry-After") != "10" || a.header.Get("X-Carlos-Holder") != "none" || a.body != edge.HAUnavailableMessage+"\n" || a.proxied {
		t.Errorf("answer: status=%d headers=%v body=%q proxy=%v; want the lost lease's 503", a.code, a.header, a.body, a.proxied)
	}
}

// fencedPublisherWake starts s's wake whose files publisher's open blocks
// on the store, and returns once that open is blocked: the replica, and
// the waking entry (captured as replication starts).
func fencedPublisherWake(t *testing.T, s *haSvc, start func()) (*fenceTestRep, *blockingFilesStore, func() *actEntry) {
	t.Helper()
	store := &blockingFilesStore{Store: s.b.FilesStore, entered: make(chan struct{}), quit: make(chan struct{})}
	s.b.FilesStore = store
	t.Cleanup(func() { close(store.quit) })
	var wakeEntry atomic.Pointer[actEntry]
	reps := retainFenceRep(s, func(*fenceTestRep) {
		s.a.mu.Lock()
		wakeEntry.Store(s.a.entries[s.rt.Host])
		s.a.mu.Unlock()
		s.b.haWakes.takeFiles(s.rt.Host)
		store.armed.Store(true)
	})
	fenceCleanup(t, s, nil)
	start()
	var r *fenceTestRep
	select {
	case r = <-reps:
	case <-time.After(10 * time.Second):
		t.Fatal("the wake never started replication")
	}
	waitClosed(t, "the publisher's open to block", store.entered, 10*time.Second)
	return r, store, wakeEntry.Load
}

// A fenced waking entry answers a new request with the lost lease's 503
// at once, while its failed wake's cleanup (its one stop owner) is still
// running: the request neither waits on that cleanup nor starts a stop.
func TestWriteFenceWakingAnswersAtOnce(t *testing.T) {
	s := haService(t, "shop.example.com")
	haRouteOn(t, s, nil)
	cleaning, release := make(chan struct{}), make(chan struct{})
	var releaseOnce, cleanOnce sync.Once
	open := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(open)
	prev := s.ctl.stopHook
	s.ctl.stopHook = func(id string, role instancectl.Role) {
		cleanOnce.Do(func() {
			close(cleaning)
			<-release
		})
		if prev != nil {
			prev(id, role)
		}
	}
	woke := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	r, store, entry := fencedPublisherWake(t, s, func() {
		goTracked(func() {
			_, err := s.wakeForTest(ctx)
			woke <- err
		})
	})
	r.trip()
	store.armed.Store(false)
	e := entry()
	waitFenced(t, s, e)
	waitClosed(t, "the failed wake's cleanup to block", cleaning, 10*time.Second)
	s.a.mu.Lock()
	state, current := e.state, s.a.entries[s.rt.Host]
	s.a.mu.Unlock()
	if state != actWaking || current != e {
		t.Fatalf("the cleanup is blocked, yet the entry is %v (current %v)", state, current == e)
	}
	assertLostResponse(t, s)
	s.a.mu.Lock()
	began := e.stopped != nil
	s.a.mu.Unlock()
	if began {
		t.Fatal("the request began a stop on the waking entry")
	}
	open()
	select {
	case err := <-woke:
		if !errors.Is(err, ErrHALeaseUnavailable) {
			t.Errorf("the wake's own caller: %v, want %v", err, ErrHALeaseUnavailable)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the wake did not end")
	}
	if c := r.closes.Load(); c != 1 {
		t.Errorf("the replica closed %d times, want the failed wake's one close", c)
	}
}

// A caller already waiting on the wake when the event cancels it gets the
// lost lease's 503, never the cancellation's empty answer.
func TestWriteFenceWaitingCallerGetsTheLossAnswer(t *testing.T) {
	s := haService(t, "shop.example.com")
	haRouteOn(t, s, nil)
	answered := make(chan servedAnswer, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	r, store, _ := fencedPublisherWake(t, s, func() {
		goTracked(func() { answered <- serveRequest(s, ctx) })
	})
	r.trip()
	store.armed.Store(false)
	select {
	case a := <-answered:
		assertLostAnswer(t, a)
	case <-time.After(15 * time.Second):
		t.Fatal("the waiting caller got no answer")
	}
}

// A clean hibernation ends the watcher with the replicator.
func TestWriteFenceWatcherEndsOnCleanHibernation(t *testing.T) {
	s, e, r := fencedEntry(t)
	s.stopForTest(e)
	ended := make(chan struct{})
	goTracked(func() {
		s.a.fenceWatchers.Wait()
		close(ended)
	})
	waitClosed(t, "the watchers to end", ended, 5*time.Second)
	assertOneRelease(t, s, r)
}

// A waking entry with the mark is refused every spawn.
func TestWriteFenceRefusesSpawnsWhileWaking(t *testing.T) {
	s, e, _ := fencedEntry(t)
	s.a.mu.Lock()
	defer s.a.mu.Unlock()
	if err := s.a.ownedLocked(e, true); err != nil {
		t.Fatalf("before the mark: %v", err)
	}
	e.writeFenced = true
	if err := s.a.ownedLocked(e, true); !errors.Is(err, errSwapLeaseLost) {
		t.Fatalf("ownedLocked(waking) = %v, want %v", err, errSwapLeaseLost)
	}
	e.writeFenced = false // the cleanup's ordinary stop
}

// The watcher doWake attaches is the replica's one: the install after the
// wake, and any later install of the same replica, starts no second.
func TestWriteFenceAttachesOnce(t *testing.T) {
	s := haService(t, "shop.example.com")
	reps := retainFenceRep(s, nil)
	var started atomic.Int32
	s.a.fenceWatchStarted = func(string) { started.Add(1) }
	e, err := s.wakeForTest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	r := <-reps
	if n := started.Load(); n != 1 {
		t.Fatalf("%d watchers after the wake, want 1", n)
	}
	s.a.mu.Lock()
	if e.rep != Rep(r) || e.fenceRep != Rep(r) {
		s.a.mu.Unlock()
		t.Fatal("the entry does not hold the watched replica")
	}
	s.a.installProcLocked(e, r, e.proc, e.gen)
	s.a.installProcLocked(e, nil, e.proc, e.gen)
	s.a.mu.Unlock()
	if n := started.Load(); n != 1 {
		t.Fatalf("%d watchers after a second install, want 1", n)
	}
	s.stopForTest(e)
}
