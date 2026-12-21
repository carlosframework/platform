package edge

import (
	"log"
	"maps"
	"os"
	"sync"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/ratelimit"
)

// A nil override keeps both pools on the per-instance limiter's mode.
func backhaulFairShareFromEnv() *RateMode {
	var mode RateMode
	switch os.Getenv("CARLOS_BACKHAUL_FAIR_SHARE") {
	case "":
		return nil
	case "off":
		mode = RateOff
	case "observe":
		mode = RateObserve
	case "enforce":
		mode = RateEnforce
	default:
		log.Print("edge: invalid CARLOS_BACKHAUL_FAIR_SHARE. Use off, observe or enforce. Following CARLOS_RATE_LIMIT.")
		return nil
	}
	return &mode
}

func (e *Edge) backhaulMode() RateMode {
	if e.backhaulFairShare != nil {
		return *e.backhaulFairShare
	}
	return e.rateMode
}

// Keep each pool's capacity and client decisions together. In particular a
// share refusal must never occupy the last slot, even while logging it.
type poolShares struct {
	mu sync.Mutex
	*ratelimit.Shares
	queue readQueue
}

func (p backhaulPool) forBox(box string) *poolShares {
	v, hit := p.shares.Load(box)
	if !hit {
		v, _ = p.shares.LoadOrStore(box, &poolShares{Shares: ratelimit.NewShares(backhaulSharesMaxKeys)})
	}
	return v.(*poolShares)
}

// BackhaulSheds includes the original box totals for the saturation alert.
type BackhaulSheds = metrics.BackhaulShedSample

type backhaulCounters struct {
	mu     sync.Mutex
	counts BackhaulSheds
}

// Bound the series even as destination boxes come and go. The overflow
// label cannot be a box name. Never use a dial address or request field.
const maxBackhaulDestinations = 64

type backhaulOutcome int

const (
	atCapacity backhaulOutcome = iota
	overShare
	wouldRefuse
)

func (c *backhaulCounters) record(box string, stream bool, outcome backhaulOutcome) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := &c.counts
	if s.ByBox == nil {
		s.ByBox = make(map[string]metrics.BackhaulDestination)
	}
	if _, seen := s.ByBox[box]; !seen && (!controlname.ValidLabel(box) || len(s.ByBox) >= maxBackhaulDestinations) {
		box = "(other)"
	}
	d := s.ByBox[box]
	pool := &d.Requests
	if stream {
		pool = &d.Streams
	}
	switch outcome {
	case atCapacity:
		if stream {
			s.Streams++
		} else {
			s.Requests++
		}
		pool.Cap++
	case overShare:
		s.FairShare++
		pool.FairShare++
	case wouldRefuse:
		pool.WouldRefuse++
	}
	s.ByBox[box] = d
}

// BackhaulSheds returns a snapshot, independent of later admissions.
func (e *Edge) BackhaulSheds() BackhaulSheds {
	c := &e.backhaulShed
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.counts
	s.ByBox = maps.Clone(s.ByBox)
	return s
}
