// Package carbon reads token-usage SUMS from the local Claude transcripts on
// the machine it runs on — never content — and builds the published carbon
// row.
//
// Spec: docs/superpowers/specs/2026-08-03-open-ledgers-design.md §3.1, §6.1.
//
// The package is pure: filesystem and crypto only, no network and no
// console. `carlos ledger carbon accrue` does the chain I/O and hands the
// results here.
package carbon

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/ledger"
)

const Schema = 1

// Eleven's factors, adopted as-is for comparability (spec §10.2), in
// mg CO2e per OUTPUT token. They are applied to output tokens and to nothing
// else; see NotCounted.
const (
	FactorLowMg     = 0.1
	FactorCentralMg = 0.55
	FactorHighMg    = 3.0
)

const (
	MaxNote        = 500
	MaxSourceLabel = 64
	MaxChainWalk   = 10000
	// PruneHorizonDays is the local transcript prune horizon, per §5.3: the
	// rough age at which a day stops existing on this machine and can only
	// be published by hand with -extrapolated.
	PruneHorizonDays   = 7
	MaxTranscriptFiles = 20000
	MaxLineBytes       = 16 << 20
)

// dateLayout is the only date shape this package speaks, in and out: whole
// UTC days, because a partly-finished day would give a different answer
// every time it was accrued (ruling 3).
const dateLayout = "2006-01-02"

// Basis values. A row is either something this machine measured or something
// a human worked out by hand and said so.
const (
	BasisMeasured     = "measured"
	BasisExtrapolated = "extrapolated"
)

// NotCounted is the honesty statement published INSIDE every entry (ruling
// 6). An honesty statement that lives only in a viewer shipped inside a
// binary is not published; this one travels with the numbers it qualifies.
// Its exact text is pinned by contract_test.go.
const NotCounted = "Counted: token usage recorded in local Claude Code transcripts on the machines that accrue to this ledger, output tokens multiplied by the factors above. Not counted: work on machines that never accrue here; web and app sessions; anything upstream of the API — model training, datacentre construction, and the network in between; the energy of running CARLOS's own infrastructure. Input and cache-read tokens are published but never multiplied: the factors are per output token, and applying them further would be inventing a methodology while claiming someone else's."

// sourceRe pins the published source label to the same shape a ledger name
// takes: lowercase, hyphenated, at most MaxSourceLabel bytes. The label is
// public and renders as a text node on a page; an allowlist is cheaper than
// trusting whatever a -source flag or another deployment put in the chain.
var sourceRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// Factors is published INSIDE every entry, not once per document: kg_* are
// derived numbers, and a reader must be able to re-derive them from the same
// entry's own fields without trusting a viewer.
type Factors struct {
	Low     float64 `json:"low"`
	Central float64 `json:"central"`
	High    float64 `json:"high"`
}

