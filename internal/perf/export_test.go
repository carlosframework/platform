package perf

import "time"

// SetClock makes c read the time from clock, for the middleware's own
// first-byte, total and span times and for the log throttle. Tests only.
func SetClock(c *Recorder, clock func() time.Time) { c.clock = clock }
