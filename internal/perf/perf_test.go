// These are unit tests, not acceptance: they exercise the ring, the
// grouping and the log throttle directly. The console's behaviour under
// the real server is covered by the tests that build it with NewServer.
package perf

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"
)

func TestRingKeepsTheLast2048(t *testing.T) {
	var r Recorder
	for i := 0; i < 2050; i++ {
		r.add(Sample{Screen: "GET /x", Method: "GET", TTFB: float64(i)}, nil)
	}
	got := r.Snapshot()
	if len(got) != Capacity {
		t.Fatalf("len = %d, want %d", len(got), Capacity)
	}
	if got[0].TTFB != 2 || got[len(got)-1].TTFB != 2049 {
		t.Fatalf("first %v last %v, want 2 and 2049", got[0].TTFB, got[len(got)-1].TTFB)
	}
}

func TestGroupsPercentilesNearestRank(t *testing.T) {
	var ss []Sample
	for i := 1; i <= 100; i++ {
		ss = append(ss, Sample{Screen: "GET /x", Method: "GET", Latency: float64(i), Total: float64(i), Over: i == 100})
	}
	gs := Groups(ss)
	if len(gs) != 1 {
		t.Fatalf("groups = %d, want 1", len(gs))
	}
	g := gs[0]
	if g.Requests != 100 || g.P50 != 50 || g.P95 != 95 || g.Over != 1 {
		t.Fatalf("got %+v, want 100 requests, p50 50, p95 95, 1 over", g)
	}
}

func TestGroupsSlowestFirst(t *testing.T) {
	gs := Groups([]Sample{
		{Screen: "GET /a", Method: "GET", Latency: 10},
		{Screen: "GET /b", Method: "GET", Latency: 90},
	})
	if len(gs) != 2 || gs[0].Screen != "GET /b" || gs[1].Screen != "GET /a" {
		t.Fatalf("got %+v, want [B, A]", gs)
	}
}

func TestGroupsSplitByMethod(t *testing.T) {
	gs := Groups([]Sample{
		{Screen: "/x", Method: "GET", TTFB: 1},
		{Screen: "/x", Method: "POST", TTFB: 1},
	})
	if len(gs) != 2 {
		t.Fatalf("groups = %d, want 2", len(gs))
	}
	if gs[0].Method != "GET" || gs[1].Method != "POST" {
		t.Fatalf("ties should order by method: %+v", gs)
	}
}

func TestGroupsSumCalls(t *testing.T) {
	gs := Groups([]Sample{
		{Screen: "GET /x", Method: "GET", Calls: map[string]int{"s3": 3}},
		{Screen: "GET /x", Method: "GET", Calls: map[string]int{"s3": 2, "box": 1}},
	})
	if len(gs) != 1 || gs[0].Calls["s3"] != 5 || gs[0].Calls["box"] != 1 {
		t.Fatalf("got %+v, want s3 5 and box 1", gs)
	}
}

func TestPercentileEmpty(t *testing.T) {
	if got := percentile(nil, 95); got != -1 {
		t.Fatalf("percentile(nil) = %v, want -1", got)
	}
}

// countHandler counts the records it is handed.
type countHandler struct {
	mu sync.Mutex
	n  int
}

func (h *countHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *countHandler) Handle(context.Context, slog.Record) error {
	h.mu.Lock()
	h.n++
	h.mu.Unlock()
	return nil
}
func (h *countHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *countHandler) WithGroup(string) slog.Handler      { return h }
func (h *countHandler) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.n
}

// fakeClock is a time source the test moves by hand.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (f *fakeClock) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.t
}

func (f *fakeClock) set(t time.Time) {
	f.mu.Lock()
	f.t = t
	f.mu.Unlock()
}

// clocked returns a Recorder reading clk, and clk, starting at t0.
func clocked(t0 time.Time) (*Recorder, *fakeClock) {
	clk := &fakeClock{t: t0}
	return &Recorder{clock: clk.now}, clk
}

