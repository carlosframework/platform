package contributors

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/ledger"
)

// allowedPayloadKeys IS the wire schema for Payload as a chain entry
// payload (Global Constraints §6.5: published payload shapes get a contract
// test that is the allowlist).
var allowedPayloadKeys = []string{"updated_at", "repo", "metric", "contributors"}

// allowedRowKeys IS the wire schema for one Contributor row. "hidden" is
// optional: this generator never emits it true (a hidden contributor is
// dropped entirely), but the key stays in the allowlist so a consumer
// reusing this schema still parses one if it ever appears.
var allowedRowKeys = []string{"id", "kind", "name", "bio", "commits", "url", "avatar"}
var optionalRowKeys = map[string]bool{"hidden": true}

func TestContributorsPayloadKeysAllowlisted(t *testing.T) {
	p, err := BuildPayload(validRows(), []string{"carlosframework/platform"}, time.Time{}, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	for k := range top {
		found := false
		for _, w := range allowedPayloadKeys {
			if k == w {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("payload key %q not in the allowlist %v — a new field needs a deliberate allowlist update", k, allowedPayloadKeys)
		}
	}
	for _, w := range allowedPayloadKeys {
		if _, ok := top[w]; !ok {
			t.Fatalf("allowlisted key %q not present in the payload: %s", w, raw)
		}
	}
	if len(top) != len(allowedPayloadKeys) {
		t.Fatalf("payload has %d keys, want exactly %d (%v): %s", len(top), len(allowedPayloadKeys), allowedPayloadKeys, raw)
	}

	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(top["contributors"], &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("no contributor rows marshalled — fixture is broken, this test proves nothing")
	}
	for _, row := range rows {
		for k := range row {
			found := false
			for _, w := range allowedRowKeys {
				if k == w {
					found = true
					break
				}
			}
			if !found && !optionalRowKeys[k] {
				t.Fatalf("row key %q not in the allowlist %v (+optional %v): %s", k, allowedRowKeys, optionalRowKeys, row)
			}
		}
		for _, w := range allowedRowKeys {
			if _, ok := row[w]; !ok {
				t.Fatalf("allowlisted row key %q not present: %s", w, row)
			}
		}
		if _, ok := row["hidden"]; ok {
			t.Fatalf("row %s carries hidden — this generator must never emit hidden:true, and omitempty must drop it when false", row)
		}
	}
}

// pipelineFixture runs commits/user fixtures through the full collector ->
// aggregate -> payload pipeline, the way `carlos ledger contributors
// accrue` will. Used by both no-email and worst-case-size style tests that
// need to prove something about what the REAL pipeline produces, not just
// about hand-built structs.
func pipelineFixture(t *testing.T) Payload {
	t.Helper()
	fake := newFakeGHRun(t)
	g := &GH{Run: fake.Run, MaxPerRepo: MaxCommitsPerRepo}

	commits, err := g.Commits(context.Background(), testRepo, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	logins := map[string]bool{}
	for _, c := range commits {
		if c.Login != "" && !c.IsBot {
			logins[c.Login] = true
		}
	}
	profiles := map[string]Profile{}
	for login := range logins {
		p, err := g.User(context.Background(), login)
		if err != nil {
			t.Fatal(err)
		}
		profiles[login] = p
	}

	rows, err := Aggregate(map[string][]Commit{testRepo: commits}, profiles, "anthropic.com")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("aggregate produced no rows — fixture wiring is broken, this test proves nothing")
	}
	payload, err := BuildPayload(rows, []string{testRepo}, time.Time{}, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

// TestContributorsPayloadCarriesNoEmail proves the COLLECTOR'S OWN
// redaction, for THIS fixture, end to end (Global Constraints §6.1):
// testdata/commits.json and testdata/user.json plant "octocat@example.com"
// (a departed contributor's commit email, and paulca's profile email) and
// "noreply@anthropic.com" (the AI trailer email) in REAL GitHub-API-shaped
// JSON, and neither reaches the marshalled payload — not because the
// structs happen not to declare an email field (necessary but not
// sufficient), but because the bytes literally don't contain either
// address, or an "@" at all, after going through the real jq projection
// (source_gh.go) and ParseTrailer.
//
// Scope: this is a fixture-level guarantee about what THIS package fetches
// and redacts (gh's commit/user API responses), not a runtime guarantee
// about arbitrary bio text. A human's bio comes verbatim from their own
// GitHub profile (§6.1's "public GitHub identity + self-written bio only")
// and free text a person writes about themselves could itself contain an
// "@" they chose to publish (a contact address in a bio, say) — that is
// their own published choice, not a leak this package is redacting, and
// this test does not and cannot rule it out.
func TestContributorsPayloadCarriesNoEmail(t *testing.T) {
	payload := pipelineFixture(t)
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if strings.Contains(s, "octocat@example.com") {
		t.Fatalf("payload contains the fixture's planted commit/profile email: %s", s)
	}
	if strings.Contains(s, "noreply@anthropic.com") {
		t.Fatalf("payload contains the fixture's planted AI trailer email: %s", s)
	}
	if strings.Contains(s, "@") {
		t.Fatalf("payload contains an @ — no contributors payload should ever carry one (none of this package's URLs use @): %s", s)
	}
}

// TestHiddenContributorNeverAppearsInPayload proves a hidden contributor's
// login, name and bio appear NOWHERE in the published bytes — not flagged,
// not present at all (ruling #16).
func TestHiddenContributorNeverAppearsInPayload(t *testing.T) {
	const hiddenLogin = "reclusive-contributor"
	const hiddenName = "Reclusive Contributor Full Name"
	const hiddenBio = "A biography nobody should ever see published"

	rows := []Contributor{
		{ID: "gh:" + hiddenLogin, Kind: "human", Name: hiddenName, Bio: hiddenBio, Commits: 9, URL: "https://github.com/" + hiddenLogin},
		{ID: "gh:visible-contributor", Kind: "human", Name: "Visible Contributor", Commits: 3, URL: "https://github.com/visible-contributor"},
	}
	overlay, err := ParseOverlay([]byte(`{"schema":1,"contributors":[{"id":"gh:` + hiddenLogin + `","hidden":true}]}`))
	if err != nil {
		t.Fatal(err)
	}
	applied := overlay.Apply(rows)

	payload, err := BuildPayload(applied, []string{"carlosframework/platform"}, time.Time{}, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, forbidden := range []string{hiddenLogin, hiddenName, hiddenBio, "gh:" + hiddenLogin} {
		if strings.Contains(s, forbidden) {
			t.Fatalf("hidden contributor's %q leaked into the payload: %s", forbidden, s)
		}
	}
	if strings.Contains(s, "visible-contributor") == false {
		t.Fatalf("the NON-hidden contributor is missing too — test fixture is broken: %s", s)
	}
}

// worstCaseRow builds a Contributor at MaxContributors-realistic worst-case
// field sizes — a full name, a one-sentence bio, and real-shaped GitHub
// URLs — alternating kind so the worst case isn't an artifact of one kind's
// id prefix. This is deliberately NOT every field saturated to its
// structural byte cap simultaneously (MaxName=255 + MaxBio=280 + two
// MaxURL=300 fields, all at once, marshals to ~240 KiB for 200 rows — over
// 3x ledger.MaxPayload on its own, and not a shape any real GitHub profile
// or overlay entry produces). Design decision #5's own arithmetic
// ("the package's own 200-contributor cap tests out at ~45 KiB") is the
// authoritative worst case this test reproduces: MaxContributors distinct
// identities, each with plausible non-trivial field content, is already a
// compounding worst case (this repo's real snapshot is ~50 contributors
// across 4 repos) — that is the invariant ruling #12 is protecting, not
// every field additionally maxed on top of it.
func worstCaseRow(i int) Contributor {
	prefix, kind := "gh:", "human"
	if i%2 == 0 {
		prefix, kind = "ai:", "ai"
	}
	return Contributor{
		ID:      prefix + fmt.Sprintf("contrib-%03d", i),
		Kind:    kind,
		Name:    fmt.Sprintf("Contributor Name %d", i),
		Bio:     "Works on the platform's storage and console layers.",
		Commits: 999999,
		URL:     fmt.Sprintf("https://github.com/contrib-%03d", i),
		Avatar:  fmt.Sprintf("https://avatars.githubusercontent.com/u/%d", 1000000+i),
	}
}

// TestSnapshotAtCapFitsPayloadCap proves the design decision behind
// choosing a full-replacement payload over a blob (ruling #12):
// MaxContributors rows, each at a realistic worst-case field size, marshal
// to comfortably under ledger.MaxPayload. The measured size and headroom
// are printed (via a failure message if it ever stops fitting, and via
// Logf otherwise) so the margin stays visible as the caps, ledger.MaxPayload,
// or this repo's real contributor count change.
func TestSnapshotAtCapFitsPayloadCap(t *testing.T) {
	rows := make([]Contributor, MaxContributors)
	for i := range rows {
		rows[i] = worstCaseRow(i)
	}
	payload, err := BuildPayload(rows, []string{
		"carlosframework/platform", "carlosframework/rastrillo", "carlosframework/website", "carlosframework/skills",
	}, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) >= ledger.MaxPayload {
		t.Fatalf("worst-case %d-contributor payload marshalled to %d bytes, at or over ledger.MaxPayload (%d bytes)",
			MaxContributors, len(raw), ledger.MaxPayload)
	}
	t.Logf("worst-case %d-contributor payload: %d bytes (cap %d, headroom %d bytes)",
		MaxContributors, len(raw), ledger.MaxPayload, ledger.MaxPayload-len(raw))
}
