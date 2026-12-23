package host

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/release"
)

// setBackhaulShedSource stands in for the edge-ready callback for one test.
func setBackhaulShedSource(t *testing.T, fn func() edge.BackhaulSheds) {
	t.Helper()
	old := backhaulShedSource.Load()
	t.Cleanup(func() {
		if old != nil {
			backhaulShedSource.Store(old)
		} else {
			backhaulShedSource.Store((func() edge.BackhaulSheds)(nil))
		}
	})
	backhaulShedSource.Store(fn)
}

// The edge's backhaul refusal counters reach the metrics loop through the
// same in-process seam as the geoip code: a func the edge-ready callback
// publishes. Before the edge is ready there is no reading; while it has
// refused nothing the sample carries none, but the counts still read zero.
func TestSampleBackhaulShedsReadsTheEdge(t *testing.T) {
	setBackhaulShedSource(t, nil)
	if got := sampleBackhaulSheds(); got != nil {
		t.Fatalf("before the edge is ready: %+v, want nil", got)
	}
	if _, ok := backhaulShedCounts(); ok {
		t.Fatal("counts before the edge is ready")
	}
	counts := edge.BackhaulSheds{}
	setBackhaulShedSource(t, func() edge.BackhaulSheds { return counts })
	if got := sampleBackhaulSheds(); got != nil {
		t.Fatalf("a quiet edge: %+v, want nil so samples keep their old shape", got)
	}
	if c, ok := backhaulShedCounts(); !ok || !reflect.DeepEqual(c, metrics.BackhaulShedSample{}) {
		t.Fatalf("a quiet edge's counts: %+v %v, want zeros", c, ok)
	}
	counts.ByBox = map[string]metrics.BackhaulDestination{"box-b": {Requests: metrics.BackhaulPoolCounts{WouldRefuse: 3}}}
	if got := sampleBackhaulSheds(); !reflect.DeepEqual(got, &counts) {
		t.Fatalf("observe-only sample = %+v, want %+v", got, counts)
	}
	counts.ByBox = map[string]metrics.BackhaulDestination{"box-b": {Requests: metrics.BackhaulPoolCounts{CrawlerLane: 2, CrawlerLaneWouldRefuse: 3}}}
	if got := sampleBackhaulSheds(); !reflect.DeepEqual(got, &counts) {
		t.Fatalf("crawler-lane-only sample = %+v, want %+v", got, counts)
	}
	counts = edge.BackhaulSheds{Requests: 1, Streams: 2, FairShare: 3}
	got := sampleBackhaulSheds()
	if got == nil || !reflect.DeepEqual(*got, counts) {
		t.Fatalf("sampleBackhaulSheds = %+v, want the edge's counters", got)
	}
}

// A sample carries the counters when there are any and omits the key when
// there are none.
func TestSamplerCarriesBackhaulSheds(t *testing.T) {
	var counts *metrics.BackhaulShedSample
	at := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	probes := sampleProbes{
		procStat:      func() *metrics.CPUCounters { return nil },
		loadavg:       func() (*float64, *float64, *float64) { return nil, nil, nil },
		memFrac:       func() *float64 { return nil },
		diskFrac:      func() *float64 { return nil },
		units:         func() map[string]unitRaw { return nil },
		now:           func() time.Time { return at },
		backhaulSheds: func() *metrics.BackhaulShedSample { return counts },
	}
	sm := &sampler{}
	sm.tick(probes)
	counts = &metrics.BackhaulShedSample{Requests: 5, Streams: 20, ByBox: map[string]metrics.BackhaulDestination{
		"box-b": {Requests: metrics.BackhaulPoolCounts{Cap: 5}, Streams: metrics.BackhaulPoolCounts{Cap: 20, WouldRefuse: 8}},
		"box-c": {Requests: metrics.BackhaulPoolCounts{CrawlerLane: 6, CrawlerLaneWouldRefuse: 7}},
	}}
	sm.tick(probes)
	quiet, err := json.Marshal(sm.buf[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(quiet), "backhaul_sheds") {
		t.Fatalf("a quiet sample carries the key: %s", quiet)
	}
	b, err := json.Marshal(sm.buf[1])
	if err != nil {
		t.Fatal(err)
	}
	var back metrics.Sample
	if err := json.Unmarshal(b, &back); err != nil || back.BackhaulSheds == nil || !reflect.DeepEqual(back.BackhaulSheds, counts) {
		t.Fatalf("chunk round trip: %s (%v)", b, err)
	}
}

// The watch reads saturation refusals since the last tick, carries the
// largest reading across failed ticks, and clears the carry on a success.
func TestBackhaulShedWatch(t *testing.T) {
	var w backhaulShedWatch
	var got []any
	feed := func(cur *metrics.BackhaulShedSample, fail bool) {
		t.Helper()
		w.tick(cur, func(r *float64) error {
			if r == nil {
				got = append(got, nil)
			} else {
				got = append(got, *r)
			}
			if fail {
				return context.DeadlineExceeded
			}
			return nil
		})
	}
	feed(nil, false)
	feed(&metrics.BackhaulShedSample{Requests: 5, FairShare: 50}, false)
	feed(&metrics.BackhaulShedSample{Requests: 5, Streams: 20, FairShare: 90}, true)
	feed(&metrics.BackhaulShedSample{Requests: 5, Streams: 20, FairShare: 90}, false)
	feed(&metrics.BackhaulShedSample{Requests: 5, Streams: 20, FairShare: 99}, false)
	// A long outage with a trickle: 6 a minute never adds up to a fire.
	for i, c := range []uint64{26, 32, 38} {
		feed(&metrics.BackhaulShedSample{Requests: 5, Streams: c}, i < 2)
	}
	feed(&metrics.BackhaulShedSample{Requests: 5, Streams: 38}, false)
	want := []any{nil, 5.0, 20.0, 20.0, 0.0, 6.0, 6.0, 6.0, 0.0}
	if len(got) != len(want) {
		t.Fatalf("readings = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("readings = %v, want %v", got, want)
		}
	}
}

// shedRig drives the watch and alertTick one minute at a time, the way
// metricsLoop does, against a store that can be made to fail.
type shedRig struct {
	t       *testing.T
	ctx     context.Context
	store   release.Store
	path    string
	st      *metrics.AlertState
	sinks   *alertSinks
	posts   *int
	watch   backhaulShedWatch
	at      time.Time
	counter metrics.BackhaulShedSample
}

func newShedRig(t *testing.T) *shedRig {
	posts := 0
	return &shedRig{
		t: t, ctx: context.Background(),
		store: release.NewDirStore(t.TempDir()),
		path:  filepath.Join(t.TempDir(), "monitor", "alerts.json"),
		st:    &metrics.AlertState{V: 1, Box: "box-a", Rules: map[string]metrics.RuleState{}},
		sinks: webhookSinks("http://example.test/webhook", func(string, []byte) error { posts++; return nil }),
		posts: &posts,
		at:    time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC),
	}
}

