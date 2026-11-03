package metrics

import (
	"encoding/json"
	"testing"
	"time"
)

// TestRuleStateJSONRoundTrip pins the true wire shape: `omitempty` on a
// time.Time field is a no-op in encoding/json (structs are never "empty"),
// so a zero RuleState's since/fired_at keys are always present, carrying
// the zero-time string — not omitted. Round-tripping is still lossless for
// both a zero and a non-zero RuleState, which is what consumers (the agent
// loop's persistence, the console watcher) actually depend on.
func TestRuleStateJSONRoundTrip(t *testing.T) {
	zero := RuleState{Firing: false}
	b, err := json.Marshal(zero)
	if err != nil {
		t.Fatalf("marshal zero RuleState: %v", err)
	}
	const wantZero = `{"firing":false,"since":"0001-01-01T00:00:00Z","fired_at":"0001-01-01T00:00:00Z"}`
	if string(b) != wantZero {
		t.Fatalf("zero RuleState wire shape changed:\n got:  %s\n want: %s", b, wantZero)
	}
	var gotZero RuleState
	if err := json.Unmarshal(b, &gotZero); err != nil {
		t.Fatalf("unmarshal zero RuleState: %v", err)
	}
	if !gotZero.Since.Equal(zero.Since) || !gotZero.FiredAt.Equal(zero.FiredAt) || gotZero != zero {
		t.Fatalf("zero RuleState did not round-trip: got %+v want %+v", gotZero, zero)
	}

	since := time.Date(2026, 8, 2, 10, 0, 0, 0, time.UTC)
	firedAt := since.Add(10 * time.Minute)
	nonZero := RuleState{Firing: true, Since: since, FiredAt: firedAt, Value: 0.95}
	b, err = json.Marshal(nonZero)
	if err != nil {
		t.Fatalf("marshal non-zero RuleState: %v", err)
	}
	var gotNonZero RuleState
	if err := json.Unmarshal(b, &gotNonZero); err != nil {
		t.Fatalf("unmarshal non-zero RuleState: %v", err)
	}
	if !gotNonZero.Since.Equal(nonZero.Since) || !gotNonZero.FiredAt.Equal(nonZero.FiredAt) || gotNonZero.Firing != nonZero.Firing || gotNonZero.Value != nonZero.Value {
		t.Fatalf("non-zero RuleState did not round-trip: got %+v want %+v", gotNonZero, nonZero)
	}
}

func TestEvaluateMemSustainAndHysteresis(t *testing.T) {
	r := DefaultRules()
	st := AlertState{V: 1, Box: "b", Rules: map[string]RuleState{}}
	t0 := time.Date(2026, 8, 2, 10, 0, 0, 0, time.UTC)
	obs := func(m float64, at time.Time) Observation { return Observation{At: at, MemFrac: &m} }

	st, ev := Evaluate(r, st, obs(0.95, t0)) // above, sustain starts — no event yet
	if len(ev) != 0 || st.Rules["mem"].Firing {
		t.Fatalf("must not fire before sustain: ev=%v firing=%v", ev, st.Rules["mem"].Firing)
	}
	st, ev = Evaluate(r, st, obs(0.95, t0.Add(10*time.Minute))) // sustain met — fires
	if len(ev) != 1 || !ev[0].Firing || ev[0].Rule != "mem" {
		t.Fatalf("want fire event, got %v", ev)
	}
	st, ev = Evaluate(r, st, obs(0.88, t0.Add(11*time.Minute))) // hysteresis band (0.85..0.90) — stays firing
	if len(ev) != 0 || !st.Rules["mem"].Firing {
		t.Fatal("must hold inside hysteresis band")
	}
	st, ev = Evaluate(r, st, obs(0.80, t0.Add(12*time.Minute))) // below clear line — clears
	if len(ev) != 1 || ev[0].Firing {
		t.Fatalf("want clear event, got %v", ev)
	}
}

func TestEvaluateDiskFiresImmediately(t *testing.T) {
	r := DefaultRules()
	st := AlertState{V: 1, Box: "b", Rules: map[string]RuleState{}}
	t0 := time.Date(2026, 8, 2, 10, 0, 0, 0, time.UTC)
	d := 0.95

	_, ev := Evaluate(r, st, Observation{At: t0, DiskFrac: &d})
	if len(ev) != 1 || !ev[0].Firing || ev[0].Rule != "disk" {
		t.Fatalf("disk rule is immediate (sustain 0): want fire on first tick, got %v", ev)
	}
}

