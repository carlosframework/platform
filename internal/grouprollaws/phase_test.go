package grouprollaws

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/grouproll"
)

// TestMapPhaseTotal pins spec §5.2's table: each Auto Scaling lifecycle state
// maps to exactly one phase, and anything unlisted is Unknown.
func TestMapPhaseTotal(t *testing.T) {
	cases := map[string]grouproll.Phase{
		"InService":            grouproll.Serving,
		"EnteringStandby":      grouproll.Parking,
		"Standby":              grouproll.Parked,
		"Pending":              grouproll.Returning,
		"PreInService":         grouproll.Returning,
		"Pending:Proceed":      grouproll.Returning,
		"Pending:Wait":         grouproll.ReturnHeld,
		"Terminating":          grouproll.Leaving,
		"Terminating:Wait":     grouproll.Leaving,
		"Terminating:Proceed":  grouproll.Leaving,
		"Terminated":           grouproll.Leaving,
		"Terminating:Retained": grouproll.Leaving,
		"Warmed:Pending":       grouproll.Unknown,
		"Warmed:Running":       grouproll.Unknown,
		"Warmed:Hibernated":    grouproll.Unknown,
		"Detaching":            grouproll.Unknown,
		"Detached":             grouproll.Unknown,
		"":                     grouproll.Unknown,
		"inservice":            grouproll.Unknown,
		"Standby ":             grouproll.Unknown,
		"terminating":          grouproll.Unknown,
	}
	for state, want := range cases {
		if got := MapPhase(state); got != want {
			t.Errorf("MapPhase(%q) = %q, want %q", state, got, want)
		}
	}
}

// TestMapPhaseMatchesCoreCopy: the core's golden tests may not import this
// adapter, so they map raw states with a copy of the table
// (internal/grouproll/testdata/golden/phases.json). The copy and MapPhase
// must agree on every Auto Scaling lifecycle state and on every raw state
// the golden fixtures hold.
func TestMapPhaseMatchesCoreCopy(t *testing.T) {
	dir := filepath.Join("..", "grouproll", "testdata", "golden")
	raw, err := os.ReadFile(filepath.Join(dir, "phases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		States    map[string]grouproll.Phase `json:"states"`
		Prefixes  map[string]grouproll.Phase `json:"prefixes"`
		Absent    grouproll.Phase            `json:"absent"`
		Otherwise grouproll.Phase            `json:"otherwise"`
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	if table.Absent != grouproll.Absent || table.Otherwise != grouproll.Unknown {
		t.Fatalf("copy's absent %q and otherwise %q, want Absent and Unknown", table.Absent, table.Otherwise)
	}
	copied := func(state string) grouproll.Phase {
		if p, ok := table.States[state]; ok {
			return p
		}
		for prefix, p := range table.Prefixes {
			if strings.HasPrefix(state, prefix) {
				return p
			}
		}
		return table.Otherwise
	}
	states := map[string]bool{}
	for s := range table.States {
		states[s] = true
	}
	for p := range table.Prefixes {
		states[p] = true
		states[p+"ing:Wait"] = true
	}
	// Every LifecycleState the Auto Scaling API documents, and near misses.
	for _, s := range []string{"Pending", "Pending:Wait", "Pending:Proceed", "Quarantined", "InService",
		"Terminating", "Terminating:Wait", "Terminating:Proceed", "Terminated", "Detaching", "Detached",
		"EnteringStandby", "Standby", "Warmed:Pending", "Warmed:Pending:Wait", "Warmed:Pending:Proceed",
		"Warmed:Terminating", "Warmed:Terminating:Wait", "Warmed:Terminating:Proceed", "Warmed:Terminated",
		"Warmed:Stopped", "Warmed:Running", "Warmed:Hibernated", "PreInService", "Terminating:Retained",
		"", "inservice", "Standby ", "terminating"} {
		states[s] = true
	}
	for _, name := range []string{"classify.jsonl", "terminate.jsonl"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var c struct {
				Facts struct {
					Phase *string `json:"phase"`
				} `json:"facts"`
			}
			if err := json.Unmarshal([]byte(line), &c); err != nil {
				t.Fatal(err)
			}
			if c.Facts.Phase != nil {
				states[*c.Facts.Phase] = true
			}
		}
	}
	for s := range states {
		if got, want := MapPhase(s), copied(s); got != want {
			t.Errorf("state %q: MapPhase %q, core copy %q", s, got, want)
		}
	}
}
