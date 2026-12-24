package edge

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/carlosframework/platform/internal/imagewire/imagewiretest"
)

// Admission of image jobs (edge image resize plan 1, Task 9), under synctest's
// fake clock but for the one that runs real jobs. Not acceptance: the workers
// are counts.

// imgUnits is a fake systemd: the number of carlos-image@ units it reports.
type imgUnits struct {
	n      atomic.Int64
	fails  atomic.Bool
	counts atomic.Int64
}

func (u *imgUnits) count(context.Context) (int, error) {
	u.counts.Add(1)
	if u.fails.Load() {
		return 0, errors.New("systemctl: timed out")
	}
	return int(u.n.Load()), nil
}

// readyAdmission is an admission whose starting drain is over. Call it, and
// everything after it, inside synctest.Test.
func readyAdmission(t *testing.T, slots int) (*imageAdmission, *imgUnits) {
	t.Helper()
	return ratedAdmission(t, slots, ImageRates{})
}

// ratedAdmission is readyAdmission on a box that sets its own rates.
func ratedAdmission(t *testing.T, slots int, rates ImageRates) (*imageAdmission, *imgUnits) {
	t.Helper()
	u := &imgUnits{}
	a := newImageAdmission(slots, rates, time.Now, u.count)
	t.Cleanup(func() { u.endDrain(a) })
	synctest.Wait()
	return a, u
}

// endDrain reports no worker until a has drained: synctest wants every
// goroutine gone, and nothing else ends a drain.
func (u *imgUnits) endDrain(a *imageAdmission) {
	u.n.Store(0)
	u.fails.Store(false)
	for a.isDraining() {
		imgPass(imageDrainPoll)
	}
}

// imgPass moves the bubble's clock on by d and lets what that started settle.
// Nothing really waits.
func imgPass(d time.Duration) {
	<-time.After(d)
	synctest.Wait()
}

// imgTake takes a slot that must come at once.
func imgTake(t *testing.T, a *imageAdmission, app string, signed bool) func(bool) {
	t.Helper()
	start := time.Now()
	release, ok := a.acquire(context.Background(), app, signed)
	if !ok || time.Since(start) != 0 {
		t.Fatalf("acquire(%s) = %v after %v, want a slot at once", app, ok, time.Since(start))
	}
	return release
}

// imgRefused requires acquire to say busy at once.
func imgRefused(t *testing.T, a *imageAdmission, app string, signed bool) {
	t.Helper()
	start := time.Now()
	if _, ok := a.acquire(context.Background(), app, signed); ok || time.Since(start) != 0 {
		t.Fatalf("acquire(%s) = %v after %v, want busy at once", app, ok, time.Since(start))
	}
}

// imgWaiting is one acquire running on its own goroutine.
type imgWaiting struct {
	done    chan struct{}
	release func(bool)
	ok      bool
}

// imgWait starts an acquire and returns once it is waiting or has answered.
func imgWait(t *testing.T, ctx context.Context, a *imageAdmission, app string, signed bool) *imgWaiting {
	w := &imgWaiting{done: make(chan struct{})}
	go func() {
		defer close(w.done)
		w.release, w.ok = a.acquire(ctx, app, signed)
	}()
	t.Cleanup(func() { <-w.done }) // synctest wants every goroutine gone
	synctest.Wait()
	return w
}

func (w *imgWaiting) answered() bool {
	synctest.Wait()
	select {
	case <-w.done:
		return true
	default:
		return false
	}
}

func (w *imgWaiting) has() bool { return w.answered() && w.ok }