func TestEvaluateSustainResetsOnDip(t *testing.T) {
	r := DefaultRules()
	st := AlertState{V: 1, Box: "b", Rules: map[string]RuleState{}}
	t0 := time.Date(2026, 8, 2, 10, 0, 0, 0, time.UTC)
	obs := func(m float64, at time.Time) Observation { return Observation{At: at, MemFrac: &m} }

	st, _ = Evaluate(r, st, obs(0.95, t0))                    // sustain starts
	st, _ = Evaluate(r, st, obs(0.80, t0.Add(5*time.Minute))) // dip below threshold — resets Since
	if !st.Rules["mem"].Since.IsZero() {
		t.Fatalf("dip below threshold must reset Since, got %v", st.Rules["mem"].Since)
	}
	// Climb back above threshold; Since restarts at t0+10m. If sustain had
	// wrongly resumed counting from the original t0, this would already have
	// fired (t0+10m is 10 minutes after t0) — it must not.
	st, ev := Evaluate(r, st, obs(0.95, t0.Add(10*time.Minute)))
	if len(ev) != 0 || st.Rules["mem"].Firing {
		t.Fatalf("sustain must restart after a dip, not resume from the original Since: ev=%v", ev)
	}
	// A full 10 minutes after the restart (t0+20m) — now it fires.
	_, ev = Evaluate(r, st, obs(0.95, t0.Add(20*time.Minute)))
	if len(ev) != 1 || !ev[0].Firing {
		t.Fatalf("want fire once the restarted sustain window elapses, got %v", ev)
	}
}

func TestEvaluateNilReadingHoldsState(t *testing.T) {
	r := DefaultRules()
	st := AlertState{V: 1, Box: "b", Rules: map[string]RuleState{}}
	t0 := time.Date(2026, 8, 2, 10, 0, 0, 0, time.UTC)
	d := 0.95

	// Fire disk (immediate).
	st, ev := Evaluate(r, st, Observation{At: t0, DiskFrac: &d})
	if len(ev) != 1 || !st.Rules["disk"].Firing {
		t.Fatalf("setup: disk should be firing, got %v %v", ev, st.Rules["disk"])
	}
	quietBefore := st.Rules["mem"]

	// A tick with nil disk and nil mem must leave both rules exactly as they are:
	// a firing alert stays firing, a quiet rule stays quiet — no event either way.
	st, ev = Evaluate(r, st, Observation{At: t0.Add(time.Minute)})
	if len(ev) != 0 {
		t.Fatalf("nil readings must never emit events, got %v", ev)
	}
	if !st.Rules["disk"].Firing {
		t.Fatal("nil reading must not clear a firing rule")
	}
	if st.Rules["mem"] != quietBefore {
		t.Fatalf("nil reading must not change a quiet rule's state: before=%v after=%v", quietBefore, st.Rules["mem"])
	}
}

func TestEvaluateLagNilForeverNoEvent(t *testing.T) {
	r := DefaultRules()
	st := AlertState{V: 1, Box: "b", Rules: map[string]RuleState{}}
	t0 := time.Date(2026, 8, 2, 10, 0, 0, 0, time.UTC)

	for i := 0; i < 5; i++ {
		var ev []Event
		st, ev = Evaluate(r, st, Observation{At: t0.Add(time.Duration(i) * time.Minute)})
		if len(ev) != 0 {
			t.Fatalf("lag rule must never fire while readings stay nil, got %v", ev)
		}
		if st.Rules["lag"].Firing {
			t.Fatal("lag rule must never fire while readings stay nil")
		}
	}
}

