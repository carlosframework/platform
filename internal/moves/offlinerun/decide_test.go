package offlinerun

import (
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

const (
	tID    = "mv-1"
	tOther = "mv-2"
	mib    = int64(1 << 20)
)

func at(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

// tv is a view of our move in state.
func tv(state string) View { return View{State: state, ID: tID} }

func withNext(v View, next string) View { v.Next = next; return v }

// staging is a staging view whose latest request is req; answered says the
// stager's report answers it, with round bytes.
func staging(req int64, answered bool, round int64) View {
	v := tv(StateStaging)
	v.StagedAt = req
	if answered {
		v.Stage = &StageView{Phase: "staged", Request: req, RoundBytes: round}
	} else if req > 1 {
		v.Stage = &StageView{Phase: "staged", Request: req - 1, RoundBytes: round}
	}
	return v
}

func none(last *Outcome) View { return View{State: StateNone, Last: last} }

// bound is the memory of a process that staged this move and has seen
// state since since.
func bound(state string, since time.Duration) Memory {
	return Memory{id: tID, stagePosts: 1, seen: true, state: state, stateSince: since, lastChange: since}
}

// offline is bound with the offline clock started at since.
func offline(state string, since time.Duration) Memory {
	m := bound(state, since)
	m.offlineSeen, m.offlineSince = true, since
	return m
}

// TestDecideTable is one row per line of the plan's section 3 table, each a
// single decision from a stated memory.
func TestDecideTable(t *testing.T) {
	p := DefaultPolicy()
	smallWatched := bound(StateStaging, 0)
	smallWatched.watched, smallWatched.finishedReq, smallWatched.finishedAt = 5, 5, at(10)
	cases := []struct {
		name string
		m    Memory
		v    View
		now  time.Duration
		want Action
	}{
		{"no move, nothing bound: stage", NewMemory(""), none(nil), 0, Post{Verb: VerbStage}},
		{"no move, nothing bound, an old move's outcome: stage", NewMemory(""), none(&Outcome{ID: tOther, Outcome: OutcomeDone}), 0, Post{Verb: VerbStage}},
		{"id differs from the bound id: stop, write nothing", bound(StateStaging, 0), View{State: StateStaging, ID: tOther}, at(1), Done{Exit: ExitStopped, Reason: ReasonOtherMove}},
		{"staging, round not answered: wait", bound(StateStaging, 0), staging(5, false, 0), at(1), Wait{}},
		{"staging, no stager report yet: wait", bound(StateStaging, 0), staging(1, false, 0), at(1), Wait{}},
		{"staging, answered, over 1 MiB, under 5 rounds: stage", bound(StateStaging, 0), staging(5, true, mib+1), at(1), Post{Verb: VerbStage}},
		{"staging, answered, over 1 MiB, the fifth big round: abort", func() Memory { m := bound(StateStaging, 0); m.bigRounds = 4; return m }(), staging(5, true, mib+1), at(1), Post{Verb: VerbAbort, Reason: ReasonStageRounds}},
		{"staging, a small round not watched, 10 tries spent: abort", func() Memory { m := bound(StateStaging, 0); m.restages = 10; return m }(), withNext(staging(5, true, 10), VerbStart), at(1), Post{Verb: VerbAbort, Reason: ReasonStageAttempts}},
		{"staging, small round watched under 60 s ago, next start: start", smallWatched, withNext(staging(5, true, mib), VerbStart), at(69), Post{Verb: VerbStart}},
		{"staging, small round watched, next not yet start: wait", smallWatched, staging(5, true, mib), at(20), Wait{}},
		{"staging, small round watched 60 s ago: stage again", smallWatched, withNext(staging(5, true, 10), VerbStart), at(70), Post{Verb: VerbStage}},
		{"staging, small round not watched (a resume): stage first", NewMemory(tID), withNext(staging(5, true, 10), VerbStart), 0, Post{Verb: VerbStage}},
		{"stopping with next seal: seal", offline(StateStopping, 0), withNext(tv(StateStopping), VerbSeal), at(1), Post{Verb: VerbSeal}},
		{"sealed with next flip: flip", offline(StateSealed, 0), withNext(tv(StateSealed), VerbFlip), at(1), Post{Verb: VerbFlip}},
		{"landed with next open: open", offline(StateLanded, 0), withNext(tv(StateLanded), VerbOpen), at(1), Post{Verb: VerbOpen}},
		{"stopping, next empty: wait", offline(StateStopping, 0), tv(StateStopping), at(1), Wait{}},
		{"sealing: wait", offline(StateSealing, 0), tv(StateSealing), at(1), Wait{}},
		{"landing: wait", offline(StateLanding, 0), tv(StateLanding), at(1), Wait{}},
		{"sealing, failed: abort", offline(StateSealing, 0), func() View { v := tv(StateSealing); v.Failed = true; return v }(), at(1), Post{Verb: VerbAbort, Reason: ReasonFailed}},
		{"landing, failed: abort", offline(StateLanding, 0), func() View { v := tv(StateLanding); v.Failed = true; return v }(), at(1), Post{Verb: VerbAbort, Reason: ReasonFailed}},
		{"staging, the round failed: abort", bound(StateStaging, 0), func() View { v := staging(5, true, 0); v.Stage.Phase = PhaseFailed; return v }(), at(1), Post{Verb: VerbAbort, Reason: ReasonFailed}},
		{"stopping over 3 min, no ready step: abort", offline(StateStopping, 0), tv(StateStopping), p.Stop, Post{Verb: VerbAbort, Reason: ReasonBudgetStop}},
		{"sealing over 10 min: abort", func() Memory { m := offline(StateSealing, at(100)); m.offlineSince = at(100); return m }(), tv(StateSealing), at(100) + p.Seal, Post{Verb: VerbAbort, Reason: ReasonBudgetSeal}},
		{"landing over 5 min: abort", offline(StateLanding, 0), tv(StateLanding), p.Landing, Post{Verb: VerbAbort, Reason: ReasonBudgetLanding}},
		{"landed over the open check, no next: abort", offline(StateLanded, 0), tv(StateLanded), p.OpenCheck, Post{Verb: VerbAbort, Reason: ReasonBudgetOpenCheck}},
		{"sealed over the offline total, no next: abort", func() Memory { m := offline(StateSealed, at(800)); m.offlineSince = 0; return m }(), tv(StateSealed), p.Offline, Post{Verb: VerbAbort, Reason: ReasonBudgetOffline}},
		{"sealing under every budget: wait", func() Memory { m := offline(StateSealing, at(800)); m.offlineSince = 0; return m }(), tv(StateSealing), p.Offline - time.Second, Wait{}},
		{"open, not probed: probe", offline(StateOpen, 0), withNext(tv(StateOpen), VerbFinish), at(1), Probe{}},
		{"open, probe answered 2xx, next finish: finish", func() Memory { m := offline(StateOpen, 0); m.probeOK = true; return m }(), withNext(tv(StateOpen), VerbFinish), at(1), Post{Verb: VerbFinish}},
		{"open, probe answered 2xx, next empty: wait", func() Memory { m := offline(StateOpen, 0); m.probeOK = true; return m }(), tv(StateOpen), at(1), Wait{}},
		{"finishing with next finish: finish", bound(StateFinishing, 0), withNext(tv(StateFinishing), VerbFinish), at(1), Post{Verb: VerbFinish}},
		{"finishing, next empty: wait", bound(StateFinishing, 0), tv(StateFinishing), at(1), Wait{}},
		{"reverting with next finish: finish", bound(StateReverting, 0), withNext(tv(StateReverting), VerbFinish), at(1), Post{Verb: VerbFinish}},
		{"reverting, next empty: wait", bound(StateReverting, 0), tv(StateReverting), at(1), Wait{}},
		{"no move, last is ours and done: exit 0", bound(StateFinishing, 0), none(&Outcome{ID: tID, Outcome: OutcomeDone}), at(1), Done{Exit: ExitDone, Reason: ReasonDone}},
		{"no move, last is ours and aborted: exit 3", bound(StateReverting, 0), none(&Outcome{ID: tID, Outcome: OutcomeAborted}), at(1), Done{Exit: ExitAborted, Reason: ReasonAborted}},
		{"no move, last is another's: stop", bound(StateFinishing, 0), none(&Outcome{ID: tOther, Outcome: OutcomeDone}), at(1), Done{Exit: ExitStopped, Reason: ReasonMoveGone}},
		{"a move on the host, nothing bound, no --resume: stop", NewMemory(""), staging(5, true, 0), 0, Done{Exit: ExitStopped, Reason: ReasonHostHasMove}},
		{"first stage refused, no move: exit 5 with the console's sentence", func() Memory {
			m := NewMemory("")
			m.stagePosts = 1
			return m.Refused("another move is in flight. try again shortly")
		}(), none(nil), at(2), Done{Exit: ExitRefused, Reason: "another move is in flight. try again shortly"}},
		{"first stage refused with an old move's outcome: exit 5", func() Memory { m := NewMemory(""); m.stagePosts = 1; return m.Refused("refused") }(), none(&Outcome{ID: tOther, Outcome: OutcomeDone}), at(2), Done{Exit: ExitRefused, Reason: "refused"}},
		{"our stage wrote nothing: stop", func() Memory { m := NewMemory(""); m.stagePosts = 1; return m }(), none(nil), at(2), Done{Exit: ExitStopped, Reason: ReasonStageNotWritten}},
		{"a state this glue does not know: stop", bound(StateStaging, 0), tv("offline-somethingnew"), at(1), Done{Exit: ExitStopped, Reason: ReasonUnexpectedState}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, _ := Decide(c.v, p, c.m, c.now)
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("Decide = %#v, want %#v", got, c.want)
			}
		})
	}
}

