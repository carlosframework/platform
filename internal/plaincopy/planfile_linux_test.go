//go:build linux

// The plan file goes through boxself, which reads and writes only on Linux.

package plaincopy

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var planT0 = time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)

func writePlan(t *testing.T, data string, f PlanFile) {
	t.Helper()
	if err := WritePlanFile(data, f); err != nil {
		t.Fatal(err)
	}
}

func onPlan(days int, readAt time.Time) PlanFile {
	return PlanFile{State: PlanOn, StateAt: planT0, Accounts: map[string]PlanAccount{"bab": {HistoryDays: days, ReadAt: readAt}}}
}

func TestPlanFileBody(t *testing.T) {
	data := t.TempDir()
	writePlan(t, data, onPlan(7, planT0.Add(-time.Minute)))
	if got, want := PlanPath(data), filepath.Join(data, "monitor", "plan-copies.json"); got != want {
		t.Fatalf("PlanPath = %s, want %s", got, want)
	}
	body, err := os.ReadFile(PlanPath(data))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"v":1,"state":"on","state_at":"2026-12-12T03:00:00Z","accounts":{"bab":{"history_days":7,"read_at":"2026-12-12T02:59:00Z"}}}`
	if string(body) != want {
		t.Errorf("body\n%s\nwant\n%s", body, want)
	}
	for name, f := range map[string]PlanFile{
		"no state":      {StateAt: planT0},
		"another state": {State: "maybe", StateAt: planT0},
		"no time":       {State: PlanOff},
	} {
		if err := WritePlanFile(t.TempDir(), f); err == nil {
			t.Errorf("%s: written", name)
		}
	}
}

func TestPlanFileHistoryDays(t *testing.T) {
	for days, want := range map[int]Reason{0: Plan, 6: Plan, -1: Plan, 7: OK, 106751: OK, math.MaxInt: OK} {
		data := t.TempDir()
		writePlan(t, data, onPlan(days, planT0))
		if got := PlanAllows(true, data, "bab", planT0); got != want {
			t.Errorf("history_days %d: %q, want %q", days, got, want)
		}
		if got := PlanAllows(true, data, "bdk", planT0); got != Plan {
			t.Errorf("an account not in the file: %q, want %q", got, Plan)
		}
	}
	// With plans off every account qualifies, listed or not.
	data := t.TempDir()
	writePlan(t, data, PlanFile{State: PlanOff, StateAt: planT0})
	if got := PlanAllows(true, data, "bab", planT0); got != OK {
		t.Errorf("plans off: %q, want %q", got, OK)
	}
}

// Both times must be within the last hour.
func TestPlanFileFreshness(t *testing.T) {
	for _, tc := range []struct {
		name            string
		stateAt, readAt time.Time
		want            Reason
	}{
		{"an hour old", planT0.Add(-time.Hour), planT0.Add(-time.Hour), OK},
		{"a stale marker read", planT0.Add(-time.Hour - time.Second), planT0, Plan},
		{"a stale limits read", planT0, planT0.Add(-time.Hour - time.Second), Plan},
		{"no limits read time", planT0, time.Time{}, Plan},
	} {
		data := t.TempDir()
		f := onPlan(7, tc.readAt)
		f.StateAt = tc.stateAt
		writePlan(t, data, f)
		if got := PlanAllows(true, data, "bab", planT0); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	data := t.TempDir()
	writePlan(t, data, PlanFile{State: PlanOff, StateAt: planT0})
	if got := PlanAllows(true, data, "bab", planT0.Add(time.Hour+time.Second)); got != Plan {
		t.Errorf("a stale off: %q, want %q", got, Plan)
	}
}

func TestPlanFileFuture(t *testing.T) {
	ahead := planT0.Add(time.Second)
	for name, f := range map[string]PlanFile{
		"a future marker read": {State: PlanOn, StateAt: ahead, Accounts: map[string]PlanAccount{"bab": {HistoryDays: 7, ReadAt: planT0}}},
		"a future limits read": onPlan(7, ahead),
		"a future off":         {State: PlanOff, StateAt: ahead},
		"a far future off":     {State: PlanOff, StateAt: planT0.AddDate(400, 0, 0)},
	} {
		data := t.TempDir()
		writePlan(t, data, f)
		if got := PlanAllows(true, data, "bab", planT0); got != Plan {
			t.Errorf("%s: %q, want %q", name, got, Plan)
		}
	}
}

// No file, and a file that is not one, give no copy.
func TestPlanFileUnreadable(t *testing.T) {
	if got := PlanAllows(true, t.TempDir(), "bab", planT0); got != Plan {
		t.Errorf("no file: %q, want %q", got, Plan)
	}
	for name, body := range map[string]string{
		"not JSON":           `{"v":1,`,
		"another version":    `{"v":2,"state":"off","state_at":"2026-12-12T03:00:00Z","accounts":{}}`,
		"another state":      `{"v":1,"state":"none","state_at":"2026-12-12T03:00:00Z","accounts":{}}`,
		"off, no accounts":   `{"v":1,"state":"off","state_at":"2026-12-12T03:00:00Z"}`,
		"off, null accounts": `{"v":1,"state":"off","state_at":"2026-12-12T03:00:00Z","accounts":null}`,
		"on, no accounts":    `{"v":1,"state":"on","state_at":"2026-12-12T03:00:00Z"}`,
		"on, null accounts":  `{"v":1,"state":"on","state_at":"2026-12-12T03:00:00Z","accounts":null}`,
		"two values":         `{"v":1,"state":"off","state_at":"2026-12-12T03:00:00Z","accounts":{}} {}`,
	} {
		data := t.TempDir()
		if err := os.MkdirAll(filepath.Dir(PlanPath(data)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(PlanPath(data), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := PlanAllows(true, data, "bab", planT0); got != Plan {
			t.Errorf("%s: %q, want %q", name, got, Plan)
		}
	}
}

// A box whose plan limits are switched off has no producer for the file, so
// whatever it last said grants nothing (astra code R1 P1.3).
func TestPlanFileSwitchOff(t *testing.T) {
	for name, f := range map[string]PlanFile{
		"plans off":          {State: PlanOff, StateAt: planT0},
		"a plan with 7 days": onPlan(7, planT0),
	} {
		data := t.TempDir()
		writePlan(t, data, f)
		if got := PlanAllows(true, data, "bab", planT0); got != OK {
			t.Fatalf("%s: setup: %q, want %q", name, got, OK)
		}
		if got := PlanAllows(false, data, "bab", planT0); got != Plan {
			t.Errorf("%s, switched off: %q, want %q", name, got, Plan)
		}
	}
}

func TestPlanFileRemove(t *testing.T) {
	data := t.TempDir()
	if err := RemovePlanFile(data); err != nil {
		t.Fatalf("nothing to remove: %v", err)
	}
	writePlan(t, data, onPlan(7, planT0))
	if err := RemovePlanFile(data); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(PlanPath(data)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the file is still there: %v", err)
	}
}
