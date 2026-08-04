// Package contributors turns a projected `gh` commit feed into a curated,
// full-replacement snapshot of who built a set of repos: humans by GitHub
// login, AI by the display name on a Co-Authored-By trailer whose email
// domain is Anthropic's. No network here — the collector (source_gh.go) is
// injectable and pure once given its Source; only `carlos ledger
// contributors accrue` (a later task) does I/O.
//
// Spec: docs/superpowers/specs/2026-08-03-open-ledgers-design.md §3.2, §6.1.
package contributors

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/ledger"
)

const Schema = 1

const (
	MaxContributors = 200
	// MaxName is GitHub's own display-name limit (github.com/settings/profile
	// caps it at 255 bytes). A published payload cap that's tighter than
	// GitHub's own would hard-error a whole accrual over one long CJK name
	// with no operator remedy short of asking the contributor to shorten
	// their own profile.
	MaxName           = 255
	MaxBio            = 280
	MaxURL            = 300
	MaxRepos          = 16
	MaxCommitsPerRepo = 5000
)

// Contributor is Eleven's row verbatim (§3.2). Hidden is declared so a
// hidden overlay row round-trips and a consumer reusing this schema parses —
// this generator never emits it true, because a hidden contributor is
// dropped from the list entirely rather than published with a flag (ruling
// #16).
type Contributor struct {
	ID      string `json:"id"`   // "gh:<login>" | "ai:<slug>"
	Kind    string `json:"kind"` // "human" | "ai"
	Name    string `json:"name"`
	Bio     string `json:"bio"`
	Commits int    `json:"commits"`
	URL     string `json:"url"`
	Avatar  string `json:"avatar"` // published; NEVER rendered as an image (page rules)
	Hidden  bool   `json:"hidden,omitempty"`
}

// Payload is the whole current-state document — one entry per accrual, a
// full replacement, because that is what Eleven publishes and what a reader
// of "who built this" wants: the list, not a diff to apply (ruling #12).
type Payload struct {
	UpdatedAt    string        `json:"updated_at"` // RFC3339 UTC
	Repo         string        `json:"repo"`       // every repo aggregated, comma-joined, in order
	Metric       string        `json:"metric"`     // "commits" | "commits since YYYY-MM-DD"
	Contributors []Contributor `json:"contributors"`
}

// idHumanPrefix / idAIPrefix pin the two id shapes this package ever
// produces or accepts.
const (
	idHumanPrefix = "gh:"
	idAIPrefix    = "ai:"
)

const (
	KindHuman = "human"
	KindAI    = "ai"
)

// valid checks one row's fields — everything the wire caps and the id/kind
// pairing require. A "gh:" id must be kind human and an "ai:" id must be
// kind ai: the prefix and the kind are the same fact said twice, and letting
// them disagree would be a schema that lies about itself.
func (c Contributor) valid() error {
	if c.ID == "" {
		return fmt.Errorf("contributors: empty id")
	}
	switch {
	case strings.HasPrefix(c.ID, idHumanPrefix):
		if c.Kind != KindHuman {
			return fmt.Errorf("contributors: %q: kind %q, want %q for a %s id", c.ID, c.Kind, KindHuman, idHumanPrefix)
		}
	case strings.HasPrefix(c.ID, idAIPrefix):
		if c.Kind != KindAI {
			return fmt.Errorf("contributors: %q: kind %q, want %q for an %s id", c.ID, c.Kind, KindAI, idAIPrefix)
		}
	default:
		return fmt.Errorf("contributors: %q: id must start with %q or %q", c.ID, idHumanPrefix, idAIPrefix)
	}
	if strings.TrimSpace(c.Name) == "" {
		return fmt.Errorf("contributors: %q: empty name", c.ID)
	}
	if len(c.Name) > MaxName {
		return fmt.Errorf("contributors: %q: name exceeds %d bytes", c.ID, MaxName)
	}
	if len(c.Bio) > MaxBio {
		return fmt.Errorf("contributors: %q: bio exceeds %d bytes", c.ID, MaxBio)
	}
	if c.URL != "" {
		if !strings.HasPrefix(c.URL, "https://") {
			return fmt.Errorf("contributors: %q: url %q must be an https:// URL", c.ID, c.URL)
		}
		if len(c.URL) > MaxURL {
			return fmt.Errorf("contributors: %q: url exceeds %d bytes", c.ID, MaxURL)
		}
	}
	if c.Avatar != "" {
		if !strings.HasPrefix(c.Avatar, "https://") {
			return fmt.Errorf("contributors: %q: avatar %q must be an https:// URL", c.ID, c.Avatar)
		}
		if len(c.Avatar) > MaxURL {
			return fmt.Errorf("contributors: %q: avatar exceeds %d bytes", c.ID, MaxURL)
		}
	}
	if c.Commits < 0 {
		return fmt.Errorf("contributors: %q: commits %d is negative", c.ID, c.Commits)
	}
	return nil
}

