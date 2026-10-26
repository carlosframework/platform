package main

import (
	"encoding/json"
	"os"
	"testing"
)

// instancePolicyCopyRecordPath is the instance policy copy record (#328,
// #329): every string of plans 1 to 3's decks
// (docs/superpowers/notes/copy-instance-policy-plan{1,2,3}.md) that the Luna
// pass approved by delegation on 2026-10-26
// (docs/superpowers/specs/LUNA-COPY-RESULT-INSTANCE-POLICY.md).
const instancePolicyCopyRecordPath = "docs/superpowers/plans/2026-10-21-instance-policy-copy.json"

// instancePolicyCopyIDs is the record's inventory, pinned as a literal: a
// record that loses an entry fails here even though every entry left in it
// is applied.
var instancePolicyCopyIDs = []string{
	"IP1-01", "IP1-02", "IP1-03", "IP1-04", "IP1-05", "IP1-06", "IP1-07",
	"IP1-08", "IP1-09", "IP1-10", "IP1-11", "IP1-12", "IP1-13", "IP1-14",
	"IP1-15", "IP1-16", "IP1-17", "IP1-18", "IP1-19", "IP1-20", "IP1-21",
	"IP1-22", "IP1-23", "IP1-24", "IP1-25", "IP1-26", "IP1-27", "IP1-28",
	"IP1-29", "IP1-30", "IP1-45", "IP1-A1", "IP1-A2", "IP1-A3", "IP1-A5",
	"IP1-A6", "IP3-01", "IP3-02", "IP3-03", "IP1-40", "IP1-41", "IP1-46",
	"IP1-47", "IP1-48", "IP1-49", "IP1-58", "IP1-59", "IP1-31", "IP1-32",
	"IP1-33", "IP1-34", "IP1-35", "IP1-36", "IP1-37", "IP2-30", "IP1-38",
	"IP1-39", "IP1-42", "IP1-43", "IP3-10", "IP3-11", "IP1-44", "IP1-50",
	"IP1-51", "IP1-52", "IP1-53", "IP1-54", "IP1-60", "IP1-61", "IP1-62",
	"IP1-63", "IP1-64", "IP1-65", "IP2-31", "IP1-55", "IP1-56", "IP1-57",
	"GAP-1", "GAP-2", "GAP-3", "IP3-04", "IP3-08", "IP3-12", "IP3-09",
	"IP3-05", "IP3-06", "IP3-07", "IP2-02", "IP2-03", "IP2-04", "IP2-06",
	"IP2-07", "IP2-08", "IP2-10", "IP2-11", "IP2-12", "IP2-13", "IP2-14",
	"IP2-15", "IP2-16", "IP2-17", "IP2-20", "IP2-21", "IP2-22", "IP2-60",
	"IP2-61", "IP2-45", "IP2-49", "IP2-46", "IP2-47", "IP2-48", "IP2-70",
	"IP2-71", "IP2-72", "IP2-73", "IP2-74", "IP2-40", "IP2-41", "IP2-42",
	"IP2-43", "IP2-44", "IP2-50", "IP2-51",
}

// Every approved instance policy string is present, byte for byte, in the
// file the record names.
func TestInstancePolicyCopyIsApplied(t *testing.T) {
	raw, err := os.ReadFile(instancePolicyCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	checkApprovedCopy(t, raw, ".", instancePolicyCopyIDs, nil)
}

// instancePolicyApprovedPatterns is every approved instance policy text as
// the moves scan reads a sentence (formatPattern), for the scan's
// approved-elsewhere set: IP1-40 is spoken by main's create door in
// internal/console/apicli.go, a file under the moves series' legacy
// exemption.
func instancePolicyApprovedPatterns(t *testing.T) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(instancePolicyCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	var rec struct {
		Entries []struct{ ID, File, Text string }
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, e := range rec.Entries {
		out[formatPattern(e.Text)] = true
	}
	return out
}

func TestInstancePolicyApprovedPatternsHoldTheCreateDoor(t *testing.T) {
	p := instancePolicyApprovedPatterns(t)
	if want := formatPattern(appCreatePolicyClearForTest); !p[want] {
		t.Errorf("the approved patterns lack IP1-40 %q", want)
	}
}

// appCreatePolicyClearForTest is IP1-40 as approved, kept here so the test
// above checks the pattern set against the approved text, not the code's.
const appCreatePolicyClearForTest = "an earlier app's instance policy under this name could not be cleared, so nothing was created. try again, or ask an operator to delete %s from the deployment bucket"
