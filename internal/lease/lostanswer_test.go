package lease_test

// Lock writes that land and whose answer never comes (#2178). The box's own
// lock then names it, and the agent process that lost the answer can prove
// nothing about it later: no acquire here is given a same-box proof, which
// is what the activator answers for a host its process has acquired.

import (
	"bytes"
	"errors"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	leasetest "github.com/carlosframework/platform/internal/lease/locktest"
)

func anyWrite(string, []byte) bool { return true }

func markerWrite(_ string, b []byte) bool { return bytes.Contains(b, []byte("carlos_release")) }

func takeWrite(k string, b []byte) bool { return !markerWrite(k, b) }

// noProof is an eligible box that can prove nothing about its own lock.
func noProof() hafresh.Proofs {
	return hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }}
}

// seedMarker leaves the instance released cleanly by this box at generation 3.
func seedMarker(t *testing.T, fx *leasetest.LockFixture, m hafresh.Marker) {
	t.Helper()
	m.V, m.Box, m.IID, m.Clean = 1, "a", "i-a", true
	body, err := hafresh.MarkerBody(3, m)
	if err != nil {
		t.Fatal(err)
	}
	fx.PutLock("instances/h", body)
}

func lockNow(t *testing.T, fx *leasetest.LockFixture) hafresh.View {
	t.Helper()
	v, err := hafresh.DecodeLock(fx.LockBody("instances/h"), "x")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// afterFirstPut runs do once, when the first PUT has been applied and
// before its answer would be sent.
func afterFirstPut(fx *leasetest.LockFixture, do func()) {
	done := false
	fx.AfterWrite(func(m, _ string) {
		if m == http.MethodPut && !done {
			done = true
			do()
		}
	})
}

// The take lands, its answer is lost, and the SDK's own retry is refused by
// the lock the take wrote. Read back, it is what was sent: the take won.
func TestATakeWhoseAnswerIsLostIsWon(t *testing.T) {
	for name, opts := range map[string]lease.AcquireOptions{"root": {}, "generations": genOn} {
		t.Run(name, func(t *testing.T) {
			haBox(t)
			fx := leasetest.NewLockFixture(t)
			seedMarker(t, fx, hafresh.Marker{TXID: 7})
			fx.LoseNextAnswer(anyWrite)
			h, err := lease.AcquireHAOptsForTest(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof(), lease.LeaseTTL, opts)
			if err != nil {
				t.Fatalf("the take landed and the acquire failed: %v", err)
			}
			if v := h.View(); v.Lock.Release == nil || !v.Lock.Release.Clean || h.LockGeneration() != 4 {
				t.Fatalf("view %+v at generation %d, want the clean marker the take was over", v, h.LockGeneration())
			}
			if (h.GenName() != "") != opts.GenerationsOn {
				t.Fatalf("generation name %q", h.GenName())
			}
			want := []string{"GET instances/h/lock.json", "PUT instances/h/lock.json", "PUT instances/h/lock.json", "GET instances/h/lock.json"}
			if r := fx.Requests(); !slices.Equal(r, want) {
				t.Fatalf("requests %v", r)
			}
			if err := h.Release(ctx); err != nil {
				t.Fatal(err)
			}
			if v := lockNow(t, fx); v.Lock.Release == nil || v.Lock.Generation != 4 {
				t.Fatalf("not released through its own ETag: %+v", v)
			}
			if n := len(lease.PendingObligations()); n != 0 {
				t.Fatalf("%d obligations", n)
			}
		})
	}
}

// The original deadline still counts: a take found to have won after it is
// released, never held.
func TestATakeFoundWonTooLateIsReleased(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	seedMarker(t, fx, hafresh.Marker{})
	fx.LoseNextAnswer(anyWrite)
	delayPutAck(t, fx, 1200*time.Millisecond)
	if h, err := lease.AcquireHATTL(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof(), time.Second); err == nil {
		h.Release(ctx)
		t.Fatal("a take past its deadline was held")
	}
	if v := lockNow(t, fx); v.Lock.Release == nil || v.Lock.Release.Clean || !v.Lock.Release.Settled {
		t.Fatalf("not released: %+v", v)
	}
}

// The take lands and nothing answers any more, so the acquire cannot know.
// It fails, and the next wake of the same agent process gets the instance
// at once: the lock was its own write, and nothing ever ran under it.
func TestATakeThatMayHaveLandedIsReleasedByTheNextWake(t *testing.T) {
	for name, opts := range map[string]lease.AcquireOptions{"root": {}, "generations": genOn} {
		t.Run(name, func(t *testing.T) {
			haBox(t)
			fx := leasetest.NewLockFixture(t)
			seedMarker(t, fx, hafresh.Marker{TXID: 7, Gen: opts.GenerationsOn})
			fx.LoseNextAnswer(anyWrite)
			afterFirstPut(fx, func() {
				fx.FailNextMatching(http.MethodPut, http.StatusForbidden, takeWrite)
				fx.FailNextMatching(http.MethodGet, http.StatusForbidden, anyWrite)
			})
			base := hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1"}
			if _, err := lease.AcquireHAOptsForTest(ctx, fx.Bucket, "instances/h", "", base, noProof(), lease.LeaseTTL, opts); err == nil {
				t.Fatal("held a lease on an answer that never came")
			}
			if v := lockNow(t, fx); v.Lock.Release != nil || v.Lock.Generation != 4 {
				t.Fatalf("the take did not land: %+v", v)
			}
			h, err := lease.AcquireHAOptsForTest(ctx, fx.Bucket, "instances/h", "", base, noProof(), lease.LeaseTTL, opts)
			if err != nil {
				t.Fatalf("the same process cannot wake it again: %v", err)
			}
			defer h.Release(ctx)
			m := h.View().Lock.Release
			if m == nil || m.Clean || !m.Settled || m.Box != "a" || m.Lifetime != "L1" || m.Gen != opts.GenerationsOn {
				t.Fatalf("took over %+v, want this box's settled marker", h.View())
			}
			if opts.GenerationsOn && h.View().TakeBound() != 7 {
				t.Fatalf("bound %d, want the clean marker's 7", h.View().TakeBound())
			}
			if n := len(lease.PendingObligations()); n != 0 {
				t.Fatalf("%d obligations", n)
			}
		})
	}
}

// Without a wake, the agent's own retry releases it, for the other boxes.
func TestATakeThatMayHaveLandedIsReleasedByTheRetry(t *testing.T) {
	dir := haBox(t)
	fx := leasetest.NewLockFixture(t)
	fx.LoseNextAnswer(anyWrite) // a first wake: a create
	afterFirstPut(fx, func() {
		fx.FailNextMatching(http.MethodPut, http.StatusForbidden, takeWrite)
		fx.FailNextMatching(http.MethodGet, http.StatusForbidden, anyWrite)
	})
	if _, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof()); err == nil {
		t.Fatal("held")
	}
	if f := dirFiles(t, dir); len(f) != 0 {
		t.Fatalf("on disk: %v; an earlier release could not read it", f)
	}
	defer lease.SetOwedClockForTest(func() time.Time { return time.Now().Add(2 * time.Minute) })()
	if err := lease.RetryPending(ctx); err != nil {
		t.Fatal(err)
	}
	if v := lockNow(t, fx); v.Lock.Release == nil || !v.Lock.Release.Settled || v.Lock.Generation != 1 {
		t.Fatalf("not released: %+v", v)
	}
	if n := len(lease.PendingObligations()); n != 0 {
		t.Fatalf("%d obligations", n)
	}
}

