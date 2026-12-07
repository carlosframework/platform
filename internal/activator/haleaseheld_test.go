package activator

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"
)

// #1763: a request that reaches a box just after another box woke the host
// meets the live holder's lease in the local acquire (the holder cache
// still had the miss from before the wake). The answer was 503 with the
// lease's remaining time as Retry-After, about 15 minutes, and the next
// request did the same. Now the box learns the holder, so the next request
// is forwarded, and the answer's Retry-After is the normal 10 s when the
// lease is another box's HA lease.
func TestLeaseHeldByAnotherBoxTeachesTheHolder(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	s.a.holders.setNegative(s.rt.Host)
	putLockFor(t, s.b, s.rt, leaseBody(t, heldByB, time.Now().Add(14*time.Minute)))
	_, err := s.wakeForTest(context.Background())
	var held *errLeaseHeld
	if !errors.As(err, &held) {
		t.Fatalf("wake: %v, want the lease held by b", err)
	}
	if ref, positive, _ := s.a.holders.get(s.rt.Host); ref != "b" || !positive {
		t.Fatalf("holder cache after LEASE HELD: %q (positive %v), want b", ref, positive)
	}
	if d := s.a.ForwardTarget(context.Background(), s.rt, nil); d.Ref != "b" {
		t.Fatalf("the next request: %+v, want forwarded to b", d)
	}
	w := httptest.NewRecorder()
	s.a.serveWakeError(w, httptest.NewRequest("GET", "/", nil), s.rt, err)
	if got := w.Header().Get("Retry-After"); got != "10" {
		t.Fatalf("Retry-After %q for another box's live HA lease, want 10", got)
	}
}

// A lease that is not another box's HA lease keeps its remaining time:
// a previous incarnation of this box's own agent, or a legacy lease.
func TestLeaseHeldRetryAfterUnchangedOtherwise(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	for _, holder := range []string{"box/v1;ref=a;iid=i-a;pid=7;ha=1", "box/v1;ref=old;iid=i-a;pid=7;ha=1", "annie:1234"} {
		w := httptest.NewRecorder()
		s.a.serveWakeError(w, httptest.NewRequest("GET", "/", nil), s.rt, &errLeaseHeld{holder: holder, retryAfter: 893 * time.Second})
		if got := w.Header().Get("Retry-After"); got != "894" {
			t.Fatalf("%s: Retry-After %q, want 894", holder, got)
		}
	}
}

// A LEASE HELD that names a holder which failed a forward (a dead holder
// whose takeover this box could not prove), or one that published
// drained, does not make it the holder to forward to again (round 2).
func TestLeaseHeldByAnUnreachableOrDrainedHolderTeachesNothing(t *testing.T) {
	for _, c := range []string{"unreachable", "drained"} {
		t.Run(c, func(t *testing.T) {
			s := haService(t, "shop.example.com")
			s.rt.HA = true
			s.a.holders.setNegative(s.rt.Host)
			if c == "unreachable" {
				// b is this host's suspect holder: a forward to it failed.
				s.a.holders.mu.Lock()
				s.a.holders.putLocked(s.rt.Host, "b", true, holderSuspectTTL)
				s.a.holders.mu.Unlock()
				s.a.holders.failed.mark("b", time.Now())
			} else {
				s.a.holders.dropRef("b")
			}
			putLockFor(t, s.b, s.rt, leaseBody(t, heldByB, time.Now().Add(14*time.Minute)))
			if _, err := s.wakeForTest(context.Background()); err == nil {
				t.Fatal("the wake took a held lease")
			}
			ref, positive, found := s.a.holders.get(s.rt.Host)
			if ref == "b" && positive {
				t.Fatalf("%s holder b became the forward target", c)
			}
			if c == "drained" && !found {
				t.Fatal("the drained holder's LEASE HELD dropped the host's negative entry")
			}
		})
	}
}

// Round 3 (Astra): a box marked failed for one host can win another host's
// lease from a dead holder. The LEASE HELD that names it supersedes the
// dead holder the second host's entry names, so the next request forwards
// to the winner.
func TestLeaseHeldByAWinnerFailedElsewhereTeachesIt(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	s.a.holders.failed.mark("b", time.Now()) // b failed a forward for another host
	s.a.holders.set(s.rt.Host, "dead")       // this host's holder, being taken over
	s.a.holders.failed.mark("dead", time.Now())
	putLockFor(t, s.b, s.rt, leaseBody(t, heldByB, time.Now().Add(14*time.Minute)))
	if _, err := s.wakeForTest(context.Background()); err == nil {
		t.Fatal("the wake took a held lease")
	}
	if ref, positive, _ := s.a.holders.get(s.rt.Host); ref != "b" || !positive {
		t.Fatalf("holder cache after b won: %q (positive %v), want b", ref, positive)
	}
}
