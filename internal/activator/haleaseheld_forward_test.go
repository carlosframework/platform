package activator

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/registry"
)

// #1815, the activator's half: a request whose wake here meets another
// live box's HA lease, through the real HA acquire, is handed to the edge
// (forwardLearned, edge.ForwardToLearnedHolder) once learnLeaseHolder has
// made the holder cache name that box, with a decision read from memory
// only; the edge's half is internal/edge/forwardlearned_test.go. Nothing
// else is handed over, what the edge does not take gets today's answer, and
// a request the holder hands back is served here with begin once more.

// handOffs is the test's forwardLearned: it records each call and answers
// with outcome, running before (when set) first.
type handOffs struct {
	mu      sync.Mutex
	calls   []edge.ForwardDecision
	hosts   []string
	outcome edge.LearnedOutcome
	before  func()
}

func (h *handOffs) n() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.calls)
}

func (h *handOffs) last() edge.ForwardDecision {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls[len(h.calls)-1]
}

// handOff replaces forwardLearned for the test with h answering outcome;
// an answered hand-off writes "forwarded".
func handOff(t *testing.T, outcome edge.LearnedOutcome) *handOffs {
	t.Helper()
	h := &handOffs{outcome: outcome}
	setKnob(t, &forwardLearned, func(w http.ResponseWriter, r *http.Request, rt registry.Route, d edge.ForwardDecision) edge.LearnedOutcome {
		h.mu.Lock()
		h.calls = append(h.calls, d)
		h.hosts = append(h.hosts, rt.Host)
		before, outcome := h.before, h.outcome
		h.mu.Unlock()
		if before != nil {
			before()
		}
		if outcome == edge.LearnedAnswered {
			io.WriteString(w, "forwarded")
		}
		return outcome
	})
	return h
}

// heldByBCold is the host held by b's live HA lease, with this box's
// holder cache holding a miss from before b woke it (#1763's shape).
func heldByBCold(t *testing.T) *haSvc {
	t.Helper()
	s := haHeldByB(t)
	s.a.holders.setNegative(s.rt.Host)
	return s
}

func serveOnce(s *haSvc, proxy http.Handler) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.a.ServeHTTP(rec, httptest.NewRequest("GET", "http://shop.example.com/", nil), s.rt, proxy)
	return rec
}

func TestWakeMeetingALiveHolderHandsTheRequestOver(t *testing.T) {
	h := handOff(t, edge.LearnedAnswered)
	s := heldByBCold(t)
	reads := lockGets(s.b, s.rt)
	rec := serveOnce(s, mustNotProxy(t))
	if h.n() != 1 || rec.Code != 200 || rec.Body.String() != "forwarded" {
		t.Fatalf("%d hand-offs, answer %d %q; want the request handed over once", h.n(), rec.Code, rec.Body)
	}
	if d := h.last(); d.Ref != "b" || d.Kind != edge.Holder || d.Gen == 0 || d.Refuse || d.Unavailable || h.hosts[0] != s.rt.Host {
		t.Fatalf("handed %+v for %s, want b's holder entry for %s", d, h.hosts[0], s.rt.Host)
	}
	// The wake read the lock to acquire; the hand-off reads nothing more.
	if got := lockGets(s.b, s.rt) - reads; got != 1 {
		t.Fatalf("%d lock reads, want the acquire's one", got)
	}
}

// What the edge does not take gets today's answer.
func TestWakeMeetingALiveHolderNotTakenAnswersAsBefore(t *testing.T) {
	h := handOff(t, edge.LearnedDeclined)
	s := heldByBCold(t)
	rec := serveOnce(s, mustNotProxy(t))
	if h.n() != 1 || rec.Code != 503 || rec.Header().Get("Retry-After") != "10" || rec.Header().Get("X-Carlos-Answer") != "waking-elsewhere" {
		t.Fatalf("%d hand-offs, answer %d Retry-After %q %q; want today's waking-elsewhere 503", h.n(), rec.Code, rec.Header().Get("Retry-After"), rec.Header().Get("X-Carlos-Answer"))
	}
}

