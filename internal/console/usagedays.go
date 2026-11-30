package console

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/analytics"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

// The economics sweep's per-day usage objects (console-economics-speed).
// /fleet/economics prices a period by reading every day of it: each box's
// metrics rollup and edge day, each fleet box's rollup, and the day's
// storage and census objects. An operator page is viewed seldom, so nearly
// every view missed the 60 s view cache and read the whole period one
// object after another. Two changes:
//
//   - A view reads the period's objects concurrently (readConcurrently,
//     hotreads.go): readConcurrency at a time, with no more than that many
//     bodies held at once, and the same answer, since the sweep's own code
//     decides on exactly the bytes it read before.
//   - Settled days are kept across views. A day's objects stop changing a
//     known time after the day ends (usageDaySettled), so a day before that
//     horizon is read once and kept for up to usageDayMaxAge; today and
//     yesterday are read on every cold view.
//
// Every usage object is read streaming and no further than usageDayReadCap
// and one byte (a box writes what it likes under its own prefix): an object
// over the cap is skipped as an unreadable day is, and logged.
//
// The hourly economics pass (statementsPass) already reads every day of the
// month to date from the bucket. It keeps reading them all, and leaves each
// settled day it read in the same cache (usageDayFiller), so the page's
// next cold view finds the month's settled days held and reads only today
// and yesterday. That adds no request.

// The cache's bounds. A body over usageDayCacheMaxBody is read on every
// view and never kept; the whole cache holds at most usageDayCacheMaxBytes,
// counting usageDayEntryOverhead and the key for every entry, a remembered
// absence included. Past the budget the oldest days go first: month to
// date, the page's default, is the last to lose its days. An entry is
// trusted for usageDayMaxAge after it was read, then read again.
const (
	usageDayCacheMaxBody  = 1 << 20
	usageDayCacheMaxBytes = 64 << 20
	usageDayEntryOverhead = 64
	usageDayMaxAge        = 6 * time.Hour
)

// usageDayReadCap is the most bytes the console reads of one usage day
// object; past it the object is skipped. A day rollup indented as the box
// agent writes it is about 23 KB per instance (cpu and memory, tagged with
// its tenant) and an edge day about 5 KB per host, so 8 MiB holds a box
// running some 350 instances, or serving some 1,600 hosts, all day: well
// past any box today. Ten reads at a time (readConcurrency) hold at most
// 80 MiB. A variable only so a test can show the bound with small objects.
var usageDayReadCap int64 = 8 << 20

// errUsageDayTooLarge is the read error of a usage day object over
// usageDayReadCap. The sweep skips it as it skips any day it cannot read.
var errUsageDayTooLarge = errors.New("console: usage day object over the read cap")

// usageDayEntry is one settled day object read at at: its body and ETag,
// or the error the read gave and will give again for the same object (it
// does not exist, os.ErrNotExist, or it is over the cap,
// errUsageDayTooLarge), returned again as it was.
type usageDayEntry struct {
	date   string
	at     time.Time
	body   []byte
	etag   string
	absent error
}

func (e usageDayEntry) size(key string) int64 {
	return int64(len(key) + len(e.body) + len(e.etag) + usageDayEntryOverhead)
}

// usageDayCache holds settled day objects by key, for the days the page
// can show: the first of last month (the "last" period's first day; "7d"
// never reaches further back) up to the day before yesterday. Days that
// leave that window are dropped by prune, which every view and every pass
// runs first.
type usageDayCache struct {
	mu      sync.Mutex
	entries map[string]usageDayEntry
	bytes   int64
}

