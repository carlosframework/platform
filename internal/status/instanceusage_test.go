package status

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The per-instance usage flusher's dropped bytes reach the box snapshot as
// instance_usage_dropped_bytes; nothing dropped omits the key, so the
// snapshot is byte-identical to one written before the field existed.
func TestCollectBoxCarriesInstanceUsageDroppedBytes(t *testing.T) {
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	box := CollectBox(nil, Probes{InstanceUsageDroppedBytes: 4096}, now)
	raw, err := json.Marshal(box)
	if err != nil {
		t.Fatal(err)
	}
	if box.InstanceUsageDroppedBytes != 4096 || !strings.Contains(string(raw), `"instance_usage_dropped_bytes":4096`) {
		t.Fatalf("snapshot = %s, want instance_usage_dropped_bytes 4096", raw)
	}
	raw, err = json.Marshal(CollectBox(nil, Probes{}, now))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "instance_usage_dropped_bytes") {
		t.Fatalf("nothing dropped still wrote the key: %s", raw)
	}
}