// A holder this box refuses to learn (it failed a forward, or published
// drained) is not handed anything: today's 503.
func TestWakeMeetingAnUnlearnedHolderHandsNothingOver(t *testing.T) {
	for _, c := range []string{"unreachable", "drained"} {
		t.Run(c, func(t *testing.T) {
			h := handOff(t, edge.LearnedAnswered)
			s := heldByBCold(t)
			if c == "unreachable" {
				s.a.holders.mu.Lock()
				s.a.holders.putLocked(s.rt.Host, "b", true, holderSuspectTTL)
				s.a.holders.mu.Unlock()
				s.a.holders.failed.mark("b", time.Now())
			} else {
				s.a.holders.dropRef("b")
			}
			rec := serveOnce(s, mustNotProxy(t))
			if h.n() != 0 || rec.Code != 503 || rec.Header().Get("X-Carlos-Answer") != "waking-elsewhere" {
				t.Fatalf("%d hand-offs, answer %d %q; want none and today's 503", h.n(), rec.Code, rec.Header().Get("X-Carlos-Answer"))
			}
		})
	}
}

// A drained publication is refused by the cache insertion itself, so a
// learning that races it installs nothing and marks nothing learned.
func TestLearnedOnlyWhenTheHolderIsInstalled(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.a.holders.dropRef("b")
	if s.a.holders.set(s.rt.Host, "b") {
		t.Fatal("set installed a drained holder")
	}
	if !s.a.holders.set(s.rt.Host, "c") {
		t.Fatal("set refused a live holder")
	}
}

// A verified hop that meets the held lease keeps its holder diagnostic
// (I4): 503, Retry-After 1, X-Carlos-Holder, and nothing handed over.
func TestHopMeetingALiveHolderIsNotHandedOver(t *testing.T) {
	asForwarded(t)
	h := handOff(t, edge.LearnedAnswered)
	s := heldByBCold(t)
	rec := serveOnce(s, mustNotProxy(t))
	if h.n() != 0 || rec.Code != 503 || rec.Header().Get("Retry-After") != "1" || rec.Header().Get(holderHeader) != "b" {
		t.Fatalf("%d hand-offs, answer %d Retry-After %q holder %q; want the hop's diagnostic", h.n(), rec.Code, rec.Header().Get("Retry-After"), rec.Header().Get(holderHeader))
	}
}

// The hand-off is decided from the holder entry the refused wake
// installed, in memory: a new wake of the host started since (which makes
// ForwardTarget answer "serve here") does not hide it from the refused
// wake's waiters, and an entry gone since declines without a lock read.
func TestLearnedHolderCheckedFromMemory(t *testing.T) {
	h := handOff(t, edge.LearnedAnswered)
	s := heldByBCold(t)
	_, err := s.wakeForTest(context.Background())
	var held *errLeaseHeld
	if !errors.As(err, &held) || held.learned != "b" {
		t.Fatalf("wake: %v, want b's lease learned", err)
	}
	// A new wake of the host, started after the refused one ended.
	s.a.mu.Lock()
	s.a.entries[s.rt.Host] = &actEntry{host: s.rt.Host, route: s.rt, state: actWaking, ready: make(chan struct{})}
	s.a.mu.Unlock()
	t.Cleanup(func() {
		s.a.mu.Lock()
		delete(s.a.entries, s.rt.Host)
		s.a.mu.Unlock()
	})
	if d := s.a.ForwardTarget(context.Background(), s.rt, nil); d.Ref != "" {
		t.Fatalf("ForwardTarget with a new wake: %+v, want serve here (the mask)", d)
	}
	reads := lockGets(s.b, s.rt)
	req := httptest.NewRequest("GET", "http://shop.example.com/", nil)
	if _, answered, _ := s.a.beginAfterLearned(httptest.NewRecorder(), req, s.rt, true, err); !answered || h.n() != 1 || h.last().Ref != "b" {
		t.Fatalf("a waiter after the new wake: answered %v, %d hand-offs; want handed to b", answered, h.n())
	}
	// The new wake gone, and the holder's entry gone: declined (with no
	// local acquisition to serve it either), and no lock read either way.
	s.a.mu.Lock()
	delete(s.a.entries, s.rt.Host)
	s.a.mu.Unlock()
	s.a.holders.drop(s.rt.Host)
	if _, answered, got := s.a.beginAfterLearned(httptest.NewRecorder(), req, s.rt, true, err); answered || h.n() != 1 || got != err {
		t.Fatalf("with the entry gone: answered %v, %d hand-offs, err %v; want today's answer", answered, h.n(), got)
	}
	if got := lockGets(s.b, s.rt) - reads; got != 0 {
		t.Fatalf("the hand-offs read the lock %d times", got)
	}
}

