// Package offlinerun is the glue behind `carlos move offline run`: one
// offline move driven from the operator's terminal through the existing
// doors (plan docs/superpowers/plans/2026-11-15-offline-move-run.md §3).
//
// Decide is pure. It reads one status view, the policy, the process's own
// memory and a monotonic clock, and answers the one thing to do next with
// the memory updated. It does no I/O; the caller performs the action,
// reads status again and calls Decide again (every 2 s in slice 1).
package offlinerun

import "time"

// State names as the console's offline status view spells them. Twins of
// provision.Offline*, pinned by TestDecideNamesMatchProvision.
const (
	StateNone      = "none"
	StateStaging   = "offline-staging"
	StateStopping  = "offline-stopping"
	StateSealing   = "offline-sealing"
	StateSealed    = "offline-sealed"
	StateLanding   = "offline-landing"
	StateLanded    = "offline-landed"
	StateOpen      = "offline-open"
	StateFinishing = "offline-finishing"
	StateReverting = "offline-reverting"
)

// Door verbs, as the status view's next names them (and abort and stage,
// which next never names).
const (
	VerbStage  = "stage"
	VerbStart  = "start"
	VerbSeal   = "seal"
	VerbFlip   = "flip"
	VerbOpen   = "open"
	VerbFinish = "finish"
	VerbAbort  = "abort"
)

// Outcomes of an ended offline move (last.outcome). Twins of
// provision.OfflineOutcome*.
const (
	OutcomeDone    = "done"
	OutcomeAborted = "aborted"
)

// PhaseFailed is a stager report's phase when its round could not finish.
const PhaseFailed = "failed"

// Exit codes Done carries, the CLI's own (move.go moveExit*).
const (
	ExitDone    = 0 // the move finished, or stopped at open by --no-finish
	ExitError   = 1 // the console refused the status read for good, mid-run
	ExitAborted = 3 // the move was aborted and finished back where it was
	ExitStopped = 4 // stopped; a human decides what comes next
	ExitRefused = 5 // the console refused the first stage; nothing was written
)

// Reasons are short codes for the log line and for tests. They are not
// operator copy; the CLI says each in approved words.
const (
	ReasonDone         = "done"
	ReasonAborted      = "aborted"
	ReasonOpenNoFinish = "open-no-finish"
	ReasonOtherMove    = "other-move"
	ReasonHostHasMove  = "host-has-move"
	// ReasonStageUncertain: the first stage's reply was lost or named no
	// move it created, and the next view shows a move. It may be the run's
	// or someone else's; the run never adopts it (exit 4).
	ReasonStageUncertain  = "stage-uncertain"
	ReasonStageNotWritten = "stage-not-written"
	ReasonMoveGone        = "move-gone"
	ReasonUnexpectedState = "unexpected-state"
	ReasonProbeFailed     = "probe-failed"
	ReasonFailed          = "failed"
	ReasonStageRounds     = "stage-rounds"
	// ReasonStageAttempts: MaxStageAttempts restages left no round ready
	// to start (each small round went stale first, or the console refused
	// the restage or it wrote nothing). Not ReasonStageRounds: no round
	// need have been big.
	ReasonStageAttempts   = "stage-attempts"
	ReasonBudgetStop      = "budget-stop"
	ReasonBudgetSeal      = "budget-seal"
	ReasonBudgetLanding   = "budget-landing"
	ReasonBudgetOpenCheck = "budget-open-check"
	ReasonBudgetOffline   = "budget-offline"
	ReasonInterrupted     = "interrupted"
)

// View is the part of the console's offline status answer (GET
// /api/instances/<host>/move/offline, console offlineView) that Decide
// reads. Field names and tags are the console's; unknown fields are
// ignored, so it decodes the full answer.
type View struct {
	State   string `json:"state"`
	ID      string `json:"id,omitempty"`
	Next    string `json:"next,omitempty"`
	Waiting string `json:"waiting,omitempty"`
	// To is the region the move goes to: what the doors' stage and start
	// name for the bound move (HTTPDoors). Decide does not read it.
	To          string `json:"to,omitempty"`
	Failed      bool   `json:"failed,omitempty"`
	StagedAt    int64  `json:"staged_at,omitempty"` // Unix nanoseconds
	RequestedAt int64  `json:"requested_at,omitempty"`
	UpdatedAt   int64  `json:"updated_at,omitempty"`
	// Stage is the newest stager report, nil before any.
	Stage *StageView `json:"stage,omitempty"`
	// Last is the outcome of the move that ended, when State is none.
	Last *Outcome `json:"last,omitempty"`
}

