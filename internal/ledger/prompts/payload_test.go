package prompts

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/ledger/prompts/redact"
)

func validPayload() Payload {
	red := map[string]int{}
	for _, c := range redact.Categories() {
		red[string(c)] = 0
	}
	red[string(redact.Email)] = 2
	return Payload{
		Kind:           LedgerName,
		Slug:           "ada-lovelace",
		Contributor:    testAuthor,
		Source:         testSource,
		ManifestSHA256: strings.Repeat("a", 64),
		Files:          3,
		Bytes:          4096,
		Sessions:       2,
		Prompts:        9,
		Summarised:     2,
		Redactions:     2,
		Redacted:       red,
		GeneratedAt:    "2026-08-04T12:00:00Z",
	}
}

func TestPayloadValidAcceptsARealRow(t *testing.T) {
	if err := validPayload().Valid(); err != nil {
		t.Fatalf("a valid payload was refused: %v", err)
	}
}

func TestPayloadValidRejects(t *testing.T) {
	for _, tc := range []struct {
		name string
		want string
		fix  func(*Payload)
	}{
		{"wrong kind", "kind", func(p *Payload) { p.Kind = "carbon" }},
		{"no slug", "slug", func(p *Payload) { p.Slug = "" }},
		{"bad slug", "slug", func(p *Payload) { p.Slug = "Ada Lovelace" }},
		{"no contributor", "contributor", func(p *Payload) { p.Contributor = "" }},
		{"bad source", "source", func(p *Payload) { p.Source = "Ada Stargazing" }},
		{"short sha", "manifest_sha256", func(p *Payload) { p.ManifestSHA256 = "abc" }},
		{"upper sha", "manifest_sha256", func(p *Payload) { p.ManifestSHA256 = strings.Repeat("A", 64) }},
		{"no files", "files", func(p *Payload) { p.Files = 0 }},
		{"negative bytes", "bytes", func(p *Payload) { p.Bytes = -1 }},
		{"negative prompts", "prompts", func(p *Payload) { p.Prompts = -1 }},
		{"withheld over sessions", "withheld", func(p *Payload) { p.Withheld = 99 }},
		{"reviewed over sessions", "security_reviewed", func(p *Payload) { p.SecurityReviewed = 99 }},
		{"summarised over sessions", "summarised", func(p *Payload) { p.Summarised = 99 }},
		{"no generated_at", "generated_at", func(p *Payload) { p.GeneratedAt = "" }},
		{"unparseable generated_at", "generated_at", func(p *Payload) { p.GeneratedAt = "yesterday" }},
		{"missing category", "email", func(p *Payload) { delete(p.Redacted, string(redact.Email)) }},
		{"negative category", "email", func(p *Payload) { p.Redacted[string(redact.Email)] = -1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := validPayload()
			tc.fix(&p)
			err := p.Valid()
			if err == nil {
				t.Fatal("accepted")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the error does not name %q: %v", tc.want, err)
			}
		})
	}
}

// A payload written by a LATER version carries fields and categories this one
// has never heard of. Wire shapes are additive forever, so both must parse.
func TestParsePayloadIsAdditive(t *testing.T) {
	p := validPayload()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m["future_field"] = "whatever"
	m["redacted"].(map[string]any)["future-category"] = 3.0
	raw, err = json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParsePayload(raw)
	if err != nil {
		t.Fatalf("a payload from a later version did not parse: %v", err)
	}
	if got.Redacted["future-category"] != 3 {
		t.Fatalf("the unknown category was dropped: %v", got.Redacted)
	}
}

func TestParsePayloadRefusesGarbage(t *testing.T) {
	if _, err := ParsePayload([]byte(`{"kind":"prompts"`)); err == nil {
		t.Fatal("a truncated payload parsed")
	}
	if _, err := ParsePayload([]byte(`{"kind":"roadmap"}`)); err == nil {
		t.Fatal("another ledger's payload parsed as a prompts row")
	}
}

func TestBuiltPayloadIsValid(t *testing.T) {
	root := t.TempDir()
	defaultSession(t, root, sessionOne)
	res := mustBuild(t, newStore(t), testOpts(root))
	if err := res.Payload.Valid(); err != nil {
		t.Fatalf("the build produced a payload it would refuse to read back: %v", err)
	}
	raw, err := json.Marshal(res.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParsePayload(raw); err != nil {
		t.Fatalf("the build's own payload does not round-trip: %v", err)
	}
}