// tick adds n saturation refusals to the edge's counter, runs a minute on
// store s, and returns the published backhaul_shed state.
func (r *shedRig) tick(s release.Store, n uint64) (metrics.RuleState, error) {
	r.t.Helper()
	r.at = r.at.Add(time.Minute)
	r.counter.Streams += n
	cur := r.counter
	err := r.watch.tick(&cur, func(reading *float64) error {
		return alertTick(r.ctx, s, "box-a", metrics.DefaultRules(), r.st, metrics.Sample{At: r.at}, alertReadings{backhaulSheds: reading}, r.path, r.sinks, nil, nil)
	})
	body, _, gerr := r.store.Get(r.ctx, metrics.AlertKey("box-a"))
	if gerr != nil {
		return metrics.RuleState{}, err
	}
	var pub metrics.AlertState
	if jerr := json.Unmarshal(body, &pub); jerr != nil {
		r.t.Fatal(jerr)
	}
	return pub.Rules[metrics.BackhaulShedRule], err
}

// backhaul_shed is published to the box's alert object like every box
// rule, fires, holds through two quiet minutes and clears on the third, and
// is not a box-sink rule: it reaches operators through the console's alert
// engine.
func TestAlertTickPublishesBackhaulShed(t *testing.T) {
	r := newShedRig(t)
	if rs, err := r.tick(r.store, 40); err != nil || !rs.Firing || rs.Value != 40 {
		t.Fatalf("40 refusals in a minute: published %+v (%v), want firing with 40", rs, err)
	}
	for i := 1; i <= 2; i++ {
		if rs, _ := r.tick(r.store, 0); !rs.Firing {
			t.Fatalf("quiet minute %d: published %+v, want still firing", i, rs)
		}
	}
	if rs, err := r.tick(r.store, 0); err != nil || rs.Firing {
		t.Fatalf("third quiet minute: published %+v (%v), want cleared", rs, err)
	}
	if *r.posts != 0 {
		t.Fatalf("the box's own sink got %d post(s), want none: backhaul_shed is not a box-sink rule", *r.posts)
	}
	if boxSinkRule(metrics.BackhaulShedRule) {
		t.Fatal("backhaul_shed is a box-sink rule")
	}
}

// A firing transition whose publish failed is not lost to the next quiet
// minute: the refusals stay in the count until a tick publishes.
func TestBackhaulShedFiresAfterAFailedPublish(t *testing.T) {
	r := newShedRig(t)
	fail := &failingPutStore{Store: release.NewDirStore(t.TempDir())}
	if _, err := r.tick(fail, 40); err == nil {
		t.Fatal("the publish against a failing store succeeded")
	}
	if r.st.Rules[metrics.BackhaulShedRule].Firing {
		t.Fatal("committed state fired without a publish")
	}
	rs, err := r.tick(r.store, 0) // a quiet minute, and the store is back
	if err != nil || !rs.Firing || rs.Value != 40 {
		t.Fatalf("the quiet minute after the failed publish: published %+v (%v), want the 40 refusals firing", rs, err)
	}
}
