// Package perf measures the console's requests against a time budget and
// keeps what it measured: a bounded ring of recent samples, summarised
// per route as p50 and p95.
//
// The design follows Rastrillo's perf package, without its labels or
// startup span. The rule is two-tier, Tito Go's and Rastrillo's: a read
// (GET or HEAD) is warm when it made no outbound call before its first
// byte, so it was served from memory and the console's own database, and
// cold when it made at least one (an S3 or box request). A warm read has
// WarmBudget, a cold one ColdBudget, both judged on time to first byte, so
// a download or a stream that starts quickly is not a failure however
// long it runs. A write (POST, PUT, PATCH, DELETE) has WriteBudget,
// judged from when the handler had read the request body to the first
// byte, so an upload's transfer time is not charged to the console. Any
// other method has no budget.
//
// A sample's Screen is a route pattern, never a path. A path can carry a
// token, and an over-budget warning is a log line that outlives the
// request.
package perf

import (
	"log/slog"
	"sort"
	"sync"
	"time"
)

// Capacity is how many samples a Recorder keeps: the most recent, in a
// ring, so a busy process's memory is bounded by construction.
const Capacity = 2048

// The budgets.
const (
	// WarmBudget is the first-byte budget for a warm read: a GET or HEAD
	// that made no outbound call before its first byte.
	WarmBudget = 150 * time.Millisecond
	// ColdBudget is the first-byte budget for a cold read: a GET or HEAD
	// that made at least one outbound call (S3 or a box) before its first
	// byte.
	ColdBudget = 500 * time.Millisecond
	// WriteBudget is a write's budget (POST, PUT, PATCH, DELETE), from
	// the moment its handler had read the request body to its first byte.
	WriteBudget = 500 * time.Millisecond
)

// A sample's class: which budget it was judged against.
const (
	ClassWarm  = "warm"
	ClassCold  = "cold"
	ClassWrite = "write"
)

// Sample is one request. Times are in milliseconds from the request's
// start.
type Sample struct {
	At     time.Time          `json:"at"`
	Screen string             `json:"screen"`
	Method string             `json:"method"`
	Status int                `json:"status"`
	TTFB   float64            `json:"ttfb_ms"`
	Total  float64            `json:"total_ms"`
	Spans  map[string]float64 `json:"spans_ms,omitempty"`
	// Calls counts the outbound HTTP requests the request made, by span
	// name.
	Calls map[string]int `json:"calls,omitempty"`
	// BodyRead is when the handler had read the request body: the read
	// that reached its end (EOF, or as many bytes as Content-Length
	// declared), else the last read before the first byte. Zero when it
	// read none before the first byte.
	BodyRead float64 `json:"body_read_ms,omitempty"`
	// Class is ClassWarm or ClassCold for a GET or HEAD, ClassWrite for a
	// POST, PUT, PATCH or DELETE, and "" for any other method, which has
	// no budget.
	Class string `json:"class,omitempty"`
	// Latency is the time judged against Budget: TTFB for a read, TTFB
	// less BodyRead for a write.
	Latency float64 `json:"latency_ms"`
	Budget  float64 `json:"budget_ms"`
	Over    bool    `json:"over_budget"`
}

// Group is one screen and method's requests. A GET or HEAD group counts
// its warm and cold requests apart, each against its own budget; a
// write group's requests are all Writes.
type Group struct {
	Screen   string `json:"screen"`
	Method   string `json:"method"`
	Requests int    `json:"requests"`
	// Over is every request over its budget: WarmOver, ColdOver and
	// WriteOver together.
	Over      int `json:"over_budget"`
	Warm      int `json:"warm"`
	WarmOver  int `json:"warm_over_budget"`
	Cold      int `json:"cold"`
	ColdOver  int `json:"cold_over_budget"`
	Writes    int `json:"writes"`
	WriteOver int `json:"write_over_budget"`
	// P50 and P95 are of Latency, the judged time: first byte for a
	// read, from the body read to the first byte for a write.
	P50     float64 `json:"p50_ms"`
	P95     float64 `json:"p95_ms"`
	Total95 float64 `json:"total_p95_ms"`
	// Calls is summed over the group's samples.
	Calls map[string]int `json:"calls,omitempty"`
}

