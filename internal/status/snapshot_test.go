package status

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// TestBoxMetricsCarryThePlatformSelfUpdateState proves Task 5's three new
// Probes fields (Platform, SystemChannel, System) reach Box.Metrics, reach
// the wire under their json names, count toward the "something is known"
// emptiness guard on their own, and — like every other Metrics field — never
// reach the public fleet feed.
func TestBoxMetricsCarryThePlatformSelfUpdateState(t *testing.T) {
	at := time.Date(2026, 9, 6, 9, 0, 0, 0, time.UTC)
	p := Probes{Release: "v1", Platform: "linux-arm64", SystemChannel: "canary",
		System: &SystemState{Channel: "canary", Version: "v2", PromotedAt: at, Outcome: "rolled-back", Reason: "gate", At: at}}
	b := CollectBox(nil, p, at)
	if b.Metrics == nil || b.Metrics.Platform != "linux-arm64" || b.Metrics.SystemChannel != "canary" || b.Metrics.System == nil || b.Metrics.System.Outcome != "rolled-back" {
		t.Fatalf("metrics = %+v", b.Metrics)
	}
	out, _ := json.Marshal(b)
	for _, want := range []string{`"platform":"linux-arm64"`, `"system_channel":"canary"`, `"outcome":"rolled-back"`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("json lacks %s: %s", want, out)
		}
	}
	// A box with only the new fields is not "empty".
	b2 := CollectBox(nil, Probes{Platform: "linux-arm64"}, at)
	if b2.Metrics == nil {
		t.Fatal("platform alone must produce a metrics block")
	}
	// The public fleet feed still never carries the metrics block.
	s := release.NewDirStore(t.TempDir())
	if err := WriteBox(context.Background(), s, b); err != nil {
		t.Fatal(err)
	}
	f, err := BuildFleet(context.Background(), s, nil, at, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	fb, _ := json.Marshal(f)
	if strings.Contains(string(fb), "system_channel") || strings.Contains(string(fb), "rolled-back") {
		t.Fatalf("fleet.json leaked the private metrics: %s", fb)
	}
}
