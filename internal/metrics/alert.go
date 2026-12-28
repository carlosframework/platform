package metrics

import (
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Rules is the thresholds and sustain windows Evaluate checks each tick
// against. Frac fields are fractions (0..1), matching HostSample; LagSecs is
// the one exception — keymail relay lag arrives in seconds, not a fraction.
type Rules struct {
	DiskFrac   float64       // fire >, default 0.90, immediate
	MemFrac    float64       // default 0.90
	MemSustain time.Duration // default 10 * time.Minute
	CPUFrac    float64       // default 0.95
	CPUSustain time.Duration // default 15 * time.Minute
	LagSecs    int64         // default 900, immediate; inert while readings are nil
	ClearBy    float64       // hysteresis, default 0.05 (fractions); lag clears at LagSecs-300
	// GeoIPSustain is how long a geoip reason must hold before the rule
	// fires (geoip spec §10.4); it clears on the first reading of 0.
	GeoIPSustain time.Duration // default 30 * time.Minute
	// DiskETAHours is the disk forecast threshold: fire when the disk is
	// projected full within this many hours (fleet alerts spec §7.2). It
	// clears at 1.5x this, or when the trend shows no growth.
	DiskETAHours float64
	// DiskETAHold is how long the projection must stay under DiskETAHours
	// before the rule fires.
	DiskETAHold time.Duration // default 2 * time.Hour
	// RestartCount is how many restarts one unit may make inside the
	// reporter's window before that unit's restarts rule fires. It is a
	// count, not a fraction; see UnitRestarts for what clears it.
	RestartCount float64 // fire >, default 3
	// BackhaulShedCount is how many backhaul saturation refusals one tick
	// may count before backhaul_shed fires. A count, not a fraction.
	BackhaulShedCount float64 // fire >, default 10
	// BackhaulShedQuiet is how long backhaul_shed must see no refusals
	// before it clears, so bursts on alternate minutes do not flap.
	BackhaulShedQuiet time.Duration // default 3 * time.Minute
}

// DefaultRules are the thresholds shipped with the platform.
func DefaultRules() Rules {
	return Rules{
		DiskFrac:   0.90,
		MemFrac:    0.90,
		MemSustain: 10 * time.Minute,
		CPUFrac:    0.95,
		CPUSustain: 15 * time.Minute,
		LagSecs:    900,
		ClearBy:    0.05,
		// GeoIPSustain: geoip spec §10.4.
		GeoIPSustain: 30 * time.Minute,
		// Disk forecast: fleet alerts spec §7.2.
		DiskETAHours: 72,
		DiskETAHold:  2 * time.Hour,
		RestartCount: 3,
		// backhaul_shed (#1535): fixed, like the restart count.
		BackhaulShedCount: 10,
		BackhaulShedQuiet: 3 * time.Minute,
	}
}

// RulesFromEnv applies percent-integer overrides on top of DefaultRules:
// CARLOS_ALERT_DISK_PCT, CARLOS_ALERT_MEM_PCT, CARLOS_ALERT_CPU_PCT, plus
// CARLOS_ALERT_DISK_ETA_HOURS (a positive number of hours). An
// unset, unparsable, or out-of-range (0..100) value keeps the default —
// deliberately pure (no logging); a caller that wants to log a rejected
// override asks PctFrac the same question this does, since this package
// touches neither stderr nor the OS.
func RulesFromEnv(getenv func(string) string) Rules {
	r := DefaultRules()
	if v, ok := PctFrac(getenv("CARLOS_ALERT_DISK_PCT")); ok {
		r.DiskFrac = v
	}
	if v, ok := PctFrac(getenv("CARLOS_ALERT_MEM_PCT")); ok {
		r.MemFrac = v
	}
	if v, ok := PctFrac(getenv("CARLOS_ALERT_CPU_PCT")); ok {
		r.CPUFrac = v
	}
	if v, err := strconv.ParseFloat(getenv("CARLOS_ALERT_DISK_ETA_HOURS"), 64); err == nil && v > 0 && !math.IsInf(v, 0) {
		r.DiskETAHours = v
	}
	return r
}

// PctFrac converts one percent-integer override string ("95") to the
// fraction Rules holds (0.95), reporting ok=false for empty, unparsable, or
// out-of-range (0..100) input. Exported so the agent can LOG an override it
// set but this rejected without either duplicating the rule or dragging
// stderr into this package.
func PctFrac(s string) (float64, bool) {
	if s == "" {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 || n > 100 {
		return 0, false
	}
	return float64(n) / 100.0, true
}

// Observation is one tick's readings for a box. A nil field means "no
// data this tick" and is handled identically everywhere in Evaluate: the
// corresponding rule's state is left untouched (a firing alert stays
// firing, a quiet rule stays quiet, nothing is ever emitted for it).
type Observation struct {
	At       time.Time
	CPUFrac  *float64
	MemFrac  *float64
	DiskFrac *float64
	LagSecs  *int64
	// GeoIP is the box's geoip reason code (geoip spec §10.4): 0 none,
	// 1 stale, 2 expiring, 3 expired, 4 not loaded, 5 feed failing. nil on
	// a box whose edge has not published one.
	GeoIP *float64
	// DiskTrend is the box's disk forecast verdict (fleet alerts spec
	// §7.2), with DiskETAHours the hours to full when it is TrendGrowing.
	// nil on a tick with no forecast; TrendUnknown (too little history)
	// is treated the same: the rule's state is left alone.
	DiskTrend    *TrendVerdict
	DiskETAHours float64
	// EngineSilent is the engine_silent backstop on a console box (fleet
	// alerts spec §8): true when the console's alert engine has gone
	// silent, false when it has not. nil when the rule is unarmed. The
	// agent has already applied the 10 minute grace and staleness, so the
	// rule has no sustain here.
	EngineSilent *bool
	// Restarts is every watched unit's reading, keyed by unit name. nil is
	// "the reporter could not ask this tick" and leaves every restarts rule
	// as it was. A unit missing from a non-nil map is no longer loaded.
	Restarts map[string]UnitRestarts
	// Verify is the box's restore drill standing, read from its local copy
	// of its record (ReadVerify). nil is "no reading" and leaves every
	// verify rule as it was.
	Verify *VerifyReading
	// CrashCopies is each host with a database copy a crash left on the box
	// and how many crashes it stands for. nil is "no reading" and leaves
	// every ha_crash_copy rule as it was; empty is none.
	CrashCopies map[string]int
	// BackhaulSheds is how many hops the edge's backhaul refused since the
	// last tick (BackhaulShedsSince). nil is no reading and leaves the
	// backhaul_shed rule as it was.
	BackhaulSheds *float64
}

// UnitRestarts is one unit's restart reading.
type UnitRestarts struct {
	// Count is how many times the unit restarted inside the reporter's
	// window.
	Count float64
	// Settled says the reporter has watched this unit for a whole window in
	// which it neither restarted nor was restarted by hand. Only then is a
	// Count of 0 evidence that a loop is over.
	Settled bool
	// Down says systemd reports the unit failed, or between restarts. A unit
	// that stopped restarting because it gave up has not recovered. A unit
	// that is merely not running (a oneshot between runs, one an operator
	// stopped) is not down.
	Down bool
}

// restartsRule is the per-unit rule name: one unit's loop must not hide
// another's, so each watched unit fires and clears by itself.
const restartsRule = "restarts"

// RuleFor is the rule name for one subject of a per-subject rule, e.g.
// RuleFor("restarts", "carlos-relay.service").
func RuleFor(name, subject string) string { return name + "@" + subject }

// SplitRule undoes RuleFor: the rule's kind and what it is about. A rule
// with no subject ("disk") comes back with an empty one.
func SplitRule(rule string) (name, subject string) {
	name, subject, _ = strings.Cut(rule, "@")
	return name, subject
}

// RuleState is one rule's sustain/hysteresis bookkeeping. Since and FiredAt
// carry `omitempty`, but encoding/json's omitempty never treats a struct
// (time.Time is a struct) as empty regardless of its zero value — so a
// never-triggered RuleState does NOT drop these keys. It marshals as
// {"firing":false,"since":"0001-01-01T00:00:00Z","fired_at":"0001-01-01T00:00:00Z"},
// both fields always present. The round-trip is still lossless (the zero
// time reproduces exactly on Unmarshal), so this is a documentation note,
// not a bug: any consumer of this wire shape (the agent loop's persistence,
// the console watcher) must treat the zero time value itself — not key
// absence — as "never set". See TestRuleStateJSONRoundTrip.
type RuleState struct {
	Firing  bool      `json:"firing"`
	Since   time.Time `json:"since,omitempty"`    // continuously-above-threshold since (sustain tracking)
	FiredAt time.Time `json:"fired_at,omitempty"` // set on fire, cleared on clear
	Value   float64   `json:"value,omitempty"`    // reading at last transition
}

// AlertState is the JSON persisted to disk by the agent loop and published
// to alerts/boxes/<box>.json (see AlertKey), and read back by the console
// watcher that diffs Rules[...].Firing across polls.
type AlertState struct {
	V         int                  `json:"v"` // 1
	Box       string               `json:"box"`
	UpdatedAt time.Time            `json:"updated_at"`
	Rules     map[string]RuleState `json:"rules"` // "disk","mem","cpu","lag","geoip","disk_eta","engine_silent","verify_coverage","backhaul_shed"; "restarts@<unit>" per unit; "verify_failed@<host>", "verify_unverified@<host>", "verify_snapshot@<host>" per host
}

// Event is emitted on a firing or clearing transition — never on every
// tick, and never for a nil reading.
type Event struct {
	Rule   string  `json:"rule"`
	Firing bool    `json:"firing"` // true=fired, false=cleared
	Value  float64 `json:"value"`
	Box    string  `json:"box"`
	// Where is what a disk event measured, when the box says ("/data",
	// "/data inodes", "/run", "/run inodes"): a demo box's disk rule reads
	// several filesystems, and its message names the one it read. Evaluate
	// never sets it.
	Where string `json:"where,omitempty"`
}

// AlertKey is the bucket key an AlertState for box is stored/published
// under.
func AlertKey(box string) string {
	return "alerts/boxes/" + box + ".json"
}

// Evaluate advances AlertState by one Observation and returns the new
// state plus any fire/clear transitions as Events.
//
// Evaluate never mutates st: it builds a fresh Rules map (copying each
// RuleState by value — RuleState holds no pointers or slices, so the copy
// is a true deep copy) and returns that in the new AlertState. Callers
// comparing old vs new state across the call — the console watcher this
// feeds diffs Rules[...].Firing on exactly that assumption — see two
// independent maps, never the same one mutated in place.
//
// Semantics, per rule ("disk", "mem", "cpu", "lag"; disk_eta follows its
// own verdict-based variant, see evalETA below):
//   - nil reading: that rule's state is left exactly as-is. No data never
//     fires and never clears — clearing needs evidence.
//   - Not firing, reading > threshold: Since is set if it was zero; the
//     rule fires (emitting an Event) once obs.At.Sub(Since) >= sustain
//     (immediate rules use sustain 0, so they fire the same tick Since is
//     set). A reading back at-or-below threshold before sustain elapses
//     resets Since to zero — the sustain window must be continuous.
//   - Firing, reading < threshold-ClearBy: the rule clears (emitting an
//     Event) and Since/FiredAt are zeroed.
//   - Firing, reading in [threshold-ClearBy, threshold] (or still above
//     threshold): stays firing — this is the hysteresis band, and it is
//     deliberately wider than just "below threshold" so a reading
//     oscillating right at the line doesn't flap.
func Evaluate(r Rules, st AlertState, obs Observation) (AlertState, []Event) {
	out := AlertState{
		V:         st.V,
		Box:       st.Box,
		UpdatedAt: obs.At,
		Rules:     make(map[string]RuleState, len(st.Rules)),
	}
	for name, rs := range st.Rules {
		out.Rules[name] = rs
	}

	var events []Event
	emit := func(name string, firing bool, value float64) {
		events = append(events, Event{Rule: name, Firing: firing, Value: value, Box: st.Box})
	}

	evalFrac := func(name string, reading *float64, threshold float64, sustain time.Duration) {
		if reading == nil {
			return
		}
		val := *reading
		cur := out.Rules[name]
		clearLine := threshold - r.ClearBy

		if cur.Firing {
			if val < clearLine {
				cur.Firing = false
				cur.Since = time.Time{}
				cur.FiredAt = time.Time{}
				cur.Value = val
				out.Rules[name] = cur
				emit(name, false, val)
			}
			return
		}

		if val > threshold {
			if cur.Since.IsZero() {
				cur.Since = obs.At
			}
			if obs.At.Sub(cur.Since) >= sustain {
				cur.Firing = true
				cur.FiredAt = obs.At
				cur.Value = val
				out.Rules[name] = cur
				emit(name, true, val)
				return
			}
			out.Rules[name] = cur
			return
		}

		if !cur.Since.IsZero() {
			cur.Since = time.Time{}
			out.Rules[name] = cur
		}
	}

	evalLagSecs := func(name string, reading *int64, threshold int64, clearBy int64, sustain time.Duration) {
		if reading == nil {
			return
		}
		val := float64(*reading)
		cur := out.Rules[name]
		clearLine := float64(threshold - clearBy)
		thresholdF := float64(threshold)

		if cur.Firing {
			if val < clearLine {
				cur.Firing = false
				cur.Since = time.Time{}
				cur.FiredAt = time.Time{}
				cur.Value = val
				out.Rules[name] = cur
				emit(name, false, val)
			}
			return
		}

		if val > thresholdF {
			if cur.Since.IsZero() {
				cur.Since = obs.At
			}
			if obs.At.Sub(cur.Since) >= sustain {
				cur.Firing = true
				cur.FiredAt = obs.At
				cur.Value = val
				out.Rules[name] = cur
				emit(name, true, val)
				return
			}
			out.Rules[name] = cur
			return
		}

		if !cur.Since.IsZero() {
			cur.Since = time.Time{}
			out.Rules[name] = cur
		}
	}

	// evalETA is the forecast rule: it fires when the projected hours to
	// full are at or under threshold and have stayed so for hold, and
	// clears when the projection passes 1.5x threshold or the trend shows
	// no growth (a deletion clears it). A nil or unknown verdict leaves the
	// state untouched, like a nil reading. Value is the ETA in hours, 0 on a
	// no-growth clear: an infinite ETA is never stored, it would not
	// serialize. Spec §7.2.
	evalETA := func(name string, verdict *TrendVerdict, eta float64, threshold float64, hold time.Duration) {
		if verdict == nil || *verdict == TrendUnknown {
			return
		}
		cur := out.Rules[name]
		noGrowth := *verdict == TrendNoGrowth
		if noGrowth {
			eta = 0
		}

		if cur.Firing {
			if noGrowth || eta > threshold*1.5 {
				cur.Firing = false
				cur.Since = time.Time{}
				cur.FiredAt = time.Time{}
				cur.Value = eta
				out.Rules[name] = cur
				emit(name, false, eta)
			}
			return
		}

		if !noGrowth && eta <= threshold {
			if cur.Since.IsZero() {
				cur.Since = obs.At
			}
			if obs.At.Sub(cur.Since) >= hold {
				cur.Firing = true
				cur.FiredAt = obs.At
				cur.Value = eta
				out.Rules[name] = cur
				emit(name, true, eta)
				return
			}
			out.Rules[name] = cur
			return
		}

		if !cur.Since.IsZero() {
			cur.Since = time.Time{}
			out.Rules[name] = cur
		}
	}

	evalFrac("disk", obs.DiskFrac, r.DiskFrac, 0)
	evalFrac("mem", obs.MemFrac, r.MemFrac, r.MemSustain)
	evalFrac("cpu", obs.CPUFrac, r.CPUFrac, r.CPUSustain)
	evalLagSecs("lag", obs.LagSecs, r.LagSecs, 300, 0)
	// geoip: a reason code against 0.5, so any reason fires after the
	// sustain and a reading of 0 clears (geoip spec §10.4).
	evalFrac("geoip", obs.GeoIP, 0.5, r.GeoIPSustain)
	// A reason that changes WHILE firing (expiring becomes expired) is a
	// new firing event with the new code: the alert stays up, its sustain
	// is not restarted, and the operator is told what it now means (code
	// review R2-5).
	if obs.GeoIP != nil {
		if cur := out.Rules["geoip"]; cur.Firing && *obs.GeoIP > 0.5 && cur.Value != *obs.GeoIP {
			cur.Value = *obs.GeoIP
			out.Rules["geoip"] = cur
			emit("geoip", true, *obs.GeoIP)
		}
	}

	evalETA("disk_eta", obs.DiskTrend, obs.DiskETAHours, r.DiskETAHours, r.DiskETAHold)

	// engine_silent fires on the first silent reading and clears on the
	// first fresh one. Value is 1 firing, 0 clear. Like every rule, only a
	// transition writes the key, so an unarmed box (nil every tick) never
	// has one. Unlike the others, nil is not "no data": it is a rule that is
	// no longer armed (the env was removed, or the agent now runs as root),
	// so a fire left over from when it was armed clears once and its key
	// goes. Otherwise nothing would ever clear it.
	if obs.EngineSilent == nil {
		if cur, ok := out.Rules["engine_silent"]; ok && cur.Firing {
			delete(out.Rules, "engine_silent")
			emit("engine_silent", false, 0)
		}
	} else if cur := out.Rules["engine_silent"]; cur.Firing != *obs.EngineSilent {
		if *obs.EngineSilent {
			out.Rules["engine_silent"] = RuleState{Firing: true, Since: obs.At, FiredAt: obs.At, Value: 1}
		} else {
			out.Rules["engine_silent"] = RuleState{Value: 0}
		}
		emit("engine_silent", *obs.EngineSilent, out.Rules["engine_silent"].Value)
	}

	// restarts, one rule per unit: a count inside a window the reporter
	// keeps, so there is no sustain here. A unit fires above RestartCount. It
	// clears when the reporter has seen it quiet for a whole window and it is
	// not down, or when it is no longer loaded: a unit that has merely slowed
	// down (systemd backs its restarts off), or stopped because it gave up,
	// has not recovered.
	if obs.Restarts != nil {
		// A cleared rule stays in the map as a quiet RuleState rather than
		// being deleted: the console learns of a clear by reading firing
		// false, and a key that vanished would leave it believing the alert
		// is still up. The set of platform units is small and fixed.
		var changed []Event
		for unit, u := range obs.Restarts {
			rule := RuleFor(restartsRule, unit)
			cur := out.Rules[rule]
			switch {
			case !cur.Firing && u.Count > r.RestartCount:
				out.Rules[rule] = RuleState{Firing: true, Since: obs.At, FiredAt: obs.At, Value: u.Count}
				changed = append(changed, Event{Rule: rule, Firing: true, Value: u.Count, Box: st.Box})
			case cur.Firing && u.Count == 0 && u.Settled && !u.Down:
				out.Rules[rule] = RuleState{}
				changed = append(changed, Event{Rule: rule, Firing: false, Box: st.Box})
			}
		}
		for rule, cur := range out.Rules {
			name, unit := SplitRule(rule)
			if name != restartsRule || unit == "" || !cur.Firing {
				continue
			}
			if _, loaded := obs.Restarts[unit]; !loaded {
				out.Rules[rule] = RuleState{}
				changed = append(changed, Event{Rule: rule, Firing: false, Box: st.Box})
			}
		}
		// Map order is random; the events of one tick are not.
		sort.Slice(changed, func(i, j int) bool { return changed[i].Rule < changed[j].Rule })
		events = append(events, changed...)
	}

	if obs.Verify != nil {
		events = append(events, evalVerify(out.Rules, obs.Verify, obs.At, st.Box)...)
	}

	if obs.CrashCopies != nil {
		events = append(events, evalCrashCopies(out.Rules, obs.CrashCopies, obs.At, st.Box)...)
	}

	// backhaul_shed: a count over the last tick, so no sustain. It fires
	// above BackhaulShedCount. While it is firing, Since is the last tick
	// that counted any refusal, and it clears once BackhaulShedQuiet has
	// passed since then with none (three one-minute ticks by default), so a
	// box still refusing a few, or refusing in bursts, keeps it up.
	if obs.BackhaulSheds != nil {
		val := *obs.BackhaulSheds
		cur := out.Rules[BackhaulShedRule]
		switch {
		case !cur.Firing && val > r.BackhaulShedCount:
			out.Rules[BackhaulShedRule] = RuleState{Firing: true, Since: obs.At, FiredAt: obs.At, Value: val}
			emit(BackhaulShedRule, true, val)
		case cur.Firing && val > 0:
			// Value stays the reading that fired, as every other rule's
			// does between transitions (RuleState.Value).
			cur.Since = obs.At
			out.Rules[BackhaulShedRule] = cur
		case cur.Firing && obs.At.Sub(cur.Since) >= r.BackhaulShedQuiet:
			out.Rules[BackhaulShedRule] = RuleState{}
			emit(BackhaulShedRule, false, 0)
		}
	}

	return out, events
}
