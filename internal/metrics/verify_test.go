package metrics

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/dbverify"
)

// writeVerify writes rec where the drill writes its local copy and reads it
// back the way the agent does.
func writeVerify(t *testing.T, rec *dbverify.Record, now time.Time) *VerifyReading {
	t.Helper()
	path := filepath.Join(t.TempDir(), "verify.json")
	body, err := dbverify.MarshalFitted(rec, dbverify.LocalMax)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	v, err := ReadVerify(path, now)
	if err != nil || v == nil {
		t.Fatalf("ReadVerify = %+v, %v", v, err)
	}
	return v
}

// Each verify rule fires and clears on its own, one rule per host for
// failed and unverified. A nil reading changes nothing, a host that leaves
// the record clears, and its quiet key goes on a later tick.
func TestEvaluateVerifyRules(t *testing.T) {
	r := DefaultRules()
	t0 := time.Date(2026, 11, 11, 3, 0, 0, 0, time.UTC)
	failed, unverified := RuleFor("verify_failed", "shop"), RuleFor("verify_unverified", "blog")
	st := AlertState{V: 1, Box: "b"}

	st, ev := Evaluate(r, st, Observation{At: t0})
	if len(ev) != 0 || len(st.Rules) != 0 {
		t.Fatalf("no reading fired: %v %+v", ev, st.Rules)
	}

	st, ev = Evaluate(r, st, Observation{At: t0, Verify: &VerifyReading{
		Box: "b", Hosts: []string{"blog", "shop"}, Failed: []string{"shop"},
		UnverifiedStreak: map[string]int{"blog": 2}, UnverifiedReason: map[string]string{"blog": "plan_moved"},
	}})
	if len(ev) != 1 || ev[0] != (Event{Rule: failed, Firing: true, Value: 1, Box: "b"}) {
		t.Fatalf("failed host: %+v", ev)
	}
	if rs := st.Rules[failed]; !rs.Firing || !rs.FiredAt.Equal(t0) {
		t.Fatalf("state after firing: %+v", rs)
	}

	// The third unverified run fires, its value naming the reason.
	moved := alerting.VerifyReasonValue("plan_moved")
	st, ev = Evaluate(r, st, Observation{At: t0.Add(24 * time.Hour), Verify: &VerifyReading{
		Box: "b", Hosts: []string{"blog", "shop"}, Failed: []string{"shop"},
		UnverifiedStreak: map[string]int{"blog": 3}, UnverifiedReason: map[string]string{"blog": "plan_moved"},
	}})
	if len(ev) != 1 || ev[0] != (Event{Rule: unverified, Firing: true, Value: moved, Box: "b"}) {
		t.Fatalf("third unverified run: %+v", ev)
	}
	if l, ok := alerting.VerifyReasonLabel(st.Rules[unverified].Value); !ok || l != "the copy was tidied up while the test was starting, on both tries" {
		t.Fatalf("reason label = %q %v", l, ok)
	}

	// A new reason while firing keeps the alert up, and is an event with
	// the new value so the state carrying it is published; the alert's
	// FiredAt stays. The same reason the next night is no event.
	movingVal := alerting.VerifyReasonValue("moving")
	reading := &VerifyReading{
		Box: "b", Hosts: []string{"blog", "shop"}, Failed: []string{"shop"},
		UnverifiedStreak: map[string]int{"blog": 4}, UnverifiedReason: map[string]string{"blog": "moving"},
	}
	st, ev = Evaluate(r, st, Observation{At: t0.Add(48 * time.Hour), Verify: reading})
	if len(ev) != 1 || ev[0] != (Event{Rule: unverified, Firing: true, Value: movingVal, Box: "b"}) {
		t.Fatalf("reason changed while firing: %+v", ev)
	}
	if rs := st.Rules[unverified]; !rs.Firing || rs.Value != movingVal || !rs.FiredAt.Equal(t0.Add(24*time.Hour)) {
		t.Fatalf("state after the reason changed: %+v", rs)
	}
	st, ev = Evaluate(r, st, Observation{At: t0.Add(48*time.Hour + time.Minute), Verify: reading})
	if len(ev) != 0 {
		t.Fatalf("same reason again: %+v", ev)
	}

	// No reading: both stay up.
	st, ev = Evaluate(r, st, Observation{At: t0.Add(49 * time.Hour)})
	if len(ev) != 0 || !st.Rules[failed].Firing || !st.Rules[unverified].Firing {
		t.Fatalf("a nil reading changed the rules: %v %+v", ev, st.Rules)
	}

	// shop passes, blog leaves the box: both clear, and the keys stay quiet
	// so the console reads the clears.
	st, ev = Evaluate(r, st, Observation{At: t0.Add(72 * time.Hour), Verify: &VerifyReading{
		Box: "b", Hosts: []string{"shop"},
	}})
	want := []Event{{Rule: failed, Firing: false, Box: "b"}, {Rule: unverified, Firing: false, Box: "b"}}
	if !reflect.DeepEqual(ev, want) {
		t.Fatalf("clears = %+v, want %+v", ev, want)
	}
	for _, rule := range []string{failed, unverified} {
		if rs, kept := st.Rules[rule]; !kept || rs.Firing {
			t.Fatalf("%s after clearing: %+v (kept %v)", rule, rs, kept)
		}
	}
	// A tick later, blog's quiet key goes (it is no longer on the box);
	// shop's stays, since shop is.
	st, ev = Evaluate(r, st, Observation{At: t0.Add(73 * time.Hour), Verify: &VerifyReading{Box: "b", Hosts: []string{"shop"}}})
	if len(ev) != 0 {
		t.Fatalf("a quiet tick emitted: %v", ev)
	}
	if _, kept := st.Rules[unverified]; kept {
		t.Fatalf("a departed host's quiet key stayed: %+v", st.Rules)
	}
	if _, kept := st.Rules[failed]; !kept {
		t.Fatalf("a present host's quiet key went: %+v", st.Rules)
	}
}

