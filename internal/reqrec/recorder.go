package reqrec

import (
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Sink receives finished records. The agent's log sink implements it; the
// recorder never holds its own lock while calling it.
//
// Edge takes request records (not-found, block, watch), which the sink may
// refuse under its edge rate budget. EdgeSummary takes the per-minute counts,
// which no rate budget may refuse: they are what says how much was sampled
// away, so losing one loses the explanation for everything it counted. The
// sink still bounds them by its buffer, evicting them last.
type Sink interface {
	Edge(acct, app, host, level, msg string, fields map[string]string)
	EdgeSummary(acct, app, host, level, msg string, fields map[string]string)
}

// Kind says what a record is about.
type Kind string

const (
	KindNotFound Kind = "notfound"
	KindBlock    Kind = "block"
	KindWatch    Kind = "watch"
	KindMinute   Kind = "minute"
	// KindTrip is the record of a client tripping the probe-burst limit,
	// filed beside the record of the request that tripped it.
	KindTrip Kind = "trip"
)

// Per app and minute, at most this many records of each class are written. The
// minute counters still count everything, and say how many records were left
// out, so a flood costs a bounded number of log lines and nothing is hidden.
// Blocks and watches have separate allowances: a watched rule matching every
// request must not take the records that explain a block.
const (
	NotFoundPerMin = 60
	BlockPerMin    = 300
	WatchPerMin    = 300
	TripPerMin     = 10
)

// methods are the request methods a record names. Anything else is stored as
// "OTHER": a request line may carry any extension method of any length, and
// a record must cost a bounded number of bytes whatever the request said.
var methods = [...]string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "CONNECT", "TRACE"}

// MethodOther is the stored method for anything not in methods.
const MethodOther = "OTHER"

// Method returns m if it is one of the methods a record names, else
// MethodOther. Methods are case-sensitive, so "get" is OTHER.
func Method(m string) string {
	for _, k := range methods {
		if m == k {
			return k
		}
	}
	return MethodOther
}

// methodCounters are the minute record's method counts, in field order.
// CONNECT, TRACE and anything else count as m_other.
var methodCounters = [...]string{"m_get", "m_head", "m_post", "m_put", "m_patch", "m_delete", "m_options", "m_other"}

func methodIndex(m string) int {
	switch m {
	case "GET":
		return 0
	case "HEAD":
		return 1
	case "POST":
		return 2
	case "PUT":
		return 3
	case "PATCH":
		return 4
	case "DELETE":
		return 5
	case "OPTIONS":
		return 6
	}
	return 7
}

// Response is one response the edge served. It carries raw request data; the
// recorder redacts it before anything leaves.
type Response struct {
	// Replica selection is absent for ordinary requests. Attempts includes
	// pre-dispatch missing channels; SelectedBox names the last selection.
	SelectedBox string
	Attempts    int

	Acct, App, Host, Method, Path, RawQuery, UA, ClientIP, Country string
	// Environment is the route's environment when the request was served
	// (registry.Route.Environment), "" for none. A route can change later,
	// so the record keeps it.
	Environment string
	Status      int
	// Woke is whether the request woke the app, and only means something when
	// WokeKnown is set.
	Woke, WokeKnown bool
	// When is when the response was served. Zero means now by the recorder's
	// clock, which is what the edge passes: one clock decides which minute a
	// request lands in.
	When time.Time
}

// Match is a Response that a protection rule matched, either blocking it or
// only watching it.
type Match struct {
	Response
	Kind   Kind
	Tier   Tier
	RuleID string
	// Fragment arrives already passed through Fragment by the caller.
	Fragment string
	Ref      string
	// CooldownFrom and CooldownUntil describe the probe-burst cool-down
	// behind a match of tier burst: where it started (CooldownFromThisApp or
	// CooldownFromOtherApp, never the other app's name) and when it ends.
	// They are written only for that tier.
	CooldownFrom  string
	CooldownUntil time.Time
}

