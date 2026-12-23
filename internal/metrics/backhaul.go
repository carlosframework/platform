package metrics

// BackhaulShedRule is the box rule for forwarded requests the sending edge's
// backhaul refused because a pool was at its cap (#1535): a request-pool or
// stream-pool saturation, each a 503. Fair-share refusals (429s) are one
// client being held to its share, and crawler-lane refusals (429s) are
// crawlers being held to theirs, not visitors at large being turned away,
// so they are recorded in the sample but do not count toward the rule. Its
// value is how many in the last tick.
const BackhaulShedRule = "backhaul_shed"

// BackhaulPoolCounts separates actual refusals from observe mode. FairShare
// and WouldRefuse are the fair share's, the CrawlerLane pair the crawler
// lane's, which only the request pool has.
type BackhaulPoolCounts struct {
	Cap                    uint64 `json:"cap,omitempty"`
	FairShare              uint64 `json:"fair_share,omitempty"`
	WouldRefuse            uint64 `json:"would_refuse,omitempty"`
	CrawlerLane            uint64 `json:"crawler_lane,omitempty"`
	CrawlerLaneWouldRefuse uint64 `json:"crawler_lane_would_refuse,omitempty"`
}

type BackhaulDestination struct {
	Requests BackhaulPoolCounts `json:"requests"`
	Streams  BackhaulPoolCounts `json:"streams"`
}

// BackhaulShedSample is the edge's refusal counters, cumulative since the
// edge started (edge.BackhaulSheds), as a sample carries them.
type BackhaulShedSample struct {
	Requests  uint64                         `json:"requests"`
	Streams   uint64                         `json:"streams"`
	FairShare uint64                         `json:"fair_share"`
	ByBox     map[string]BackhaulDestination `json:"by_box,omitempty"`
}

// saturated is the refusals the rule counts: both pools' saturation.
func (s BackhaulShedSample) saturated() uint64 { return s.Requests + s.Streams }

// BackhaulShedsSince is the backhaul_shed reading: how many saturation
// refusals cur counts that prev did not. nil cur is no reading. nil prev
// counts from zero, which is right because the edge's counters start at zero
// in the same process as the reader. A count lower than prev's is a new
// edge, counted from zero too.
func BackhaulShedsSince(prev, cur *BackhaulShedSample) *float64 {
	if cur == nil {
		return nil
	}
	n := cur.saturated()
	if prev != nil && prev.saturated() <= n {
		n -= prev.saturated()
	}
	v := float64(n)
	return &v
}
