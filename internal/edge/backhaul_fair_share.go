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
	v := os.Getenv("CARLOS_BACKHAUL_FAIR_SHARE")
	if v == "" {
		return nil
	}
	mode, ok := parseBackhaulMode(v)
	if !ok {
		log.Print("edge: invalid CARLOS_BACKHAUL_FAIR_SHARE. Use off, observe or enforce. Following CARLOS_RATE_LIMIT.")
		return nil
	}
	return &mode
}

func parseBackhaulMode(v string) (mode RateMode, ok bool) {
	switch v {
	case "off":
		return RateOff, true
	case "observe":
		return RateObserve, true
	case "enforce":
		return RateEnforce, true
	}
	return RateOff, false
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
	lane  int64 // slots held by crawler-lane requests, guarded by mu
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
	overLane
	wouldRefuseLane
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
	case overLane:
		pool.CrawlerLane++
	case wouldRefuseLane:
		pool.CrawlerLaneWouldRefuse++
	}
	s.ByBox[box] = d
}

// recordOver counts a request over one of the two rules, by whether the rule
// refused it, and returns the log line's verb.
func (c *backhaulCounters) recordOver(box string, stream, refused bool, sheds, observed backhaulOutcome) string {
	if refused {
		c.record(box, stream, sheds)
		return "refused"
	}
	c.record(box, stream, observed)
	return "would refuse"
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
