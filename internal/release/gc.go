// On-box version-store collection (issue #221, spec
// 2026-08-22-release-gc-design.md §4): which staged binaries under
// <opt>/versions are safe to unlink, and the unlinking itself.
//
// prune.go is the bucket sibling — same posture, different store. Everything
// here is FAIL CLOSED: any error listing live/, reading the registry, or
// walking versions/ aborts the whole answer and collects nothing. "Collect
// what we could see" is exactly the bug that posture prevents, because a
// live/ that fails to list would otherwise read as "nothing is referenced"
// and take the running fleet's binaries with it.
//
// The ruling this file implements: the version store is a disposable CACHE of
// the bucket, not a local rollback archive. ensureStaged re-downloads and
// sha256-verifies any missing version, so retention here is expressed as
// "referenced or recent" rather than as prune.go's keep-N.
package release

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// DefaultGCGrace protects anything staged more recently than this, whatever
// references it. It is the race guard: ensureStaged writes the binary BEFORE
// the live symlink is swapped, so a sweep landing in that gap would otherwise
// delete the very version it is about to point at. A day is far above the
// hourly adopt cadence, so a stage whose symlink swap failed gets many passes
// to retry before its bytes are ever considered.
const DefaultGCGrace = 24 * time.Hour

// Collectable is one staged file the sweep may remove: its absolute path and
// the bytes it occupies, so a dry-run totals them without a second stat pass.
type Collectable struct {
	Path  string
	Bytes int64
}

// GCEligible returns the staged files under <opt>/versions that are safe to
// delete, oldest first — a deterministic order, so two dry-runs of an
// unchanged box print the same list.
//
// A file is protected if it is any of:
//
//   - the target of any symlink under <opt>/live (running units, exec
//     children, cold-wake materialization, and the alias links adoption mints
//     that nothing execs — every execution path in the tree resolves one)
//   - named by any route's Version or PrevVersion, the same pins
//     retentionPass hands PruneEligible as alsoProtected
//   - newer than grace
//
// Manifest siblings with a living binary are never selected on their own:
// they travel with their binary in Collect. An ORPHANED manifest — binary
// already gone — is selected like a binary, or nothing would ever remove it.
// An absent version store is not an error — a box that has never adopted
// anything has nothing to collect.
//
// Shape contract a test leans on (TestGCEligibleFailsClosedOnUnreadableLiveDir
// asserts the nil half): success-with-nothing returns an EMPTY, NON-NIL
// slice; every error path returns a nil one. Keep the asymmetry — it is what
// lets "found nothing" and "could not answer" be told apart without
// re-reading err.
func GCEligible(optDir string, routes []registry.Route, now time.Time, grace time.Duration) ([]Collectable, error) {
	root := versionsDir(optDir)
	if _, err := os.Stat(root); err != nil {
		if os.IsNotExist(err) {
			return []Collectable{}, nil
		}
		return nil, fmt.Errorf("gc: version store: %w", err)
	}
	protected, err := liveTargets(optDir)
	if err != nil {
		return nil, err
	}
	for _, rt := range routes {
		if rt.App == "" {
			continue
		}
		acct := RouteAccount(rt)
		for _, v := range []string{rt.Version, rt.PrevVersion} {
			if v == "" {
				continue
			}
			protected[filepath.Clean(VersionPath(optDir, acct, v, rt.App))] = true
		}
	}

	cutoff := now.Add(-grace)
	type candidate struct {
		c   Collectable
		mod time.Time
	}
	var cands []candidate
	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err // fail closed: an unreadable subtree aborts the answer
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		isManifest := strings.HasSuffix(path, stagedManifestSuffix)
		if isManifest {
			// A manifest with a LIVING binary travels with it (Collect
			// removes the sibling) and is never selected alone. But an
			// ORPHAN — its binary already gone, from a past partial sweep or
			// a hand sweep like tito's — is selected by nothing else, ever,
			// and keeps its <ver>/<acct> directories unprunable. It falls
			// through and is judged like a binary, under the BINARY's
			// protections (below): a pinned version's orphan stays, since
			// the dangling-link repair may be about to re-stage beside it.
			if _, err := os.Stat(strings.TrimSuffix(path, stagedManifestSuffix)); err == nil {
				return nil // collected with its binary, never alone
			} else if !os.IsNotExist(err) {
				return err // fail closed: an unanswerable sibling aborts the answer
			}
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		// <ver>/<app> (ops) or <ver>/<acct>/<app> (everyone else). Any other
		// depth is not a shape this store writes, so it is not ours to delete.
		//
		// A stale <app>.tmp from a crashed WriteFileAtomic sits at these same
		// depths and is INTENTIONALLY collectable: an in-flight one is
		// grace-protected by its fresh mtime, so only crashed orphans age
		// into eligibility — a decision, not an accident of the filter.
		switch len(strings.Split(filepath.ToSlash(rel), "/")) {
		case 2, 3:
		default:
			return nil
		}
		clean := filepath.Clean(path)
		// An orphan manifest is protected exactly when its binary would be:
		// the pin names the binary path, and what it is really protecting is
		// the VERSION, sibling included.
		protKey := clean
		if isManifest {
			protKey = strings.TrimSuffix(clean, stagedManifestSuffix)
		}
		if protected[protKey] {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.ModTime().After(cutoff) {
			return nil
		}
		cands = append(cands, candidate{Collectable{Path: clean, Bytes: info.Size()}, info.ModTime()})
		return nil
	})
	if walkErr != nil {
		return nil, fmt.Errorf("gc: walk version store: %w", walkErr)
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].mod.Equal(cands[j].mod) {
			return cands[i].c.Path < cands[j].c.Path
		}
		return cands[i].mod.Before(cands[j].mod)
	})
	out := make([]Collectable, len(cands))
	for i, c := range cands {
		out[i] = c.c
	}
	return out, nil
}

