package main

import (
	"os"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// The deadline container (spec §5.5, astra R5-1 and R7-1). ECS stops the
// whole task when this essential container exits, so its exit is what
// bounds a conversion. It sleeps until the earlier of its own start plus
// the job's relative deadline and the grant's absolute expiry less the
// 30 s stop grace, then exits DeadlineExitReached. It exits
// DeadlineExitReached at once when that moment has already passed (a task
// that waited in PENDING past its grant never converts),
// DeadlineExitStopped on SIGTERM (ECS stopping the task after codec
// exits), and DeadlineExitBadInput at once on anything it cannot read.
// Every outcome is an exit, so every outcome ends the task: there is no
// path on which a bad or missing value leaves the task running unbounded.
//
// It prints nothing and listens on nothing; it imports only os (for the
// signal type), strconv, time and internal/media, which
// TestDeadlineFilePrintsAndListensOnNothing holds.

// maxDeadlineS is the largest relative deadline the console sends,
// media.MaxDeadline (50 minutes) in seconds.
const maxDeadlineS = int64(media.MaxDeadline / time.Second)

// maxExpiryUnix is 9999-12-31T23:59:59Z. A larger expiry is not a time
// the console could have minted, and past it time.Unix's arithmetic can
// wrap, so it is refused as bad input rather than trusted to wrap safely.
const maxExpiryUnix = 253402300799

// wallCheckEvery is how often the wait reads the wall clock against the
// grant's wall end. 1 s: the wall leg overshoots by at most one period,
// which stays far inside the 30 s stop grace, and one clock read a second
// costs nothing measurable. A longer period would only widen the
// overshoot after a VM pause or a forward clock step.
const wallCheckEvery = time.Second

// deadlinePlan is what the container decided from its two values and its
// start, before any wait.
type deadlinePlan struct {
	// Wait is false when the container exits at once with Exit.
	Wait bool
	Exit int
	// Sleep is media.DeadlineSleep from the start: the earlier of the
	// relative deadline and the expiry less the stop grace. The wait
	// times it on the monotonic clock.
	Sleep time.Duration
	// WallEnd is the expiry less the stop grace, an instant of the wall
	// clock with no monotonic reading.
	WallEnd time.Time
}

// planDeadline reads media.DeadlineEnv (whole seconds, 1..3000) and
// media.ExpiryEnv (Unix seconds, 1..maxExpiryUnix), both canonical
// decimal: no sign, no leading zero, no space. It reads now once, as the
// start. Bad input exits DeadlineExitBadInput at once; a sleep of 0 or
// less exits DeadlineExitReached at once.
func planDeadline(getenv func(string) string, now func() time.Time) deadlinePlan {
	deadlineS, ok := parseCanonical(getenv(media.DeadlineEnv), maxDeadlineS)
	if !ok {
		return deadlinePlan{Exit: media.DeadlineExitBadInput}
	}
	expiryUnix, ok := parseCanonical(getenv(media.ExpiryEnv), maxExpiryUnix)
	if !ok {
		return deadlinePlan{Exit: media.DeadlineExitBadInput}
	}
	expiry := time.Unix(expiryUnix, 0)
	// The sleep is at most the relative deadline whatever the expiry
	// says: DeadlineSleep takes the earlier of the two ends.
	d := media.DeadlineSleep(now(), time.Duration(deadlineS)*time.Second, expiry)
	if d <= 0 {
		return deadlinePlan{Exit: media.DeadlineExitReached}
	}
	return deadlinePlan{Wait: true, Sleep: d, WallEnd: expiry.Add(-media.StopGrace)}
}

// runDeadline is the deadline container's whole program: plan, then
// wait. stop delivers SIGTERM.
func runDeadline(getenv func(string) string, now func() time.Time, stop <-chan os.Signal) int {
	p := planDeadline(getenv, now)
	if !p.Wait {
		return p.Exit
	}
	timer := time.NewTimer(p.Sleep)
	defer timer.Stop()
	tick := time.NewTicker(wallCheckEvery)
	defer tick.Stop()
	return waitDeadline(p, now, timer.C, tick.C, stop)
}

// waitDeadline waits on two legs and exits DeadlineExitReached on
// whichever ends first:
//
//   - the monotonic leg: a fire on timer, which runDeadline makes a
//     time.Timer of p.Sleep (tests pass a channel they fire by hand). A
//     wall-clock step neither shortens nor lengthens it, so a backward
//     step cannot extend the run past start plus the deadline.
//   - the wall leg: on each tick, now() at or past p.WallEnd. A forward
//     step, or a VM paused while the monotonic clock stood still, ends
//     the run early, never late, against the grant's expiry.
//
// SIGTERM on stop exits DeadlineExitStopped.
func waitDeadline(p deadlinePlan, now func() time.Time, timer, tick <-chan time.Time, stop <-chan os.Signal) int {
	for {
		select {
		case <-timer:
			return media.DeadlineExitReached
		case <-stop:
			return media.DeadlineExitStopped
		case <-tick:
			// Round(0) drops any monotonic reading, so the comparison
			// is by the wall clock.
			if !now().Round(0).Before(p.WallEnd) {
				return media.DeadlineExitReached
			}
		}
	}
}

// parseCanonical reads s as a decimal integer in 1..max, written the one
// way strconv.FormatInt writes it. The console writes both values with
// FormatInt, so anything else ("+5", "05", " 5", "1e3", "5.0") did not
// come from it and is refused.
func parseCanonical(s string, max int64) (int64, bool) {
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v < 1 || v > max || strconv.FormatInt(v, 10) != s {
		return 0, false
	}
	return v, true
}
