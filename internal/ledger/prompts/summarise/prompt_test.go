package summarise

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSessionPromptCarriesTheLengthLimit(t *testing.T) {
	p := buildSessionPrompt([]string{"hello"})
	if !strings.Contains(p, "90 characters") {
		t.Fatalf("session prompt missing the 90-char limit:\n%s", p)
	}
}

func TestSessionPromptForbidsQuotingSensitiveContent(t *testing.T) {
	p := buildSessionPrompt([]string{"hello"})
	for _, want := range []string{
		"Do not quote", "credential", "token", "key", "password",
		"email address", "personal name", "⟦redacted: …⟧",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("session prompt missing %q:\n%s", want, p)
		}
	}
}

func TestSessionPromptCarriesTheGitHubURLRule(t *testing.T) {
	p := buildSessionPrompt([]string{"hello"})
	for _, want := range []string{
		"GitHub issue or pull-request",
		"https://github.com/",
		"does not count toward the length limit",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("session prompt missing %q:\n%s", want, p)
		}
	}
}

func TestGistPromptRequestsAJSONArray(t *testing.T) {
	p := buildGistPrompt([]string{"reply one", "reply two"})
	if !strings.Contains(p, "JSON array") {
		t.Fatalf("gist prompt missing the JSON array instruction:\n%s", p)
	}
	if !strings.Contains(p, "1. reply one") || !strings.Contains(p, "2. reply two") {
		t.Fatalf("gist prompt missing numbered replies:\n%s", p)
	}
}

func TestSessionLineTruncatedOnRuneBoundary(t *testing.T) {
	// A run of 3-byte runes: byte-slicing at MaxSessionChars would split one
	// in half and produce invalid UTF-8; rune-slicing must not.
	raw := strings.Repeat("é", 100)
	got := postprocessLine(raw, MaxSessionChars, false)
	if !utf8.ValidString(got) {
		t.Fatalf("truncation produced invalid UTF-8: %q", got)
	}
	if n := utf8.RuneCountInString(got); n != MaxSessionChars {
		t.Fatalf("rune count = %d, want %d", n, MaxSessionChars)
	}
}

func TestSessionLineURLDoesNotCountTowardTheLimit(t *testing.T) {
	base := strings.Repeat("a", 100) // already over the 90-char cap alone
	url := "https://github.com/carlosframework/platform/pull/42"
	got := postprocessLine(base+" "+url, MaxSessionChars, true)

	if !strings.HasSuffix(got, url) {
		t.Fatalf("URL missing from the post-processed line: %q", got)
	}
	withoutURL := strings.TrimSpace(strings.TrimSuffix(got, url))
	if n := utf8.RuneCountInString(withoutURL); n != MaxSessionChars {
		t.Fatalf("base rune count = %d, want %d (line: %q)", n, MaxSessionChars, got)
	}
}

func TestPostprocessLineTakesOnlyTheFirstLine(t *testing.T) {
	got := postprocessLine("first line\nsecond line\nthird line", MaxSessionChars, false)
	if got != "first line" {
		t.Fatalf("got %q, want %q", got, "first line")
	}
}

func TestPostprocessLineReRedactsSensitiveContent(t *testing.T) {
	got := postprocessLine("contact me at test@example.com about it", MaxSessionChars, false)
	if strings.Contains(got, "test@example.com") {
		t.Fatalf("unredacted email leaked through post-processing: %q", got)
	}
	if !strings.Contains(got, "⟦redacted:") {
		t.Fatalf("expected a redaction marker in %q", got)
	}
}

func TestPostprocessLineDropsWhenEmptyAfterRedaction(t *testing.T) {
	got := postprocessLine("   \n\n  ", MaxSessionChars, false)
	if got != "" {
		t.Fatalf("blank input should post-process to empty, got %q", got)
	}
}