func TestEvaluateLagFiresAndClears(t *testing.T) {
	r := DefaultRules()
	st := AlertState{V: 1, Box: "b", Rules: map[string]RuleState{}}
	t0 := time.Date(2026, 8, 2, 10, 0, 0, 0, time.UTC)
	lag := func(s int64) *int64 { return &s }

	st, ev := Evaluate(r, st, Observation{At: t0, LagSecs: lag(1000)}) // > 900, immediate
	if len(ev) != 1 || !ev[0].Firing || ev[0].Rule != "lag" {
		t.Fatalf("want lag fire on first tick over threshold, got %v", ev)
	}
	// Clear line is LagSecs-300 = 600. 700 is inside the hysteresis band (600..900) — stays firing.
	st, ev = Evaluate(r, st, Observation{At: t0.Add(time.Minute), LagSecs: lag(700)})
	if len(ev) != 0 || !st.Rules["lag"].Firing {
		t.Fatalf("lag must hold inside its hysteresis band, got ev=%v", ev)
	}
	// 500 < 600 — clears.
	_, ev = Evaluate(r, st, Observation{At: t0.Add(2 * time.Minute), LagSecs: lag(500)})
	if len(ev) != 1 || ev[0].Firing {
		t.Fatalf("want lag clear below LagSecs-300, got %v", ev)
	}
}

func TestRulesFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}

	r := RulesFromEnv(env(map[string]string{"CARLOS_ALERT_DISK_PCT": "95"}))
	if r.DiskFrac != 0.95 {
		t.Fatalf("want DiskFrac 0.95, got %v", r.DiskFrac)
	}

	def := DefaultRules()
	r = RulesFromEnv(env(map[string]string{"CARLOS_ALERT_DISK_PCT": "nonsense"}))
	if r.DiskFrac != def.DiskFrac {
		t.Fatalf("unparsable value must keep default %v, got %v", def.DiskFrac, r.DiskFrac)
	}

	r = RulesFromEnv(env(map[string]string{"CARLOS_ALERT_MEM_PCT": "150"}))
	if r.MemFrac != def.MemFrac {
		t.Fatalf("out-of-range value must keep default %v, got %v", def.MemFrac, r.MemFrac)
	}

	r = RulesFromEnv(env(map[string]string{"CARLOS_ALERT_CPU_PCT": "80"}))
	if r.CPUFrac != 0.80 {
		t.Fatalf("want CPUFrac 0.80, got %v", r.CPUFrac)
	}
}

func TestGeoIPRuleFiresAfterItsSustainAndClearsOnZero(t *testing.T) {
	r := DefaultRules()
	t0 := time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)
	one, zero := 1.0, 0.0
	st := AlertState{V: 1, Box: "b"}
	st, ev := Evaluate(r, st, Observation{At: t0, GeoIP: &one})
	if len(ev) != 0 {
		t.Fatalf("fired at once: %v", ev)
	}
	st, ev = Evaluate(r, st, Observation{At: t0.Add(29 * time.Minute), GeoIP: &one})
	if len(ev) != 0 {
		t.Fatalf("fired before 30 minutes: %v", ev)
	}
	st, ev = Evaluate(r, st, Observation{At: t0.Add(30 * time.Minute), GeoIP: &one})
	if len(ev) != 1 || !ev[0].Firing || ev[0].Rule != "geoip" || ev[0].Value != 1 {
		t.Fatalf("at 30 minutes: %v", ev)
	}
	st, ev = Evaluate(r, st, Observation{At: t0.Add(31 * time.Minute)}) // nil: no change
	if len(ev) != 0 || !st.Rules["geoip"].Firing {
		t.Fatalf("a nil reading changed the rule: %v %v", ev, st.Rules["geoip"])
	}
	_, ev = Evaluate(r, st, Observation{At: t0.Add(32 * time.Minute), GeoIP: &zero})
	if len(ev) != 1 || ev[0].Firing {
		t.Fatalf("a zero reading must clear at once: %v", ev)
	}
}

// Code review R2-5: a reason that changes while firing re-fires with the
// new code, without clearing or restarting the sustain.
func TestGeoIPReasonChangeWhileFiring(t *testing.T) {
	r := DefaultRules()
	t0 := time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)
	two, three := 2.0, 3.0
	st := AlertState{V: 1, Box: "b"}
	st, _ = Evaluate(r, st, Observation{At: t0, GeoIP: &two})
	st, ev := Evaluate(r, st, Observation{At: t0.Add(30 * time.Minute), GeoIP: &two})
	if len(ev) != 1 || ev[0].Value != 2 {
		t.Fatalf("fire = %v", ev)
	}
	st, ev = Evaluate(r, st, Observation{At: t0.Add(31 * time.Minute), GeoIP: &three})
	if len(ev) != 1 || !ev[0].Firing || ev[0].Value != 3 || !st.Rules["geoip"].Firing || st.Rules["geoip"].Value != 3 {
		t.Fatalf("escalation = %v %+v", ev, st.Rules["geoip"])
	}
	if _, ev = Evaluate(r, st, Observation{At: t0.Add(32 * time.Minute), GeoIP: &three}); len(ev) != 0 {
		t.Fatalf("an unchanged reason re-fired: %v", ev)
	}
}