// A take that never landed changes nothing: the next wake takes over the
// marker that is there, still clean, and the doubt ends by itself.
func TestATakeThatNeverLandedLeavesTheLock(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	seedMarker(t, fx, hafresh.Marker{TXID: 7})
	before := fx.LockBody("instances/h")
	fx.FailNext(http.MethodPut, http.StatusForbidden)
	if _, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof()); err == nil {
		t.Fatal("held")
	}
	now := time.Now()
	clock := now
	defer lease.SetOwedClockForTest(func() time.Time { return clock })()
	if n := len(lease.PendingObligations()); n != 1 {
		t.Fatalf("%d obligations: the write can still arrive", n)
	}
	clock = now.Add(time.Minute + time.Second)
	if err := lease.RetryPending(ctx); err != nil || len(lease.PendingObligations()) != 1 {
		t.Fatalf("given up while the write can still arrive: %v", err)
	}
	clock = now.Add(30 * time.Minute) // S3 can still admit it from a box whose clock is fast
	if err := lease.RetryPending(ctx); err != nil || len(lease.PendingObligations()) != 1 {
		t.Fatalf("given up while the write can still arrive: %v", err)
	}
	clock = now.Add(time.Hour)
	if err := lease.RetryPending(ctx); err != nil || len(lease.PendingObligations()) != 0 {
		t.Fatalf("still in doubt: %v, %d", err, len(lease.PendingObligations()))
	}
	if !bytes.Equal(fx.LockBody("instances/h"), before) {
		t.Fatalf("the lock changed: %s", fx.LockBody("instances/h"))
	}
}

