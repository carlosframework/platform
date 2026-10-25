package applog

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestSinkEdgeOwnBudget(t *testing.T) {
	now := time.Date(2026, 10, 24, 21, 0, 0, 0, time.UTC)
	s := NewSink("box1", func() time.Time { return now })
	s.EdgeBurst, s.EdgeRatePerMin = 4096, 0
	f := map[string]string{"kind": "notfound", "path": strings.Repeat("p", 900)}
	for i := 0; i < 100; i++ {
		s.Edge("a1", "shop", "shop.example.com", LevelInfo, "404 GET /x", f)
	}
	s.App("a1", "shop", "shop.example.com", "app line still lands")
	recs := s.Drain()[AppKey{"a1", "shop"}]
	var edge, app, notice int
	for _, r := range recs {
		switch {
		case r.Stream == StreamEdge && r.Fields["kind"] == "dropped":
			notice++
			if r.Fields["n"] == "" || r.Level != LevelWarn {
				t.Fatalf("bad notice %+v", r)
			}
		case r.Stream == StreamEdge:
			edge++
		case r.Stream == StreamApp:
			app++
		}
	}
	if edge == 0 || edge >= 100 || app != 1 || notice != 1 {
		t.Fatalf("edge=%d app=%d notice=%d", edge, app, notice)
	}
}

func TestSinkEdgeFieldsCountAgainstRing(t *testing.T) {
	s := NewSink("box1", time.Now)
	s.MaxBytesPerApp, s.EdgeBurst, s.EdgeRatePerMin = 2000, 1<<20, 1<<20
	big := map[string]string{"path": strings.Repeat("p", 900)}
	for i := 0; i < 10; i++ {
		s.Edge("a1", "shop", "h", LevelInfo, "m", big)
	}
	if n := len(s.Drain()[AppKey{"a1", "shop"}]); n > 3 {
		t.Fatalf("ring held %d records of ~1KB in 2000 bytes", n)
	}
}

// edgeKinds counts a drained app's records: app lines by message, edge
// records by kind, and the edge drop notice's n.
func edgeKinds(recs []Record) (app map[string]bool, kinds map[string]int, droppedN string) {
	app, kinds = map[string]bool{}, map[string]int{}
	var last uint64
	for _, r := range recs {
		if r.Seq <= last {
			panic("drain out of seq order")
		}
		last = r.Seq
		switch {
		case r.Stream == StreamApp:
			app[r.Msg] = true
		case r.Stream == StreamEdge && r.Fields["kind"] == "dropped":
			droppedN = r.Fields["n"]
		case r.Stream == StreamEdge:
			kinds[r.Fields["kind"]]++
		}
	}
	return
}

// TestSinkEdgeNeverEvictsAppLines is the final review's I2 witness: an app
// line written before an edge flood is still there after it. The flood fits
// the edge rate budget but not the ring, so the ring has to choose, and it
// sheds edge records, never the app's own lines.
func TestSinkEdgeNeverEvictsAppLines(t *testing.T) {
	now := time.Date(2026, 10, 24, 21, 0, 0, 0, time.UTC)
	s := NewSink("box1", func() time.Time { return now })
	s.MaxBytesPerApp, s.EdgeBurst, s.EdgeRatePerMin = 8000, 1<<20, 0
	s.App("a1", "shop", "h", "before the flood")
	f := map[string]string{"kind": "notfound", "path": strings.Repeat("p", 900)}
	for i := 0; i < 100; i++ {
		s.Edge("a1", "shop", "h", LevelInfo, "404 GET /x", f)
	}
	s.App("a1", "shop", "h", "after the flood")
	app, kinds, dropped := edgeKinds(s.Drain()[AppKey{"a1", "shop"}])
	if !app["before the flood"] || !app["after the flood"] {
		t.Fatalf("app lines lost: %v", app)
	}
	if kinds["notfound"] == 0 || kinds["notfound"] >= 100 {
		t.Fatalf("notfound kept %d", kinds["notfound"])
	}
	if dropped != fmt.Sprint(100-kinds["notfound"]) {
		t.Fatalf("drop notice n=%q, kept %d of 100", dropped, kinds["notfound"])
	}
}

