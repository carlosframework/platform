package grouproll

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// goldenPhaseTable is the test-only copy of spec §5.2's table
// (testdata/golden/phases.json). The core may not import the AWS adapter, so
// the golden tests map raw states with this copy, and internal/grouprollaws
// asserts that its MapPhase agrees with it.
type goldenPhaseTable struct {
	States    map[string]Phase `json:"states"`
	Prefixes  map[string]Phase `json:"prefixes"`
	Absent    Phase            `json:"absent"`
	Otherwise Phase            `json:"otherwise"`
}

func loadPhaseTable(t *testing.T) goldenPhaseTable {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "golden", "phases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var table goldenPhaseTable
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	return table
}

// phase maps a raw lifecycle state (nil: not in the group) to its phase.
func (p goldenPhaseTable) phase(raw any) (Phase, error) {
	if raw == nil {
		return p.Absent, nil
	}
	state, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("phase %#v is not a string", raw)
	}
	if ph, ok := p.States[state]; ok {
		return ph, nil
	}
	for prefix, ph := range p.Prefixes {
		if strings.HasPrefix(state, prefix) {
			return ph, nil
		}
	}
	return p.Otherwise, nil
}

type goldenCase struct {
	Facts    map[string]any `json:"facts"`
	Decision struct {
		Action string  `json:"action"`
		Reason string  `json:"reason"`
		Delay  float64 `json:"delay"`
	} `json:"decision"`
	line int
}

func loadGolden(t *testing.T, name string) []goldenCase {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "golden", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var cases []goldenCase
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for n := 1; scanner.Scan(); n++ {
		var c goldenCase
		dec := json.NewDecoder(strings.NewReader(scanner.Text()))
		dec.UseNumber()
		if err := dec.Decode(&c); err != nil {
			t.Fatalf("%s:%d: %v", name, n, err)
		}
		c.line = n
		cases = append(cases, c)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatalf("%s has no cases", name)
	}
	return cases
}

// truthy is Python's truth test on a decoded JSON value.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case json.Number:
		f, err := x.Float64()
		return err != nil || f != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

func intValue(v any) (int, error) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, fmt.Errorf("%#v is not a number", v)
	}
	i, err := n.Int64()
	if err != nil {
		f, ferr := n.Float64()
		if ferr != nil || f != math.Trunc(f) {
			return 0, fmt.Errorf("%s is not an integer", n)
		}
		i = int64(f)
	}
	return int(i), nil
}

func stringValue(v any, key string) (string, error) {
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s %#v is not a string", key, v)
	}
	return s, nil
}

// classifyFacts builds Facts from a golden case's raw facts, reading each
// missing key as the script's f.get default does.
func classifyFacts(table goldenPhaseTable, raw map[string]any) (Facts, error) {
	f := Facts{Context: "return", ExitState: "none", Readiness: "unknown", DivergenceRecorded: true,
		FloorChecked: true, Phase: table.Absent}
	bools := map[string]*bool{
		"done": &f.Done, "exit_intent": &f.ExitIntent, "hook": &f.Hook,
		"divergence_recorded": &f.DivergenceRecorded, "hold_started": &f.HoldStarted,
		"prepared": &f.Prepared, "minimum_intent": &f.MinimumIntent, "action_verified": &f.ActionVerified,
		"already_restored": &f.AlreadyRestored, "floor_checked": &f.FloorChecked,
		"drain_failed": &f.DrainFailed, "observed": &f.Observed, "members_match": &f.MembersMatch,
		"template_match": &f.TemplateMatch, "deregistered": &f.Deregistered,
		"targets_healthy": &f.TargetsHealthy, "timed_out": &f.TimedOut,
		"pending_checked": &f.PendingChecked, "peers_checked": &f.PeersChecked,
		"operation_error": &f.OperationError, "describe_error": &f.DescribeError,
		"status_checked": &f.StatusChecked, "status_error": &f.StatusError,
	}
	counts := map[string]**int{"minimum": &f.Minimum, "desired": &f.Desired, "maximum": &f.Maximum}
	strs := map[string]*string{"context": &f.Context, "exit_state": &f.ExitState,
		"readiness": &f.Readiness, "error_reason": &f.ErrorReason}
	for key, v := range raw {
		var err error
		switch {
		case bools[key] != nil:
			*bools[key] = truthy(v)
		case counts[key] != nil:
			if v != nil {
				var n int
				n, err = intValue(v)
				*counts[key] = &n
			}
		case strs[key] != nil:
			*strs[key], err = stringValue(v, key)
		case key == "n":
			f.N, err = intValue(v)
		case key == "phase":
			f.Phase, err = table.phase(v)
		default:
			err = fmt.Errorf("Facts has no field for key %q", key)
		}
		if err != nil {
			return Facts{}, err
		}
	}
	return f, nil
}

