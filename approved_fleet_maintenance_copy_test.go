package main

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// The fleet box maintenance copy (#1900) Paul approved, by ID: the record
// must name exactly these, carry its approval, hold no em dash, and each
// text must be in its file byte for byte.
var fleetMaintenanceCopyIDs = []string{
	"fm.help.start", "fm.help.end", "fm.usage.start", "fm.usage.end", "fm.usage.bare",
	"fm.start.ok", "fm.start.already", "fm.start.progress", "fm.start.waiting", "fm.start.empty",
	"fm.start.next", "fm.start.interrupted", "fm.end.ok", "fm.end.pending",
	"fm.show.emptying", "fm.show.empty", "fm.show.ending", "fm.ls.status",
	"fm.err.managed", "fm.err.other", "fm.err.detached", "fm.err.stuck", "fm.err.claims",
	"fm.err.notin", "fm.err.silent", "fm.err.notready", "fm.err.rootfs", "fm.err.incomplete",
	"fm.err.start503", "fm.err.end503", "fm.audit.start", "fm.audit.end",
	"fm.docs.start", "fm.docs.end",
}

func TestFleetMaintenanceCopyIsApplied(t *testing.T) {
	raw, err := os.ReadFile("docs/superpowers/plans/2026-12-12-fleet-maintenance-copy.json")
	if err != nil {
		t.Fatal(err)
	}
	var rec struct {
		ApprovedBy string `json:"approved_by"`
		ApprovedOn string `json:"approved_on"`
		Entries    []struct{ ID, File, Text string }
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.ApprovedBy == "" || rec.ApprovedOn == "" {
		t.Fatal("the record has no approval")
	}
	var ids []string
	files := map[string]string{}
	for _, e := range rec.Entries {
		ids = append(ids, e.ID)
		if strings.Contains(e.Text, "—") {
			t.Errorf("%s holds an em dash", e.ID)
		}
		body, ok := files[e.File]
		if !ok {
			b, err := os.ReadFile(e.File)
			if err != nil {
				t.Fatalf("%s: %v", e.ID, err)
			}
			body = string(b)
			files[e.File] = body
		}
		if !strings.Contains(body, e.Text) {
			t.Errorf("%s: its approved text is not in %s byte for byte", e.ID, e.File)
		}
	}
	want := slices.Clone(fleetMaintenanceCopyIDs)
	slices.Sort(want)
	slices.Sort(ids)
	if !slices.Equal(ids, want) {
		t.Errorf("the record names %v, want %v", ids, want)
	}
}
