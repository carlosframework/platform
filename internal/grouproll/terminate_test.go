package grouproll

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"testing"
)

// millis converts the script's float seconds to integer milliseconds. A time
// that is not a whole number of milliseconds is an error: the conversion
// must be exact for the golden comparison to mean anything.
func millis(v any, key string) (int64, error) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, fmt.Errorf("%s %#v is not a number", key, v)
	}
	s, err := n.Float64()
	if err != nil {
		return 0, err
	}
	ms := math.Round(s * 1000)
	if math.Abs(s*1000-ms) > 1e-3 {
		return 0, fmt.Errorf("%s %s s is not a whole number of milliseconds", key, n)
	}
	return int64(ms), nil
}

func terminateFacts(table goldenPhaseTable, raw map[string]any) (TerminateFacts, error) {
	var f TerminateFacts
	for key, v := range raw {
		var err error
		switch key {
		case "phase":
			f.Phase, err = table.phase(v)
		case "answered":
			f.Answered = truthy(v)
		case "activity_id":
			if truthy(v) {
				f.ActivityID, err = stringValue(v, key)
			}
		case "previous_ids":
			ids, _ := v.([]any)
			if v != nil && ids == nil {
				err = fmt.Errorf("previous_ids %#v is not a list", v)
			}
			for _, id := range ids {
				s, serr := stringValue(id, "previous id")
				if serr != nil {
					err = serr
				}
				f.PreviousIDs = append(f.PreviousIDs, s)
			}
		case "activities":
			rows, ok := v.([]any)
			if !ok {
				err = fmt.Errorf("activities %#v is not a list", v)
			}
			for _, r := range rows {
				a, aerr := activity(r)
				if aerr != nil {
					err = aerr
				}
				f.Activities = append(f.Activities, a)
			}
		case "intent_at":
			f.IntentAt, err = millis(v, key)
		case "now":
			f.Now, err = millis(v, key)
		case "retries":
			f.Retries, err = intValue(v)
		case "intent_seq":
			f.IntentSeq, err = intValue(v)
		default:
			err = fmt.Errorf("TerminateFacts has no field for key %q", key)
		}
		if err != nil {
			return TerminateFacts{}, err
		}
	}
	return f, nil
}

// activity reads one activity row as terminate_decision does: a missing
// time is 0 and a missing or null id or status is empty. The row's iid is
// dropped: the facts hold only this member's terminate activities.
func activity(raw any) (Activity, error) {
	row, ok := raw.(map[string]any)
	if !ok {
		return Activity{}, fmt.Errorf("activity %#v is not an object", raw)
	}
	var a Activity
	for key, v := range row {
		var err error
		switch key {
		case "id":
			if v != nil {
				a.ID, err = stringValue(v, key)
			}
		case "status":
			if v != nil {
				a.Status, err = stringValue(v, key)
			}
		case "kind":
			if v != nil {
				a.Kind, err = stringValue(v, key)
			}
		case "time":
			a.Time, err = millis(v, key)
		case "iid":
			// The adapter's rows name the member; the facts hold only this
			// member's activities, so Activity carries no member field.
		default:
			err = fmt.Errorf("Activity has no field for key %q", key)
		}
		if err != nil {
			return Activity{}, err
		}
	}
	return a, nil
}

func TestTerminateGolden(t *testing.T) {
	table := loadPhaseTable(t)
	cases := loadGolden(t, "terminate.jsonl")
	actions := map[string]int{}
	for _, c := range cases {
		facts, err := terminateFacts(table, c.Facts)
		if err != nil {
			t.Fatalf("terminate.jsonl:%d: %v", c.line, err)
		}
		want := Decision{Action: c.Decision.Action, Reason: c.Decision.Reason, Delay: secondsDelay(c.Decision.Delay)}
		if got := TerminateDecision(facts); got != want {
			t.Errorf("terminate.jsonl:%d: TerminateDecision(%+v) = %+v, want %+v", c.line, facts, got, want)
		}
		actions[want.Action+":"+want.Reason]++
	}
	t.Logf("%d terminate cases: %v", len(cases), sortedCounts(actions))
}

