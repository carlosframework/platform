package metrics

import (
	"testing"
	"time"
)

// The backhaul_shed rule (#1535): fires when more than BackhaulShedCount
// saturation refusals were counted in the last tick, holds while any are,
// and clears after three quiet minutes. nil is no reading and leaves it
// alone.
func TestEvaluateBackhaulShed(t *testing.T) {
	r := DefaultRules()
	if r.BackhaulShedCount != 10 || r.BackhaulShedQuiet != 3*time.Minute {
		t.Fatalf("defaults %v, %v, want 10 and 3m", r.BackhaulShedCount, r.BackhaulShedQuiet)
	}
	st := AlertState{V: 1, Box: "box-a", Rules: map[string]RuleState{}}
	at := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	step := func(v *float64) []Event {
		t.Helper()
		at = at.Add(time.Minute)
		var evs []Event
		st, evs = Evaluate(r, st, Observation{At: at, BackhaulSheds: v})
		return evs
	}
	f := func(v float64) *float64 { return &v }
	firing := func() bool { return st.Rules[BackhaulShedRule].Firing }

	if evs := step(f(10)); len(evs) != 0 || firing() {
		t.Fatalf("10 sheds (at the line) = %+v, want quiet", evs)
	}
	evs := step(f(11))
	if len(evs) != 1 || evs[0].Rule != BackhaulShedRule || !evs[0].Firing || evs[0].Value != 11 || evs[0].Box != "box-a" {
		t.Fatalf("11 sheds = %+v, want one fire with value 11", evs)
	}
	if evs := step(nil); len(evs) != 0 || !firing() {
		t.Fatalf("nil while firing = %+v, want held", evs)
	}
	// Bursts on alternate minutes never clear it.
	for i, v := range []float64{5, 0, 0, 1, 0, 0, 30, 0, 0} {
		if evs := step(f(v)); len(evs) != 0 || !firing() {
			t.Fatalf("tick %d (%v sheds) while firing = %+v, want held: no three quiet minutes yet", i, v, evs)
		}
	}
	evs = step(f(0))
	if len(evs) != 1 || evs[0].Firing || evs[0].Value != 0 {
		t.Fatalf("third quiet minute = %+v, want one clear", evs)
	}
	if rs, ok := st.Rules[BackhaulShedRule]; !ok || rs.Firing {
		t.Fatalf("cleared state = %+v (present %v), want a quiet entry", rs, ok)
	}
	if evs := step(f(0)); len(evs) != 0 {
		t.Fatalf("0 sheds while quiet = %+v, want nothing", evs)
	}
	// A nil tick inside the quiet run neither clears nor resets it.
	step(f(20))
	step(f(0))
	step(nil)
	if evs := step(f(0)); len(evs) != 1 || evs[0].Firing {
		t.Fatalf("three minutes after the last shed, across a nil tick = %+v, want the clear", evs)
	}
}

func TestBackhaulShedsSince(t *testing.T) {
	s := func(req, str, fair uint64) *BackhaulShedSample {
		return &BackhaulShedSample{Requests: req, Streams: str, FairShare: fair}
	}
	for _, tc := range []struct {
		name      string
		prev, cur *BackhaulShedSample
		want      *float64
	}{
		{"no reading", s(1, 1, 1), nil, nil},
		{"first reading counts from the edge's start", nil, s(2, 3, 4), ptr(5)},
		{"delta", s(2, 3, 4), s(5, 4, 10), ptr(4)},
		{"fair-share refusals do not count", s(2, 3, 4), s(2, 3, 90), ptr(0)},
		{"observe counts do not fire", nil, &BackhaulShedSample{ByBox: map[string]BackhaulDestination{
			"box-a": {Requests: BackhaulPoolCounts{WouldRefuse: 100}, Streams: BackhaulPoolCounts{WouldRefuse: 25}},
		}}, ptr(0)},
		{"crawler-lane counts do not fire", nil, &BackhaulShedSample{ByBox: map[string]BackhaulDestination{
			"box-a": {Requests: BackhaulPoolCounts{CrawlerLane: 100, CrawlerLaneWouldRefuse: 100}},
		}}, ptr(0)},
		{"none", s(2, 3, 4), s(2, 3, 4), ptr(0)},
		{"a counter went back: a new edge, counted from zero", s(50, 0, 0), s(3, 1, 7), ptr(4)},
	} {
		got := BackhaulShedsSince(tc.prev, tc.cur)
		if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, deref(got), deref(tc.want))
		}
	}
}

func ptr(v float64) *float64 { return &v }

func deref(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}