func TestSlotsNeverExceeded(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const slots = 3
		a, _ := readyAdmission(t, slots)
		var running, most, done atomic.Int64
		var wg sync.WaitGroup
		for i := range 200 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				// Never After(0): synctest fires a timer already due on the
				// goroutine that reads it, and under -race several at once
				// can crash the race detector (#2048).
				<-time.After(time.Duration(1+i%20) * 100 * time.Millisecond)
				release, ok := a.acquire(context.Background(), fmt.Sprintf("abc/app%d", i%3), i%2 == 0)
				if !ok {
					return
				}
				n := running.Add(1)
				for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
				}
				<-time.After(time.Duration(1+i%7) * 10 * time.Millisecond)
				running.Add(-1)
				done.Add(1)
				release(true)
			}()
		}
		wg.Wait()
		if most.Load() != slots {
			t.Errorf("%d ran at once, want the %d slots used and no more", most.Load(), slots)
		}
		if done.Load() < 50 {
			t.Errorf("only %d of 200 jobs ran; the test is about many", done.Load())
		}
		if got := a.state(); got != "0 in use map[], 0 waiting, draining false" {
			t.Errorf("left %s", got)
		}
	})
}

func TestWaitingNeverExceeds64(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, _ := readyAdmission(t, 1)
		hold := imgTake(t, a, "abc/holder", true)
		var waiting []*imgWaiting
		for i := range imageMaxWaiting {
			w := imgWait(t, context.Background(), a, fmt.Sprintf("abc/app%d", i), true)
			if w.answered() {
				t.Fatalf("waiter %d was answered at once", i+1)
			}
			waiting = append(waiting, w)
		}
		imgRefused(t, a, "abc/last", true)
		// One served makes room for one more.
		hold(true)
		if !waiting[0].has() {
			t.Fatal("the oldest waiter did not get the slot")
		}
		if w := imgWait(t, context.Background(), a, "abc/last", true); w.answered() {
			t.Fatal("refused with 63 waiting")
		}
	})
}

func TestBusyAfterTwoSeconds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, _ := readyAdmission(t, 1)
		hold := imgTake(t, a, "abc/shop", true)
		start := time.Now()
		if _, ok := a.acquire(context.Background(), "abc/blog", true); ok || time.Since(start) != imageSlotWait {
			t.Fatalf("acquire = %v after %v, want busy after %v", ok, time.Since(start), imageSlotWait)
		}
		// Its place went with it: the freed slot is the next one's.
		hold(true)
		imgTake(t, a, "abc/shop", true)(true)
	})
}

// TestAnExpiredWaiterGetsNoSlot: a waiter whose two seconds are up may not
// have left the queue yet when a slot comes free.
func TestAnExpiredWaiterGetsNoSlot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, _ := readyAdmission(t, 2)
		hold := imgTake(t, a, "abc/a", true)
		imgTake(t, a, "abc/b", true)
		late := &imageWaiter{app: "abc/a", signed: true, by: time.Now().Add(imageSlotWait), granted: make(chan struct{})}
		a.mu.Lock()
		a.waiters = append(a.waiters, late)
		a.mu.Unlock()
		imgPass(imageSlotWait)
		next := imgWait(t, context.Background(), a, "abc/b", true)
		hold(true)
		// With late counted as waiting, b would be held to its one slot.
		if late.isGranted() || !next.has() {
			t.Fatalf("the expired waiter has a slot %v, the live one %v; want the live one's", late.isGranted(), next.has())
		}
	})
}

func TestCancelledWaiterLeavesItsPlace(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, _ := readyAdmission(t, 1)
		hold := imgTake(t, a, "abc/shop", true)
		ctx, cancel := context.WithCancel(context.Background())
		w := imgWait(t, ctx, a, "abc/blog", true)
		cancel()
		if !w.answered() || w.ok {
			t.Fatal("a cancelled waiter went on waiting")
		}
		hold(true)
		imgTake(t, a, "abc/shop", true)(true)
		if _, ok := a.acquire(ctx, "abc/blog", true); ok {
			t.Fatal("a cancelled request took a slot")
		}
	})
}

func TestAppCappedAtHalfWhenOthersWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, _ := readyAdmission(t, 4)
		a1, _ := imgTake(t, a, "abc/a", true), imgTake(t, a, "abc/a", true)
		c1, _ := imgTake(t, a, "abc/c", true), imgTake(t, a, "abc/c", true)
		a3 := imgWait(t, context.Background(), a, "abc/a", true) // the oldest waiter
		b := imgWait(t, context.Background(), a, "abc/b", true)
		c1(true) // A holds its two
		if !b.has() || a3.answered() {
			t.Fatalf("the free slot: B has it %v, A's third answered %v; want B's", b.has(), a3.answered())
		}
		// Nobody else waits now, so A may have more than half.
		c2 := imgWait(t, context.Background(), a, "abc/c", true)
		a1(true) // A holds one again, under its half, and is the oldest
		if !a3.has() || c2.answered() {
			t.Fatal("A under its half did not get its turn")
		}
	})
}

// TestAWaiterLeavingLiftsTheCap: A is held to half only by B's waiting, so
// the slot A could not have goes to it when B gives up.
func TestAWaiterLeavingLiftsTheCap(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, _ := readyAdmission(t, 3) // a share is one
		imgTake(t, a, "abc/a", true)
		imgTake(t, a, "abc/b", true)
		c := imgTake(t, a, "abc/c", true)
		ctx, cancel := context.WithCancel(context.Background())
		a2 := imgWait(t, context.Background(), a, "abc/a", true)
		b2 := imgWait(t, ctx, a, "abc/b", true)
		c(true)
		if a2.answered() || b2.answered() {
			t.Fatal("an app went over its half while another waited")
		}
		cancel()
		if !a2.has() {
			t.Fatal("A did not get the free slot once nobody else waited")
		}
	})
}

func TestAppMayUseAllSlotsAlone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, _ := readyAdmission(t, 4)
		for range 4 {
			imgTake(t, a, "abc/shop", true)
		}
		if w := imgWait(t, context.Background(), a, "abc/shop", true); w.answered() {
			t.Fatal("a fifth job was answered with four running")
		}
	})
}

func TestOneSlotBoxStillServesEveryApp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, _ := readyAdmission(t, 1)
		hold := imgTake(t, a, "abc/a", true)
		a2 := imgWait(t, context.Background(), a, "abc/a", true)
		b := imgWait(t, context.Background(), a, "abc/b", true)
		hold(true)
		if !a2.has() || b.answered() {
			t.Fatal("the oldest waiter did not go first")
		}
		a2.release(true)
		if !b.has() {
			t.Fatal("the other app never got the one slot")
		}
	})
}

func TestSignedBeforeUnsignedWithinAnApp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, _ := readyAdmission(t, 1)
		hold := imgTake(t, a, "abc/a", true)
		unsigned := imgWait(t, context.Background(), a, "abc/a", false)
		other := imgWait(t, context.Background(), a, "abc/b", true)
		signed := imgWait(t, context.Background(), a, "abc/a", true)
		hold(true)
		// A's turn, as its unsigned request is the oldest; signed goes first.
		if !signed.has() || unsigned.answered() || other.answered() {
			t.Fatalf("signed %v, unsigned %v, other app %v; want only signed", signed.has(), unsigned.answered(), other.answered())
		}
		signed.release(true)
		if !unsigned.has() || other.answered() {
			t.Fatal("a signed request of one app went before another app's older turn")
		}
		unsigned.release(true)
		if !other.has() {
			t.Fatal("the other app never had its turn")
		}
	})
}

// imgDrainBucket takes tokens until the bucket is empty, and says how many.
func imgDrainBucket(a *imageAdmission, app string, signed bool) int {
	for n := 0; ; n++ {
		release, ok := a.acquire(context.Background(), app, signed)
		if !ok {
			return n
		}
		release(true)
	}
}

