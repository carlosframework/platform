package host

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/release"
)

// TestSamplerTickAndFlush is the brief's Step-1 test, verbatim: two ticks
// across a delta (first has no CPU reading, second derives a fraction from
// both /proc/stat and a unit's cgroup usage_usec counters), then a flush
// within the hour followed by a flush across an hour boundary, checking the
// raw chunk and the day rollup it produces.
func TestSamplerTickAndFlush(t *testing.T) {
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())
	at := time.Date(2026, 8, 2, 10, 59, 30, 0, time.UTC)
	c0, c1 := &metrics.CPUCounters{Busy: 100, Total: 1000}, &metrics.CPUCounters{Busy: 160, Total: 1100}
	mem, disk := 0.5, 0.3
	usec0, usec1 := int64(0), int64(3_000_000)
	sm := &sampler{}
	probes := func(c *metrics.CPUCounters, usec int64, now time.Time) sampleProbes {
		return sampleProbes{
			procStat: func() *metrics.CPUCounters { return c },
			loadavg:  func() (*float64, *float64, *float64) { return nil, nil, nil },
			memFrac:  func() *float64 { return &mem },
			diskFrac: func() *float64 { return &disk },
			units: func() map[string]unitRaw {
				return map[string]unitRaw{"carlos-app@a.example.com.service": {cpuUsec: &usec}}
			},
			now: func() time.Time { return now },
		}
	}
	sm.tick(probes(c0, usec0, at))
	sm.tick(probes(c1, usec1, at.Add(time.Minute)))
	if len(sm.buf) != 2 {
		t.Fatalf("buf=%d, want 2", len(sm.buf))
	}
	if sm.buf[0].Host.CPUFrac != nil {
		t.Fatal("first tick has no delta — CPU must be nil, not 0")
	}
	if f := sm.buf[1].Host.CPUFrac; f == nil || math.Abs(*f-0.6) > 1e-9 {
		t.Fatalf("second tick CPU=%v, want 0.6", f)
	}
	if f := sm.buf[1].Units["carlos-app@a.example.com.service"].CPUFrac; f == nil || math.Abs(*f-0.05) > 1e-9 {
		t.Fatalf("unit CPU=%v, want 0.05 (3s of CPU over 60s)", f)
	}

	// Flush within the hour: one raw chunk, no rollup yet.
	if err := metricsFlush(ctx, store, "box-a", sm, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Get(ctx, "metrics/boxes/box-a/raw/2026-08-02-10.json"); err != nil {
		t.Fatalf("raw chunk missing: %v", err)
	}
	// Tick past the hour boundary, flush again: previous hour rolled up.
	sm.tick(probes(c1, usec1, at.Add(2*time.Minute))) // 11:01:30
	if err := metricsFlush(ctx, store, "box-a", sm, at.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	body, _, err := store.Get(ctx, "metrics/boxes/box-a/days/2026-08-02.json")
	if err != nil {
		t.Fatalf("day rollup missing: %v", err)
	}
	var day metrics.DayRollup
	if err := json.Unmarshal(body, &day); err != nil {
		t.Fatal(err)
	}
	if _, ok := day.Hours["10"]; !ok {
		t.Fatalf("hour 10 not rolled up: %v", day.Hours)
	}
}

// TestMetricsFlushPrunesOldChunks pins the 48h prune: a raw chunk seeded
// well past the retention window must be gone after a flush that crosses an
// hour boundary (the only time pruning runs), while a fresh chunk survives.
func TestMetricsFlushPrunesOldChunks(t *testing.T) {
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())
	box := "box-a"

	oldHour := time.Date(2026, 7, 30, 9, 0, 0, 0, time.UTC) // 3 days before "now" below
	if err := metrics.WriteRaw(ctx, store, metrics.RawChunk{
		V: 1, Box: box, Hour: metrics.HourOf(oldHour), Samples: []metrics.Sample{{At: oldHour}},
	}); err != nil {
		t.Fatal(err)
	}
	freshHour := time.Date(2026, 8, 2, 9, 0, 0, 0, time.UTC)
	if err := metrics.WriteRaw(ctx, store, metrics.RawChunk{
		V: 1, Box: box, Hour: metrics.HourOf(freshHour), Samples: []metrics.Sample{{At: freshHour}},
	}); err != nil {
		t.Fatal(err)
	}

	// A sampler buffer holding one sample from the hour just before "now" —
	// this is what triggers the hour-rollover branch (rollup + prune).
	sm := &sampler{buf: []metrics.Sample{
		{At: time.Date(2026, 8, 2, 9, 30, 0, 0, time.UTC)},
	}}
	now := time.Date(2026, 8, 2, 10, 0, 5, 0, time.UTC)
	if err := metricsFlush(ctx, store, box, sm, now); err != nil {
		t.Fatal(err)
	}

	if _, _, err := store.Get(ctx, metrics.RawKey(box, metrics.HourOf(oldHour))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("old raw chunk should be pruned, got err=%v", err)
	}
	if _, _, err := store.Get(ctx, metrics.RawKey(box, metrics.HourOf(freshHour))); err != nil {
		t.Errorf("fresh raw chunk should survive pruning: %v", err)
	}
}