// Where a probe-burst cool-down started, as a burst match says it.
const (
	CooldownFromThisApp  = "this app"
	CooldownFromOtherApp = "another app on the platform"
)

// Trip is a client tripping the probe-burst limit on the request in
// Response. Until is when its cool-down ends; Ref is the trip's own code.
type Trip struct {
	Response
	Until time.Time
	Ref   string
}

type minuteKey struct {
	acct, app string
	minute    time.Time
}

type minuteCounts struct {
	s2xx, s3xx, s4xx, s404, s5xx                int
	wakes, wakes404                             int
	block, watch                                int
	methods                                     [len(methodCounters)]int
	notFoundRecs, blockRecs, watchRecs          int
	tripRecs                                    int
	droppedNotFound, droppedBlock, droppedWatch int
}

// Recorder turns the edge's responses into sampled records and per-minute
// counts. A nil Recorder ignores every call.
type Recorder struct {
	sink Sink
	salt func(day string) []byte
	now  func() time.Time

	// mu guards the counters and nothing else. It is never held across I/O.
	mu      sync.Mutex
	minutes map[minuteKey]*minuteCounts

	saltMu sync.Mutex
	salts  map[string]*daySalt
}

// NewRecorder returns a Recorder writing to sink. salt gives the secret for a
// UTC day (YYYY-MM-DD) and is asked at most once per day; it may be nil, which
// leaves the client hash out of records. now is used to age out cached salts.
func NewRecorder(sink Sink, salt func(day string) []byte, now func() time.Time) *Recorder {
	if now == nil {
		now = time.Now
	}
	return &Recorder{
		sink:    sink,
		salt:    salt,
		now:     now,
		minutes: map[minuteKey]*minuteCounts{},
		salts:   map[string]*daySalt{},
	}
}

// daySalt is one day's salt and the lock that serialises asking for it, so
// concurrent first requests of a day make one call between them.
type daySalt struct {
	mu      sync.Mutex
	salt    []byte
	retryAt time.Time // when a failed (empty) lookup may be tried again
}

// saltRetry is how long an empty answer from the salt func stands before the
// next attempt. A transient disk error then costs a minute of records without
// a client hash, not a day of them.
const saltRetry = time.Minute

// saltFor returns the salt for day, or nil when there is none yet. It runs
// the salt func, which may do file I/O and wait, so it is never called with
// r.mu held: requests that need no salt must not queue behind it. Only today
// and yesterday are kept, so the cache cannot grow, while a response stamped
// just before midnight still finds its day.
func (r *Recorder) saltFor(day string) []byte {
	if r.salt == nil {
		return nil
	}
	now := r.now()
	r.saltMu.Lock()
	e := r.salts[day]
	if e == nil {
		if len(r.salts) >= 2 {
			keep := map[string]bool{
				now.UTC().Format("2006-01-02"):                      true,
				now.UTC().Add(-24 * time.Hour).Format("2006-01-02"): true,
			}
			for d := range r.salts {
				if !keep[d] {
					delete(r.salts, d)
				}
			}
		}
		e = &daySalt{}
		r.salts[day] = e
	}
	r.saltMu.Unlock()

	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.salt) > 0 {
		return e.salt
	}
	if now.Before(e.retryAt) {
		return nil
	}
	e.salt = r.salt(day)
	if len(e.salt) == 0 {
		e.retryAt = now.Add(saltRetry)
		return nil
	}
	return e.salt
}

// count adds x to its minute's counters. r.mu must be held.
func (c *minuteCounts) count(x Response) {
	switch {
	case x.Status == 404:
		c.s404++
	case x.Status >= 200 && x.Status < 300:
		c.s2xx++
	case x.Status >= 300 && x.Status < 400:
		c.s3xx++
	case x.Status >= 400 && x.Status < 500:
		c.s4xx++
	case x.Status >= 500 && x.Status < 600:
		c.s5xx++
	}
	if x.WokeKnown && x.Woke {
		c.wakes++
		if x.Status == 404 {
			c.wakes404++
		}
	}
	c.methods[methodIndex(x.Method)]++
}

