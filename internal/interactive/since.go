package interactive

import (
	"fmt"
	"time"
)

// SinceText says when a session opened and how long ago, for the console's
// busy refusal and `carlos apps interactive` (#1678): "14:02 UTC (12
// minutes ago)". The time is UTC; the date is added when now is on a later
// UTC day. A now before start (clock skew) reads as under a minute.
func SinceText(start, now time.Time) string {
	start, now = start.UTC(), now.UTC()
	at := start.Format("15:04") + " UTC"
	if now.Format(time.DateOnly) != start.Format(time.DateOnly) && now.After(start) {
		at = start.Format(time.DateOnly) + " " + at
	}
	return at + " (" + agoText(now.Sub(start)) + ")"
}

// agoText is a duration in hours and minutes, rounded down, then "ago".
func agoText(d time.Duration) string {
	if d < time.Minute {
		return "under a minute ago"
	}
	h, m := int(d/time.Hour), int(d%time.Hour/time.Minute)
	unit := func(n int, one string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %ss", n, one)
	}
	switch {
	case h == 0:
		return unit(m, "minute") + " ago"
	case m == 0:
		return unit(h, "hour") + " ago"
	}
	return unit(h, "hour") + " " + unit(m, "minute") + " ago"
}