func TestOverBudgetLogIsThrottled(t *testing.T) {
	h := &countHandler{}
	log := slog.New(h)
	t0 := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	r, clk := clocked(t0)
	for _, d := range []time.Duration{0, 30 * time.Second, 61 * time.Second} {
		clk.set(t0.Add(d))
		r.add(Sample{At: t0.Add(d), Screen: "GET /x", Method: "GET", Over: true}, log)
	}
	if got := h.count(); got != 2 {
		t.Fatalf("records = %d, want 2 (once a minute per screen)", got)
	}

	// 200 distinct screens inside one minute, well after the first window.
	t1 := t0.Add(10 * time.Minute)
	before := h.count()
	for i := 0; i < 200; i++ {
		at := t1.Add(time.Duration(i) * 200 * time.Millisecond)
		clk.set(at)
		r.add(Sample{At: at, Screen: fmt.Sprintf("GET /s%d", i), Method: "GET", Over: true}, log)
	}
	if got := h.count() - before; got > 120 || got == 0 {
		t.Fatalf("records in one minute = %d, want 1..120", got)
	}
}

// The aggregate limit is a rolling minute, not a window that resets: a
// burst at the end of one minute and another at the start of the next
// must not both get through.
func TestOverBudgetLogBoundaryBurst(t *testing.T) {
	h := &countHandler{}
	log := slog.New(h)
	t0 := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	r, clk := clocked(t0)
	// An under-budget sample starts the clock.
	r.add(Sample{At: t0, Screen: "GET /ok", Method: "GET"}, log)
	burst := func(at time.Time, prefix string) int {
		clk.set(at)
		before := h.count()
		for i := 0; i < 120; i++ {
			r.add(Sample{At: at, Screen: fmt.Sprintf("GET /%s%d", prefix, i), Method: "GET", Over: true}, log)
		}
		return h.count() - before
	}
	if got := burst(t0.Add(59*time.Second), "a"); got != 120 {
		t.Fatalf("first burst logged %d, want 120", got)
	}
	if got := burst(t0.Add(60*time.Second), "b"); got != 0 {
		t.Fatalf("second burst, 1s later, logged %d, want 0 (no 60s span may carry more than 120)", got)
	}
	// The allowance comes back as the first burst ages out.
	if got := burst(t0.Add(119*time.Second), "c"); got != 120 {
		t.Fatalf("burst a minute after the first logged %d, want 120", got)
	}
}

// A route's own once-a-minute limit is measured from its last logged
// warning, so it rolls too.
func TestOverBudgetLogPerRouteRolls(t *testing.T) {
	h := &countHandler{}
	log := slog.New(h)
	t0 := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	r, clk := clocked(t0)
	for _, d := range []time.Duration{0, 59 * time.Second, 60 * time.Second, 119 * time.Second, 120 * time.Second} {
		clk.set(t0.Add(d))
		r.add(Sample{At: t0.Add(d), Screen: "GET /x", Method: "GET", Over: true}, log)
	}
	if got := h.count(); got != 3 {
		t.Fatalf("records = %d, want 3 (at 0s, 60s, 120s)", got)
	}
}