// The take arrives after the acquire has given up and read the old lock.
func TestATakeThatLandsAfterTheAcquireGaveUp(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	seedMarker(t, fx, hafresh.Marker{TXID: 7})
	var sent []byte
	fx.FailNextMatching(http.MethodPut, http.StatusForbidden, func(_ string, b []byte) bool {
		sent = bytes.Clone(b)
		return true
	})
	if _, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof()); err == nil {
		t.Fatal("held")
	}
	fx.PutLock("instances/h", sent)
	h, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof())
	if err != nil {
		t.Fatalf("the same process cannot wake it again: %v", err)
	}
	defer h.Release(ctx)
	if m := h.View().Lock.Release; m == nil || m.Clean || !m.Settled {
		t.Fatalf("took over %+v", h.View())
	}
}

// In an outage one wake follows another, so several takes can be in doubt
// over the same lock. Whichever lands is known.
func TestTheEarlierOfTwoTakesInDoubtLands(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	seedMarker(t, fx, hafresh.Marker{TXID: 7})
	var sent [][]byte
	for range 3 {
		fx.FailNextMatching(http.MethodPut, http.StatusForbidden, func(_ string, b []byte) bool {
			sent = append(sent, bytes.Clone(b))
			return true
		})
		if _, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof()); err == nil {
			t.Fatal("held")
		}
	}
	fx.PutLock("instances/h", sent[0])
	h, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof())
	if err != nil {
		t.Fatalf("the same process cannot wake it again: %v", err)
	}
	h.Release(ctx)
}

// The read that would end the doubt is judged by when it was asked: the take
// can land while a slow answer is on its way.
func TestATakeThatLandsWhileTheLastReadAnswers(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	seedMarker(t, fx, hafresh.Marker{TXID: 7})
	var sent []byte
	fx.FailNextMatching(http.MethodPut, http.StatusForbidden, func(_ string, b []byte) bool {
		sent = bytes.Clone(b)
		return true
	})
	var clock atomic.Int64
	now := time.Now()
	defer lease.SetOwedClockForTest(func() time.Time { return now.Add(time.Duration(clock.Load())) })()
	if _, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof()); err == nil {
		t.Fatal("held")
	}
	clock.Store(int64(34 * time.Minute))
	fx.FailNextMatching(http.MethodGet, http.StatusForbidden, func(string, []byte) bool {
		clock.Store(int64(36 * time.Minute)) // asked at 34, answered at 36
		return false
	})
	if err := lease.RetryPending(ctx); err != nil {
		t.Fatal(err)
	}
	fx.PutLock("instances/h", sent)
	h, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof())
	if err != nil {
		t.Fatalf("forgotten: the same process cannot wake it again: %v", err)
	}
	h.Release(ctx)
}

