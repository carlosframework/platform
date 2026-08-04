package contributors

import (
	"os"
	"strings"
	"testing"
)

func TestParseOverlayRejectsUnknownField(t *testing.T) {
	raw := `{"schema":1,"contributors":[
		{"id":"ai:claude-fable-5","bio":"b","unexpected":"field"}
	]}`
	if _, err := ParseOverlay([]byte(raw)); err == nil {
		t.Fatal("want error for an unknown field (DisallowUnknownFields), got nil")
	}
}

func TestParseOverlayRejectsDuplicateID(t *testing.T) {
	raw := `{"schema":1,"contributors":[
		{"id":"ai:claude-fable-5","bio":"a"},
		{"id":"ai:claude-fable-5","bio":"b"}
	]}`
	_, err := ParseOverlay([]byte(raw))
	if err == nil {
		t.Fatal("want error for a duplicate id, got nil")
	}
	if !strings.Contains(err.Error(), "ai:claude-fable-5") {
		t.Fatalf("error = %v, want it to name the duplicate id", err)
	}
}

func TestParseOverlayRejectsBioOnHumanRow(t *testing.T) {
	raw := `{"schema":1,"contributors":[
		{"id":"gh:someone","bio":"I wrote this myself, honest"}
	]}`
	if _, err := ParseOverlay([]byte(raw)); err == nil {
		t.Fatal("want error: a human's bio must come only from their own GitHub profile, not a repo file")
	}
}

func TestParseOverlayAllowsHidingAHuman(t *testing.T) {
	raw := `{"schema":1,"contributors":[{"id":"gh:someone","hidden":true}]}`
	if _, err := ParseOverlay([]byte(raw)); err != nil {
		t.Fatalf("hiding a human (no bio/url/avatar) should be allowed: %v", err)
	}
}

func TestParseOverlayRejectsWrongSchema(t *testing.T) {
	raw := `{"schema":2,"contributors":[]}`
	if _, err := ParseOverlay([]byte(raw)); err == nil {
		t.Fatal("want error for the wrong schema version, got nil")
	}
}

func TestParseOverlayRejectsEmptyID(t *testing.T) {
	raw := `{"schema":1,"contributors":[{"id":""}]}`
	if _, err := ParseOverlay([]byte(raw)); err == nil {
		t.Fatal("want error for an empty id, got nil")
	}
}

// TestOverlayHidesContributorEntirely proves the row is DROPPED, not merely
// flagged: the generator never emits hidden:true (ruling #16).
func TestOverlayHidesContributorEntirely(t *testing.T) {
	overlay, err := ParseOverlay([]byte(`{"schema":1,"contributors":[{"id":"gh:private-person","hidden":true}]}`))
	if err != nil {
		t.Fatal(err)
	}
	in := []Contributor{
		{ID: "gh:private-person", Kind: "human", Name: "Private Person", Bio: "secret bio", Commits: 5, URL: "https://github.com/private-person"},
		{ID: "gh:public-person", Kind: "human", Name: "Public Person", Commits: 3},
	}
	out := overlay.Apply(in)
	if len(out) != 1 || out[0].ID != "gh:public-person" {
		t.Fatalf("Apply result = %+v, want exactly gh:public-person (private-person dropped entirely)", out)
	}
	for _, c := range out {
		if c.Hidden {
			t.Fatalf("row %+v has Hidden=true — a hidden contributor must be DROPPED, never published with a flag", c)
		}
	}
}

func TestOverlaySetsAIBioURLAvatar(t *testing.T) {
	overlay, err := ParseOverlay([]byte(`{"schema":1,"contributors":[
		{"id":"ai:claude-fable-5","bio":"Anthropic's Claude Fable 5 model.","url":"https://claude.com/claude-code","avatar":"https://claude.com/avatar.png"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	in := []Contributor{{ID: "ai:claude-fable-5", Kind: "ai", Name: "Claude Fable 5", URL: DefaultAIURL}}
	out := overlay.Apply(in)
	if len(out) != 1 {
		t.Fatalf("Apply result = %+v, want one row", out)
	}
	if out[0].Bio != "Anthropic's Claude Fable 5 model." || out[0].Avatar != "https://claude.com/avatar.png" {
		t.Fatalf("row = %+v, overlay bio/avatar not applied", out[0])
	}
}

func TestOverlayLeavesUnmentionedRowsUnchanged(t *testing.T) {
	overlay, err := ParseOverlay([]byte(`{"schema":1,"contributors":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	in := []Contributor{{ID: "gh:paulca", Kind: "human", Name: "Paul Campbell", Commits: 10}}
	out := overlay.Apply(in)
	if len(out) != 1 || out[0] != in[0] {
		t.Fatalf("Apply(no overlay entries) = %+v, want the input unchanged", out)
	}
}

// TestSeedOverlayParses parses the REAL docs/ledgers/contributors.json —
// the seed this task creates must be valid input to its own ParseOverlay,
// not just to a human reading it, and it hides nobody.
func TestSeedOverlayParses(t *testing.T) {
	raw, err := os.ReadFile("../../../docs/ledgers/contributors.json")
	if err != nil {
		t.Fatalf("reading seed file: %v", err)
	}
	overlay, err := ParseOverlay(raw)
	if err != nil {
		t.Fatalf("ParseOverlay(seed) = %v, want nil", err)
	}
	for id, it := range overlay.items {
		if it.Hidden {
			t.Fatalf("seed overlay hides %q — the task requires no hidden rows in the seed", id)
		}
	}
}