// The throttle counts warnings by when they are written, not by when
// their requests began. A request that stalls starts early and finishes
// late, and concurrent ones finish out of the order they started in:
// keyed on Sample.At, two slow requests that began 61 s apart but
// finished 1 s apart both logged, and a later-starting burst slipped
// past the minute's 120. The samples keep their At either way.
func TestOverBudgetLogThrottleUsesWarningTime(t *testing.T) {
	t0 := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)

	t.Run("per route, delayed", func(t *testing.T) {
		h := &countHandler{}
		log := slog.New(h)
		r, clk := clocked(t0)
		// Began at 0 s and 61 s; finished at 62 s and 63 s.
		clk.set(t0.Add(62 * time.Second))
		r.add(Sample{At: t0, Screen: "GET /x", Method: "GET", Over: true}, log)
		clk.set(t0.Add(63 * time.Second))
		r.add(Sample{At: t0.Add(61 * time.Second), Screen: "GET /x", Method: "GET", Over: true}, log)
		if got := h.count(); got != 1 {
			t.Fatalf("records = %d, want 1 (two warnings 1 s apart)", got)
		}
		// A minute after the logged one, the route may log again,
		// whenever its request began.
		clk.set(t0.Add(122 * time.Second))
		r.add(Sample{At: t0.Add(5 * time.Second), Screen: "GET /x", Method: "GET", Over: true}, log)
		if got := h.count(); got != 2 {
			t.Fatalf("records = %d, want 2", got)
		}
		if ss := r.Snapshot(); ss[0].At != t0 || ss[1].At != t0.Add(61*time.Second) || ss[2].At != t0.Add(5*time.Second) {
			t.Fatalf("samples' At changed: %v %v %v", ss[0].At, ss[1].At, ss[2].At)
		}
	})

	t.Run("per route, out of order", func(t *testing.T) {
		h := &countHandler{}
		log := slog.New(h)
		r, clk := clocked(t0)
		// The later-starting request finishes first.
		clk.set(t0.Add(62 * time.Second))
		r.add(Sample{At: t0.Add(61 * time.Second), Screen: "GET /x", Method: "GET", Over: true}, log)
		clk.set(t0.Add(63 * time.Second))
		r.add(Sample{At: t0, Screen: "GET /x", Method: "GET", Over: true}, log)
		if got := h.count(); got != 1 {
			t.Fatalf("records = %d, want 1", got)
		}
	})

	t.Run("aggregate, out of order", func(t *testing.T) {
		h := &countHandler{}
		log := slog.New(h)
		r, clk := clocked(t0)
		burst := func(warnAt time.Time, began func(i int) time.Time, prefix string) int {
			clk.set(warnAt)
			before := h.count()
			for i := 0; i < 120; i++ {
				r.add(Sample{At: began(i), Screen: fmt.Sprintf("GET /%s%d", prefix, i), Method: "GET", Over: true}, log)
			}
			return h.count() - before
		}
		// 120 routes finish together at 200 s, having begun in reverse
		// order, from 120 s back to 1 s.
		if got := burst(t0.Add(200*time.Second), func(i int) time.Time { return t0.Add(time.Duration(120-i) * time.Second) }, "a"); got != 120 {
			t.Fatalf("first burst logged %d, want 120", got)
		}
		// 120 more finish a second later; they began after the first
		// burst's oldest start by more than a minute.
		if got := burst(t0.Add(201*time.Second), func(i int) time.Time { return t0.Add(300 * time.Second) }, "b"); got != 0 {
			t.Fatalf("second burst, 1 s of warning time later, logged %d, want 0", got)
		}
		// A minute of warning time after the first burst, the
		// allowance is back.
		if got := burst(t0.Add(260*time.Second), func(i int) time.Time { return t0 }, "c"); got != 120 {
			t.Fatalf("burst a minute later logged %d, want 120", got)
		}
	})
}

func TestUnderBudgetNeverLogs(t *testing.T) {
	h := &countHandler{}
	t0 := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	r, clk := clocked(t0)
	for i := 0; i < 10; i++ {
		clk.set(t0.Add(time.Duration(i) * time.Hour))
		r.add(Sample{At: t0.Add(time.Duration(i) * time.Hour), Screen: "GET /x", Method: "GET", Over: false}, slog.New(h))
	}
	if got := h.count(); got != 0 {
		t.Fatalf("records = %d, want 0", got)
	}
}