// stamp gives a zero When the recorder's own now.
func (r *Recorder) stamp(x *Response) {
	if x.When.IsZero() {
		x.When = r.now()
	}
}

func (r *Recorder) counts(x Response) *minuteCounts {
	k := minuteKey{x.Acct, x.App, x.When.UTC().Truncate(time.Minute)}
	c := r.minutes[k]
	if c == nil {
		c = &minuteCounts{}
		r.minutes[k] = c
	}
	return c
}

// Response counts a response and, for a 404 under the per-minute cap, writes a
// not-found record.
func (r *Recorder) Response(x Response) {
	if r == nil {
		return
	}
	r.stamp(&x)
	r.mu.Lock()
	c := r.counts(x)
	c.count(x)
	emit := false
	if x.Status == 404 {
		if c.notFoundRecs < NotFoundPerMin {
			c.notFoundRecs++
			emit = true
		} else {
			c.droppedNotFound++
		}
	}
	r.mu.Unlock()
	if !emit {
		return
	}
	f := r.fields(x, KindNotFound)
	r.sink.Edge(x.Acct, x.App, x.Host, "info", "404 "+f["method"]+" "+f["path"], f)
}

// Match counts a response a rule matched, as a block or a watch and by status
// class like any other response, and writes a match record under its kind's
// per-minute cap (BlockPerMin, WatchPerMin). It makes no not-found record, so a
// matched 404 is one record. A kind other than block or watch is counted by
// status and method only and writes nothing.
func (r *Recorder) Match(m Match) {
	if r == nil {
		return
	}
	r.stamp(&m.Response)
	r.mu.Lock()
	c := r.counts(m.Response)
	c.count(m.Response)
	emit := false
	switch m.Kind {
	case KindBlock:
		c.block++
		if c.blockRecs < BlockPerMin {
			c.blockRecs++
			emit = true
		} else {
			c.droppedBlock++
		}
	case KindWatch:
		c.watch++
		if c.watchRecs < WatchPerMin {
			c.watchRecs++
			emit = true
		} else {
			c.droppedWatch++
		}
	}
	r.mu.Unlock()
	if !emit {
		return
	}
	f := r.fields(m.Response, m.Kind)
	f["tier"] = m.Tier.String()
	set(f, "ref", m.Ref)
	set(f, "rule", m.RuleID)
	// The caller passed the fragment through Fragment, which escapes
	// controls; escaping again here keeps that true at the record boundary
	// whatever a caller did, and costs nothing on text that has none.
	set(f, "frag", truncate(escapeControls(strings.ToValidUTF8(m.Fragment, "\ufffd")), MaxFragment))
	if m.Tier == TierBurst {
		set(f, "cooldown_from", m.CooldownFrom)
		if !m.CooldownUntil.IsZero() {
			f["cooldown_until"] = m.CooldownUntil.UTC().Format(time.RFC3339)
		}
	}
	level := "info"
	if m.Kind == KindBlock {
		level = "warn"
	}
	r.sink.Edge(m.Acct, m.App, m.Host, level,
		string(m.Kind)+" "+m.Tier.String()+" "+m.RuleID+" "+f["method"]+" "+f["path"], f)
}