// TestSinkEdgeRejectedWhenRingHoldsOnlyAppLines: with nothing of its own to
// evict, an edge record is refused and counted, and the app lines stay.
func TestSinkEdgeRejectedWhenRingHoldsOnlyAppLines(t *testing.T) {
	s := NewSink("box1", time.Now)
	s.MaxBytesPerApp = 1000
	for i := 0; i < 10; i++ {
		s.App("a1", "shop", "h", fmt.Sprintf("line %d %s", i, strings.Repeat("x", 20)))
	}
	s.Edge("a1", "shop", "h", LevelInfo, "404 GET /x", map[string]string{"kind": "notfound", "path": strings.Repeat("p", 400)})
	s.EdgeSummary("a1", "shop", "", LevelInfo, "minute", map[string]string{"kind": "minute", "pad": strings.Repeat("p", 400)})
	recs := s.Drain()[AppKey{"a1", "shop"}]
	app, kinds, _ := edgeKinds(recs)
	if len(app) != 10 || len(kinds) != 0 {
		t.Fatalf("app %d kinds %v", len(app), kinds)
	}
	// The notice could not be stored either (no edge record to make room),
	// so its count waits for a drain that has room.
	s.MaxBytesPerApp = 1 << 20
	_, _, dropped := edgeKinds(s.Drain()[AppKey{"a1", "shop"}])
	if dropped != "2" {
		t.Fatalf("drop notice n=%q, want 2", dropped)
	}
}

// TestSinkEdgeEvictionOrder: under ring pressure edge records go in the order
// not-found and watch, then block, then minute summaries. A request flood
// cannot evict a block or a summary, and a block flood cannot evict a
// summary.
func TestSinkEdgeEvictionOrder(t *testing.T) {
	now := time.Date(2026, 10, 24, 21, 0, 0, 0, time.UTC)
	s := NewSink("box1", func() time.Time { return now })
	s.MaxBytesPerApp, s.EdgeBurst, s.EdgeRatePerMin = 6000, 1<<20, 0
	pad := strings.Repeat("p", 900)
	s.EdgeSummary("a1", "shop", "", LevelInfo, "minute", map[string]string{"kind": "minute", "pad": pad})
	s.Edge("a1", "shop", "h", LevelWarn, "block", map[string]string{"kind": "block", "path": pad})
	for i := 0; i < 50; i++ {
		s.Edge("a1", "shop", "h", LevelInfo, "404", map[string]string{"kind": "notfound", "path": pad})
		s.Edge("a1", "shop", "h", LevelInfo, "watch", map[string]string{"kind": "watch", "path": pad})
	}
	_, kinds, _ := edgeKinds(s.Drain()[AppKey{"a1", "shop"}])
	if kinds["minute"] != 1 || kinds["block"] != 1 || kinds["notfound"]+kinds["watch"] == 0 {
		t.Fatalf("after a request flood: %v", kinds)
	}

	s.EdgeSummary("a1", "shop", "", LevelInfo, "minute", map[string]string{"kind": "minute", "pad": pad})
	s.Edge("a1", "shop", "h", LevelInfo, "404", map[string]string{"kind": "notfound", "path": pad})
	for i := 0; i < 50; i++ {
		s.Edge("a1", "shop", "h", LevelWarn, "block", map[string]string{"kind": "block", "path": pad})
	}
	_, kinds, _ = edgeKinds(s.Drain()[AppKey{"a1", "shop"}])
	if kinds["minute"] != 1 || kinds["notfound"] != 0 || kinds["block"] == 0 || kinds["block"] >= 50 {
		t.Fatalf("after a block flood: %v", kinds)
	}

	// Summaries evict older summaries only when nothing else is left.
	for i := 0; i < 20; i++ {
		s.EdgeSummary("a1", "shop", "", LevelInfo, fmt.Sprint("minute ", i), map[string]string{"kind": "minute", "pad": pad})
	}
	recs := s.Drain()[AppKey{"a1", "shop"}]
	_, kinds, _ = edgeKinds(recs)
	if kinds["minute"] == 0 || kinds["minute"] >= 20 || recs[len(recs)-1].Fields["kind"] != "dropped" {
		t.Fatalf("summary flood: %v", kinds)
	}
}

// TestSinkEdgeSummaryBypassesEdgeBudget: minute summaries are what say how
// much was sampled away, so an exhausted edge bucket refuses request records
// and still takes them.
func TestSinkEdgeSummaryBypassesEdgeBudget(t *testing.T) {
	now := time.Date(2026, 10, 24, 21, 0, 0, 0, time.UTC)
	s := NewSink("box1", func() time.Time { return now })
	s.EdgeBurst, s.EdgeRatePerMin = 0, 0
	s.Edge("a1", "shop", "h", LevelInfo, "404", map[string]string{"kind": "notfound"})
	s.EdgeSummary("a1", "shop", "", LevelInfo, "minute", map[string]string{"kind": "minute", "s404": "1"})
	_, kinds, dropped := edgeKinds(s.Drain()[AppKey{"a1", "shop"}])
	if kinds["minute"] != 1 || kinds["notfound"] != 0 || dropped != "1" {
		t.Fatalf("kinds %v dropped %q", kinds, dropped)
	}
}