// step is one tick of a sequence: the view read at now and what Decide must
// answer.
type step struct {
	now  time.Duration
	v    View
	want Action
}

// play runs steps through Decide in order, carrying memory, and returns it.
func play(t *testing.T, p Policy, m Memory, steps []step) Memory {
	t.Helper()
	for i, s := range steps {
		var got Action
		got, m = Decide(s.v, p, m, s.now)
		if !reflect.DeepEqual(got, s.want) {
			t.Fatalf("step %d (at %v, %s): Decide = %#v, want %#v", i, s.now, s.v.State, got, s.want)
		}
	}
	return m
}

func TestDecideHappyPath(t *testing.T) {
	p := DefaultPolicy()
	m := play(t, p, NewMemory(""), []step{{0, none(nil), Post{Verb: VerbStage}}})
	// Step binds the run to the move its stage's reply names.
	m = play(t, p, m.bindTo(tID), []step{
		{at(2), staging(5, false, 0), Wait{}},
		{at(4), staging(5, true, 50*mib), Post{Verb: VerbStage}},
		{at(6), staging(6, false, 50*mib), Wait{}},
		{at(8), withNext(staging(6, true, 10), VerbStart), Post{Verb: VerbStart}},
		{at(10), tv(StateStopping), Wait{}},
		{at(12), withNext(tv(StateStopping), VerbSeal), Post{Verb: VerbSeal}},
		{at(14), tv(StateSealing), Wait{}},
		{at(16), withNext(tv(StateSealed), VerbFlip), Post{Verb: VerbFlip}},
		{at(18), tv(StateLanding), Wait{}},
		{at(20), withNext(tv(StateLanded), VerbOpen), Post{Verb: VerbOpen}},
		{at(22), withNext(tv(StateOpen), VerbFinish), Probe{}},
	})
	if m.Bound() != tID {
		t.Fatalf("bound id = %q, want %q", m.Bound(), tID)
	}
	m = m.Probed(true)
	play(t, p, m, []step{
		{at(24), withNext(tv(StateOpen), VerbFinish), Post{Verb: VerbFinish}},
		{at(26), tv(StateFinishing), Wait{}},
		{at(28), withNext(tv(StateFinishing), VerbFinish), Post{Verb: VerbFinish}},
		{at(30), none(&Outcome{ID: tID, Outcome: OutcomeDone}), Done{Exit: ExitDone, Reason: ReasonDone}},
	})
}