func TestUnsignedBucketBurstAndRate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, _ := readyAdmission(t, 1)
		if n := imgDrainBucket(a, "abc/shop", false); n != 10 {
			t.Fatalf("%d unsigned jobs at once, want 10", n)
		}
		imgPass(499 * time.Millisecond)
		imgRefused(t, a, "abc/shop", false)
		imgPass(time.Millisecond)
		imgTake(t, a, "abc/shop", false)(true)
		imgRefused(t, a, "abc/shop", false)
		imgPass(3 * time.Second)
		if n := imgDrainBucket(a, "abc/shop", false); n != 6 {
			t.Fatalf("%d unsigned jobs after 3 s, want 2 a second", n)
		}
		imgPass(time.Hour)
		if n := imgDrainBucket(a, "abc/shop", false); n != 10 {
			t.Fatalf("%d unsigned jobs after an hour, want the burst of 10", n)
		}
	})
}

// TestBucketClockGoingBackAddsNothing: time already counted is not counted
// again when the clock returns to it.
func TestBucketClockGoingBackAddsNothing(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	a := &imageAdmission{now: func() time.Time { return now }, buckets: map[imageBucketKey]*imageBucket{}}
	for a.takeTokenLocked("abc/shop", false) {
	}
	now = now.Add(-time.Second)
	if a.takeTokenLocked("abc/shop", false) {
		t.Fatal("a token from a clock going back")
	}
	now = now.Add(time.Second)
	if a.takeTokenLocked("abc/shop", false) {
		t.Fatal("a token for a second already counted")
	}
	now = now.Add(time.Second)
	if !a.takeTokenLocked("abc/shop", false) {
		t.Fatal("no token after a new second")
	}
}

func TestSignedBucketIndependent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, _ := readyAdmission(t, 1)
		imgDrainBucket(a, "abc/shop", false)
		imgRefused(t, a, "abc/shop", false)
		if n := imgDrainBucket(a, "abc/shop", true); n != 20 {
			t.Fatalf("%d signed jobs with the unsigned bucket empty, want 20", n)
		}
		imgPass(time.Second)
		if n := imgDrainBucket(a, "abc/shop", true); n != 5 {
			t.Fatalf("%d signed jobs after a second, want 5", n)
		}
	})
}

func TestBucketsArePerApp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, _ := readyAdmission(t, 1)
		imgDrainBucket(a, "abc/shop", false)
		if n := imgDrainBucket(a, "abc/blog", false); n != 10 {
			t.Fatalf("%d jobs of another app, want its own 10", n)
		}
		// An app that stopped asking holds nothing once its bucket is full.
		imgPass(time.Hour)
		imgTake(t, a, "abc/third", true)(true)
		if len(a.buckets) != 1 {
			t.Errorf("%d buckets kept, want only the one in use", len(a.buckets))
		}
	})
}

// TestUnprovenExitDrainsUntilZeroUnits (R2 P1-1): job A's worker is not known
// to have exited. Its slot stays held and nothing is admitted, through job B
// finishing properly, until systemd reports no worker at all.
func TestUnprovenExitDrainsUntilZeroUnits(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, u := readyAdmission(t, 2)
		jobA, jobB := imgTake(t, a, "abc/a", true), imgTake(t, a, "abc/b", true)
		waiting := imgWait(t, context.Background(), a, "abc/c", true)
		u.n.Store(1)
		jobA(false)
		imgRefused(t, a, "abc/c", true)
		jobB(true)
		imgPass(1900 * time.Millisecond)
		if waiting.answered() {
			t.Fatal("a job was admitted while a worker was not known to have exited")
		}
		imgRefused(t, a, "abc/c", true)
		if got := a.state(); got != "1 in use map[abc/a:1], 1 waiting, draining true" {
			t.Fatalf("%s, want A's one slot held", got)
		}
		imgPass(10 * time.Second)
		if u.counts.Load() < 20 || a.slotsInUse() != 1 {
			t.Fatalf("after %d counts of one worker: %s, want A's slot held", u.counts.Load(), a.state())
		}
		u.n.Store(0)
		imgPass(imageDrainPoll)
		imgTake(t, a, "abc/a", true)
		imgTake(t, a, "abc/b", true)
	})
}