// liveTargets reads every symlink under <opt>/live and returns the cleaned
// paths they point at.
//
// os.Readlink, deliberately NOT filepath.EvalSymlinks: a DANGLING link must
// not error the sweep. Its target is already gone, so it protects nothing,
// and EvalSymlinks would turn one broken route into a refusal to collect
// anything on the box. DanglingLiveLinks reports them separately so they are
// named rather than silently skipped.
//
// An absent live dir yields an empty set, not an error: a box with staged
// versions and no live dir has nothing running out of the store, and the
// registry pins plus the grace window still apply.
func liveTargets(optDir string) (map[string]bool, error) {
	dir := liveDir(optDir)
	ents, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]bool{}, nil
		}
		return nil, fmt.Errorf("gc: read live dir: %w", err)
	}
	out := make(map[string]bool, len(ents))
	for _, e := range ents {
		if e.Type()&os.ModeSymlink == 0 {
			continue
		}
		target, err := os.Readlink(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, fmt.Errorf("gc: readlink %s: %w", e.Name(), err)
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(dir, target)
		}
		out[filepath.Clean(target)] = true
	}
	return out, nil
}

// DanglingLiveLinks reports live links whose target no longer exists. Such a
// route has no binary to exec, which is worth a log line: this sweep is the
// one pass positioned to notice. It never affects what GCEligible selects.
func DanglingLiveLinks(optDir string) ([]string, error) {
	dir := liveDir(optDir)
	ents, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("gc: read live dir: %w", err)
	}
	var out []string
	for _, e := range ents {
		if e.Type()&os.ModeSymlink == 0 {
			continue
		}
		link := filepath.Join(dir, e.Name())
		if _, err := os.Stat(link); err != nil && os.IsNotExist(err) {
			out = append(out, link)
		}
	}
	sort.Strings(out)
	return out, nil
}

