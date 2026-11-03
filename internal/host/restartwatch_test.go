package host

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
)

const lsUnit = "carlos-litestream.service"

func restartsAt(t0 time.Time, m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }

func oneUnit(n int64) map[string]unitRestartState {
	return map[string]unitRestartState{lsUnit: {restarts: n}}
}

// The #284 shape: one unit restarting every few seconds among quiet ones.
// Each unit gets its own count, and a count of zero is only "settled" after a
// whole window with no restart.
func TestRestartWatchCountsEachUnitInsideTheWindow(t *testing.T) {
	var w restartWatch
	t0 := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	units := func(ls, relay int64) map[string]unitRestartState {
		return map[string]unitRestartState{lsUnit: {restarts: ls}, "carlos-relay.service": {restarts: relay}, "carlos-edge.service": {}}
	}

	// First sight of a counter is a baseline, not a restart: a unit that has
	// restarted 900 times before the agent looked has not restarted "now".
	got := w.tick(t0, units(900, 2))
	if got[lsUnit].Count != 0 || got[lsUnit].Settled {
		t.Fatalf("first tick: %+v, want no restarts and not settled", got[lsUnit])
	}
	got = w.tick(restartsAt(t0, 1), units(909, 2))
	if got[lsUnit].Count != 9 || got["carlos-relay.service"].Count != 0 {
		t.Fatalf("after one minute: %+v", got)
	}
	got = w.tick(restartsAt(t0, 2), units(912, 3))
	if got[lsUnit].Count != 12 || got["carlos-relay.service"].Count != 1 {
		t.Fatalf("after two minutes: %+v", got)
	}

	// The loop stops. Restarts age out of the window by the tick that saw
	// them, and the unit settles only when the whole window has been quiet.
	for m := 3; m <= 10; m++ {
		got = w.tick(restartsAt(t0, m), units(912, 3))
		if got[lsUnit].Count == 0 || got[lsUnit].Settled {
			t.Fatalf("minute %d: %+v, but minute 1's restarts are still inside the window", m, got[lsUnit])
		}
	}
	if got = w.tick(restartsAt(t0, 11), units(912, 3)); got[lsUnit].Count != 3 || got[lsUnit].Settled {
		t.Fatalf("minute 11: %+v, want only minute 2's three restarts left", got[lsUnit])
	}
	if got = w.tick(restartsAt(t0, 12), units(912, 3)); got[lsUnit].Count != 0 || !got[lsUnit].Settled {
		t.Fatalf("minute 12: %+v, want settled at zero", got[lsUnit])
	}
}

// systemd zeroes NRestarts when a unit is started by hand. Restarts already
// seen stay counted and the ones after the reset are added: an operator's
// restart in the middle of a loop must not hide the loop (100, 103, then 2 is
// five restarts, not two and not minus 101).
func TestRestartWatchCountsThroughACounterReset(t *testing.T) {
	var w restartWatch
	t0 := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	w.tick(t0, oneUnit(100))
	if got := w.tick(restartsAt(t0, 1), oneUnit(103)); got[lsUnit].Count != 3 {
		t.Fatalf("before the reset: %+v, want 3", got[lsUnit])
	}
	got := w.tick(restartsAt(t0, 2), oneUnit(2))
	if got[lsUnit].Count != 5 || got[lsUnit].Settled {
		t.Fatalf("after the reset: %+v, want 5 and not settled", got[lsUnit])
	}
	// A reset to zero with nothing after it adds nothing, and still is not
	// proof of quiet.
	got = w.tick(restartsAt(t0, 3), oneUnit(0))
	if got[lsUnit].Count != 5 || got[lsUnit].Settled {
		t.Fatalf("a second manual start: %+v, want 5 and not settled", got[lsUnit])
	}
}

// When systemd cannot be asked there is no reading, and a short gap keeps
// what the watch knew. A gap longer than the window does not: the counter
// moved, but nothing says it moved recently.
func TestRestartWatchAcrossGapsInSampling(t *testing.T) {
	var w restartWatch
	t0 := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	w.tick(t0, oneUnit(1))
	if got := w.tick(restartsAt(t0, 1), nil); got != nil {
		t.Fatalf("reading %+v with no answer from systemd", got)
	}
	if got := w.tick(restartsAt(t0, 2), oneUnit(7)); got[lsUnit].Count != 6 {
		t.Fatalf("after a two-minute gap: %+v, want 6 against the baseline from before it", got[lsUnit])
	}

	// Four more restarts, then no answer for eighteen minutes.
	got := w.tick(restartsAt(t0, 20), oneUnit(11))
	if got[lsUnit].Count != 0 || got[lsUnit].Settled {
		t.Fatalf("after an eighteen-minute gap: %+v, want no dated restarts and not settled", got[lsUnit])
	}
	if got = w.tick(restartsAt(t0, 21), oneUnit(12)); got[lsUnit].Count != 1 {
		t.Fatalf("the watch did not start again from the present: %+v", got[lsUnit])
	}
}