func TestDecideSmallRoundWatched(t *testing.T) {
	p := DefaultPolicy()
	// Watched pending, then answered small: start while fresh, stage once
	// the 60 s freshness has passed.
	m := play(t, p, NewMemory(tID), []step{
		{0, staging(5, false, 0), Wait{}},
		{at(2), staging(5, true, 10), Wait{}},
	})
	play(t, p, m, []step{
		{at(61), withNext(staging(5, true, 10), VerbStart), Post{Verb: VerbStart}},
	})
	play(t, p, m, []step{
		{at(62), withNext(staging(5, true, 10), VerbStart), Post{Verb: VerbStage}},
	})
	// A round first seen answered was not watched: stage first.
	play(t, p, NewMemory(tID), []step{
		{0, withNext(staging(5, true, 10), VerbStart), Post{Verb: VerbStage}},
		{at(2), staging(6, false, 10), Wait{}},
		{at(4), withNext(staging(6, true, 10), VerbStart), Post{Verb: VerbStart}},
	})
	// A big round watched finish is not a reason to start.
	play(t, p, NewMemory(tID), []step{
		{0, staging(5, false, 0), Wait{}},
		{at(2), withNext(staging(5, true, mib+1), VerbStart), Post{Verb: VerbStage}},
	})
}

// TestDecideFastRoundIsWatched: a round that answers our stage POST before
// the next read (a small instance, a stager that woke at once) was still
// watched finish: its staged_at is new since the POST, so it finished after
// it. Without this a fast stager never lets the run start, and the round
// cap aborts a healthy move.
func TestDecideFastRoundIsWatched(t *testing.T) {
	p := DefaultPolicy()
	m := play(t, p, NewMemory(""), []step{{0, none(nil), Post{Verb: VerbStage}}})
	play(t, p, m.bindTo(tID), []step{
		{at(2), withNext(staging(5, true, 10), VerbStart), Post{Verb: VerbStart}},
	})
	// A restage answered at once is watched the same way.
	play(t, p, NewMemory(tID), []step{
		{0, withNext(staging(5, true, 10), VerbStart), Post{Verb: VerbStage}},
		{at(2), withNext(staging(6, true, 10), VerbStart), Post{Verb: VerbStart}},
	})
	// A stage POST that wrote nothing leaves the old request: not watched,
	// so it stages again.
	play(t, p, NewMemory(tID), []step{
		{0, withNext(staging(5, true, 10), VerbStart), Post{Verb: VerbStage}},
		{at(2), withNext(staging(5, true, 10), VerbStart), Post{Verb: VerbStage}},
	})
}

