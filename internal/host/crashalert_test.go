package host

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/crashcopy"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/release"
)

// The agent reads the crash records where the wakes write them, and
// alertTick publishes the alert until the copy is gone.
func TestAlertTickReadsCrashRecords(t *testing.T) {
	ctx, data := context.Background(), t.TempDir()
	s := release.NewDirStore(t.TempDir())
	at := time.Date(2026, 12, 28, 3, 30, 0, 0, time.UTC)
	st := &metrics.AlertState{V: 1, Box: "box-a", Rules: map[string]metrics.RuleState{}}
	w := newCrashWatch(1000, func() string { return crashDir(data) })
	rule := metrics.RuleFor(metrics.CrashCopyRule, "shop.example.com")
	tick := func(want bool) {
		t.Helper()
		if err := alertTick(ctx, s, "box-a", metrics.DefaultRules(), st, metrics.Sample{At: at},
			alertReadings{crashCopies: w.read()}, filepath.Join(t.TempDir(), "alerts.json"), nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		if st.Rules[rule].Firing != want {
			t.Fatalf("rules %+v, want firing %v", st.Rules, want)
		}
	}
	tick(false)

	copyAt := filepath.Join(data, "shop.db.crash-5-0a")
	if err := os.WriteFile(copyAt, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := crashcopy.Save(crashDir(data), crashcopy.State{Host: "shop.example.com", Copies: []crashcopy.Copy{{Copy: copyAt}}}); err != nil {
		t.Fatal(err)
	}
	tick(true)
	pub, _, err := s.Get(ctx, metrics.AlertKey("box-a"))
	if err != nil {
		t.Fatal(err)
	}
	var got metrics.AlertState
	if err := json.Unmarshal(pub, &got); err != nil || !got.Rules[rule].Firing {
		t.Fatalf("published %+v, %v", got.Rules, err)
	}

	// A record that does not read raises its own alert and hides no other.
	bad := crashcopy.Path(crashDir(data), "blog.example.com")
	if err := os.WriteFile(bad, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	tick(true)
	if w.lastErr == "" || !st.Rules[metrics.RuleFor(metrics.CrashCopyRule, "blog.example.com")].Firing {
		t.Fatalf("the bad record was not reported: %q, %+v", w.lastErr, st.Rules)
	}
	if err := os.Remove(bad); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(copyAt); err != nil {
		t.Fatal(err)
	}
	tick(false)

	if newCrashWatch(0, func() string { return data }).read() != nil {
		t.Fatal("an agent run as root read the records")
	}
}
