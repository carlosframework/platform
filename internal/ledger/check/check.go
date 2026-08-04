// Package check computes carlos ledger check's report — spec §5.3's
// freshness verb: which ledgers have real OWED work, never mere file age.
//
// The package is pure: no network, no console, no filesystem. `carlos
// ledger check` does the chain reads and the local transcript scan, and
// hands what it found to the Line producers below.
package check

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/carlosframework/platform/internal/ledger/carbon"
)

// State is one line's freshness verdict.
type State string

const (
	StateOK      State = "ok"
	StateOwed    State = "owed"
	StateWarn    State = "warn"    // owed AND near a deadline
	StateUnknown State = "unknown" // could not be determined — never owed
	StateNA      State = "n/a"
)

// Line is one ledger's row in the report.
type Line struct {
	Ledger string `json:"ledger"`
	State  State  `json:"state"`
	Detail string `json:"detail"`
}

// Report is the whole check: one Line per ledger this binary knows how to
// check. Plans 4-5 (prompts, access) extend it by adding a Line producer and
// one call site — the whole reason this is a type and not a fmt.Printf.
type Report struct {
	Lines []Line `json:"lines"`
}

// Add appends one line, in call order — which is print order too: the CLI
// decides the order by which producer it calls first.
func (r *Report) Add(l Line) { r.Lines = append(r.Lines, l) }

// Owed reports whether ANY line names real owed work. Ruling 21/22: unknown
// is deliberately never owed (a nag that fires on a flaky console trains
// people to ignore it), and Contributors below never returns Owed or Warn at
// all — so the only two states that can ever flip this true are StateOwed
// and StateWarn.
func (r Report) Owed() bool {
	for _, l := range r.Lines {
		if l.State == StateOwed || l.State == StateWarn {
			return true
		}
	}
	return false
}

// symbol is the one glyph Write renders per state — /end-session's own
// vocabulary (spec §7: "✅ clear / ⚠️ owed / — n/a"), reused rather than
// invented fresh. Unknown gets the same dash as n/a: neither is something a
// reader needs to act on right now.
func symbol(s State) string {
	switch s {
	case StateOK:
		return "✅"
	case StateOwed, StateWarn:
		return "⚠️"
	default:
		return "—"
	}
}

// Write renders the report as a tight table, one row per ledger: symbol,
// ledger name, detail — matching /end-session's own report shape.
func (r Report) Write(w io.Writer) error {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	for _, l := range r.Lines {
		if _, err := fmt.Fprintf(tw, "%s\t%s\t%s\n", symbol(l.State), l.Ledger, l.Detail); err != nil {
			return err
		}
	}
	return tw.Flush()
}

// WriteJSON renders the report as the wire shape a script reads:
// {"lines": [{"ledger","state","detail"}, ...]}.
func (r Report) WriteJSON(w io.Writer) error {
	return json.NewEncoder(w).Encode(r)
}

// dateLayout matches carbon's own — check reasons about the same whole UTC
// days carbon publishes.
const dateLayout = "2006-01-02"

// Carbon is pure: the caller does the console read and the local transcript
// scan and hands in what it found. days are local transcript days with
// usage (already deduped — carbon.Scan.DaysWithUsage); covered are THIS
// source's already-published periods (carbon.Periods, already filtered to
// this source); today is excluded from "owed" by carbon.UnaccruedDays
// itself — a day still being lived in is not owed work.
func Carbon(source string, days []string, covered []carbon.Period, today string, horizonDays int) Line {
	unaccrued := carbon.UnaccruedDays(days, covered, today)
	if len(unaccrued) == 0 {
		return Line{Ledger: "carbon", State: StateOK,
			Detail: fmt.Sprintf("current through %s (source %s)", currentThrough(covered, today), source)}
	}

	oldest, newest := unaccrued[0], unaccrued[len(unaccrued)-1]
	age := ageDays(oldest, today)
	if age >= horizonDays {
		return Line{Ledger: "carbon", State: StateWarn, Detail: fmt.Sprintf(
			"%d unaccrued day(s); the oldest (%s) is %d days old — local transcripts are pruned around day %d, and a pruned day can only be published with -extrapolated",
			len(unaccrued), oldest, age, horizonDays)}
	}
	return Line{Ledger: "carbon", State: StateOwed, Detail: fmt.Sprintf(
		"%d unaccrued transcript day(s): %s…%s", len(unaccrued), oldest, newest)}
}