func TestDecideStageRoundsCapped(t *testing.T) {
	p := DefaultPolicy()
	m := play(t, p, NewMemory(""), []step{{0, none(nil), Post{Verb: VerbStage}}}).bindTo(tID)
	var steps []step
	for r := int64(1); r < int64(p.MaxStageRounds); r++ {
		steps = append(steps,
			step{at(float64(4 * r)), staging(r, false, 0), Wait{}},
			step{at(float64(4*r + 2)), staging(r, true, 2*mib), Post{Verb: VerbStage}},
		)
	}
	n := int64(p.MaxStageRounds)
	steps = append(steps,
		step{at(float64(4 * n)), staging(n, false, 0), Wait{}},
		step{at(float64(4*n + 2)), staging(n, true, 2*mib), Post{Verb: VerbAbort, Reason: ReasonStageRounds}},
	)
	play(t, p, m, steps)
}

func TestDecideReadyStepBeatsDeadline(t *testing.T) {
	p := DefaultPolicy()
	late := p.Offline + time.Hour
	cases := []struct {
		state, verb string
	}{
		{StateStopping, VerbSeal},
		{StateSealed, VerbFlip},
		{StateLanded, VerbOpen},
	}
	for _, c := range cases {
		t.Run(c.state, func(t *testing.T) {
			got, _ := Decide(withNext(tv(c.state), c.verb), p, offline(c.state, 0), late)
			if want := (Post{Verb: c.verb}); got != want {
				t.Fatalf("Decide = %#v, want %#v", got, want)
			}
		})
	}
	// Staging: a fresh small round with next start is posted however long
	// staging took.
	m := play(t, p, NewMemory(tID), []step{
		{0, staging(5, false, 0), Wait{}},
		{late, staging(5, true, 10), Wait{}},
	})
	play(t, p, m, []step{{late + at(2), withNext(staging(5, true, 10), VerbStart), Post{Verb: VerbStart}}})
}

func TestDecideIDMismatchWritesNothing(t *testing.T) {
	p := DefaultPolicy()
	want := Done{Exit: ExitStopped, Reason: ReasonOtherMove}
	for _, state := range []string{StateStaging, StateStopping, StateSealing, StateSealed, StateLanding, StateLanded, StateOpen, StateFinishing, StateReverting} {
		t.Run(state, func(t *testing.T) {
			v := withNext(View{State: state, ID: tOther, Failed: true}, VerbFinish)
			// Bound by --resume, by our own stage, and mid-abort: none of
			// them writes to another move.
			for _, m := range []Memory{NewMemory(tID), offline(state, 0), func() Memory { m := offline(state, 0); return m.Abort(ReasonInterrupted) }()} {
				got, _ := Decide(v, p, m, p.Offline+time.Hour)
				if got != Action(want) {
					t.Fatalf("Decide = %#v, want %#v", got, want)
				}
			}
		})
	}
}

