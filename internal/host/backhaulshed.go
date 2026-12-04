package host

import (
	"sync/atomic"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/metrics"
)

// backhaulShedSource is the edge's Edge.BackhaulSheds, published once the
// edge exists, for the metrics sample and the backhaul_shed rule (#1535).
var backhaulShedSource atomic.Value // func() edge.BackhaulSheds

// backhaulShedCounts reads it, false before the edge is ready.
func backhaulShedCounts() (metrics.BackhaulShedSample, bool) {
	fn, _ := backhaulShedSource.Load().(func() edge.BackhaulSheds)
	if fn == nil {
		return metrics.BackhaulShedSample{}, false
	}
	c := fn()
	return metrics.BackhaulShedSample{Requests: c.Requests, Streams: c.Streams, FairShare: c.FairShare}, true
}

// sampleBackhaulSheds is the counters as a sample carries them: nil before
// the edge is ready and while it has refused nothing, so a quiet box's
// samples are what they were before the counters existed.
func sampleBackhaulSheds() *metrics.BackhaulShedSample {
	c, ok := backhaulShedCounts()
	if !ok || c == (metrics.BackhaulShedSample{}) {
		return nil
	}
	return &c
}