// StageView is the stager's latest round (console offlineStageView).
type StageView struct {
	Phase      string `json:"phase"`
	At         int64  `json:"at"`
	RoundBytes int64  `json:"round_bytes"`
	// Request is the staged_at the round answered (Unix nanoseconds).
	Request int64 `json:"request,omitempty"`
}

// Outcome is how a move ended (provision.MoveOutcome).
type Outcome struct {
	ID      string `json:"id"`
	Outcome string `json:"outcome"`
}

// Policy is the run's budgets and switches. Every duration is measured on
// the terminal's monotonic clock from when this process first saw the
// state (or, for Offline, the first offline state).
type Policy struct {
	Stop      time.Duration // stopping: the sources stop and fence
	Seal      time.Duration // sealing: the sealer copies the delta
	Landing   time.Duration // landing: the target lands
	OpenCheck time.Duration // landed: until the open door's check passes
	Offline   time.Duration // stopping to landed in all (--max-offline)
	// Probe is how long after open the probe may go without a 2xx before
	// the run stops (exit 4, no finish). Never an abort.
	Probe time.Duration
	// StageRoundBytes: a round that copied more than this is big, and
	// another round runs before start.
	StageRoundBytes int64
	// MaxStageRounds caps the answered rounds over StageRoundBytes this
	// process sees: the one that reaches it aborts (staging never went
	// offline) with ReasonStageRounds. Only big rounds count.
	MaxStageRounds int
	// MaxStageAttempts caps the other restages: for a small round not
	// watched or gone stale, and again for a big round already counted
	// (the restage after it was refused or wrote nothing). Past it the run
	// aborts with ReasonStageAttempts.
	MaxStageAttempts int
	// SmallRoundFresh: start only within this long of watching a small
	// round finish; later, stage again.
	SmallRoundFresh time.Duration
	// NudgeAfter is the first nudge after a wait with no change; NudgeEvery
	// the gap between later ones.
	NudgeAfter time.Duration
	NudgeEvery time.Duration
	// NoFinish stops at open once the probe answers 2xx (exit 0).
	NoFinish bool
}

// Draft budgets (plan §3). Task 0's rehearsal on dev sets the real ones.
const (
	DefaultStop             = 3 * time.Minute
	DefaultSeal             = 10 * time.Minute
	DefaultLanding          = 5 * time.Minute
	DefaultOpenCheck        = 2 * time.Minute
	DefaultOffline          = 15 * time.Minute
	DefaultProbe            = 2 * time.Minute
	DefaultStageRoundBytes  = 1 << 20
	DefaultMaxStageRounds   = 5
	DefaultMaxStageAttempts = 10
	DefaultSmallRoundFresh  = 60 * time.Second
	DefaultNudgeAfter       = 30 * time.Second
	DefaultNudgeEvery       = 60 * time.Second
)

// DefaultPolicy is the draft budgets, finishing after open.
func DefaultPolicy() Policy {
	return Policy{
		Stop: DefaultStop, Seal: DefaultSeal, Landing: DefaultLanding,
		OpenCheck: DefaultOpenCheck, Offline: DefaultOffline, Probe: DefaultProbe,
		StageRoundBytes: DefaultStageRoundBytes, MaxStageRounds: DefaultMaxStageRounds,
		MaxStageAttempts: DefaultMaxStageAttempts,
		SmallRoundFresh:  DefaultSmallRoundFresh,
		NudgeAfter:       DefaultNudgeAfter, NudgeEvery: DefaultNudgeEvery,
	}
}

// Action is the one thing to do next: Wait, Post, Nudge, Probe or Done.
type Action interface{ isAction() }

// Wait reads status again after the poll interval.
type Wait struct{}

// Post posts a door. Reason says why an abort was decided ("" otherwise).
type Post struct {
	Verb   string
	Reason string
}

// Nudge posts the nudge door: the serial is bumped, the record unchanged.
type Nudge struct{}

// Probe requests https://<host><probe-path> once; the caller records the
// answer with Memory.Probed.
type Probe struct{}

// Done ends the run with Exit (ExitDone, ExitAborted or ExitStopped).
type Done struct {
	Exit   int
	Reason string
}

func (Wait) isAction()  {}
func (Post) isAction()  {}
func (Nudge) isAction() {}
func (Probe) isAction() {}
func (Done) isAction()  {}

