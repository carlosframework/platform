package control

import (
	"bufio"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/carlosframework/platform/internal/ledger/prompts/redact"
)

// Personal and PersonalEntry are ALIASES to redact's types, not a second
// declaration. The plan calls for a `control.Personal{Entries []PersonalEntry}`
// shape, but Task 2/3's binding amendment is explicit: the budget type is
// redact.PersonalBudget (redact.Personal is already spoken for — it is the
// published Category constant), and this package must consume or convert to
// it rather than declare a second Personal type that the caller then has to
// convert between. An alias is the zero-cost way to satisfy the plan's
// function signature (ParsePersonal returns a `Personal`) while keeping
// exactly one Personal-budget type in the whole module.
type Personal = redact.PersonalBudget
type PersonalEntry = redact.PersonalEntry

// Contract on PersonalEntry.Raw, for whoever builds leakscan's Config.Literals
// from a parsed Personal budget (Task 6): Raw is the line EXACTLY as the
// contributor wrote it, slashes and all (redact/personal.go's own doc on the
// field, restated here because this is the package that hands entries to a
// caller outside redact). For a literal entry Raw IS the literal text — use
// it as-is. For a `/re/` line (IsPattern true) Raw is `/re/` WITH the
// delimiting slashes; a leakscan literal built from Raw unchanged would
// search for the four-character string "/re/" rather than the three-character
// pattern text, matching nothing real. Strip one leading and one trailing
// byte (e.Pattern(), which already does exactly this) before adding it to a
// literal set — and note a `/re/` line still needs its LITERAL form (Raw
// itself) in that same set too, because §6.3 says a slash-wrapped line
// "also matches itself literally".

// ParsePersonal is strict: a `/re/` line whose pattern will not compile, or a
// line that is nothing but an empty slash pair (`//` — see
// redact.ParsePersonalEntry's doc: "`//` is an empty pattern... so it stays a
// literal", and a literal of two slashes matches inside almost every URL in
// a transcript, which is not a redaction budget, it is corpus-wide noise), is
// a hard error naming the line.
//
// Label-keyword collision (a personal entry that would redact part of a
// label the rest of the §6.2 chain depends on reading, disarming the rule
// that owns the value — see redact's labelKeywords) is validated HERE too,
// by calling redact.New(p, nil) once the file is fully parsed and discarding
// the *Redactor it returns. That check's rule list (labelKeywords) is
// unexported in redact on purpose — it is the chain's own list of the words
// its rules anchor on, and a second, hand-copied list in this package would
// drift the moment a rule's label changed. Calling the real validator is the
// "ensure the error path from New is legible" option from the Task 2/3
// binding amendment, chosen over duplicating the list because there is
// exactly one definition of "collides with a label" and it lives in redact.
// The error redact.New returns already names the entry and the keyword it
// hit, so it is wrapped, not rewritten.
func ParsePersonal(r io.Reader) (Personal, error) {
	var p Personal
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if line == "//" {
			return Personal{}, fmt.Errorf("control: personal line %d: %q is an empty entry — "+
				"a personal budget line must name something to redact, and an empty /re/ "+
				"degrades to a literal match on the two slashes themselves", n, line)
		}
		e := redact.ParsePersonalEntry(line)
		if e.IsPattern {
			re, err := regexp.Compile(`(?i)(?:` + e.Pattern() + `)`)
			if err != nil {
				return Personal{}, fmt.Errorf("control: personal line %d: pattern %q does not compile: %w", n, line, err)
			}
			// An empty-MATCHING pattern (e.g. /(a)?/) compiles fine but is not
			// the same failure as "//" — it isn't a bare empty pattern, it's a
			// pattern that CAN match zero characters. redact's own
			// personalEntryRules silently drops any pattern rule that matches
			// "" (re.MatchString("")), on the grounds that a pattern matching
			// every offset in every string is not a redaction. That drop is
			// SILENT: the contributor's budget entry compiles, the literal rule
			// alone survives, and the pattern half vanishes with no error and
			// no published count — and because leakscan's literal for a `/re/`
			// entry is the slashed or unslashed TEXT, not the pattern's
			// semantics, it cannot catch what the vanished rule would have.
			// Reject here, same as "//": both are patterns that promise
			// redaction and deliver none.
			if re.MatchString("") {
				return Personal{}, fmt.Errorf("control: personal line %d: pattern %q matches the empty string — "+
					"redact silently drops an empty-matching pattern rule rather than publish every offset in every "+
					"string, so this entry's pattern half would redact nothing and count nothing; "+
					"use a pattern that requires at least one character", n, line)
			}
		}
		p.Entries = append(p.Entries, e)
	}
	if err := sc.Err(); err != nil {
		return Personal{}, fmt.Errorf("control: read personal: %w", err)
	}
	if _, err := redact.New(p, nil); err != nil {
		return Personal{}, fmt.Errorf("control: personal budget: %w", err)
	}
	return p, nil
}
