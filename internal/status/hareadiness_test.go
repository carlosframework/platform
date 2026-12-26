package status

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func readinessBox(instances, nameBytes int) Box {
	at := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	rows := map[string]HAReadinessRow{}
	for i := range instances {
		var losses []HAFileLoss
		for _, reason := range []string{"beside", "empty-folder", "link", "name", "path-length", "special", "too-large", "unreadable"} {
			losses = append(losses, HAFileLoss{Reason: reason, Count: 1 << 40, Examples: []string{strings.Repeat("n", nameBytes)}})
		}
		rows[fmt.Sprintf("shop-%05d.example.com", i)] = HAReadinessRow{CheckedAt: at, Files: 1 << 40, Bytes: 1 << 50, Losses: losses}
	}
	return CollectBox(nil, Probes{MachineID: "box", Release: "v1", HAReadiness: rows,
		Layout: &LayoutReport{Mode: "nested", Rows: map[string]RowLayout{"shop.example.com": {Layout: "nested"}}}}, at)
}

// TestHeartbeatShedsHAReadinessFirst: the readiness block is information. A
// heartbeat too large with it goes without its file names, then without it,
// before anything else is dropped.
func TestHeartbeatShedsHAReadinessFirst(t *testing.T) {
	for _, tc := range []struct {
		name            string
		instances, size int
		rows, examples  bool
	}{
		{"fits", 20, 50, true, true},
		{"without names", 300, 200, true, false},
		{"without the block", 3000, 10, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, b := release.NewDirStore(t.TempDir()), readinessBox(tc.instances, tc.size)
			b.Metrics.SavedCopies = map[string]SavedCopy{"shop.example.com": {CheckedAt: time.Now()}}
			if err := WriteBox(context.Background(), s, b); err != nil {
				t.Fatal(err)
			}
			body, _, err := s.Get(context.Background(), "status/boxes/"+b.Label+".json")
			if err != nil {
				t.Fatal(err)
			}
			if len(body) > AdditiveHeartbeatLimit {
				t.Errorf("the heartbeat is %d bytes", len(body))
			}
			var got Box
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
			if has := len(got.Metrics.HAReadiness) == tc.instances; has != tc.rows {
				t.Errorf("%d readiness rows, want them kept: %v", len(got.Metrics.HAReadiness), tc.rows)
			}
			if has := strings.Contains(string(body), "examples"); has != tc.examples {
				t.Errorf("names kept: %v, want %v", has, tc.examples)
			}
			if got.Metrics.Layout == nil || len(got.Metrics.SavedCopies) != 1 {
				t.Error("the heartbeat dropped something other than the readiness block")
			}
			if len(b.Metrics.HAReadiness) != tc.instances || len(b.Metrics.HAReadiness["shop-00000.example.com"].Losses[0].Examples) != 1 {
				t.Error("writing altered the caller's box")
			}
		})
	}
}
