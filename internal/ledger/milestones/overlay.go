package milestones

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// overlayItem is docs/ledgers/milestones.json's own per-entry shape — the
// curated input, edited by ordinary PRs.
type overlayItem struct {
	Slug  string `json:"slug"`
	Date  string `json:"date"`
	Title string `json:"title"`
	Ref   string `json:"ref"`
}

// overlayFile is docs/ledgers/milestones.json's top-level shape: the
// non-tag, non-PR milestones a curator adds by hand.
type overlayFile struct {
	Schema     int           `json:"schema"`
	Milestones []overlayItem `json:"milestones"`
}

// ParseOverlay parses and validates the curated overlay file, assigning
// each item a stable "curated:<slug>" id and kind "curated" — the slug IS
// the item's dedup identity, so a duplicate slug is a hard parse error
// rather than a silent overwrite of one entry's identity with another's.
// DisallowUnknownFields, matching roadmap.Parse (Global Constraints:
// "repo-local input files are strict").
func ParseOverlay(raw []byte) ([]Milestone, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var f overlayFile
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("milestones overlay: %w", err)
	}
	if f.Schema != Schema {
		return nil, fmt.Errorf("milestones overlay: schema %d, want %d", f.Schema, Schema)
	}

	seenSlug := make(map[string]bool, len(f.Milestones))
	out := make([]Milestone, 0, len(f.Milestones))
	for i, it := range f.Milestones {
		if it.Slug == "" {
			return nil, fmt.Errorf("milestones overlay: item %d has an empty slug", i)
		}
		if seenSlug[it.Slug] {
			return nil, fmt.Errorf("milestones overlay: duplicate slug %q", it.Slug)
		}
		seenSlug[it.Slug] = true

		m := Milestone{
			ID:    "curated:" + it.Slug,
			Date:  it.Date,
			Repo:  "",
			Title: it.Title,
			Ref:   it.Ref,
			Kind:  "curated",
		}
		if err := m.Valid(); err != nil {
			return nil, fmt.Errorf("milestones overlay: item %d (%q): %w", i, it.Slug, err)
		}
		out = append(out, m)
	}
	return out, nil
}