// Payload is the chain ENTRY payload: Eleven's row (§3.1) verbatim, plus the
// factors block and the not_counted honesty string the same section names as
// part of the published document. The totals block of §3.1 is the PAGE
// summing the chain, which is what §3.1 says it is — it is not a field here.
//
// Note carries no omitempty on purpose: a row with no note publishes an
// empty string rather than vanishing, so every row a reader parses has the
// same shape.
type Payload struct {
	PeriodStart      string  `json:"period_start"` // YYYY-MM-DD UTC, inclusive
	PeriodEnd        string  `json:"period_end"`   // YYYY-MM-DD UTC, inclusive
	Source           string  `json:"source"`       // anonymous name-pair label, never a hostname
	Basis            string  `json:"basis"`        // "measured" | "extrapolated"
	Sessions         int     `json:"sessions"`
	OutputTokens     int64   `json:"output_tokens"`
	FreshInputTokens int64   `json:"fresh_input_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	KgLow            float64 `json:"kg_low"`
	KgCentral        float64 `json:"kg_central"`
	KgHigh           float64 `json:"kg_high"`
	Note             string  `json:"note"`
	Factors          Factors `json:"factors_mg_co2e_per_output_token"`
	NotCounted       string  `json:"not_counted"`
}

// Period is an inclusive day range. Inclusive because a human reading "1st to
// 3rd" on a public page expects three days; the arithmetic below converts to
// half-open internally and says so at every boundary.
type Period struct{ Start, End string } // YYYY-MM-DD

// Valid checks both ends are real UTC days and that the period runs forwards.
func (p Period) Valid() error {
	s, err := parseDay(p.Start)
	if err != nil {
		return fmt.Errorf("carbon: period_start %q: %w", p.Start, err)
	}
	e, err := parseDay(p.End)
	if err != nil {
		return fmt.Errorf("carbon: period_end %q: %w", p.End, err)
	}
	if e.Before(s) {
		return fmt.Errorf("carbon: period %s..%s ends before it starts", p.Start, p.End)
	}
	return nil
}

// Overlaps reports whether two INCLUSIVE day ranges share any day. Both ends
// count, which is the whole reason carbon's dedup is intersection and not
// equality (ruling 4): two rows for windows that merely touch double-count
// the day they share even though neither is a duplicate of the other.
//
// The comparison is lexicographic on YYYY-MM-DD, which for zero-padded ISO
// dates is the same ordering as the calendar's — no parsing, no timezone.
func (p Period) Overlaps(q Period) bool {
	return p.Start <= q.End && q.Start <= p.End
}

func (p Period) String() string { return p.Start + ".." + p.End }

// NextStart is the day after after.End — where this source's next accrual
// begins. Returns "" if after.End is not a date this package can read, so a
// caller that skipped Valid() gets an empty answer rather than a wrong one.
func NextStart(after Period) string {
	d, err := parseDay(after.End)
	if err != nil {
		return ""
	}
	return d.AddDate(0, 0, 1).Format(dateLayout)
}

func parseDay(s string) (time.Time, error) {
	// time.Parse is lenient about e.g. "2026-8-1"; requiring the round trip
	// to reproduce the input pins the shape as well as the date.
	t, err := time.Parse(dateLayout, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("not a YYYY-MM-DD UTC day")
	}
	if t.Format(dateLayout) != s {
		return time.Time{}, fmt.Errorf("not a YYYY-MM-DD UTC day")
	}
	return t.UTC(), nil
}

// Usage is one period's sums plus what it took to get them.
//
// SkippedLines is scan-wide rather than period-scoped: a line too long to
// read was never bucketed into a day, so there is no day to attribute it to.
// It is carried here so the accrue verb can print it beside the row.
type Usage struct {
	Sessions         int
	OutputTokens     int64
	FreshInputTokens int64
	CacheReadTokens  int64
	Messages         int
	SkippedLines     int
}

// round6 rounds to six decimals so two machines computing the same period
// agree byte-for-byte: float64 division would otherwise leave the last bits
// to the order of summation, and the published number would differ in the
// fifteenth decimal between two honest readers.
func round6(v float64) float64 { return math.Round(v*1e6) / 1e6 }

// kg converts output tokens to kilograms at a mg-per-output-token factor.
// Output tokens ONLY (ruling 7): Eleven's factors are per output token, and
// applying them to input would be inventing a methodology while claiming
// comparability with someone else's.
func kg(outputTokens int64, factorMg float64) float64 {
	return round6(float64(outputTokens) * factorMg / 1e6)
}

// BuildPayload assembles the published row and validates it. A row that
// cannot be validated is never returned: a caller must not be able to append
// something this package would refuse to parse back.
func BuildPayload(u Usage, p Period, source, basis, note string) (Payload, error) {
	pl := Payload{
		PeriodStart:      p.Start,
		PeriodEnd:        p.End,
		Source:           source,
		Basis:            basis,
		Sessions:         u.Sessions,
		OutputTokens:     u.OutputTokens,
		FreshInputTokens: u.FreshInputTokens,
		CacheReadTokens:  u.CacheReadTokens,
		KgLow:            kg(u.OutputTokens, FactorLowMg),
		KgCentral:        kg(u.OutputTokens, FactorCentralMg),
		KgHigh:           kg(u.OutputTokens, FactorHighMg),
		Note:             note,
		Factors:          Factors{Low: FactorLowMg, Central: FactorCentralMg, High: FactorHighMg},
		NotCounted:       NotCounted,
	}
	if err := pl.Valid(); err != nil {
		return Payload{}, err
	}
	// The future-period check lives HERE, on the write path, and nowhere
	// else. A period that has not happened yet cannot have been measured —
	// but this is a fact about the clock of the machine WRITING the row, not
	// about the row. On the read path it would be a live hazard: Periods()
	// parses every entry in the chain, including other sources', and
	// all-or-nothing accounting turns one refusal into "this whole chain is
	// unaccountable". A machine whose clock lags a few hours would then be
	// unable to accrue at all, blaming the chain for its own clock.
	today := time.Now().UTC().Format(dateLayout)
	if pl.PeriodEnd > today {
		return Payload{}, fmt.Errorf("carbon: period_end %s is in the future (today is %s on this machine) — a period that has not finished cannot have been measured", pl.PeriodEnd, today)
	}
	return pl, nil
}

// kgTolerance is the slack allowed when checking a row's own arithmetic.
// round6 makes the value exact and JSON round-trips float64 losslessly, so
// this only ever absorbs a writer that rounded a half-way case the other
// way — not a writer that made a number up.
const kgTolerance = 5e-7

// Valid checks everything the wire caps and the published shape require. It
// also re-derives the three kilogram figures from the row's OWN output
// tokens and its OWN published factors: kg_* are derived numbers, and a
// reader must be able to check them without trusting the writer, so this
// package does exactly that on the way in and on the way out. Using the
// row's own factors rather than this package's constants is what lets a
// revised factor set leave the chain's history valid (ruling 6).
//
// Valid is CLOCK-FREE, deliberately. Every check here is a property of the
// row itself, so two machines reading the same chain agree about it no
// matter how their clocks are set. The one clock-dependent rule — a period
// cannot end in the future — is a writer's rule and lives in BuildPayload,
// with the reasoning at that call site.
func (p Payload) Valid() error {
	period := Period{Start: p.PeriodStart, End: p.PeriodEnd}
	if err := period.Valid(); err != nil {
		return err
	}
	if !sourceRe.MatchString(p.Source) {
		return fmt.Errorf("carbon: source %q must be lowercase letters, digits and hyphens, 1-%d bytes", p.Source, MaxSourceLabel)
	}
	switch p.Basis {
	case BasisMeasured:
	case BasisExtrapolated:
		// An estimate with no stated method is a number pretending to be a
		// measurement.
		if strings.TrimSpace(p.Note) == "" {
			return fmt.Errorf("carbon: an extrapolated row needs a note saying how it was arrived at")
		}
	default:
		return fmt.Errorf("carbon: basis %q, want %q or %q", p.Basis, BasisMeasured, BasisExtrapolated)
	}
	if len(p.Note) > MaxNote {
		return fmt.Errorf("carbon: note is %d bytes, over the %d byte cap", len(p.Note), MaxNote)
	}
	if p.Sessions < 0 {
		return fmt.Errorf("carbon: sessions %d is negative", p.Sessions)
	}
	for _, f := range []struct {
		name string
		v    int64
	}{
		{"output_tokens", p.OutputTokens},
		{"fresh_input_tokens", p.FreshInputTokens},
		{"cache_read_tokens", p.CacheReadTokens},
	} {
		if f.v < 0 {
			return fmt.Errorf("carbon: %s %d is negative", f.name, f.v)
		}
	}
	for _, f := range []struct {
		name string
		v    float64
	}{{"low", p.Factors.Low}, {"central", p.Factors.Central}, {"high", p.Factors.High}} {
		if !(f.v > 0) || math.IsInf(f.v, 0) {
			return fmt.Errorf("carbon: factor %s is %v, want a positive finite mg-per-output-token figure", f.name, f.v)
		}
	}
	for _, f := range []struct {
		name   string
		factor float64
		got    float64
	}{
		{"kg_low", p.Factors.Low, p.KgLow},
		{"kg_central", p.Factors.Central, p.KgCentral},
		{"kg_high", p.Factors.High, p.KgHigh},
	} {
		want := kg(p.OutputTokens, f.factor)
		if math.Abs(f.got-want) > kgTolerance {
			return fmt.Errorf("carbon: %s is %v but this row's own %d output tokens at %v mg derive %v",
				f.name, f.got, p.OutputTokens, f.factor, want)
		}
	}
	if p.NotCounted == "" {
		return fmt.Errorf("carbon: not_counted is empty — the honesty statement is published data, not viewer chrome")
	}
	return nil
}

// ParsePayload decodes a chain entry's payload as a carbon row and validates
// it. Decoding is NOT strict about unknown fields: wire shapes are additive
// forever, and a row written by a later version must still parse here.
// Validation is strict about everything it does know, because Periods uses
// this to decide what has already been accrued.
func ParsePayload(raw json.RawMessage) (Payload, error) {
	var p Payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return Payload{}, fmt.Errorf("carbon: unreadable payload: %w", err)
	}
	if err := p.Valid(); err != nil {
		return Payload{}, err
	}
	return p, nil
}

// Periods collects the periods THIS source has already published, ascending
// by start. Every step must parse as a carbon row, including the ones
// belonging to other sources: all-or-nothing chain accounting (Global
// Constraints) means an entry this package cannot account for is a hard
// error, never a quietly smaller answer. The accumulator is discarded on
// that error — a dedup decision made against half a chain is not a dedup
// decision, and ledger.ScanAll's own partial-fill contract makes returning
// one a live hazard rather than a theoretical one.
//
// Other sources' periods are SKIPPED, not refused (ruling 5): two machines
// legitimately publish overlapping wall-clock periods for their own separate
// usage, and a global watermark would let the first machine to accrue lock
// out every other one.
func Periods(steps []ledger.Step, source string) ([]Period, error) {
	out := make([]Period, 0, len(steps))
	for _, s := range steps {
		p, err := ParsePayload(s.Entry.Payload)
		if err != nil {
			return nil, fmt.Errorf("carbon: entry %s is not a carbon row this tool can account for: %w", s.Key, err)
		}
		if p.Source != source {
			continue
		}
		out = append(out, Period{Start: p.PeriodStart, End: p.PeriodEnd})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Start != out[j].Start {
			return out[i].Start < out[j].Start
		}
		return out[i].End < out[j].End
	})
	return out, nil
}

// UnaccruedDays returns the days with local usage that no covered period
// already claims and that are not today — a day still being lived in is not
// owed work, and accruing it would give a different answer every time
// (ruling 3). Input order does not matter; the result is sorted.
func UnaccruedDays(days []string, covered []Period, today string) []string {
	out := make([]string, 0, len(days))
	for _, d := range days {
		if d >= today {
			continue
		}
		claimed := false
		for _, p := range covered {
			// A single day is an inclusive period of length one, so the same
			// intersection test answers "is this day inside that period".
			if p.Overlaps(Period{Start: d, End: d}) {
				claimed = true
				break
			}
		}
		if !claimed {
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out
}