// TestAlertTickPersistsPublishesAndPosts pins the fire path: a disk reading
// over threshold persists local state, publishes the new AlertState to the
// store, and posts exactly one webhook event for the transition — a second,
// identical tick (still firing, no transition) must not post again.
func TestAlertTickPersistsPublishesAndPosts(t *testing.T) {
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())
	statePath := filepath.Join(t.TempDir(), "monitor", "alerts.json")
	box := "box-a"
	rules := metrics.DefaultRules()
	st := &metrics.AlertState{V: 1, Box: box, Rules: map[string]metrics.RuleState{}}

	disk := 0.95
	latest := metrics.Sample{
		At:   time.Date(2026, 8, 2, 12, 0, 0, 0, time.UTC),
		Host: metrics.HostSample{DiskFrac: &disk},
	}

	var posts [][]byte
	post := func(url string, body []byte) error {
		posts = append(posts, body)
		return nil
	}

	if err := alertTick(ctx, store, box, rules, st, latest, statePath, "http://example.test/webhook", post); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(statePath); err != nil {
		t.Fatalf("state file not written: %v", err)
	}
	body, _, err := store.Get(ctx, metrics.AlertKey(box))
	if err != nil {
		t.Fatalf("published alert state missing: %v", err)
	}
	var published metrics.AlertState
	if err := json.Unmarshal(body, &published); err != nil {
		t.Fatal(err)
	}
	if !published.Rules["disk"].Firing {
		t.Errorf("disk rule not firing in published state: %+v", published.Rules["disk"])
	}
	if len(posts) != 1 {
		t.Fatalf("posts = %d, want 1", len(posts))
	}
	if !strings.Contains(string(posts[0]), `"rule":"disk"`) {
		t.Errorf("post body = %s, want it to contain the disk rule", posts[0])
	}

	// Second, identical tick: already firing, no new transition -> no post.
	if err := alertTick(ctx, store, box, rules, st, latest, statePath, "http://example.test/webhook", post); err != nil {
		t.Fatal(err)
	}
	if len(posts) != 1 {
		t.Errorf("posts after second tick = %d, want still 1 (no new transition)", len(posts))
	}
}

// TestAlertTickWebhookFailureDoesNotBlock pins the fire-and-forget webhook
// contract: a post failure is logged, never returned — state must still be
// persisted locally and published to the store.
func TestAlertTickWebhookFailureDoesNotBlock(t *testing.T) {
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())
	statePath := filepath.Join(t.TempDir(), "monitor", "alerts.json")
	box := "box-a"
	rules := metrics.DefaultRules()
	st := &metrics.AlertState{V: 1, Box: box, Rules: map[string]metrics.RuleState{}}

	disk := 0.95
	latest := metrics.Sample{
		At:   time.Date(2026, 8, 2, 12, 0, 0, 0, time.UTC),
		Host: metrics.HostSample{DiskFrac: &disk},
	}
	post := func(url string, body []byte) error { return errors.New("webhook unreachable") }

	if err := alertTick(ctx, store, box, rules, st, latest, statePath, "http://example.test/webhook", post); err != nil {
		t.Fatalf("alertTick must not fail on a webhook error: %v", err)
	}
	if _, err := os.Stat(statePath); err != nil {
		t.Errorf("state file must still be written: %v", err)
	}
	if _, _, err := store.Get(ctx, metrics.AlertKey(box)); err != nil {
		t.Errorf("state must still be published: %v", err)
	}
}
