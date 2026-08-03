// Package roadmap parses and validates docs/ledgers/roadmap.json — the
// curated file that drives `carlos ledger roadmap publish` — and builds the
// chain entry payload for one publish.
//
// Spec: docs/superpowers/specs/2026-08-03-open-ledgers-design.md §3.5.
package roadmap

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"github.com/carlosframework/platform/internal/ledger"
)

const Schema = 1

const (
	MaxItems = 200
	MaxTitle = 200
	MaxNote  = 500
	MaxRefs  = 8
	MaxRef   = 300
)

var States = []string{"planned", "building", "shipped", "deferred"}

// Item is one line of the roadmap: a capability, its current state, and
// where to read more.
type Item struct {
	Title string   `json:"title"`
	State string   `json:"state"`
	Note  string   `json:"note,omitempty"`
	Refs  []string `json:"refs,omitempty"`
}

// File is docs/ledgers/roadmap.json's own shape — the curated input, edited
// by ordinary PRs. It is never what gets published verbatim: BuildPayload
// commits to its BYTES via a hash, not its parsed fields, so a byte-for-byte
// change to formatting alone still changes what the chain records.
type File struct {
	Schema  int    `json:"schema"`
	Updated string `json:"updated"` // YYYY-MM-DD
	Note    string `json:"note,omitempty"`
	Items   []Item `json:"items"`
}

// Payload is the CHAIN ENTRY payload for one publish. It carries the file's
// hash, never the file's bytes: the corpus is the blob, the chain commits to
// it, and the page fetches it by sha. blob KEY is deliberately absent — the
// renderer builds the key from its own URL plus this sha, so a payload can
// never steer a reader at another object (plan ruling #11).
type Payload struct {
	Kind       string         `json:"kind"` // always "roadmap"
	Source     string         `json:"source"`
	BlobSHA256 string         `json:"blob_sha256"`
	Bytes      int            `json:"bytes"`
	Items      int            `json:"items"`
	Counts     map[string]int `json:"counts"` // all four states, always present, zeros included
	Updated    string         `json:"updated"`
	Note       string         `json:"note,omitempty"`
}

func validState(s string) bool {
	for _, v := range States {
		if v == s {
			return true
		}
	}
	return false
}

// Parse decodes and validates raw as a roadmap File. DisallowUnknownFields
// turns an input typo into a loud failure at publish time rather than a
// silently-dropped field (Global Constraints: "repo-local input files are
// strict").
func Parse(raw []byte) (File, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var f File
	if err := dec.Decode(&f); err != nil {
		return File{}, fmt.Errorf("roadmap: %w", err)
	}
	if f.Schema != Schema {
		return File{}, fmt.Errorf("roadmap: schema %d, want %d", f.Schema, Schema)
	}
	if len(f.Items) > MaxItems {
		return File{}, fmt.Errorf("roadmap: %d items exceeds cap %d", len(f.Items), MaxItems)
	}
	for i, it := range f.Items {
		if strings.TrimSpace(it.Title) == "" {
			return File{}, fmt.Errorf("roadmap: item %d has an empty title", i)
		}
		if len(it.Title) > MaxTitle {
			return File{}, fmt.Errorf("roadmap: item %d title exceeds %d bytes", i, MaxTitle)
		}
		if !validState(it.State) {
			return File{}, fmt.Errorf("roadmap: item %d (%q) has unknown state %q, want one of %v", i, it.Title, it.State, States)
		}
		if len(it.Note) > MaxNote {
			return File{}, fmt.Errorf("roadmap: item %d (%q) note exceeds %d bytes", i, it.Title, MaxNote)
		}
		if len(it.Refs) > MaxRefs {
			return File{}, fmt.Errorf("roadmap: item %d (%q) has %d refs, exceeds cap %d", i, it.Title, len(it.Refs), MaxRefs)
		}
		for _, r := range it.Refs {
			if len(r) > MaxRef {
				return File{}, fmt.Errorf("roadmap: item %d (%q) has a ref exceeding %d bytes", i, it.Title, MaxRef)
			}
		}
	}
	return f, nil
}

// validSource rejects an absolute path or one that escapes upward via "..",
// so BuildPayload's Source field is always a clean, repo-relative path — the
// published record of "which file this blob came from" must never be able
// to point outside the repo it was read from.
func validSource(source string) error {
	if source == "" {
		return fmt.Errorf("roadmap: empty source path")
	}
	if path.IsAbs(source) {
		return fmt.Errorf("roadmap: source %q must be repo-relative, not absolute", source)
	}
	clean := path.Clean(source)
	if clean != source || clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("roadmap: source %q escapes its repo root", source)
	}
	return nil
}

// BuildPayload parses+validates raw, then builds the payload published for
// it. The hash commits to raw VERBATIM (ledger.SHA256Hex) — exactly the
// bytes on disk, so `sha256sum docs/ledgers/roadmap.json` matches the
// published blob_sha256 with no canonicalization step in between.
func BuildPayload(raw []byte, source string) (Payload, error) {
	if err := validSource(source); err != nil {
		return Payload{}, err
	}
	f, err := Parse(raw)
	if err != nil {
		return Payload{}, err
	}
	counts := make(map[string]int, len(States))
	for _, s := range States {
		counts[s] = 0
	}
	for _, it := range f.Items {
		counts[it.State]++
	}
	return Payload{
		Kind:       "roadmap",
		Source:     source,
		BlobSHA256: ledger.SHA256Hex(raw),
		Bytes:      len(raw),
		Items:      len(f.Items),
		Counts:     counts,
		Updated:    f.Updated,
		Note:       f.Note,
	}, nil
}
