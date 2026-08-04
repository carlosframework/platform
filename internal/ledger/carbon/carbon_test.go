package carbon

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/ledger"
)

const testSource = "ada-stargazing"

func mustPayload(t *testing.T, u Usage, p Period, source, basis, note string) Payload {
	t.Helper()
	pl, err := BuildPayload(u, p, source, basis, note)
	if err != nil {
		t.Fatalf("BuildPayload(%+v, %+v): %v", u, p, err)
	}
	return pl
}

// step wraps a payload as a chain Step the way ledger.Walk would hand it over.
func step(t *testing.T, key string, payload any) ledger.Step {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return ledger.Step{
		Key:    key,
		SHA256: strings.Repeat("0", 64),
		Entry:  ledger.Entry{Schema: ledger.Schema, Ledger: "carbon", Payload: raw},
	}
}

func sampleUsage() Usage {
	return Usage{Sessions: 4, OutputTokens: 3521, FreshInputTokens: 1353, CacheReadTokens: 5168, Messages: 6}
}

// TestKGDerivedFromOutputTokensOnly is ruling 7 as an assertion: Eleven's
// factors are per OUTPUT token, and moving fresh-input or cache-read by any
// amount must leave every kilogram figure byte-identical. Multiplying input
// would be inventing a methodology while claiming someone else's.
func TestKGDerivedFromOutputTokensOnly(t *testing.T) {
	p := Period{Start: "2026-08-01", End: "2026-08-03"}
	base := mustPayload(t, sampleUsage(), p, testSource, "measured", "")

	moved := sampleUsage()
	moved.FreshInputTokens = 999_999_999
	moved.CacheReadTokens = 123_456_789
	other := mustPayload(t, moved, p, testSource, "measured", "")

	if base.KgLow != other.KgLow || base.KgCentral != other.KgCentral || base.KgHigh != other.KgHigh {
		t.Fatalf("moving input tokens changed the kilograms: %v/%v/%v vs %v/%v/%v",
			base.KgLow, base.KgCentral, base.KgHigh, other.KgLow, other.KgCentral, other.KgHigh)
	}
	// And the derivation itself, spelled out rather than re-implemented.
	if base.KgCentral != 0.001937 {
		t.Fatalf("kg_central = %v, want 0.001937 (3521 output tokens x 0.55 mg / 1e6)", base.KgCentral)
	}
	if base.KgLow != 0.000352 {
		t.Fatalf("kg_low = %v, want 0.000352", base.KgLow)
	}
	if base.KgHigh != 0.010563 {
		t.Fatalf("kg_high = %v, want 0.010563", base.KgHigh)
	}
}

