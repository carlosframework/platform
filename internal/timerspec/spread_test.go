package timerspec

import (
	"fmt"
	"sort"
	"testing"
	"time"
)

// peakInWindow is the most offsets that fall in any window of the given
// width, the period taken as a circle: what a box sees awake at once when
// each tick earns its instance one idle window.
func peakInWindow(offsets []time.Duration, period, window time.Duration) int {
	sorted := append([]time.Duration(nil), offsets...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	peak := 0
	for i, start := range sorted {
		n := 0
		for j := range sorted {
			d := sorted[(i+j)%len(sorted)] - start
			if d < 0 {
				d += period
			}
			if d < window {
				n++
			}
		}
		if n > peak {
			peak = n
		}
	}
	return peak
}

func TestSpreadOffsetIsUniformAcrossThePeriod(t *testing.T) {
	for _, tc := range []struct {
		n      int
		period time.Duration
		format string
	}{
		{100, time.Hour, "t%03d.jam.oncarlos.com"},
		{100, time.Hour, "customer-%d.example.com"},
		{100, 5 * time.Minute, "t%03d.jam.oncarlos.com"},
		{1000, 24 * time.Hour, "i%d.bab.oncarlos.com"},
	} {
		var offsets []time.Duration
		for i := 0; i < tc.n; i++ {
			host := fmt.Sprintf(tc.format, i)
			off := SpreadOffset(host, tc.period)
			if off < 0 || off >= tc.period || off%time.Second != 0 {
				t.Fatalf("SpreadOffset(%q, %s) = %s, want whole seconds in [0, period)", host, tc.period, off)
			}
			if again := SpreadOffset(host, tc.period); again != off {
				t.Fatalf("SpreadOffset(%q) = %s then %s", host, off, again)
			}
			offsets = append(offsets, off)
		}
		peak := peakInWindow(offsets, tc.period, tc.period/4)
		t.Logf("%d hosts %q over %s: peak %d in any quarter of the period", tc.n, tc.format, tc.period, peak)
		// Even would be a quarter of them. A hash is not a comb, so allow
		// its clumping, and refuse anything near the stacked 100%.
		if limit := tc.n * 2 / 5; peak > limit {
			t.Errorf("%d hosts %q over %s: %d in one quarter of the period, want at most %d", tc.n, tc.format, tc.period, peak, limit)
		}
	}
}

func TestSpreadOffsetNestsDividingPeriods(t *testing.T) {
	// One hash reduced by each period: an instance's 6h fire is one of its
	// 1h fires, so two schedules wake it once.
	for _, host := range []string{"a.bab.oncarlos.com", "t042.jam.oncarlos.com"} {
		hour, six := SpreadOffset(host, time.Hour), SpreadOffset(host, 6*time.Hour)
		if six%time.Hour != hour {
			t.Errorf("%s: 6h offset %s is not on the 1h offset %s", host, six, hour)
		}
	}
}

func TestOffsetSpecRoundTripsAndRefusesBadOffsets(t *testing.T) {
	for _, s := range []string{"every 1h offset 1234s", "every 5m offset 1s", "every 720h offset 2591999s"} {
		sp, err := ParseSpec(s)
		if err != nil {
			t.Fatalf("%q: %v", s, err)
		}
		if got := sp.String(); got != s {
			t.Errorf("%q → %q", s, got)
		}
	}
	// Offset zero is the boundary, and renders as the plain form.
	if sp, err := ParseSpec("every 1h offset 0s"); err != nil || sp.String() != "every 1h" {
		t.Errorf("offset 0s = %q, %v", sp.String(), err)
	}
	for _, bad := range []string{
		"every 1h offset", "every 1h offset 3600s", "every 1h offset -1s", "every 1h offset 1500ms",
		"every 1h spread 5s", "every 1h offset 5s more", "every 1h offset x",
	} {
		if _, err := ParseSpec(bad); err == nil {
			t.Errorf("ParseSpec(%q) = ok, want error", bad)
		}
	}
}

func TestNextWithAnOffsetIsThePeriodsBoundaryShifted(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	sp := Spec{Kind: KindSchedule, Every: time.Hour, Offset: 20*time.Minute + 34*time.Second}
	for now, want := range map[string]string{
		"2026-08-23T13:07:00Z": "2026-08-23T13:20:34Z", // before this hour's point
		"2026-08-23T13:20:33Z": "2026-08-23T13:20:34Z",
		"2026-08-23T13:20:34Z": "2026-08-23T14:20:34Z", // strictly after now
		"2026-08-23T13:59:59Z": "2026-08-23T14:20:34Z",
	} {
		if got := sp.Next(at(now)); !got.Equal(at(want)) {
			t.Errorf("Next(%s) = %s, want %s", now, got.Format(time.RFC3339), want)
		}
	}
	// Fire after fire, the gap is the period exactly.
	fire := sp.Next(at("2026-08-23T13:07:00Z"))
	for i := 0; i < 5; i++ {
		// The runner computes the next from when the delivery started, a
		// few seconds after the fire.
		next := sp.Next(fire.Add(7 * time.Second))
		if next.Sub(fire) != time.Hour {
			t.Fatalf("fire %d: %s after the last, want 1h", i, next.Sub(fire))
		}
		fire = next
	}
	// No offset is the boundary, as before.
	if got := (Spec{Kind: KindSchedule, Every: 6 * time.Hour}).Next(at("2026-08-23T13:07:00Z")); !got.Equal(at("2026-08-23T18:00:00Z")) {
		t.Errorf("aligned Next = %s", got)
	}
	// An instant before the first offset still gets a fire after it.
	if got := sp.Next(time.Unix(10, 0)); got.Unix() != 1234 {
		t.Errorf("Next(epoch+10s) = %d, want 1234", got.Unix())
	}
}
