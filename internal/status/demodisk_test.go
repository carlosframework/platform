package status_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/status"
)

// A demo box's disk numbers ride in the private metrics block as one new,
// additive key: a box without them publishes exactly what it did before,
// and the numbers round-trip.
func TestDemoDiskIsAdditive(t *testing.T) {
	without := status.CollectBox(nil, status.Probes{MachineID: "m", Release: "r"}, time.Now())
	raw, err := json.Marshal(without)
	if err != nil {
		t.Fatal(err)
	}
	var shape struct {
		Metrics map[string]any `json:"metrics"`
	}
	if err := json.Unmarshal(raw, &shape); err != nil {
		t.Fatal(err)
	}
	if _, ok := shape.Metrics["demo_disk"]; ok || shape.Metrics == nil {
		t.Fatalf("a box without demo disk numbers publishes demo_disk: %s", raw)
	}
	since := time.Date(2026, 11, 29, 1, 2, 3, 0, time.UTC)
	d := &status.DemoDisk{Data: &status.FilesystemRoom{FreeBytes: 1, Bytes: 2, FreeInodes: 3, Inodes: 4}, Run: &status.FilesystemRoom{FreeBytes: 5, Bytes: 6, FreeInodes: 7, Inodes: 8},
		Builds: &status.DemoBuilds{Outputs: 9, OutputBytes: 10, At: since, Backlog: 12, BacklogSince: since}}
	with := status.CollectBox(nil, status.Probes{MachineID: "m", DemoDisk: d}, time.Now())
	raw, err = json.Marshal(with)
	if err != nil {
		t.Fatal(err)
	}
	var back status.Box
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.Metrics == nil || back.Metrics.DemoDisk == nil || !reflect.DeepEqual(back.Metrics.DemoDisk, d) {
		t.Fatalf("round trip: %s", raw)
	}
}
