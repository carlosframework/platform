//go:build !linux

package console

import "time"

// scaleCost is wall-clock time where there is no per-thread CPU clock;
// the budgets are enforced on CI, which is Linux.
func scaleCost(run func()) time.Duration {
	start := time.Now()
	run()
	return time.Since(start)
}