// usageDayDate is the date a usage day object's key names, for the five
// families the economics sweep reads: metrics.DayKey and usage.EdgeDayKey
// under the platform root or a fleet's prefix, usage.StorageDayKey and
// usage.CensusDayKey; for an app's analytics day file; and for the
// instance usage family under the root only (usage.InstanceDayKey, which
// the usage read reads). Any other key is not a day object (ok false), and
// is read through untouched.
func usageDayDate(key string) (date string, ok bool) {
	if strings.HasPrefix(key, usage.InstancesPrefix) {
		// Its last segment is the app, not the date.
		_, date, _, _, ok := usage.ParseInstanceDayKey(key)
		return date, ok
	}
	rest, ok := strings.CutSuffix(key, ".json")
	if !ok {
		return "", false
	}
	i := strings.LastIndexByte(rest, '/')
	if i < 0 {
		return "", false
	}
	date = rest[i+1:]
	if _, err := time.Parse("2006-01-02", date); err != nil {
		return "", false
	}
	if key == usage.StorageDayKey(date) || key == usage.CensusDayKey(date) {
		return date, true
	}
	dir := rest[:i]
	if fleetRest, ok := strings.CutPrefix(dir, "fleets/"); ok {
		j := strings.IndexByte(fleetRest, '/')
		if j <= 0 {
			return "", false
		}
		fleet, inner := fleetRest[:j], fleetRest[j+1:]
		if !keySegment(fleet) {
			return "", false
		}
		if box, ok := daysDirBox(inner, "metrics/boxes/"); ok {
			return date, key == "fleets/"+fleet+"/"+metrics.DayKey(box, date)
		}
		// A fleet box's edge day, which readEdgeDays reads beside the root
		// boxes' (edgedays.go).
		box, ok := daysDirBox(inner, usage.EdgeBoxesPrefix)
		return date, ok && key == "fleets/"+fleet+"/"+usage.EdgeDayKey(box, date)
	}
	if box, ok := daysDirBox(dir, "metrics/boxes/"); ok {
		return date, key == metrics.DayKey(box, date)
	}
	if box, ok := daysDirBox(dir, usage.EdgeBoxesPrefix); ok {
		return date, key == usage.EdgeDayKey(box, date)
	}
	// An app's analytics day file (analytics.DayKey), which the Analytics
	// tab and the Overview's traffic card read through the same cache:
	// apps/<sqid>/<app>/analytics/<box>/days/<date>.json.
	if parts := strings.Split(dir, "/"); len(parts) == 6 && parts[0] == "apps" && parts[3] == "analytics" && parts[5] == "days" {
		want, err := analytics.DayKey(parts[1], parts[2], parts[4], date)
		return date, err == nil && key == want
	}
	return "", false
}

// daysDirBox is the box of a "<prefix><box>/days" directory.
func daysDirBox(dir, prefix string) (string, bool) {
	rest, ok := strings.CutPrefix(dir, prefix)
	if !ok {
		return "", false
	}
	box, ok := strings.CutSuffix(rest, "/days")
	return box, ok && keySegment(box)
}

// keySegment reports whether s is one plain key segment: not empty, no
// slash, and not "." or "..", which a path-cleaning store would resolve to
// another directory than the key names.
func keySegment(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.Contains(s, "/")
}

// usageDaySettled reports whether date's objects have stopped changing by
// now: true from the start of the second UTC day after it (date+2 00:00),
// so today and yesterday are never settled. The writers bound a day's last
// write well inside that:
//
//   - A box's metrics rollup (and a fleet box's, the same agent under its
//     fleet's prefix) is written when an hour closes: metricsFlush rolls up
//     every hour older than the current one still in its buffer
//     (internal/host/metrics_loop.go:221-245), and that buffer holds at most
//     samplerMaxBuf (120) one-minute samples, about two hours of a running
//     box (metrics_loop.go:44, the cap enforced in tick, :148-152). The
//     restart repair backfillPrevHourRollup rolls up only the hour before
//     the process started (metrics_loop.go:291-322). So the last write to a
//     day lands about two hours after it ends, plus a five-minute flush.
//     The cap counts samples, not their age: a box suspended with samples
//     in its buffer (a device asleep across a month end, say) writes them
//     to their old day when it wakes, however late. usageDayMaxAge is what
//     brings such a write to the page.
//   - A box's edge day takes deltas for the day the flush runs in, never an
//     earlier one (usage.UpsertEdgeDay, internal/usage/edge.go:117-122,
//     called every five minutes with time.Now(), internal/host/usage_loop.go).
//   - The storage and census days are create-only (usage.CreateDayObject)
//     and written only for the day the pass runs in
//     (internal/console/economicspass.go censusPass and storagePass).
//
// A day becomes settled at least 24 hours after its end, past all of these
// with a day's margin for clock skew and retries. A late write past that
// (a suspended box, a box whose clock was wrong) is not caught by the
// horizon: a kept day is read again once it is usageDayMaxAge old, and the
// hourly pass reads every day of the month to date again, so such a write
// shows within six hours, within an hour for this month's days. The sweep
// lists only the box prefixes, never the day objects, so there is no
// listing ETag to check a kept day against without a request.
func usageDaySettled(date string, now time.Time) bool {
	d, err := time.Parse("2006-01-02", date)
	if err != nil {
		return false
	}
	today := now.UTC().Truncate(24 * time.Hour)
	return !d.After(today.AddDate(0, 0, -2))
}

