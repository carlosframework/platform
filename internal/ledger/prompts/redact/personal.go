package redact

import (
	"fmt"
	"regexp"
	"strings"
)

// PersonalBudget is the contributor's §6.3 redaction budget: literal strings
// or /regex/, one per line, no justification owed. The strict line parser
// lives in the control package; what lives here is the classification of a
// single entry (so both agree on what a `/re/` line is) and the rules it
// compiles to.
//
// The plan calls this type `Personal`. It cannot be: `Personal` is already
// the published Category constant, and the fourteen-name vocabulary is pinned
// by contract test while a type name is not. The budget type is what moved.
type PersonalBudget struct{ Entries []PersonalEntry }

// PersonalEntry is one line of the budget file. Raw is the line exactly as
// the contributor wrote it, slashes and all.
type PersonalEntry struct {
	Raw       string
	IsPattern bool
}

// ParsePersonalEntry classifies one already-trimmed, non-comment line. A line
// is a pattern only if it is at least three characters and wrapped in
// slashes: `//` is an empty pattern that would match at every offset, so it
// stays a literal.
func ParsePersonalEntry(raw string) PersonalEntry {
	p := len(raw) >= 3 && strings.HasPrefix(raw, "/") && strings.HasSuffix(raw, "/")
	return PersonalEntry{Raw: raw, IsPattern: p}
}

// Pattern is the regexp source inside the slashes, or "" for a literal entry.
func (e PersonalEntry) Pattern() string {
	if !e.IsPattern {
		return ""
	}
	return e.Raw[1 : len(e.Raw)-1]
}

// PersonalRules compiles the budget into chain rules. A `/re/` line yields
// TWO rules — the literal `/re/` text first, then the compiled pattern — so a
// path-shaped literal is never silently reinterpreted as a pattern it cannot
// match (§6.3, verbatim: "a /regex/ line also matches itself literally").
// Matching is case-insensitive: a budget entry is a phrase a person typed,
// and people do not type consistent case.
//
// An entry whose pattern will not compile degrades to its literal rule alone
// rather than being dropped — the strict parser in control rejects it long
// before here, and if one ever reaches this far the contributor's text is
// still redacted. Silently publishing it is the one outcome not on offer.
func PersonalRules(p PersonalBudget) []Rule {
	var out []Rule
	for _, e := range p.Entries {
		out = append(out, personalEntryRules(e)...)
	}
	return out
}

// personalEntryRules compiles ONE entry, so that a caller validating the
// budget can name the entry that failed.
func personalEntryRules(e PersonalEntry) []Rule {
	raw := strings.TrimSpace(e.Raw)
	if raw == "" {
		return nil
	}
	out := []Rule{{Personal, reDetector{regexp.MustCompile(`(?i)` + regexp.QuoteMeta(raw))}}}
	if !e.IsPattern {
		return out
	}
	re, err := regexp.Compile(`(?i)(?:` + e.Pattern() + `)`)
	if err != nil || re.MatchString("") {
		// An empty-matching pattern would mark every offset in every
		// string; that is not a redaction, it is a corrupted corpus.
		return out
	}
	return append(out, Rule{Personal, reDetector{re}})
}

// labelKeywords are the fixed words the rest of the chain depends on being
// able to READ: every field name, header name, URL parameter, environment
// variable suffix and structural opener that a §6.2 rule anchors on.
//
// The personal budget runs FIRST, so an entry that matches inside one of
// these words redacts part of the label — and the rule that owned the value
// then does not fire at all. Confirmed: a budget of `ken` defeats
// `{"token":…}`, `?token=` and `…_TOKEN=`; `thor` defeats `Authorization`
// and publishes the bearer token; `sword` defeats `{"password":…}`; and worst
// of all `aude` or `local` defeats the CLAUDE.local.md opener, so an entire
// gitignored runbook publishes. Every one of them reports `personal: 1` and
// looks like a successful redaction — silent, not loud, which is what makes
// it worse than a rule that simply missed.
//
// The remedy is the same one this package already applies to sentinels:
// refuse at construction, naming the entry and the word it collided with, and
// let the contributor choose a more specific string.
var labelKeywords = []string{
	// kv-secret field names
	"password", "token", "secret", "credential", "api_key", "admin_token",
	// auth-header names and scheme words
	"authorization", "x-api-key", "x-auth-token", "bearer", "basic",
	// url-token parameter names
	"key", "auth", "access_token", "invite",
	// env-secret name suffixes
	"passwd", "credentials", "apikey", "private_key",
	// claude-local-md's structural opener
	"contents of", "claude.local.md",
}

// checkPersonalEntry refuses an entry whose rules match inside a label
// keyword. The test is "does this rule fire ON the keyword" — which catches a
// literal substring and a pattern alike, because both are compiled to the
// same detector the chain will run.
func checkPersonalEntry(e PersonalEntry) error {
	for _, rule := range personalEntryRules(e) {
		for _, kw := range labelKeywords {
			if len(rule.Detector.Find(kw)) == 0 {
				continue
			}
			return fmt.Errorf("redact: personal entry %q matches inside the label keyword %q: "+
				"the personal rule runs first, so it would redact part of that label and the §6.2 rule "+
				"that owns the value would never fire — publishing the value with a personal count of 1. "+
				"Use a longer or more specific entry", strings.TrimSpace(e.Raw), kw)
		}
	}
	return nil
}