// One unit's restarts rule fires above the count, holds while the unit is
// still restarting (however slowly) or is not running, and clears only once
// it has been quiet for a settled window and is not down. A nil reading
// changes nothing.
func TestRestartsRuleFiresAboveTheCountAndClearsOnlyWhenSettledAndUp(t *testing.T) {
	r := DefaultRules()
	t0 := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	const ls = "carlos-litestream.service"
	rule := RuleFor("restarts", ls)
	one := func(u UnitRestarts) map[string]UnitRestarts { return map[string]UnitRestarts{ls: u} }
	st := AlertState{V: 1, Box: "b"}

	st, ev := Evaluate(r, st, Observation{At: t0, Restarts: one(UnitRestarts{Count: 3})})
	if len(ev) != 0 || st.Rules[rule].Firing {
		t.Fatalf("fired at the count, not above it: %v", ev)
	}
	st, ev = Evaluate(r, st, Observation{At: t0.Add(time.Minute), Restarts: one(UnitRestarts{Count: 4})})
	if len(ev) != 1 || !ev[0].Firing || ev[0].Rule != rule || ev[0].Value != 4 {
		t.Fatalf("above the count: %+v", ev)
	}
	if rs := st.Rules[rule]; !rs.Firing || !rs.FiredAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("state after firing: %+v", rs)
	}
	for i, u := range []UnitRestarts{
		{Count: 1},                            // still restarting, now once a minute
		{Count: 0},                            // quiet, but not yet for a whole window
		{Count: 0, Settled: true, Down: true}, // quiet because it gave up
	} {
		st, ev = Evaluate(r, st, Observation{At: t0.Add(time.Duration(2+i) * time.Minute), Restarts: one(u)})
		if len(ev) != 0 || !st.Rules[rule].Firing {
			t.Fatalf("reading %+v cleared the alert: %v", u, ev)
		}
	}
	st, ev = Evaluate(r, st, Observation{At: t0.Add(6 * time.Minute)})
	if len(ev) != 0 || !st.Rules[rule].Firing {
		t.Fatalf("a nil reading changed the rule: %v", ev)
	}
	st, ev = Evaluate(r, st, Observation{At: t0.Add(16 * time.Minute), Restarts: one(UnitRestarts{Count: 0, Settled: true})})
	if len(ev) != 1 || ev[0].Firing || ev[0].Rule != rule {
		t.Fatalf("settled, up and quiet must clear: %+v", ev)
	}
	// The key stays, quiet: that is how the console reads the clear.
	if rs, kept := st.Rules[rule]; !kept || rs.Firing || !rs.FiredAt.IsZero() {
		t.Fatalf("state after clearing: %+v (kept %v)", rs, kept)
	}
	if _, ev = Evaluate(r, st, Observation{At: t0.Add(17 * time.Minute), Restarts: one(UnitRestarts{Count: 0, Settled: true})}); len(ev) != 0 {
		t.Fatalf("a quiet rule emitted: %v", ev)
	}
}

