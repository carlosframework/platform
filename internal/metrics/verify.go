package metrics

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/boxself"
	"github.com/carlosframework/platform/internal/dbverify"
)

// The restore drill's rules (member backups slice 2a). verify_failed,
// verify_unverified and verify_snapshot are per host, like restarts; verify_coverage is one per
// box.
const (
	verifyFailedRule     = "verify_failed"
	verifyUnverifiedRule = "verify_unverified"
	verifySnapshotRule   = "verify_snapshot"
	verifyCoverageRule   = "verify_coverage"
)

// VerifyUnverifiedRuns is how many unverified runs in a row fire a host's
// verify_unverified rule. The record's streak already leaves out the runs
// that tried nothing (not_reached, no_record).
const VerifyUnverifiedRuns = 3

// VerifyBehindAfter is how old a host's last decided verdict (passed or
// failed), or its first sighting if it has none, may be before the box's
// verify_coverage rule fires. A host whose latest verdict is no_record is
// never behind: with no record of any family to bind a test to, it can
// never be decided, so counting it would keep the rule up for good.
const VerifyBehindAfter = 7 * 24 * time.Hour

// VerifyReading is one box's restore drill standing as the alert rules read
// it, from the box's local copy of its record.
type VerifyReading struct {
	// Box is the record's box reference.
	Box string
	// Hosts is every host in the record, sorted.
	Hosts []string
	// Failed is the hosts whose latest verdict is failed, or a result this
	// version does not know (never read as fine), sorted.
	Failed []string
	// UnverifiedStreak and UnverifiedReason are each unverified host's
	// streak (dbverify.Verdict.UnverifiedRuns) and its latest reason code.
	UnverifiedStreak map[string]int
	UnverifiedReason map[string]string
	// OldSnapshot is the hosts with dbverify.Verdict.SnapshotOld, sorted.
	OldSnapshot []string
	// Behind is the hosts past VerifyBehindAfter, sorted, never a no_record
	// one.
	Behind []string
}

// ReadVerify reads the record at path (the drill's local copy,
// dbverify.LocalPath) as it stands at now. A missing file is no reading and
// no error: a box that has never drilled raises nothing. A file that does
// not parse, or is a record version this does not know, is an error and no
// reading, so the rules hold.
func ReadVerify(path string, now time.Time) (*VerifyReading, error) {
	// No symlink followed, a regular file only, at most LocalMax bytes:
	// the agent reads what the drill wrote and nothing it was pointed at.
	body, err := boxself.ReadFile(path, dbverify.LocalMax)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rec dbverify.Record
	if err := json.Unmarshal(body, &rec); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if rec.V != 2 {
		return nil, fmt.Errorf("%s: record version %d, want 2", path, rec.V)
	}
	v := &VerifyReading{Box: rec.Box, UnverifiedStreak: map[string]int{}, UnverifiedReason: map[string]string{}}
	for host, vd := range rec.Hosts {
		v.Hosts = append(v.Hosts, host)
		switch {
		case vd.Unverified():
			v.UnverifiedStreak[host] = vd.UnverifiedRuns
			v.UnverifiedReason[host] = vd.Reason
		case !vd.OK():
			v.Failed = append(v.Failed, host)
		}
		if vd.SnapshotOld {
			v.OldSnapshot = append(v.OldSnapshot, host)
		}
		since := vd.LastDecidedAt
		if since.IsZero() {
			since = vd.FirstSeen
		}
		undecidable := vd.Unverified() && vd.Reason == dbverify.ReasonNoRecord
		if !undecidable && !since.IsZero() && now.Sub(since) > VerifyBehindAfter {
			v.Behind = append(v.Behind, host)
		}
	}
	sort.Strings(v.Hosts)
	sort.Strings(v.Failed)
	sort.Strings(v.OldSnapshot)
	sort.Strings(v.Behind)
	return v, nil
}