// TestKGRoundingIsDeterministic: six decimals so two machines computing the
// same period agree byte-for-byte, and so re-marshalling never drifts.
func TestKGRoundingIsDeterministic(t *testing.T) {
	p := Period{Start: "2026-08-01", End: "2026-08-01"}
	u := Usage{Sessions: 1, OutputTokens: 1_234_567, Messages: 1}
	pl := mustPayload(t, u, p, testSource, "measured", "")

	// 1234567 * 0.55 / 1e6 = 0.67901185 -> 0.679012
	if pl.KgCentral != 0.679012 {
		t.Fatalf("kg_central = %v, want 0.679012", pl.KgCentral)
	}
	raw, err := json.Marshal(pl)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"kg_central":0.679012`) {
		t.Fatalf("marshalled kg_central is not the rounded value: %s", raw)
	}
	round, err := ParsePayload(json.RawMessage(raw))
	if err != nil {
		t.Fatal(err)
	}
	if round.KgCentral != pl.KgCentral || round.KgLow != pl.KgLow || round.KgHigh != pl.KgHigh {
		t.Fatalf("kilograms drifted through a marshal/parse round trip: %+v vs %+v", round, pl)
	}
	// Same inputs, second run: identical bytes.
	again, err := json.Marshal(mustPayload(t, u, p, testSource, "measured", ""))
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != string(raw) {
		t.Fatalf("two builds of the same period differ:\n%s\n%s", raw, again)
	}
}

func TestPayloadValidRejectsUnknownBasis(t *testing.T) {
	if _, err := BuildPayload(sampleUsage(), Period{Start: "2026-08-01", End: "2026-08-03"}, testSource, "guessed", "how"); err == nil {
		t.Fatal("basis \"guessed\" was accepted")
	}
	pl := mustPayload(t, sampleUsage(), Period{Start: "2026-08-01", End: "2026-08-03"}, testSource, "measured", "")
	pl.Basis = "vibes"
	err := pl.Valid()
	if err == nil {
		t.Fatal("Valid() accepted basis \"vibes\"")
	}
	if !strings.Contains(err.Error(), "vibes") {
		t.Fatalf("error %q does not name the bad basis", err)
	}
}

func TestPayloadValidRejectsReversedPeriod(t *testing.T) {
	_, err := BuildPayload(sampleUsage(), Period{Start: "2026-08-03", End: "2026-08-01"}, testSource, "measured", "")
	if err == nil {
		t.Fatal("a period ending before it starts was accepted")
	}
	if !strings.Contains(err.Error(), "2026-08-03") || !strings.Contains(err.Error(), "2026-08-01") {
		t.Fatalf("error %q does not name both ends of the period", err)
	}
}

// TestPayloadValidRejectsFuturePeriod: a period that has not finished cannot
// have been measured — on the WRITE path. See the read-path half below for
// why the same check must not run in Valid().
func TestPayloadValidRejectsFuturePeriod(t *testing.T) {
	tomorrow := time.Now().UTC().AddDate(0, 0, 1).Format(dateLayout)
	_, err := BuildPayload(sampleUsage(), Period{Start: tomorrow, End: tomorrow}, testSource, "measured", "")
	if err == nil {
		t.Fatalf("a period ending %s (tomorrow) was accepted", tomorrow)
	}
	if !strings.Contains(err.Error(), tomorrow) {
		t.Fatalf("error %q does not name the future date", err)
	}
	// Yesterday — the default period end — is fine, and so is today.
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format(dateLayout)
	if _, err := BuildPayload(sampleUsage(), Period{Start: yesterday, End: yesterday}, testSource, "measured", ""); err != nil {
		t.Fatalf("yesterday was refused: %v", err)
	}
	today := time.Now().UTC().Format(dateLayout)
	if _, err := BuildPayload(sampleUsage(), Period{Start: today, End: today}, testSource, "measured", ""); err != nil {
		t.Fatalf("today was refused: %v — an operator may deliberately accrue a partial day", err)
	}
}

// TestReadPathIsClockFree is the other half, and the more important one.
// Periods() parses EVERY entry in the chain, including rows other sources
// wrote, and all-or-nothing accounting turns a single refusal into "this
// whole chain is unaccountable". If the future check ran on the read path, a
// machine whose clock lagged — or one legitimately reading a row appended
// minutes ago from a timezone-confused peer — could not accrue at all, and
// the error would blame the chain for the clock.
func TestReadPathIsClockFree(t *testing.T) {
	tomorrow := time.Now().UTC().AddDate(0, 0, 1).Format(dateLayout)
	nextYear := time.Now().UTC().AddDate(1, 0, 0).Format(dateLayout)

	for _, end := range []string{tomorrow, nextYear} {
		// Built by hand, because BuildPayload is exactly what refuses it.
		pl := mustPayload(t, sampleUsage(), Period{Start: "2026-08-01", End: "2026-08-03"}, testSource, "measured", "")
		pl.PeriodStart, pl.PeriodEnd = end, end
		if err := pl.Valid(); err != nil {
			t.Fatalf("Valid() refused a row dated %s: %v — Valid must be clock-free", end, err)
		}
		raw, err := json.Marshal(pl)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ParsePayload(raw); err != nil {
			t.Fatalf("ParsePayload refused a row dated %s: %v", end, err)
		}
		// And the whole-chain scan accounts for it rather than refusing.
		got, err := Periods([]ledger.Step{step(t, "entries/0001.json", pl)}, testSource)
		if err != nil {
			t.Fatalf("Periods refused a chain holding a row dated %s: %v — one peer's clock must not lock this machine out of accruing", end, err)
		}
		if len(got) != 1 || got[0].End != end {
			t.Fatalf("Periods returned %v, want the single period ending %s", got, end)
		}
	}
}

// TestPayloadValidRequiresNoteOnExtrapolated: an estimate with no stated
// method is a number pretending to be a measurement.
func TestPayloadValidRequiresNoteOnExtrapolated(t *testing.T) {
	p := Period{Start: "2026-07-01", End: "2026-07-07"}
	if _, err := BuildPayload(sampleUsage(), p, testSource, "extrapolated", ""); err == nil {
		t.Fatal("an extrapolated row with no note was accepted")
	}
	if _, err := BuildPayload(sampleUsage(), p, testSource, "extrapolated", "   "); err == nil {
		t.Fatal("an extrapolated row with a whitespace note was accepted")
	}
	if _, err := BuildPayload(sampleUsage(), p, testSource, "extrapolated", "scaled from the following week's daily mean"); err != nil {
		t.Fatalf("an extrapolated row with a real note was refused: %v", err)
	}
	// A measured row needs no note.
	if _, err := BuildPayload(sampleUsage(), p, testSource, "measured", ""); err != nil {
		t.Fatalf("a measured row with no note was refused: %v", err)
	}
}

func TestPayloadValidRejectsOversizeNote(t *testing.T) {
	p := Period{Start: "2026-07-01", End: "2026-07-07"}
	_, err := BuildPayload(sampleUsage(), p, testSource, "measured", strings.Repeat("n", MaxNote+1))
	if err == nil {
		t.Fatal("an over-cap note was accepted")
	}
}

// TestPeriodsRejectsUnaccountableEntry: all-or-nothing chain accounting. An
// entry this package cannot read as a carbon row means the dedup decision
// would be made against a partial chain — which is not a dedup decision.
func TestPeriodsRejectsUnaccountableEntry(t *testing.T) {
	good := mustPayload(t, sampleUsage(), Period{Start: "2026-08-01", End: "2026-08-03"}, testSource, "measured", "")

	for _, tc := range []struct {
		name string
		bad  any
	}{
		{"not an object", "just a string"},
		{"missing period", map[string]any{"source": testSource, "basis": "measured"}},
		{"nonsense dates", map[string]any{"period_start": "yesterday", "period_end": "today", "source": testSource, "basis": "measured"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := []ledger.Step{
				step(t, "ledgers/x/app/carbon/entries/0002.json", good),
				step(t, "ledgers/x/app/carbon/entries/0001.json", tc.bad),
			}
			got, err := Periods(steps, testSource)
			if err == nil {
				t.Fatalf("Periods accepted an unaccountable entry, returning %v", got)
			}
			if got != nil {
				t.Fatalf("Periods returned a partial accumulator alongside its error: %v", got)
			}
			if !strings.Contains(err.Error(), "0001.json") {
				t.Fatalf("error %q does not name the offending key", err)
			}
		})
	}
}

// TestPeriodsIgnoresOtherSources: ruling 5 — the watermark is per source
// label. A global watermark would let the first machine to accrue lock out
// every other machine.
func TestPeriodsIgnoresOtherSources(t *testing.T) {
	mine := mustPayload(t, sampleUsage(), Period{Start: "2026-08-01", End: "2026-08-02"}, testSource, "measured", "")
	// Another machine's period deliberately runs LATER than this source's
	// and overlaps it: a global watermark would leave this source unable to
	// accrue at all.
	theirs := mustPayload(t, sampleUsage(), Period{Start: "2026-08-01", End: "2026-08-03"}, "bea-foraging", "measured", "")
	older := mustPayload(t, sampleUsage(), Period{Start: "2026-07-20", End: "2026-07-31"}, testSource, "measured", "")

	steps := []ledger.Step{
		step(t, "entries/0003.json", theirs),
		step(t, "entries/0002.json", mine),
		step(t, "entries/0001.json", older),
	}
	got, err := Periods(steps, testSource)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("Periods returned %v, want only this source's two periods", got)
	}
	// Ascending by start, so the newest period is the last one — which is
	// what NextStart is asked about.
	if got[0].Start != "2026-07-20" || got[1].Start != "2026-08-01" {
		t.Fatalf("Periods returned %v, want ascending by start", got)
	}
	if next := NextStart(got[len(got)-1]); next != "2026-08-03" {
		t.Fatalf("NextStart(newest) = %q, want 2026-08-03", next)
	}
}

func TestOverlapsCatchesPartialIntersection(t *testing.T) {
	base := Period{Start: "2026-08-05", End: "2026-08-10"}
	for _, tc := range []struct {
		name string
		q    Period
		want bool
	}{
		{"identical", Period{"2026-08-05", "2026-08-10"}, true},
		{"contained", Period{"2026-08-06", "2026-08-07"}, true},
		{"containing", Period{"2026-08-01", "2026-08-31"}, true},
		{"overlaps the start", Period{"2026-08-01", "2026-08-05"}, true},
		{"overlaps the end", Period{"2026-08-10", "2026-08-12"}, true},
		{"straddles the start", Period{"2026-08-03", "2026-08-06"}, true},
		{"straddles the end", Period{"2026-08-09", "2026-08-14"}, true},
		{"the day before", Period{"2026-08-01", "2026-08-04"}, false},
		{"the day after", Period{"2026-08-11", "2026-08-20"}, false},
		{"a single day inside", Period{"2026-08-08", "2026-08-08"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := base.Overlaps(tc.q); got != tc.want {
				t.Fatalf("%v.Overlaps(%v) = %v, want %v", base, tc.q, got, tc.want)
			}
			// Overlap is symmetric, and a one-sided implementation is the
			// classic way to miss half the intersections.
			if got := tc.q.Overlaps(base); got != tc.want {
				t.Fatalf("%v.Overlaps(%v) = %v, want %v (asymmetric)", tc.q, base, got, tc.want)
			}
		})
	}
}

func TestUnaccruedDaysExcludesCoveredPeriods(t *testing.T) {
	days := []string{"2026-08-01", "2026-08-02", "2026-08-03", "2026-08-04", "2026-08-05"}
	covered := []Period{{"2026-08-01", "2026-08-02"}, {"2026-08-04", "2026-08-04"}}

	got := UnaccruedDays(days, covered, "2026-08-05")
	want := []string{"2026-08-03"}
	if len(got) != len(want) || got[0] != want[0] {
		t.Fatalf("UnaccruedDays = %v, want %v — today is never owed and covered days are not", got, want)
	}

	// Nothing covered: everything before today.
	got = UnaccruedDays(days, nil, "2026-08-05")
	if len(got) != 4 || got[0] != "2026-08-01" || got[3] != "2026-08-04" {
		t.Fatalf("UnaccruedDays with nothing covered = %v, want the four days before today", got)
	}
	// All covered: nothing owed.
	if got := UnaccruedDays(days, []Period{{"2026-08-01", "2026-08-05"}}, "2026-08-05"); len(got) != 0 {
		t.Fatalf("UnaccruedDays with everything covered = %v, want none", got)
	}
}

func TestNextStartIsTheDayAfter(t *testing.T) {
	for _, tc := range []struct{ end, want string }{
		{"2026-08-03", "2026-08-04"},
		{"2026-08-31", "2026-09-01"},
		{"2026-12-31", "2027-01-01"},
		{"2028-02-28", "2028-02-29"}, // a leap year, so the arithmetic is real
	} {
		if got := NextStart(Period{Start: "2026-01-01", End: tc.end}); got != tc.want {
			t.Fatalf("NextStart(end %s) = %q, want %q", tc.end, got, tc.want)
		}
	}
	if got := NextStart(Period{Start: "x", End: "not-a-date"}); got != "" {
		t.Fatalf("NextStart of an unparseable period = %q, want the empty string", got)
	}
}

func TestPeriodValidRejectsMalformedDates(t *testing.T) {
	for _, p := range []Period{
		{"", "2026-08-03"},
		{"2026-08-01", ""},
		{"2026-8-1", "2026-08-03"},
		{"2026-02-30", "2026-03-01"},
		{"20260801", "20260803"},
	} {
		if err := p.Valid(); err == nil {
			t.Fatalf("Period%v was accepted", p)
		}
	}
	if err := (Period{"2026-08-01", "2026-08-01"}).Valid(); err != nil {
		t.Fatalf("a single-day period was refused: %v", err)
	}
}

// TestParsePayloadToleratesAdditiveFields: wire shapes are additive forever.
// A row written by a later version must still parse here.
func TestParsePayloadToleratesAdditiveFields(t *testing.T) {
	pl := mustPayload(t, sampleUsage(), Period{Start: "2026-08-01", End: "2026-08-03"}, testSource, "measured", "")
	raw, err := json.Marshal(pl)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m["water_litres"] = json.RawMessage(`12.5`)
	grown, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParsePayload(grown)
	if err != nil {
		t.Fatalf("a payload with one added field was refused: %v", err)
	}
	if got.KgCentral != pl.KgCentral || got.PeriodStart != pl.PeriodStart {
		t.Fatalf("parsed %+v, want the same row back", got)
	}
}

// TestParsePayloadRejectsKilogramsThatDoNotFollow: kg_* are derived numbers
// and the entry publishes the factors that derived them, so a reader can
// check the arithmetic without trusting the writer. This package does.
func TestParsePayloadRejectsKilogramsThatDoNotFollow(t *testing.T) {
	pl := mustPayload(t, sampleUsage(), Period{Start: "2026-08-01", End: "2026-08-03"}, testSource, "measured", "")
	pl.KgCentral = 42
	raw, err := json.Marshal(pl)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParsePayload(raw); err == nil {
		t.Fatal("a row whose kg_central does not follow from its own output tokens and factors was accepted")
	}

	// A row using DIFFERENT factors is fine as long as its own arithmetic
	// holds: revising the factors must not invalidate the chain's history.
	other := pl
	other.Factors = Factors{Low: 0.2, Central: 1.1, High: 6.0}
	other.KgLow = round6(float64(other.OutputTokens) * 0.2 / 1e6)
	other.KgCentral = round6(float64(other.OutputTokens) * 1.1 / 1e6)
	other.KgHigh = round6(float64(other.OutputTokens) * 6.0 / 1e6)
	raw, err = json.Marshal(other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParsePayload(raw); err != nil {
		t.Fatalf("a self-consistent row under revised factors was refused: %v", err)
	}
}

func TestPayloadValidRejectsNegativeCounts(t *testing.T) {
	p := Period{Start: "2026-08-01", End: "2026-08-03"}
	for _, u := range []Usage{
		{Sessions: -1, OutputTokens: 1},
		{Sessions: 1, OutputTokens: -1},
		{Sessions: 1, FreshInputTokens: -1},
		{Sessions: 1, CacheReadTokens: -1},
	} {
		if _, err := BuildPayload(u, p, testSource, "measured", ""); err == nil {
			t.Fatalf("Usage%+v was accepted", u)
		}
	}
}

func TestPayloadValidRejectsEmptyOrOversizeSource(t *testing.T) {
	p := Period{Start: "2026-08-01", End: "2026-08-03"}
	if _, err := BuildPayload(sampleUsage(), p, "", "measured", ""); err == nil {
		t.Fatal("an empty source label was accepted")
	}
	if _, err := BuildPayload(sampleUsage(), p, strings.Repeat("s", MaxSourceLabel+1), "measured", ""); err == nil {
		t.Fatal("an over-cap source label was accepted")
	}
}
