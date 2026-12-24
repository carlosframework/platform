package offlinerun

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

// fakeDoors answers each status read with the next view (the last repeats,
// errors where errs says) and each POST with answer(verb). log records
// every call in order.
type fakeDoors struct {
	views  []View
	errs   map[int]bool // status read n (0-based) fails
	reads  int
	answer func(verb string) Answer
	log    []string
	// during, when set, runs inside status read n (0-based): a Ctrl-C
	// that lands while the read is on the wire.
	during func(n int)
}

func (f *fakeDoors) Status(context.Context) (View, error) {
	n := f.reads
	f.reads++
	f.log = append(f.log, "status")
	if f.during != nil {
		f.during(n)
	}
	if f.errs[n] {
		return View{}, errors.New("no answer")
	}
	if n >= len(f.views) {
		n = len(f.views) - 1
	}
	return f.views[n], nil
}

func (f *fakeDoors) Post(_ context.Context, verb, id string) Answer {
	f.log = append(f.log, verb+" "+id)
	if f.answer == nil {
		return Answer{Accepted: true}
	}
	return f.answer(verb)
}

func (f *fakeDoors) Nudge(_ context.Context, id string) Answer {
	f.log = append(f.log, "nudge "+id)
	return Answer{Accepted: true}
}

// nopWatch records the interrupts it saw.
type nopWatch struct {
	interrupts []Interrupt
	unread     []string // each Unread as "<limited> <down>"
}

func (*nopWatch) Saw(View)                     {}
func (*nopWatch) Acting(Action, Memory)        {}
func (*nopWatch) Withdrawn(Action)             {}
func (*nopWatch) Acted(Action, Result, Memory) {}
func (w *nopWatch) Interrupted(i Interrupt, _ Memory) {
	w.interrupts = append(w.interrupts, i)
}
func (w *nopWatch) Unread(limited bool, down time.Duration) {
	w.unread = append(w.unread, fmt.Sprintf("%v %s", limited, down))
}

// testRunner is a Runner on fake time: each poll advances the clock by Poll
// and fires at once.
func testRunner(d Doors, probe func() int) (*Runner, *nopWatch) {
	var now time.Duration
	waits := 0
	w := &nopWatch{}
	r := &Runner{
		Doors:  d,
		Probe:  func(context.Context) int { return probe() },
		Policy: DefaultPolicy(),
		Clock:  func() time.Duration { return now },
		After: func(d time.Duration) <-chan time.Time {
			// Fake time never runs out: a run that does not end fails
			// here instead of spinning.
			if waits++; waits > 20000 {
				panic("the run made 20000 waits and did not end")
			}
			now += d
			c := make(chan time.Time, 1)
			c <- time.Time{}
			return c
		},
		Poll:  DefaultPoll,
		Watch: w,
	}
	return r, w
}

func TestRunNoAnswerIsFollowedByAStatusRead(t *testing.T) {
	sealing := tv(StateSealing)
	d := &fakeDoors{
		views: []View{withNext(tv(StateStopping), VerbSeal), sealing, none(&Outcome{ID: tID, Outcome: OutcomeAborted})},
		answer: func(verb string) Answer {
			return Answer{} // the seal committed; its reply was lost
		},
	}
	r, _ := testRunner(d, func() int { return 200 })
	done, _, err := r.Run(context.Background(), NewMemory(tID))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"status", "seal " + tID, "status", "status"}
	if !reflect.DeepEqual(d.log, want) {
		t.Fatalf("calls %q, want %q", d.log, want)
	}
	if done.Exit != ExitAborted {
		t.Fatalf("done = %#v", done)
	}
}

func TestRunRefusedFirstStageExits5(t *testing.T) {
	d := &fakeDoors{
		views:  []View{none(nil)},
		answer: func(string) Answer { return Answer{Refused: true, Sentence: "another move is in flight"} },
	}
	r, _ := testRunner(d, func() int { return 200 })
	done, _, err := r.Run(context.Background(), NewMemory(""))
	if err != nil {
		t.Fatal(err)
	}
	if want := (Done{Exit: ExitRefused, Reason: "another move is in flight"}); done != want {
		t.Fatalf("done = %#v, want %#v", done, want)
	}
	if want := []string{"status", "stage ", "status"}; !reflect.DeepEqual(d.log, want) {
		t.Fatalf("calls %q, want %q", d.log, want)
	}
}

