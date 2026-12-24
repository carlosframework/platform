package offlinerun

import (
	"context"
	"errors"
	"sync"
	"time"
)

// The loop behind `carlos move offline run` (plan §3): read status, Decide,
// perform at most one action, sleep, again. Step is one tick and Run the
// loop. Neither prints anything: what the operator reads is the Watcher's.

// DefaultPoll is the gap between ticks.
const DefaultPoll = 2 * time.Second

// DefaultBackoff is the gap after the rate limit answered (a 429), on a
// status read or a POST.
const DefaultBackoff = 5 * DefaultPoll

// DefaultFirstReads is how many status reads in a row may fail, before any
// view was read, until the run gives up (the rate limit's do not count).
const DefaultFirstReads = 5

// ReasonStoppedWatching ends a run the operator stopped with Ctrl-C (the
// second before open, the first after it). The move itself goes on.
const ReasonStoppedWatching = "stopped-watching"

// ErrStatusRefused is a status read the console refused for good: it will
// not answer this run again (its token is no longer let in, or the console
// does not know the host). Doors wrap it; Run ends the run with ExitError
// and ReasonStatusRefused, since nothing can be decided without a view.
var ErrStatusRefused = errors.New("the console refused the status read")

// ErrNoStatus is a status read that got no view and may yet: Run asks
// again after the poll. ErrStatusLimited is one the rate limit answered:
// Run asks again after the back-off. Doors wrap them; any other error a
// Doors' Status returns is taken as ErrNoStatus.
var (
	ErrNoStatus      = errors.New("no status view")
	ErrStatusLimited = errors.New("the rate limit answered the status read")
)

// ErrInterrupted is a status read a Ctrl-C ended (the Doors read on a
// context from Interrupts.Bind). Doors wrap it; Run reads again.
var ErrInterrupted = errors.New("a Ctrl-C ended the status read")

// ReasonStatusRefused ends a run on ErrStatusRefused (exit 1).
const ReasonStatusRefused = "status-refused"

// ReasonNothingSent ends a run stopped with Ctrl-C before it sent anything
// (exit 4): no move was staged.
const ReasonNothingSent = "nothing-sent"

// Answer is how a door answered one POST.
type Answer struct {
	// Accepted is a 2xx.
	Accepted bool
	// Refused: the console refused it (a 4xx, nothing written). It is
	// taken at its word (Memory.Refused). With neither flag no answer
	// arrived, or none that could be read, or a 5xx: the write may or may
	// not have happened, and the next status read says which. Neither case
	// is ever sent again blindly.
	Refused bool
	// Limited: the rate limit answered the POST (a 429, before any door),
	// so nothing was written and no door took it. The Doors never send it
	// again themselves: the gate forgets it was decided, and after the
	// back-off the loop reads status and decides afresh.
	Limited bool
	// Sentence is the console's own sentence for a refusal, when the
	// Doors can carry it; "" otherwise.
	Sentence string
	// ID is the move the door's view names, for an accepted POST ("" when
	// the Doors cannot read it). An accepted first stage binds the run to
	// it, so for that stage the Doors set it only when the door says it
	// created that move (the create-only stage's "new" in its reply).
	ID string
}

// Doors are the console's offline move doors, as this run reaches them.
// Post and Nudge carry the id of the move the run is bound to ("" before
// it is bound, for the first stage); the door refuses a different move.
type Doors interface {
	Status(ctx context.Context) (View, error)
	Post(ctx context.Context, verb, id string) Answer
	Nudge(ctx context.Context, id string) Answer
}

// Result is what an action got: the door's Answer for a Post or a Nudge,
// the HTTP status for a Probe (0 when nothing answered).
type Result struct {
	Answer
	Status int
}

// Interrupt is what a Ctrl-C did.
type Interrupt int