func TestDecideAbortIsSticky(t *testing.T) {
	p := DefaultPolicy()
	m := offline(StateSealing, 0)
	failed := tv(StateSealing)
	failed.Failed = true
	play(t, p, m, []step{
		{at(2), failed, Post{Verb: VerbAbort, Reason: ReasonFailed}},
		// The abort's reply was lost and the record moved on regardless:
		// a ready flip is not taken, abort is posted again.
		{at(4), withNext(tv(StateSealed), VerbFlip), Post{Verb: VerbAbort, Reason: ReasonFailed}},
		{at(6), withNext(tv(StateLanded), VerbOpen), Post{Verb: VerbAbort, Reason: ReasonFailed}},
		{at(8), tv(StateReverting), Wait{}},
		{at(10), withNext(tv(StateReverting), VerbFinish), Post{Verb: VerbFinish}},
		{at(12), none(&Outcome{ID: tID, Outcome: OutcomeAborted}), Done{Exit: ExitAborted, Reason: ReasonAborted}},
	})
	// An interrupt (Ctrl-C) before open is the same sticky abort.
	m = offline(StateStopping, 0).Abort(ReasonInterrupted)
	play(t, p, m, []step{
		{at(2), withNext(tv(StateStopping), VerbSeal), Post{Verb: VerbAbort, Reason: ReasonInterrupted}},
		{at(4), withNext(tv(StateReverting), VerbFinish), Post{Verb: VerbFinish}},
	})
	// Someone opened it by hand: the abort ends there, the open path runs.
	m = offline(StateLanded, 0).Abort(ReasonInterrupted)
	play(t, p, m, []step{
		{at(2), withNext(tv(StateOpen), VerbFinish), Probe{}},
	})
}

func TestDecideAfterOpenNeverAborts(t *testing.T) {
	p := DefaultPolicy()
	open := withNext(tv(StateOpen), VerbFinish)
	open.Failed = true
	m := play(t, p, offline(StateLanded, 0), []step{
		{at(10), open, Probe{}},
		{at(10) + p.Probe - time.Second, open, Nudge{}}, // a quiet wait nudges (TestDecideOpenWaitNudges)
	})
	// Ctrl-C after open asks for an abort; it is not taken.
	m = m.Abort(ReasonInterrupted)
	play(t, p, m, []step{
		{at(10) + p.Probe - time.Millisecond, open, Probe{}},
		{at(10) + p.Probe, open, Done{Exit: ExitStopped, Reason: ReasonProbeFailed}},
	})
	// A run that saw open and then reads a pre-open state (it cannot happen;
	// abort is refused from open on) stops rather than aborting.
	m = offline(StateOpen, 0)
	m.opened = true
	got, _ := Decide(func() View { v := tv(StateLanded); v.Failed = true; return v }(), p, m, p.Offline+time.Hour)
	if want := (Done{Exit: ExitStopped, Reason: ReasonUnexpectedState}); got != Action(want) {
		t.Fatalf("Decide = %#v, want %#v", got, want)
	}
}

func TestDecideNoFinish(t *testing.T) {
	p := DefaultPolicy()
	p.NoFinish = true
	m := play(t, p, offline(StateLanded, 0), []step{
		{at(2), withNext(tv(StateOpen), VerbFinish), Probe{}},
	})
	play(t, p, m.Probed(true), []step{
		{at(4), withNext(tv(StateOpen), VerbFinish), Done{Exit: ExitDone, Reason: ReasonOpenNoFinish}},
	})
}