func TestRunStatusErrors(t *testing.T) {
	// Before any view: DefaultFirstReads failures in a row end the run
	// with the error, nothing sent; fewer are ridden out.
	d := &fakeDoors{views: []View{none(nil)}, errs: map[int]bool{0: true, 1: true, 2: true, 3: true, 4: true}}
	r, _ := testRunner(d, func() int { return 200 })
	if _, _, err := r.Run(context.Background(), NewMemory("")); err == nil {
		t.Fatal("first status reads that failed did not end the run")
	}
	if len(d.log) != DefaultFirstReads {
		t.Fatalf("calls %q", d.log)
	}
	d = &fakeDoors{views: []View{none(&Outcome{ID: tID, Outcome: OutcomeDone})}, errs: map[int]bool{0: true, 1: true, 2: true, 3: true}}
	r, _ = testRunner(d, func() int { return 200 })
	if done, _, err := r.Run(context.Background(), NewMemory(tID)); err != nil || done.Exit != ExitDone {
		t.Fatalf("done %#v, err %v", done, err)
	}
	// After one: ridden out.
	d = &fakeDoors{
		views: []View{tv(StateSealing), tv(StateSealing), tv(StateSealing), none(&Outcome{ID: tID, Outcome: OutcomeDone})},
		errs:  map[int]bool{1: true, 2: true},
	}
	r, _ = testRunner(d, func() int { return 200 })
	done, _, err := r.Run(context.Background(), offline(StateSealing, 0))
	if err != nil || done.Exit != ExitDone {
		t.Fatalf("done %#v, err %v", done, err)
	}
}

func TestRunCtrlC(t *testing.T) {
	// The first Ctrl-C before open aborts and follows to finish.
	d := &fakeDoors{views: []View{
		tv(StateSealing),
		withNext(tv(StateSealed), VerbFlip),
		withNext(tv(StateReverting), VerbFinish),
		none(&Outcome{ID: tID, Outcome: OutcomeAborted}),
	}}
	r, w := testRunner(d, func() int { return 200 })
	r.Interrupts = NewInterrupts()
	// The Ctrl-C lands during the first sleep: After never fires.
	after := r.After
	first := true
	r.After = func(dd time.Duration) <-chan time.Time {
		if first {
			first = false
			r.Interrupts.Add()
			return nil
		}
		return after(dd)
	}
	done, _, err := r.Run(context.Background(), offline(StateSealing, 0))
	if err != nil || done.Exit != ExitAborted {
		t.Fatalf("done %#v, err %v", done, err)
	}
	if got := strings.Join(d.log, ","); got != "status,status,abort "+tID+",status,finish "+tID+",status" {
		t.Fatalf("calls %s", got)
	}
	if !reflect.DeepEqual(w.interrupts, []Interrupt{InterruptAbort}) {
		t.Fatalf("interrupts %v", w.interrupts)
	}

	// The second stops watching: exit 4, nothing more sent.
	d = &fakeDoors{views: []View{tv(StateSealing)}, answer: func(string) Answer { return Answer{} }}
	r, w = testRunner(d, func() int { return 200 })
	r.Interrupts = NewInterrupts()
	sleeps := 0
	r.After = func(time.Duration) <-chan time.Time {
		sleeps++
		if sleeps <= 2 {
			r.Interrupts.Add()
		}
		return nil
	}
	done, _, _ = r.Run(context.Background(), offline(StateSealing, 0))
	if done != (Done{Exit: ExitStopped, Reason: ReasonStoppedWatching}) {
		t.Fatalf("done %#v", done)
	}
	if !reflect.DeepEqual(w.interrupts, []Interrupt{InterruptAbort, InterruptStop}) {
		t.Fatalf("interrupts %v", w.interrupts)
	}
	if got := strings.Join(d.log, ","); got != "status,status,abort "+tID {
		t.Fatalf("calls %s", got)
	}

	// Once open was accepted, a Ctrl-C undoes nothing.
	d = &fakeDoors{views: []View{withNext(tv(StateLanded), VerbOpen), tv(StateLanded)}}
	r, w = testRunner(d, func() int { return 200 })
	r.Interrupts = NewInterrupts()
	r.After = func(time.Duration) <-chan time.Time {
		r.Interrupts.Add()
		return nil
	}
	done, _, _ = r.Run(context.Background(), offline(StateLanded, 0))
	if done != (Done{Exit: ExitStopped, Reason: ReasonStoppedWatching}) {
		t.Fatalf("done %#v", done)
	}
	if !reflect.DeepEqual(w.interrupts, []Interrupt{InterruptAfterOpen}) {
		t.Fatalf("interrupts %v", w.interrupts)
	}
	for _, c := range d.log {
		if strings.HasPrefix(c, "abort") {
			t.Fatalf("aborted after open: %q", d.log)
		}
	}
}