// verify_snapshot fires while the record says that a host's full copy is too
// old, also where the record had to be cut to what the rules need, and for that
// host alone.
func TestVerifySnapshotRule(t *testing.T) {
	now := time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC)
	rule := RuleFor("verify_snapshot", "shop")
	for _, hosts := range []int{1, 7000} {
		rec := &dbverify.Record{V: 2, Box: "b", Hosts: map[string]dbverify.Verdict{}}
		for i := range hosts {
			rec.Hosts[fmt.Sprintf("other-%04d", i)] = dbverify.Verdict{Result: dbverify.ResultPassed, LastDecidedAt: now, Prefix: strings.Repeat("p", 200)}
		}
		st := AlertState{V: 1, Box: "b"}
		for _, step := range []struct {
			result string
			old    bool
			events int
		}{{dbverify.ResultPassed, false, 0}, {dbverify.ResultPassed, true, 1}, {dbverify.ResultUnverified, true, 0}, {dbverify.ResultPassed, false, 1}} {
			rec.Hosts["shop"] = dbverify.Verdict{Result: step.result, LastDecidedAt: now, SnapshotOld: step.old}
			var ev []Event
			st, ev = Evaluate(DefaultRules(), st, Observation{At: now, Verify: writeVerify(t, rec, now)})
			if len(ev) != step.events || step.events > 0 && ev[0].Rule != rule || st.Rules[rule].Firing != step.old {
				t.Errorf("%d other hosts, %+v: events %+v, rule %+v", hosts, step, ev, st.Rules[rule])
			}
		}
	}
}