// currentThrough mirrors runLedgerCarbonAccrue's own "nothing to accrue"
// fallback: this source's newest published period end if it has one, else
// the day before today (yesterday) — the default period_end an accrual run
// would have used.
func currentThrough(covered []carbon.Period, today string) string {
	if len(covered) > 0 {
		// covered[len(covered)-1].End is the newest end only because
		// per-source periods are non-overlapping (enforced by the accrue
		// tool's refusal, maintained in internal/ledger/carbon).
		return covered[len(covered)-1].End
	}
	t, err := time.Parse(dateLayout, today)
	if err != nil {
		return today
	}
	return t.AddDate(0, 0, -1).Format(dateLayout)
}

// ageDays is how many whole days separate two YYYY-MM-DD UTC days. Both
// arguments are always this package's own dateLayout in practice (days from
// carbon.Scan, today from the CLI's own clock) — a parse failure answers 0
// rather than panicking, since a bad age is a cosmetic wrong number, never a
// wrong state (age only ever WIDENS owed into warn, and 0 is the narrowest
// possible answer).
func ageDays(day, today string) int {
	d, err1 := time.Parse(dateLayout, day)
	n, err2 := time.Parse(dateLayout, today)
	if err1 != nil || err2 != nil {
		return 0
	}
	return int(n.Sub(d).Hours() / 24)
}

// Contributors NEVER returns an owed or warn state (§3.2, ruling 22:
// "staleness costs nothing — a check line, no nag hook"). updatedAt is the
// zero Time at genesis (no snapshot published yet). Every OTHER failure a
// caller might hit reading the head entry (an unreachable console, an
// unparseable payload) belongs to StateUnknown — which this function never
// produces, because only the caller knows whether a failure was that kind or
// a genuine "nothing published yet".
func Contributors(updatedAt, now time.Time) Line {
	if updatedAt.IsZero() {
		return Line{Ledger: "contributors", State: StateNA, Detail: "no snapshot published yet"}
	}
	age := now.Sub(updatedAt)
	if age < 0 {
		age = 0
	}
	days := int(age / (24 * time.Hour))
	var detail string
	switch {
	case days >= 2:
		detail = fmt.Sprintf("updated %d days ago", days)
	case days == 1:
		detail = "updated 1 day ago"
	default:
		detail = fmt.Sprintf("updated %dh ago", int(age/time.Hour))
	}
	return Line{Ledger: "contributors", State: StateOK, Detail: detail}
}

// Prompts is §5.3's freshness for the registry: sessions present locally but
// ABSENT or UNSUMMARISED in the published corpus — closing Eleven's
// documented gap where a recently published corpus with skipped summaries
// passed silently because the check only looked at a build timestamp.
//
// hasStore is the opt-in gate. §3.3 makes publishing a contributor's own
// choice, so a machine with no registry state hears NOTHING — the nudge
// follows that choice and never precedes it (ruling 12). Every failure the
// caller might hit reading the head entry belongs to StateUnknown, which
// this function never produces: only the caller knows whether a failure was
// that kind or a genuine, answerable fact about local/published state.
//
// This function is pure and does no I/O: localIDs, publishedIDs and
// unsummarised are already-resolved facts handed in by the caller, which is
// what makes it fast (no content read, no redaction pass, no Haiku call) and
// makes its six wordings exhaustively testable without a filesystem or a
// console in the picture.
func Prompts(hasStore bool, localIDs, publishedIDs []string, unsummarised int) Line {
	if !hasStore {
		return Line{Ledger: "prompts", State: StateNA,
			Detail: "this machine has no prompt corpus — publishing is a contributor's own choice"}
	}
	if len(localIDs) == 0 {
		return Line{Ledger: "prompts", State: StateOK, Detail: "no local sessions to publish"}
	}

	published := make(map[string]bool, len(publishedIDs))
	for _, id := range publishedIDs {
		published[id] = true
	}
	var unpublished int
	for _, id := range localIDs {
		if !published[id] {
			unpublished++
		}
	}

	if unpublished == 0 && unsummarised == 0 {
		return Line{Ledger: "prompts", State: StateOK,
			Detail: fmt.Sprintf("%d session(s) published and summarised", len(localIDs))}
	}

	var clauses []string
	if unpublished > 0 {
		clauses = append(clauses, fmt.Sprintf("%d local session(s) not in the published corpus", unpublished))
	}
	if unsummarised > 0 {
		clauses = append(clauses, fmt.Sprintf("%d published session(s) have no summary — rebuild with ANTHROPIC_API_KEY set, then publish", unsummarised))
	}
	return Line{Ledger: "prompts", State: StateOwed, Detail: strings.Join(clauses, "; ")}
}
