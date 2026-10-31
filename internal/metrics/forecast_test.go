package metrics

import (
	"testing"
	"time"
)

const gib = uint64(1) << 30

// diskSeries builds n one-minute points ending at now, used bytes following
// usedAt(minutesAgo).
func diskSeries(now time.Time, n int, total uint64, usedAt func(minsAgo int) uint64) []DiskPoint {
	pts := make([]DiskPoint, 0, n)
	for i := n - 1; i >= 0; i-- {
		pts = append(pts, DiskPoint{At: now.Add(-time.Duration(i) * time.Minute), UsedBytes: usedAt(i), TotalBytes: total})
	}
	return pts
}

func TestDiskTrendSteadyFill(t *testing.T) {
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	// +1 GiB/h for 6 h, 50 GiB used now on a 100 GiB disk: 50 h to full.
	pts := diskSeries(now, 360, 100*gib, func(m int) uint64 {
		return 50*gib - uint64(float64(m)/60*float64(gib))
	})
	v, eta := DiskTrend(pts, now)
	if v != TrendGrowing {
		t.Fatalf("want TrendGrowing, got %v", v)
	}
	if eta < 49.5 || eta > 50.5 {
		t.Fatalf("want ETA 50 +-0.5 h, got %v", eta)
	}
}

func TestDiskTrendBurstThenFlat(t *testing.T) {
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	// A 20 GiB jump 5 h ago, flat since, on 100 GiB with 50 used. A burst is
	// not growth: it must not forecast a fill (spec §6.3).
	pts := diskSeries(now, 360, 100*gib, func(m int) uint64 {
		if m > 300 {
			return 30 * gib
		}
		return 50 * gib
	})
	if v, eta := DiskTrend(pts, now); v != TrendNoGrowth {
		t.Fatalf("want TrendNoGrowth, got %v (eta %v)", v, eta)
	}
}

func TestDiskTrendBurstMidWindow(t *testing.T) {
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	// The same 20 GiB jump in the middle of the window, where the most pairs
	// straddle it: 4 h ago and 2 h ago. (Within about 20 minutes of the exact
	// centre the median turns slightly positive; see DiskTrend.)
	for _, minsAgo := range []int{240, 120} {
		pts := diskSeries(now, 360, 100*gib, func(m int) uint64 {
			if m > minsAgo {
				return 30 * gib
			}
			return 50 * gib
		})
		if v, eta := DiskTrend(pts, now); v != TrendNoGrowth {
			t.Fatalf("step %d min ago: want TrendNoGrowth, got %v (eta %v)", minsAgo, v, eta)
		}
	}
}

func TestDiskTrendTooShort(t *testing.T) {
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	growing := func(m int) uint64 { return 50*gib - uint64(m)*(gib/10) }

	// 90 minutes of points: under 2 h of span.
	if v, _ := DiskTrend(diskSeries(now, 90, 100*gib, growing), now); v != TrendUnknown {
		t.Fatalf("under 2 h of span: want TrendUnknown, got %v", v)
	}
	// 3 h of span but only 20 points (gaps): under 30 points.
	sparse := diskSeries(now, 20, 100*gib, func(m int) uint64 { return 50*gib - uint64(m)*gib })
	for i := range sparse {
		sparse[i].At = now.Add(-time.Duration(19-i) * 10 * time.Minute)
	}
	if v, _ := DiskTrend(sparse, now); v != TrendUnknown {
		t.Fatalf("under 30 points: want TrendUnknown, got %v", v)
	}
	if v, _ := DiskTrend(nil, now); v != TrendUnknown {
		t.Fatalf("no points: want TrendUnknown, got %v", v)
	}
	// Points older than 6 h do not count towards the span.
	old := diskSeries(now.Add(-7*time.Hour), 360, 100*gib, growing)
	if v, _ := DiskTrend(old, now); v != TrendUnknown {
		t.Fatalf("all points older than 6 h: want TrendUnknown, got %v", v)
	}
}

func TestDiskTrendShrinking(t *testing.T) {
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	pts := diskSeries(now, 360, 100*gib, func(m int) uint64 {
		return 50*gib + uint64(float64(m)/60*float64(gib))
	})
	if v, _ := DiskTrend(pts, now); v != TrendNoGrowth {
		t.Fatalf("want TrendNoGrowth, got %v", v)
	}
	// Exactly flat is no growth too.
	flat := diskSeries(now, 360, 100*gib, func(int) uint64 { return 50 * gib })
	if v, eta := DiskTrend(flat, now); v != TrendNoGrowth || eta != 0 {
		t.Fatalf("flat: want TrendNoGrowth and eta 0, got %v %v", v, eta)
	}
}