const (
	// InterruptAbort is the first Ctrl-C before open: the run aborts the
	// move and follows it through to finish.
	InterruptAbort Interrupt = iota + 1
	// InterruptStop is the second Ctrl-C before open: the run stops
	// watching and the move goes on as it stands.
	InterruptStop
	// InterruptAfterOpen is a Ctrl-C once the move was read open, or its
	// open was accepted: nothing is undone, the run stops watching.
	InterruptAfterOpen
	// InterruptOpenUncertain is a Ctrl-C after an open POST got no
	// answer: it may have committed, so nothing is undone, and it may
	// not have, so the run does not say the instance is served. It stops
	// watching.
	InterruptOpenUncertain
	// InterruptNothingSent is a Ctrl-C before the run sent anything: it
	// stops, and no move was staged.
	InterruptNothingSent
)

// Interrupts counts Ctrl-Cs as they arrive. Add is safe from any
// goroutine (the signal source's); the run takes them after each status
// read, before any POST and between ticks, and a wait or read the Doors
// make on a context from Bind ends when one arrives. A nil *Interrupts has
// none.
type Interrupts struct {
	mu      sync.Mutex
	n       int
	wake    chan struct{}
	next    int
	cancels map[int]context.CancelFunc
}

// NewInterrupts is an empty count.
func NewInterrupts() *Interrupts {
	return &Interrupts{wake: make(chan struct{}, 1), cancels: map[int]context.CancelFunc{}}
}

// Add is one Ctrl-C.
func (i *Interrupts) Add() {
	i.mu.Lock()
	i.n++
	for _, cancel := range i.cancels {
		cancel()
	}
	i.mu.Unlock()
	select {
	case i.wake <- struct{}{}:
	default:
	}
}

