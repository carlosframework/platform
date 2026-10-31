package host

import (
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
)

const gib = uint64(1) << 30

// fillTrend adds n points one minute apart, the last at end, used growing by
// perMinute bytes a point from startUsed, on a 100 GiB disk.
func fillTrend(tr *diskTrend, end time.Time, n int, startUsed, perMinute uint64) {
	for i := 0; i < n; i++ {
		tr.add(metrics.DiskPoint{
			At:         end.Add(-time.Duration(n-1-i) * time.Minute),
			UsedBytes:  startUsed + uint64(i)*perMinute,
			TotalBytes: 100 * gib,
		})
	}
}

// TestDiskTrendRingKeeps360 pins the bound that keeps the O(n^2) fit cheap:
// 400 adds leave the newest 360, oldest first.
func TestDiskTrendRingKeeps360(t *testing.T) {
	var tr diskTrend
	end := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	fillTrend(&tr, end, 400, 10*gib, 1<<20)

	pts := tr.snapshot()
	if len(pts) != 360 {
		t.Fatalf("ring holds %d points, want 360", len(pts))
	}
	if want := end.Add(-359 * time.Minute); !pts[0].At.Equal(want) {
		t.Errorf("oldest point at %v, want %v (the 40 oldest are dropped)", pts[0].At, want)
	}
	if !pts[359].At.Equal(end) {
		t.Errorf("newest point at %v, want %v", pts[359].At, end)
	}
	for i := 1; i < len(pts); i++ {
		if !pts[i].At.After(pts[i-1].At) {
			t.Fatalf("points out of order at %d", i)
		}
	}
}

// TestDiskTrendVerdictIgnoresStaleSeries: a sampler that stalled must not
// forecast from its last good hours.
func TestDiskTrendVerdictIgnoresStaleSeries(t *testing.T) {
	var tr diskTrend
	end := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	fillTrend(&tr, end, 360, 40*gib, gib/60)

	if v, eta := tr.verdict(end); v != metrics.TrendGrowing || eta <= 0 {
		t.Fatalf("fresh series: verdict %v eta %v, want growing", v, eta)
	}
	if v, _ := tr.verdict(end.Add(5 * time.Minute)); v != metrics.TrendGrowing {
		t.Errorf("newest point exactly 5 minutes old: verdict %v, want still growing", v)
	}
	if v, eta := tr.verdict(end.Add(5*time.Minute + time.Second)); v != metrics.TrendUnknown || eta != 0 {
		t.Errorf("newest point over 5 minutes old: verdict %v eta %v, want unknown", v, eta)
	}
	var empty diskTrend
	if v, _ := empty.verdict(end); v != metrics.TrendUnknown {
		t.Errorf("empty ring: verdict %v, want unknown", v)
	}
}

// TestRecordDiskPoint: one point per good reading, none for a failed read, a
// zero-size filesystem or an unwired probe.
func TestRecordDiskPoint(t *testing.T) {
	at := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	var tr diskTrend

	recordDiskPoint(&tr, nil, at)
	recordDiskPoint(&tr, func() (uint64, uint64, bool) { return 5, 100, false }, at)
	recordDiskPoint(&tr, func() (uint64, uint64, bool) { return 0, 0, true }, at)
	if n := len(tr.snapshot()); n != 0 {
		t.Fatalf("%d points from readings that should add none", n)
	}

	recordDiskPoint(&tr, func() (uint64, uint64, bool) { return 30 * gib, 100 * gib, true }, at)
	pts := tr.snapshot()
	if len(pts) != 1 || !pts[0].At.Equal(at) || pts[0].UsedBytes != 30*gib || pts[0].TotalBytes != 100*gib {
		t.Fatalf("points = %+v, want one point at the tick time", pts)
	}
}

// TestBoxSinkRule: the box pages only for incidents; the forecast and the
// other trend rules are the console's to group and send (fleet alerts spec
// §7.2).
func TestBoxSinkRule(t *testing.T) {
	for rule, want := range map[string]bool{
		"disk": true, "engine_silent": true,
		"disk_eta": false, "mem": false, "cpu": false, "lag": false, "geoip": false, "": false,
	} {
		if got := boxSinkRule(rule); got != want {
			t.Errorf("boxSinkRule(%q) = %v, want %v", rule, got, want)
		}
	}
}
