package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/economics"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

// The economics sweep's speed (console-economics-speed): its per-day reads
// run concurrently, and settled days are kept across views. Every test
// here runs over newPerfFixture, whose console reads a real S3 store over
// the fake, and counts what reaches the fake.

// econViewCold forgets LoadEconomics's per-period view cache, so the next
// view sweeps; the settled-day cache is left as it is.
func econViewCold(fx *consoleFixture) {
	c := &fx.srv.economicsCache
	c.mu.Lock()
	c.entries = nil
	c.mu.Unlock()
}

// econAllCold forgets the view cache and the settled-day cache: a console
// that has read nothing for the page.
func econAllCold(fx *consoleFixture) {
	econViewCold(fx)
	d := &fx.srv.usageDays
	d.mu.Lock()
	d.entries, d.bytes = nil, 0
	d.mu.Unlock()
}

// econDates is every date from the first of last month to today, the days
// any period the page offers can show.
func econDates(now time.Time) []string {
	var out []string
	first, _ := time.Parse("2006-01-02", usageDayFirstKept(now))
	for d := first; !d.After(now.UTC()); d = d.AddDate(0, 0, 1) {
		out = append(out, usage.DayOf(d))
	}
	return out
}

// econPeriodDates is the dates period sweeps at now.
func econPeriodDates(period string, now time.Time) []string {
	from, to := economicsPeriodBounds(period, now)
	var out []string
	for d := from.UTC().Truncate(24 * time.Hour); !d.After(to.UTC().Truncate(24 * time.Hour)); d = d.AddDate(0, 0, 1) {
		out = append(out, usage.DayOf(d))
	}
	return out
}

// econRollup is a metrics day with one platform unit and one instance
// whose hour the box tagged with acct, sized by n so that every day adds
// something different. Every figure is a sum of binary fractions, so a
// period's totals are exact in any order: the sweep adds a day's units in
// map order, which varies from run to run.
func econRollup(box, date, acct string, n int) metrics.DayRollup {
	cpu := 0.25 * float64(n%4+1)
	return metrics.DayRollup{V: 1, Box: box, Date: date, Hours: map[string]metrics.HourAgg{
		"09": {
			Host: map[string]metrics.Agg{"cpu": {Avg: 0.5, N: 60}},
			Units: map[string]map[string]metrics.Agg{
				"caddy.service":                {"cpu": {Avg: cpu, N: 60}, "mem_bytes": {Avg: 5e8, N: 60}},
				"carlos-exec@shop.example.com": {"cpu": {Avg: cpu / 2, N: 60}, "mem_bytes": {Avg: 1e9, N: 60}},
			},
			Owned: map[string][]metrics.OwnedAgg{"carlos-exec@shop.example.com": {{
				Owner:   metrics.Owner{Account: acct, App: "kass"},
				Metrics: map[string]metrics.Agg{"cpu": {Avg: cpu / 2, N: 60}, "mem_bytes": {Avg: 1e9, N: 60}},
			}}},
		},
	}}
}

// seedEconomicsDays writes, for every date, both platform boxes' rollups,
// an edge day for box-a, fleet-a's pi-1 rollup, and the storage and
// census days, straight into the bucket (none of it counted).
func seedEconomicsDays(t *testing.T, fx *consoleFixture, dates []string) {
	t.Helper()
	for i, date := range dates {
		econPut(t, fx, date, i)
	}
}

// econPut writes date's objects, sized by n.
func econPut(t *testing.T, fx *consoleFixture, date string, n int) {
	t.Helper()
	ctx := context.Background()
	put := func(key string, v any) {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		_, etag, _ := fx.rel.Get(ctx, key)
		if _, err := fx.rel.Put(ctx, key, raw, etag); err != nil {
			t.Fatal(err)
		}
	}
	for _, box := range []string{"box-a", "box-b"} {
		put(metrics.DayKey(box, date), econRollup(box, date, fx.sqid, n))
	}
	put("fleets/fleet-a/"+metrics.DayKey("pi-1", date), metrics.DayRollup{V: 1, Box: "pi-1", Date: date,
		Hours: map[string]metrics.HourAgg{"10": {Host: map[string]metrics.Agg{"cpu": {Avg: 0.1, N: 15 * (n%4 + 1)}}}}})
	put(usage.EdgeDayKey("box-a", date), usage.EdgeDay{V: 1, Box: "box-a", Date: date, Hours: map[string]map[string]usage.EdgeRow{
		"09": {"kass.carlosapp.dev": {Account: fx.sqid, App: "kass", Requests: int64(1000 * (n + 1)), BytesOut: int64(5e8) * int64(n%3+1)}},
	}})
	put(usage.StorageDayKey(date), usage.StorageDay{V: 1, Date: date, Apps: map[string]usage.AppStorage{
		fx.sqid + "/kass": {BucketBytes: int64(1e9) * int64(n%5+1)},
	}})
	put(usage.CensusDayKey(date), usage.CensusDay{V: 1, Date: date, Accounts: map[string]usage.CensusAccount{
		fx.sqid: {Apps: n%3 + 1, Routes: 2},
	}})
}