// The coverage rule is one per box: it fires while any host is behind and
// clears when none is.
func TestEvaluateVerifyCoverage(t *testing.T) {
	r := DefaultRules()
	t0 := time.Date(2026, 11, 11, 3, 0, 0, 0, time.UTC)
	st := AlertState{V: 1, Box: "b"}
	st, ev := Evaluate(r, st, Observation{At: t0, Verify: &VerifyReading{Box: "b", Hosts: []string{"a", "c"}, Behind: []string{"a", "c"}}})
	if len(ev) != 1 || ev[0] != (Event{Rule: "verify_coverage", Firing: true, Value: 2, Box: "b"}) {
		t.Fatalf("behind: %+v", ev)
	}
	// The count follows the hosts behind while it fires (Astra P3): the
	// alert stays up, and the event publishes the new number.
	st, ev = Evaluate(r, st, Observation{At: t0.Add(time.Hour), Verify: &VerifyReading{Box: "b", Hosts: []string{"a", "c"}, Behind: []string{"c"}}})
	if len(ev) != 1 || ev[0] != (Event{Rule: "verify_coverage", Firing: true, Value: 1, Box: "b"}) || !st.Rules["verify_coverage"].Firing {
		t.Fatalf("one host still behind: %v %+v", ev, st.Rules)
	}
	if rs := st.Rules["verify_coverage"]; rs.Value != 1 || !rs.FiredAt.Equal(t0) {
		t.Fatalf("a recount moved the firing itself: %+v", rs)
	}
	st, ev = Evaluate(r, st, Observation{At: t0.Add(90 * time.Minute), Verify: &VerifyReading{Box: "b", Hosts: []string{"a", "c"}, Behind: []string{"c"}}})
	if len(ev) != 0 {
		t.Fatalf("an unchanged count: %+v", ev)
	}
	st, ev = Evaluate(r, st, Observation{At: t0.Add(2 * time.Hour)})
	if len(ev) != 0 || !st.Rules["verify_coverage"].Firing {
		t.Fatalf("a nil reading changed the rule: %v", ev)
	}
	st, ev = Evaluate(r, st, Observation{At: t0.Add(3 * time.Hour), Verify: &VerifyReading{Box: "b", Hosts: []string{"a", "c"}}})
	if len(ev) != 1 || ev[0] != (Event{Rule: "verify_coverage", Firing: false, Box: "b"}) {
		t.Fatalf("caught up: %+v", ev)
	}
	if rs, kept := st.Rules["verify_coverage"]; !kept || rs.Firing {
		t.Fatalf("after clearing: %+v (kept %v)", rs, kept)
	}
}

// The streak comes from the record as dbverify.Merge keeps it: not_reached
// (and no_record) runs hold it, so a host the run never
// reaches never fires verify_unverified, however many nights it goes on;
// only runs that tried and could not decide count.
func TestEvaluateVerifyNotReachedNeverCounts(t *testing.T) {
	r := DefaultRules()
	t0 := time.Date(2026, 11, 11, 3, 0, 0, 0, time.UTC)
	fleet := []string{"idle", "flaky"}
	var rec *dbverify.Record
	st := AlertState{V: 1, Box: "b"}
	night := func(i int, flaky string) []Event {
		at := t0.Add(time.Duration(i) * 24 * time.Hour)
		rec = dbverify.Merge(rec, "b", at, fleet, map[string]dbverify.Verdict{
			"idle":  {Result: dbverify.ResultUnverified, Reason: dbverify.ReasonNotReached},
			"flaky": {Result: dbverify.ResultUnverified, Reason: flaky},
		})
		var ev []Event
		st, ev = Evaluate(r, st, Observation{At: at, Verify: writeVerify(t, rec, at)})
		return ev
	}
	for i, reason := range []string{"plan_moved", dbverify.ReasonNotReached, "plan_moved", dbverify.ReasonNoRecord, dbverify.ReasonNotReached} {
		if ev := night(i, reason); len(ev) != 0 {
			t.Fatalf("night %d (%s): %+v, want nothing (flaky's streak is 2 at most)", i, reason, ev)
		}
	}
	ev := night(5, "record_changed")
	if len(ev) != 1 || ev[0].Rule != RuleFor("verify_unverified", "flaky") || !ev[0].Firing ||
		ev[0].Value != alerting.VerifyReasonValue("record_changed") {
		t.Fatalf("third counted night: %+v", ev)
	}
	if _, ok := st.Rules[RuleFor("verify_unverified", "idle")]; ok {
		t.Fatalf("a never-reached host has a streak rule: %+v", st.Rules)
	}
}

