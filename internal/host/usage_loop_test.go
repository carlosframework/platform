package host

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

func TestUsageFlushWritesAndReflushesMerge(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	at := time.Date(2026, 8, 11, 9, 0, 0, 0, time.UTC)
	rows := map[string]usage.EdgeRow{
		"a.example.com": {Account: "bab", App: "hello", Requests: 3, BytesOut: 300},
	}
	if err := usageFlush(ctx, s, "box1", func() map[string]usage.EdgeRow { return rows }, at); err != nil {
		t.Fatal(err)
	}
	if err := usageFlush(ctx, s, "box1", func() map[string]usage.EdgeRow { return rows }, at.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	raw, _, err := s.Get(ctx, usage.EdgeDayKey("box1", "2026-08-11"))
	if err != nil {
		t.Fatal(err)
	}
	var day usage.EdgeDay
	if err := json.Unmarshal(raw, &day); err != nil {
		t.Fatal(err)
	}
	if got := day.Hours["09"]["a.example.com"].Requests; got != 6 {
		t.Fatalf("requests = %d, want 6", got)
	}
}

func TestUsageFlushEmptyDrainWritesNothing(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	err := usageFlush(context.Background(), s, "box1", func() map[string]usage.EdgeRow { return nil }, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if keys, _ := s.List(context.Background(), "usage/"); len(keys) != 0 {
		t.Fatalf("wrote %v", keys)
	}
}