// Each unit has its own rule: a second unit that starts looping while the
// first alert is up is its own page, and the first recovering does not clear
// the second.
func TestRestartsRuleIsPerUnit(t *testing.T) {
	r := DefaultRules()
	t0 := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	relay, ls := RuleFor("restarts", "carlos-relay.service"), RuleFor("restarts", "carlos-litestream.service")
	st := AlertState{V: 1, Box: "b"}

	st, ev := Evaluate(r, st, Observation{At: t0, Restarts: map[string]UnitRestarts{
		"carlos-relay.service":      {Count: 5},
		"carlos-litestream.service": {Count: 0, Settled: true},
	}})
	if len(ev) != 1 || ev[0].Rule != relay || !ev[0].Firing {
		t.Fatalf("relay looping: %+v", ev)
	}
	st, ev = Evaluate(r, st, Observation{At: t0.Add(time.Minute), Restarts: map[string]UnitRestarts{
		"carlos-relay.service":      {Count: 6},
		"carlos-litestream.service": {Count: 9},
	}})
	if len(ev) != 1 || ev[0].Rule != ls || !ev[0].Firing || ev[0].Value != 9 {
		t.Fatalf("a second unit looping must fire its own rule: %+v", ev)
	}
	st, ev = Evaluate(r, st, Observation{At: t0.Add(20 * time.Minute), Restarts: map[string]UnitRestarts{
		"carlos-relay.service":      {Count: 0, Settled: true},
		"carlos-litestream.service": {Count: 2},
	}})
	if len(ev) != 1 || ev[0].Rule != relay || ev[0].Firing {
		t.Fatalf("relay recovering must clear only relay: %+v", ev)
	}
	if !st.Rules[ls].Firing {
		t.Fatalf("litestream's alert went with relay's: %+v", st.Rules)
	}
	// The unit is unloaded (an operator removed it): nothing left to watch.
	_, ev = Evaluate(r, st, Observation{At: t0.Add(21 * time.Minute), Restarts: map[string]UnitRestarts{
		"carlos-relay.service": {Count: 0, Settled: true},
	}})
	if len(ev) != 1 || ev[0].Rule != ls || ev[0].Firing {
		t.Fatalf("an unloaded unit's alert must clear: %+v", ev)
	}
}

func TestSplitRule(t *testing.T) {
	for rule, want := range map[string][2]string{
		"disk":                               {"disk", ""},
		"restarts@carlos-litestream.service": {"restarts", "carlos-litestream.service"},
		"restarts@carlos-app@shop.service":   {"restarts", "carlos-app@shop.service"},
	} {
		if n, s := SplitRule(rule); n != want[0] || s != want[1] {
			t.Errorf("SplitRule(%q) = %q, %q; want %q, %q", rule, n, s, want[0], want[1])
		}
	}
	if got := RuleFor("restarts", "carlos-relay.service"); got != "restarts@carlos-relay.service" {
		t.Errorf("RuleFor = %q", got)
	}
}

// etaObs is one disk_eta tick: a verdict and, for TrendGrowing, an ETA.
func etaObs(at time.Time, v TrendVerdict, eta float64) Observation {
	return Observation{At: at, DiskTrend: &v, DiskETAHours: eta}
}

func TestEvaluateDiskETAHoldsThenFires(t *testing.T) {
	r := DefaultRules()
	st := AlertState{V: 1, Box: "b", Rules: map[string]RuleState{}}
	t0 := time.Date(2026, 10, 30, 10, 0, 0, 0, time.UTC)

	st, ev := Evaluate(r, st, etaObs(t0, TrendGrowing, 60)) // under 72 h: hold starts
	if len(ev) != 0 || st.Rules["disk_eta"].Firing {
		t.Fatalf("must not fire before the hold: ev=%v", ev)
	}
	var fired []Event
	for m := 1; m <= 130; m++ {
		var e []Event
		st, e = Evaluate(r, st, etaObs(t0.Add(time.Duration(m)*time.Minute), TrendGrowing, 60))
		if len(e) > 0 && m < 120 {
			t.Fatalf("fired early at minute %d", m)
		}
		fired = append(fired, e...)
	}
	if len(fired) != 1 || !fired[0].Firing || fired[0].Rule != "disk_eta" || fired[0].Value != 60 {
		t.Fatalf("want exactly one fire event at 2 h, got %v", fired)
	}
}

func TestEvaluateDiskETAHoldResetsWhenETARecovers(t *testing.T) {
	r := DefaultRules()
	st := AlertState{V: 1, Box: "b", Rules: map[string]RuleState{}}
	t0 := time.Date(2026, 10, 30, 10, 0, 0, 0, time.UTC)

	st, _ = Evaluate(r, st, etaObs(t0, TrendGrowing, 60))
	st, _ = Evaluate(r, st, etaObs(t0.Add(time.Hour), TrendGrowing, 100)) // back over 72 h
	if !st.Rules["disk_eta"].Since.IsZero() {
		t.Fatal("an ETA over the threshold must reset the hold")
	}
	st, _ = Evaluate(r, st, etaObs(t0.Add(90*time.Minute), TrendNoGrowth, 0))
	if !st.Rules["disk_eta"].Since.IsZero() {
		t.Fatal("no growth must reset the hold")
	}
	_, ev := Evaluate(r, st, etaObs(t0.Add(2*time.Hour), TrendGrowing, 60))
	if len(ev) != 0 {
		t.Fatalf("hold restarts after a reset, must not fire: %v", ev)
	}
}