// Bind is ctx, ended also by a Ctrl-C (at once when one is pending): for a
// wait, or a status read, the Doors make. A POST is never sent on it, so a
// Ctrl-C never makes a write's outcome unknown. release frees it.
func (i *Interrupts) Bind(ctx context.Context) (context.Context, func()) {
	c, cancel := context.WithCancel(ctx)
	if i == nil {
		return c, cancel
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.n > 0 {
		cancel()
		return c, cancel
	}
	id := i.next
	i.next++
	i.cancels[id] = cancel
	return c, func() {
		i.mu.Lock()
		delete(i.cancels, id)
		i.mu.Unlock()
		cancel()
	}
}

// Wake is signalled after an Add (a hint: the count is the truth).
func (i *Interrupts) Wake() <-chan struct{} {
	if i == nil {
		return nil
	}
	return i.wake
}

// Pending says a Ctrl-C has not been taken yet (for a witness that checks
// nothing is dispatched past one).
func (i *Interrupts) Pending() bool { return i.pending() }

// pending says a Ctrl-C has not been taken yet.
func (i *Interrupts) pending() bool {
	if i == nil {
		return false
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.n > 0
}

// take takes one Ctrl-C, false when none is pending.
func (i *Interrupts) take() bool {
	if i == nil {
		return false
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.n == 0 {
		return false
	}
	i.n--
	return true
}

// Watcher sees the run: each view read, each action before it is performed
// (or withdrawn) and its result after, each Ctrl-C, and each status read
// that got no view.
type Watcher interface {
	Saw(v View)
	// Acting says an action before the gate dispatches it; Withdrawn that
	// the gate did not (a Ctrl-C was pending), so whatever Acting began is
	// ended without it; Acted what a dispatched action got.
	Acting(a Action, m Memory)
	Withdrawn(a Action)
	Acted(a Action, r Result, m Memory)
	Interrupted(i Interrupt, m Memory)
	// Unread: a status read got no view and may yet. limited says the
	// rate limit answered it; down is how long reads have gone without a
	// view since the last one that had one (0 before the first view).
	Unread(limited bool, down time.Duration)
}

// Runner runs one move. Clock is the terminal's monotonic clock; After is
// the loop's timer (time.After); both are seams for tests. Interrupts are
// the operator's Ctrl-Cs (nil for none).
//
// The Runner's loop is the only thing in a run that waits, and its gate
// the only thing that posts: the Doors make one request a call and never
// wait or send again (doors.go). So nothing is sent that was not decided
// from the latest view and passed the gate.
type Runner struct {
	Doors Doors
	Probe func(ctx context.Context) int
	// FromApp says whether the latest probe's answer came from the moved
	// app. Only such an answer ends the pause the run reports (ServedAgo);
	// what counts as answering is Probe's status alone. Nil: every one does.
	FromApp    func() bool
	Policy     Policy
	Clock      func() time.Duration
	After      func(d time.Duration) <-chan time.Time
	Poll       time.Duration
	Backoff    time.Duration // after a rate limit's answer; 5 polls when 0
	FirstReads int           // DefaultFirstReads when 0
	Watch      Watcher
	Interrupts *Interrupts

	// openAccepted: an open POST was accepted. openUncertain: one got no
	// answer (it may have committed). From either on a Ctrl-C never
	// aborts.
	openAccepted, openUncertain bool
	stops                       int
	// owed: the first Ctrl-C before open was taken with no view in hand.
	// What it means waits for the next view (judge).
	owed bool
	// limited: the rate limit answered the POST just dispatched; the next
	// wait is the back-off.
	limited bool
	// answered: the app answered 2xx after the run saw the move open;
	// answeredAt is when it first had, by Clock.
	answered   bool
	answeredAt time.Duration
}

// Step reads status once, decides, and performs at most one action through
// the dispatch gate. done is set when the run ends; err when the status
// could not be read (nothing was decided or sent). A Ctrl-C that arrived
// by then is taken; one that needs a view to be understood waits for it.
func (r *Runner) Step(ctx context.Context, m Memory) (Memory, *Done, error) {
	v, err := r.Doors.Status(ctx)
	if err != nil {
		m, stop := r.takeInterrupts(m, nil)
		if stop != nil {
			return m, stop, nil
		}
		return m, nil, err
	}
	r.Watch.Saw(v)
	m, stop := r.dispatch(ctx, v, m)
	return m, stop, nil
}

// dispatch is the dispatch gate: the one way an action decided from view v
// reaches the doors (TestGateIsTheOnlyWayToPost holds that nothing else in
// this package calls Doors.Post or Doors.Nudge).
//
// Invariant A (Astra branch review round 2, R2-1 and R2-2; round 3, P1): a
// pending pre-open interrupt prevents forward mutation, and the first
// pre-open interrupt on a bound move follows abort through completion.
//
// The gate holds it in one place. It takes every pending Ctrl-C, then
// decides; it says what the action will do (Watch.Acting: every piece of
// output before the request), and only then, with nothing more to write,
// checks for a Ctrl-C once more immediately before dispatch. One pending
// there withdraws the action (Watch.Withdrawn) and the gate goes round
// again: the Ctrl-C is taken (before open the first sets the sticky abort,
// so the same view now decides abort; a second stops watching), and the
// view is decided anew. So no forward POST leaves after a Ctrl-C was
// pending, and an abort once decided is posted until the move reverts.
//
// A dispatch is one request. The Doors do not send it again: when the rate
// limit answers (Answer.Limited) the gate forgets the action was decided
// (the memory stays as it was before Decide), and the loop waits, reads
// status and comes back here, where a Ctrl-C that arrived meanwhile is
// taken first like any other.
func (r *Runner) dispatch(ctx context.Context, v View, m Memory) (Memory, *Done) {
	for {
		var stop *Done
		if m, stop = r.takeInterrupts(m, &v); stop != nil {
			return m, stop
		}
		a, next := Decide(v, r.Policy, m, r.Clock())
		switch a := a.(type) {
		case Done:
			return next, &a
		case Wait:
			return next, nil
		}
		r.Watch.Acting(a, next)
		if r.Interrupts.pending() {
			r.Watch.Withdrawn(a)
			continue
		}
		switch a := a.(type) {
		case Post:
			ans := r.Doors.Post(ctx, a.Verb, next.Bound())
			if ans.Limited {
				r.limited = true
				r.Watch.Acted(a, Result{Answer: ans}, m)
				return m, nil
			}
			m = next
			if !ans.Accepted && ans.Refused {
				m = m.Refused(ans.Sentence)
			}
			if a.Verb == VerbStage && ans.Accepted {
				// Bound to the move this stage created, as its reply
				// names it, never to whatever the next view shows:
				// someone may have staged their own before that read.
				m = m.bindTo(ans.ID)
			}
			if a.Verb == VerbOpen && ans.Accepted {
				r.openAccepted = true
			} else if a.Verb == VerbOpen && !ans.Refused {
				r.openUncertain = true
			}
			r.Watch.Acted(a, Result{Answer: ans}, m)
		case Nudge:
			ans := r.Doors.Nudge(ctx, next.Bound())
			if ans.Limited {
				r.limited = true
				r.Watch.Acted(a, Result{Answer: ans}, m)
				return m, nil
			}
			m = next
			r.Watch.Acted(a, Result{Answer: ans}, m)
		case Probe:
			m = next
			code := r.Probe(ctx)
			ok := code >= 200 && code <= 299
			// Decide probes only from a view that shows the move open.
			if ok && !r.answered && (r.FromApp == nil || r.FromApp()) {
				r.answered, r.answeredAt = true, r.Clock()
			}
			m = m.Probed(ok)
			r.Watch.Acted(a, Result{Status: code}, m)
		}
		return m, nil
	}
}

// Run steps until the run ends. It is the run's only loop and makes its
// only waits (TestLoopOwnsEveryWait): Poll between ticks, Backoff after
// the rate limit answered a status read or a POST.
//
// A status read that got no view is asked again. Before any view was read,
// FirstReads failures in a row (the rate limit's aside) end the run with
// the last one's error, and so does a read refused for good
// (ErrStatusRefused); nothing was sent. Once a view was read, failures
// that may pass are ridden out (the move is under way, and only a view
// decides), and a refusal for good ends the run with ExitError. A read a
// Ctrl-C ended (ErrInterrupted) is made again at once: Step has taken that
// Ctrl-C, so a --resume run whose first read was cut short still follows
// the abort (R2-2). A Ctrl-C between ticks ends the wait.
func (r *Runner) Run(ctx context.Context, m Memory) (Done, Memory, error) {
	read, failures := false, 0
	down := time.Duration(-1) // when later reads began to fail; -1 while they answer
	for {
		taken := r.stops
		next, done, err := r.Step(ctx, m)
		m = next
		if done != nil {
			return *done, m, nil
		}
		wait := r.Poll
		limited := r.limited || errors.Is(err, ErrStatusLimited)
		r.limited = false
		switch {
		case err == nil:
			read, failures, down = true, 0, -1
		case errors.Is(err, ErrInterrupted) && r.stops > taken:
			// Step took the Ctrl-C that ended the read: read again now.
			// (With none taken it is a failed read like any other, and
			// waits: the loop never goes round without a wait or a
			// Ctrl-C taken.)
			continue
		case errors.Is(err, ErrStatusRefused) && read:
			return Done{Exit: ExitError, Reason: ReasonStatusRefused}, m, nil
		case errors.Is(err, ErrStatusRefused):
			return Done{}, m, err
		case ctx.Err() != nil:
			return Done{}, m, ctx.Err()
		default:
			if !read && !limited {
				if failures++; failures >= r.firstReads() {
					return Done{}, m, err
				}
			}
			var gone time.Duration
			if read {
				if down < 0 {
					down = r.Clock()
				}
				gone = r.Clock() - down
			}
			r.Watch.Unread(limited, gone)
		}
		if limited {
			wait = r.backoff()
		}
		select {
		case <-ctx.Done():
			return Done{}, m, ctx.Err()
		case <-r.Interrupts.Wake():
			var stop *Done
			if m, stop = r.takeInterrupts(m, nil); stop != nil {
				return *stop, m, nil
			}
		case <-r.After(wait):
		}
	}
}

func (r *Runner) backoff() time.Duration {
	if r.Backoff > 0 {
		return r.Backoff
	}
	return 5 * r.Poll
}

func (r *Runner) firstReads() int {
	if r.FirstReads > 0 {
		return r.FirstReads
	}
	return DefaultFirstReads
}

// takeInterrupts takes every pending Ctrl-C, in order, until one ends the
// run. v is the view just read, nil when there is none: a first Ctrl-C
// before open is judged only with one (judge), so with none it stays owed.
func (r *Runner) takeInterrupts(m Memory, v *View) (Memory, *Done) {
	for r.Interrupts.take() {
		var stop *Done
		if m, stop = r.interrupt(m, v); stop != nil {
			return m, stop
		}
	}
	if r.owed && v != nil {
		return r.judge(m, *v)
	}
	return m, nil
}

// interrupt is one Ctrl-C (plan §7, decision 3), as far as the run's own
// memory says what it means. The first one before open on a bound move is
// only noted (owed): what it does depends on where the move is now, which
// only a view says.
func (r *Runner) interrupt(m Memory, v *View) (Memory, *Done) {
	r.stops++
	stop := &Done{Exit: ExitStopped, Reason: ReasonStoppedWatching}
	switch {
	case m.Bound() == "" && !m.Staged():
		r.Watch.Interrupted(InterruptNothingSent, m)
		return m, &Done{Exit: ExitStopped, Reason: ReasonNothingSent}
	case m.Bound() == "" && m.refused:
		// The first stage was refused: nothing was written, and the next
		// Decide would end the run on it. End it now.
		return m, &Done{Exit: ExitRefused, Reason: m.refusal}
	case m.Bound() == "":
		// The first stage got no answer: a move may exist, and the run
		// cannot tell whose. It stops watching (status says).
		r.Watch.Interrupted(InterruptStop, m)
		return m, stop
	case m.Opened() || r.openAccepted || (v != nil && opened(m, *v)):
		r.Watch.Interrupted(InterruptAfterOpen, m)
		return m, stop
	case r.openUncertain:
		r.Watch.Interrupted(InterruptOpenUncertain, m)
		return m, stop
	case r.stops == 1:
		r.owed = true
		return m, nil
	}
	r.Watch.Interrupted(InterruptStop, m)
	return m, stop
}

// opened says v shows the run's own move open (or finishing).
func opened(m Memory, v View) bool {
	return v.ID != "" && v.ID == m.Bound() && (v.State == StateOpen || v.State == StateFinishing)
}

// judge is the one place the first Ctrl-C before open is given its
// meaning, and it takes the view that meaning is about: it cannot be
// called without one.
//
// Invariant C (Astra branch review round 3, P2 3): what the run says it
// will do about a Ctrl-C describes the bound move and an action still open
// to it. InterruptAbort (the CLI's "Moving <host> back") is said here and
// nowhere else (TestAbortIsPromisedOnlyWithAView), only when v is the
// run's own move in a state abort still applies to (or already reverting),
// and the sticky abort is set by the same lines, so the gate decides the
// abort from this same view. A move someone opened meanwhile is not
// undone: the run says so and stops watching. A move that is gone or is
// another's gets no promise: Decide ends the run in its own words.
func (r *Runner) judge(m Memory, v View) (Memory, *Done) {
	r.owed = false
	mine := v.ID != "" && v.ID == m.Bound()
	switch {
	case opened(m, v):
		r.Watch.Interrupted(InterruptAfterOpen, m)
		return m, &Done{Exit: ExitStopped, Reason: ReasonStoppedWatching}
	case mine && (preOpen(v.State) || v.State == StateReverting):
		m = m.Abort(ReasonInterrupted)
		r.Watch.Interrupted(InterruptAbort, m)
	}
	return m, nil
}

// servedAgo is HTTPDoors.ServedAgo's type, named here because doors.go may
// not import time (TestDoorsAreSingleShot: the doors never wait).
type servedAgo = func() (time.Duration, bool)

// ServedAgo is how long ago the app first answered the probe 2xx after the
// run saw the move open, on the run's own clock; false when it has not, or
// when the answers were not the app's (FromApp). The time is
// taken once the answer is in, so it is never longer than the truth.
func (r *Runner) ServedAgo() (time.Duration, bool) {
	if !r.answered {
		return 0, false
	}
	return r.Clock() - r.answeredAt, true
}

// Opened says the run read the move open (or finishing): nothing aborts it.
func (m Memory) Opened() bool { return m.opened }

// Staged says the run has a stage POST of its own out (one a door took, or
// may have).
func (m Memory) Staged() bool { return m.stagePosts > 0 }

// QuietFor is how long the view has gone without a change, at now.
func (m Memory) QuietFor(now time.Duration) time.Duration { return now - m.lastChange }
