package check

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/ledger/carbon"
)

// ---- Report ---------------------------------------------------------------

// TestReportOwedWhenAnyLineOwed: a report with an owed line among clean ones
// reports Owed() true; all-clean reports false.
func TestReportOwedWhenAnyLineOwed(t *testing.T) {
	var r Report
	r.Add(Line{Ledger: "carbon", State: StateOK})
	r.Add(Line{Ledger: "contributors", State: StateOK})
	if r.Owed() {
		t.Fatal("all-ok report reports Owed() true")
	}

	r.Add(Line{Ledger: "prompts", State: StateOwed})
	if !r.Owed() {
		t.Fatal("report with an owed line reports Owed() false")
	}
}

// TestReportWarnCountsAsOwed: warn is owed AND near a deadline — it must
// count toward the exit code the same as plain owed.
func TestReportWarnCountsAsOwed(t *testing.T) {
	var r Report
	r.Add(Line{Ledger: "carbon", State: StateWarn})
	if !r.Owed() {
		t.Fatal("a warn line does not count as owed")
	}
}

// TestReportUnknownIsNeverOwed: ruling 21 — a console the CLI couldn't reach
// must never flip the exit code, no matter how many lines are unknown.
func TestReportUnknownIsNeverOwed(t *testing.T) {
	var r Report
	r.Add(Line{Ledger: "carbon", State: StateUnknown})
	r.Add(Line{Ledger: "contributors", State: StateNA})
	if r.Owed() {
		t.Fatal("unknown/n-a report reports Owed() true")
	}
}

// TestReportWriteShapesTheTable: one row per line, each carrying its state's
// symbol, the ledger name and the detail — /end-session's own vocabulary.
func TestReportWriteShapesTheTable(t *testing.T) {
	var r Report
	r.Add(Line{Ledger: "carbon", State: StateOK, Detail: "current through 2026-08-02 (source ada-stargazing)"})
	r.Add(Line{Ledger: "contributors", State: StateOwed, Detail: "3 unaccrued transcript day(s): 2026-08-01…2026-08-03"})
	r.Add(Line{Ledger: "prompts", State: StateUnknown, Detail: "console unreachable"})

	var buf bytes.Buffer
	if err := r.Write(&buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("Write produced %d lines, want 3:\n%s", len(lines), out)
	}
	checks := []struct {
		symbol, ledger, detail string
	}{
		{"✅", "carbon", "current through 2026-08-02"},
		{"⚠️", "contributors", "3 unaccrued transcript day(s)"},
		{"—", "prompts", "console unreachable"},
	}
	for i, c := range checks {
		if !strings.Contains(lines[i], c.symbol) {
			t.Fatalf("line %d = %q, want it to contain symbol %q", i, lines[i], c.symbol)
		}
		if !strings.Contains(lines[i], c.ledger) {
			t.Fatalf("line %d = %q, want it to contain ledger %q", i, lines[i], c.ledger)
		}
		if !strings.Contains(lines[i], c.detail) {
			t.Fatalf("line %d = %q, want it to contain detail %q", i, lines[i], c.detail)
		}
	}
}

