package activator

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
)

// #1765: under the switch's `fast`, a holder that crashed is taken over
// before its lease expires. The drill's crash kept every request
// forwarded to the dead holder until the lease ran out: the forward
// failed, the holder turned suspect, the re-read found its unexpired lock,
// and no box ever tried the acquire whose `fast` row takes a terminated
// holder's generations lock. Now a suspect holder whose instance EC2
// confirms terminated is served here, so the local wake runs that row.
// Nothing changes for a holder that answers, one EC2 has not confirmed
// terminated, a lock that is not a generations lock, a box that is not
// `fast`, or a box that takes no generations lock.

// crashedHolder is an HA service on a `value` box whose host's lock is
// body, with oracle as OwnerTerminated, after one forward to b failed:
// b is the suspect holder.
func crashedHolder(t *testing.T, value string, member bool, body func(t *testing.T) []byte, oracle *terminatedOracle) *haSvc {
	t.Helper()
	if member {
		generationsBox(t, value)
	} else {
		fixedBox(t, value)
	}
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	s.b.OwnerTerminated = oracle.terminated
	s.b.LiveHolderProof = oracle
	putLockFor(t, s.b, s.rt, body(t))
	d := s.a.ForwardTarget(context.Background(), s.rt, nil)
	if d.Ref != "b" {
		t.Fatalf("discovery = %+v, want the holder b", d)
	}
	if got := oracle.calls(); len(got) != 0 {
		t.Fatalf("a healthy forward asked EC2 about %v", got)
	}
	s.a.NoteForward(s.rt.Host, edge.ForwardResult{Outcome: edge.ForwardUnreachable, Ref: d.Ref, Gen: d.Gen, Kind: d.Kind, PeerGen: d.PeerGen})
	return s
}

func liveGenLock(t *testing.T) []byte {
	return genLeaseBody(t, heldByB, time.Now().Add(10*time.Minute))
}

func liveOrdinaryLock(t *testing.T) []byte {
	return leaseBody(t, heldByB, time.Now().Add(10*time.Minute))
}

func TestFastSuspectTerminatedHolderIsServedHere(t *testing.T) {
	logs := captureLog(t)
	oracle := &terminatedOracle{yes: map[string]bool{"i-b": true}}
	s := crashedHolder(t, "fast", true, liveGenLock, oracle)
	d := s.a.ForwardTarget(context.Background(), s.rt, nil)
	if d.Ref != "" || d.Refuse || d.Unavailable {
		t.Fatalf("a suspect holder EC2 confirms terminated: %+v, want served here", d)
	}
	if got := strings.Join(oracle.calls(), ","); got != "i-b" {
		t.Fatalf("EC2 asked about %q, want i-b once", got)
	}
	// The local wake that follows takes the lock on the same proof.
	if _, err := s.wakeForTest(context.Background()); err != nil {
		t.Fatalf("the wake after the decision: %v", err)
	}
	var after hafresh.Lock
	if err := json.Unmarshal(lockBodyOf(s.b, s.rt), &after); err != nil {
		t.Fatal(err)
	}
	if o, ok := hafresh.ParseOwner(after.Owner); !ok || o.Ref != "a" {
		t.Fatalf("the lock after the wake is %q's, want this box's", after.Owner)
	}
	if !strings.Contains(logs.String(), "taking the host over before its lease expires") {
		t.Fatalf("no live takeover in the log:\n%s", logs)
	}
	if _, _, found := s.a.holders.get(s.rt.Host); found {
		t.Fatal("the suspect entry survived this box taking the lease")
	}
}

func TestSuspectHolderStillRefusedWithoutTheFastProof(t *testing.T) {
	for _, c := range []struct {
		name    string
		value   string
		member  bool
		body    func(t *testing.T) []byte
		yes     bool
		askEC2  bool
		comment string
	}{
		{"not terminated", "fast", true, liveGenLock, false, true, "EC2 says running: refused as today"},
		{"switch on, not fast", "on", true, liveGenLock, true, false, "no fast row: lease-bound as designed"},
		{"ordinary HA lock", "fast", true, liveOrdinaryLock, true, false, "fast changes only generations locks"},
		{"fixed box", "fast", false, liveGenLock, true, false, "takes no generations lock (Option A)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			oracle := &terminatedOracle{yes: map[string]bool{"i-b": c.yes}}
			s := crashedHolder(t, c.value, c.member, c.body, oracle)
			d := s.a.ForwardTarget(context.Background(), s.rt, nil)
			if !d.Refuse {
				t.Fatalf("%s: %+v, want refused while b is suspect", c.comment, d)
			}
			if asked := len(oracle.calls()) > 0; asked != c.askEC2 {
				t.Fatalf("%s: EC2 asked %v, want %v", c.comment, oracle.calls(), c.askEC2)
			}
		})
	}
}

// EC2 is slow to terminate a panicked instance (6m20s in the drill): the
// holder is suspect, refused and re-read for minutes first. The first
// answer that confirms the termination, on the window's re-read or on any
// later request, serves the host here.
func TestFastSuspectHolderServedHereOnceEC2Confirms(t *testing.T) {
	oracle := &terminatedOracle{yes: map[string]bool{}}
	s := crashedHolder(t, "fast", true, liveGenLock, oracle)
	reads := lockGets(s.b, s.rt)
	if d := s.a.ForwardTarget(context.Background(), s.rt, nil); !d.Refuse {
		t.Fatalf("the window's re-read, EC2 says running: %+v, want refused", d)
	}
	if n := lockGets(s.b, s.rt) - reads; n != 1 {
		t.Fatalf("%d lock reads in the suspect window, want the one N-HA15 re-read", n)
	}
	if d := s.a.ForwardTarget(context.Background(), s.rt, nil); !d.Refuse {
		t.Fatalf("after the re-read, EC2 says running: %+v, want refused", d)
	}
	oracle.mu.Lock()
	oracle.yes["i-b"] = true
	oracle.mu.Unlock()
	if d := s.a.ForwardTarget(context.Background(), s.rt, nil); d.Ref != "" || d.Refuse || d.Unavailable {
		t.Fatalf("EC2 now confirms the termination: %+v, want served here", d)
	}
	if n := lockGets(s.b, s.rt) - reads; n != 1 {
		t.Fatalf("%d lock reads, want no read beyond the window's one", n)
	}
	if got := strings.Join(oracle.calls(), ","); got != "i-b,i-b,i-b" {
		t.Fatalf("EC2 asked %q, want once per refused request", got)
	}
}

