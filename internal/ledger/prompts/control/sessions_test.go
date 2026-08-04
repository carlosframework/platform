package control

import (
	"os"
	"strings"
	"testing"
)

const idA = "aaaaaaaa-0000-0000-0000-000000000001"
const idB = "bbbbbbbb-0000-0000-0000-000000000002"
const idC = "cccccccc-0000-0000-0000-000000000003"

func TestParseSessionsAcceptsAllThreeVerbs(t *testing.T) {
	in := strings.Join([]string{
		"withhold " + idA + " security",
		"omit " + idB,
		"reviewed " + idC + " checked the published turns, nothing sensitive",
	}, "\n")
	ctl, err := ParseSessions(strings.NewReader(in))
	if err != nil {
		t.Fatalf("ParseSessions: %v", err)
	}
	if len(ctl) != 3 {
		t.Fatalf("got %d controls, want 3: %+v", len(ctl), ctl)
	}
	if got := ctl[idA]; got.Mode != ModeWithhold || got.Reason != Security {
		t.Errorf("withhold entry = %+v", got)
	}
	if got := ctl[idB]; got.Mode != ModeOmit {
		t.Errorf("omit entry = %+v", got)
	}
	if got := ctl[idC]; got.Mode != ModeReviewed || got.Note == "" {
		t.Errorf("reviewed entry = %+v", got)
	}
}

func TestParseSessionsRejectsUnknownVerb(t *testing.T) {
	_, err := ParseSessions(strings.NewReader("withold " + idA + " security"))
	if err == nil {
		t.Fatal("want error for unrecognised verb, got nil")
	}
	if !strings.Contains(err.Error(), "line 1") {
		t.Errorf("error does not name the line: %v", err)
	}
}

func TestParseSessionsRejectsUnknownReason(t *testing.T) {
	_, err := ParseSessions(strings.NewReader("withhold " + idA + " because-reasons"))
	if err == nil {
		t.Fatal("want error for unknown reason, got nil")
	}
	if !strings.Contains(err.Error(), "line 1") {
		t.Errorf("error does not name the line: %v", err)
	}
}

func TestParseSessionsRejectsWithholdWithNoReason(t *testing.T) {
	_, err := ParseSessions(strings.NewReader("withhold " + idA))
	if err == nil {
		t.Fatal("want error for withhold with no reason, got nil")
	}
}

func TestParseSessionsRejectsDuplicateID(t *testing.T) {
	in := "withhold " + idA + " security\nomit " + idA
	_, err := ParseSessions(strings.NewReader(in))
	if err == nil {
		t.Fatal("want error for duplicate id, got nil")
	}
	if !strings.Contains(err.Error(), "line 2") {
		t.Errorf("error does not name the duplicate's line: %v", err)
	}
}

func TestParseSessionsRejectsMalformedSessionID(t *testing.T) {
	_, err := ParseSessions(strings.NewReader("omit not-a-uuid"))
	if err == nil {
		t.Fatal("want error for malformed session id, got nil")
	}
}

func TestParseSessionsKeepsCommentsAndBlanksOut(t *testing.T) {
	in := strings.Join([]string{
		"# a comment about this file",
		"",
		"withhold " + idA + " security",
		"  ",
		"# another comment",
		"omit " + idB,
		"",
	}, "\n")
	ctl, err := ParseSessions(strings.NewReader(in))
	if err != nil {
		t.Fatalf("ParseSessions: %v", err)
	}
	if len(ctl) != 2 {
		t.Fatalf("got %d controls, want 2 (comments/blanks must not become entries): %+v", len(ctl), ctl)
	}
}

func TestReasonVocabularyIsExactlyFour(t *testing.T) {
	got := Reasons()
	want := []Reason{PersonalSafety, Security, ThirdParty, BeyondIntent}
	if len(got) != 4 {
		t.Fatalf("Reasons() has %d entries, want exactly 4: %v", len(got), got)
	}
	for i, r := range want {
		if got[i] != r {
			t.Errorf("Reasons()[%d] = %q, want %q", i, got[i], r)
		}
	}
	// The vocabulary is VERBATIM — pin the wire text, not just the count.
	verbatim := map[Reason]string{
		PersonalSafety: "personal-safety",
		Security:       "security",
		ThirdParty:     "third-party",
		BeyondIntent:   "beyond-intent",
	}
	for r, text := range verbatim {
		if string(r) != text {
			t.Errorf("Reason %v has wire text %q, want %q", r, string(r), text)
		}
	}
}

func TestParseSessionsFixtureFileParses(t *testing.T) {
	f, err := os.Open("testdata/sessions.txt")
	if err != nil {
		t.Fatalf("open fixture: %v", err)
	}
	defer f.Close()
	ctl, err := ParseSessions(f)
	if err != nil {
		t.Fatalf("ParseSessions(testdata/sessions.txt): %v", err)
	}
	if len(ctl) == 0 {
		t.Fatal("testdata/sessions.txt produced no controls")
	}
}