// A host is behind when its last decided verdict, or its first sighting if
// it has never been decided, is more than 7 days old. Exactly 7 days is not
// behind.
func TestReadVerifyBehind(t *testing.T) {
	now := time.Date(2026, 11, 11, 3, 0, 0, 0, time.UTC)
	week := 7 * 24 * time.Hour
	rec := &dbverify.Record{V: 2, Box: "b", CheckedAt: now, Hosts: map[string]dbverify.Verdict{
		"at-boundary":   {Result: dbverify.ResultPassed, LastDecidedAt: now.Add(-week), FirstSeen: now.Add(-30 * week)},
		"past-boundary": {Result: dbverify.ResultPassed, LastDecidedAt: now.Add(-week - time.Second), FirstSeen: now.Add(-30 * week)},
		// Decided long ago, unverified since: behind, by its decision.
		"held": {Result: dbverify.ResultUnverified, Reason: dbverify.ReasonNotReached, LastDecidedAt: now.Add(-2 * week),
			FirstSeen: now.Add(-3 * week), UnverifiedRuns: 1},
		"new-never":   {Result: dbverify.ResultUnverified, Reason: dbverify.ReasonNotReached, FirstSeen: now.Add(-week)},
		"old-never":   {Result: dbverify.ResultUnverified, Reason: "moving", FirstSeen: now.Add(-week - time.Hour), UnverifiedRuns: 4},
		"failed-host": {Result: dbverify.ResultFailed, Reason: "restore_error", LastDecidedAt: now, FirstSeen: now},
		// No record of any family: it can never be decided, so it is never
		// behind (Fable P2-2), however old.
		"orphan": {Result: dbverify.ResultUnverified, Reason: dbverify.ReasonNoRecord, FirstSeen: now.Add(-30 * week),
			LastDecidedAt: now.Add(-20 * week)},
		// A result this version does not know is never read as fine.
		"odd-host": {Result: "exploded", LastDecidedAt: now, FirstSeen: now},
	}}
	v := writeVerify(t, rec, now)
	want := &VerifyReading{
		Box:              "b",
		Hosts:            []string{"at-boundary", "failed-host", "held", "new-never", "odd-host", "old-never", "orphan", "past-boundary"},
		Failed:           []string{"failed-host", "odd-host"},
		UnverifiedStreak: map[string]int{"held": 1, "new-never": 0, "old-never": 4, "orphan": 0},
		UnverifiedReason: map[string]string{"held": "not_reached", "new-never": "not_reached", "old-never": "moving", "orphan": "no_record"},
		Behind:           []string{"held", "old-never", "past-boundary"},
	}
	if !reflect.DeepEqual(v, want) {
		t.Fatalf("ReadVerify =\n %+v\nwant\n %+v", v, want)
	}
}

// No local copy is no reading, not an error: a box that has never drilled
// raises nothing. A copy that does not parse is an error, and no reading.
func TestReadVerifyMissingAndBroken(t *testing.T) {
	dir := t.TempDir()
	if v, err := ReadVerify(filepath.Join(dir, "verify.json"), time.Now()); v != nil || err != nil {
		t.Fatalf("missing = %+v, %v", v, err)
	}
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if v, err := ReadVerify(bad, time.Now()); v != nil || err == nil {
		t.Fatalf("broken = %+v, %v", v, err)
	}
	other := filepath.Join(dir, "v9.json")
	if err := os.WriteFile(other, []byte(`{"v":9,"box":"b","hosts":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if v, err := ReadVerify(other, time.Now()); v != nil || err == nil {
		t.Fatalf("unknown version = %+v, %v", v, err)
	}
}

// TestReadVerifyIgnoresLeftOut: a host the drill left out for having no
// database is recorded under left_out, which the rules do not read: it is
// in no list, has no streak and is never behind. The field is additive
// (the record stays v 2), so the reading of the hosts is unchanged.
func TestReadVerifyIgnoresLeftOut(t *testing.T) {
	now := time.Date(2026, 11, 20, 3, 0, 0, 0, time.UTC)
	long := now.Add(-30 * 24 * time.Hour)
	rec := &dbverify.Record{V: 2, Box: "b", CheckedAt: now,
		Hosts: map[string]dbverify.Verdict{
			"a.example.com": {Result: dbverify.ResultPassed, FirstSeen: long, LastDecidedAt: now},
		},
		LeftOut: map[string]dbverify.LeftOut{"site.example.com": {At: long, Incarnation: "s1"}}}
	v := writeVerify(t, rec, now)
	if !reflect.DeepEqual(v.Hosts, []string{"a.example.com"}) || len(v.UnverifiedStreak) != 0 || len(v.Behind) != 0 || len(v.Failed) != 0 {
		t.Fatalf("reading %+v, want a.example.com alone, nothing behind", v)
	}
}