// TestWaitersSurviveAShortDrain: a request that was waiting when the box
// began to drain is served if the drain ends in its time.
func TestWaitersSurviveAShortDrain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, _ := readyAdmission(t, 1)
		job := imgTake(t, a, "abc/a", true)
		waiting := imgWait(t, context.Background(), a, "abc/b", true)
		job(false)
		if waiting.answered() {
			t.Fatal("answered before the drain ended")
		}
		imgPass(imageDrainPoll)
		if !waiting.has() {
			t.Fatal("not served once the drain ended")
		}
	})
}

// TestMatchingCountNeverReleases: the count equalling what is thought to run
// proves nothing, since it may be another job's worker.
func TestMatchingCountNeverReleases(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, u := readyAdmission(t, 3)
		lost, other := imgTake(t, a, "abc/a", true), imgTake(t, a, "abc/b", true)
		u.n.Store(2)
		lost(false)
		imgPass(2 * imageDrainPoll)
		u.n.Store(1) // one held for B's job, or is it A's?
		imgPass(2 * imageDrainPoll)
		other(true)
		imgPass(4 * imageDrainPoll)
		if got := a.state(); got != "1 in use map[abc/a:1], 0 waiting, draining true" {
			t.Fatalf("%s, want A's slot held", got)
		}
	})
}

// TestAnExitLostDuringACountWaitsForTheNext: systemd's answer says nothing
// about a worker that became uncertain while it was being given.
func TestAnExitLostDuringACountWaitsForTheNext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var second func(bool)
		counts := 0
		a := newImageAdmission(2, ImageRates{}, time.Now, func(context.Context) (int, error) {
			counts++
			if counts == 2 { // the first is the starting drain's
				second(false)
			}
			return 0, nil
		})
		synctest.Wait()
		first := imgTake(t, a, "abc/a", true)
		second = imgTake(t, a, "abc/b", true)
		first(false)
		imgPass(imageDrainPoll)
		if got := a.state(); got != "1 in use map[abc/b:1], 0 waiting, draining true" {
			t.Fatalf("%s, want B's slot still held", got)
		}
		imgPass(imageDrainPoll)
		if got := a.state(); got != "0 in use map[], 0 waiting, draining false" {
			t.Fatalf("%s after the next count", got)
		}
	})
}

// TestAnExitLostJustBeforeACountWaitsForTheNext: systemd may not have
// started that job's worker yet, so a zero then does not speak for it.
func TestAnExitLostJustBeforeACountWaitsForTheNext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, _ := readyAdmission(t, 2)
		first, second := imgTake(t, a, "abc/a", true), imgTake(t, a, "abc/b", true)
		first(false)
		imgPass(imageDrainPoll - time.Millisecond)
		second(false)
		imgPass(time.Millisecond)
		if got := a.state(); got != "1 in use map[abc/b:1], 0 waiting, draining true" {
			t.Fatalf("%s, want B's slot still held", got)
		}
		imgPass(imageDrainPoll)
		if got := a.state(); got != "0 in use map[], 0 waiting, draining false" {
			t.Fatalf("%s after the next count", got)
		}
	})
}

// TestACountThatBeganTooSoonFreesNothing: however late the drain's loop runs,
// a count speaks only for a slot uncertain a whole poll before it began.
func TestACountThatBeganTooSoonFreesNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, _ := readyAdmission(t, 1)
		job := imgTake(t, a, "abc/a", true)
		a.mu.Lock()
		a.draining = true // the test counts, not the loop
		a.mu.Unlock()
		job(false)
		imgPass(imageDrainPoll - 1)
		if a.drainedOnce() || a.slotsInUse() != 1 {
			t.Fatalf("a count begun too soon: %s, want the slot held", a.state())
		}
		imgPass(1)
		if !a.drainedOnce() || a.slotsInUse() != 0 {
			t.Fatalf("a count begun a whole poll later: %s, want the slot free", a.state())
		}
	})
}

