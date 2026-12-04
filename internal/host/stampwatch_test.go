package host

import (
	"runtime"
	"testing"
	"time"
)

func TestStampWatchDue(t *testing.T) {
	var w stampWatch
	t0 := time.Unix(1_000_000, 0)
	if w.watching() || w.due(t0, true) != nil {
		t.Fatal("an empty watch is watching or due")
	}
	w.add([]string{"New.Patrix.Site."}, true, t0)
	if !w.watching() {
		t.Fatal("not watching after add")
	}
	if got := w.due(t0, true); len(got) != 1 || got[0] != "new.patrix.site" {
		t.Fatalf("due on the nudge = %v, want [new.patrix.site]", got)
	}
	// A second nudge inside a second is coalesced; past it, a nudge stamps.
	if got := w.due(t0.Add(500*time.Millisecond), true); got != nil {
		t.Fatalf("due twice in one second: %v", got)
	}
	if got := w.due(t0.Add(2*time.Second), true); len(got) != 1 {
		t.Fatalf("a nudge after a second = %v, want the name", got)
	}
	// Without a nudge, the follow-up waits stampWatchEvery from the last stamp.
	if got := w.due(t0.Add(2*time.Second+stampWatchEvery-time.Second), false); got != nil {
		t.Fatalf("follow-up before stampWatchEvery: %v", got)
	}
	if got := w.due(t0.Add(2*time.Second+stampWatchEvery), false); len(got) != 1 {
		t.Fatalf("follow-up at stampWatchEvery = %v, want the name", got)
	}
	w.settled([]string{"NEW.patrix.site"})
	if w.watching() {
		t.Fatal("still watching a settled name")
	}
}

// A name that never settles (its record is missing) is given up after
// stampWatchFor and left to the ordinary tick; adding it again does not
// restart its clock while it is still watched.
func TestStampWatchGivesUp(t *testing.T) {
	var w stampWatch
	t0 := time.Unix(1_000_000, 0)
	if !w.add([]string{"a.patrix.site"}, true, t0) {
		t.Fatal("a new name was not reported added")
	}
	if w.add([]string{"A.patrix.site."}, true, t0.Add(5*time.Minute)) {
		t.Fatal("a watched name was reported added again")
	}
	if got := w.due(t0.Add(stampWatchFor-time.Second), true); len(got) != 1 {
		t.Fatalf("due just before the limit = %v", got)
	}
	if got := w.due(t0.Add(stampWatchFor), true); got != nil {
		t.Fatalf("due at the limit = %v, want none", got)
	}
	if w.watching() {
		t.Fatal("still watching after the limit")
	}
	// Reported again by a later pass (still never checked): not watched
	// again, and no wake.
	if w.add([]string{"a.patrix.site"}, true, t0.Add(stampWatchFor+time.Minute)) || w.watching() {
		t.Fatal("a spent name started a new watch")
	}
	// Once a report no longer holds it (the tick checked it, or it went),
	// it may be watched again if it ever comes back unchecked.
	// A pass that failed part way reports nothing, and forgets nothing.
	w.add(nil, false, t0.Add(stampWatchFor+2*time.Minute))
	if w.add([]string{"a.patrix.site"}, true, t0.Add(stampWatchFor+3*time.Minute)) {
		t.Fatal("an incomplete pass forgot a spent name")
	}
	w.add(nil, true, t0.Add(stampWatchFor+4*time.Minute))
	if !w.add([]string{"a.patrix.site"}, true, t0.Add(stampWatchFor+5*time.Minute)) {
		t.Fatal("a spent name the reports had dropped could not be watched again")
	}
}

func TestTimerFired(t *testing.T) {
	tm := time.NewTimer(time.Hour)
	defer tm.Stop()
	if timerFired(tm) {
		t.Fatal("an unfired timer read as fired")
	}
	tm.Reset(time.Nanosecond)
	for !timerFired(tm) { // a fired timer is read without blocking
		runtime.Gosched()
	}
	if timerFired(tm) {
		t.Fatal("a fired timer's tick was taken twice")
	}
}

func TestWatchUnstampedNudgesOnce(t *testing.T) {
	// Package-level state: drain whatever an earlier test left.
	select {
	case <-domainsNudge:
	default:
	}
	defer domainStampWatch.settled([]string{"x.patrix.site", "y.patrix.site"})
	watchUnstamped(nil, false, time.Now())
	select {
	case <-domainsNudge:
		t.Fatal("nudged with no names")
	default:
	}
	watchUnstamped([]string{"x.patrix.site"}, false, time.Now())
	watchUnstamped([]string{"y.patrix.site"}, false, time.Now()) // coalesces, never blocks
	select {
	case <-domainsNudge:
	default:
		t.Fatal("no nudge after names were watched")
	}
	// Reported again by a later alias pass: already watched, no wake.
	watchUnstamped([]string{"x.patrix.site"}, false, time.Now())
	select {
	case <-domainsNudge:
		t.Fatal("a name already watched woke the loop again")
	default:
	}
	select {
	case <-domainsNudge:
		t.Fatal("two nudges queued")
	default:
	}
}

// A stamp that moved makes an edges-file pass due though the fingerprint,
// which leaves stamps out, has not moved; a successful pass clears it, and a
// failed one keeps it for the retry.
func TestEdgesLoopStampsChanged(t *testing.T) {
	t0 := time.Unix(1_000_000, 0)
	s := &edgesLoopState{sched: newEdgesFileSchedule(t0, func() time.Duration { return 5 * time.Minute })}
	if s.dueWith(t0, "fp", true, false) {
		t.Fatal("due on the baseline tick")
	}
	s.stampsChanged()
	if !s.dueWith(t0.Add(2*time.Second), "fp", true, false) {
		t.Fatal("not due after a stamp moved")
	}
	s.done(t0.Add(2*time.Second), false)
	if s.dueWith(t0.Add(3*time.Second), "fp", true, false) {
		t.Fatal("due inside the retry backoff")
	}
	if !s.dueWith(t0.Add(5*time.Second), "fp", true, false) {
		t.Fatal("a failed pass dropped the stamp change")
	}
	s.done(t0.Add(5*time.Second), true)
	if s.dueWith(t0.Add(7*time.Second), "fp", true, false) {
		t.Fatal("still due after a successful pass")
	}
}

func TestEdgeIPsForReadsOnceAMinute(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	reads := 0
	answer := []string{}
	ips := edgeIPsFor(func() []string { reads++; return answer }, func() time.Time { return now })
	if got := ips(); len(got) != 0 || reads != 1 {
		t.Fatalf("unknown set: %v after %d reads", got, reads)
	}
	answer = []string{"203.0.113.7"}
	if got := ips(); len(got) != 1 || reads != 2 {
		t.Fatalf("an unknown set is asked again: %v after %d reads", got, reads)
	}
	now = now.Add(59 * time.Second)
	if ips(); reads != 2 {
		t.Fatalf("read again inside the minute (%d reads)", reads)
	}
	now = now.Add(time.Second)
	if ips(); reads != 3 {
		t.Fatalf("not read again after the minute (%d reads)", reads)
	}
}
