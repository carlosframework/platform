package applog

import (
	"context"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// seedWindow writes chunks for two boxes across three hours.
func seedWindow(t *testing.T, s release.Store) {
	t.Helper()
	ctx := context.Background()
	write := func(box, hour string, seq uint64, recs []Record) {
		t.Helper()
		body, err := EncodeChunk(recs)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Put(ctx, ChunkKey("bde", "ledgerpay", box, hour, seq, len(body)), body, ""); err != nil {
			t.Fatal(err)
		}
	}
	ts := func(h, m int) time.Time { return time.Date(2026, 8, 10, h, m, 0, 0, time.UTC) }
	write("box1", "2026-08-10-10", 100, []Record{
		{TS: ts(10, 5), Box: "box1", Seq: 100, Stream: StreamApp, Host: "h1", Msg: "old line"},
	})
	write("box1", "2026-08-10-11", 200, []Record{
		{TS: ts(11, 10), Box: "box1", Seq: 200, Stream: StreamApp, Host: "h1", Msg: "b1 app"},
		{TS: ts(11, 30), Box: "box1", Seq: 201, Stream: StreamPlatform, Level: LevelError, Host: "h1", Msg: "wake failed: x"},
	})
	write("box2", "2026-08-10-11", 500, []Record{
		{TS: ts(11, 20), Box: "box2", Seq: 500, Stream: StreamApp, Host: "h2", Msg: "b2 app"},
	})
}

func TestReadWindowMergesAndClipsHours(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	seedWindow(t, s)
	ctx := context.Background()

	// Window covering hour 11 only: the hour-10 chunk is never even listed.
	f := Filter{Since: time.Date(2026, 8, 10, 11, 0, 0, 0, time.UTC)}
	recs, trimmed, err := ReadWindow(ctx, s, "bde", "ledgerpay", f, 1000)
	if err != nil || trimmed {
		t.Fatalf("read: %v trimmed=%v", err, trimmed)
	}
	want := []string{"b1 app", "b2 app", "wake failed: x"} // (ts, box, seq) order
	if len(recs) != len(want) {
		t.Fatalf("got %d records: %+v", len(recs), recs)
	}
	for i, m := range want {
		if recs[i].Msg != m {
			t.Fatalf("order[%d] = %q, want %q", i, recs[i].Msg, m)
		}
	}

	// Stream filter composes.
	recs, _, err = ReadWindow(ctx, s, "bde", "ledgerpay", Filter{Stream: StreamPlatform}, 1000)
	if err != nil || len(recs) != 1 || recs[0].Level != LevelError {
		t.Fatalf("platform filter: %v %+v", err, recs)
	}

	// Unbounded window sees all three hours.
	recs, _, err = ReadWindow(ctx, s, "bde", "ledgerpay", Filter{}, 1000)
	if err != nil || len(recs) != 4 {
		t.Fatalf("unbounded: %v, %d records", err, len(recs))
	}

	// collectCap keeps the TAIL and says it trimmed.
	recs, trimmed, err = ReadWindow(ctx, s, "bde", "ledgerpay", Filter{}, 2)
	if err != nil || !trimmed || len(recs) != 2 {
		t.Fatalf("capped: %v trimmed=%v n=%d", err, trimmed, len(recs))
	}
	if recs[len(recs)-1].Msg != "wake failed: x" {
		t.Fatalf("cap dropped the tail: %+v", recs)
	}

	// An app with no logs at all is an empty answer, not an error.
	recs, _, err = ReadWindow(ctx, s, "bde", "ghost", Filter{}, 1000)
	if err != nil || len(recs) != 0 {
		t.Fatalf("empty app: %v %+v", err, recs)
	}
}

func TestHourIntersects(t *testing.T) {
	since := time.Date(2026, 8, 10, 11, 0, 0, 0, time.UTC)
	for hour, want := range map[string]bool{
		"2026-08-10-10": false, // ends exactly at since — nothing at/after since lives there
		"2026-08-10-11": true,
		"2026-08-10-12": true,
		"not-an-hour":   false,
	} {
		if got := hourIntersects(hour, since, time.Time{}); got != want {
			t.Errorf("hourIntersects(%q, since) = %v, want %v", hour, got, want)
		}
	}
	until := time.Date(2026, 8, 10, 11, 30, 0, 0, time.UTC)
	if hourIntersects("2026-08-10-12", time.Time{}, until) {
		t.Error("an hour starting after until intersects")
	}
	if !hourIntersects("2026-08-10-11", since, until) {
		t.Error("the window's own hour should intersect")
	}
}

func TestReadChunksWalksAnyFamily(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	type ev struct {
		TS   time.Time `json:"ts"`
		Name string    `json:"name"`
	}
	now := time.Date(2026, 9, 7, 10, 30, 0, 0, time.UTC)
	body, _ := EncodeJSONL([]ev{{TS: now, Name: "boom"}, {TS: now.Add(time.Minute), Name: "skip"}})
	key := FamilyChunkKey(FamilyErrors, "bab", "web", "box1", HourOf(now), 1, len(body))
	if _, err := s.Put(ctx, key, body, ""); err != nil {
		t.Fatal(err)
	}
	perBox, trimmed, err := ReadChunks[ev](ctx, s, FamilyPrefix(FamilyErrors, "bab", "web"),
		now.Add(-time.Hour), now.Add(time.Hour), func(e ev) bool { return e.Name != "skip" }, 100)
	if err != nil || trimmed {
		t.Fatalf("ReadChunks: %v trimmed=%v", err, trimmed)
	}
	if len(perBox) != 1 || len(perBox[0]) != 1 || perBox[0][0].Name != "boom" {
		t.Fatalf("perBox = %+v", perBox)
	}
	// An hour outside the window is never listed.
	perBox, _, err = ReadChunks[ev](ctx, s, FamilyPrefix(FamilyErrors, "bab", "web"),
		now.Add(2*time.Hour), time.Time{}, func(ev) bool { return true }, 100)
	if err != nil || len(perBox) != 1 || len(perBox[0]) != 0 {
		t.Fatalf("out-of-window read = %+v, %v", perBox, err)
	}
}