// Takes in doubt over one lock can differ: a wake in generations mode, then
// an acquire without it. The one that lands is released as itself, with its
// own generation format and bound.
func TestATakeInDoubtIsReleasedWithItsOwnMarker(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	seedMarker(t, fx, hafresh.Marker{TXID: 7})
	var sent [][]byte
	for _, opts := range []lease.AcquireOptions{genOn, {}} {
		fx.FailNextMatching(http.MethodPut, http.StatusForbidden, func(_ string, b []byte) bool {
			sent = append(sent, bytes.Clone(b))
			return true
		})
		if _, err := lease.AcquireHAOptsForTest(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof(), lease.LeaseTTL, opts); err == nil {
			t.Fatal("held")
		}
	}
	fx.PutLock("instances/h", sent[0])
	h, err := lease.AcquireHAOptsForTest(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof(), lease.LeaseTTL, genOn)
	if err != nil {
		t.Fatalf("the same process cannot wake it again: %v", err)
	}
	defer h.Release(ctx)
	if m := h.View().Lock.Release; m == nil || !m.Gen || h.View().TakeBound() != 7 {
		t.Fatalf("took over %+v with bound %d, want a generations marker bound to 7", m, h.View().TakeBound())
	}
}

// One acquire can write more than once over the same lock: a write refused
// with that lock still in place, then another. Either can arrive later.
func TestTheEarlierWriteOfOneAcquireLands(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	seedMarker(t, fx, hafresh.Marker{TXID: 7})
	var sent [][]byte
	keep := func(_ string, b []byte) bool {
		sent = append(sent, bytes.Clone(b))
		return true
	}
	fx.FailNextMatching(http.MethodPut, http.StatusPreconditionFailed, keep)
	fx.FailNextMatching(http.MethodPut, http.StatusForbidden, keep)
	if _, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof()); err == nil {
		t.Fatal("held")
	}
	if len(sent) != 2 || bytes.Equal(sent[0], sent[1]) {
		t.Fatalf("fixture: %d writes", len(sent))
	}
	fx.PutLock("instances/h", sent[0])
	h, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof())
	if err != nil {
		t.Fatalf("the same process cannot wake it again: %v", err)
	}
	h.Release(ctx)
}

// However many takes fail while the store does not answer, the oldest that
// can still land is known.
func TestTheOldestOfVeryManyTakesInDoubtLands(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	seedMarker(t, fx, hafresh.Marker{TXID: 7})
	var first []byte
	for range 1100 {
		fx.FailNextMatching(http.MethodPut, http.StatusForbidden, func(_ string, b []byte) bool {
			if first == nil {
				first = bytes.Clone(b)
			}
			return true
		})
		if _, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof()); err == nil {
			t.Fatal("held")
		}
	}
	fx.PutLock("instances/h", first)
	h, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof())
	if err != nil {
		t.Fatalf("the same process cannot wake it again: %v", err)
	}
	h.Release(ctx)
}

// A wake that wins ends the doubt about the takes before it: nothing is
// left for a drain to wait on.
func TestAWakeEndsTheDoubtAboutEarlierTakes(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	seedMarker(t, fx, hafresh.Marker{TXID: 7})
	fx.FailNext(http.MethodPut, http.StatusForbidden)
	if _, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof()); err == nil {
		t.Fatal("held")
	}
	h, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof())
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release(ctx)
	if n := len(lease.PendingObligations()); n != 0 {
		t.Fatalf("%d obligations under a held lease", n)
	}
}

