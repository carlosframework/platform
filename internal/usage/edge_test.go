package usage

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func TestEdgeDayKeyAndLabels(t *testing.T) {
	if got := EdgeDayKey("box1", "2026-08-11"); got != "usage/edge/box1/days/2026-08-11.json" {
		t.Fatalf("EdgeDayKey = %q", got)
	}
	at := time.Date(2026, 8, 11, 9, 4, 0, 0, time.UTC)
	if got := DayOf(at); got != "2026-08-11" {
		t.Fatalf("DayOf = %q", got)
	}
	if got := MonthOf(at); got != "2026-08" {
		t.Fatalf("MonthOf = %q", got)
	}
	if got := HourLabel(at); got != "09" {
		t.Fatalf("HourLabel = %q", got)
	}
}

func TestUpsertEdgeDayMergesAcrossFlushes(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	at := time.Date(2026, 8, 11, 9, 10, 0, 0, time.UTC)

	d1 := map[string]EdgeRow{
		"a.example.com": {Account: "bab", App: "hello", Requests: 10, BytesOut: 1000},
	}
	if err := UpsertEdgeDay(ctx, s, "box1", at, d1); err != nil {
		t.Fatal(err)
	}
	// Second flush, same hour: counts must ADD, not replace.
	if err := UpsertEdgeDay(ctx, s, "box1", at.Add(5*time.Minute), d1); err != nil {
		t.Fatal(err)
	}
	// Third flush, next hour and a second host.
	d2 := map[string]EdgeRow{
		"a.example.com": {Account: "bab", App: "hello", Requests: 1, BytesOut: 50},
		"b.example.com": {Account: "ops", App: "site", Requests: 2, BytesOut: 20},
	}
	if err := UpsertEdgeDay(ctx, s, "box1", at.Add(time.Hour), d2); err != nil {
		t.Fatal(err)
	}

	raw, _, err := s.Get(ctx, EdgeDayKey("box1", "2026-08-11"))
	if err != nil {
		t.Fatal(err)
	}
	var day EdgeDay
	if err := json.Unmarshal(raw, &day); err != nil {
		t.Fatal(err)
	}
	if day.V != 1 || day.Box != "box1" || day.Date != "2026-08-11" {
		t.Fatalf("header = %+v", day)
	}
	h9 := day.Hours["09"]["a.example.com"]
	if h9.Requests != 20 || h9.BytesOut != 2000 || h9.Account != "bab" || h9.App != "hello" {
		t.Fatalf("hour 09 row = %+v", h9)
	}
	if day.Hours["10"]["b.example.com"].Requests != 2 {
		t.Fatalf("hour 10 = %+v", day.Hours["10"])
	}
}

func TestUpsertEdgeDayEmptyDeltasIsNoop(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	if err := UpsertEdgeDay(context.Background(), s, "box1", time.Now().UTC(), nil); err != nil {
		t.Fatal(err)
	}
	if keys, _ := s.List(context.Background(), "usage/"); len(keys) != 0 {
		t.Fatalf("noop wrote %v", keys)
	}
}