func TestUnitsErrorKeepsDraining(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, u := readyAdmission(t, 1)
		u.fails.Store(true) // with a count of 0 beside the error
		imgTake(t, a, "abc/a", true)(false)
		imgPass(time.Minute)
		imgRefused(t, a, "abc/a", true)
		u.fails.Store(false)
		imgPass(imageDrainPoll)
		imgTake(t, a, "abc/a", true)
	})
}

func TestStartsDrainingUntilZero(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		u := &imgUnits{}
		u.n.Store(1) // a previous agent's worker
		a := newImageAdmission(4, ImageRates{}, time.Now, u.count)
		t.Cleanup(func() { u.endDrain(a) })
		imgRefused(t, a, "abc/a", true)
		imgPass(5 * time.Second)
		imgRefused(t, a, "abc/a", true)
		u.n.Store(0)
		imgPass(imageDrainPoll)
		imgTake(t, a, "abc/a", true)
	})
}

func TestReleaseTwiceFreesOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, _ := readyAdmission(t, 2)
		first := imgTake(t, a, "abc/a", true)
		imgTake(t, a, "abc/a", true)
		first(true)
		first(true)
		first(false)
		if got := a.state(); got != "1 in use map[abc/a:1], 0 waiting, draining false" {
			t.Fatalf("%s, want the second job's slot alone", got)
		}
	})
}

// TestJobHandsExitProofToAdmission (R3 P2-3): runImageJob over the stub
// helper, with admission's own release. A worker that exits on the end of
// its input frees the slot; one that ignores it drains the box until systemd
// reports it gone.
func TestJobHandsExitProofToAdmission(t *testing.T) {
	t.Parallel()
	run := func(b imagewiretest.Behaviour) (*imageAdmission, *imgUnits) {
		u := &imgUnits{}
		a := newImageAdmission(1, ImageRates{}, time.Now, u.count)
		t.Cleanup(func() { u.n.Store(0) }) // which ends its drain
		waitUntil(t, "the starting drain to end", func() bool { return !a.isDraining() })
		u.n.Store(1)
		j, ctx := cancelledJob(t, b)
		release, ok := a.acquire(context.Background(), "abc/shop", true)
		if !ok {
			t.Fatal("no slot for the job")
		}
		if _, fill, _, err := (&Edge{}).runImageJob(ctx, j.helper, imagewiretest.Engine, j.src, imgJobOpts, j.class, imgJobVariantKey, j.store, release); err == nil || fill != nil {
			t.Fatalf("the abandoned job answered: fill %v, %v", fill != nil, err)
		}
		return a, u
	}
	a, _ := run(imagewiretest.Stall)
	if a.isDraining() || a.slotsInUse() != 0 {
		t.Errorf("after a proven exit: draining %v, %d in use", a.isDraining(), a.slotsInUse())
	}
	a, u := run(imagewiretest.IgnoreEOF)
	if !a.isDraining() || a.slotsInUse() != 1 {
		t.Errorf("after an unproven exit: draining %v, %d in use, want the slot held", a.isDraining(), a.slotsInUse())
	}
	before := u.counts.Load()
	waitUntil(t, "two more counts", func() bool { return u.counts.Load() >= before+2 })
	if !a.isDraining() || a.slotsInUse() != 1 {
		t.Error("the slot was freed while a worker was reported")
	}
	u.n.Store(0)
	waitUntil(t, "the drain to end", func() bool { return !a.isDraining() })
	if a.slotsInUse() != 0 {
		t.Errorf("%d in use after the drain", a.slotsInUse())
	}
}

// state is the admission in a line.
func (a *imageAdmission) state() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return fmt.Sprintf("%d in use %v, %d waiting, draining %v", a.inUse, a.held, len(a.waiters), a.draining)
}

func (a *imageAdmission) isDraining() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.draining
}

func (a *imageAdmission) slotsInUse() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.inUse
}
