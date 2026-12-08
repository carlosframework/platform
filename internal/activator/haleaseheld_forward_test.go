package activator

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// #1815, the activator's half: a request whose wake here meets another
// live box's HA lease, through the real HA acquire, is handed to the edge
// (forwardLearned, edge.ForwardToLearnedHolder) once learnLeaseHolder has
// made the holder cache name that box; the edge's half is
// internal/edge/forwardlearned_test.go. Nothing else is handed over, and
// what the edge does not take gets today's answer.

// handOff replaces forwardLearned for the test: it counts the calls and
// answers each with take, writing "forwarded" when take is true.
func handOff(t *testing.T, take bool) *atomic.Int64 {
	t.Helper()
	var calls atomic.Int64
	setKnob(t, &forwardLearned, func(w http.ResponseWriter, r *http.Request) bool {
		calls.Add(1)
		if take {
			io.WriteString(w, "forwarded")
		}
		return take
	})
	return &calls
}

// heldByBCold is the host held by b's live HA lease, with this box's
// holder cache holding a miss from before b woke it (#1763's shape).
func heldByBCold(t *testing.T) *haSvc {
	t.Helper()
	s := haHeldByB(t)
	s.a.holders.setNegative(s.rt.Host)
	return s
}

func TestWakeMeetingALiveHolderHandsTheRequestOver(t *testing.T) {
	calls := handOff(t, true)
	s := heldByBCold(t)
	rec := httptest.NewRecorder()
	if !s.a.ServeHTTP(rec, httptest.NewRequest("GET", "http://shop.example.com/", nil), s.rt, mustNotProxy(t)) {
		t.Fatal("not handled")
	}
	if calls.Load() != 1 || rec.Code != 200 || rec.Body.String() != "forwarded" {
		t.Fatalf("%d hand-offs, answer %d %q; want the request handed over once", calls.Load(), rec.Code, rec.Body)
	}
	if ref, positive, _ := s.a.holders.get(s.rt.Host); ref != "b" || !positive {
		t.Fatalf("holder cache: %q (positive %v), want b", ref, positive)
	}
}

// What the edge does not take gets today's answer.
func TestWakeMeetingALiveHolderNotTakenAnswersAsBefore(t *testing.T) {
	calls := handOff(t, false)
	s := heldByBCold(t)
	rec := httptest.NewRecorder()
	s.a.ServeHTTP(rec, httptest.NewRequest("GET", "http://shop.example.com/", nil), s.rt, mustNotProxy(t))
	if calls.Load() != 1 || rec.Code != 503 || rec.Header().Get("Retry-After") != "10" || rec.Header().Get("X-Carlos-Answer") != "waking-elsewhere" {
		t.Fatalf("%d hand-offs, answer %d Retry-After %q %q; want today's waking-elsewhere 503", calls.Load(), rec.Code, rec.Header().Get("Retry-After"), rec.Header().Get("X-Carlos-Answer"))
	}
}

// A holder this box refuses to learn (it failed a forward, or published
// drained) is not handed anything: today's 503.
func TestWakeMeetingAnUnlearnedHolderHandsNothingOver(t *testing.T) {
	for _, c := range []string{"unreachable", "drained"} {
		t.Run(c, func(t *testing.T) {
			calls := handOff(t, true)
			s := heldByBCold(t)
			if c == "unreachable" {
				s.a.holders.mu.Lock()
				s.a.holders.putLocked(s.rt.Host, "b", true, holderSuspectTTL)
				s.a.holders.mu.Unlock()
				s.a.holders.failed.mark("b", time.Now())
			} else {
				s.a.holders.dropRef("b")
			}
			rec := httptest.NewRecorder()
			s.a.ServeHTTP(rec, httptest.NewRequest("GET", "http://shop.example.com/", nil), s.rt, mustNotProxy(t))
			if calls.Load() != 0 || rec.Code != 503 || rec.Header().Get("X-Carlos-Answer") != "waking-elsewhere" {
				t.Fatalf("%d hand-offs, answer %d %q; want none and today's 503", calls.Load(), rec.Code, rec.Header().Get("X-Carlos-Answer"))
			}
		})
	}
}

// A verified hop that meets the held lease keeps its holder diagnostic
// (I4): 503, Retry-After 1, X-Carlos-Holder, and nothing handed over.
func TestHopMeetingALiveHolderIsNotHandedOver(t *testing.T) {
	asForwarded(t)
	calls := handOff(t, true)
	s := heldByBCold(t)
	rec := httptest.NewRecorder()
	s.a.ServeHTTP(rec, httptest.NewRequest("GET", "http://shop.example.com/", nil), s.rt, mustNotProxy(t))
	if calls.Load() != 0 || rec.Code != 503 || rec.Header().Get("Retry-After") != "1" || rec.Header().Get(holderHeader) != "b" {
		t.Fatalf("%d hand-offs, answer %d Retry-After %q holder %q; want the hop's diagnostic", calls.Load(), rec.Code, rec.Header().Get("Retry-After"), rec.Header().Get(holderHeader))
	}
}