// The take can land between a wake's own look at what it owes and its read
// of the lock. That wake still gets the instance.
func TestATakeThatLandsDuringTheNextWake(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	seedMarker(t, fx, hafresh.Marker{TXID: 7})
	var sent []byte
	fx.FailNextMatching(http.MethodPut, http.StatusForbidden, func(_ string, b []byte) bool {
		sent = bytes.Clone(b)
		return true
	})
	if _, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof()); err == nil {
		t.Fatal("held")
	}
	reads := 0
	fx.BeforeRead(func(string) {
		if reads++; reads == 2 { // the settle's read is over, the wake's own is not answered
			fx.PutLock("instances/h", sent)
		}
	})
	h, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof())
	if err != nil {
		t.Fatalf("refused by its own unused take: %v", err)
	}
	defer h.Release(ctx)
	if m := h.View().Lock.Release; m == nil || m.Clean || !m.Settled {
		t.Fatalf("took over %+v, want the late take's marker", h.View())
	}
}

// The same for a scheduled wake. Its own check never sees the unused take:
// it would put the work off until that take expires.
func TestAScheduledWakeNeverSeesItsOwnUnusedTake(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	seedMarker(t, fx, hafresh.Marker{TXID: 7})
	var sent []byte
	fx.FailNextMatching(http.MethodPut, http.StatusForbidden, func(_ string, b []byte) bool {
		sent = bytes.Clone(b)
		return true
	})
	if _, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof()); err == nil {
		t.Fatal("held")
	}
	reads := 0
	fx.BeforeRead(func(string) {
		if reads++; reads == 2 {
			fx.PutLock("instances/h", sent)
		}
	})
	putOff := errors.New("put off")
	h, err := lease.AcquireHAForDuty(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof(), func(v hafresh.View) error {
		if v.Lock.Release == nil {
			return putOff
		}
		return nil
	})
	if err != nil {
		t.Fatalf("a scheduled wake met its own unused take: %v", err)
	}
	h.Release(ctx)
}

// A box that can prove its own lock is unused takes over it at once. When
// that lock is a take in doubt which has just landed, and the new take
// fails too, the landed one is still released.
func TestATakeOverALandedTakeDoesNotForgetIt(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	seedMarker(t, fx, hafresh.Marker{TXID: 7})
	var sent []byte
	fx.FailNextMatching(http.MethodPut, http.StatusForbidden, func(_ string, b []byte) bool {
		sent = bytes.Clone(b)
		return true
	})
	if _, err := lease.AcquireHAOptsForTest(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof(), lease.LeaseTTL, genOn); err == nil {
		t.Fatal("held")
	}
	reads := 0
	fx.BeforeRead(func(string) {
		if reads++; reads == 2 {
			fx.PutLock("instances/h", sent)
		}
	})
	fx.FailNextMatching(http.MethodPut, http.StatusForbidden, takeWrite)
	p := noProof()
	p.GenerationsFast = true
	p.SameBoxEmpty = func() (bool, error) { return true, nil }
	if _, err := lease.AcquireHAOptsForTest(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, p, lease.LeaseTTL, genOn); err == nil {
		t.Fatal("held")
	}
	if v := lockNow(t, fx); v.Lock.Release == nil {
		t.Fatalf("the landed take is not released: %+v", v.Lock)
	}
}

// Another box's lock is never taken for a lost answer.
func TestALostAnswerNeverClaimsAnotherBoxsLock(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	seedMarker(t, fx, hafresh.Marker{TXID: 7})
	other := leaseBody(hafresh.OwnerFor(hafresh.Self{Ref: "b", IID: "i-b"}, 1, true), time.Now().Add(time.Hour))
	fx.FailNext(http.MethodPut, http.StatusForbidden)
	if _, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof()); err == nil {
		t.Fatal("held")
	}
	fx.PutLock("instances/h", other)
	if _, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof()); err == nil {
		t.Fatal("took another box's lock")
	}
	if !bytes.Equal(fx.LockBody("instances/h"), other) || len(lease.PendingObligations()) != 0 {
		t.Fatalf("lock %s, %d obligations", fx.LockBody("instances/h"), len(lease.PendingObligations()))
	}
}