// A unit that goes away is forgotten, and one that comes back is met afresh.
func TestRestartWatchForgetsAnUnloadedUnit(t *testing.T) {
	var w restartWatch
	t0 := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	w.tick(t0, oneUnit(5))
	if got := w.tick(restartsAt(t0, 1), map[string]unitRestartState{}); len(got) != 0 {
		t.Fatalf("an unloaded unit still has a reading: %+v", got)
	}
	if got := w.tick(restartsAt(t0, 2), oneUnit(50)); got[lsUnit].Count != 0 {
		t.Fatalf("a reloaded unit was counted against its old baseline: %+v", got[lsUnit])
	}
}

// The watch survives the agent: the agent's own unit is one of those it
// watches, so its restarts are only countable from what the last run saved.
func TestRestartWatchSavedAcrossAnAgentRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "monitor", "restarts.json")
	t0 := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	edge := func(n int64) map[string]unitRestartState {
		return map[string]unitRestartState{"carlos-edge.service": {restarts: n}}
	}

	// An agent that lives about ninety seconds: each run loads, samples at
	// start, and saves.
	var last map[string]metrics.UnitRestarts
	for run := 0; run < 5; run++ {
		w := loadRestartWatch(path)
		last = w.tick(t0.Add(time.Duration(run)*90*time.Second), edge(int64(run)))
		if err := saveRestartWatch(path, w); err != nil {
			t.Fatal(err)
		}
	}
	if got := last["carlos-edge.service"].Count; got != 4 {
		t.Fatalf("after five runs: %v restarts counted, want 4", got)
	}

	// A saved watch older than the window is not history any more.
	w := loadRestartWatch(path)
	if got := w.tick(t0.Add(2*time.Hour), edge(40)); got["carlos-edge.service"].Count != 0 {
		t.Fatalf("a two-hour-old watch dated its restarts to now: %+v", got)
	}

	// An unreadable file is an empty watch.
	if w := loadRestartWatch(filepath.Join(t.TempDir(), "absent.json")); w.Units != nil || !w.At.IsZero() {
		t.Fatalf("absent file loaded as %+v", w)
	}
}

// The saved watch is a file in the data directory, so it is read as input. A
// history that decodes but is not what tick writes must not become a
// baseline: a unit with no recorded counter would turn a healthy unit's
// lifetime 900 into 900 restarts at startup.
func TestRestartWatchDiscardsASavedWatchItDidNotWrite(t *testing.T) {
	t0 := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	at := t0.Format(time.RFC3339)
	for name, body := range map[string]string{
		"not json":             `{`,
		"no version":           `{"at":"` + at + `","units":{"carlos-litestream.service":{"last":5,"quiet_since":"` + at + `"}}}`,
		"another version":      `{"v":2,"at":"` + at + `","units":{}}`,
		"no time":              `{"v":1,"units":{"carlos-litestream.service":{"last":5,"quiet_since":"` + at + `"}}}`,
		"empty unit history":   `{"v":1,"at":"` + at + `","units":{"carlos-litestream.service":{}}}`,
		"no counter":           `{"v":1,"at":"` + at + `","units":{"carlos-litestream.service":{"quiet_since":"` + at + `"}}}`,
		"null counter":         `{"v":1,"at":"` + at + `","units":{"carlos-litestream.service":{"last":null,"quiet_since":"` + at + `"}}}`,
		"null unit history":    `{"v":1,"at":"` + at + `","units":{"carlos-litestream.service":null}}`,
		"negative counter":     `{"v":1,"at":"` + at + `","units":{"carlos-litestream.service":{"last":-3,"quiet_since":"` + at + `"}}}`,
		"negative rise":        `{"v":1,"at":"` + at + `","units":{"carlos-litestream.service":{"last":5,"quiet_since":"` + at + `","bumps":[{"at":"` + at + `","n":-900}]}}}`,
		"rise from the future": `{"v":1,"at":"` + at + `","units":{"carlos-litestream.service":{"last":5,"quiet_since":"` + at + `","bumps":[{"at":"2030-01-01T00:00:00Z","n":4}]}}}`,
	} {
		path := filepath.Join(t.TempDir(), "restarts.json")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		w := loadRestartWatch(path)
		if w.Units != nil || !w.At.IsZero() {
			t.Errorf("%s: loaded as %+v, want an empty watch", name, w)
			continue
		}
		if got := w.tick(t0.Add(time.Minute), oneUnit(900)); got[lsUnit].Count != 0 || got[lsUnit].Settled {
			t.Errorf("%s: a healthy unit at 900 read as %+v, want a fresh baseline", name, got[lsUnit])
		}
	}
}

