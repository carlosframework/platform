package edge

import (
	"context"
	"log"
	"sync"
	"time"
)

// Admission of image helper jobs (edge image resize spec §9, plan 1 Task 9):
// how many run on this box at once, whose turn is next, and how many a minute
// one app may start.

const (
	// imageMaxWaiting bounds the requests waiting for a slot on the box.
	imageMaxWaiting = 64
	// imageMaxAppWaiting is how many of them may be one app's, whoever else
	// waits, so a box that raises its rates still has places for the others.
	imageMaxAppWaiting = imageMaxWaiting / 2
	// imageSlotWait is how long one waits before it is told busy.
	imageSlotWait = 2 * time.Second

	// imageDrainPoll is how often a draining box counts its workers, and
	// imageUnitsTimeout bounds one count.
	imageDrainPoll    = 500 * time.Millisecond
	imageUnitsTimeout = 5 * time.Second
	// imageDrainLogEvery spaces the log lines about draining.
	imageDrainLogEvery = time.Minute
)

// imageAdmission is the box's one table of image jobs.
//
// The slots bound the workers that may be running, so a slot whose worker is
// not known to have exited (release(false), imageWorker's answer) stays held
// and the box drains: no job is admitted until systemd has reported no
// carlos-image@ unit at all. Only zero says anything. Any other count could
// be another job's worker, so it is never compared with what is held. A new
// admission drains too, so a previous agent's workers are gone before the
// first job.
//
// A process makes one and keeps it: there is no stopping or replacing it. Two
// would each admit jobs to the box's slots, since a job that has its slot but
// no worker yet is in no count (Task 9 review, round 2).
type imageAdmission struct {
	slots int
	rates ImageRates // of each app's buckets
	now   func() time.Time
	// units counts the carlos-image@ units that are active, activating or
	// deactivating.
	units func(context.Context) (int, error)

	mu      sync.Mutex
	held    map[string]int // app -> slots held, the uncertain ones included
	inUse   int            // the sum of held
	waiters []*imageWaiter // oldest first
	buckets map[imageBucketKey]*imageBucket
	swept   time.Time // when full buckets were last dropped

	draining  bool
	uncertain []uncertainSlot // oldest first
	drainLog  time.Time
}

// uncertainSlot is a slot of app held by a worker not known to be gone, since
// at.
type uncertainSlot struct {
	app string
	at  time.Time
}

// imageWaiter is one request waiting for a slot until by. granted is closed,
// under the admission's lock and before by, when it has one.
type imageWaiter struct {
	app     string
	signed  bool
	by      time.Time
	granted chan struct{}
}

type imageBucketKey struct {
	app    string
	signed bool
}

// imageBucket holds tokens as of at.
type imageBucket struct {
	tokens float64
	at     time.Time
}

// newImageAdmission is an admission with slots slots (at least 1) and rates
// for each app's buckets, which starts draining.
func newImageAdmission(slots int, rates ImageRates, now func() time.Time, units func(context.Context) (int, error)) *imageAdmission {
	a := &imageAdmission{slots: max(1, slots), rates: rates, now: now, units: units,
		held: map[string]int{}, buckets: map[imageBucketKey]*imageBucket{}}
	a.draining = true
	go a.drain(0)
	return a
}

// acquire admits one job of app ("account/app"), waiting up to imageSlotWait
// for its turn. ok false is busy: the box is draining, the app's bucket for
// this kind of request is empty, too many requests wait already (on the box
// or of this app), no slot came in time, or ctx ended. The caller calls
// release exactly when the job is over, with whether its worker is known to
// be gone (true when it started none); a second call does nothing.
func (a *imageAdmission) acquire(ctx context.Context, app string, signed bool) (release func(proven bool), ok bool) {
	if ctx.Err() != nil {
		return nil, false
	}
	w := &imageWaiter{app: app, signed: signed, granted: make(chan struct{})}
	a.mu.Lock()
	if a.draining || !a.takeTokenLocked(app, signed) {
		a.mu.Unlock()
		return nil, false
	}
	w.by = a.now().Add(imageSlotWait)
	a.waiters = append(a.waiters, w)
	a.grantLocked()
	if !w.isGranted() && (len(a.waiters) > imageMaxWaiting || a.waitingLocked(app) > imageMaxAppWaiting) {
		a.leaveLocked(w)
		a.mu.Unlock()
		return nil, false
	}
	a.mu.Unlock()

	timer := time.NewTimer(imageSlotWait)
	defer timer.Stop()
	select {
	case <-w.granted:
		return a.releaser(app), true
	case <-timer.C:
	case <-ctx.Done():
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if w.isGranted() { // in the moment before the lock
		if ctx.Err() != nil {
			a.freeLocked(app)
			a.grantLocked()
			return nil, false
		}
		return a.releaser(app), true
	}
	a.leaveLocked(w)
	return nil, false
}

// waitingLocked is how many requests of app wait.
func (a *imageAdmission) waitingLocked(app string) (n int) {
	for _, w := range a.waiters {
		if w.app == app {
			n++
		}
	}
	return n
}

func (w *imageWaiter) isGranted() bool {
	select {
	case <-w.granted:
		return true
	default:
		return false
	}
}

// leaveLocked takes w out of the queue. Its app may have been all that held
// another app to its share, so the others are looked at again.
func (a *imageAdmission) leaveLocked(w *imageWaiter) {
	for i, x := range a.waiters {
		if x == w {
			a.waiters = append(a.waiters[:i], a.waiters[i+1:]...)
			break
		}
	}
	a.grantLocked()
}

// releaser is the release of one slot of app.
func (a *imageAdmission) releaser(app string) func(bool) {
	var once sync.Once
	return func(proven bool) {
		once.Do(func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			if proven {
				a.freeLocked(app)
				a.grantLocked()
				return
			}
			a.uncertain = append(a.uncertain, uncertainSlot{app: app, at: a.now()})
			if !a.draining {
				a.draining = true
				go a.drain(imageDrainPoll)
			}
		})
	}
}

