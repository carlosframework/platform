package instancectl

import (
	"context"
	"slices"
	"testing"
	"time"
)

// A failed probe is retried soon, backing off to ProbeEvery; a passing one
// waits the full interval. On v0.34.37 dev demo box-1 the startup probe
// failed while the update's journal was still on disk, and every demo build
// was refused until the next five-minute probe.
func TestProbeScheduleRetriesFailuresSooner(t *testing.T) {
	const every = 5 * time.Minute
	// Verdicts after each run: fail, fail, fail, pass, pass, fail, then
	// failures until the backoff reaches the interval.
	verdicts := []bool{false, false, false, false, true, true, false, false, false, false, false, false, false}
	var waits []time.Duration
	runs := 0
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := func() bool { return verdicts[runs] }
	run := func(context.Context) {
		runs++
		if runs == len(verdicts)-1 {
			cancel()
		}
	}
	after := func(d time.Duration) <-chan time.Time {
		if ctx.Err() != nil {
			return nil // never fires: the loop must leave on ctx
		}
		waits = append(waits, d)
		c := make(chan time.Time, 1)
		c <- time.Time{}
		return c
	}
	probeSchedule(ctx, run, ready, every, after)
	s := 10 * time.Second
	want := []time.Duration{s, 2 * s, 4 * s, 8 * s, every, every, s, 2 * s, 4 * s, 8 * s, 16 * s, every}
	if !slices.Equal(waits, want) {
		t.Fatalf("waits\n got %v\nwant %v", waits, want)
	}
}
