package control

import (
	"os"
	"strings"
	"testing"
)

func TestParsePersonalYieldsLiteralAndPatternForSlashLine(t *testing.T) {
	p, err := ParsePersonal(strings.NewReader("/fixture-[0-9]+/"))
	if err != nil {
		t.Fatalf("ParsePersonal: %v", err)
	}
	if len(p.Entries) != 1 {
		t.Fatalf("got %d entries, want 1: %+v", len(p.Entries), p.Entries)
	}
	e := p.Entries[0]
	if !e.IsPattern {
		t.Fatalf("entry %+v is not classified as a pattern", e)
	}
	if e.Raw != "/fixture-[0-9]+/" {
		t.Errorf("Raw = %q, want the line verbatim with its slashes", e.Raw)
	}
	// §6.3: "a /regex/ line also matches itself literally" — the rules this
	// entry compiles to (via redact.PersonalRules) must include a literal
	// match on the raw text, not just the pattern.
	if e.Pattern() != "fixture-[0-9]+" {
		t.Errorf("Pattern() = %q, want the text between the slashes", e.Pattern())
	}
}

func TestParsePersonalRejectsUncompilablePattern(t *testing.T) {
	_, err := ParsePersonal(strings.NewReader("/[unterminated/"))
	if err == nil {
		t.Fatal("want error for an uncompilable pattern, got nil")
	}
	if !strings.Contains(err.Error(), "line 1") {
		t.Errorf("error does not name the line: %v", err)
	}
}

func TestParsePersonalRejectsAnEmptyEntry(t *testing.T) {
	_, err := ParsePersonal(strings.NewReader("//"))
	if err == nil {
		t.Fatal("want error for an empty personal entry, got nil")
	}
}

// TestParsePersonalRejectsAnEmptyMatchingPattern is IMPORTANT fix 3: a
// pattern like /(a)?/ compiles fine (it is not "//"), but it CAN match zero
// characters, and redact.personalEntryRules silently drops any pattern rule
// that matches "" rather than let it mark every offset in every string.
// Without this check the contributor's budget entry parses clean, compiles
// clean, and then vanishes at redaction time with no error and no count —
// the exact silent-leak shape ParsePersonal exists to prevent.
func TestParsePersonalRejectsAnEmptyMatchingPattern(t *testing.T) {
	for _, line := range []string{"/(a)?/", "/x*/", "/(foo)?/"} {
		_, err := ParsePersonal(strings.NewReader(line))
		if err == nil {
			t.Errorf("ParsePersonal(%q): want error for an empty-matching pattern, got nil", line)
		}
	}
}

func TestParsePersonalRejectsLabelKeywordCollision(t *testing.T) {
	// "token" is one of redact's labelKeywords (a kv-secret field name); a
	// personal entry of "token" would defeat {"token":"..."} redaction. This
	// proves ParsePersonal surfaces redact.New's own validation rather than
	// silently accepting a budget that would leak at build time.
	_, err := ParsePersonal(strings.NewReader("token"))
	if err == nil {
		t.Fatal("want error for a personal entry colliding with a label keyword, got nil")
	}
}

func TestParsePersonalKeepsCommentsAndBlanksOut(t *testing.T) {
	in := "# a comment\n\nfixture-phrase\n  \n"
	p, err := ParsePersonal(strings.NewReader(in))
	if err != nil {
		t.Fatalf("ParsePersonal: %v", err)
	}
	if len(p.Entries) != 1 {
		t.Fatalf("got %d entries, want 1 (comments/blanks must not become entries): %+v", len(p.Entries), p.Entries)
	}
}

func TestParsePersonalFixtureFileParses(t *testing.T) {
	f, err := os.Open("testdata/personal.txt")
	if err != nil {
		t.Fatalf("open fixture: %v", err)
	}
	defer f.Close()
	p, err := ParsePersonal(f)
	if err != nil {
		t.Fatalf("ParsePersonal(testdata/personal.txt): %v", err)
	}
	if len(p.Entries) == 0 {
		t.Fatal("testdata/personal.txt produced no entries")
	}
}
