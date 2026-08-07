package console

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/release"
)

// newMetricsFixture builds the minimal Server LoadMetrics's tests need: a
// console Store (NewServer's SigningKey dance requires one) and a bare
// release.DirStore, with none of consoleFixture's registry/keymail/HTTP
// scaffolding — mirrors server_test.go's minimal Config shape, trimmed to
// what a bucket-only read path touches.
func newMetricsFixture(t *testing.T) (*Server, release.Store) {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	rel := release.NewDirStore(filepath.Join(t.TempDir(), "bucket"))
	srv, err := NewServer(Config{Releases: rel}, st)
	if err != nil {
		t.Fatal(err)
	}
	return srv, rel
}

func p(f float64) *float64 { return &f }
func pi64(i int64) *int64  { return &i }

// writeAlertState publishes an AlertState the way the box agent would,
// create-only since the fixture never re-publishes the same box twice.
func writeAlertState(t *testing.T, rel release.Store, st metrics.AlertState) {
	t.Helper()
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rel.Put(context.Background(), metrics.AlertKey(st.Box), b, ""); err != nil {
		t.Fatal(err)
	}
}

// TestLoadMetricsSweepsAndCaches pins the whole read path in one pass:
// discovery, the 48h raw sweep landing on the newest sample's values,
// non-empty sparklines, CPU-desc unit ordering with nil-CPU last, firing-only
// alerts — and then that a second call inside the 60s TTL returns the SAME
// result without touching the store again (proven by deleting every object
// LoadMetrics would need and asserting the second call doesn't notice).
func TestLoadMetricsSweepsAndCaches(t *testing.T) {
	srv, rel := newMetricsFixture(t)
	ctx := context.Background()

	olderAt := time.Now().UTC().Add(-90 * time.Minute)
	latestAt := time.Now().UTC().Add(-5 * time.Minute)

	older := metrics.RawChunk{
		V:    1,
		Box:  "box-a",
		Hour: metrics.HourOf(olderAt),
		Samples: []metrics.Sample{
			{
				At:   olderAt,
				Host: metrics.HostSample{CPUFrac: p(0.2), MemFrac: p(0.3), DiskFrac: p(0.4)},
				Units: map[string]metrics.UnitSample{
					"carlos-app@a.service": {CPUFrac: p(0.05), MemBytes: pi64(1000)},
				},
			},
		},
	}
	latest := metrics.RawChunk{
		V:    1,
		Box:  "box-a",
		Hour: metrics.HourOf(latestAt),
		Samples: []metrics.Sample{
			{
				At:   latestAt,
				Host: metrics.HostSample{CPUFrac: p(0.5), MemFrac: p(0.6), DiskFrac: p(0.7)},
				Units: map[string]metrics.UnitSample{
					"carlos-app@a.service":      {CPUFrac: p(0.9), MemBytes: pi64(2000)},
					"carlos-app@b.service":      {CPUFrac: p(0.1), MemBytes: pi64(500)},
					"carlos-app@nilcpu.service": {MemBytes: pi64(100)},
				},
			},
		},
	}
	for _, c := range []metrics.RawChunk{older, latest} {
		if err := metrics.WriteRaw(ctx, rel, c); err != nil {
			t.Fatal(err)
		}
	}

	writeAlertState(t, rel, metrics.AlertState{
		V:   1,
		Box: "box-a",
		Rules: map[string]metrics.RuleState{
			"disk": {Firing: true, Value: 0.95, FiredAt: time.Date(2026, 8, 2, 10, 0, 0, 0, time.UTC)},
			"cpu":  {Firing: false, Value: 0.5},
		},
	})

	boxes, alerts, err := srv.LoadMetrics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(boxes) != 1 {
		t.Fatalf("boxes = %d, want 1: %+v", len(boxes), boxes)
	}
	bv := boxes[0]
	if bv.Box != "box-a" {
		t.Fatalf("box = %q, want box-a", bv.Box)
	}
	if bv.CPU == nil || *bv.CPU != 0.5 {
		t.Fatalf("CPU = %v, want 0.5 (the newest sample's value)", bv.CPU)
	}
	if !bv.At.Equal(latestAt) {
		t.Fatalf("At = %v, want %v (the newest sample's time)", bv.At, latestAt)
	}
	if bv.SparkCPU == "" {
		t.Fatal("SparkCPU is empty despite two samples")
	}
	if len(bv.Units) != 3 {
		t.Fatalf("units = %d, want 3: %+v", len(bv.Units), bv.Units)
	}
	if bv.Units[0].Unit != "carlos-app@a.service" || bv.Units[0].CPUFrac == nil || *bv.Units[0].CPUFrac != 0.9 {
		t.Fatalf("units[0] = %+v, want carlos-app@a.service at 0.9 (CPU desc)", bv.Units[0])
	}
	if bv.Units[1].Unit != "carlos-app@b.service" {
		t.Fatalf("units[1] = %+v, want carlos-app@b.service", bv.Units[1])
	}
	if bv.Units[2].Unit != "carlos-app@nilcpu.service" || bv.Units[2].CPUFrac != nil {
		t.Fatalf("units[2] = %+v, want the nil-CPU unit sorted last", bv.Units[2])
	}
	if len(alerts) != 1 {
		t.Fatalf("alerts = %d, want 1 (firing rules only, cpu excluded): %+v", len(alerts), alerts)
	}
	if alerts[0].Box != "box-a" || alerts[0].Rule != "disk" || alerts[0].Value != 0.95 {
		t.Fatalf("alert = %+v", alerts[0])
	}
	if !alerts[0].FiredAt.Equal(time.Date(2026, 8, 2, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("alert.FiredAt = %v, want the state's FiredAt as-is", alerts[0].FiredAt)
	}

	// Poison the store: delete everything a fresh sweep would need to read.
	if err := rel.Delete(ctx, metrics.RawKey("box-a", metrics.HourOf(latestAt))); err != nil {
		t.Fatal(err)
	}
	if err := rel.Delete(ctx, metrics.RawKey("box-a", metrics.HourOf(olderAt))); err != nil {
		t.Fatal(err)
	}
	if err := rel.Delete(ctx, metrics.AlertKey("box-a")); err != nil {
		t.Fatal(err)
	}

	boxes2, alerts2, err := srv.LoadMetrics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(boxes2) != 1 || boxes2[0].Box != "box-a" || boxes2[0].CPU == nil || *boxes2[0].CPU != 0.5 {
		t.Fatalf("second call within TTL re-read a poisoned store: %+v", boxes2)
	}
	if len(alerts2) != 1 {
		t.Fatalf("second call within TTL re-read alerts from a poisoned store: %+v", alerts2)
	}
}

// TestLoadMetricsEmptyBucket: no box has ever published anything — the
// normal state of a freshly deployed console — is a clean empty result, not
// an error.
func TestLoadMetricsEmptyBucket(t *testing.T) {
	srv, _ := newMetricsFixture(t)
	boxes, alerts, err := srv.LoadMetrics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(boxes) != 0 || len(alerts) != 0 {
		t.Fatalf("boxes=%+v alerts=%+v, want both empty", boxes, alerts)
	}
}

// ctxStore is a release.Store that honours its context: every read whose
// context is already done fails with that context's error. DirStore ignores
// its ctx entirely (see internal/release/store.go), so a cancelled-caller
// test built on a bare DirStore would pass vacuously no matter what
// LoadMetrics does with the context it is handed.
type ctxStore struct{ release.Store }

func (c ctxStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	return c.Store.Get(ctx, key)
}

func (c ctxStore) List(ctx context.Context, prefix string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.Store.List(ctx, prefix)
}

// newCtxMetricsFixture is newMetricsFixture with the server reading through a
// context-honouring store. The returned release.Store is the raw one, for
// seeding.
func newCtxMetricsFixture(t *testing.T) (*Server, release.Store) {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	rel := release.NewDirStore(filepath.Join(t.TempDir(), "bucket"))
	srv, err := NewServer(Config{Releases: ctxStore{rel}}, st)
	if err != nil {
		t.Fatal(err)
	}
	return srv, rel
}

// seedOneBox writes a single box's chunk with one sample, the minimum a sweep
// needs to produce a non-empty result.
func seedOneBox(t *testing.T, rel release.Store, box string) {
	t.Helper()
	at := time.Now().UTC().Add(-time.Minute)
	if err := metrics.WriteRaw(context.Background(), rel, metrics.RawChunk{
		V: 1, Box: box, Hour: metrics.HourOf(at),
		Samples: []metrics.Sample{{At: at, Host: metrics.HostSample{CPUFrac: p(0.5)}}},
	}); err != nil {
		t.Fatal(err)
	}
}

// TestLoadMetricsSweepSurvivesCancelledCaller pins the review fix: the shared
// sweep runs on its own context (WithoutCancel + its own timeout), never the
// request's. Otherwise the first caller to navigate away mid-sweep aborts the
// sweep every other caller is waiting on, and — since a failed sweep is never
// cached — the next request starts over, so a page reloaded impatiently can
// starve the cache indefinitely. A caller whose context is ALREADY cancelled
// is the extreme of that case and must still get real data.
func TestLoadMetricsSweepSurvivesCancelledCaller(t *testing.T) {
	srv, rel := newCtxMetricsFixture(t)
	seedOneBox(t, rel, "box-a")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	boxes, _, err := srv.LoadMetrics(ctx)
	if err != nil {
		t.Fatalf("LoadMetrics with a cancelled caller context: %v — the sweep must not inherit the request's cancellation", err)
	}
	if len(boxes) != 1 || boxes[0].Box != "box-a" || boxes[0].CPU == nil || *boxes[0].CPU != 0.5 {
		t.Fatalf("boxes = %+v, want box-a at 0.5", boxes)
	}
}

// TestLoadMetricsConcurrentColdCallers: several callers arriving on a cold
// cache at once — every tenant's app page plus the dashboard on a console
// that just restarted — all get the same correct data, whether they coalesce
// onto one sweep or duplicate it. Run under -race, this is also the guard on
// the cache fields being written while the lock is released across the IO.
func TestLoadMetricsConcurrentColdCallers(t *testing.T) {
	srv, rel := newMetricsFixture(t)
	seedOneBox(t, rel, "box-a")

	const callers = 4
	type result struct {
		boxes []BoxMetricsView
		err   error
	}
	results := make([]result, callers)
	var start sync.WaitGroup
	var done sync.WaitGroup
	start.Add(1)
	for i := 0; i < callers; i++ {
		done.Add(1)
		go func(i int) {
			defer done.Done()
			start.Wait()
			boxes, _, err := srv.LoadMetrics(context.Background())
			results[i] = result{boxes: boxes, err: err}
		}(i)
	}
	start.Done()
	done.Wait()

	for i, r := range results {
		if r.err != nil {
			t.Fatalf("caller %d: %v", i, r.err)
		}
		if len(r.boxes) != 1 || r.boxes[0].Box != "box-a" || r.boxes[0].CPU == nil || *r.boxes[0].CPU != 0.5 {
			t.Fatalf("caller %d got %+v, want box-a at 0.5", i, r.boxes)
		}
	}
}

// errOnKeyStore fails one specific Get with a non-NotExist error and passes
// everything else through — the "bucket is answering, but this object will
// not read" case, which must fail the whole sweep rather than being skipped
// like a missing hour.
type errOnKeyStore struct {
	release.Store
	key string
	err error
}

func (e errOnKeyStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == e.key {
		return nil, "", e.err
	}
	return e.Store.Get(ctx, key)
}

// newMetricsFixtureStore is newMetricsFixture with the server reading through
// a wrapped store. The returned release.Store is the raw one, for seeding.
func newMetricsFixtureStore(t *testing.T, wrap func(release.Store) release.Store) (*Server, release.Store) {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	rel := release.NewDirStore(filepath.Join(t.TempDir(), "bucket"))
	srv, err := NewServer(Config{Releases: wrap(rel)}, st)
	if err != nil {
		t.Fatal(err)
	}
	return srv, rel
}

// writeChunk publishes one hour's raw chunk for box, the way the box agent
// would.
func writeChunk(t *testing.T, rel release.Store, box, hour string, samples []metrics.Sample) {
	t.Helper()
	if err := metrics.WriteRaw(context.Background(), rel, metrics.RawChunk{
		V: 1, Box: box, Hour: hour, Samples: samples,
	}); err != nil {
		t.Fatal(err)
	}
}

// seedTiedHours writes three hours for box-a whose samples deliberately SHARE
// a timestamp across different hours, plus a second box. Ties are the whole
// point: sort.Slice is not stable, so which tied sample ends up last — and so
// which reading the box's row prints as current — is decided by the order the
// hours were concatenated in, not by the sort. Returns the shared timestamp.
func seedTiedHours(t *testing.T, rel release.Store) time.Time {
	t.Helper()
	now := time.Now().UTC()
	tie := now.Truncate(time.Second)
	unit := func(cpu float64, mem int64) map[string]metrics.UnitSample {
		return map[string]metrics.UnitSample{"carlos-app@a.service": {CPUFrac: p(cpu), MemBytes: pi64(mem)}}
	}
	writeChunk(t, rel, "box-a", metrics.HourOf(now.Add(-2*time.Hour)), []metrics.Sample{
		{At: tie.Add(-2 * time.Hour), Host: metrics.HostSample{CPUFrac: p(0.10)}, Units: unit(0.11, 110)},
		{At: tie, Host: metrics.HostSample{CPUFrac: p(0.20)}, Units: unit(0.22, 220)},
	})
	writeChunk(t, rel, "box-a", metrics.HourOf(now.Add(-time.Hour)), []metrics.Sample{
		{At: tie.Add(-time.Hour), Host: metrics.HostSample{CPUFrac: p(0.30)}, Units: unit(0.33, 330)},
		{At: tie, Host: metrics.HostSample{CPUFrac: p(0.40)}, Units: unit(0.44, 440)},
	})
	writeChunk(t, rel, "box-a", metrics.HourOf(now), []metrics.Sample{
		{At: tie, Host: metrics.HostSample{CPUFrac: p(0.50)}, Units: unit(0.55, 550)},
	})
	writeChunk(t, rel, "box-b", metrics.HourOf(now), []metrics.Sample{
		{At: tie, Host: metrics.HostSample{CPUFrac: p(0.60)}},
	})
	return tie
}

// TestSweepAllDeterministicOrder pins the sweep's output shape against the
// timing of whatever reads it in: boxes come back in sorted name order, and a
// box's samples in hour order (newest hour first, as the loop counts back),
// so tied timestamps resolve the same way on every render. The pinned values
// are the serial sweep's own answers — a sweep that assembled hours or boxes
// in completion order would land on a different reading and the row would
// flap between page loads.
func TestSweepAllDeterministicOrder(t *testing.T) {
	srv, rel := newMetricsFixture(t)
	tie := seedTiedHours(t, rel)

	views, _, err := srv.sweepAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 2 || views[0].Box != "box-a" || views[1].Box != "box-b" {
		t.Fatalf("boxes = %+v, want box-a then box-b (sorted)", views)
	}
	a := views[0]
	if !a.At.Equal(tie) {
		t.Fatalf("At = %v, want the tied timestamp %v", a.At, tie)
	}
	// Hour order decides the tie: the LAST tied sample appended is the oldest
	// hour's (0.20), not the current hour's (0.50).
	if a.CPU == nil || *a.CPU != 0.20 {
		t.Fatalf("CPU = %v, want 0.20 (the tie broken in hour order)", a.CPU)
	}
	if len(a.Units) != 1 || a.Units[0].CPUFrac == nil || *a.Units[0].CPUFrac != 0.22 {
		t.Fatalf("units = %+v, want the same sample's unit reading 0.22", a.Units)
	}
	// The sparkline coordinate string encodes the whole ordered series, so it
	// is the sharpest oracle for "the samples arrived in the same order".
	const wantSpark = "0.00,36.00 60.00,28.00 120.00,20.00 180.00,24.00 240.00,32.00"
	if a.SparkCPU != wantSpark {
		t.Fatalf("SparkCPU = %q, want %q (samples in hour order)", a.SparkCPU, wantSpark)
	}

	// Same seed, repeated sweeps: identical every time, not merely plausible
	// once.
	for i := 0; i < 20; i++ {
		got, _, err := srv.sweepAll(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[0].Box != "box-a" || got[1].Box != "box-b" {
			t.Fatalf("sweep %d box order = %+v", i, got)
		}
		if got[0].CPU == nil || *got[0].CPU != *a.CPU || got[0].SparkCPU != a.SparkCPU {
			t.Fatalf("sweep %d differs: CPU=%v spark=%q, want %v / %q", i, got[0].CPU, got[0].SparkCPU, *a.CPU, a.SparkCPU)
		}
		if got[0].Units[0].SparkCPU != a.Units[0].SparkCPU || got[0].Units[0].SparkMem != a.Units[0].SparkMem {
			t.Fatalf("sweep %d unit sparklines differ: %+v", i, got[0].Units[0])
		}
	}
}

// TestSweepAllFailsOnUnreadableChunk: one hour of one box answering with
// something other than os.ErrNotExist fails the WHOLE sweep — no partial view
// is returned and nothing is cached, so the next caller retries rather than
// inheriting a box's truncated history as fact.
func TestSweepAllFailsOnUnreadableChunk(t *testing.T) {
	boom := errors.New("bucket said no")
	badKey := metrics.RawKey("box-a", metrics.HourOf(time.Now().UTC().Add(-time.Hour)))
	srv, rel := newMetricsFixtureStore(t, func(s release.Store) release.Store {
		return errOnKeyStore{Store: s, key: badKey, err: boom}
	})
	seedTiedHours(t, rel)

	if _, _, err := srv.LoadMetrics(context.Background()); err == nil {
		t.Fatal("LoadMetrics succeeded despite an unreadable chunk")
	} else {
		if !errors.Is(err, boom) {
			t.Fatalf("error = %v, want it to wrap the store's error", err)
		}
		if !strings.Contains(err.Error(), "read "+badKey) {
			t.Fatalf("error = %v, want it to name the key it failed to read", err)
		}
	}
	// A failed sweep is never cached.
	srv.metricsCache.mu.Lock()
	cachedAt := srv.metricsCache.at
	srv.metricsCache.mu.Unlock()
	if !cachedAt.IsZero() {
		t.Fatalf("a failed sweep was cached (at = %v)", cachedAt)
	}
}

// TestOwnerAppMetricsEmptyHosts: an app with no routes asks for nothing and
// gets nothing — empty, no error, and (proven by the poisoned-free fixture
// having no boxes at all) never an error path the app page has to handle.
func TestOwnerAppMetricsEmptyHosts(t *testing.T) {
	srv, _ := newMetricsFixture(t)
	rows, err := srv.OwnerAppMetrics(context.Background(), nil)
	if err != nil {
		t.Fatalf("empty hosts errored: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("empty hosts = %+v, want no rows", rows)
	}
	rows, err = srv.OwnerAppMetrics(context.Background(), []string{})
	if err != nil || len(rows) != 0 {
		t.Fatalf("empty slice = %+v, %v; want no rows, no error", rows, err)
	}
}

// TestOwnerAppMetricsFiltersToOwnUnits is the boundary at the function level:
// one box carries this owner's unit, another tenant's unit, and host-level
// readings; only the owner's unit row comes back, and a host in the allowlist
// with no unit data in the sweep comes back as an unknown (nil) row, never
// zeros and never dropped.
func TestOwnerAppMetricsFiltersToOwnUnits(t *testing.T) {
	srv, rel := newMetricsFixture(t)
	ctx := context.Background()
	// Inside metricsFreshWindow: these are the box's CURRENT readings.
	at := time.Now().UTC().Add(-time.Minute)
	if err := metrics.WriteRaw(ctx, rel, metrics.RawChunk{
		V: 1, Box: "box-secret-a", Hour: metrics.HourOf(at),
		Samples: []metrics.Sample{{
			At:   at,
			Host: metrics.HostSample{CPUFrac: p(0.777), MemFrac: p(0.888), DiskFrac: p(0.999)},
			Units: map[string]metrics.UnitSample{
				"carlos-app@owned.example.com.service":        {CPUFrac: p(0.11), MemBytes: pi64(1024)},
				"carlos-app@other-tenant.example.com.service": {CPUFrac: p(0.55), MemBytes: pi64(4096)},
				"carlos-litestream.service":                   {CPUFrac: p(0.66), MemBytes: pi64(8192)},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}

	rows, err := srv.OwnerAppMetrics(ctx, []string{"owned.example.com", "asleep.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want exactly 2 (the two allowlisted hosts)", rows)
	}
	byHost := map[string]InstanceMetrics{}
	for _, r := range rows {
		byHost[r.Host] = r
	}
	owned, ok := byHost["owned.example.com"]
	if !ok {
		t.Fatalf("owned.example.com missing from %+v", rows)
	}
	if owned.CPUFrac == nil || *owned.CPUFrac != 0.11 {
		t.Fatalf("owned CPU = %v, want 0.11", owned.CPUFrac)
	}
	if owned.MemBytes == nil || *owned.MemBytes != 1024 {
		t.Fatalf("owned mem = %v, want 1024", owned.MemBytes)
	}
	if owned.SparkCPU == "" || owned.SparkMem == "" {
		t.Fatalf("owned sparklines empty: %+v", owned)
	}
	if !owned.Reporting() {
		t.Fatalf("owned should be reporting: %+v", owned)
	}
	asleep, ok := byHost["asleep.example.com"]
	if !ok {
		t.Fatalf("asleep.example.com dropped instead of rendering as unknown: %+v", rows)
	}
	if asleep.CPUFrac != nil || asleep.MemBytes != nil {
		t.Fatalf("a host with no unit data must be nil (unknown), not zero: %+v", asleep)
	}
	if asleep.Reporting() {
		t.Fatalf("asleep must not report: %+v", asleep)
	}
	// Nothing else can enter the view: no other tenant's unit, no non-app
	// unit, no host row.
	for _, r := range rows {
		if r.Host != "owned.example.com" && r.Host != "asleep.example.com" {
			t.Fatalf("row outside the allowlist: %+v", r)
		}
		if r.CPUFrac != nil && (*r.CPUFrac == 0.55 || *r.CPUFrac == 0.66 || *r.CPUFrac == 0.777) {
			t.Fatalf("row carries another unit's or the host's reading: %+v", r)
		}
	}
}

// TestSparkPointsInvertsYAndSkipsNil pins the coordinate math the brief
// calls out explicitly: a nil sample contributes no pair at all (not a
// zero), and a higher fraction plots at a SMALLER y (SVG's y axis points
// down, so "up" on screen means a smaller number).
func TestSparkPointsInvertsYAndSkipsNil(t *testing.T) {
	pts := sparkPoints([]*float64{p(0.1), nil, p(0.9)}, 240, 40)
	fields := strings.Fields(pts)
	if len(fields) != 2 {
		t.Fatalf("got %d coordinate pairs, want 2 (the nil sample skipped): %q", len(fields), pts)
	}
	xy := func(pair string) (x, y float64) {
		parts := strings.SplitN(pair, ",", 2)
		if len(parts) != 2 {
			t.Fatalf("malformed pair %q", pair)
		}
		xf, err := strconv.ParseFloat(parts[0], 64)
		if err != nil {
			t.Fatalf("bad x in %q: %v", pair, err)
		}
		yf, err := strconv.ParseFloat(parts[1], 64)
		if err != nil {
			t.Fatalf("bad y in %q: %v", pair, err)
		}
		return xf, yf
	}
	x0, y0 := xy(fields[0])
	x1, y1 := xy(fields[1])
	if x1 <= x0 {
		t.Fatalf("x did not advance across the skipped nil slot: x0=%v x1=%v", x0, x1)
	}
	if y1 >= y0 {
		t.Fatalf("0.9 (fields[1]) should plot ABOVE 0.1 (fields[0]) — smaller y: y0=%v y1=%v", y0, y1)
	}
}

// TestSparkPointsEmptyOrAllNil: no readable data renders no line, per the
// brief ("" when no data) — never a fabricated flat line at zero.
func TestSparkPointsEmptyOrAllNil(t *testing.T) {
	if got := sparkPoints(nil, 240, 40); got != "" {
		t.Fatalf("nil input = %q, want empty", got)
	}
	if got := sparkPoints([]*float64{}, 240, 40); got != "" {
		t.Fatalf("empty slice = %q, want empty", got)
	}
	if got := sparkPoints([]*float64{nil, nil, nil}, 240, 40); got != "" {
		t.Fatalf("all-nil input = %q, want empty", got)
	}
}

// TestSparkPointsDownsamples: 48h of minute samples is ~2880 readings into a
// 240px-wide viewBox — 12 points per pixel of invisible detail, held in the
// shared cache for every unit on every box. sparkPoints buckets down to at
// most the viewBox width, and a bucket's value is the MEAN of its non-nil
// readings, so a spike still lifts its bucket rather than vanishing.
func TestSparkPointsDownsamples(t *testing.T) {
	vals := make([]*float64, 2880)
	for i := range vals {
		vals[i] = p(0.1)
	}
	vals[1000] = p(1.0) // the spike
	pts := strings.Fields(sparkPoints(vals, 240, 40))
	if len(pts) == 0 || len(pts) > 240 {
		t.Fatalf("got %d coordinate pairs, want 1..240", len(pts))
	}
	ys := make([]float64, len(pts))
	for i, pair := range pts {
		parts := strings.SplitN(pair, ",", 2)
		if len(parts) != 2 {
			t.Fatalf("malformed pair %q", pair)
		}
		y, err := strconv.ParseFloat(parts[1], 64)
		if err != nil {
			t.Fatalf("bad y in %q: %v", pair, err)
		}
		ys[i] = y
	}
	// Exactly one bucket contains the spike, and it plots higher (smaller y)
	// than the flat 0.1 baseline every other bucket sits at.
	baseline := ys[0]
	raised := 0
	for _, y := range ys {
		if y < baseline-0.001 {
			raised++
		}
	}
	if raised != 1 {
		t.Fatalf("%d buckets rose above the baseline, want exactly 1 (the spike's): %v", raised, ys)
	}
}

// TestSparkPointsDownsampleKeepsNilUnknown: a bucket with no readable value
// at all contributes NO point — the gap stays a gap, never a zero, even
// after bucketing.
func TestSparkPointsDownsampleKeepsNilUnknown(t *testing.T) {
	vals := make([]*float64, 1000)
	for i := range vals {
		if i < 500 {
			vals[i] = p(0.5)
		}
	}
	pts := strings.Fields(sparkPoints(vals, 240, 40))
	if len(pts) == 0 || len(pts) > 120 {
		t.Fatalf("got %d pairs, want at most the ~120 buckets covering the readable half: %v", len(pts), pts)
	}
	for _, pair := range pts {
		if strings.HasSuffix(pair, ",40.00") {
			t.Fatalf("an all-nil bucket was plotted as zero: %q", pair)
		}
	}
}