// TestReportWriteJSONShape: the wire shape a script reads — {"lines":
// [{"ledger","state","detail"}, ...]}, exactly.
func TestReportWriteJSONShape(t *testing.T) {
	var r Report
	r.Add(Line{Ledger: "carbon", State: StateOK, Detail: "current through 2026-08-02 (source ada-stargazing)"})

	var buf bytes.Buffer
	if err := r.WriteJSON(&buf); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Lines []struct {
			Ledger string `json:"ledger"`
			State  string `json:"state"`
			Detail string `json:"detail"`
		} `json:"lines"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("output = %s, not valid JSON: %v", buf.String(), err)
	}
	if len(out.Lines) != 1 || out.Lines[0].Ledger != "carbon" || out.Lines[0].State != "ok" {
		t.Fatalf("decoded = %+v, want one carbon/ok line", out.Lines)
	}
}

// ---- Carbon -----------------------------------------------------------

// TestCarbonLineCleanWhenCurrent: no unaccrued days at all — clean, naming
// either this source's newest published period end, or (at genesis)
// yesterday.
func TestCarbonLineCleanWhenCurrent(t *testing.T) {
	l := Carbon("ada-stargazing", nil,
		[]carbon.Period{{Start: "2026-07-01", End: "2026-08-02"}}, "2026-08-03", 7)
	if l.Ledger != "carbon" {
		t.Fatalf("ledger = %q, want carbon", l.Ledger)
	}
	if l.State != StateOK {
		t.Fatalf("state = %q, want ok: %+v", l.State, l)
	}
	want := "current through 2026-08-02 (source ada-stargazing)"
	if l.Detail != want {
		t.Fatalf("detail = %q, want %q", l.Detail, want)
	}

	// Genesis: no covered periods and no local usage at all — clean, naming
	// yesterday (the default period_end an accrual run would have used).
	l = Carbon("ada-stargazing", nil, nil, "2026-08-03", 7)
	want = "current through 2026-08-02 (source ada-stargazing)"
	if l.State != StateOK || l.Detail != want {
		t.Fatalf("genesis clean line = %+v, want ok %q", l, want)
	}
}

// TestCarbonLineCountsUnaccruedDays: local usage days not yet covered, none
// older than the horizon, is owed — naming the count and the range.
func TestCarbonLineCountsUnaccruedDays(t *testing.T) {
	l := Carbon("ada-stargazing", []string{"2026-08-01", "2026-08-02"}, nil, "2026-08-03", 7)
	if l.State != StateOwed {
		t.Fatalf("state = %q, want owed: %+v", l.State, l)
	}
	want := "2 unaccrued transcript day(s): 2026-08-01…2026-08-02"
	if l.Detail != want {
		t.Fatalf("detail = %q, want %q", l.Detail, want)
	}
}

// TestCarbonLineNeverCountsToday: a day still being lived in is not owed
// work — today itself must never appear in the unaccrued count.
func TestCarbonLineNeverCountsToday(t *testing.T) {
	l := Carbon("ada-stargazing", []string{"2026-08-03"}, nil, "2026-08-03", 7)
	if l.State != StateOK {
		t.Fatalf("state = %q, want ok (today alone is never owed): %+v", l.State, l)
	}
	if strings.Contains(l.Detail, "2026-08-03") {
		t.Fatalf("detail = %q, must not name today as unaccrued", l.Detail)
	}
}

// TestCarbonLineWarnsPastPruneHorizon: the oldest unaccrued day at or past
// the horizon warns rather than merely owing, and says why.
func TestCarbonLineWarnsPastPruneHorizon(t *testing.T) {
	l := Carbon("ada-stargazing", []string{"2026-07-20"}, nil, "2026-08-03", 7)
	if l.State != StateWarn {
		t.Fatalf("state = %q, want warn: %+v", l.State, l)
	}
	want := "1 unaccrued day(s); the oldest (2026-07-20) is 14 days old — local transcripts are pruned around day 7, and a pruned day can only be published with -extrapolated"
	if l.Detail != want {
		t.Fatalf("detail = %q, want %q", l.Detail, want)
	}

	// Exactly at the horizon boundary: 7 days old is "at or past".
	l = Carbon("ada-stargazing", []string{"2026-07-27"}, nil, "2026-08-03", 7)
	if l.State != StateWarn {
		t.Fatalf("a day exactly %d days old state = %q, want warn (at or past the horizon)", 7, l.State)
	}

	// One day short of the horizon still just owes.
	l = Carbon("ada-stargazing", []string{"2026-07-28"}, nil, "2026-08-03", 7)
	if l.State != StateOwed {
		t.Fatalf("a day one short of the horizon state = %q, want owed", l.State)
	}
}

// ---- Contributors -------------------------------------------------------

// TestContributorsLineNeverOwed: no matter how stale, contributors never
// makes check exit non-zero (§3.2: a check line, no nag hook).
func TestContributorsLineNeverOwed(t *testing.T) {
	now := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	ages := []time.Duration{0, time.Hour, 24 * time.Hour, 40 * 24 * time.Hour, 1000 * 24 * time.Hour}
	for _, age := range ages {
		l := Contributors(now.Add(-age), now)
		if l.State == StateOwed || l.State == StateWarn {
			t.Fatalf("age %v: state = %q, want never owed/warn", age, l.State)
		}
	}
	// Genesis: no snapshot published yet.
	l := Contributors(time.Time{}, now)
	if l.State == StateOwed || l.State == StateWarn {
		t.Fatalf("genesis: state = %q, want never owed/warn", l.State)
	}
}

// TestContributorsLineReportsAge: the line names how old the snapshot is —
// staleness is reported, even though it never nags.
func TestContributorsLineReportsAge(t *testing.T) {
	now := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)

	l := Contributors(now.Add(-40*24*time.Hour), now)
	if !strings.Contains(l.Detail, "40 days ago") {
		t.Fatalf("detail = %q, want it to name 40 days ago", l.Detail)
	}
	if l.State != StateOK {
		t.Fatalf("state = %q, want ok", l.State)
	}

	l = Contributors(now.Add(-3*time.Hour), now)
	if !strings.Contains(l.Detail, "ago") {
		t.Fatalf("detail = %q, want an age", l.Detail)
	}

	l = Contributors(time.Time{}, now)
	if l.State != StateNA {
		t.Fatalf("genesis state = %q, want n/a", l.State)
	}
	if l.Detail == "" {
		t.Fatal("genesis detail is empty")
	}
}

// ---- Prompts --------------------------------------------------------------

// TestPromptsLineSilentWithoutAStore: §3.3 makes publishing a contributor's
// own choice — a machine with no registry state gets n/a, never owed, no
// matter what the (unused) id arguments say.
func TestPromptsLineSilentWithoutAStore(t *testing.T) {
	l := Prompts(false, []string{"a", "b"}, nil, 5)
	if l.Ledger != "prompts" {
		t.Fatalf("ledger = %q, want prompts", l.Ledger)
	}
	if l.State != StateNA {
		t.Fatalf("state = %q, want n/a", l.State)
	}
	want := "this machine has no prompt corpus — publishing is a contributor's own choice"
	if l.Detail != want {
		t.Fatalf("detail = %q, want %q", l.Detail, want)
	}
}

// TestPromptsLineCleanWhenAllPublishedAndSummarised covers both clean
// wordings: a store with nothing local yet ("no local sessions to
// publish"), and a store whose every local session is both published and
// summarised ("<n> session(s) published and summarised").
func TestPromptsLineCleanWhenAllPublishedAndSummarised(t *testing.T) {
	l := Prompts(true, nil, nil, 0)
	if l.State != StateOK {
		t.Fatalf("nothing-local state = %q, want ok", l.State)
	}
	if want := "no local sessions to publish"; l.Detail != want {
		t.Fatalf("nothing-local detail = %q, want %q", l.Detail, want)
	}

	l = Prompts(true, []string{"a", "b"}, []string{"b", "a"}, 0)
	if l.State != StateOK {
		t.Fatalf("clean state = %q, want ok: %+v", l.State, l)
	}
	if want := "2 session(s) published and summarised"; l.Detail != want {
		t.Fatalf("clean detail = %q, want %q", l.Detail, want)
	}
}

// TestPromptsLineOwedOnUnpublishedSessions: a local session absent from the
// published corpus is real owed work, named by count.
func TestPromptsLineOwedOnUnpublishedSessions(t *testing.T) {
	l := Prompts(true, []string{"a", "b", "c"}, []string{"a"}, 0)
	if l.State != StateOwed {
		t.Fatalf("state = %q, want owed: %+v", l.State, l)
	}
	want := "2 local session(s) not in the published corpus"
	if l.Detail != want {
		t.Fatalf("detail = %q, want %q", l.Detail, want)
	}
}

// TestPromptsLineOwedOnUnsummarisedSessions: every local session published,
// but the corpus carries no Haiku summary for some — the no-key or
// interrupted-build gap.
func TestPromptsLineOwedOnUnsummarisedSessions(t *testing.T) {
	l := Prompts(true, []string{"a"}, []string{"a"}, 1)
	if l.State != StateOwed {
		t.Fatalf("state = %q, want owed: %+v", l.State, l)
	}
	want := "1 published session(s) have no summary — rebuild with ANTHROPIC_API_KEY set, then publish"
	if l.Detail != want {
		t.Fatalf("detail = %q, want %q", l.Detail, want)
	}
}

// TestPromptsLineOwedOnBoth: unpublished AND unsummarised at once joins both
// clauses rather than picking one.
func TestPromptsLineOwedOnBoth(t *testing.T) {
	l := Prompts(true, []string{"a", "b"}, []string{"a"}, 1)
	if l.State != StateOwed {
		t.Fatalf("state = %q, want owed: %+v", l.State, l)
	}
	for _, want := range []string{
		"1 local session(s) not in the published corpus",
		"1 published session(s) have no summary — rebuild with ANTHROPIC_API_KEY set, then publish",
	} {
		if !strings.Contains(l.Detail, want) {
			t.Fatalf("detail = %q, want it to contain %q", l.Detail, want)
		}
	}
}

// TestPromptsLineNeverReadsTranscriptContent: the producer is pure and takes
// only ids and a count — there is no seam for it to read content through,
// and its output must depend on nothing but set membership and counts, never
// on what an id or a count "looks like". A crafted id embedding what would
// be a leak if this function ever inspected bytes must produce EXACTLY the
// same shape of line as an innocuous one, and the id text itself must never
// appear verbatim in the detail.
func TestPromptsLineNeverReadsTranscriptContent(t *testing.T) {
	suspicious := "sk-live-should-never-be-echoed-0000000000000000"
	l := Prompts(true, []string{suspicious}, nil, 0)
	if l.State != StateOwed {
		t.Fatalf("state = %q, want owed", l.State)
	}
	if strings.Contains(l.Detail, suspicious) {
		t.Fatalf("detail = %q, leaked the id's own text — the producer must reason about ids as opaque, counted values only", l.Detail)
	}
	want := "1 local session(s) not in the published corpus"
	if l.Detail != want {
		t.Fatalf("detail = %q, want the same count-only wording as any other single unpublished id: %q", l.Detail, want)
	}
}