// terminateExpected is the oracle of the script's test_every_combination
// (scripts/region_group_held_test.py), ported. current is the status of the
// activity that decides; hasCurrent is false when none does.
func terminateExpected(rawPhase *string, answered bool, current string, hasCurrent bool, age int64, retries int) (string, string) {
	retryAction, retryReason := "retry", ""
	if retries >= TerminateRetries {
		retryAction, retryReason = "fail", "terminate_failed"
	}
	if rawPhase == nil || len(*rawPhase) >= 8 && (*rawPhase)[:8] == "Terminat" {
		return "done", ""
	}
	if *rawPhase != "Standby" {
		return "fail", "terminate_left_standby"
	}
	if hasCurrent {
		if current == "Failed" || current == "Cancelled" {
			return retryAction, retryReason
		}
		if current == "Successful" {
			if age < 120000 {
				return "wait", ""
			}
			return "fail", "terminate_unsettled"
		}
		if activityPending[current] {
			if age < 600000 {
				return "wait", ""
			}
			return "fail", "terminate_stuck"
		}
		return "fail", "terminate_status"
	}
	if answered && age < 120000 {
		return "wait", ""
	}
	return retryAction, retryReason
}

func TestTerminateEveryCombination(t *testing.T) {
	table := loadPhaseTable(t)
	statuses := []string{"Successful", "Unexpected"}
	for s := range activityFailed {
		statuses = append(statuses, s)
	}
	for s := range activityPending {
		statuses = append(statuses, s)
	}
	sort.Strings(statuses)
	statuses = append(statuses, "missing")
	str := func(s string) *string { return &s }
	phases := []*string{nil, str("Terminating"), str("Terminating:Wait"), str("Terminating:Proceed"),
		str("Terminated"), str("Standby"), str("EnteringStandby"), str("InService"), str("Pending"),
		str("Pending:Wait"), str("Detaching")}
	type old struct {
		status string
		at     int64
		known  bool
	}
	olds := []*old{nil, {"Failed", -60000, true}, {"Failed", -1000, true}, {"Cancelled", -1000, true},
		{"InProgress", -1000, true}, {"Failed", -60000, false}, {"Failed", -1000, false}}
	ages := []int64{0, 1000, 119000, 120000, 599000, 600000, 3600000}
	const intent = int64(1000000)
	rows := 0
	for _, rawPhase := range phases {
		var raw any
		if rawPhase != nil {
			raw = *rawPhase
		}
		phase, err := table.phase(raw)
		if err != nil {
			t.Fatal(err)
		}
		for _, an := range []struct{ answered, named bool }{{false, false}, {true, false}, {true, true}} {
			for _, current := range append([]string{""}, statuses...) {
				hasCurrent := current != ""
				for _, o := range olds {
					for _, age := range ages {
						for retries := 0; retries <= TerminateRetries; retries++ {
							var activities []Activity
							if o != nil {
								activities = append(activities, Activity{ID: "old", Time: intent + o.at, Status: o.status})
							}
							if hasCurrent {
								status := current
								if current == "missing" {
									status = ""
								}
								activities = append(activities, Activity{ID: "new", Time: intent + 1000, Status: status})
							}
							f := TerminateFacts{Phase: phase, Answered: an.answered, Activities: activities,
								IntentAt: intent, Now: intent + age, Retries: retries}
							if an.named {
								f.ActivityID = "new"
							}
							if o != nil && o.known {
								f.PreviousIDs = []string{"old"}
							}
							got := TerminateDecision(f)
							deciding, decides := current, hasCurrent
							if !hasCurrent && o != nil && !an.named && !o.known && o.at >= -5000 {
								// An unowned activity inside the skew allowance
								// may be this attempt's: it decides.
								deciding, decides = o.status, true
							}
							wantAction, wantReason := terminateExpected(rawPhase, an.answered, deciding, decides, age, retries)
							if got.Action != wantAction || got.Reason != wantReason {
								t.Errorf("phase=%v answered=%v named=%v current=%q old=%+v age=%d retries=%d: got %+v, want %s %s",
									raw, an.answered, an.named, current, o, age, retries, got, wantAction, wantReason)
							}
							switch got.Action {
							case "done", "wait", "retry":
							case "fail":
								if _, ok := text[got.Reason]; !ok {
									t.Errorf("fail reason %q has no text", got.Reason)
								}
							default:
								t.Errorf("action %q outside done, wait, retry, fail", got.Action)
							}
							rows++
						}
					}
				}
			}
		}
	}
	if rows <= 30000 {
		t.Fatalf("%d rows, want more than 30,000", rows)
	}
}
