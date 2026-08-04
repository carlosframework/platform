package carbon

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/ledger"
)

// allowedPayloadKeys IS the wire schema for a carbon chain entry payload —
// Eleven's row (§3.1) verbatim, plus the factors block and the honesty
// string §3.1 names as part of the published document. Same allowlist
// pattern as roadmap and milestones (Global Constraints §6.5): adding a
// field means updating this list first.
var allowedPayloadKeys = []string{
	"period_start", "period_end", "source", "basis", "sessions",
	"output_tokens", "fresh_input_tokens", "cache_read_tokens",
	"kg_low", "kg_central", "kg_high", "note",
	"factors_mg_co2e_per_output_token", "not_counted",
}

func contractPayload(t *testing.T) Payload {
	t.Helper()
	return mustPayload(t,
		Usage{Sessions: 4, OutputTokens: 3521, FreshInputTokens: 1353, CacheReadTokens: 5168, Messages: 6},
		Period{Start: "2026-08-01", End: "2026-08-03"},
		testSource, "measured", "a note")
}

func TestCarbonPayloadKeysAllowlisted(t *testing.T) {
	raw, err := json.Marshal(contractPayload(t))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}

	allowed := make(map[string]bool, len(allowedPayloadKeys))
	for _, k := range allowedPayloadKeys {
		allowed[k] = true
	}
	for k := range got {
		if !allowed[k] {
			t.Fatalf("payload key %q is not in the allowlist %v — a new field needs a deliberate allowlist update", k, allowedPayloadKeys)
		}
	}
	// The loop above only catches an UNEXPECTED key; every allowlisted key
	// must also be PRESENT, or a field silently dropped from the wire would
	// pass it clean.
	for _, k := range allowedPayloadKeys {
		if _, ok := got[k]; !ok {
			t.Fatalf("allowlisted key %q is absent from the payload: %s", k, raw)
		}
	}
	if len(got) != len(allowedPayloadKeys) {
		keys := make([]string, 0, len(got))
		for k := range got {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		t.Fatalf("payload has %d keys %v, want exactly %d", len(got), keys, len(allowedPayloadKeys))
	}

	// `note` carries no omitempty: a row with no note publishes an empty
	// string rather than vanishing, so the shape a reader parses is the same
	// for every row.
	empty := mustPayload(t, sampleUsage(), Period{Start: "2026-08-01", End: "2026-08-03"}, testSource, "measured", "")
	raw, err = json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"note":""`) {
		t.Fatalf("a note-less row dropped the key entirely: %s", raw)
	}
}

// TestCarbonPayloadCarriesFactorsAndNotCounted is ruling 6: the factors and
// the honesty statement are published INSIDE every entry, so a reader can
// re-derive kg_* from the same entry's own numbers without trusting a viewer
// that ships in a binary, and so a revised factor set never rewrites what an
// old row claims.
func TestCarbonPayloadCarriesFactorsAndNotCounted(t *testing.T) {
	raw, err := json.Marshal(contractPayload(t))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		OutputTokens int64   `json:"output_tokens"`
		KgLow        float64 `json:"kg_low"`
		KgCentral    float64 `json:"kg_central"`
		KgHigh       float64 `json:"kg_high"`
		Factors      struct {
			Low     float64 `json:"low"`
			Central float64 `json:"central"`
			High    float64 `json:"high"`
		} `json:"factors_mg_co2e_per_output_token"`
		NotCounted string `json:"not_counted"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Factors.Low != FactorLowMg || got.Factors.Central != FactorCentralMg || got.Factors.High != FactorHighMg {
		t.Fatalf("published factors %+v, want %v/%v/%v", got.Factors, FactorLowMg, FactorCentralMg, FactorHighMg)
	}
	if got.NotCounted == "" {
		t.Fatal("not_counted is empty in the published payload")
	}

	// A reader re-deriving the kilograms from the entry's own numbers, with
	// no access to this package at all, gets the published values back.
	for _, tc := range []struct {
		name          string
		factor, wantK float64
	}{
		{"low", got.Factors.Low, got.KgLow},
		{"central", got.Factors.Central, got.KgCentral},
		{"high", got.Factors.High, got.KgHigh},
	} {
		derived := float64(got.OutputTokens) * tc.factor / 1e6
		if diff := derived - tc.wantK; diff > 5e-7 || diff < -5e-7 {
			t.Fatalf("kg_%s = %v but the entry's own numbers derive %v", tc.name, tc.wantK, derived)
		}
	}
}

// TestNotCountedTextVerbatim pins the honesty statement the way Plan 2
// pinned the roadmap banner. The string below is an independent copy: if
// the constant is edited, this test is the place the change is argued.
func TestNotCountedTextVerbatim(t *testing.T) {
	const want = "Counted: token usage recorded in local Claude Code transcripts on the machines that accrue to this ledger, output tokens multiplied by the factors above. Not counted: work on machines that never accrue here; web and app sessions; anything upstream of the API — model training, datacentre construction, and the network in between; the energy of running CARLOS's own infrastructure. Input and cache-read tokens are published but never multiplied: the factors are per output token, and applying them further would be inventing a methodology while claiming someone else's."

	if NotCounted != want {
		t.Fatalf("NotCounted has drifted from the pinned text.\n got: %q\nwant: %q", NotCounted, want)
	}
	if got := contractPayload(t).NotCounted; got != want {
		t.Fatalf("the published payload's not_counted is not the pinned text: %q", got)
	}
}

