//go:build linux

package host

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/release"
)

var beatT0 = time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)

// beatEnv is a getenv with CARLOS_ALERT_ENGINE_BEAT set to path, or with
// nothing set when path is empty.
func beatEnv(path string) func(string) string {
	return func(k string) string {
		if k == "CARLOS_ALERT_ENGINE_BEAT" {
			return path
		}
		return ""
	}
}

// writeBeat creates the beat file at path with mtime.
func writeBeat(t *testing.T, path string, mtime time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte("beat\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

// beatRig runs alertTick the way metricsLoop does, with no host readings,
// and keeps every event the box's webhook sink was sent.
type beatRig struct {
	t         *testing.T
	store     release.Store
	statePath string
	st        *metrics.AlertState
	sinks     *alertSinks
	posted    []metrics.Event
}

func newBeatRig(t *testing.T) *beatRig {
	t.Helper()
	r := &beatRig{
		t:         t,
		store:     release.NewDirStore(t.TempDir()),
		statePath: filepath.Join(t.TempDir(), "monitor", "alerts.json"),
		st:        &metrics.AlertState{V: 1, Box: "box-a", Rules: map[string]metrics.RuleState{}},
	}
	r.sinks = webhookSinks("http://example.test/webhook", func(_ string, body []byte) error {
		var ev metrics.Event
		if err := json.Unmarshal(body, &ev); err != nil {
			t.Errorf("sink body is not an event: %s", body)
		}
		r.posted = append(r.posted, ev)
		return nil
	})
	return r
}

// tick runs one alertTick at at and returns what reached the sink on it.
func (r *beatRig) tick(at time.Time, beat *engineBeatWatch) []metrics.Event {
	r.t.Helper()
	before := len(r.posted)
	if err := alertTick(context.Background(), r.store, "box-a", metrics.DefaultRules(), r.st,
		metrics.Sample{At: at}, alertReadings{}, r.statePath, r.sinks, nil, beat); err != nil {
		r.t.Fatal(err)
	}
	return r.posted[before:]
}

// minutes ticks once a minute from from to to (inclusive) and returns the
// minute offsets from beatT0 at which the rule fired or cleared.
func (r *beatRig) minutes(from, to int, beat *engineBeatWatch) (fired, cleared []int) {
	r.t.Helper()
	for m := from; m <= to; m++ {
		for _, ev := range r.tick(beatT0.Add(time.Duration(m)*time.Minute), beat) {
			if ev.Rule != "engine_silent" {
				r.t.Fatalf("minute %d: unexpected event %+v", m, ev)
			}
			if ev.Firing {
				fired = append(fired, m)
			} else {
				cleared = append(cleared, m)
			}
		}
	}
	return fired, cleared
}

// countLstat replaces the beat's stat with one that counts its calls.
func countLstat(t *testing.T) *int {
	t.Helper()
	calls := 0
	prev := engineBeatLstat
	engineBeatLstat = func(name string) (fs.FileInfo, error) {
		calls++
		return prev(name)
	}
	t.Cleanup(func() { engineBeatLstat = prev })
	return &calls
}

// TestEngineBeatRootRefusedBeforeLookup is Paul's ruling (2026-10-31, after
// plan R2 #1): a root-run agent never stats, opens or resolves the beat path,
// says why, and the rule never appears, even with a beat that would fire.
func TestEngineBeatRootRefusedBeforeLookup(t *testing.T) {
	calls := countLstat(t)
	path := filepath.Join(t.TempDir(), "alert-engine.beat")
	writeBeat(t, path, beatT0.Add(-time.Hour))

	p, armed, why := engineBeatArmed(beatEnv(path), 0)
	if armed || p != "" || why != "agent runs as root, so the backstop is off" {
		t.Fatalf("root: engineBeatArmed = %q, %v, %q; want unarmed, no path, agent runs as root, so the backstop is off", p, armed, why)
	}
	w := newEngineBeatWatch(beatEnv(path), 0, beatT0)
	if w != nil {
		t.Fatalf("root built a watch: %+v", w)
	}
	r := newBeatRig(t)
	if fired, _ := r.minutes(0, 15, w); fired != nil {
		t.Fatalf("root fired at %v", fired)
	}
	if _, ok := r.st.Rules["engine_silent"]; ok {
		t.Fatal("root created the engine_silent rule")
	}
	if *calls != 0 {
		t.Fatalf("root made %d stat calls on the beat, want 0", *calls)
	}

	// The same env as a plain user does read it: the counter is live.
	if w := newEngineBeatWatch(beatEnv(path), 1000, beatT0); w == nil || w.silent(beatT0) == nil || *calls == 0 {
		t.Fatalf("non-root did not read the beat (calls %d)", *calls)
	}
}

func TestEngineBeatArmed(t *testing.T) {
	cases := []struct {
		name, env string
		euid      int
		wantPath  string
		wantArmed bool
		wantWhy   string
	}{
		{"unset", "", 1000, "", false, ""},
		{"blank", "   ", 1000, "", false, ""},
		{"unset as root", "", 0, "", false, ""},
		{"armed", "/data/console/alert-engine.beat", 1000, "/data/console/alert-engine.beat", true, ""},
		{"cleaned", "/data/console/../console/alert-engine.beat", 1000, "/data/console/alert-engine.beat", true, ""},
		{"root", "/data/console/alert-engine.beat", 0, "", false, "agent runs as root, so the backstop is off"},
		{"relative", "console/alert-engine.beat", 1000, "", false, "CARLOS_ALERT_ENGINE_BEAT is not an absolute path"},
	}
	for _, c := range cases {
		p, armed, why := engineBeatArmed(beatEnv(c.env), c.euid)
		if p != c.wantPath || armed != c.wantArmed || why != c.wantWhy {
			t.Errorf("%s: got %q, %v, %q; want %q, %v, %q", c.name, p, armed, why, c.wantPath, c.wantArmed, c.wantWhy)
		}
	}
}

// A symlink is not the beat, even one pointing at a fresh regular file: the
// read does not follow it. A directory is not the beat either.
func TestReadEngineBeatSymlinkNotRegular(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real.beat")
	writeBeat(t, target, beatT0)
	if st, _ := readEngineBeat(target, beatT0); st != beatFresh {
		t.Fatalf("the target itself reads %v, want fresh", st)
	}
	link := filepath.Join(dir, "alert-engine.beat")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if st, _ := readEngineBeat(link, beatT0); st != beatNotRegular {
		t.Fatalf("symlink reads %v, want not regular", st)
	}
	if st, _ := readEngineBeat(dir, beatT0); st != beatNotRegular {
		t.Fatalf("directory reads %v, want not regular", st)
	}
}

// An mtime ahead of the agent's clock is not a beat; one a few seconds
// ahead (the engine wrote between the sample and the read) still is.
func TestReadEngineBeatFutureMtime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alert-engine.beat")
	cases := []struct {
		mtime time.Time
		want  beatState
		age   time.Duration
	}{
		{beatT0.Add(time.Hour), beatFuture, -time.Hour},
		{beatT0.Add(2 * time.Minute), beatFuture, -2 * time.Minute},
		{beatT0.Add(30 * time.Second), beatFresh, 0},
		{beatT0, beatFresh, 0},
		{beatT0.Add(-10 * time.Minute), beatFresh, 10 * time.Minute},
		{beatT0.Add(-11 * time.Minute), beatStale, 11 * time.Minute},
	}
	for _, c := range cases {
		writeBeat(t, path, c.mtime)
		if st, age := readEngineBeat(path, beatT0); st != c.want || age != c.age {
			t.Errorf("mtime %v: got %v %v, want %v %v", c.mtime.Sub(beatT0), st, age, c.want, c.age)
		}
	}
	if st, _ := readEngineBeat(filepath.Join(t.TempDir(), "absent.beat"), beatT0); st != beatMissing {
		t.Errorf("absent file reads %v, want missing", st)
	}
}

// R2 #3: an engine that never wrote its beat fires once the armed agent has
// run 10 minutes, not before and not never.
func TestEngineSilentNeverCreatedBeatFires(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alert-engine.beat")
	w := newEngineBeatWatch(beatEnv(path), 1000, beatT0)
	r := newBeatRig(t)
	fired, cleared := r.minutes(0, 20, w)
	if len(fired) != 1 || fired[0] != 10 || cleared != nil {
		t.Fatalf("fired at %v, cleared at %v; want one fire at minute 10", fired, cleared)
	}
	if _, ok := r.st.Rules["engine_silent"]; !ok || !r.st.Rules["engine_silent"].Firing {
		t.Fatalf("committed state: %+v", r.st.Rules)
	}

	// A symlink or a future mtime in its place is no better than nothing.
	for _, setup := range []func(){
		func() {
			if err := os.Symlink("/dev/null", path); err != nil {
				t.Fatal(err)
			}
		},
		func() { writeBeat(t, path, beatT0.Add(time.Hour)) },
	} {
		_ = os.Remove(path)
		setup()
		w := newEngineBeatWatch(beatEnv(path), 1000, beatT0)
		r := newBeatRig(t)
		if fired, _ := r.minutes(0, 12, w); len(fired) != 1 || fired[0] != 10 {
			t.Fatalf("fired at %v, want minute 10", fired)
		}
	}
}

// A beat that vanishes after a fresh read gets the same 10 minutes from that
// read: it fires at 10 minutes without a fresh read, not at once.
func TestEngineSilentMissingAfterFreshWaitsGrace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alert-engine.beat")
	w := newEngineBeatWatch(beatEnv(path), 1000, beatT0)
	r := newBeatRig(t)
	for m := 0; m <= 20; m++ {
		writeBeat(t, path, beatT0.Add(time.Duration(m)*time.Minute))
		if evs := r.tick(beatT0.Add(time.Duration(m)*time.Minute), w); len(evs) != 0 {
			t.Fatalf("minute %d: %v with a fresh beat", m, evs)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	fired, _ := r.minutes(21, 35, w)
	if len(fired) != 1 || fired[0] != 30 {
		t.Fatalf("fired at %v, want minute 30 (10 minutes after the last fresh read)", fired)
	}
}

// An agent restart restarts the grace. Before the fire, the rule waits 10
// minutes from the restart. After it, a restart that kept its state stays
// firing (no clear, no repeat page), and one that lost its state fires again
// 10 minutes after the restart.
func TestEngineSilentRestartWhileMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alert-engine.beat")

	// Restart at minute 5, before the fire: the fire moves to minute 15.
	r := newBeatRig(t)
	if fired, _ := r.minutes(0, 4, newEngineBeatWatch(beatEnv(path), 1000, beatT0)); fired != nil {
		t.Fatalf("fired before the restart at %v", fired)
	}
	restarted := newEngineBeatWatch(beatEnv(path), 1000, beatT0.Add(5*time.Minute))
	if fired, _ := r.minutes(5, 20, restarted); len(fired) != 1 || fired[0] != 15 {
		t.Fatalf("fired at %v, want minute 15", fired)
	}

	// Restart at minute 22 with the persisted state: still firing, nothing sent.
	if fired, cleared := r.minutes(22, 40, newEngineBeatWatch(beatEnv(path), 1000, beatT0.Add(22*time.Minute))); fired != nil || cleared != nil {
		t.Fatalf("restart with state: fired %v, cleared %v; want nothing", fired, cleared)
	}
	if !r.st.Rules["engine_silent"].Firing {
		t.Fatal("restart with state dropped the fire")
	}

	// Restart at minute 45 with the state file lost: fires again at 55.
	r2 := newBeatRig(t)
	if fired, _ := r2.minutes(45, 60, newEngineBeatWatch(beatEnv(path), 1000, beatT0.Add(45*time.Minute))); len(fired) != 1 || fired[0] != 55 {
		t.Fatalf("restart without state fired at %v, want minute 55", fired)
	}
}

// TestEngineSilentFiresThroughAlertTick: an 11-minute-old beat fires at
// once, the fire is published and reaches the box's sink, and a fresh beat
// clears it the same way. With the env unset the rule never appears.
func TestEngineSilentFiresThroughAlertTick(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alert-engine.beat")
	writeBeat(t, path, beatT0.Add(-11*time.Minute))
	w := newEngineBeatWatch(beatEnv(path), 1000, beatT0)
	r := newBeatRig(t)

	evs := r.tick(beatT0, w)
	if len(evs) != 1 || evs[0] != (metrics.Event{Rule: "engine_silent", Firing: true, Value: 1, Box: "box-a"}) {
		t.Fatalf("sink got %+v, want the engine_silent fire", evs)
	}
	pub, _, err := r.store.Get(context.Background(), metrics.AlertKey("box-a"))
	if err != nil || !strings.Contains(string(pub), `"engine_silent"`) {
		t.Fatalf("published state lacks engine_silent: %v %s", err, pub)
	}

	writeBeat(t, path, beatT0.Add(time.Minute))
	evs = r.tick(beatT0.Add(time.Minute), w)
	if len(evs) != 1 || evs[0].Rule != "engine_silent" || evs[0].Firing {
		t.Fatalf("sink got %+v, want the engine_silent clear", evs)
	}

	unset := newEngineBeatWatch(beatEnv(""), 1000, beatT0)
	if unset != nil {
		t.Fatalf("unset env built a watch: %+v", unset)
	}
	r2 := newBeatRig(t)
	if fired, _ := r2.minutes(0, 15, unset); fired != nil {
		t.Fatalf("unset env fired at %v", fired)
	}
	if _, ok := r2.st.Rules["engine_silent"]; ok {
		t.Fatal("unset env created the engine_silent rule")
	}
}

// Fix round 1 (R-9 #2): a fire from when the backstop was armed clears once,
// through the sink, on the first tick after it is disarmed (the env
// removed, or the agent now root), and the key goes.
func TestEngineSilentDisarmedClearsThroughAlertTick(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alert-engine.beat")
	writeBeat(t, path, beatT0.Add(-time.Hour))
	r := newBeatRig(t)
	if evs := r.tick(beatT0, newEngineBeatWatch(beatEnv(path), 1000, beatT0)); len(evs) != 1 || !evs[0].Firing {
		t.Fatalf("armed: sink got %+v, want the fire", evs)
	}

	// Restarted as root with the same env: unarmed, no stat, one clear.
	calls := countLstat(t)
	disarmed := newEngineBeatWatch(beatEnv(path), 0, beatT0.Add(time.Minute))
	fired, cleared := r.minutes(1, 15, disarmed)
	if fired != nil || len(cleared) != 1 || cleared[0] != 1 {
		t.Fatalf("disarmed: fired %v, cleared %v; want one clear at minute 1", fired, cleared)
	}
	if _, ok := r.st.Rules["engine_silent"]; ok {
		t.Fatal("disarmed kept the engine_silent key")
	}
	if *calls != 0 {
		t.Fatalf("root made %d stat calls", *calls)
	}
}
