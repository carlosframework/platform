package interactive

import (
	"testing"
	"time"
)

// SinceText is the one wording for how long a session has been open, used
// by the console's busy refusal and `carlos apps interactive`.
func TestSinceText(t *testing.T) {
	start := time.Date(2026, 12, 4, 14, 2, 30, 0, time.UTC)
	for _, tc := range []struct {
		after time.Duration
		want  string
	}{
		{-time.Minute, "14:02 UTC (under a minute ago)"}, // a clock behind the start reads as now
		{0, "14:02 UTC (under a minute ago)"},
		{59 * time.Second, "14:02 UTC (under a minute ago)"},
		{time.Minute, "14:02 UTC (1 minute ago)"},
		{12*time.Minute + 59*time.Second, "14:02 UTC (12 minutes ago)"},
		{time.Hour, "14:02 UTC (1 hour ago)"},
		{time.Hour + time.Minute, "14:02 UTC (1 hour 1 minute ago)"},
		{2*time.Hour + 5*time.Minute, "14:02 UTC (2 hours 5 minutes ago)"},
		{6 * time.Hour, "14:02 UTC (6 hours ago)"},
		{10 * time.Hour, "2026-12-04 14:02 UTC (10 hours ago)"}, // past midnight UTC: the date too
	} {
		if got := SinceText(start, start.Add(tc.after)); got != tc.want {
			t.Errorf("after %v: got %q, want %q", tc.after, got, tc.want)
		}
	}
	// Any zone in, UTC out.
	zoned := time.FixedZone("x", 3600)
	if got, want := SinceText(start.In(zoned), start.Add(time.Minute)), "14:02 UTC (1 minute ago)"; got != want {
		t.Errorf("zoned start: got %q, want %q", got, want)
	}
}