// Memory is what this process remembers between ticks. It is local to the
// terminal and never written anywhere; a resumed run starts afresh from
// NewMemory(id). Decide takes it by value and returns it updated.
type Memory struct {
	id         string // the bound move id; "" until bound
	stagePosts int    // stage POSTs this process decided
	bigRounds  int    // answered rounds over StageRoundBytes seen, one per request
	bigReq     int64  // the staged_at of the last big round counted
	restages   int    // stage POSTs for any other reason (MaxStageAttempts)

	seen       bool          // a view has been read
	state      string        // the state last read
	stateSince time.Duration // when state was first read
	fp         fingerprint   // the decision-relevant view last read
	lastChange time.Duration // when fp last changed
	nudged     bool          // a nudge was sent since the last change
	lastNudge  time.Duration

	offlineSeen  bool          // a state from stopping to landed was read
	offlineSince time.Duration // when the first was

	watched     int64         // a staged_at this process watched (read unanswered, or new since its own stage POST)
	finishedReq int64         // the watched staged_at, once read answered
	finishedAt  time.Duration // when it was first read answered
	stageSent   bool          // a stage POST was decided and no new staged_at read since
	lastStaged  int64         // the staged_at last read

	aborting    bool   // abort was decided; sticky until reverting or open
	abortReason string // why

	opened  bool // open (or finishing) was read
	probeOK bool // the probe answered 2xx

	// refused: the last POST got a non-2xx answer from the console, which
	// said refusal. Set by Refused, consumed by the next Decide.
	refused bool
	refusal string
}

// NewMemory is a fresh run's memory. resume is --resume's move id, bound
// from the start; "" for a run that stages its own move.
func NewMemory(resume string) Memory { return Memory{id: resume} }

// Bound is the move id the run is bound to, "" before it is.
func (m Memory) Bound() string { return m.id }

// Probed records a probe's answer; ok is a 2xx.
func (m Memory) Probed(ok bool) Memory {
	if ok {
		m.probeOK = true
	}
	return m
}

// Refused records that the POST just made was refused by the console (a
// 4xx: nothing was written), with the console's sentence (may be empty).
// Call it before the follow-up status read's Decide; a POST lost on the
// network, or answered with a 5xx, is not a refusal and does not call it.
// Decide consumes it on its next call: after our first stage, with nothing
// bound, the run ends with ExitRefused and the sentence as Reason, whatever
// that view shows (a move there is someone else's). Otherwise the view
// decides, as for any POST that was not a clean 2xx.
func (m Memory) Refused(sentence string) Memory {
	m.refused, m.refusal = true, sentence
	return m
}

// bindTo binds the run to the move its first stage created, as that
// stage's reply named it (Step). It is the only way a run that did not
// --resume is bound: never from a view.
func (m Memory) bindTo(id string) Memory {
	if m.id == "" && m.stagePosts > 0 && id != "" {
		m.id = id
	}
	return m
}

// Abort asks for an abort (the first Ctrl-C). Before open it is sticky:
// Decide posts abort until the view is reverting or open. After open it is
// ignored; nothing aborts an opened move.
func (m Memory) Abort(reason string) Memory {
	if !m.opened && !m.aborting {
		m.aborting, m.abortReason = true, reason
	}
	return m
}

// fingerprint is the view's decision-relevant fields: a change to any of
// them restarts the nudge clock.
type fingerprint struct {
	state, id, next, waiting string
	failed                   bool
	stagedAt, updatedAt      int64
	stage                    StageView
	hasStage                 bool
}

func fingerprintOf(v View) fingerprint {
	f := fingerprint{state: v.State, id: v.ID, next: v.Next, waiting: v.Waiting,
		failed: v.Failed, stagedAt: v.StagedAt, updatedAt: v.UpdatedAt}
	if v.Stage != nil {
		f.stage, f.hasStage = *v.Stage, true
	}
	return f
}

// preOpen says a state is one abort may still be posted from.
func preOpen(state string) bool {
	switch state {
	case StateStaging, StateStopping, StateSealing, StateSealed, StateLanding, StateLanded:
		return true
	}
	return false
}

// offlineState says the instance is offline in state (stopping to landed).
func offlineState(state string) bool { return preOpen(state) && state != StateStaging }

