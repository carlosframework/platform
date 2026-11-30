package host

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

// usageEdgeGolden is the usage/edge/<box>/days/<date>.json a box wrote for
// compatScript before the per-instance family existed. To regenerate it
// (only if the old day file's shape changes on purpose):
//
//	UPDATE_USAGE_GOLDEN=1 go test ./internal/host -run TestEdgeDayBytesUnchangedByInstances
//
// The update writes the file from the run with the instance flusher nil.
const usageEdgeGolden = "testdata/usage-edge-golden.json"

// compatScript records a fixed mix of traffic through a real meter: two
// instance hosts of one app (one hopped), an alias delivery (instance ""),
// a service and a static route.
func compatScript(clk *instanceClock) *edge.UsageMeter {
	m := edge.NewUsageMeter()
	m.SetClock(clk.now)
	m.Record(instanceRoute("bab", "shop", "alpha.example.com"), "alpha.example.com", 3, 1500, false)
	m.Record(instanceRoute("bab", "shop", "alpha.example.com"), "alpha.example.com", 1, 700, true)
	m.Record(instanceRoute("bab", "shop", "beta.example.com"), "beta.example.com", 2, 90, false)
	m.Record(instanceRoute("bab", "shop", "alpha.example.com"), "", 1, 40, false)
	m.Record(registry.Route{Host: "svc.example.com", App: "api", Account: "cde", Kind: "service"}, "", 5, 5000, false)
	m.Record(registry.Route{Host: "www.example.com", App: "site", Account: "cde", Kind: "static"}, "", 7, 7000, false)
	return m
}

// compatDay runs compatScript through usageFlush into a fresh DirStore and
// returns the day file's bytes plus the store.
func compatDay(t *testing.T, withFlusher bool) ([]byte, release.Store) {
	t.Helper()
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	clk := &instanceClock{time.Date(2026, 11, 30, 10, 20, 0, 0, time.UTC)}
	m := compatScript(clk)
	var fl *instanceFlusher
	if withFlusher {
		fl = newInstanceFlusher("box1", clk.now, testRand(1))
	}
	if err := usageFlush(ctx, s, s, "box1", m.Drain, nil, fl, clk.t); err != nil {
		t.Fatal(err)
	}
	raw, _, err := s.Get(ctx, usage.EdgeDayKey("box1", "2026-11-30"))
	if err != nil {
		t.Fatalf("get edge day: %v", err)
	}
	return raw, s
}

// TestEdgeDayBytesUnchangedByInstances: with the instance flusher on, the
// old day file holds exactly the bytes it held with the flusher off (the
// golden file), and a box that served nothing writes no usage/edge/ key.
func TestEdgeDayBytesUnchangedByInstances(t *testing.T) {
	off, _ := compatDay(t, false)
	if os.Getenv("UPDATE_USAGE_GOLDEN") != "" {
		if err := os.WriteFile(usageEdgeGolden, off, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	golden, err := os.ReadFile(usageEdgeGolden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(off, golden) {
		t.Fatalf("flusher-off day differs from the golden file:\n got %s\nwant %s", off, golden)
	}
	on, s := compatDay(t, true)
	if !bytes.Equal(on, golden) {
		t.Fatalf("flusher-on day differs from the golden file:\n got %s\nwant %s", on, golden)
	}
	if keys := instanceKeys(t, s, usage.InstancesPrefix); len(keys) == 0 {
		t.Fatal("flusher on wrote no usage/instances/ object; the pin proves nothing")
	}

	// A box that served nothing writes no usage/edge/ key, flusher on.
	ctx := context.Background()
	idle := release.NewDirStore(t.TempDir())
	clk := &instanceClock{time.Date(2026, 11, 30, 10, 20, 0, 0, time.UTC)}
	m := edge.NewUsageMeter()
	m.SetClock(clk.now)
	fl := newInstanceFlusher("box1", clk.now, testRand(1))
	if err := usageFlush(ctx, idle, idle, "box1", m.Drain, nil, fl, clk.t); err != nil {
		t.Fatal(err)
	}
	if keys := instanceKeys(t, idle, "usage/"); len(keys) != 0 {
		t.Fatalf("idle box wrote %v", keys)
	}
}