func TestDecideNudge(t *testing.T) {
	p := DefaultPolicy()
	sealing := tv(StateSealing)
	m := play(t, p, offline(StateStopping, 0), []step{
		{at(100), sealing, Wait{}},
		{at(128), sealing, Wait{}},
		{at(130), sealing, Nudge{}},
		{at(132), sealing, Wait{}},
		{at(188), sealing, Wait{}},
		{at(190), sealing, Nudge{}},
		{at(192), sealing, Wait{}},
		{at(250), sealing, Nudge{}},
	})
	// A change restarts the 30 s.
	landing := tv(StateLanding)
	play(t, p, m, []step{
		{at(252), landing, Wait{}},
		{at(280), landing, Wait{}},
		{at(282), landing, Nudge{}},
	})
	// Waiting text changing is a change too.
	w := tv(StateStopping)
	w.Waiting = "a"
	w2 := w
	w2.Waiting = "b"
	play(t, p, offline(StateStopping, 0), []step{
		{0, w, Wait{}},
		{at(29), w2, Wait{}},
		{at(58), w2, Wait{}},
		{at(59), w2, Nudge{}},
	})
	// Staging and reverting waits nudge as well.
	play(t, p, NewMemory(tID), []step{
		{0, staging(5, false, 0), Wait{}},
		{at(30), staging(5, false, 0), Nudge{}},
	})
	play(t, p, bound(StateReverting, 0), []step{
		{0, tv(StateReverting), Wait{}},
		{at(30), tv(StateReverting), Nudge{}},
	})
}

// TestDecideOpenWaitNudges: after open the run probes until the target
// answers, and that is a wait on a box like any other. A target that missed
// open's serial bump never opens, so the probe never answers; the nudge
// re-announces the move on the same clock as every other wait (Task 7's
// two-box witness found the run probing a stranded open to exit 4).
func TestDecideOpenWaitNudges(t *testing.T) {
	p := DefaultPolicy()
	open := tv(StateOpen)
	m := play(t, p, offline(StateLanded, 0), []step{
		{at(10), open, Probe{}},
		{at(38), open, Probe{}},
		{at(40), open, Nudge{}},
		{at(42), open, Probe{}},
		{at(98), open, Probe{}},
		{at(100), open, Nudge{}},
		{at(102), open, Probe{}},
	})
	// The probe's budget still ends it, never an abort.
	play(t, p, m, []step{
		{at(10) + p.Probe, open, Done{Exit: ExitStopped, Reason: ReasonProbeFailed}},
	})
	// Once the probe answered, the wait for finish nudges as before.
	play(t, p, offline(StateLanded, 0).Probed(true), []step{
		{at(10), open, Wait{}},
		{at(40), open, Nudge{}},
	})
}

// TestDecideNamesMatchProvision pins the state and outcome twins to the
// record's own names.
func TestDecideNamesMatchProvision(t *testing.T) {
	pairs := [][2]string{
		{StateStaging, provision.OfflineStaging},
		{StateStopping, provision.OfflineStopping},
		{StateSealing, provision.OfflineSealing},
		{StateSealed, provision.OfflineSealed},
		{StateLanding, provision.OfflineLanding},
		{StateLanded, provision.OfflineLanded},
		{StateOpen, provision.OfflineOpen},
		{StateFinishing, provision.OfflineFinishing},
		{StateReverting, provision.OfflineReverting},
		{OutcomeDone, provision.OfflineOutcomeDone},
		{OutcomeAborted, provision.OfflineOutcomeAborted},
	}
	for _, p := range pairs {
		if p[0] != p[1] {
			t.Errorf("twin %q != provision's %q", p[0], p[1])
		}
	}
}

// TestDecideStageRefused: a refused first stage ends the run with exit 5
// and the console's sentence, with no retry, whatever the next view shows:
// a refusal wrote nothing, so a move there is someone else's. The refusal
// is consumed by the next Decide, so it never colours a later tick.
func TestDecideStageRefused(t *testing.T) {
	p := DefaultPolicy()
	m := play(t, p, NewMemory(""), []step{{0, none(nil), Post{Verb: VerbStage}}})
	got, _ := Decide(none(nil), p, m.Refused("the instance is not in a region"), at(2))
	if want := (Done{Exit: ExitRefused, Reason: "the instance is not in a region"}); got != Action(want) {
		t.Fatalf("Decide = %#v, want %#v", got, want)
	}
	// Someone staged between the run's read and its stage, so the door
	// refused the run's create-only stage: their move is not adopted.
	m2 := play(t, p, NewMemory(""), []step{{0, none(nil), Post{Verb: VerbStage}}})
	theirs := View{State: StateStaging, ID: tOther, StagedAt: 5}
	got, m2 = Decide(theirs, p, m2.Refused("a move to uk is already offline-staging"), at(2))
	if want := (Done{Exit: ExitRefused, Reason: "a move to uk is already offline-staging"}); got != Action(want) {
		t.Fatalf("Decide = %#v, want %#v", got, want)
	}
	if m2.Bound() != "" {
		t.Fatalf("bound to %q after a refused stage", m2.Bound())
	}
}