// Collect unlinks each Collectable and its staged manifest sibling, then
// removes any directory the removal left empty. A Collectable may itself BE
// an orphaned manifest (GCEligible selects those when their binary is gone);
// its "sibling" removal is then a harmless no-op.
//
// Idempotent: an already-absent file counts as removed, so a re-run after a
// partial failure — or a race with another sweep — finishes the job instead
// of erroring. A per-file failure does NOT stop the sweep: one busy or
// permission-odd file is no reason to leave the other eight hundred in place,
// so the error is collected and the rest still runs.
//
// Refuses any path outside the version store root and any path that is
// currently live. Directory pruning is os.Remove, NEVER os.RemoveAll. A
// version directory that still holds another account's binary must survive by
// construction rather than by a check that could be wrong — os.Remove simply
// fails on a non-empty directory, and that failure is the guard. It climbs
// from the deleted file's parent toward the version store root, stopping at
// the first directory that will not go, and never removes the root itself.
func Collect(optDir string, cs []Collectable) (int64, []error) {
	root := filepath.Clean(versionsDir(optDir))
	rootSep := root + string(os.PathSeparator)

	var freed int64
	var errs []error
	parents := map[string]bool{}
	for _, c := range cs {
		// Refuse paths outside the version store root.
		if !strings.HasPrefix(c.Path, rootSep) {
			errs = append(errs, fmt.Errorf("gc: path outside version store: %s", c.Path))
			continue
		}

		// Re-read live/ immediately before EACH unlink, never from a snapshot
		// taken at selection or even at Collect entry. The agent's
		// fast-converge loop repoints live/<host> from a DIFFERENT process on
		// a 2s poll, so a rollback — a channel re-promoted to a version staged
		// more than grace ago — can land a link on a selected file mid-sweep,
		// and a single stale snapshot would then unlink a binary live/ names.
		// adoptHost's dangling-link repair heals the residual
		// readlink-to-unlink microsecond window; this check is what keeps the
		// window microseconds instead of a whole sweep. Tens of readlinks per
		// file at this call frequency is nothing.
		live, err := readLiveTargets(optDir)
		if err != nil {
			// Fail closed for everything not yet unlinked: with no answer
			// from live/, nothing more is provably unreferenced.
			errs = append(errs, err)
			break
		}

		// Refuse paths that are currently live — for a manifest Collectable,
		// the liveness that matters is its binary sibling's (an orphan whose
		// binary reappeared is an orphan no longer).
		if live[strings.TrimSuffix(c.Path, stagedManifestSuffix)] {
			errs = append(errs, fmt.Errorf("gc: path is live: %s", c.Path))
			continue
		}

		if err := removeIfPresent(c.Path); err != nil {
			errs = append(errs, err)
			continue
		}
		// freed is deliberately approximate, in BOTH directions — do not
		// "fix" one side into a lie in the other. It counts c.Bytes for an
		// already-absent file (removeIfPresent treats absent as removed, so
		// an idempotent re-run OVERSTATES), and the manifest sibling removed
		// just below is unlinked but never counted (UNDERSTATES — its size
		// was never stat'd, and a second stat pass is what Collectable.Bytes
		// exists to avoid).
		freed += c.Bytes
		if err := removeIfPresent(c.Path + stagedManifestSuffix); err != nil {
			errs = append(errs, err)
		}
		parents[filepath.Dir(c.Path)] = true
	}
	ordered := make([]string, 0, len(parents))
	for d := range parents {
		ordered = append(ordered, d)
	}
	// Deepest first, so <ver>/<acct> is tried before <ver>.
	// Sort by path separator count to identify directory depth.
	sort.Slice(ordered, func(i, j int) bool {
		return strings.Count(ordered[i], string(os.PathSeparator)) > strings.Count(ordered[j], string(os.PathSeparator))
	})
	for _, d := range ordered {
		// Two conditions guard against removing the root:
		// d != root and HasPrefix(d, rootSep) are each independently sufficient,
		// since HasPrefix(root, root+"/") is always false. Defence in depth, and
		// documenting intent — remove either but understand neither is redundant alone.
		for d != root && strings.HasPrefix(d, rootSep) {
			if err := os.Remove(d); err != nil {
				break // still occupied, unremovable, or already gone: stop climbing
			}
			d = filepath.Dir(d)
		}
	}
	return freed, errs
}

// readLiveTargets is Collect's per-unlink liveness read. A var, not a call,
// so a test can interleave a repoint between two unlinks — the real race is
// cross-process and cannot be staged deterministically in-process.
var readLiveTargets = liveTargets

func removeIfPresent(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("gc: %w", err)
	}
	return nil
}

// HumanBytes renders a byte count for a log line or an operator's terminal.
// cli.go carries a *int64 twin for status tables (it renders "-" for an
// absent reading, which is a table concern, not this one).
func HumanBytes(b int64) string {
	f := float64(b)
	switch {
	case f >= 1<<30:
		return fmt.Sprintf("%.1fGB", f/(1<<30))
	case f >= 1<<20:
		return fmt.Sprintf("%.1fMB", f/(1<<20))
	case f >= 1<<10:
		return fmt.Sprintf("%.1fKB", f/(1<<10))
	default:
		return fmt.Sprintf("%dB", b)
	}
}