// Cached and Refresh make terminatedOracle the forward path's proof too:
// every Cached is an ask, answered from yes; unknown lists the instances
// it has no answer for (Refresh records them in refreshed).
func (o *terminatedOracle) Cached(iid string) (bool, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.asked = append(o.asked, iid)
	if o.unknown[iid] {
		return false, false
	}
	return o.yes[iid], true
}

func (o *terminatedOracle) Refresh(iid string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.refreshed = append(o.refreshed, iid)
}

// The suspect window passes before EC2 confirms (Astra R1): the window's
// end re-reads the lock, which names the dead holder again, and the cache
// would forward there. A holder that failed a forward is asked about on
// that path too, until a forward to it is answered.
func TestFastDeadHolderNamedAgainAfterTheWindow(t *testing.T) {
	oracle := &terminatedOracle{yes: map[string]bool{}}
	s := crashedHolder(t, "fast", true, liveGenLock, oracle)
	at := time.Now()
	s.a.holders.now = func() time.Time { return at }
	if d := s.a.ForwardTarget(context.Background(), s.rt, nil); !d.Refuse {
		t.Fatalf("EC2 says running: %+v, want refused", d)
	}
	at = at.Add(holderSuspectTTL + time.Second)
	if d := s.a.ForwardTarget(context.Background(), s.rt, nil); d.Ref != "b" {
		t.Fatalf("after the window, EC2 says running: %+v, want forwarded to b again", d)
	}
	oracle.mu.Lock()
	oracle.yes["i-b"] = true
	oracle.mu.Unlock()
	if d := s.a.ForwardTarget(context.Background(), s.rt, nil); d.Ref != "" || d.Refuse || d.Unavailable {
		t.Fatalf("b named again and EC2 confirms: %+v, want served here", d)
	}
	// An answer from b ends it: b is alive.
	d := edge.ForwardResult{Outcome: edge.ForwardDone, Status: 200, Ref: "b", Kind: edge.Holder}
	s.a.NoteForward(s.rt.Host, d)
	before := len(oracle.calls())
	if got := s.a.ForwardTarget(context.Background(), s.rt, nil); got.Ref != "b" {
		t.Fatalf("after b answered: %+v, want forwarded to b", got)
	}
	if len(oracle.calls()) != before {
		t.Fatal("a holder that answered was asked about")
	}
}

// A draining survivor, or one its own edges file denies, takes nothing.
func TestFastDeadHolderNotTakenByADeniedBox(t *testing.T) {
	t.Run("draining", func(t *testing.T) {
		oracle := &terminatedOracle{yes: map[string]bool{"i-b": true}}
		s := crashedHolder(t, "fast", true, liveGenLock, oracle)
		s.a.SetDrainingSource(func() bool { return true })
		if d := s.a.ForwardTarget(context.Background(), s.rt, nil); !d.Refuse {
			t.Fatalf("draining: %+v, want refused", d)
		}
	})
	t.Run("local denied", func(t *testing.T) {
		oracle := &terminatedOracle{yes: map[string]bool{"i-b": true}}
		s := crashedHolder(t, "fast", true, liveGenLock, oracle)
		snap := placementSnapshot(time.Now())
		snap.LocalDenied = true
		if d := s.a.ForwardTarget(context.Background(), s.rt, func() boxchoice.WakeSnapshot { return snap }); !d.Refuse {
			t.Fatalf("local denied: %+v, want refused", d)
		}
	})
}

// With nothing cached, the request is refused at once and one describe
// starts in the background: a request never waits on EC2.
func TestFastDeadHolderColdCacheRefreshes(t *testing.T) {
	oracle := &terminatedOracle{yes: map[string]bool{"i-b": true}, unknown: map[string]bool{"i-b": true}}
	s := crashedHolder(t, "fast", true, liveGenLock, oracle)
	if d := s.a.ForwardTarget(context.Background(), s.rt, nil); !d.Refuse {
		t.Fatalf("nothing cached: %+v, want refused", d)
	}
	oracle.mu.Lock()
	refreshed := strings.Join(oracle.refreshed, ",")
	oracle.mu.Unlock()
	if refreshed != "i-b" {
		t.Fatalf("Refresh asked for %q, want i-b", refreshed)
	}
}

// A store blip during the crash: the suspect window's re-read fails, and
// the lock the entry was read from still serves the question.
func TestFastDeadHolderReReadFails(t *testing.T) {
	oracle := &terminatedOracle{yes: map[string]bool{"i-b": true}}
	s := crashedHolder(t, "fast", true, liveGenLock, oracle)
	haFixOf(s.b).fx.FailNext("GET", 500)
	if d := s.a.ForwardTarget(context.Background(), s.rt, nil); d.Ref != "" || d.Refuse || d.Unavailable {
		t.Fatalf("re-read failed, EC2 confirms: %+v, want served here", d)
	}
}
