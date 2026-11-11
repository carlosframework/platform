package console

import (
	"runtime"
	"time"

	"golang.org/x/sys/unix"
)

// scaleCost is the CPU time run takes on its own OS thread. A scale
// query's budget is what the query costs, and the gate runs many test
// processes side by side, so on a saturated CI worker even the best of
// several wall-clock runs measured the scheduler: OperatorCounts' reads
// came to 183 ms against 150 on CI and 54 ms on an idle machine (#897).
// The thread's CPU clock leaves out the time the thread waited to run.
func scaleCost(run func()) time.Duration {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var before, after unix.Timespec
	if unix.ClockGettime(unix.CLOCK_THREAD_CPUTIME_ID, &before) != nil {
		start := time.Now()
		run()
		return time.Since(start)
	}
	run()
	if unix.ClockGettime(unix.CLOCK_THREAD_CPUTIME_ID, &after) != nil {
		panic("CLOCK_THREAD_CPUTIME_ID failed after succeeding")
	}
	return time.Duration(after.Nano() - before.Nano())
}