func TestSnapshotIsADeepCopy(t *testing.T) {
	var r Recorder
	in := Sample{Screen: "GET /x", Method: "GET", Spans: map[string]float64{"db": 1}, Calls: map[string]int{"s3": 2}}
	r.add(in, nil)

	// The caller's own maps are not shared with the ring either.
	in.Spans["db"] = 100
	in.Calls["s3"] = 100

	snap := r.Snapshot()
	if snap[0].Spans["db"] != 1 || snap[0].Calls["s3"] != 2 {
		t.Fatalf("add shared the caller's maps: %+v", snap[0])
	}
	snap[0].Spans["db"] = 500
	snap[0].Spans["new"] = 1
	snap[0].Calls["s3"] = 500
	snap[0].Calls["new"] = 1

	again := r.Snapshot()
	if len(again[0].Spans) != 1 || again[0].Spans["db"] != 1 || len(again[0].Calls) != 1 || again[0].Calls["s3"] != 2 {
		t.Fatalf("mutating a snapshot changed the next one: %+v", again[0])
	}
	g := r.Groups()
	if len(g) != 1 || g[0].Calls["s3"] != 2 || len(g[0].Calls) != 1 {
		t.Fatalf("mutating a snapshot changed Groups: %+v", g)
	}
}

func TestBackgroundCountsAccumulate(t *testing.T) {
	var r Recorder
	if got := r.Background(); len(got) != 0 {
		t.Fatalf("zero value Background = %v, want empty", got)
	}
	for i := 0; i < 3; i++ {
		r.countBackground("s3")
	}
	got := r.Background()
	if got["s3"] != 3 {
		t.Fatalf("Background()[s3] = %d, want 3", got["s3"])
	}
	got["s3"] = 99
	got["x"] = 1
	again := r.Background()
	if again["s3"] != 3 || len(again) != 1 {
		t.Fatalf("mutating the copy changed the recorder: %v", again)
	}
}

// A group counts its warm, cold and write requests apart, each with its
// own over-budget count, and its percentiles are of the judged time.
func TestGroupsCountEachClass(t *testing.T) {
	gs := Groups([]Sample{
		{Screen: "GET /a", Method: "GET", Class: ClassWarm, Latency: 10},
		{Screen: "GET /a", Method: "GET", Class: ClassWarm, Latency: 160, Over: true},
		{Screen: "GET /a", Method: "GET", Class: ClassCold, Latency: 400},
		{Screen: "GET /a", Method: "GET", Class: ClassCold, Latency: 600, Over: true},
		{Screen: "GET /a", Method: "GET", Class: ClassCold, Latency: 700, Over: true},
		{Screen: "POST /b", Method: "POST", Class: ClassWrite, TTFB: 9000, Latency: 300},
		{Screen: "POST /b", Method: "POST", Class: ClassWrite, TTFB: 9000, Latency: 501, Over: true},
	})
	if len(gs) != 2 {
		t.Fatalf("groups = %+v, want 2", gs)
	}
	a, b := gs[0], gs[1]
	if a.Screen != "GET /a" || a.Warm != 2 || a.WarmOver != 1 || a.Cold != 3 || a.ColdOver != 2 || a.Writes != 0 || a.Over != 3 {
		t.Errorf("GET group = %+v, want 2 warm (1 over), 3 cold (2 over)", a)
	}
	if b.Screen != "POST /b" || b.Writes != 2 || b.WriteOver != 1 || b.Warm+b.Cold != 0 || b.P95 != 501 {
		t.Errorf("POST group = %+v, want 2 writes (1 over), p95 501 (the judged time, not the first byte)", b)
	}
}

func TestLastIsTheNewestSample(t *testing.T) {
	var r Recorder
	if _, ok := r.Last(); ok {
		t.Fatal("Last on an empty ring reported a sample")
	}
	for i := 0; i < Capacity+5; i++ {
		r.add(Sample{Screen: "GET /x", Method: "GET", TTFB: float64(i)}, nil)
		if s, ok := r.Last(); !ok || s.TTFB != float64(i) {
			t.Fatalf("after sample %d, Last = %+v, %v", i, s, ok)
		}
	}
}