func secondsDelay(s float64) time.Duration {
	return time.Duration(math.Round(s * float64(time.Second)))
}

func TestClassifyGolden(t *testing.T) {
	table := loadPhaseTable(t)
	cases := loadGolden(t, "classify.jsonl")
	actions := map[string]int{}
	for _, c := range cases {
		facts, err := classifyFacts(table, c.Facts)
		if err != nil {
			t.Fatalf("classify.jsonl:%d: %v", c.line, err)
		}
		want := Decision{Action: c.Decision.Action, Reason: c.Decision.Reason, Delay: secondsDelay(c.Decision.Delay)}
		if got := Classify(facts); got != want {
			t.Errorf("classify.jsonl:%d: Classify(%+v) = %+v, want %+v", c.line, facts, got, want)
		}
		actions[want.Action]++
	}
	t.Logf("%d classify cases, by action: %v", len(cases), sortedCounts(actions))
}

func sortedCounts(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%d", k, m[k])
	}
	return strings.Join(parts, " ")
}

// TestClassifyZeroDefaults pins the documented zero-value defaults: an
// empty Context is "return", an empty Readiness "unknown", an empty
// ExitState "none" and an empty ErrorReason "api".
func TestClassifyZeroDefaults(t *testing.T) {
	two, one := 2, 1
	base := Facts{Observed: true, Phase: Parked, N: 2, Minimum: &one, Desired: &one, Maximum: &two,
		MembersMatch: true, TemplateMatch: true, Deregistered: true, DivergenceRecorded: true, FloorChecked: true}
	if got := Classify(base); got.Action != "observe-ready" {
		t.Errorf("empty readiness: %+v, want observe-ready", got)
	}
	errored := base
	errored.OperationError = true
	if got := Classify(errored); got != (Decision{Action: "resumable", Reason: "api"}) {
		t.Errorf("empty error reason: %+v", got)
	}
	serving := base
	serving.Phase = Leaving
	if got := Classify(serving); got.Reason == "lost_member" {
		t.Errorf("empty exit state counted as sent: %+v", got)
	}
}

// TestClassifyParkingAndUnknownGolden runs the script's own answers for
// EnteringStandby (Parking) across the return, hold and resume branches,
// and for "Detaching", a real Auto Scaling state outside the script's list
// (Unknown), in the hook and resume branches
// (scripts/grouproll-golden/classify_phases.py). A mapping that folds
// Parking into Parked, or an unlisted state into any known phase, fails.
func TestClassifyParkingAndUnknownGolden(t *testing.T) {
	table := loadPhaseTable(t)
	cases := loadGolden(t, "classify-phases.jsonl")
	phases, actions := map[Phase]int{}, map[string]int{}
	for _, c := range cases {
		facts, err := classifyFacts(table, c.Facts)
		if err != nil {
			t.Fatalf("classify-phases.jsonl:%d: %v", c.line, err)
		}
		want := Decision{Action: c.Decision.Action, Reason: c.Decision.Reason, Delay: secondsDelay(c.Decision.Delay)}
		if got := Classify(facts); got != want {
			t.Errorf("classify-phases.jsonl:%d: Classify(%+v) = %+v, want %+v", c.line, facts, got, want)
		}
		phases[facts.Phase]++
		actions[want.Action+":"+want.Reason]++
	}
	if len(phases) != 2 || phases[Parking] == 0 || phases[Unknown] == 0 {
		t.Fatalf("phases %v, want Parking and Unknown only", phases)
	}
	for _, key := range []string{"failed:unknown_phase", "wait:", "resumable:held", "resumable:return_phase", "return:"} {
		if actions[key] == 0 {
			t.Errorf("no %q case: %v", key, actions)
		}
	}
	t.Logf("%d cases, phases %v, decisions %v", len(cases), phases, actions)
}