// evalVerify advances the verify rules in rules (Evaluate's fresh map) by
// one reading and returns their transitions, sorted by rule.
//
// verify_failed@<host> fires while the host's latest verdict is failed, and
// verify_unverified@<host> while its streak is VerifyUnverifiedRuns or more,
// and verify_snapshot@<host> while its full copy is too old
// (dbverify.Verdict.SnapshotOld); each clears when that stops, or when the
// host leaves the record. A cleared
// rule stays as a quiet key, as restarts' do, so the console reads the
// clear. Unlike a box's units, hosts come and go, so a quiet key whose host
// has left the record is dropped on a later tick, after its clear went out.
// verify_unverified's value is its reason (alerting.VerifyReasonValue). A
// reason that changes while it fires is a firing event with the new value,
// as geoip's is: an event is what publishes the state, so without it the
// console would go on naming the old reason. verify_coverage fires while any
// host is behind, its value how many; a count that changes while it fires
// is a firing event with the new count, for the same reason.
func evalVerify(rules map[string]RuleState, v *VerifyReading, at time.Time, box string) []Event {
	present := map[string]bool{}
	for _, h := range v.Hosts {
		present[h] = true
	}
	perHost := func(rule string) (host string, ok bool) {
		name, host := SplitRule(rule)
		return host, host != "" && (name == verifyFailedRule || name == verifyUnverifiedRule || name == verifySnapshotRule)
	}
	for rule, cur := range rules {
		if host, ok := perHost(rule); ok && !cur.Firing && !present[host] {
			delete(rules, rule)
		}
	}

	want := map[string]float64{}
	for _, h := range v.Failed {
		want[RuleFor(verifyFailedRule, h)] = 1
	}
	for _, h := range v.OldSnapshot {
		want[RuleFor(verifySnapshotRule, h)] = 1
	}
	for h, n := range v.UnverifiedStreak {
		if n >= VerifyUnverifiedRuns {
			want[RuleFor(verifyUnverifiedRule, h)] = alerting.VerifyReasonValue(v.UnverifiedReason[h])
		}
	}

	var changed []Event
	for rule, val := range want {
		switch cur := rules[rule]; {
		case !cur.Firing:
			rules[rule] = RuleState{Firing: true, Since: at, FiredAt: at, Value: val}
			changed = append(changed, Event{Rule: rule, Firing: true, Value: val, Box: box})
		case cur.Value != val:
			// A new reason while firing: the alert stays up, but the event
			// gets the new value published, as geoip's does.
			cur.Value = val
			rules[rule] = cur
			changed = append(changed, Event{Rule: rule, Firing: true, Value: val, Box: box})
		}
	}
	for rule, cur := range rules {
		if _, ok := perHost(rule); !ok || !cur.Firing {
			continue
		}
		if _, still := want[rule]; !still {
			rules[rule] = RuleState{}
			changed = append(changed, Event{Rule: rule, Firing: false, Box: box})
		}
	}

	switch behind, cur := len(v.Behind), rules[verifyCoverageRule]; {
	case behind > 0 && !cur.Firing:
		rules[verifyCoverageRule] = RuleState{Firing: true, Since: at, FiredAt: at, Value: float64(behind)}
		changed = append(changed, Event{Rule: verifyCoverageRule, Firing: true, Value: float64(behind), Box: box})
	case behind > 0 && cur.Value != float64(behind):
		cur.Value = float64(behind)
		rules[verifyCoverageRule] = cur
		changed = append(changed, Event{Rule: verifyCoverageRule, Firing: true, Value: float64(behind), Box: box})
	case behind == 0 && cur.Firing:
		rules[verifyCoverageRule] = RuleState{}
		changed = append(changed, Event{Rule: verifyCoverageRule, Firing: false, Box: box})
	}

	// Map order is random; the events of one tick are not.
	sort.Slice(changed, func(i, j int) bool { return changed[i].Rule < changed[j].Rule })
	return changed
}
