package metrics

import (
	"sort"
	"time"
)

// CrashCopyRule is per host: ha_crash_copy@<host> fires while copies of
// its database that crashes left are on the box (internal/crashcopy).
const CrashCopyRule = "ha_crash_copy"

// evalCrashCopies advances the ha_crash_copy rules in rules (Evaluate's
// fresh map) by one reading and returns their transitions, sorted by rule.
// The value is how many copies there are; another number while it fires is a
// firing event with it, as verify_coverage's is. The rule clears when they
// are gone, and its quiet key is dropped on a later tick, after the clear
// went out.
func evalCrashCopies(rules map[string]RuleState, copies map[string]int, at time.Time, box string) []Event {
	var changed []Event
	for rule, cur := range rules {
		name, host := SplitRule(rule)
		if name != CrashCopyRule {
			continue
		}
		if _, still := copies[host]; still {
			continue
		}
		if !cur.Firing {
			delete(rules, rule)
			continue
		}
		rules[rule] = RuleState{}
		changed = append(changed, Event{Rule: rule, Firing: false, Box: box})
	}
	for host, n := range copies {
		rule, val := RuleFor(CrashCopyRule, host), float64(n)
		cur := rules[rule]
		switch {
		case !cur.Firing:
			cur = RuleState{Firing: true, Since: at, FiredAt: at, Value: val}
		case cur.Value != val:
			cur.Value = val
		default:
			continue
		}
		rules[rule] = cur
		changed = append(changed, Event{Rule: rule, Firing: true, Value: val, Box: box})
	}
	sort.Slice(changed, func(i, j int) bool { return changed[i].Rule < changed[j].Rule })
	return changed
}