// Recorder is the ring of recent samples. The zero value is ready; one
// per process, shared by every request.
type Recorder struct {
	mu      sync.Mutex
	samples []Sample
	next    int

	// background counts outbound requests made on a context no measured
	// request owns and no Counter claims, since the process started.
	background map[string]int64

	// Over-budget logging is throttled twice, both on a rolling minute:
	// a route logs at most once in any 60 seconds (lastLog holds when it
	// last did), and no 60 seconds carry more than 120 lines in all
	// (logged holds when the last 120 were written, oldest first). A slow
	// dependency makes every page slow at once, and the log is where
	// someone goes to find out why, so it must not be the thing that
	// drowns.
	//
	// Both are kept in warning time, read from the clock under mu as
	// the allowance is reserved, never in a sample's At: At is when the
	// request began, and requests that stall finish late and out of
	// order, exactly when the limit matters.
	logged  []time.Time
	lastLog map[string]time.Time

	// clock is the time source; nil is time.Now. Tests set it.
	clock func() time.Time
}

// now reads c's clock. A nil Recorder reads time.Now.
func (c *Recorder) now() time.Time {
	if c == nil || c.clock == nil {
		return time.Now()
	}
	return c.clock()
}

// Snapshot returns the samples held, oldest first.
func (c *Recorder) Snapshot() []Sample {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Sample, 0, len(c.samples))
	if len(c.samples) == Capacity {
		out = append(out, c.samples[c.next:]...)
		out = append(out, c.samples[:c.next]...)
	} else {
		out = append(out, c.samples...)
	}
	// The maps are copied so a caller cannot alter later snapshots or
	// the groups, and so a reader never races a writer of the ring.
	for i := range out {
		out[i] = cloneSample(out[i])
	}
	return out
}

// Last returns the most recent sample, and false when there is none. A
// test that makes one request at a time reads that request's class and
// judged time here.
func (c *Recorder) Last() (Sample, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.samples) == 0 {
		return Sample{}, false
	}
	return cloneSample(c.samples[(c.next+len(c.samples)-1)%len(c.samples)]), true
}

// cloneSample returns s with its own Spans and Calls maps.
func cloneSample(s Sample) Sample {
	if s.Spans != nil {
		spans := make(map[string]float64, len(s.Spans))
		for k, v := range s.Spans {
			spans[k] = v
		}
		s.Spans = spans
	}
	if s.Calls != nil {
		calls := make(map[string]int, len(s.Calls))
		for k, v := range s.Calls {
			calls[k] = v
		}
		s.Calls = calls
	}
	return s
}

// Groups summarises the samples held; see the package function.
func (c *Recorder) Groups() []Group { return Groups(c.Snapshot()) }

// Background returns how many outbound requests, by span name, were made
// on a context that neither a measured request owns nor a Counter claims
// (view-cache loads, start-up reads, a pass outside the job registry),
// counted since the process started. It is a copy.
func (c *Recorder) Background() map[string]int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]int64, len(c.background))
	for k, v := range c.background {
		out[k] = v
	}
	return out
}

func (c *Recorder) countBackground(name string) {
	c.mu.Lock()
	if c.background == nil {
		c.background = map[string]int64{}
	}
	c.background[name]++
	c.mu.Unlock()
}