// readyVerb is the verb a pre-open state moves on with once next names it.
// Staging's start has its own rule (a fresh small round), so it is not here.
func readyVerb(state string) string {
	switch state {
	case StateStopping:
		return VerbSeal
	case StateSealed:
		return VerbFlip
	case StateLanded:
		return VerbOpen
	}
	return ""
}

// answered says the stager's report answers the record's latest request.
func answered(v View) bool { return v.Stage != nil && v.StagedAt != 0 && v.Stage.Request == v.StagedAt }

// observe folds view v, read at now, into the memory: the state clocks, the
// nudge clock and the stage round this process watched.
func (m Memory) observe(v View, now time.Duration) Memory {
	if !m.seen || v.State != m.state {
		m.state, m.stateSince = v.State, now
	}
	if fp := fingerprintOf(v); !m.seen || fp != m.fp {
		m.fp, m.lastChange, m.nudged = fp, now, false
	}
	m.seen = true
	if offlineState(v.State) && !m.offlineSeen {
		m.offlineSeen, m.offlineSince = true, now
	}
	if v.State == StateStaging && v.StagedAt != 0 {
		// A request new since our own stage POST is ours, and a round that
		// already answers it finished after the POST: watched, however fast
		// the stager was.
		if m.stageSent && v.StagedAt != m.lastStaged {
			m.watched, m.stageSent = v.StagedAt, false
		}
		m.lastStaged = v.StagedAt
		if !answered(v) {
			m.watched = v.StagedAt
		} else if v.StagedAt == m.watched && m.finishedReq != v.StagedAt {
			m.finishedReq, m.finishedAt = v.StagedAt, now
		}
	}
	return m
}

// Decide answers the one action to take for view v, read at monotonic time
// now, and the memory with v folded in. The rules are plan §3's table and
// the rules under it:
//   - a run never writes to a move it is not bound to;
//   - a ready step beats a deadline (next naming the verb posts it);
//   - abort is sticky until the view is reverting or open;
//   - after open nothing aborts; a probe with no 2xx stops with exit 4;
//   - a wait with no change for NudgeAfter nudges, then every NudgeEvery.
func Decide(v View, p Policy, m Memory, now time.Duration) (Action, Memory) {
	refused, refusal := m.refused, m.refusal
	m.refused, m.refusal = false, ""
	m = m.observe(v, now)

	if m.id == "" && m.stagePosts > 0 && refused {
		// The console refused our first stage: nothing was written, so
		// nothing is ours and nothing to abort, whatever the view shows.
		// Its sentence is the reason.
		return Done{Exit: ExitRefused, Reason: refusal}, m
	}
	if v.State == StateNone {
		switch {
		case m.id == "" && m.stagePosts > 0:
			// The view after our stage POST is authoritative: nothing was
			// written (refused, or lost before the console committed it).
			return Done{Exit: ExitStopped, Reason: ReasonStageNotWritten}, m
		case m.id == "":
			m.stagePosts++
			m.stageSent = true
			return Post{Verb: VerbStage}, m
		case v.Last != nil && v.Last.ID == m.id:
			switch v.Last.Outcome {
			case OutcomeDone:
				return Done{Exit: ExitDone, Reason: ReasonDone}, m
			case OutcomeAborted:
				return Done{Exit: ExitAborted, Reason: ReasonAborted}, m
			}
			return Done{Exit: ExitStopped, Reason: ReasonUnexpectedState}, m
		default:
			return Done{Exit: ExitStopped, Reason: ReasonMoveGone}, m
		}
	}

	if v.ID == "" {
		return Done{Exit: ExitStopped, Reason: ReasonUnexpectedState}, m
	}
	if m.id == "" {
		if m.stagePosts == 0 {
			// A move this run did not stage: never adopted without --resume.
			return Done{Exit: ExitStopped, Reason: ReasonHostHasMove}, m
		}
		// Our stage's reply did not bind us (lost, or it named no move
		// it created): whose move this is cannot be known from a view.
		return Done{Exit: ExitStopped, Reason: ReasonStageUncertain}, m
	}
	if v.ID != m.id {
		return Done{Exit: ExitStopped, Reason: ReasonOtherMove}, m
	}

	switch v.State {
	case StateOpen, StateFinishing:
		m.opened = true
		m.aborting = false
		return m.afterOpen(v, p, now)
	case StateReverting:
		if v.Next == VerbFinish {
			return Post{Verb: VerbFinish}, m
		}
		return m.wait(p, now)
	}
	if !preOpen(v.State) || m.opened {
		return Done{Exit: ExitStopped, Reason: ReasonUnexpectedState}, m
	}
	return m.beforeOpen(v, p, now)
}

