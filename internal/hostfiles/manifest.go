// Package hostfiles publishes an instance's files directory, and the small
// platform-managed items that travel with it, to object storage in an order
// that survives late and duplicate uploads (region HA spec 1 §5.6).
//
// Nothing is overwritten: each change is a new immutable object, and one
// manifest, replaced by compare-and-swap, says which object is current.
package hostfiles

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/carlosframework/platform/internal/release"
)

// MaxFileBytes is the largest file published as one object. release.Store
// takes a whole body in memory, so a larger file is recorded as skipped
// rather than read. Plan 1b lifts this with a streaming put.
const MaxFileBytes = 64 << 20

type Entry struct {
	Object  string `json:"object,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
	Size    int64  `json:"size,omitempty"`
	Mode    uint32 `json:"mode,omitempty"`
	Seq     int64  `json:"seq"`
	Deleted bool   `json:"deleted,omitempty"`
	Torn    bool   `json:"torn,omitempty"`
	Skipped string `json:"skipped,omitempty"`
}

type Manifest struct {
	V        int              `json:"v"`
	Seq      int64            `json:"seq"`
	Entries  map[string]Entry `json:"entries"`
	Platform map[string]Entry `json:"platform"`
}

func ManifestKey(prefix string) string { return prefix + "manifest.json" }

func objectKey(seq int64, sha string) string { return fmt.Sprintf("objects/%016d-%s", seq, sha) }

// CleanPath accepts only a relative, already-clean, slash-separated path
// that stays inside its root. It never repairs a path: a manifest is
// written by this package, so anything else is damage or an attack.
func CleanPath(p string) (string, error) {
	if p == "" || strings.ContainsRune(p, 0) || strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("hostfiles: path %q is not a relative path", p)
	}
	c := path.Clean(p)
	if c != p || c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return "", fmt.Errorf("hostfiles: path %q is not clean or leaves its root", p)
	}
	return c, nil
}

// Load reads the manifest. The bool is false when there is none yet.
func Load(ctx context.Context, s release.Store, prefix string) (Manifest, bool, error) {
	m, _, found, err := load(ctx, s, prefix)
	return m, found, err
}

func load(ctx context.Context, s release.Store, prefix string) (Manifest, string, bool, error) {
	empty := Manifest{V: 1, Entries: map[string]Entry{}, Platform: map[string]Entry{}}
	raw, etag, err := s.Get(ctx, ManifestKey(prefix))
	if errors.Is(err, os.ErrNotExist) {
		return empty, "", false, nil
	}
	if err != nil {
		return Manifest{}, "", false, err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return Manifest{}, "", false, fmt.Errorf("hostfiles: manifest %s: %w", prefix, err)
	}
	if m.V != 1 {
		return Manifest{}, "", false, fmt.Errorf("hostfiles: manifest %s is version %d; this binary reads 1", prefix, m.V)
	}
	if m.Entries == nil {
		m.Entries = map[string]Entry{}
	}
	if m.Platform == nil {
		m.Platform = map[string]Entry{}
	}
	return m, etag, true, nil
}