// Groups buckets samples by screen and method, with the judged time's p50
// and p95 and total p95, slowest p95 first. Ties break by method, then
// screen.
func Groups(samples []Sample) []Group {
	type key struct{ screen, method string }
	buckets := map[key][]Sample{}
	for _, s := range samples {
		k := key{s.Screen, s.Method}
		buckets[k] = append(buckets[k], s)
	}
	out := make([]Group, 0, len(buckets))
	for k, ss := range buckets {
		g := Group{Screen: k.screen, Method: k.method, Requests: len(ss)}
		latency := make([]float64, 0, len(ss))
		total := make([]float64, 0, len(ss))
		for _, s := range ss {
			if s.Over {
				g.Over++
			}
			switch s.Class {
			case ClassWarm:
				g.Warm++
				if s.Over {
					g.WarmOver++
				}
			case ClassCold:
				g.Cold++
				if s.Over {
					g.ColdOver++
				}
			case ClassWrite:
				g.Writes++
				if s.Over {
					g.WriteOver++
				}
			}
			latency = append(latency, s.Latency)
			total = append(total, s.Total)
			for name, n := range s.Calls {
				if g.Calls == nil {
					g.Calls = map[string]int{}
				}
				g.Calls[name] += n
			}
		}
		g.P50 = percentile(latency, 50)
		g.P95 = percentile(latency, 95)
		g.Total95 = percentile(total, 95)
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.P95 != b.P95 {
			return a.P95 > b.P95
		}
		if a.Method != b.Method {
			return a.Method < b.Method
		}
		return a.Screen < b.Screen
	})
	return out
}

// percentile is nearest-rank: the smallest value with at least p% of
// the values at or below it. -1 for no values, so an empty group reads
// as "no data" rather than as a suspiciously fast zero.
func percentile(values []float64, p int) float64 {
	if len(values) == 0 {
		return -1
	}
	sort.Float64s(values)
	return values[(len(values)*p+99)/100-1]
}

// maxLogsPerMinute is the most over-budget warnings any 60 seconds carry.
const maxLogsPerMinute = 120

// add records s in the ring and, if it is over budget and the throttle
// allows, logs it to log (nil logs nothing). The ring keeps its own copy
// of the sample's maps, so the caller may keep writing to them.
func (c *Recorder) add(s Sample, log *slog.Logger) {
	stored := cloneSample(s)
	c.mu.Lock()
	if len(c.samples) < Capacity {
		c.samples = append(c.samples, stored)
	} else {
		c.samples[c.next] = stored
	}
	c.next = (c.next + 1) % Capacity
	emit := s.Over && c.reserveLog(s.Method+"\x00"+s.Screen)
	c.mu.Unlock()
	if emit && log != nil {
		log.Warn("request over performance budget",
			"screen", s.Screen, "method", s.Method, "status", s.Status, "class", s.Class,
			"latency_ms", s.Latency, "ttfb_ms", s.TTFB, "body_read_ms", s.BodyRead,
			"total_ms", s.Total, "budget_ms", s.Budget, "spans_ms", s.Spans, "calls", s.Calls)
	}
}

// reserveLog reports whether an over-budget warning for key may be
// written now, and if so takes the allowance. The time is read here,
// under c.mu, so the reservations are in the order they are made and
// each is stamped with when its warning goes out.
func (c *Recorder) reserveLog(key string) bool {
	now := c.now()
	if last, ok := c.lastLog[key]; ok && now.Sub(last) < time.Minute {
		return false
	}
	if len(c.logged) >= maxLogsPerMinute && now.Sub(c.logged[len(c.logged)-maxLogsPerMinute]) < time.Minute {
		return false
	}
	c.logged = append(c.logged, now)
	if len(c.logged) >= 2*maxLogsPerMinute {
		c.logged = append(c.logged[:0], c.logged[len(c.logged)-maxLogsPerMinute:]...)
	}
	if len(c.lastLog) >= Capacity {
		for k, at := range c.lastLog {
			if now.Sub(at) >= time.Minute {
				delete(c.lastLog, k)
			}
		}
	}
	if c.lastLog == nil {
		c.lastLog = map[string]time.Time{}
	}
	c.lastLog[key] = now
	return true
}
