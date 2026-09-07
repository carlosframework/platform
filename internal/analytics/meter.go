package analytics

import (
	"crypto/sha256"
	"encoding/binary"
	"log"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/apperr"
	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/usage"
)

// Obs is one served response as the edge saw it (spec §3.3). The edge
// fills it from the observer defer; nothing here touches the request.
type Obs struct {
	Acct, App, Host string
	Method          string
	Status          int
	ContentType     string
	Path            string // raw; sanitised here
	RefererHost     string // host only, "" = direct
	UA              string
	ClientIP        string
	Bytes           int64
	Prefetch        bool   // Sec-Purpose/Purpose: prefetch
	FetchDest       string // Sec-Fetch-Dest, "" when absent
	When            time.Time
}

// AppKey is the (account, app) the meter buckets by.
type AppKey = applog.AppKey

// IsPageview applies §3.3's rule: GET, 200, text/html, not prefetch, dest
// document or absent, not under /__carlos/. A bot UA is reported
// separately and never a pageview.
func IsPageview(o Obs) (pageview, bot bool) {
	if o.Method != "GET" || o.Status != 200 {
		return false, false
	}
	mt := strings.ToLower(strings.TrimSpace(strings.SplitN(o.ContentType, ";", 2)[0]))
	if mt != "text/html" {
		return false, false
	}
	if o.Prefetch || (o.FetchDest != "" && o.FetchDest != "document") {
		return false, false
	}
	if strings.HasPrefix(o.Path, "/__carlos/") {
		return false, false
	}
	if IsBot(o.UA) {
		return false, true
	}
	return true, false
}

// VisitorHash is sha256(salt ‖ host ‖ ip ‖ ua) folded to 64 bits for the
// sketch; the platform never stores the inputs.
func VisitorHash(salt []byte, host, ip, ua string) uint64 {
	h := sha256.New()
	h.Write(salt)
	h.Write([]byte{0})
	h.Write([]byte(host))
	h.Write([]byte{0})
	h.Write([]byte(ip))
	h.Write([]byte{0})
	h.Write([]byte(ua))
	return binary.BigEndian.Uint64(h.Sum(nil)[:8])
}

var eventName = regexp.MustCompile(`^[a-z0-9_.-]{1,64}$`)

// EventName normalises a named event: lowercased, ≤64 bytes of [a-z0-9_.-].
func EventName(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if !eventName.MatchString(s) {
		return "", false
	}
	return s, true
}

// Meter accumulates per-app deltas between flushes. One per edge process;
// Observe sits on the serving path (one mutex, no I/O except the first
// salt read of a day).
type Meter struct {
	box     string
	saltDir string
	now     func() time.Time

	mu      sync.Mutex
	cur     map[AppKey]map[string]*Delta // app → date → delta being built
	pending map[AppKey][]Delta           // re-queued after a failed flush (one window)
	seq     int64
	saltDay string
	salt    []byte
	started string // date the process started: Restarted is set on that day's first delta
}

// NewMeter returns a meter whose salts live in saltDir (the box data dir).
func NewMeter(saltDir, box string, now func() time.Time) *Meter {
	return &Meter{box: box, saltDir: saltDir, now: now, cur: map[AppKey]map[string]*Delta{},
		pending: map[AppKey][]Delta{}, seq: now().UnixMilli(), started: usage.DayOf(now())}
}

func (m *Meter) saltFor(date string) []byte {
	if m.saltDay == date && m.salt != nil {
		return m.salt
	}
	s, err := DaySalt(m.saltDir, date)
	if err != nil {
		log.Printf("analytics: day salt: %v (visitors not counted until it works)", err)
		return nil
	}
	m.saltDay, m.salt = date, s
	return s
}

func (m *Meter) delta(k AppKey, date string) *Delta {
	days := m.cur[k]
	if days == nil {
		days = map[string]*Delta{}
		m.cur[k] = days
	}
	d := days[date]
	if d == nil {
		d = &Delta{Date: date, Box: m.box, Hours: map[string]HourRow{}, Visitors: &HLL{},
			Pages: NewTopK(), Referers: NewTopK(), Events: NewTopK(), Restarted: date == m.started}
		days[date] = d
	}
	return d
}

// Observe counts one response. Bytes count for every response; pageview,
// bot, visitor, page and referer only when the rule says so.
func (m *Meter) Observe(o Obs) {
	pv, bot := IsPageview(o)
	date, hour := usage.DayOf(o.When), usage.HourLabel(o.When)
	path := apperr.SanitizePath(o.Path)
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.delta(AppKey{Acct: o.Acct, App: o.App}, date)
	row := d.Hours[hour]
	row.Bytes += o.Bytes
	if bot {
		row.Bots++
	}
	if pv {
		row.PV++
		if salt := m.saltFor(date); salt != nil {
			d.Visitors.Add(VisitorHash(salt, o.Host, o.ClientIP, o.UA))
		}
		d.Pages.Add(path, 1)
		ref := o.RefererHost
		if ref == "" {
			ref = "direct"
		}
		d.Referers.Add(strings.ToLower(ref), 1)
	}
	d.Hours[hour] = row
}

// Track counts one named event (the doors call it; nothing does in step 2).
func (m *Meter) Track(acct, app, name string, when time.Time) {
	n, ok := EventName(name)
	if !ok {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.delta(AppKey{Acct: acct, App: app}, usage.DayOf(when)).Events.Add(n, 1)
}

// Drain returns everything buffered — re-queued deltas first, then the
// current ones, each stamped with a fresh box-monotonic seq — and resets.
func (m *Meter) Drain() map[AppKey][]Delta {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[AppKey][]Delta{}
	for k, ds := range m.pending {
		out[k] = append(out[k], ds...)
	}
	m.pending = map[AppKey][]Delta{}
	for k, days := range m.cur {
		for _, d := range days {
			m.seq++
			d.Seq = m.seq
			out[k] = append(out[k], *d)
		}
	}
	m.cur = map[AppKey]map[string]*Delta{}
	if m.started != "" && usage.DayOf(m.now()) != m.started {
		m.started = "" // the restart note is only for the day it happened
	}
	return out
}

// Requeue holds a failed flush for the next drain. One window survives: a
// window already sitting in pending when Requeue is called again (i.e. no
// successful Drain emptied it in between) is dropped and its delta count
// is added to Dropped.Flush on the newest delta of the incoming batch.
// Seq is left untouched — a re-queued delta keeps the seq it was drained
// with, so a replay that actually landed is a no-op at the day file.
func (m *Meter) Requeue(failed map[AppKey][]Delta) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, ds := range failed {
		if n := len(m.pending[k]); n > 0 {
			dropped := int64(n)
			m.pending[k] = nil
			if len(ds) > 0 {
				ds[len(ds)-1].Dropped.Flush += dropped
			}
		}
		m.pending[k] = append(m.pending[k], ds...)
	}
}