// beforeOpen decides in staging to landed, where abort is the way back.
func (m Memory) beforeOpen(v View, p Policy, now time.Duration) (Action, Memory) {
	if !m.aborting {
		if v.Failed || (v.State == StateStaging && answered(v) && v.Stage.Phase == PhaseFailed) {
			m = m.Abort(ReasonFailed)
		}
	}
	if m.aborting {
		return Post{Verb: VerbAbort, Reason: m.abortReason}, m
	}
	if verb := readyVerb(v.State); verb != "" && v.Next == verb {
		return Post{Verb: verb}, m
	}
	if v.State == StateStaging {
		return m.staging(v, p, now)
	}
	if why := m.overBudget(p, now); why != "" {
		m = m.Abort(why)
		return Post{Verb: VerbAbort, Reason: why}, m
	}
	return m.wait(p, now)
}

// staging decides between another round, start and waiting. Staging has no
// time budget (the instance serves throughout); the round cap bounds it.
func (m Memory) staging(v View, p Policy, now time.Duration) (Action, Memory) {
	if !answered(v) {
		return m.wait(p, now)
	}
	small := v.Stage.RoundBytes <= p.StageRoundBytes
	fresh := m.finishedReq == v.StagedAt && now-m.finishedAt < p.SmallRoundFresh
	if small && fresh {
		if v.Next == VerbStart {
			return Post{Verb: VerbStart}, m
		}
		return m.wait(p, now)
	}
	// A big round newly answered counts towards MaxStageRounds; anything
	// else that runs another round (a small one this process did not watch
	// finish, one watched too long ago, a big round already counted whose
	// restage came to nothing) towards MaxStageAttempts.
	if !small && m.bigReq != v.StagedAt {
		m.bigReq = v.StagedAt
		m.bigRounds++
		if m.bigRounds >= p.MaxStageRounds {
			m = m.Abort(ReasonStageRounds)
			return Post{Verb: VerbAbort, Reason: ReasonStageRounds}, m
		}
	} else {
		if m.restages >= p.MaxStageAttempts {
			m = m.Abort(ReasonStageAttempts)
			return Post{Verb: VerbAbort, Reason: ReasonStageAttempts}, m
		}
		m.restages++
	}
	m.stagePosts++
	m.stageSent = true
	return Post{Verb: VerbStage}, m
}

// overBudget names the budget an offline state has run past, "" for none.
func (m Memory) overBudget(p Policy, now time.Duration) string {
	in := now - m.stateSince
	switch {
	case m.state == StateStopping && in >= p.Stop:
		return ReasonBudgetStop
	case m.state == StateSealing && in >= p.Seal:
		return ReasonBudgetSeal
	case m.state == StateLanding && in >= p.Landing:
		return ReasonBudgetLanding
	case m.state == StateLanded && in >= p.OpenCheck:
		return ReasonBudgetOpenCheck
	case m.offlineSeen && now-m.offlineSince >= p.Offline:
		return ReasonBudgetOffline
	}
	return ""
}

// afterOpen decides in open and finishing: probe, then finish. Never abort.
// Probing is a wait on the target, so it nudges on the wait's clock: a
// target that missed open's bump answers only once the move is announced
// again.
func (m Memory) afterOpen(v View, p Policy, now time.Duration) (Action, Memory) {
	if v.State == StateOpen && !m.probeOK {
		if now-m.stateSince >= p.Probe {
			return Done{Exit: ExitStopped, Reason: ReasonProbeFailed}, m
		}
		if a, nudged := m.wait(p, now); a == Action(Nudge{}) {
			return a, nudged
		}
		return Probe{}, m
	}
	if v.State == StateOpen && p.NoFinish {
		return Done{Exit: ExitDone, Reason: ReasonOpenNoFinish}, m
	}
	if v.Next == VerbFinish {
		return Post{Verb: VerbFinish}, m
	}
	return m.wait(p, now)
}

// wait is Wait, or Nudge once a wait has seen no change for NudgeAfter and
// every NudgeEvery after.
func (m Memory) wait(p Policy, now time.Duration) (Action, Memory) {
	quiet := now - m.lastChange
	if (!m.nudged && quiet >= p.NudgeAfter) || (m.nudged && now-m.lastNudge >= p.NudgeEvery) {
		m.nudged, m.lastNudge = true, now
		return Nudge{}, m
	}
	return Wait{}, m
}