// TestRunCtrlCOpenUncertain: an open whose answer never came may have
// committed, so a Ctrl-C then never aborts; and since it may not have, the
// run does not say the instance is served (finding 3): InterruptOpenUncertain.
func TestRunCtrlCOpenUncertain(t *testing.T) {
	d := &fakeDoors{views: []View{withNext(tv(StateLanded), VerbOpen), tv(StateLanded)}, answer: func(string) Answer { return Answer{} }}
	r, w := testRunner(d, func() int { return 200 })
	r.Interrupts = NewInterrupts()
	r.After = func(time.Duration) <-chan time.Time {
		r.Interrupts.Add()
		return nil
	}
	done, _, _ := r.Run(context.Background(), offline(StateLanded, 0))
	if done != (Done{Exit: ExitStopped, Reason: ReasonStoppedWatching}) {
		t.Fatalf("done %#v", done)
	}
	if !reflect.DeepEqual(w.interrupts, []Interrupt{InterruptOpenUncertain}) {
		t.Fatalf("interrupts %v", w.interrupts)
	}
	if got := strings.Join(d.log, ","); got != "status,open "+tID {
		t.Fatalf("calls %s", got)
	}
}

// TestRunCtrlCDuringStatusRead (finding 2): a first Ctrl-C that lands while
// a status read is on the wire is taken before anything is decided from
// that read. A read that answers landed with next open becomes an abort,
// never an open.
func TestRunCtrlCDuringStatusRead(t *testing.T) {
	d := &fakeDoors{views: []View{
		withNext(tv(StateLanded), VerbOpen),
		withNext(tv(StateReverting), VerbFinish),
		none(&Outcome{ID: tID, Outcome: OutcomeAborted}),
	}}
	r, w := testRunner(d, func() int { return 200 })
	r.Interrupts = NewInterrupts()
	d.during = func(n int) {
		if n == 0 {
			r.Interrupts.Add()
		}
	}
	done, _, err := r.Run(context.Background(), offline(StateLanded, 0))
	if err != nil || done.Exit != ExitAborted {
		t.Fatalf("done %#v, err %v", done, err)
	}
	if got := strings.Join(d.log, ","); got != "status,abort "+tID+",status,finish "+tID+",status" {
		t.Fatalf("calls %s", got)
	}
	if !reflect.DeepEqual(w.interrupts, []Interrupt{InterruptAbort}) {
		t.Fatalf("interrupts %v", w.interrupts)
	}
	// A read that failed is no different: the Ctrl-C is taken, and the
	// abort goes out after the next read.
	d = &fakeDoors{views: []View{withNext(tv(StateLanded), VerbOpen)}, errs: map[int]bool{0: true}}
	r, _ = testRunner(d, func() int { return 200 })
	r.Interrupts = NewInterrupts()
	d.during = func(n int) {
		if n == 0 {
			r.Interrupts.Add()
		}
	}
	m, stop, err := r.Step(context.Background(), offline(StateLanded, 0))
	if stop != nil || err == nil {
		t.Fatalf("step: stop %#v, err %v", stop, err)
	}
	if _, stop, err = r.Step(context.Background(), m); stop != nil || err != nil {
		t.Fatalf("stop %#v, err %v", stop, err)
	}
	if got := strings.Join(d.log, ","); got != "status,status,abort "+tID {
		t.Fatalf("calls %s", got)
	}
}

// TestRunCtrlCBeforeAnythingSent: a Ctrl-C during the first status read,
// before the run has sent anything, ends it there: exit 4, nothing sent.
func TestRunCtrlCBeforeAnythingSent(t *testing.T) {
	d := &fakeDoors{views: []View{none(nil)}}
	r, w := testRunner(d, func() int { return 200 })
	r.Interrupts = NewInterrupts()
	d.during = func(int) { r.Interrupts.Add() }
	done, _, err := r.Run(context.Background(), NewMemory(""))
	if err != nil || done != (Done{Exit: ExitStopped, Reason: ReasonNothingSent}) {
		t.Fatalf("done %#v, err %v", done, err)
	}
	if got := strings.Join(d.log, ","); got != "status" {
		t.Fatalf("calls %s", got)
	}
	if !reflect.DeepEqual(w.interrupts, []Interrupt{InterruptNothingSent}) {
		t.Fatalf("interrupts %v", w.interrupts)
	}
}