// A request the holder hands back (a handover answer naming this box) is
// served here: begin runs once more, finds the host released to it, and
// the request reaches the app once.
func TestHandedBackRequestIsServedHere(t *testing.T) {
	h := handOff(t, edge.LearnedServeHere)
	s := heldByBCold(t)
	// The holder released the host while it held the request.
	h.before = func() {
		putLockFor(t, s.b, s.rt, markerBody(t, "b", "i-b", haFixOf(s.b).lifetime, 5, true))
	}
	var proxied int
	rec := serveOnce(s, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxied++
		io.WriteString(w, "here")
	}))
	if h.n() != 1 || proxied != 1 || rec.Code != 200 || rec.Body.String() != "here" {
		t.Fatalf("%d hand-offs, proxied %d, answer %d %q; want served here once", h.n(), proxied, rec.Code, rec.Body)
	}
}

// A handed-back request whose second begin fails is answered today's way,
// and is never handed over again (I4).
func TestHandedBackRequestIsNeverHandedAgain(t *testing.T) {
	h := handOff(t, edge.LearnedServeHere)
	s := heldByBCold(t)
	rec := serveOnce(s, mustNotProxy(t))
	if h.n() != 1 || rec.Code != 503 || rec.Header().Get("X-Carlos-Answer") != "waking-elsewhere" {
		t.Fatalf("%d hand-offs, answer %d %q; want one hand-off and today's 503", h.n(), rec.Code, rec.Header().Get("X-Carlos-Answer"))
	}
}

// A waiter coalesced on a refused wake, released only after this box took
// the host itself (the handover's take succeeded here and dropped the
// learned holder's entry), is served here: the same single begin a hand-back
// gets, with its checks, and no hand-off.
func TestWaiterAfterTheLocalTakeIsServedHere(t *testing.T) {
	h := handOff(t, edge.LearnedAnswered)
	s := heldByBCold(t)
	_, err := s.wakeForTest(context.Background())
	var held *errLeaseHeld
	if !errors.As(err, &held) || held.learned != "b" {
		t.Fatalf("wake: %v, want b's lease learned", err)
	}
	// b releases the host and this box takes it: its acquire drops b's entry.
	putLockFor(t, s.b, s.rt, markerBody(t, "b", "i-b", haFixOf(s.b).lifetime, 5, true))
	if _, err := s.wakeForTest(context.Background()); err != nil {
		t.Fatalf("the local take: %v", err)
	}
	if _, _, found := s.a.holders.get(s.rt.Host); found {
		t.Fatal("the local take left b's entry")
	}
	req := httptest.NewRequest("GET", "http://shop.example.com/", nil)
	release, answered, got := s.a.beginAfterLearned(httptest.NewRecorder(), req, s.rt, true, err)
	if got != nil || answered || release == nil || h.n() != 0 {
		t.Fatalf("the late waiter: err %v, answered %v, release %v, %d hand-offs; want admitted here", got, answered, release != nil, h.n())
	}
	release()
}

// A late waiter with neither the learned holder nor a local acquisition
// keeps today's answer.
func TestWaiterWithNeitherHolderNorLocalTakeAnswersAsBefore(t *testing.T) {
	h := handOff(t, edge.LearnedAnswered)
	s := heldByBCold(t)
	_, err := s.wakeForTest(context.Background())
	s.a.holders.drop(s.rt.Host)
	req := httptest.NewRequest("GET", "http://shop.example.com/", nil)
	if release, answered, got := s.a.beginAfterLearned(httptest.NewRecorder(), req, s.rt, true, err); got != err || answered || release != nil || h.n() != 0 {
		t.Fatalf("err %v, answered %v, %d hand-offs; want today's answer", got, answered, h.n())
	}
}

// A hand-back to a box that no longer serves the host's pool answers as
// the front door does for that box: the HA-unavailable 503, not "waking
// elsewhere".
func TestHandedBackToAnIneligibleBoxIsUnavailable(t *testing.T) {
	h := handOff(t, edge.LearnedServeHere)
	s := heldByBCold(t)
	h.before = func() { s.b.ServedPools = func() edgesfile.PoolEvidence { return edgesfile.PoolEvidence(`[]`) } }
	rec := serveOnce(s, mustNotProxy(t))
	if h.n() != 1 || rec.Code != 503 || rec.Header().Get("X-Carlos-Answer") != "ha-unavailable" {
		t.Fatalf("%d hand-offs, answer %d %q; want the HA-unavailable 503", h.n(), rec.Code, rec.Header().Get("X-Carlos-Answer"))
	}
}