func firingETA(t *testing.T, r Rules, t0 time.Time) AlertState {
	t.Helper()
	st := AlertState{V: 1, Box: "b", Rules: map[string]RuleState{}}
	st, _ = Evaluate(r, st, etaObs(t0, TrendGrowing, 60))
	st, ev := Evaluate(r, st, etaObs(t0.Add(r.DiskETAHold), TrendGrowing, 60))
	if len(ev) != 1 || !st.Rules["disk_eta"].Firing {
		t.Fatalf("setup: want disk_eta firing, ev=%v", ev)
	}
	return st
}

func TestEvaluateDiskETAClearsOnHighETA(t *testing.T) {
	r := DefaultRules()
	t0 := time.Date(2026, 10, 30, 10, 0, 0, 0, time.UTC)
	st := firingETA(t, r, t0)
	at := t0.Add(3 * time.Hour)

	// Between 72 h and 108 h (1.5x): hysteresis band, still firing.
	st, ev := Evaluate(r, st, etaObs(at, TrendGrowing, 100))
	if len(ev) != 0 || !st.Rules["disk_eta"].Firing {
		t.Fatalf("must hold inside the band: ev=%v", ev)
	}
	st, ev = Evaluate(r, st, etaObs(at.Add(time.Minute), TrendGrowing, 110))
	if len(ev) != 1 || ev[0].Firing || ev[0].Rule != "disk_eta" || ev[0].Value != 110 {
		t.Fatalf("want clear event with the ETA, got %v", ev)
	}
	if rs := st.Rules["disk_eta"]; rs.Firing || !rs.Since.IsZero() || !rs.FiredAt.IsZero() {
		t.Fatalf("clear must zero Since and FiredAt: %+v", rs)
	}
}

func TestEvaluateDiskETAClearsOnNoGrowth(t *testing.T) {
	r := DefaultRules()
	t0 := time.Date(2026, 10, 30, 10, 0, 0, 0, time.UTC)
	st := firingETA(t, r, t0)

	st, ev := Evaluate(r, st, etaObs(t0.Add(3*time.Hour), TrendNoGrowth, 0))
	if len(ev) != 1 || ev[0].Firing || ev[0].Value != 0 {
		t.Fatalf("want clear event with value 0, got %v", ev)
	}
	if rs := st.Rules["disk_eta"]; rs.Firing || rs.Value != 0 {
		t.Fatalf("cleared state must hold value 0, got %+v", rs)
	}
}

func TestEvaluateDiskETAUnknownKeepsState(t *testing.T) {
	r := DefaultRules()
	t0 := time.Date(2026, 10, 30, 10, 0, 0, 0, time.UTC)
	st := firingETA(t, r, t0)
	before := st.Rules["disk_eta"]

	unknown := TrendUnknown
	for _, obs := range []Observation{
		{At: t0.Add(3 * time.Hour), DiskTrend: &unknown},
		{At: t0.Add(4 * time.Hour)}, // nil: no forecast this tick
	} {
		var ev []Event
		st, ev = Evaluate(r, st, obs)
		if len(ev) != 0 || st.Rules["disk_eta"] != before {
			t.Fatalf("unknown/nil must leave state alone: ev=%v state=%+v", ev, st.Rules["disk_eta"])
		}
	}

	// A hold in progress survives an unknown tick too.
	st2 := AlertState{V: 1, Box: "b", Rules: map[string]RuleState{}}
	st2, _ = Evaluate(r, st2, etaObs(t0, TrendGrowing, 60))
	st2, _ = Evaluate(r, st2, Observation{At: t0.Add(time.Hour), DiskTrend: &unknown})
	if st2.Rules["disk_eta"].Since != t0 {
		t.Fatalf("unknown must keep Since, got %v", st2.Rules["disk_eta"].Since)
	}
}