// usageDayFirstKept is the oldest date the cache keeps at now: the first of
// last month, the oldest day any economics period starts on, or the first
// day of the Analytics tab's 30 days when that is older (early March, when
// last month is February).
func usageDayFirstKept(now time.Time) string {
	now = now.UTC()
	first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -1, 0)
	if a := now.Truncate(24*time.Hour).AddDate(0, 0, -29); a.Before(first) {
		first = a
	}
	return usage.DayOf(first)
}

// get is key's entry, when it was read less than usageDayMaxAge before now.
func (c *usageDayCache) get(key string, now time.Time) (usageDayEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || now.Sub(e.at) >= usageDayMaxAge {
		return usageDayEntry{}, false
	}
	return e, true
}

// put keeps one settled read, made at now: a body no larger than
// usageDayCacheMaxBody (put keeps it; the caller must not change it), a
// not-found or an object over the read cap. Any other error says nothing
// about the day and changes nothing; tooBig (a body read whole but too
// large to keep) drops a copy held from before. Past the budget, the
// oldest days are dropped first, which may be this one.
func (c *usageDayCache) put(key, date string, body []byte, etag string, err error, now time.Time) {
	var e usageDayEntry
	switch {
	case err == nil:
		e = usageDayEntry{date: date, at: now, body: body, etag: etag}
	case errors.Is(err, errUsageDayTooBigToKeep):
		c.mu.Lock()
		c.dropLocked(key)
		c.mu.Unlock()
		return
	case errors.Is(err, os.ErrNotExist), errors.Is(err, errUsageDayTooLarge):
		e = usageDayEntry{date: date, at: now, absent: err}
	default:
		return
	}
	if date < usageDayFirstKept(now) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]usageDayEntry{}
	}
	c.dropLocked(key)
	c.entries[key] = e
	c.bytes += e.size(key)
	for c.bytes > usageDayCacheMaxBytes {
		oldest := ""
		for k, o := range c.entries {
			if oldest == "" || o.date < c.entries[oldest].date || (o.date == c.entries[oldest].date && k < oldest) {
				oldest = k
			}
		}
		c.dropLocked(oldest)
	}
}

func (c *usageDayCache) dropLocked(key string) {
	if e, ok := c.entries[key]; ok {
		c.bytes -= e.size(key)
		delete(c.entries, key)
	}
}

// prune drops the days no period the page offers can show any more.
func (c *usageDayCache) prune(now time.Time) {
	first := usageDayFirstKept(now)
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.entries {
		if e.date < first {
			c.dropLocked(k)
		}
	}
}

// held is the cache's entry count and bytes, for the tests.
func (c *usageDayCache) held() (n int, bytes int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries), c.bytes
}

