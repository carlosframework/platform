package console

import (
	"encoding/json"
	"os"
	"testing"
)

func TestSocialSigninCopyMatchesApproved(t *testing.T) {
	raw, err := os.ReadFile("../../docs/superpowers/specs/2026-11-02-console-social-signin-copy-approved.json")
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
	seen := map[string]bool{}
	for _, s := range approved.Strings {
		if seen[s.ID] {
			t.Errorf("duplicate approved id %q", s.ID)
		}
		seen[s.ID] = true
		if got, ok := socialSigninCopy[s.ID]; !ok || got != s.Text {
			t.Errorf("socialSigninCopy[%q] = %q (present %v), approved %q", s.ID, got, ok, s.Text)
		}
	}
	for id, text := range socialSigninCopy {
		if !seen[id] {
			t.Errorf("unapproved socialSigninCopy id %q", id)
		}
		if _, ok := signinCopy[id]; ok {
			t.Errorf("copy id %q appears in both maps", id)
		}
		if got := copyText(id); got != text {
			t.Errorf("copyText(%q) = %q, want %q", id, got, text)
		}
	}
	if len(socialSigninCopy) != len(approved.Strings) {
		t.Errorf("socialSigninCopy has %d strings, approved copy has %d", len(socialSigninCopy), len(approved.Strings))
	}
	if got := copyText("methods.lede", "address", "bob@example.com"); got != "Every way you can sign in as bob@example.com." {
		t.Errorf("social copy placeholder = %q", got)
	}
}