// heldForRenewals is an HA lease that renews every second.
func heldForRenewals(t *testing.T, fx *leasetest.LockFixture) *lease.Held {
	t.Helper()
	h, err := lease.AcquireHATTL(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1, Box: "a", IID: "i-a"}, noProof(), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// renewedPast waits until h's own deadline has moved past at, which only a
// renewal h knows to have won does, and returns it.
func renewedPast(t *testing.T, h *lease.Held, at time.Time) time.Time {
	t.Helper()
	timeout := time.After(20 * time.Second)
	for {
		if until, err := h.SafeUntil(); err == nil && until.After(at) {
			return until
		}
		select {
		case <-h.Lost():
			t.Fatalf("the lease was given up: %v", h.Err())
		case <-timeout:
			t.Fatal("no renewal")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// A renewal whose answer is lost, found stored within its own deadline, is
// a renewal: the lease goes on, and the next one is conditional on the ETag
// it wrote.
func TestARenewalWhoseAnswerIsLostGoesOn(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	reads := func() int {
		n := 0
		for _, r := range fx.Requests() {
			if r == "GET instances/h/lock.json" {
				n++
			}
		}
		return n
	}
	// Armed before the take is answered, so before anything renews: the
	// first renewal is the one whose answer is lost.
	var before int
	afterFirstPut(fx, func() {
		before = reads()
		fx.LoseNextAnswer(anyWrite)
	})
	h := heldForRenewals(t, fx)
	until, err := h.SafeUntil()
	if err != nil {
		t.Fatal(err)
	}
	until = renewedPast(t, h, until)
	if n := reads() - before; n != 1 {
		t.Fatalf("%d reads of the lock, want the one that found the renewal", n)
	}
	renewedPast(t, h, until)
	if n := reads() - before; n != 1 {
		t.Fatalf("%d reads of the lock: the next renewal did not go through on the ETag found", n)
	}
	if err := h.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if v := lockNow(t, fx); v.Lock.Release == nil {
		t.Fatalf("not released: %+v", v)
	}
}

// loseRenewal is a held lease whose renewal landed and could not be read
// back: the lease is given up on the ETag before it.
func loseRenewal(t *testing.T, fx *leasetest.LockFixture) *lease.Held {
	t.Helper()
	h := heldForRenewals(t, fx)
	afterFirstPut(fx, func() { fx.FailNextMatching(http.MethodGet, http.StatusForbidden, anyWrite) })
	fx.LoseNextAnswer(anyWrite)
	select {
	case <-h.Lost():
	case <-time.After(20 * time.Second):
		t.Fatal("not given up")
	}
	return h
}

// The release then meets a lock that is not the one it holds the ETag of,
// but is its own renewal, and releases that.
func TestTheReleaseAfterALostRenewalReleasesIt(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	h := loseRenewal(t, fx)
	if err := h.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if v := lockNow(t, fx); v.Lock.Release == nil || !v.Lock.Release.Settled {
		t.Fatalf("the renewed lock was left held: %+v", v)
	}
	h2, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof())
	if err != nil {
		t.Fatalf("the same process cannot wake it again: %v", err)
	}
	h2.Release(ctx)
}

// A release that cannot reach the store either owes its marker, and what
// it owes still knows the renewal after an agent restart.
func TestTheOwedReleaseOfALostRenewalSurvivesARestart(t *testing.T) {
	dir := haBox(t)
	fx := leasetest.NewLockFixture(t)
	h := loseRenewal(t, fx)
	fx.FailNextMatching(http.MethodPut, http.StatusForbidden, markerWrite)
	if err := h.Release(ctx); err == nil || len(dirFiles(t, dir)) != 1 {
		t.Fatalf("not owed: %v", err)
	}
	if err := lease.RestartObligationsForTest(dir); err != nil {
		t.Fatal(err)
	}
	h2, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, noProof())
	if err != nil {
		t.Fatalf("the restarted agent cannot wake it: %v", err)
	}
	defer h2.Release(ctx)
	if m := h2.View().Lock.Release; m == nil || m.Box != "a" || len(dirFiles(t, dir)) != 0 {
		t.Fatalf("took over %+v", h2.View())
	}
}