// usageDayStore reads usage day objects through the settled-day cache.
// Every other request passes through to the store untouched, Open included.
//
// A usage day object is read streaming (Open) and no further than
// usageDayReadCap and one byte. While it is read, a copy is kept of a body
// no larger than usageDayCacheMaxBody for the cache; a larger one is only
// passed on. So one read holds at most the body its reader takes, plus a
// copy of at most usageDayCacheMaxBody.
//
// A page view's store (use true) answers a settled day from the cache when
// it holds a read younger than usageDayMaxAge, and keeps each settled day it
// reads. Today's and yesterday's storage days are read once per view rather
// than twice (sweepUsage reads them for coverage and foldStorageAndCensus
// for bytes): at most two bodies, each no larger than usageDayCacheMaxBody,
// held for the view.
//
// The economics pass's store (use false) reads everything from the bucket
// and keeps each settled day it read, replacing what was held: so a day the
// pass has read is never older than the pass.
type usageDayStore struct {
	release.Store
	cache *usageDayCache
	now   time.Time
	use   bool

	mu   sync.Mutex
	view map[string]fetched
}

// errUsageDayTooBigToKeep is what a read leaves for the cache when it read
// a body whole that is too large to keep: drop any copy held from before.
var errUsageDayTooBigToKeep = errors.New("console: usage day object too large to keep")

// usageDayReader is a page view's store over the cache, at now.
func (s *Server) usageDayReader(now time.Time) *usageDayStore {
	s.usageDays.prune(now)
	return &usageDayStore{Store: s.cfg.Releases, cache: &s.usageDays, now: now, use: true, view: map[string]fetched{}}
}

// usageDayFiller is the economics pass's store: it reads the bucket and
// fills the cache.
func (s *Server) usageDayFiller(now time.Time) *usageDayStore {
	s.usageDays.prune(now)
	return &usageDayStore{Store: s.cfg.Releases, cache: &s.usageDays, now: now}
}

// usageDayLimit is readConcurrently's limit for the economics sweep: the
// read cap for a usage day object, none for anything else.
func usageDayLimit(key string) int64 {
	if _, ok := usageDayDate(key); ok {
		return usageDayReadCap
	}
	return 0
}

// Get is Open read whole: for a usage day object, no further than the cap.
func (d *usageDayStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if _, ok := usageDayDate(key); !ok {
		return d.Store.Get(ctx, key)
	}
	rc, etag, err := d.open(ctx, key)
	if err != nil {
		return nil, "", err
	}
	defer rc.Close()
	body, err := io.ReadAll(rc)
	if err != nil {
		return nil, "", err
	}
	return body, etag, nil
}

// Open streams key (release.Opener). A usage day object comes from the
// cache when it holds it, and otherwise from the store through a
// usageDayRead.
func (d *usageDayStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	return d.open(ctx, key)
}

// open is Open, under a name of its own: the claim authority census
// (claim_authority_census_test.go) reviews every call of a method named
// Open, and this one opens nothing but a read.
func (d *usageDayStore) open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	date, ok := usageDayDate(key)
	if !ok {
		return release.OpenObject(ctx, d.Store, key)
	}
	settled := usageDaySettled(date, d.now)
	if settled && d.use {
		if e, hit := d.cache.get(key, d.now); hit {
			if e.absent != nil {
				return nil, "", e.absent
			}
			return io.NopCloser(bytes.NewReader(e.body)), e.etag, nil
		}
	}
	once := d.use && !settled && key == usage.StorageDayKey(date)
	if once {
		d.mu.Lock()
		f, seen := d.view[key]
		d.mu.Unlock()
		if seen {
			if f.err != nil {
				return nil, "", f.err
			}
			return io.NopCloser(bytes.NewReader(f.body)), f.etag, nil
		}
	}
	// keep takes what a finished read leaves behind: a body small enough to
	// keep, or an error that will be the same next time.
	keep := func(body []byte, etag string, err error) {
		if settled {
			d.cache.put(key, date, body, etag, err, d.now)
		}
		if once && (err == nil || errors.Is(err, os.ErrNotExist) || errors.Is(err, errUsageDayTooLarge)) {
			d.mu.Lock()
			d.view[key] = fetched{body: body, etag: etag, err: err}
			d.mu.Unlock()
		}
	}
	rc, etag, err := release.OpenObject(ctx, d.Store, key)
	if err != nil {
		keep(nil, "", err)
		return nil, "", err
	}
	return &usageDayRead{ctx: ctx, rc: rc, key: key, etag: etag, keeping: settled || once, keep: keep}, etag, nil
}