func (a *imageAdmission) freeLocked(app string) {
	a.inUse--
	if a.held[app]--; a.held[app] <= 0 {
		delete(a.held, app)
	}
}

// grantLocked gives every free slot that has an eligible waiter to the
// oldest one. A draining box grants nothing; those already waiting keep
// their place until their time is up. One whose time is up but has not left
// yet is dropped first, so it neither gets a slot nor counts as waiting.
func (a *imageAdmission) grantLocked() {
	now, expired := a.now(), 0 // all wait equally long, so the expired lead
	for expired < len(a.waiters) && !now.Before(a.waiters[expired].by) {
		expired++
	}
	a.waiters = a.waiters[expired:]
	for !a.draining && a.inUse < a.slots {
		i := a.nextLocked()
		if i < 0 {
			return
		}
		w := a.waiters[i]
		a.waiters = append(a.waiters[:i], a.waiters[i+1:]...)
		a.held[w.app]++
		a.inUse++
		close(w.granted)
	}
}

// nextLocked is the waiter whose turn it is, -1 for none. The app of the
// oldest eligible waiter goes next, and within the app a signed request goes
// before an unsigned one. An app may hold every slot while no other app
// waits, else half of them (at least one).
func (a *imageAdmission) nextLocked() int {
	others := false // more than one app waits
	for _, w := range a.waiters {
		others = others || w.app != a.waiters[0].app
	}
	share := a.slots
	if others {
		share = max(1, a.slots/2)
	}
	first := -1
	for i, w := range a.waiters {
		switch {
		case first < 0 && a.held[w.app] < share:
			first = i
			if w.signed {
				return i
			}
		case first >= 0 && w.app == a.waiters[first].app && w.signed:
			return i
		}
	}
	return first
}

// takeTokenLocked takes one token from the app's bucket for its kind of
// request, or reports that there is none.
func (a *imageAdmission) takeTokenLocked(app string, signed bool) bool {
	rate, burst := a.rates.limits(signed)
	now := a.now()
	a.sweepBucketsLocked(now)
	k := imageBucketKey{app: app, signed: signed}
	b := a.buckets[k]
	if b == nil {
		b = &imageBucket{tokens: burst, at: now}
		a.buckets[k] = b
	}
	if now.After(b.at) { // a clock that went back adds nothing, now or later
		b.tokens = min(burst, b.tokens+rate*now.Sub(b.at).Seconds())
		b.at = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// sweepBucketsLocked drops, once a minute, every bucket that has refilled: a
// full bucket is what a new one is, so an app that stopped asking holds
// nothing.
func (a *imageAdmission) sweepBucketsLocked(now time.Time) {
	if now.Sub(a.swept) < time.Minute {
		return
	}
	a.swept = now
	for k, b := range a.buckets {
		if rate, burst := a.rates.limits(k.signed); b.tokens+rate*now.Sub(b.at).Seconds() >= burst {
			delete(a.buckets, k)
		}
	}
}

// drain counts the workers, first after wait and then every imageDrainPoll,
// until a count of zero has covered every uncertain slot. One runs at a time:
// whoever sets draining starts it, and it alone clears it.
func (a *imageAdmission) drain(wait time.Duration) {
	for timer := time.NewTimer(wait); ; timer.Reset(imageDrainPoll) {
		<-timer.C
		if a.drainedOnce() {
			return
		}
	}
}

// drainedOnce is one count. Zero frees the slots that had been uncertain a
// whole imageDrainPoll when it began, as their workers are gone. A job given
// up later than that may have left systemd a connection it has not started a
// worker for yet, so its slot waits for a later count. done is true when none
// is left, which ends the drain.
func (a *imageAdmission) drainedOnce() (done bool) {
	began := a.now()
	ctx, cancel := context.WithTimeout(context.Background(), imageUnitsTimeout)
	n, err := a.units(ctx)
	cancel()
	if err != nil || n != 0 {
		a.logDraining(n, err)
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for len(a.uncertain) > 0 && began.Sub(a.uncertain[0].at) >= imageDrainPoll {
		a.freeLocked(a.uncertain[0].app)
		a.uncertain = a.uncertain[1:]
	}
	if len(a.uncertain) > 0 {
		return false
	}
	a.draining = false
	a.grantLocked()
	return true
}

// logDraining says, once a minute, why a draining box has not finished. It
// logs outside the lock.
func (a *imageAdmission) logDraining(n int, err error) {
	a.mu.Lock()
	now, held := a.now(), len(a.uncertain)
	due := now.Sub(a.drainLog) >= imageDrainLogEvery
	if due {
		a.drainLog = now
	}
	a.mu.Unlock()
	if due {
		log.Printf("edge: image resizing waits for this box's image workers to exit (%d running, %d slots held, count error: %v); new sizes answer busy", n, held, err)
	}
}