// econReference is the economics sweep as it read before
// console-economics-speed: sweepUsage, foldStorageAndCensus and fleetMeters
// one read after another straight from the bucket, fleet meters merged in
// as buildEconomicsView merges them.
type econRef struct {
	meters          map[string]map[string]float64
	boxes           map[string]economics.BoxLoad
	covered, period int
	err             error
}

func econReference(t *testing.T, fx *consoleFixture, period string, now time.Time) econRef {
	t.Helper()
	ctx := context.Background()
	from, to := economicsPeriodBounds(period, now)
	attrib, _, err := fx.srv.loadAttributionForEconomics()
	if err != nil {
		t.Fatal(err)
	}
	st := fx.srv.cfg.Releases
	sweep, err := fx.srv.sweepUsage(ctx, st, from, to, attrib)
	if err != nil {
		return econRef{err: err}
	}
	if err := fx.srv.foldStorageAndCensus(ctx, st, from, to, sweep.PerAccount); err != nil {
		return econRef{err: err}
	}
	fleet, err := fx.srv.fleetMeters(ctx, st, from, to)
	if err != nil {
		t.Fatal(err)
	}
	for acct, mm := range fleet {
		dst := sweep.PerAccount[acct]
		if dst == nil {
			dst = map[string]float64{}
			sweep.PerAccount[acct] = dst
		}
		for m, v := range mm {
			dst[m] += v
		}
	}
	return econRef{meters: sweep.PerAccount, boxes: sweep.PerBox, covered: sweep.CoveredDays, period: sweep.PeriodDays}
}

// econMatches compares a view with the reference: every meter of every
// account, exactly, every box's load, and the coverage.
func econMatches(t *testing.T, label string, v *EconomicsView, ref econRef) {
	t.Helper()
	var pl economicsPayload
	if err := json.Unmarshal([]byte(v.DataJSON), &pl); err != nil {
		t.Fatal(err)
	}
	for acct, mm := range pl.Meters {
		want := ref.meters[acct]
		if len(want) == 0 && len(mm) == 0 {
			continue
		}
		if !reflect.DeepEqual(mm, want) {
			t.Errorf("%s: account %s meters\n got  %v\n want %v", label, acct, mm, want)
		}
	}
	for acct, mm := range ref.meters {
		if _, ok := pl.Meters[acct]; !ok && len(mm) > 0 {
			t.Errorf("%s: account %s missing from the view", label, acct)
		}
	}
	if len(ref.meters) == 0 {
		t.Errorf("%s: the reference read no usage: the seeds missed", label)
	}
	if !reflect.DeepEqual(pl.BoxLoads, ref.boxes) {
		t.Errorf("%s: box loads\n got  %v\n want %v", label, pl.BoxLoads, ref.boxes)
	}
	if v.CoveredDays != ref.covered || v.PeriodDays != ref.period {
		t.Errorf("%s: coverage %d/%d, want %d/%d", label, v.CoveredDays, v.PeriodDays, ref.covered, ref.period)
	}
}