// usageDayRead is one usage day object streaming from the store. It never
// asks for more than one byte past usageDayReadCap, and fails with
// errUsageDayTooLarge once that byte has come. While the body is no larger
// than usageDayCacheMaxBody it keeps a copy for the cache. When the read
// ends, at the end of the body or at the cap, it hands keep the copy or
// the error, once.
type usageDayRead struct {
	ctx     context.Context
	rc      io.ReadCloser
	key     string
	etag    string
	n       int64
	copy    []byte
	keeping bool
	done    bool
	keep    func(body []byte, etag string, err error)
}

func (r *usageDayRead) Read(p []byte) (int, error) {
	if r.n > usageDayReadCap {
		return 0, fmt.Errorf("%s: %w", r.key, errUsageDayTooLarge)
	}
	if room := usageDayReadCap + 1 - r.n; int64(len(p)) > room {
		p = p[:room]
	}
	n, err := r.rc.Read(p)
	r.n += int64(n)
	if r.keeping {
		if int64(len(r.copy)+n) > usageDayCacheMaxBody {
			r.keeping, r.copy = false, nil
		} else {
			r.copy = append(r.copy, p[:n]...)
		}
	}
	if r.n > usageDayReadCap {
		tooLarge := fmt.Errorf("%s: %w", r.key, errUsageDayTooLarge)
		if !r.done {
			r.done = true
			log.Printf("console: sweep usage: %s is over %d bytes; skipped like an unreadable day", r.key, usageDayReadCap)
			jobFailed(r.ctx, fmt.Errorf("sweep usage: %w", tooLarge))
			r.keep(nil, "", tooLarge)
		}
		return n, tooLarge
	}
	if err == io.EOF && !r.done {
		r.done = true
		if r.keeping {
			if r.copy == nil {
				r.copy = []byte{}
			}
			r.keep(r.copy, r.etag, nil)
		} else {
			r.keep(nil, "", errUsageDayTooBigToKeep)
		}
	}
	return n, err
}

func (r *usageDayRead) Close() error { return r.rc.Close() }

// economicsUsage is what the dashboard reads per day for one period: the
// sweep with storage and census folded in (or the error either returned),
// and the fleet meters (or the error that degrades them to a warning).
type economicsUsage struct {
	sweep    *usageSweep
	err      error
	fleet    map[string]map[string]float64
	fleetErr error
}

// readEconomicsUsage is buildEconomicsView's per-day read: sweepUsage,
// foldStorageAndCensus and fleetMeters, in that order, over a page view's
// cache store, read concurrently. The registry is asked once, before.
func (s *Server) readEconomicsUsage(ctx context.Context, from, to time.Time, attrib *usageAttribution, now time.Time) (economicsUsage, prefetchStats) {
	boxes, boxesErr := s.fleetMeterBoxes()
	st := s.usageDayReader(now)
	// "{}" decodes to an empty rollup, edge, storage and census day, which
	// every reader here takes without a word.
	out, held := readConcurrentlyStats(ctx, st, []byte("{}"), usageDayLimit, func(rs release.Store) economicsUsage {
		sweep, err := s.sweepUsage(ctx, rs, from, to, attrib)
		if err != nil {
			return economicsUsage{err: err}
		}
		if err := s.foldStorageAndCensus(ctx, rs, from, to, sweep.PerAccount); err != nil {
			return economicsUsage{err: err}
		}
		out := economicsUsage{sweep: sweep, fleetErr: boxesErr}
		if boxesErr == nil {
			out.fleet = fleetMetersFrom(ctx, rs, boxes, from, to)
		}
		return out
	})
	// The sweep skips a day it cannot read, and a read cut off by the
	// deadline is one: a sweep that ran out of time is a failed sweep, never
	// partial totals.
	if err := ctx.Err(); err != nil && out.err == nil {
		out = economicsUsage{err: fmt.Errorf("console: sweep usage: %w", err)}
	}
	return out, held
}