// TestCarbonPayloadCarriesNoTranscriptContent is the privacy boundary end to
// end (Global Constraints: "transcripts are read for usage sums only, never
// content"). The fixture plants a secret in a COUNTED assistant line's own
// content, an absolute cwd, a branch name and four session UUIDs. None of
// them may reach the marshalled payload — not because Payload happens to
// have no field for them, but because the bytes literally do not contain
// them.
func TestCarbonPayloadCarriesNoTranscriptContent(t *testing.T) {
	root := copyFixture(t)
	s, err := ScanTranscripts(context.Background(), root, fixtureFrom, fixtureTo)
	if err != nil {
		t.Fatal(err)
	}
	p := Period{Start: "2026-08-01", End: "2026-08-03"}
	u := s.Sum(p)
	if u.OutputTokens == 0 {
		t.Fatal("the fixture scan produced nothing — this test would prove nothing")
	}
	pl := mustPayload(t, u, p, testSource, "measured", "")
	raw, err := json.Marshal(pl)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)

	for _, planted := range []string{
		fixtureSecret,
		fixtureCwd,
		fixtureBranch,
		"claude-opus-5",                                  // the model name
		"ordinary assistant text",                        // ordinary content is content too
		"msg_a1", "msg_a2", "msg_b1", "msg_c1", "msg_d1", // message ids
		"/home/paulca", "-home-user-proj", "subagents", // paths, project dirs, filenames
	} {
		if strings.Contains(body, planted) {
			t.Fatalf("payload carries %q: %s", planted, body)
		}
	}

	// The record struct IS the privacy boundary, so assert its shape
	// directly: no field can carry content that does not exist.
	fieldNames := func(v any) string {
		rt := reflect.TypeOf(v)
		names := make([]string, 0, rt.NumField())
		for i := 0; i < rt.NumField(); i++ {
			names = append(names, rt.Field(i).Name)
		}
		sort.Strings(names)
		return strings.Join(names, ",")
	}
	if got := fieldNames(record{}); got != "Message,SessionID,Timestamp,Type" {
		t.Fatalf("the transcript record has fields %s — the parser must decode nothing but type, timestamp, sessionId and message", got)
	}
	if got := fieldNames(record{}.Message); got != "ID,Usage" {
		t.Fatalf("the record's message has fields %s — it must decode nothing but id and usage", got)
	}
	if got := fieldNames(record{}.Message.Usage); got != "CacheCreationInputTokens,CacheReadInputTokens,InputTokens,OutputTokens" {
		t.Fatalf("the record's usage has fields %s — it must decode nothing but the four token counts", got)
	}
}

// TestCarbonPayloadCarriesNoSessionIdentifiers: ruling 10 — a session is a
// distinct sessionId with at least one counted message, and only the
// CARDINALITY is ever published.
func TestCarbonPayloadCarriesNoSessionIdentifiers(t *testing.T) {
	root := copyFixture(t)
	s, err := ScanTranscripts(context.Background(), root, fixtureFrom, fixtureTo)
	if err != nil {
		t.Fatal(err)
	}
	p := Period{Start: "2026-08-01", End: "2026-08-03"}
	pl := mustPayload(t, s.Sum(p), p, testSource, "measured", "")
	raw, err := json.Marshal(pl)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)

	for _, id := range []string{fixtureSessionA, fixtureSessionB, fixtureSessionC, fixtureSessionD} {
		if strings.Contains(body, id) {
			t.Fatalf("payload carries session id %q: %s", id, body)
		}
	}
	if pl.Sessions != 4 {
		t.Fatalf("sessions = %d, want 4 — the cardinality is the only thing published", pl.Sessions)
	}

	// Nor does the exported Scan/Day surface hand a caller the ids: they are
	// counted, never returned.
	dt := reflect.TypeOf(Day{})
	for i := 0; i < dt.NumField(); i++ {
		f := dt.Field(i)
		if f.IsExported() && strings.Contains(strings.ToLower(f.Name), "session") {
			t.Fatalf("Day exports %s — session ids must not leave this package", f.Name)
		}
	}
}

// TestCarbonPayloadFitsWireCap: a row is tiny, but not_counted is ~500 bytes
// of it and note can be MaxNote more, so the arithmetic is worth pinning.
func TestCarbonPayloadFitsWireCap(t *testing.T) {
	pl := mustPayload(t, sampleUsage(), Period{Start: "2026-08-01", End: "2026-08-03"},
		strings.Repeat("s", MaxSourceLabel), "extrapolated", strings.Repeat("n", MaxNote))
	raw, err := json.Marshal(pl)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) >= ledger.MaxPayload {
		t.Fatalf("a worst-case carbon row is %d bytes, at or over the %d byte payload cap", len(raw), ledger.MaxPayload)
	}
	t.Logf("worst-case carbon row: %d bytes of %d", len(raw), ledger.MaxPayload)
}
