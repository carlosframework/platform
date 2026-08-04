package contributors

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// overlayItem is docs/ledgers/contributors.json's own per-entry shape — the
// curated input, edited by ordinary PRs.
type overlayItem struct {
	ID     string `json:"id"`
	Hidden bool   `json:"hidden,omitempty"`
	Bio    string `json:"bio,omitempty"`
	URL    string `json:"url,omitempty"`
	Avatar string `json:"avatar,omitempty"`
}

// overlayFile is docs/ledgers/contributors.json's top-level shape.
type overlayFile struct {
	Schema       int           `json:"schema"`
	Contributors []overlayItem `json:"contributors"`
}

// Overlay is the parsed, validated curated file: hide anyone, but write a
// biography only for an "ai:" row (ruling #17). A human's bio comes from
// their own GitHub profile and from nowhere else — a repo file that let one
// contributor write another's public biography is a hole this package
// closes at parse time, not at render time.
type Overlay struct {
	items map[string]overlayItem
}

// ParseOverlay parses and validates the curated overlay file.
// DisallowUnknownFields, matching roadmap.Parse and milestones.ParseOverlay
// (Global Constraints: "repo-local input files are strict").
func ParseOverlay(raw []byte) (Overlay, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var f overlayFile
	if err := dec.Decode(&f); err != nil {
		return Overlay{}, fmt.Errorf("contributors overlay: %w", err)
	}
	if f.Schema != Schema {
		return Overlay{}, fmt.Errorf("contributors overlay: schema %d, want %d", f.Schema, Schema)
	}

	items := make(map[string]overlayItem, len(f.Contributors))
	for i, it := range f.Contributors {
		if it.ID == "" {
			return Overlay{}, fmt.Errorf("contributors overlay: item %d has an empty id", i)
		}
		if _, dup := items[it.ID]; dup {
			return Overlay{}, fmt.Errorf("contributors overlay: duplicate id %q", it.ID)
		}
		if !strings.HasPrefix(it.ID, idAIPrefix) && (it.Bio != "" || it.URL != "" || it.Avatar != "") {
			return Overlay{}, fmt.Errorf("contributors overlay: item %d (%q): bio/url/avatar may only be set for %q ids, not a human's own", i, it.ID, idAIPrefix)
		}
		items[it.ID] = it
	}
	return Overlay{items: items}, nil
}

// Apply layers the overlay onto a collected contributor list: a hidden id
// is dropped entirely (ruling #16 — not published with a flag), and an
// "ai:" row's bio/url/avatar are overridden when the overlay sets them.
// Rows the overlay never mentions pass through unchanged.
func (o Overlay) Apply(in []Contributor) []Contributor {
	out := make([]Contributor, 0, len(in))
	for _, c := range in {
		ov, ok := o.items[c.ID]
		if ok && ov.Hidden {
			continue
		}
		if ok {
			if ov.Bio != "" {
				c.Bio = ov.Bio
			}
			if ov.URL != "" {
				c.URL = ov.URL
			}
			if ov.Avatar != "" {
				c.Avatar = ov.Avatar
			}
		}
		out = append(out, c)
	}
	return out
}