// Trip writes the record of a probe-burst trip, at most TripPerMin per app
// and minute. The request that tripped has its own record already (a Match
// or a not-found), so a trip counts toward no status or method: it is an
// event about the client, not a second response.
func (r *Recorder) Trip(t Trip) {
	if r == nil {
		return
	}
	r.stamp(&t.Response)
	r.mu.Lock()
	c := r.counts(t.Response)
	emit := c.tripRecs < TripPerMin
	if emit {
		c.tripRecs++
	}
	r.mu.Unlock()
	if !emit {
		return
	}
	f := r.fields(t.Response, KindTrip)
	f["tier"] = TierBurst.String()
	f["rule"] = BurstRuleID
	set(f, "ref", t.Ref)
	until := t.Until.UTC().Format(time.RFC3339)
	f["cooldown_until"] = until
	r.sink.Edge(t.Acct, t.App, t.Host, "warn", "trip burst "+f["client"]+" until "+until, f)
}

// BurstRuleID is the probe-burst cool-down rule's ID (edgeguard.BurstRule,
// which imports this package), so a trip record names the rule a burst
// match names.
const BurstRuleID = "burst.probe-burst.cooldown"

// fields builds the redacted record body shared by not-found and match records.
// Empty values are left out. Every request-derived string is bounded and has
// its controls escaped: the method is one of a few words, the path and query
// names go through MaskPath and QueryNames.
func (r *Recorder) fields(x Response, kind Kind) map[string]string {
	f := map[string]string{
		"kind":   string(kind),
		"method": Method(x.Method),
		"path":   MaskPath(x.Path),
		"ua":     UAFamily(x.UA),
		"status": strconv.Itoa(x.Status),
	}
	set(f, "qnames", QueryNames(x.RawQuery))
	set(f, "env", x.Environment)
	set(f, "selected_box", truncate(escapeControls(strings.ToValidUTF8(x.SelectedBox, "\ufffd")), 128))
	if x.Attempts > 0 {
		f["attempts"] = strconv.Itoa(x.Attempts)
	}
	set(f, "country", x.Country)
	set(f, "client", ClientPrefix(x.ClientIP))
	if key := ClientKey(x.ClientIP); key != "" {
		set(f, "cid", ClientHash(r.saltFor(x.When.UTC().Format("2006-01-02")), key))
	}
	if x.WokeKnown {
		f["woke"] = "0"
		if x.Woke {
			f["woke"] = "1"
		}
	}
	return f
}

func set(f map[string]string, k, v string) {
	if v != "" {
		f[k] = v
	}
}

// Flush writes one minute record for every app and minute that ended before
// now, oldest first, and forgets them. The minute still open is left alone so
// late responses land in it.
func (r *Recorder) Flush(now time.Time) {
	if r == nil {
		return
	}
	cutoff := now.UTC().Truncate(time.Minute)
	type done struct {
		k minuteKey
		c minuteCounts
	}
	var out []done
	r.mu.Lock()
	for k, c := range r.minutes {
		if k.minute.Before(cutoff) {
			out = append(out, done{k, *c})
			delete(r.minutes, k)
		}
	}
	r.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i].k, out[j].k
		if !a.minute.Equal(b.minute) {
			return a.minute.Before(b.minute)
		}
		if a.acct != b.acct {
			return a.acct < b.acct
		}
		return a.app < b.app
	})
	for _, d := range out {
		minute := d.k.minute.Format(time.RFC3339)
		n := strconv.Itoa
		f := map[string]string{
			"kind":             string(KindMinute),
			"minute":           minute,
			"s2xx":             n(d.c.s2xx),
			"s3xx":             n(d.c.s3xx),
			"s4xx":             n(d.c.s4xx),
			"s404":             n(d.c.s404),
			"s5xx":             n(d.c.s5xx),
			"wakes":            n(d.c.wakes),
			"wakes404":         n(d.c.wakes404),
			"block":            n(d.c.block),
			"watch":            n(d.c.watch),
			"dropped_notfound": n(d.c.droppedNotFound),
			"dropped_block":    n(d.c.droppedBlock),
			"dropped_watch":    n(d.c.droppedWatch),
		}
		for i, name := range methodCounters {
			f[name] = n(d.c.methods[i])
		}
		r.sink.EdgeSummary(d.k.acct, d.k.app, "", "info", "minute "+minute, f)
	}
}