func TestRulesFromEnvDiskETAHours(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == "CARLOS_ALERT_DISK_ETA_HOURS" {
				return v
			}
			return ""
		}
	}
	def := DefaultRules()
	if def.DiskETAHours != 72 || def.DiskETAHold != 2*time.Hour {
		t.Fatalf("defaults: want 72 h and 2 h hold, got %v %v", def.DiskETAHours, def.DiskETAHold)
	}
	if r := RulesFromEnv(env("48")); r.DiskETAHours != 48 {
		t.Fatalf("want 48, got %v", r.DiskETAHours)
	}
	for _, bad := range []string{"", "soon", "0", "-5", "NaN", "Inf"} {
		if r := RulesFromEnv(env(bad)); r.DiskETAHours != 72 {
			t.Fatalf("%q must keep the default, got %v", bad, r.DiskETAHours)
		}
	}
}

// engine_silent (fleet alerts spec §8, plan ruling R-1): the host has
// already applied the grace and staleness, so Evaluate fires on the first
// silent reading and clears on the first fresh one. nil is unarmed: the key
// is never created.
func TestEvaluateEngineSilent(t *testing.T) {
	r := DefaultRules()
	st := AlertState{V: 1, Box: "b", Rules: map[string]RuleState{}}
	at := time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC)
	yes, no := true, false

	st, ev := Evaluate(r, st, Observation{At: at})
	if _, ok := st.Rules["engine_silent"]; ok || len(ev) != 0 {
		t.Fatalf("unarmed created the key or emitted: %+v %v", st.Rules, ev)
	}
	st, ev = Evaluate(r, st, Observation{At: at, EngineSilent: &no})
	if st.Rules["engine_silent"].Firing || len(ev) != 0 {
		t.Fatalf("fresh while quiet: %+v %v", st.Rules, ev)
	}
	st, ev = Evaluate(r, st, Observation{At: at.Add(time.Minute), EngineSilent: &yes})
	if len(ev) != 1 || ev[0] != (Event{Rule: "engine_silent", Firing: true, Value: 1, Box: "b"}) || !st.Rules["engine_silent"].Firing {
		t.Fatalf("silent must fire at once: %v", ev)
	}
	st, ev = Evaluate(r, st, Observation{At: at.Add(2 * time.Minute), EngineSilent: &yes})
	if len(ev) != 0 {
		t.Fatalf("still silent emitted again: %v", ev)
	}
	st, ev = Evaluate(r, st, Observation{At: at.Add(4 * time.Minute), EngineSilent: &no})
	if len(ev) != 1 || ev[0] != (Event{Rule: "engine_silent", Firing: false, Value: 0, Box: "b"}) || st.Rules["engine_silent"].Firing {
		t.Fatalf("fresh must clear at once: %v", ev)
	}
}

// Fix round 1 (R-9 #2): a fire left over from when the rule was armed (the
// env removed, or the agent now root) clears once on the first unarmed tick
// and its key goes, rather than firing forever. A key that is not firing is
// left alone, and nothing more is emitted after.
func TestEvaluateEngineSilentDisarmedClears(t *testing.T) {
	r := DefaultRules()
	at := time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC)
	yes := true
	st := AlertState{V: 1, Box: "b", Rules: map[string]RuleState{}}
	st, _ = Evaluate(r, st, Observation{At: at, EngineSilent: &yes})

	st, ev := Evaluate(r, st, Observation{At: at.Add(time.Minute)})
	if len(ev) != 1 || ev[0] != (Event{Rule: "engine_silent", Firing: false, Value: 0, Box: "b"}) {
		t.Fatalf("disarmed fire: events %v, want one clear", ev)
	}
	if _, ok := st.Rules["engine_silent"]; ok {
		t.Fatalf("disarmed fire kept its key: %+v", st.Rules)
	}
	st, ev = Evaluate(r, st, Observation{At: at.Add(2 * time.Minute)})
	if len(ev) != 0 || len(st.Rules) != 0 {
		t.Fatalf("second unarmed tick: %v %+v", ev, st.Rules)
	}

	quiet := AlertState{V: 1, Box: "b", Rules: map[string]RuleState{"engine_silent": {Value: 0}}}
	quiet, ev = Evaluate(r, quiet, Observation{At: at})
	if _, ok := quiet.Rules["engine_silent"]; !ok || len(ev) != 0 {
		t.Fatalf("unarmed with a quiet key: %v %+v, want it left alone", ev, quiet.Rules)
	}
}
