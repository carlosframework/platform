package console

import (
	"encoding/json"
	"os"
	"testing"
)

// TestTeamRoleCopyMatchesApproved pins the Team page's role copy to the
// approved review result, byte for byte. team.confirm_note lives in
// signinCopy and is pinned there too.
func TestTeamRoleCopyMatchesApproved(t *testing.T) {
	raw, err := os.ReadFile("../../docs/superpowers/specs/2026-12-03-team-roles-copy-approved.json")
	if err != nil {
		t.Fatal(err)
	}
	var approved struct {
		Action  string `json:"action"`
		Strings []struct {
			ID   string `json:"id"`
			Text string `json:"text"`
		} `json:"strings"`
	}
	if err := json.Unmarshal(raw, &approved); err != nil {
		t.Fatal(err)
	}
	if approved.Action != "approve" {
		t.Fatalf("action = %q, want approve", approved.Action)
	}
	for _, s := range approved.Strings {
		got, ok := teamRoleCopy[s.ID]
		if !ok {
			got, ok = signinCopy[s.ID]
		}
		if !ok || got != s.Text {
			t.Errorf("%s = %q, approved %q", s.ID, got, s.Text)
		}
	}
	if len(teamRoleCopy) != len(approved.Strings)-1 {
		t.Errorf("teamRoleCopy has %d strings, approved %d (plus confirm_note)", len(teamRoleCopy), len(approved.Strings)-1)
	}
}
