package applog

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// AppKey names the (account, app) a buffered record belongs to — the unit
// both budgets and bucket keys are scoped by.
type AppKey struct{ Acct, App string }

// Sink buffers tagged records between ship-loop flushes: a bounded ring per
// app plus a token-bucket rate cap per app, both with drop honesty — when
// either binds, oldest lines go first and the next Drain carries one
// synthetic platform record naming the count, never silent thinning
// (spec §§4–5). Safe for concurrent use; producers (exec tees, event emit
// sites) and the ship loop share one Sink per agent process.
type Sink struct {
	// Budgets are fields, not constructor params, so tests and future
	// per-app overrides set them directly; the zero Sink is unusable —
	// NewSink applies the spec defaults.
	MaxBytesPerApp int     // ring cap per app (default 4 MiB)
	RatePerMin     float64 // sustained app-line budget per app (default 1 MiB/min)
	Burst          float64 // token bucket depth (default 4 MiB)

	box string
	now func() time.Time

	mu   sync.Mutex
	apps map[AppKey]*appBuf
	seq  uint64 // monotonic across apps AND restarts — the follow cursor's spine

	notify chan struct{} // poked (non-blocking) on Event; the ship loop's fast-flush signal
}

type appBuf struct {
	recs    []Record
	bytes   int
	tokens  float64
	lastRef time.Time
	dropped int
}

// NewSink returns a Sink stamping records with box and timestamps from now
// (a seam so tests control the clock). The sequence counter starts at the
// construction instant's UnixMilli rather than zero: chunk keys embed the
// first record's seq, and per-box seq order is a promise the cursor relies
// on — a restart that re-based to zero would write keys that sort BEFORE
// last boot's and break exact per-box ordering. Milliseconds always outrun
// the admitted line rate (the rate cap is ~17 KiB/s), so a rebase lands
// above everything the previous process numbered.
func NewSink(box string, now func() time.Time) *Sink {
	return &Sink{
		MaxBytesPerApp: 4 << 20,
		RatePerMin:     1 << 20,
		Burst:          4 << 20,
		box:            box,
		now:            now,
		apps:           make(map[AppKey]*appBuf),
		seq:            uint64(now().UnixMilli()),
		notify:         make(chan struct{}, 1),
	}
}

// Wake is the ship loop's fast-flush signal: it receives after an Event has
// been buffered, so a wake failure reaches the bucket in seconds rather
// than at the next tick (spec §5). Level-triggered and lossy by design —
// one pending poke summarizes any number of events.
func (s *Sink) Wake() <-chan struct{} { return s.notify }

// Known lists every app this sink has ever buffered for, in no particular
// order — the ship loop's retention worklist.
func (s *Sink) Known() []AppKey {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]AppKey, 0, len(s.apps))
	for k := range s.apps {
		out = append(out, k)
	}
	return out
}

// App buffers one line of app output for (acct, app), parsing structured
// JSON lines at the door (ParseAppLine) so the bucket holds fields and
// honored levels rather than opaque text. Subject to both budgets.
func (s *Sink) App(acct, app, host, line string) {
	msg, level, fields := ParseAppLine(line)
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.buf(AppKey{acct, app})
	cost := float64(recCost(msg))
	b.refill(s.now(), s.RatePerMin, s.Burst)
	if b.tokens < cost {
		b.dropped++
		return
	}
	b.tokens -= cost
	s.append(b, Record{
		Host:   host,
		Stream: StreamApp,
		Level:  level,
		Msg:    msg,
		Fields: fields,
	})
}

// Event buffers one platform event — member-safe text composed at the emit
// site (spec §5), never a relayed journal line. Events bypass the rate cap:
// they are the diagnosis, and a chatty app must not crowd out its own
// wake-failure line. The ring cap still applies (a platform-event storm is
// a bug, not a budget).
func (s *Sink) Event(acct, app, host, level, msg string) {
	s.mu.Lock()
	s.append(s.buf(AppKey{acct, app}), Record{
		Host:   host,
		Stream: StreamPlatform,
		Level:  level,
		Msg:    msg,
	})
	s.mu.Unlock()
	select { // non-blocking: a pending poke already says everything
	case s.notify <- struct{}{}:
	default:
	}
}

// dropNoticeSuffix ends the synthetic line Drain appends for an app whose
// lines hit the rate cap.
const dropNoticeSuffix = " (rate cap)"

// IsDropNotice reports whether r is that synthetic line: a platform event
// about the logging budget, not about the instance, so Availability (which
// takes the rest of the platform stream) leaves it out.
func IsDropNotice(r Record) bool {
	return r.Stream == StreamPlatform && strings.HasPrefix(r.Msg, "dropped ") && strings.HasSuffix(r.Msg, dropNoticeSuffix)
}

// Drain returns everything buffered, keyed by app, and resets the buffers
// (sequence numbers and rate-bucket state persist — they are the process's,
// not the batch's). An app whose lines were dropped since the last drain
// gets one trailing synthetic record naming the count. Empty apps are
// omitted; an empty sink drains to an empty map.
func (s *Sink) Drain() map[AppKey][]Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[AppKey][]Record)
	for k, b := range s.apps {
		if b.dropped > 0 {
			s.append(b, Record{
				Stream: StreamPlatform,
				Level:  LevelWarn,
				Msg:    fmt.Sprintf("dropped %d app log line(s)"+dropNoticeSuffix, b.dropped),
			})
			b.dropped = 0
		}
		if len(b.recs) == 0 {
			continue
		}
		out[k] = b.recs
		b.recs = nil
		b.bytes = 0
	}
	return out
}

// buf returns (creating if needed) the app's buffer. Callers hold s.mu.
func (s *Sink) buf(k AppKey) *appBuf {
	b := s.apps[k]
	if b == nil {
		b = &appBuf{tokens: s.Burst, lastRef: s.now()}
		s.apps[k] = b
	}
	return b
}

// append stamps and stores one record, evicting oldest-first past the ring
// cap. Callers hold s.mu.
func (s *Sink) append(b *appBuf, r Record) {
	s.seq++
	r.TS = s.now().UTC()
	r.Box = s.box
	r.Seq = s.seq
	b.recs = append(b.recs, r)
	b.bytes += recCost(r.Msg)
	for b.bytes > s.MaxBytesPerApp && len(b.recs) > 1 {
		b.bytes -= recCost(b.recs[0].Msg)
		b.recs = b.recs[1:]
		b.dropped++
	}
}

// refill advances the token bucket to now. Callers hold s.mu.
func (b *appBuf) refill(now time.Time, perMin, burst float64) {
	elapsed := now.Sub(b.lastRef)
	b.lastRef = now
	b.tokens += perMin * elapsed.Minutes()
	if b.tokens > burst {
		b.tokens = burst
	}
}

// recCost is the budget cost of one record: its message plus a flat
// overhead standing in for the envelope. Both budgets use the same measure
// so "4 MiB of ring" and "1 MiB/min of rate" describe the same bytes.
func recCost(msg string) int { return len(msg) + 64 }