// TestRunLimitedPostIsNotCounted: a POST the rate limit answered (no door
// took it) is not a stage the run made: a Ctrl-C then ends a run that has
// sent nothing.
func TestRunLimitedPostIsNotCounted(t *testing.T) {
	d := &fakeDoors{views: []View{none(nil)}}
	r, w := testRunner(d, func() int { return 200 })
	r.Interrupts = NewInterrupts()
	d.answer = func(string) Answer {
		r.Interrupts.Add()
		return Answer{Limited: true}
	}
	done, m, err := r.Run(context.Background(), NewMemory(""))
	if err != nil || done != (Done{Exit: ExitStopped, Reason: ReasonNothingSent}) || m.Staged() {
		t.Fatalf("done %#v, staged %v, err %v", done, m.Staged(), err)
	}
	if !reflect.DeepEqual(w.interrupts, []Interrupt{InterruptNothingSent}) {
		t.Fatalf("interrupts %v", w.interrupts)
	}
}

func TestRunProbeThenFinish(t *testing.T) {
	open := withNext(tv(StateOpen), VerbFinish)
	d := &fakeDoors{views: []View{open, open, open, none(&Outcome{ID: tID, Outcome: OutcomeDone})}}
	codes := []int{0, 200}
	r, _ := testRunner(d, func() int { c := codes[0]; codes = codes[1:]; return c })
	done, _, err := r.Run(context.Background(), offline(StateLanded, 0))
	if err != nil || done.Exit != ExitDone {
		t.Fatalf("done %#v, err %v", done, err)
	}
	if got := strings.Join(d.log, ","); got != "status,status,status,finish "+tID+",status" {
		t.Fatalf("calls %s", got)
	}
}

// TestRunBindsTheMoveItsStageMade: the stage door's accepted reply names
// the move it made, and the run is bound to it from then on. A second
// operator who aborts that move, finishes it and stages one of their own
// before the run's next read leaves the run looking at another move: it
// stops (exit 4) and sends nothing for it, rather than adopting it.
func TestRunBindsTheMoveItsStageMade(t *testing.T) {
	theirs := View{State: StateStaging, ID: tOther, StagedAt: 5}
	d := &fakeDoors{
		views: []View{none(nil), theirs},
		answer: func(verb string) Answer {
			return Answer{Accepted: true, ID: tID}
		},
	}
	r, _ := testRunner(d, func() int { return 200 })
	done, m, err := r.Run(context.Background(), NewMemory(""))
	if err != nil {
		t.Fatal(err)
	}
	if want := (Done{Exit: ExitStopped, Reason: ReasonOtherMove}); done != want {
		t.Fatalf("done = %#v, want %#v", done, want)
	}
	if m.Bound() != tID {
		t.Fatalf("bound to %q, want %q", m.Bound(), tID)
	}
	if want := []string{"status", "stage ", "status"}; !reflect.DeepEqual(d.log, want) {
		t.Fatalf("calls %q, want %q", d.log, want)
	}
}

// TestRunFirstStageUncertainNeverAdopts: the first stage's reply was lost
// (or accepted with no move it created named): the next view's move is
// not adopted, and nothing more is sent (exit 4). A stage refused because
// someone staged first ends with exit 5, and nothing more is sent either.
func TestRunFirstStageUncertainNeverAdopts(t *testing.T) {
	theirs := View{State: StateStaging, ID: tOther, StagedAt: 5}
	for name, c := range map[string]struct {
		ans  Answer
		want Done
	}{
		"reply lost":           {Answer{}, Done{Exit: ExitStopped, Reason: ReasonStageUncertain}},
		"accepted, no move id": {Answer{Accepted: true}, Done{Exit: ExitStopped, Reason: ReasonStageUncertain}},
		"refused":              {Answer{Refused: true, Sentence: "a move to uk is already offline-staging"}, Done{Exit: ExitRefused, Reason: "a move to uk is already offline-staging"}},
	} {
		t.Run(name, func(t *testing.T) {
			d := &fakeDoors{views: []View{none(nil), theirs}, answer: func(string) Answer { return c.ans }}
			r, _ := testRunner(d, func() int { return 200 })
			done, m, err := r.Run(context.Background(), NewMemory(""))
			if err != nil {
				t.Fatal(err)
			}
			if done != c.want || m.Bound() != "" {
				t.Fatalf("done %#v bound %q, want %#v", done, m.Bound(), c.want)
			}
			if want := []string{"status", "stage ", "status"}; !reflect.DeepEqual(d.log, want) {
				t.Fatalf("calls %q, want %q", d.log, want)
			}
		})
	}
}