// A clock stepped backwards leaves the saved rises dated in the future. They
// are dropped with the rest of the history, not kept "inside the window"
// until the clock catches up with them.
func TestRestartWatchRebaselinesWhenTheClockGoesBackwards(t *testing.T) {
	path := filepath.Join(t.TempDir(), "restarts.json")
	noon := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	var w restartWatch
	w.tick(noon, oneUnit(10))
	if got := w.tick(noon.Add(time.Minute), oneUnit(14)); got[lsUnit].Count != 4 {
		t.Fatalf("before the step: %+v, want 4", got[lsUnit])
	}
	if err := saveRestartWatch(path, w); err != nil {
		t.Fatal(err)
	}
	// The clock is corrected back an hour and the agent restarts.
	w = loadRestartWatch(path)
	got := w.tick(noon.Add(-time.Hour), oneUnit(14))
	if got[lsUnit].Count != 0 || got[lsUnit].Settled {
		t.Fatalf("after the step: %+v, want no dated restarts and not settled", got[lsUnit])
	}
	if got = w.tick(noon.Add(-time.Hour).Add(restartWindow), oneUnit(14)); got[lsUnit].Count != 0 || !got[lsUnit].Settled {
		t.Fatalf("a window later: %+v, want settled at zero", got[lsUnit])
	}
}

func TestParseUnitRestarts(t *testing.T) {
	// The shape systemd 257 prints: properties in its own order, a blank line
	// between units.
	out := "NRestarts=0\nId=carlos-edge.service\nActiveState=active\n\n" +
		"NRestarts=912\nId=carlos-litestream.service\nActiveState=activating\n\n" +
		"NRestarts=5\nId=carlos-relay.service\nActiveState=failed\n\n" +
		"NRestarts=0\nId=carlos-stage.service\nActiveState=inactive\n\n" +
		"NRestarts=3\nId=carlos-app@shop.example.com.service\nActiveState=active\n\n" +
		"Id=carlos-adopt.service\nActiveState=inactive\n\n" +
		"NRestarts=x\nId=carlos-restart.service\n"
	got := parseUnitRestarts(out)
	want := map[string]unitRestartState{
		"carlos-edge.service":       {},
		"carlos-litestream.service": {restarts: 912, down: true},
		"carlos-relay.service":      {restarts: 5, down: true},
		"carlos-stage.service":      {},
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v (a tenant's unit, a block with no counter and one with a bad counter are all skipped)", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %+v, want %+v", k, got[k], v)
		}
	}
	if got := parseUnitRestarts(""); got == nil || len(got) != 0 {
		t.Fatalf("no loaded units = %v, want an empty map, not nil", got)
	}
}

// The loop hands tick times from time.Now, which carry a monotonic reading;
// what it loads back does not. The watch keeps wall time only, so a watch it
// wrote is one it will accept, and a clock step is measured the same way on
// both sides of an agent restart.
func TestRestartWatchKeepsWallTimeOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "restarts.json")
	var w restartWatch
	start := time.Now()
	w.tick(start, oneUnit(3))
	w.tick(start.Add(time.Minute), oneUnit(7))
	if err := saveRestartWatch(path, w); err != nil {
		t.Fatal(err)
	}
	loaded := loadRestartWatch(path)
	if loaded.Units == nil {
		t.Fatal("a watch ticked with time.Now was discarded on load")
	}
	if got := loaded.tick(start.Add(2*time.Minute), oneUnit(7)); got[lsUnit].Count != 4 {
		t.Fatalf("after load: %+v, want the 4 restarts it saved", got[lsUnit])
	}
	for _, h := range w.Units {
		if h.QuietSince != h.QuietSince.Round(0) || w.At != w.At.Round(0) {
			t.Fatalf("the watch kept a monotonic reading: at=%v quiet_since=%v", w.At, h.QuietSince)
		}
	}

	// A backward step with nothing loaded: still a rebaseline.
	var live restartWatch
	live.tick(start, oneUnit(10))
	live.tick(start.Add(time.Minute), oneUnit(14))
	if got := live.tick(start.Add(-time.Hour), oneUnit(14)); got[lsUnit].Count != 0 || got[lsUnit].Settled {
		t.Fatalf("a live backward step kept %+v", got[lsUnit])
	}
}

// A root-run agent never works out the watch's path, so it cannot follow a
// symlink planted there: load is empty and save writes nothing (census
// ruling ls284, #280). Any other agent loads and saves the file.
func TestRestartWatchFileRootNeverTouchesThePath(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "root-owned")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	planted := filepath.Join(dir, "restarts.json")
	for _, p := range []string{planted, planted + ".tmp"} {
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
	}

	root := newRestartWatchFile(0, func() string {
		t.Fatal("a root-run agent asked for the watch's path")
		return planted
	})
	w := root.load()
	if w.Units != nil || !w.At.IsZero() {
		t.Fatalf("root load = %+v, want an empty watch", w)
	}
	w.tick(time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC), oneUnit(5))
	if err := root.save(w); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "keep" {
		t.Fatalf("the symlink's target changed: %q, %v", b, err)
	}

	own := filepath.Join(t.TempDir(), "monitor", "restarts.json")
	agent := newRestartWatchFile(1000, func() string { return own })
	if err := agent.save(w); err != nil {
		t.Fatal(err)
	}
	if got := agent.load(); got.Units[lsUnit] == nil {
		t.Fatalf("a non-root agent did not round-trip the watch: %+v", got)
	}
}
