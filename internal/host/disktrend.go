package host

import (
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
)

const (
	// diskTrendCap is how many readings the ring keeps: 6 hours of 60s
	// ticks, the window metrics.DiskTrend fits. It also bounds that fit,
	// which compares every pair of points (fleet alerts spec §7.2).
	diskTrendCap = 360
	// diskTrendFresh is how old the newest reading may be before the series
	// is not trusted. A sampler that stalled leaves its last good hours in
	// the ring; forecasting from them would repeat a stale answer.
	diskTrendFresh = 5 * time.Minute
)

// processDiskTrend is the box's one ring: the metrics loop writes it every
// tick and the status loop reads it for the heartbeat. They are separate
// goroutines, so this is the seam between them, like processAlertCounters.
var processDiskTrend diskTrend

// diskTrend is a ring of the last diskTrendCap disk readings. The zero value
// is empty and ready. The mutex makes one writer and one reader safe; the fit
// itself runs on a copy, outside the lock.
type diskTrend struct {
	mu   sync.Mutex
	buf  [diskTrendCap]metrics.DiskPoint
	next int // where the next point goes
	n    int // points held, at most diskTrendCap
}

// add appends p, dropping the oldest point once the ring is full.
func (d *diskTrend) add(p metrics.DiskPoint) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.buf[d.next] = p
	d.next = (d.next + 1) % diskTrendCap
	if d.n < diskTrendCap {
		d.n++
	}
}

// snapshot returns the held points, oldest first.
func (d *diskTrend) snapshot() []metrics.DiskPoint {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]metrics.DiskPoint, 0, d.n)
	start := (d.next - d.n + diskTrendCap) % diskTrendCap
	for i := 0; i < d.n; i++ {
		out = append(out, d.buf[(start+i)%diskTrendCap])
	}
	return out
}

// verdict is metrics.DiskTrend over the ring as of now. It is TrendUnknown
// when the ring is empty or its newest point is more than diskTrendFresh
// older than now.
func (d *diskTrend) verdict(now time.Time) (metrics.TrendVerdict, float64) {
	pts := d.snapshot()
	if len(pts) == 0 || now.Sub(pts[len(pts)-1].At) > diskTrendFresh {
		return metrics.TrendUnknown, 0
	}
	return metrics.DiskTrend(pts, now)
}

// recordDiskPoint adds one point stamped at, the tick time, when the probe
// reads a filesystem with a size. A failed read, a zero size or an unwired
// probe adds nothing: a gap is honest, a guessed point is not.
func recordDiskPoint(d *diskTrend, read func() (used, total uint64, ok bool), at time.Time) {
	if read == nil {
		return
	}
	used, total, ok := read()
	if !ok || total == 0 {
		return
	}
	d.add(metrics.DiskPoint{At: at, UsedBytes: used, TotalBytes: total})
}

// diskETAProbe is the heartbeat's hours to full: the forecast's ETA while the
// verdict is growing, nil for every other verdict so the key is absent
// rather than a made-up number.
func diskETAProbe(d *diskTrend, now time.Time) *float64 {
	if d == nil {
		return nil
	}
	v, eta := d.verdict(now)
	if v != metrics.TrendGrowing {
		return nil
	}
	return &eta
}

// boxSinkRule is whether a rule's transitions go to the box's own sinks. Only
// incidents the console cannot see for itself do: a full disk, and an engine
// that has gone silent. Everything else, the forecast included, reaches
// people through the console's alert engine, so the box does not page for it
// too (fleet alerts spec §7.2).
func boxSinkRule(rule string) bool {
	return rule == "disk" || rule == "engine_silent"
}
