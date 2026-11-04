package host

import (
	"errors"
	"time"
)

// edgesLoopState is edgesFileLoop's per-tick decision: the registry and
// timer schedule, plus, with the asset cache armed, a pass whenever an
// assets rewrite comes due.
type edgesLoopState struct {
	sched    *edgesFileSchedule
	schedDue bool
	assetDue bool
}

// due reports whether to run a pass on this tick.
func (s *edgesLoopState) due(now time.Time, fp string, fpOK bool) bool {
	return s.dueWith(now, fp, fpOK, false)
}

// dueWith is due with the asset cache's own reason to publish: assetsDue is
// assetPolicy.rewriteDue. An assets pass is a publication like any other:
// it waits out the schedule's retry backoff after a failed write and moves
// it with its own outcome, so a bucket that refuses every write is not
// asked on every tick. It is never the timer's.
func (s *edgesLoopState) dueWith(now time.Time, fp string, fpOK, assetsDue bool) bool {
	s.schedDue = s.sched.due(now, fp, fpOK)
	s.assetDue = assetsDue && !now.Before(s.sched.retryAt)
	return s.schedDue || s.assetDue
}

// timed reports whether the pass due just allowed is the timer's.
func (s *edgesLoopState) timed() bool { return s.schedDue && s.sched.timed }

// done records the pass's outcome. Every pass, assets passes included,
// goes through the schedule: a failure advances its backoff, and a success
// clears it and records the fingerprint the pass published. An assets pass
// is never the timer's (due cleared timed), so the timer does not move.
func (s *edgesLoopState) done(now time.Time, ok bool) {
	if s.schedDue || s.assetDue {
		s.sched.done(now, ok)
	}
}

func (s *edgesLoopState) donePublication(now time.Time, err error) {
	s.done(now, err == nil)
	if errors.Is(err, errGroupReadersNotReady) {
		s.sched.retryAt = now.Add(min(s.sched.retryAt.Sub(now), 30*time.Second))
		s.sched.backoff = min(s.sched.backoff, 30*time.Second)
	}
}
