package contributors

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func validRows() []Contributor {
	return []Contributor{
		{ID: "gh:paulca", Kind: "human", Name: "Paul Campbell", Bio: "b", Commits: 10, URL: "https://github.com/paulca", Avatar: "https://avatars.githubusercontent.com/u/1"},
		{ID: "ai:claude-fable-5", Kind: "ai", Name: "Claude Fable 5", Bio: "Anthropic's model.", Commits: 5, URL: DefaultAIURL},
	}
}

var fixedNow = time.Date(2026, 8, 4, 12, 0, 0, 0, time.UTC)

func TestBuildPayloadRepoNamesEveryRepoAggregated(t *testing.T) {
	repos := []string{"carlosframework/platform", "carlosframework/rastrillo", "carlosframework/website"}
	p, err := BuildPayload(validRows(), repos, time.Time{}, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	want := "carlosframework/platform,carlosframework/rastrillo,carlosframework/website"
	if p.Repo != want {
		t.Fatalf("Repo = %q, want %q (every aggregated repo, comma-joined, in order)", p.Repo, want)
	}
}

func TestBuildPayloadMetricNamesTheWindow(t *testing.T) {
	full, err := BuildPayload(validRows(), []string{"carlosframework/platform"}, time.Time{}, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if full.Metric != "commits" {
		t.Fatalf("Metric = %q, want %q for unbounded history", full.Metric, "commits")
	}

	since := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	windowed, err := BuildPayload(validRows(), []string{"carlosframework/platform"}, since, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if windowed.Metric != "commits since 2026-06-01" {
		t.Fatalf("Metric = %q, want %q", windowed.Metric, "commits since 2026-06-01")
	}
}

func TestSameIgnoresUpdatedAt(t *testing.T) {
	a, err := BuildPayload(validRows(), []string{"carlosframework/platform"}, time.Time{}, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	b, err := BuildPayload(validRows(), []string{"carlosframework/platform"}, time.Time{}, fixedNow.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if a.UpdatedAt == b.UpdatedAt {
		t.Fatal("test setup broken: a and b should have different updated_at values")
	}
	if !Same(a, b) {
		t.Fatalf("Same(a, b) = false, want true — only updated_at differs")
	}

	c := b
	c.Contributors = append([]Contributor{}, b.Contributors...)
	c.Contributors[0].Commits++
	if Same(a, c) {
		t.Fatal("Same(a, c) = true, want false — the contributor counts actually differ")
	}
}

func TestBuildPayloadRejectsNoRepos(t *testing.T) {
	if _, err := BuildPayload(validRows(), nil, time.Time{}, fixedNow); err == nil {
		t.Fatal("want an error for zero repos, got nil")
	}
}

// maxFieldContributor builds a Contributor with EVERY field literally at
// its own structural cap — unlike contract_test.go's worstCaseRow (which
// deliberately uses realistic-worst-case sizes, not simultaneous per-field
// maxing, matching design decision #5's own arithmetic). This helper exists
// only to prove BuildPayload's size refusal actually fires when per-field
// caps compound past ledger.MaxPayload, which they can even though no
// single row is individually invalid.
func maxFieldContributor(i int) Contributor {
	prefix, kind := "gh:", "human"
	if i%2 == 0 {
		prefix, kind = "ai:", "ai"
	}
	return Contributor{
		ID:      prefix + fmt.Sprintf("c%03d", i),
		Kind:    kind,
		Name:    strings.Repeat("N", MaxName),
		Bio:     strings.Repeat("B", MaxBio),
		Commits: 999999,
		URL:     "https://" + strings.Repeat("u", MaxURL-len("https://")),
		Avatar:  "https://" + strings.Repeat("a", MaxURL-len("https://")),
	}
}

// TestBuildPayloadRefusesOversizePayload is IMPORTANT review findings #3/#4:
// the payload budget check moved INTO BuildPayload (after Valid() passes),
// because per-row caps times enough rows can sum past ledger.MaxPayload even
// when every individual row is valid on its own. 55 rows at every field's
// structural cap is comfortably within MaxContributors (200) but, measured,
// is over ledger.MaxPayload — this is the case TestSnapshotAtCapFitsPayloadCap
// deliberately does NOT construct (that test proves realistic-worst-case
// headroom; this one proves the refusal path actually fires).
func TestBuildPayloadRefusesOversizePayload(t *testing.T) {
	const n = 55
	rows := make([]Contributor, n)
	for i := range rows {
		rows[i] = maxFieldContributor(i)
	}
	_, err := BuildPayload(rows, []string{"carlosframework/platform"}, time.Time{}, fixedNow)
	if err == nil {
		t.Fatal("want an error for a payload over ledger.MaxPayload, got nil")
	}
	if !strings.Contains(err.Error(), "bytes") {
		t.Fatalf("error = %v, want it to name the measured size", err)
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("%d contributors", n)) {
		t.Fatalf("error = %v, want it to name the row count (%d)", err, n)
	}
}

func TestBuildPayloadRejectsOverContributorCap(t *testing.T) {
	rows := make([]Contributor, MaxContributors+1)
	for i := range rows {
		rows[i] = Contributor{ID: "gh:u", Kind: "human", Name: "U", Commits: 1}
	}
	if _, err := BuildPayload(rows, []string{"r"}, time.Time{}, fixedNow); err == nil {
		t.Fatal("want an error for more rows than MaxContributors, got nil")
	}
}

func TestPayloadValidRejectsBadUpdatedAt(t *testing.T) {
	p := Payload{UpdatedAt: "not-a-time", Repo: "r", Metric: "commits", Contributors: validRows()}
	if err := p.Valid(); err == nil {
		t.Fatal("want an error for a non-RFC3339 updated_at, got nil")
	}
}

func TestPayloadValidRejectsMismatchedKindForID(t *testing.T) {
	p := Payload{
		UpdatedAt:    fixedNow.Format(time.RFC3339),
		Repo:         "r",
		Metric:       "commits",
		Contributors: []Contributor{{ID: "gh:paulca", Kind: "ai", Name: "X", Commits: 1}},
	}
	if err := p.Valid(); err == nil {
		t.Fatal("want an error for a gh: id with kind ai, got nil")
	}
}

func TestPayloadValidRejectsDuplicateID(t *testing.T) {
	rows := validRows()
	rows = append(rows, rows[0])
	p := Payload{UpdatedAt: fixedNow.Format(time.RFC3339), Repo: "r", Metric: "commits", Contributors: rows}
	if err := p.Valid(); err == nil {
		t.Fatal("want an error for a duplicate contributor id, got nil")
	}
}

func TestParsePayloadRoundTrips(t *testing.T) {
	p, err := BuildPayload(validRows(), []string{"carlosframework/platform"}, time.Time{}, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParsePayload(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got.Repo != p.Repo || len(got.Contributors) != len(p.Contributors) {
		t.Fatalf("round trip mismatch: got %+v, want %+v", got, p)
	}
}

func TestParsePayloadRejectsUnparseableJSON(t *testing.T) {
	if _, err := ParsePayload(json.RawMessage(`not json`)); err == nil {
		t.Fatal("want an error for unparseable JSON, got nil")
	}
}

// TestParsePayloadIgnoresUnknownFields proves wire shapes are additive
// forever (Global Constraints): a payload written by a later version with
// an extra field must still parse here.
func TestParsePayloadIgnoresUnknownFields(t *testing.T) {
	raw := `{"updated_at":"` + fixedNow.Format(time.RFC3339) + `","repo":"r","metric":"commits","contributors":[],"future_field":"x"}`
	if _, err := ParsePayload(json.RawMessage(raw)); err != nil {
		t.Fatalf("ParsePayload rejected an unknown top-level field: %v — wire shapes must be additive", err)
	}
}

func TestContributorValidRejectsNonHTTPSURL(t *testing.T) {
	p := Payload{
		UpdatedAt: fixedNow.Format(time.RFC3339), Repo: "r", Metric: "commits",
		Contributors: []Contributor{{ID: "gh:x", Kind: "human", Name: "X", Commits: 1, URL: "http://example.com"}},
	}
	if err := p.Valid(); err == nil || !strings.Contains(err.Error(), "https://") {
		t.Fatalf("Valid() = %v, want an error naming the https:// requirement", err)
	}
}

// TestZeroValueContributorMarshalsBioAndURLPresent (Task 8 review pin):
// bio and url carry no `omitempty` (unlike hidden, which is optional and
// must vanish at its zero value) — the page's contributorRow must be able
// to tell "this row has no bio" from "this key is absent", and a consumer
// parsing the schema must see the same two keys on every row, never a
// row-shaped hole where an empty one used to be. A human with no bio and
// no profile URL is still a row with "bio":"" and "url":"" present, not a
// row missing them.
func TestZeroValueContributorMarshalsBioAndURLPresent(t *testing.T) {
	var c Contributor
	c.ID, c.Kind, c.Name, c.Commits = "gh:x", "human", "X", 1

	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"bio", "url"} {
		v, ok := m[key]
		if !ok {
			t.Fatalf("zero-value Contributor marshalled without %q present at all: %s", key, raw)
		}
		if string(v) != `""` {
			t.Fatalf("zero-value Contributor's %q = %s, want the empty string \"\"", key, v)
		}
	}
}
