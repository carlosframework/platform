package metrics

import (
	"sort"
	"time"
)

// DiskPoint is one disk reading for the forecast: bytes used and the
// filesystem size at a moment. Samples carry only a fraction (sample.go), so
// the box converts to bytes with the statfs size before it feeds the fit
// (fleet alerts spec §7.2).
type DiskPoint struct {
	At         time.Time
	UsedBytes  uint64
	TotalBytes uint64
}

// TrendVerdict is what DiskTrend can say about a series.
type TrendVerdict int

const (
	// TrendUnknown: too little history to forecast. Callers leave rule
	// state alone; silence is not evidence either way.
	TrendUnknown TrendVerdict = iota
	// TrendNoGrowth: the fitted slope is flat or falling. Nothing is
	// filling, so there is no ETA.
	TrendNoGrowth
	// TrendGrowing: the fitted slope is positive; the ETA is meaningful.
	TrendGrowing
)

const (
	// trendWindow is how far back DiskTrend looks (spec §7.2: 6 hours).
	trendWindow = 6 * time.Hour
	// trendMinSpan and trendMinPoints are the least history it will
	// forecast from (spec §7.2: 2 hours; 30 points so a few stray samples
	// spread over the span don't draw a line).
	trendMinSpan   = 2 * time.Hour
	trendMinPoints = 30
)

// DiskTrend estimates the growth rate of used bytes with the Theil-Sen
// slope, the median of the pairwise slopes (y_j - y_i)/(t_j - t_i) over every
// pair of points at most 6 hours old, and projects when the disk reaches
// TotalBytes. It returns TrendUnknown below 2 hours of span or 30 points,
// TrendNoGrowth when the median slope is zero or negative (so a deletion
// reads as no growth, spec §7.2), and TrendGrowing with the hours to full
// otherwise.
//
// Why the median and not a least-squares fit: a burst (a log dump, a restore)
// is a step, and a step puts a large positive slope into a least-squares line
// for hours afterwards, which would forecast a fill that is not coming
// (spec §6.3). In a series with one step, only the pairs that straddle it
// are positive, and that is at most about half of them; pairs on the same
// side of it are flat. So the median stays at zero, which reads as
// TrendNoGrowth. Steady growth shows in nearly every pair, so the median
// tracks it. The pairs are computed directly: at most 360 points is about
// 64k pairs.
//
// One edge: with n points, a step within about 10 minutes of the exact middle of the
// window straddles slightly more than half the pairs (n/(2(n-1)) at the
// centre), so the median is then a small positive slope. A step crosses that
// band in about 20 minutes, well inside the 2 hour hold on the rule, which
// resets on the first tick that reads NoGrowth.
// The ETA is measured from the latest observed used bytes (no intercept is
// fitted), is never negative, and is never infinite (a flat series is
// TrendNoGrowth, not an infinite ETA). The points need not be sorted.
// TotalBytes comes from the newest point.
//
// Pure, and the same estimator can serve other used-vs-time series later.
func DiskTrend(points []DiskPoint, now time.Time) (v TrendVerdict, etaHours float64) {
	var in []DiskPoint
	for _, p := range points {
		if now.Sub(p.At) <= trendWindow {
			in = append(in, p)
		}
	}
	if len(in) < trendMinPoints {
		return TrendUnknown, 0
	}
	first := in[0].At
	newest := in[0]
	for _, p := range in {
		if p.At.Before(first) {
			first = p.At
		}
		if p.At.After(newest.At) {
			newest = p
		}
	}
	if newest.At.Sub(first) < trendMinSpan {
		return TrendUnknown, 0
	}

	slopes := make([]float64, 0, len(in)*(len(in)-1)/2)
	for i := range in {
		for j := range in {
			dt := in[j].At.Sub(in[i].At)
			if dt <= 0 {
				continue
			}
			dy := float64(in[j].UsedBytes) - float64(in[i].UsedBytes)
			slopes = append(slopes, dy/dt.Minutes()) // bytes per minute
		}
	}
	sort.Float64s(slopes)
	mid := len(slopes) / 2
	slope := slopes[mid]
	if len(slopes)%2 == 0 {
		slope = (slopes[mid-1] + slopes[mid]) / 2
	}
	if !(slope > 0) {
		return TrendNoGrowth, 0
	}
	remaining := float64(newest.TotalBytes) - float64(newest.UsedBytes)
	if remaining < 0 {
		remaining = 0
	}
	return TrendGrowing, remaining / slope / 60
}
