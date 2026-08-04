package redact

import (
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
		raw := strings.TrimSpace(e.Raw)
		if raw == "" {
			continue
		}
		out = append(out, Rule{Personal, reDetector{{
			re: regexp.MustCompile(`(?i)` + regexp.QuoteMeta(raw)),
		}}})
		if !e.IsPattern {
			continue
		}
		re, err := regexp.Compile(`(?i)(?:` + e.Pattern() + `)`)
		if err != nil || re.MatchString("") {
			// An empty-matching pattern would mark every offset in every
			// string; that is not a redaction, it is a corrupted corpus.
			continue
		}
		out = append(out, Rule{Personal, reDetector{{re: re}}})
	}
	return out
}