// TestDecideNeverAdoptsAfterItsStage: the run binds only from its stage's
// reply (Step). When that reply was lost or could not be read, a move the
// next view shows may be the run's or someone else's: the run stops (exit
// 4) and writes nothing, for an operator to resume by id.
func TestDecideNeverAdoptsAfterItsStage(t *testing.T) {
	p := DefaultPolicy()
	for _, v := range []View{
		staging(5, false, 0),
		staging(5, true, 10),
		withNext(staging(5, true, 10), VerbStart),
		tv(StateStopping),
		withNext(tv(StateReverting), VerbFinish),
	} {
		m := play(t, p, NewMemory(""), []step{{0, none(nil), Post{Verb: VerbStage}}})
		got, m := Decide(v, p, m, at(2))
		if want := (Done{Exit: ExitStopped, Reason: ReasonStageUncertain}); got != Action(want) {
			t.Fatalf("%s: Decide = %#v, want %#v", v.State, got, want)
		}
		if m.Bound() != "" {
			t.Fatalf("%s: bound to %q", v.State, m.Bound())
		}
	}
}

// TestDecideStageCapsCountWhatTheyName (finding 9): only answered rounds
// over 1 MiB count towards the five-round cap whose sentence (OR23) says
// "each still copied over 1 MB". Restages for any other reason (a small
// round that went stale before start, a restage the console refused or
// that wrote nothing) are bounded on their own, by MaxStageAttempts, with
// their own reason.
func TestDecideStageCapsCountWhatTheyName(t *testing.T) {
	p := DefaultPolicy()
	// Small rounds that each go stale before start: never OR23's reason.
	m := NewMemory(tID)
	steps := []step{}
	now := 0.0
	for r := int64(1); r <= int64(p.MaxStageAttempts); r++ {
		steps = append(steps,
			step{at(now), staging(r, false, 10), Wait{}},
			step{at(now + 2), staging(r, true, 10), Wait{}},
			step{at(now + 70), withNext(staging(r, true, 10), VerbStart), Post{Verb: VerbStage}},
		)
		now += 72
	}
	r := int64(p.MaxStageAttempts) + 1
	steps = append(steps,
		step{at(now), staging(r, false, 10), Wait{}},
		step{at(now + 2), staging(r, true, 10), Wait{}},
		step{at(now + 70), withNext(staging(r, true, 10), VerbStart), Post{Verb: VerbAbort, Reason: ReasonStageAttempts}},
	)
	play(t, p, m, steps)

	// A big round, then restages the console refuses (the request never
	// moves): one big round counted, the rest are tries.
	m = play(t, p, NewMemory(tID), []step{
		{0, staging(5, false, 0), Wait{}},
		{at(2), staging(5, true, 2*mib), Post{Verb: VerbStage}},
	})
	steps = nil
	for i := 1; i <= p.MaxStageAttempts; i++ {
		steps = append(steps, step{at(float64(2 + 2*i)), staging(5, true, 2*mib), Post{Verb: VerbStage}})
	}
	steps = append(steps, step{at(float64(4 + 2*p.MaxStageAttempts)), staging(5, true, 2*mib), Post{Verb: VerbAbort, Reason: ReasonStageAttempts}})
	play(t, p, m, steps)

	// Four big rounds and nine stale small ones: neither cap is reached.
	m = NewMemory(tID)
	now = 0
	req := int64(1)
	for i := 0; i < 4; i++ {
		m = play(t, p, m, []step{
			{at(now), staging(req, false, 0), Wait{}},
			{at(now + 2), staging(req, true, 2*mib), Post{Verb: VerbStage}},
		})
		req++
		now += 4
	}
	for i := 0; i < 9; i++ {
		m = play(t, p, m, []step{
			{at(now), staging(req, false, 10), Wait{}},
			{at(now + 2), staging(req, true, 10), Wait{}},
			{at(now + 70), withNext(staging(req, true, 10), VerbStart), Post{Verb: VerbStage}},
		})
		req++
		now += 72
	}
	play(t, p, m, []step{
		{at(now), staging(req, false, 10), Wait{}},
		{at(now + 2), withNext(staging(req, true, 10), VerbStart), Post{Verb: VerbStart}},
	})
}