// econView asks for the page (so the view is the one the route renders)
// and returns the view it rendered from.
func econView(t *testing.T, fx *consoleFixture, c *http.Client, path, period string) *EconomicsView {
	t.Helper()
	u := fx.ts.URL + path
	if period != "" {
		u += "?period=" + period
	}
	if st, _, body := get(t, c, u); st != http.StatusOK {
		t.Fatalf("%s = %d:\n%s", u, st, body)
	}
	v, err := fx.srv.LoadEconomics(context.Background(), period)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// econDayGets is the day objects a recorder saw read, by key.
func econDayGets(rec *s3Recorder) map[string]int {
	out := map[string]int{}
	for _, q := range rec.all() {
		if q.Method == http.MethodGet && q.Key != "" {
			if _, ok := usageDayDate(q.Key); ok {
				out[q.Key]++
			}
		}
	}
	return out
}

// TestEconomicsViewsMatchTheSequentialSweep: over a seeded period, every
// period's view is the sweep read one object after another from the bucket:
// cold with nothing held, cold again with the settled days held, and cold
// after the economics pass filled the cache.
func TestEconomicsViewsMatchTheSequentialSweep(t *testing.T) {
	perfCaptureLogs(t)
	fx, _ := newPerfFixture(t)
	c := signInPaul(t, fx)
	seedEconomicsDays(t, fx, econDates(time.Now()))
	for _, period := range []string{"mtd", "last", "7d"} {
		ref := econReference(t, fx, period, time.Now())
		if ref.err != nil {
			t.Fatal(ref.err)
		}
		econAllCold(fx)
		econMatches(t, period+" (nothing held)", econView(t, fx, c, "/fleet/economics", period), ref)
		econViewCold(fx)
		econMatches(t, period+" (settled days held)", econView(t, fx, c, "/fleet/economics/accounts", period), ref)
		econAllCold(fx)
		if err := fx.srv.statementsPass(context.Background(), time.Now()); err != nil {
			t.Fatal(err)
		}
		econMatches(t, period+" (after the pass)", econView(t, fx, c, "/fleet/economics", period), ref)
	}
}

// TestEconomicsColdViewReadsOnlyUnsettledDays: the first cold view reads
// every day of the period once; a second cold view reads today's and
// yesterday's objects again and no settled day; and after the economics
// pass, a cold month-to-date view on a console that had read nothing reads
// only the unsettled days too.
func TestEconomicsColdViewReadsOnlyUnsettledDays(t *testing.T) {
	perfCaptureLogs(t)
	fx, lat := newPerfFixture(t)
	c := signInPaul(t, fx)
	now := time.Now()
	seedEconomicsDays(t, fx, econDates(now))
	rec := recordS3(lat, nil)
	// Per day: both platform boxes' rollups, box-a's edge day, pi-1's
	// rollup, and the storage and census days.
	const perDay = 6
	for _, period := range []string{"mtd", "last", "7d"} {
		dates := econPeriodDates(period, now)
		unsettled := 0
		for _, d := range dates {
			if !usageDaySettled(d, now) {
				unsettled++
			}
		}
		econAllCold(fx)
		rec.reset()
		econView(t, fx, c, "/fleet/economics", period)
		gets := econDayGets(rec)
		if len(gets) != perDay*len(dates) {
			t.Errorf("%s first cold view: %d day objects read, want %d (%d days)", period, len(gets), perDay*len(dates), len(dates))
		}
		for k, n := range gets {
			if n > 1 {
				t.Errorf("%s first cold view: %s read %d times", period, k, n)
			}
		}
		econViewCold(fx)
		rec.reset()
		econView(t, fx, c, "/fleet/economics", period)
		gets = econDayGets(rec)
		for k := range gets {
			if date, _ := usageDayDate(k); usageDaySettled(date, now) {
				t.Errorf("%s second cold view: read settled %s again", period, k)
			}
		}
		if len(gets) != perDay*unsettled {
			t.Errorf("%s second cold view: %d day objects read, want %d (%d unsettled days):\n%v", period, len(gets), perDay*unsettled, unsettled, gets)
		}
		rec.reset()
		econView(t, fx, c, "/fleet/economics/accounts", period)
		if n := len(rec.all()); n != 0 {
			t.Errorf("%s warm view: %d S3 requests, want 0", period, n)
		}
	}

	econAllCold(fx)
	if err := fx.srv.statementsPass(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	rec.reset()
	econView(t, fx, c, "/fleet/economics", "mtd")
	for k := range econDayGets(rec) {
		if date, _ := usageDayDate(k); usageDaySettled(date, now) {
			t.Errorf("cold view after the pass: read settled %s, which the pass had read", k)
		}
	}
}

// TestEconomicsRereadsUnsettledAndChangedDays: a change to today's or
// yesterday's objects shows on the next cold view; a settled day is kept as
// read until the economics pass reads it again, and the pass's copy shows
// on the next cold view.
func TestEconomicsRereadsUnsettledAndChangedDays(t *testing.T) {
	perfCaptureLogs(t)
	fx, _ := newPerfFixture(t)
	c := signInPaul(t, fx)
	now := time.Now()
	dates := econDates(now)
	seedEconomicsDays(t, fx, dates)
	// "last" and "mtd" between them cover yesterday, today and settled
	// days; each view is compared with the sequential sweep.
	check := func(label string) {
		t.Helper()
		for _, period := range []string{"mtd", "last"} {
			econViewCold(fx)
			econMatches(t, label+" "+period, econView(t, fx, c, "/fleet/economics", period), econReference(t, fx, period, now))
		}
	}
	check("before any change")

	today, yesterday := dates[len(dates)-1], dates[len(dates)-2]
	econPut(t, fx, today, 101)
	econPut(t, fx, yesterday, 102)
	check("today and yesterday changed")

	// A settled day changed in the bucket (which its writers never do) is
	// kept as read until the economics pass reads it again. The pass reads
	// month to date, so take this month's first day when it is settled, and
	// otherwise last month's, read by the pass as it ran at that month's end.
	settled, period, passAt := dates[len(dates)-1][:8]+"01", "mtd", now
	if !usageDaySettled(settled, now) {
		settled, period = dates[0], "last"
		d, _ := time.Parse("2006-01-02", settled)
		passAt = time.Date(d.Year(), d.Month()+1, 0, 23, 0, 0, 0, time.UTC)
	}
	view := func() *EconomicsView {
		t.Helper()
		econViewCold(fx)
		return econView(t, fx, c, "/fleet/economics", period)
	}
	before := view()
	econPut(t, fx, settled, 103)
	if after := view(); after.DataJSON != before.DataJSON {
		t.Errorf("settled %s changed in the bucket: the cold view re-read it, want it kept until the pass reads it", settled)
	}
	if err := fx.srv.statementsPass(context.Background(), passAt); err != nil {
		t.Fatal(err)
	}
	after := view()
	if after.DataJSON == before.DataJSON {
		t.Errorf("settled %s: the view after the pass still shows the copy from before it", settled)
	}
	econMatches(t, "after the pass read changed "+settled, after, econReference(t, fx, period, now))
}

// TestEconomicsOversizedUsageHoldsTheWindow: a box that writes many usage
// objects far over the read cap costs a cold view no more than
// readConcurrency times the cap held at once, however large the objects;
// each is read no further than one byte past the cap and skipped as an
// unreadable day is. A settled one is remembered as over the cap, so the
// next cold view does not read it again, and the answer is the sequential
// sweep's over the objects within the cap.
func TestEconomicsOversizedUsageHoldsTheWindow(t *testing.T) {
	perfCaptureLogs(t)
	fx, lat := newPerfFixture(t)
	c := signInPaul(t, fx)
	ctx := context.Background()
	now := time.Now()
	seedEconomicsDays(t, fx, econDates(now))
	prev := usageDayReadCap
	usageDayReadCap = 64 << 10
	t.Cleanup(func() { usageDayReadCap = prev })
	ref := econReference(t, fx, "last", now)
	if ref.err != nil {
		t.Fatal(ref.err)
	}
	// Sixteen times the cap each, three windows' worth.
	huge := int(16 * usageDayReadCap)
	var floods []string
	for _, date := range econPeriodDates("last", now) {
		if len(floods) == 3*readConcurrency {
			break
		}
		if !usageDaySettled(date, now) {
			continue
		}
		raw, err := json.Marshal(econRollup("flood", date, fx.sqid, len(floods)))
		if err != nil {
			t.Fatal(err)
		}
		body := append(raw, []byte(strings.Repeat(" ", huge-len(raw)))...)
		key := metrics.DayKey("flood", date)
		if _, err := fx.rel.Put(ctx, key, body, ""); err != nil {
			t.Fatal(err)
		}
		floods = append(floods, key)
	}

	from, to := economicsPeriodBounds("last", now)
	attrib, _, err := fx.srv.loadAttributionForEconomics()
	if err != nil {
		t.Fatal(err)
	}
	// The console's bucket, instrumented: every read must stream (its Get
	// fails the test), and each stream counts what it gave and its Close.
	bucket := fx.srv.cfg.Releases
	instrument := func(label string) *streamCountStore {
		st := &streamCountStore{Store: bucket, t: t, label: label, consumed: map[string]int64{}}
		fx.srv.cfg.Releases = st
		return st
	}
	t.Cleanup(func() { fx.srv.cfg.Releases = bucket })
	checkStreams := func(st *streamCountStore, keys []string) {
		t.Helper()
		for _, k := range keys {
			if n := st.read(k); n > usageDayReadCap+1 || n == 0 {
				t.Errorf("%s: over-cap %s gave %d bytes of its stream, want at most the cap and one byte (%d)", st.label, k, n, usageDayReadCap+1)
			}
		}
		if opened, closed := st.counts(); opened == 0 || closed != opened {
			t.Errorf("%s: %d streams opened, %d closed", st.label, opened, closed)
		}
	}

	// The page's store streams a usage day itself (release.Opener), and
	// stops one byte past the cap.
	direct := instrument("a streaming open")
	rc, _, err := release.OpenObjectStreaming(ctx, fx.srv.usageDayReader(now), floods[0])
	if err != nil {
		t.Fatalf("the page store does not stream a usage day: %v", err)
	}
	if _, err := io.Copy(io.Discard, rc); !errors.Is(err, errUsageDayTooLarge) {
		t.Errorf("streaming over-cap %s: %v, want the cap's error", floods[0], err)
	}
	rc.Close()
	checkStreams(direct, floods[:1])
	econAllCold(fx)

	// The concurrent page read.
	page := instrument("the page read")
	got, held := fx.srv.readEconomicsUsage(ctx, from, to, attrib, now)
	if got.err != nil {
		t.Fatal(got.err)
	}
	checkStreams(page, floods)

	// The economics pass's sequential read, as statementsPass makes it.
	pass := instrument("the pass read")
	fill := fx.srv.usageDayFiller(now)
	if sweep, err := fx.srv.sweepUsage(ctx, fill, from, to, attrib); err != nil {
		t.Fatal(err)
	} else if _, ok := sweep.PerBox["flood"]; ok {
		t.Errorf("the pass counted an over-cap rollup")
	}
	checkStreams(pass, floods)
	fx.srv.cfg.Releases = bucket
	if bound := int64(readConcurrency) * usageDayReadCap; held.Peak > bound {
		t.Errorf("the sweep held %d bytes at once, over %d (%d bodies at the cap)", held.Peak, bound, readConcurrency)
	}
	if held.Largest > usageDayReadCap {
		t.Errorf("the sweep held a %d-byte body, over the %d-byte cap", held.Largest, usageDayReadCap)
	}
	if _, ok := got.sweep.PerBox["flood"]; ok {
		t.Errorf("an over-cap rollup was counted: %v", got.sweep.PerBox["flood"])
	}
	for _, k := range floods {
		e, ok := fx.srv.usageDays.get(k, now)
		if !ok || !errors.Is(e.absent, errUsageDayTooLarge) || e.body != nil {
			t.Errorf("%s: cache entry %v (held %v), want it remembered as over the cap, no body", k, e.absent, ok)
		}
	}
	if _, bytes := fx.srv.usageDays.held(); bytes > usageDayCacheMaxBody {
		t.Errorf("the cache holds %d bytes after a sweep of over-cap days", bytes)
	}

	rec := recordS3(lat, nil)
	econViewCold(fx)
	econMatches(t, "over-cap days", econView(t, fx, c, "/fleet/economics", "last"), ref)
	gets := econDayGets(rec)
	for _, k := range floods {
		if gets[k] != 0 {
			t.Errorf("cold view: over-cap %s read again %d times, want it remembered", k, gets[k])
		}
	}
}

// streamCountStore is a bucket every read of which must stream: its Get
// fails the test, and each reader Open hands out counts the bytes it gave
// and whether it was closed.
type streamCountStore struct {
	release.Store
	t     *testing.T
	label string

	mu             sync.Mutex
	consumed       map[string]int64
	opened, closed int
}

func (s *streamCountStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.t.Errorf("%s: Get(%s): a usage read buffered the object rather than streaming it", s.label, key)
	return s.Store.Get(ctx, key)
}

func (s *streamCountStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	rc, etag, err := release.OpenObjectStreaming(ctx, s.Store, key)
	if err != nil {
		return nil, "", err
	}
	s.mu.Lock()
	s.opened++
	s.mu.Unlock()
	return &countedStream{rc: rc, s: s, key: key}, etag, nil
}

func (s *streamCountStore) read(key string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.consumed[key]
}

func (s *streamCountStore) counts() (opened, closed int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opened, s.closed
}

type countedStream struct {
	rc     io.ReadCloser
	s      *streamCountStore
	key    string
	closed bool
}

func (c *countedStream) Read(p []byte) (int, error) {
	n, err := c.rc.Read(p)
	c.s.mu.Lock()
	c.s.consumed[c.key] += int64(n)
	c.s.mu.Unlock()
	return n, err
}

func (c *countedStream) Close() error {
	c.s.mu.Lock()
	if !c.closed {
		c.closed = true
		c.s.closed++
	}
	c.s.mu.Unlock()
	return c.rc.Close()
}

// TestEconomicsSweepPastItsDeadlineIsNotPublished: the scenario, its
// listing and the bills answer at once while one usage day is held past
// the sweep's deadline. The view fails with the deadline, as the reads one
// after another did, and nothing is cached: the next view sweeps again.
func TestEconomicsSweepPastItsDeadlineIsNotPublished(t *testing.T) {
	perfCaptureLogs(t)
	fx, lat := newPerfFixture(t)
	c := signInPaul(t, fx)
	now := time.Now()
	dates := econDates(now)
	seedEconomicsDays(t, fx, dates)
	prev := economicsSweepTimeout
	economicsSweepTimeout = 500 * time.Millisecond
	t.Cleanup(func() { economicsSweepTimeout = prev })
	held := metrics.DayKey("box-a", dates[len(dates)-1])
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	var metadata atomic.Int32
	lat.Fake().OnRequest(func(r *http.Request) (int, <-chan struct{}) {
		_, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if key == held {
			return 0, hold
		}
		if strings.HasPrefix(key, "economics/") || r.URL.Query().Get("prefix") == economics.ScenariosPrefix {
			metadata.Add(1)
		}
		return 0, nil
	})
	t.Cleanup(func() { lat.Fake().OnRequest(nil) })

	econAllCold(fx)
	start := time.Now()
	_, err := fx.srv.LoadEconomics(context.Background(), "mtd")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("LoadEconomics = %v, want the deadline", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the failed sweep took %v", took)
	}
	if metadata.Load() == 0 {
		t.Errorf("no scenario or bill read: the test held the wrong request")
	}
	e := fx.srv.economicsCacheEntry("mtd")
	e.mu.Lock()
	cached := !e.at.IsZero() || e.view != nil
	e.mu.Unlock()
	if cached {
		t.Errorf("a sweep past its deadline was cached")
	}
	if st, _, _ := get(t, c, fx.ts.URL+"/fleet/economics"); st != http.StatusInternalServerError {
		t.Errorf("page = %d, want 500 while the day is held", st)
	}
}

// TestEconomicsLateWriteAcrossTheMonthEnd: a device asleep across the month
// end wakes on the 2nd and writes the 31st's last hours, and a box that had
// written nothing for the 31st writes it. The console had already read the
// 31st (settled since the 2nd began) and kept it. The hourly pass reads only
// the new month, so the kept copy stands until it is usageDayMaxAge old;
// the first sweep after that reads the 31st again and counts the late
// hours.
func TestEconomicsLateWriteAcrossTheMonthEnd(t *testing.T) {
	perfCaptureLogs(t)
	fx, _ := newPerfFixture(t)
	ctx := context.Background()
	woke := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	const oct31 = "2026-10-31"
	if !usageDaySettled(oct31, woke) {
		t.Fatalf("%s is not settled at %v", oct31, woke)
	}
	hour := func(h int) time.Time { return time.Date(2026, 10, 31, h, 0, 0, 0, time.UTC) }
	agg := metrics.HourAgg{Host: map[string]metrics.Agg{"cpu": {Avg: 0.5, N: 60}},
		Units: map[string]map[string]metrics.Agg{"caddy.service": {"cpu": {Avg: 0.5, N: 60}}}}
	if err := metrics.UpsertRollup(ctx, fx.rel, "box-a", hour(21), agg); err != nil {
		t.Fatal(err)
	}
	attrib, _, err := fx.srv.loadAttributionForEconomics()
	if err != nil {
		t.Fatal(err)
	}
	hours := func(at time.Time) (a, b float64) {
		t.Helper()
		from, to := economicsPeriodBounds("last", at)
		got, _ := fx.srv.readEconomicsUsage(ctx, from, to, attrib, at)
		if got.err != nil {
			t.Fatal(got.err)
		}
		return got.sweep.PerBox["box-a"].Hours, got.sweep.PerBox["box-b"].Hours
	}
	if a, b := hours(woke); a != 1 || b != 0 {
		t.Fatalf("before the late writes: box-a %v hours, box-b %v, want 1 and 0", a, b)
	}
	// On the 2nd, the device writes the 31st's hours 22 and 23, and box-b
	// its whole 31st.
	for _, h := range []int{22, 23} {
		if err := metrics.UpsertRollup(ctx, fx.rel, "box-a", hour(h), agg); err != nil {
			t.Fatal(err)
		}
	}
	if err := metrics.UpsertRollup(ctx, fx.rel, "box-b", hour(12), agg); err != nil {
		t.Fatal(err)
	}
	later := woke.Add(time.Hour)
	if err := fx.srv.statementsPass(ctx, later); err != nil {
		t.Fatal(err)
	}
	if a, b := hours(later); a != 1 || b != 0 {
		t.Errorf("an hour later: box-a %v hours, box-b %v, want the kept 1 and 0 (within usageDayMaxAge)", a, b)
	}
	aged := woke.Add(usageDayMaxAge)
	if a, b := hours(aged); a != 3 || b != 1 {
		t.Errorf("usageDayMaxAge later: box-a %v hours, box-b %v, want the late writes, 3 and 1", a, b)
	}
}

// TestEconomicsFailedReadsMatchTheSequentialSweep: a day object the bucket
// refuses is skipped, as it was when the reads ran in sequence, and is not
// remembered as absent: once the bucket answers, the next cold view reads
// it. A refused box listing or bill fails the view, and when both fail the
// listing's error is the one returned, as before.
func TestEconomicsFailedReadsMatchTheSequentialSweep(t *testing.T) {
	perfCaptureLogs(t)
	fx, lat := newPerfFixture(t)
	c := signInPaul(t, fx)
	now := time.Now()
	dates := econDates(now)
	seedEconomicsDays(t, fx, dates)
	refused := map[string]bool{
		metrics.DayKey("box-a", dates[0]):              true, // settled
		usage.StorageDayKey(dates[1]):                  true, // settled, read twice per view
		usage.EdgeDayKey("box-a", dates[len(dates)-1]): true, // today
	}
	failing := true
	rec := recordS3(lat, func(q s3Req) bool { return failing && q.Method == http.MethodGet && refused[q.Key] })

	for _, period := range []string{"last", "mtd"} {
		ref := econReference(t, fx, period, now)
		if ref.err != nil {
			t.Fatal(ref.err)
		}
		econAllCold(fx)
		econMatches(t, period+" (refused)", econView(t, fx, c, "/fleet/economics", period), ref)
		econViewCold(fx)
		econMatches(t, period+" (refused, settled days held)", econView(t, fx, c, "/fleet/economics", period), ref)
	}
	failing = false
	rec.reset()
	for _, period := range []string{"last", "mtd"} {
		econViewCold(fx)
		econMatches(t, period+" (answered)", econView(t, fx, c, "/fleet/economics", period), econReference(t, fx, period, now))
	}
	if n := econDayGets(rec)[metrics.DayKey("box-a", dates[0])]; n == 0 {
		t.Errorf("the refused settled day was not read once the bucket answered")
	}

	// A refused listing or bill fails the view; the listing's error first.
	month := usage.MonthOf(now.UTC())
	for _, tc := range []struct {
		name    string
		refuse  func(q s3Req) bool
		errPart string
	}{
		{"box listing", func(q s3Req) bool { return q.Key == "" && q.Prefix == metricsBoxesPrefix }, "sweep usage"},
		{"bill", func(q s3Req) bool { return q.Key == economics.BillKey(month) }, "bill " + month},
		{"listing and bill", func(q s3Req) bool {
			return (q.Key == "" && q.Prefix == metricsBoxesPrefix) || q.Key == economics.BillKey(month)
		}, "sweep usage"},
	} {
		recordS3(lat, tc.refuse)
		econAllCold(fx)
		_, err := fx.srv.LoadEconomics(context.Background(), "mtd")
		if err == nil || !strings.Contains(err.Error(), "console: load economics: ") || !strings.Contains(err.Error(), tc.errPart) {
			t.Errorf("%s refused: LoadEconomics = %v, want a load economics error naming %q", tc.name, err, tc.errPart)
		}
		econAllCold(fx)
		if st, _, _ := get(t, c, fx.ts.URL+"/fleet/economics"); st != http.StatusInternalServerError {
			t.Errorf("%s refused: page = %d, want 500", tc.name, st)
		}
	}
	recordS3(lat, nil)
}

// TestEconomicsColdViewCounts pins the S3 requests a cold view makes over
// the walk's own fixture (no usage seeded), and logs its time with the
// walk's latency: nothing held, then the settled days held. Per day: both
// platform boxes' rollups, pi-1's rollup, and the storage and census days
// (five); per view: the two box listings, the active scenario, the
// scenario listing and two bills (six).
func TestEconomicsColdViewCounts(t *testing.T) {
	perfCaptureLogs(t)
	fx, lat := newPerfFixture(t)
	c := signInPaul(t, fx)
	now := time.Now()
	for _, route := range []string{"/fleet/economics", "/fleet/economics/accounts"} {
		for _, period := range []string{"mtd", "last"} {
			dates := econPeriodDates(period, now)
			unsettled := 0
			for _, d := range dates {
				if !usageDaySettled(d, now) {
					unsettled++
				}
			}
			path := route + "?period=" + period
			for _, pass := range []struct {
				name string
				cold func(*consoleFixture)
				want int
			}{
				{"nothing held", econAllCold, 6 + 5*len(dates)},
				{"settled days held", econViewCold, 6 + 5*unsettled},
				{"warm", func(*consoleFixture) {}, 0},
			} {
				pass.cold(fx)
				lat.Enable(true)
				r := perfOnce(fx, lat, c, perfTarget{Path: path, Expect: http.StatusOK}, func() { lat.Enable(false) })
				if r.err != nil || r.status != http.StatusOK {
					t.Fatalf("%s: %v %d", path, r.err, r.status)
				}
				if r.s3 != int64(pass.want) {
					t.Errorf("%s (%s): %d S3 requests, want %d", path, pass.name, r.s3, pass.want)
				}
				t.Logf("%s (%s, %d days): %d S3 requests, first byte %v", path, pass.name, len(dates), r.s3, r.ttfb.Round(time.Millisecond))
			}
		}
	}
}

// TestUsageDayDate: the cache knows exactly the five day-object families
// the sweep reads, by their writers' key functions.
func TestUsageDayDate(t *testing.T) {
	const d = "2026-10-03"
	for _, key := range []string{
		metrics.DayKey("box-a", d), "fleets/fleet-a/" + metrics.DayKey("pi-1", d),
		usage.EdgeDayKey("box-a", d), usage.StorageDayKey(d), usage.CensusDayKey(d),
	} {
		if got, ok := usageDayDate(key); !ok || got != d {
			t.Errorf("usageDayDate(%q) = %q, %v; want %q", key, got, ok, d)
		}
	}
	for _, key := range []string{
		"metrics/boxes/box-a/raw/2026-10-03-09.json", "economics/bills/2026-10.json", "usage/storage/x/2026-10-03.json",
		"fleets/metrics/boxes/pi/days/" + d + ".json", "metrics/boxes//days/" + d + ".json", "usage/census/2026-13-03.json",
		"status/boxes/box-a.json",
	} {
		if got, ok := usageDayDate(key); ok {
			t.Errorf("usageDayDate(%q) = %q, true; want not a day object", key, got)
		}
	}
}

// TestUsageDayCacheBounds: days outside the offered periods are dropped,
// unsettled days and failed reads are never kept, and past the byte budget
// the oldest days go first.
func TestUsageDayCacheBounds(t *testing.T) {
	now := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	for date, want := range map[string]bool{"2026-10-25": true, "2026-10-26": false, "2026-10-27": false, "2026-09-01": true} {
		if got := usageDaySettled(date, now); got != want {
			t.Errorf("settled(%s) at %v = %v, want %v", date, now, got, want)
		}
	}
	var c usageDayCache
	c.put("usage/census/2026-08-31.json", "2026-08-31", []byte("{}"), "e", nil, now)
	if n, _ := c.held(); n != 0 {
		t.Errorf("kept a day before last month")
	}
	c.put("usage/census/2026-09-01.json", "2026-09-01", []byte("{}"), "e", nil, now)
	c.put("usage/census/2026-09-02.json", "2026-09-02", nil, "", fmt.Errorf("refused"), now)
	if n, _ := c.held(); n != 1 {
		t.Errorf("held %d entries, want the one read (a refused read is not kept)", n)
	}
	c.prune(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	if n, b := c.held(); n != 0 || b != 0 {
		t.Errorf("after the month turned: %d entries, %d bytes, want none", n, b)
	}
	body := make([]byte, usageDayCacheMaxBody)
	days := int(usageDayCacheMaxBytes/usageDayCacheMaxBody) + 3
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	keys := map[string]string{}
	for i := range days {
		date := usage.DayOf(start.Add(time.Duration(i) * 24 * time.Hour / 2)) // two keys a day
		key := fmt.Sprintf("metrics/boxes/b%d/days/%s.json", i, date)
		keys[key] = date
		c.put(key, date, body, "e", nil, now)
	}
	if _, b := c.held(); b > usageDayCacheMaxBytes {
		t.Errorf("holds %d bytes, over the %d budget", b, usageDayCacheMaxBytes)
	}
	oldestKept := "9999"
	for k := range maps.Keys(c.entries) {
		oldestKept = min(oldestKept, c.entries[k].date)
	}
	for k, date := range keys {
		if _, ok := c.get(k, now); !ok && date > oldestKept {
			t.Errorf("dropped %s (%s) while keeping older %s", k, date, oldestKept)
		}
	}
}
