package prompts

import (
	"encoding/json"
	"fmt"
	"regexp"
	"time"

	"github.com/carlosframework/platform/internal/ledger/prompts/redact"
)

// slugRe and sourceRe are the two identifiers a payload carries. Both are the
// kebab shapes store.Slugify and carbon.SourceLabel produce; restated here
// rather than imported because this is a VALIDATOR of bytes off a public
// chain, and it must judge a row written by any version of any tool.
var (
	slugRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	sourceRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	shaRe    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// MaxContributor bounds the one free-text field in the payload. A name is a
// name; a payload is 64 KiB.
const MaxContributor = 200

// Valid checks everything a reader of the public chain can check about a
// prompts row WITHOUT the corpus in hand. It is CLOCK-FREE — every rule is a
// property of the row itself, so two machines reading the same chain agree
// about it however their clocks are set.
//
// The counts are checked against each other where the arithmetic is knowable:
// a corpus cannot have withheld, reviewed or summarised more sessions than it
// has rows. Redactions is NOT checked against sum(Redacted), because the two
// count in different units on purpose (see Payload's doc).
func (p Payload) Valid() error {
	if p.Kind != LedgerName {
		return fmt.Errorf("prompts: kind %q, want %q", p.Kind, LedgerName)
	}
	if !slugRe.MatchString(p.Slug) {
		return fmt.Errorf("prompts: slug %q must be lowercase letters, digits and hyphens, 1-64 bytes", p.Slug)
	}
	if p.Contributor == "" {
		return fmt.Errorf("prompts: contributor is empty — a corpus with no attribution is not a contributor's working record")
	}
	if len(p.Contributor) > MaxContributor {
		return fmt.Errorf("prompts: contributor is %d bytes, over the %d cap", len(p.Contributor), MaxContributor)
	}
	if !sourceRe.MatchString(p.Source) {
		return fmt.Errorf("prompts: source %q must be an anonymous machine label — lowercase letters, digits and hyphens, never a hostname", p.Source)
	}
	if !shaRe.MatchString(p.ManifestSHA256) {
		return fmt.Errorf("prompts: manifest_sha256 %q is not a lowercase 64-hex sha256 — the page builds a blob key from it", p.ManifestSHA256)
	}
	if p.Files < 1 {
		return fmt.Errorf("prompts: files is %d — a manifest that names nothing commits to nothing", p.Files)
	}
	for _, f := range []struct {
		name string
		v    int
	}{
		{"bytes", p.Bytes},
		{"sessions", p.Sessions},
		{"prompts", p.Prompts},
		{"summarised", p.Summarised},
		{"redactions", p.Redactions},
		{"withheld", p.Withheld},
		{"omitted", p.Omitted},
		{"security_reviewed", p.SecurityReviewed},
	} {
		if f.v < 0 {
			return fmt.Errorf("prompts: %s is %d", f.name, f.v)
		}
	}
	for _, f := range []struct {
		name string
		v    int
	}{
		{"withheld", p.Withheld},
		{"summarised", p.Summarised},
		{"security_reviewed", p.SecurityReviewed},
	} {
		if f.v > p.Sessions {
			return fmt.Errorf("prompts: %s is %d against %d sessions", f.name, f.v, p.Sessions)
		}
	}
	// Every published category must be present, zeros included. UNKNOWN
	// categories are accepted: wire shapes are additive forever, and a row
	// written after a fifteenth category was added must still parse here.
	for _, c := range redact.Categories() {
		n, ok := p.Redacted[string(c)]
		if !ok {
			return fmt.Errorf("prompts: redacted is missing the category %q — every category publishes, zeros included", c)
		}
		if n < 0 {
			return fmt.Errorf("prompts: redacted[%q] is %d", c, n)
		}
	}
	for k, v := range p.Redacted {
		if v < 0 {
			return fmt.Errorf("prompts: redacted[%q] is %d", k, v)
		}
	}
	if p.GeneratedAt == "" {
		return fmt.Errorf("prompts: generated_at is empty")
	}
	if _, err := time.Parse(time.RFC3339, p.GeneratedAt); err != nil {
		return fmt.Errorf("prompts: generated_at %q is not RFC3339: %w", p.GeneratedAt, err)
	}
	return nil
}

// ParsePayload decodes a chain entry's payload as a prompts row and validates
// it. Decoding is NOT strict about unknown fields — wire shapes are additive
// forever, and a row written by a later version must still parse — while
// validation is strict about everything it does know.
func ParsePayload(raw json.RawMessage) (Payload, error) {
	var p Payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return Payload{}, fmt.Errorf("prompts: unreadable payload: %w", err)
	}
	if err := p.Valid(); err != nil {
		return Payload{}, err
	}
	return p, nil
}

// buildPayload derives the chain entry from the manifest the corpus produced.
// It carries the manifest's HASH and aggregate counts, and deliberately no
// blob key and no file name (ruling 6).
//
// generatedAt arrives as an argument rather than off the manifest, because the
// manifest is a hashed object and deliberately carries no clock (see its doc).
// The payload is the one place a build's wall clock still publishes, and it is
// safe there: a chain entry is written once per publish and nothing is
// content-addressed by it.
func buildPayload(m Manifest, sha string, bytes int, redacted map[string]int, generatedAt string) Payload {
	return Payload{
		Kind:             LedgerName,
		Slug:             m.Slug,
		Contributor:      m.Contributor,
		Source:           m.Source,
		ManifestSHA256:   sha,
		Files:            len(m.Files),
		Bytes:            bytes,
		Sessions:         m.Totals.Sessions,
		Prompts:          m.Totals.Prompts,
		Summarised:       m.Totals.Summarised,
		Redactions:       m.Totals.Redactions,
		Redacted:         redacted,
		Withheld:         m.Totals.Withheld,
		Omitted:          m.Totals.Omitted,
		SecurityReviewed: m.Totals.SecurityReviewed,
		GeneratedAt:      generatedAt,
	}
}
