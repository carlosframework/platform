package host

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/release"
)

// The agent reads the drill's local copy where the drill writes it
// (dbverify.LocalPath) and alertTick publishes the verify rules it raises.
// No copy yet is no reading: nothing fires and nothing is published.
func TestAlertTickReadsVerifyRecord(t *testing.T) {
	ctx := context.Background()
	data := t.TempDir()
	s := release.NewDirStore(t.TempDir())
	at := time.Date(2026, 11, 11, 3, 30, 0, 0, time.UTC)
	st := &metrics.AlertState{V: 1, Box: "box-a", Rules: map[string]metrics.RuleState{}}
	w := &verifyWatch{path: dbverify.LocalPath(data)}
	tick := func() {
		t.Helper()
		if err := alertTick(ctx, s, "box-a", metrics.DefaultRules(), st, metrics.Sample{At: at},
			alertReadings{verify: w.read(at)}, filepath.Join(t.TempDir(), "alerts.json"), nil, nil, nil); err != nil {
			t.Fatal(err)
		}
	}

	tick()
	if len(st.Rules) != 0 {
		t.Fatalf("no record raised %+v", st.Rules)
	}

	rec := &dbverify.Record{V: 2, Box: "box-a", CheckedAt: at, Hosts: map[string]dbverify.Verdict{
		"shop": {Result: dbverify.ResultFailed, Reason: "restore_error", LastDecidedAt: at, FirstSeen: at.Add(-time.Hour)},
		"blog": {Result: dbverify.ResultUnverified, Reason: "moving", UnverifiedRuns: 3, FirstSeen: at.Add(-8 * 24 * time.Hour)},
	}}
	body, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(w.path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	tick()
	for _, rule := range []string{"verify_failed@shop", "verify_unverified@blog", "verify_coverage"} {
		if !st.Rules[rule].Firing {
			t.Errorf("%s not firing: %+v", rule, st.Rules)
		}
	}
	pub, _, err := s.Get(ctx, metrics.AlertKey("box-a"))
	if err != nil {
		t.Fatal(err)
	}
	var got metrics.AlertState
	if err := json.Unmarshal(pub, &got); err != nil {
		t.Fatal(err)
	}
	if !got.Rules["verify_failed@shop"].Firing || !got.Rules["verify_coverage"].Firing {
		t.Fatalf("published %+v", got.Rules)
	}

	// A copy that no longer parses holds the rules.
	if err := os.WriteFile(w.path, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	tick()
	if !st.Rules["verify_failed@shop"].Firing || w.lastErr == "" {
		t.Fatalf("an unreadable copy changed the rules: %+v (err %q)", st.Rules, w.lastErr)
	}
}