// TestRunStatusRefusedForGood (finding 6): a later status read the console
// refuses for good (the Doors say ErrStatusRefused: a revoked token, a
// console that no longer knows the host) ends the run with exit 1 and
// nothing sent, rather than a silent wait for ever. Other failures are
// still ridden out.
func TestRunStatusRefusedForGood(t *testing.T) {
	d := &fakeDoors{views: []View{tv(StateSealing)}}
	gone := false
	r, _ := testRunner(&refusingDoors{fakeDoors: d, gone: &gone}, func() int { return 200 })
	r.After = func(dd time.Duration) <-chan time.Time {
		gone = true
		c := make(chan time.Time, 1)
		c <- time.Time{}
		return c
	}
	done, _, err := r.Run(context.Background(), offline(StateSealing, 0))
	if err != nil || done != (Done{Exit: ExitError, Reason: ReasonStatusRefused}) {
		t.Fatalf("done %#v, err %v", done, err)
	}
	if got := strings.Join(d.log, ","); got != "status,status" {
		t.Fatalf("calls %s", got)
	}
}

// refusingDoors answer every status read with ErrStatusRefused once gone.
type refusingDoors struct {
	*fakeDoors
	gone *bool
}

func (r *refusingDoors) Status(ctx context.Context) (View, error) {
	v, err := r.fakeDoors.Status(ctx)
	if *r.gone {
		return View{}, fmt.Errorf("status: %w", ErrStatusRefused)
	}
	return v, err
}

// TestRunSendsWhenTheAppFirstAnswered: every finish after the probe's first
// 2xx says how long ago that was, worked out as the finish is sent: one sent
// again after a lost answer says the longer time. A run that never probed
// (resumed at finishing) says nothing.
func TestRunSendsWhenTheAppFirstAnswered(t *testing.T) {
	state, reads, lost := StateOpen, 0, false
	w := &fakeWire{}
	w.answer = func(method, tail string, _ any) Exchange {
		switch {
		case method == "GET" && state == StateNone:
			return ok(`{"state":"none","last":{"id":"` + tID + `","outcome":"done"}}`)
		case method == "GET" && state == StateOpen:
			// Reads 1 to 3 are the probes'; the source has parked by the 6th.
			if reads++; reads < 6 {
				return ok(viewJSON(state, ""))
			}
			return ok(viewJSON(state, VerbFinish))
		case method == "GET":
			return ok(viewJSON(state, VerbFinish))
		case tail == "/finish" && !lost:
			lost = true
			return Exchange{}
		case tail == "/finish" && state == StateOpen:
			state = StateFinishing
		case tail == "/finish":
			state = StateNone
		}
		return Exchange{Status: 202, Body: []byte(viewJSON(state, ""))}
	}
	finishes := func() []any {
		var sent []any
		for i, l := range w.log {
			if l == "POST /finish" {
				sent = append(sent, w.bodies[i])
			}
		}
		return sent
	}
	r, _, _ := wireRun(w)
	answers := []int{503, 503, 200}
	r.Probe = func(context.Context) int {
		code := answers[0]
		answers = answers[1:]
		return code
	}
	done, _, err := r.Run(context.Background(), NewMemory(tID))
	if err != nil || done.Exit != ExitDone {
		t.Fatalf("done %#v, err %v", done, err)
	}
	want := []any{
		map[string]any{"id": tID, "served_ago_ms": int64(6000)}, // its answer was lost
		map[string]any{"id": tID, "served_ago_ms": int64(8000)},
		map[string]any{"id": tID, "served_ago_ms": int64(10000)},
	}
	if got := finishes(); !reflect.DeepEqual(got, want) {
		t.Fatalf("finish bodies %v, want %v", got, want)
	}

	// The first answer was not the app's: the run goes on to finish on it, as
	// before, and says nothing about when the app answered.
	state, reads, lost, w.log, w.bodies = StateOpen, 0, true, nil, nil
	r, _, _ = wireRun(w)
	r.FromApp = func() bool { return false }
	if done, _, err := r.Run(context.Background(), NewMemory(tID)); err != nil || done.Exit != ExitDone {
		t.Fatalf("not the app's: done %#v, err %v", done, err)
	}
	if got := finishes(); !reflect.DeepEqual(got, []any{map[string]any{"id": tID}, map[string]any{"id": tID}}) {
		t.Fatalf("not the app's: finish bodies %v", got)
	}

	state, w.log, w.bodies = StateFinishing, nil, nil
	r, _, _ = wireRun(w)
	if done, _, err := r.Run(context.Background(), NewMemory(tID)); err != nil || done.Exit != ExitDone {
		t.Fatalf("resumed: done %#v, err %v", done, err)
	}
	if got := finishes(); !reflect.DeepEqual(got, []any{map[string]any{"id": tID}}) {
		t.Fatalf("resumed at finishing: finish bodies %v", got)
	}
}