// Valid checks the whole payload: the wire caps, that updated_at is a real
// RFC3339 timestamp, and that every row validates and has a unique id.
func (p Payload) Valid() error {
	if len(p.Contributors) > MaxContributors {
		return fmt.Errorf("contributors: %d contributors exceeds cap %d", len(p.Contributors), MaxContributors)
	}
	if strings.TrimSpace(p.Repo) == "" {
		return fmt.Errorf("contributors: empty repo")
	}
	if strings.TrimSpace(p.Metric) == "" {
		return fmt.Errorf("contributors: empty metric")
	}
	if _, err := time.Parse(time.RFC3339, p.UpdatedAt); err != nil {
		return fmt.Errorf("contributors: updated_at %q is not RFC3339: %w", p.UpdatedAt, err)
	}
	seen := make(map[string]bool, len(p.Contributors))
	for _, c := range p.Contributors {
		if err := c.valid(); err != nil {
			return err
		}
		if seen[c.ID] {
			return fmt.Errorf("contributors: duplicate id %q in payload", c.ID)
		}
		seen[c.ID] = true
	}
	return nil
}

// BuildPayload assembles and validates the published document. repos names
// every repo aggregated into rows, comma-joined IN ORDER (ruling #13): a
// field that says what the counts cover must not undercount them. metric
// names its window (ruling #14): "commits" for full history, "commits since
// YYYY-MM-DD" when since narrows it — a label that says "commits" over a
// windowed count is a small lie that compounds.
//
// The FINAL check is the marshalled payload's own byte size against
// ledger.MaxPayload — deliberately done HERE, after every per-field cap has
// already passed, because per-field caps (MaxName, MaxBio, MaxURL ×2) times
// MaxContributors rows can still sum past the wire cap even when no single
// row is individually invalid. Refusing locally, naming the measured size,
// the cap and the row count, is what lets an operator narrow -repos or
// -since instead of getting an opaque 413 from the write door.
func BuildPayload(rows []Contributor, repos []string, since time.Time, now time.Time) (Payload, error) {
	if len(repos) == 0 {
		return Payload{}, fmt.Errorf("contributors: no repos given")
	}
	if len(repos) > MaxRepos {
		return Payload{}, fmt.Errorf("contributors: %d repos exceeds cap %d", len(repos), MaxRepos)
	}
	if len(rows) > MaxContributors {
		return Payload{}, fmt.Errorf("contributors: %d contributors exceeds cap %d", len(rows), MaxContributors)
	}
	metric := "commits"
	if !since.IsZero() {
		metric = "commits since " + since.UTC().Format("2006-01-02")
	}
	p := Payload{
		UpdatedAt:    now.UTC().Format(time.RFC3339),
		Repo:         strings.Join(repos, ","),
		Metric:       metric,
		Contributors: rows,
	}
	if err := p.Valid(); err != nil {
		return Payload{}, err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return Payload{}, fmt.Errorf("contributors: marshalling payload: %w", err)
	}
	if len(raw) >= ledger.MaxPayload {
		return Payload{}, fmt.Errorf("contributors: payload is %d bytes, at or over the %d byte ledger cap, with %d contributors — narrow -repos or -since",
			len(raw), ledger.MaxPayload, len(rows))
	}
	return p, nil
}

// ParsePayload decodes a chain entry's payload as a contributors snapshot
// and validates it. Decoding is NOT strict about unknown fields: wire shapes
// are additive forever, and a row written by a later version must still
// parse here (matching carbon.ParsePayload's convention). Validation is
// strict about everything it does know.
func ParsePayload(raw json.RawMessage) (Payload, error) {
	var p Payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return Payload{}, fmt.Errorf("contributors: unreadable payload: %w", err)
	}
	if err := p.Valid(); err != nil {
		return Payload{}, err
	}
	return p, nil
}

// Same reports whether a and b describe the same snapshot, ignoring
// updated_at — the field that changes on every accrual even when nothing
// else did. Comparing marshalled bytes (rather than adding a digest field)
// keeps the schema Eleven's verbatim.
func Same(a, b Payload) bool {
	a.UpdatedAt = ""
	b.UpdatedAt = ""
	ab, errA := json.Marshal(a)
	bb, errB := json.Marshal(b)
	if errA != nil || errB != nil {
		return false
	}
	return string(ab) == string(bb)
}
