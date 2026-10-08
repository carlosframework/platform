// Tags — the human names releases earn when they reach stable (release
// versioning spec, 2026-08-08). A tag is written once, points at exactly
// one shipped release, and carries the compiled changelog of every
// iteration that led there. Tags are read-side sugar plus an audit record:
// no control-plane flow keys off one, adopt never reads them, and they are
// unsigned for the same reason manifests are — every path that writes one
// sits behind an authenticated door, and nothing that runs code trusts
// them.
package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

// Tag records one cut version: which build it points at, who cut it, and
// the story of how it got there.
type Tag struct {
	Schema    int       `json:"schema"` // 1
	Version   string    `json:"version"`
	Release   string    `json:"release"`
	Commit    string    `json:"commit,omitempty"`
	TaggedAt  time.Time `json:"tagged_at"`
	Actor     string    `json:"actor,omitempty"`
	Changelog string    `json:"changelog,omitempty"`
}

func TagsPrefix(acct, app string) string { return appPrefix(acct, app) + "tags/" }

func TagKey(acct, app, version string) string {
	return TagsPrefix(acct, app) + version + ".json"
}

// GetTag reads one tag; a miss is os.ErrNotExist-wrapped, matching
// GetManifest's contract.
func GetTag(ctx context.Context, s Store, acct, app, version string) (*Tag, error) {
	raw, _, err := s.Get(ctx, TagKey(acct, app, version))
	if err != nil {
		return nil, err
	}
	var t Tag
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, fmt.Errorf("tag at %s: %w", TagKey(acct, app, version), err)
	}
	if t.Version != version {
		return nil, fmt.Errorf("tag at %s names %s", TagKey(acct, app, version), t.Version)
	}
	return &t, nil
}

// ListTags lists an app's tags, semver-descending — newest line first,
// which string order gets wrong the day 0.10.0 exists. Skips key names
// that don't parse as semver and os.ErrNotExist misses (list/delete race).
// Returns other GetTag errors wrapped with the key.
func ListTags(ctx context.Context, s Store, acct, app string) ([]Tag, error) {
	prefix := TagsPrefix(acct, app)
	keys, err := s.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	var out []Tag
	for _, k := range keys {
		name := strings.TrimSuffix(strings.TrimPrefix(k, prefix), ".json")
		if _, ok := ParseSemVer(name); !ok {
			continue
		}
		t, err := GetTag(ctx, s, acct, app, name)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("tag at %s: %w", k, err)
		}
		out = append(out, *t)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, _ := ParseSemVer(out[i].Version)
		b, _ := ParseSemVer(out[j].Version)
		return a.Compare(b) > 0
	})
	return out, nil
}

// writeTag stores a tag under the same immutability rule as every release
// object: create, or confirm byte-identical content already there.
func writeTag(ctx context.Context, s Store, acct, app string, t *Tag) error {
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return putImmutable(ctx, s, TagKey(acct, app, t.Version), raw)
}

// EnsureTag is the promote-to-stable hook: given the release version that
// just landed on stable, make sure its tag exists. Three outcomes, none of
// which may fail a promotion that already happened:
//
//	not an iteration  -> (nil, false, nil): sha builds and explicit
//	                     -version ships never grow invented history.
//	tag exists        -> (tag, false, nil): promote is re-runnable, so
//	                     this must be too.
//	tag cut           -> (tag, true, nil), changelog compiled from every
//	                     iteration of the target, oldest first; then the
//	                     target auto-advances to the next patch —
//	                     best-effort, and never past a target the
//	                     operator already raised.
func claimRawEnsureTag(ctx context.Context, s Store, acct, app, releaseVersion, actor string, now time.Time) (*Tag, bool, error) {
	target, n, ok := SplitIteration(releaseVersion)
	if !ok {
		return nil, false, nil
	}
	if existing, err := GetTag(ctx, s, acct, app, target.String()); err == nil {
		return existing, false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, false, err
	}

	tag := &Tag{Schema: 1, Version: target.String(), Release: releaseVersion, TaggedAt: now, Actor: actor}
	var b strings.Builder
	for i := 1; i <= n; i++ {
		ver := IterationVersion(target, i)
		m, err := GetManifest(ctx, s, acct, app, ver)
		if err != nil {
			// Only skip genuine gaps (not-found); propagate other errors.
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			// For the promoted release itself, any error prevents tag creation.
			if ver == releaseVersion {
				return nil, false, err
			}
			// For other iterations, a transient error also aborts.
			return nil, false, err
		}
		if ver == releaseVersion {
			tag.Commit = m.Commit
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString("## " + ver)
		if m.Label != "" {
			b.WriteString(" — " + m.Label)
		}
		b.WriteString("\n")
		if m.Notes != "" {
			b.WriteString("\n" + strings.TrimRight(m.Notes, "\n") + "\n")
		}
	}
	tag.Changelog = b.String()
	if err := writeTag(ctx, s, acct, app, tag); err != nil {
		return nil, false, err
	}

	// Advance the target — best-effort, and only forward: an unset target
	// stays unset only if the next patch would collide with a HIGHER
	// existing tag (a hotfix line under a fleet already past it).
	next := target.NextPatch()
	cur, etag, err := GetTarget(ctx, s, acct, app)
	if err == nil && (cur == nil || func() bool { c, ok := ParseSemVer(cur.Target); return ok && c.Compare(target) <= 0 }()) {
		if higher, lerr := ListTags(ctx, s, acct, app); lerr == nil {
			blocked := false
			for _, ht := range higher {
				if hv, ok := ParseSemVer(ht.Version); ok && next.Compare(hv) <= 0 {
					blocked = true
					break
				}
			}
			if !blocked {
				// Advance with the etag from our check. The CAS window now spans
				// the full check-then-write, so a lost race is truly advisory
				// (operator's raise wins, concurrent advance is idempotent).
				if cur == nil {
					etag = "" // first write: create-only
				}
				_ = setTargetUnchecked(ctx, s, acct, app, next, actor, now, etag)
			}
		}
	}
	return tag, true, nil
}
func EnsureTag(ctx context.Context, s Store, acct, app, releaseVersion, actor string, now time.Time) (claimResult0 *Tag, claimResult1 bool, claimResult2 error) {
	claimResult2 = WithAppMutation(ctx, s, acct, app, "release.EnsureTag", func(claimContext context.Context) error {
		claimResult0, claimResult1, claimResult2 = claimRawEnsureTag(claimContext, s, acct, app, releaseVersion, actor, now)
		return claimResult2
	})
	return
}
