# Release GC Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Collect unreferenced staged binaries under `/opt/carlos/versions` so a
long-lived box stops filling its root volume with every version it has ever
adopted.

**Architecture:** A pure selector (`GCEligible`) reads the filesystem and the
registry and returns the files safe to unlink; a separate collector (`Collect`)
removes them and prunes emptied directories. The root `carlos adopt` full pass
calls both, immediately *before* `release.Pass`, and a `carlos ops gc -dry-run`
verb exposes the same two functions to an operator. Nothing here touches the
bucket, a release key, or the network.

**Tech Stack:** Go standard library only (`os`, `path/filepath`, `sort`,
`strings`, `time`). No new dependencies.

**Spec:** `docs/superpowers/specs/2026-08-22-release-gc-design.md`

## Global Constraints

- **Issue:** #221. **Layouts:** `versions/<ver>/<app>` (account `bab` /
  `OpsAccount`) and `versions/<ver>/<acct>/<app>` (everyone else) —
  `VersionPath` decides, never string-building.
- **Staged manifest sibling:** `VersionPath(...) + ".manifest.json"`.
- **Grace default:** `24 * time.Hour`.
- **Fail closed:** any error listing `live/`, reading the registry, or walking
  `versions/` aborts selection and collects nothing.
- **Never `os.RemoveAll`** anywhere in this feature. `os.Remove` only.
- **GC never fails the adoption pass** and never calls `log.Fatal`.
- **Gate before every commit:** `go build ./...`, `go vet ./...`,
  `go test ./... -count=1`, `gofmt -l` clean on touched files.
- **Sandbox env for all go commands:** `GOCACHE=/tmp/claude-1001/gocache
  GOFLAGS=-mod=mod GOPROXY=off` (disable the sandbox if the toolchain reports
  "read-only file system").
- **PR only.** Nothing merges to `main` without one.

---

## File Structure

| File | Responsibility |
|---|---|
| `internal/release/gc.go` (create) | Selection + collection of the on-box version store. Sibling to `prune.go` (bucket). |
| `internal/release/gc_test.go` (create) | Table tests for both, against `t.TempDir()`. |
| `internal/release/versions.go` (modify) | Extract `stagedManifestSuffix` so the suffix has one definition. |
| `internal/host/gc.go` (create) | The adopt-pass leg: list routes, sweep, log. Never fatal. |
| `internal/host/gc_test.go` (create) | The leg's behaviour on a temp opt dir. |
| `internal/host/agent.go` (modify) | One call in `RunAdopt`, before `release.Pass`. |
| `internal/ops/gc.go` (create) | `carlos ops gc` verb. |
| `internal/ops/ops.go` (modify) | Dispatch + usage text. |
| `internal/ops/gc_test.go` (create) | Dry-run lists without deleting. |

---

### Task 1: Selection engine

**Files:**
- Create: `internal/release/gc.go`
- Create: `internal/release/gc_test.go`
- Modify: `internal/release/versions.go:158-160`

**Interfaces:**
- Consumes: `versionsDir`, `liveDir`, `VersionPath`, `RouteAccount`,
  `registry.Route` (all existing).
- Produces: `DefaultGCGrace time.Duration`, `type Collectable struct{ Path
  string; Bytes int64 }`, `GCEligible(optDir string, routes []registry.Route,
  now time.Time, grace time.Duration) ([]Collectable, error)`,
  `DanglingLiveLinks(optDir string) ([]string, error)`, and the unexported
  `stagedManifestSuffix` const.

- [ ] **Step 1: Extract the manifest suffix so it has one definition**

In `internal/release/versions.go`, replace the body of `StagedManifestPath`:

```go
// stagedManifestSuffix is what a staged binary's manifest sibling is named,
// relative to the binary itself. Named once because gc.go must recognise a
// sibling to avoid collecting it alone, and a second spelling of ".manifest
// .json" would let the two drift into disagreeing about what a sibling IS.
const stagedManifestSuffix = ".manifest.json"

func StagedManifestPath(optDir, acct, ver, app string) string {
	return VersionPath(optDir, acct, ver, app) + stagedManifestSuffix
}
```

- [ ] **Step 2: Write the failing tests**

Create `internal/release/gc_test.go`:

```go
package release

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// stage writes a binary (and its manifest sibling) at the given age.
func stage(t *testing.T, opt, acct, ver, app string, age time.Duration) string {
	t.Helper()
	if err := StageArtifact(opt, acct, ver, app, []byte("binary "+ver)); err != nil {
		t.Fatalf("StageArtifact %s/%s: %v", ver, app, err)
	}
	if err := StageManifest(opt, acct, ver, app, []byte(`{"v":1}`)); err != nil {
		t.Fatalf("StageManifest %s/%s: %v", ver, app, err)
	}
	p := VersionPath(opt, acct, ver, app)
	old := time.Now().Add(-age)
	for _, f := range []string{p, p + stagedManifestSuffix} {
		if err := os.Chtimes(f, old, old); err != nil {
			t.Fatalf("Chtimes %s: %v", f, err)
		}
	}
	return p
}

func paths(cs []Collectable) map[string]bool {
	out := map[string]bool{}
	for _, c := range cs {
		out[c.Path] = true
	}
	return out
}

func TestGCEligibleProtectsLiveAndPinnedAndRecent(t *testing.T) {
	opt := t.TempDir()
	week := 7 * 24 * time.Hour

	live := stage(t, opt, "bab", "vlive", "console", week)
	pinned := stage(t, opt, "bab", "vpinned", "console", week)
	prev := stage(t, opt, "bab", "vprev", "console", week)
	fresh := stage(t, opt, "bab", "vfresh", "console", time.Minute)
	dead := stage(t, opt, "bab", "vdead", "console", week)

	if err := PointLive(opt, "console.example.com", "bab", "vlive", "console"); err != nil {
		t.Fatalf("PointLive: %v", err)
	}
	routes := []registry.Route{{
		Host: "console.example.com", App: "console",
		Version: "vpinned", PrevVersion: "vprev",
	}}

	got, err := GCEligible(opt, routes, time.Now(), DefaultGCGrace)
	if err != nil {
		t.Fatalf("GCEligible: %v", err)
	}
	have := paths(got)
	for name, p := range map[string]string{"live": live, "pinned": pinned, "prev": prev, "fresh": fresh} {
		if have[p] {
			t.Errorf("%s version %s was selected for collection", name, p)
		}
	}
	if !have[dead] {
		t.Errorf("unreferenced old version %s was NOT selected; got %v", dead, got)
	}
	if len(got) != 1 {
		t.Errorf("selected %d files, want exactly 1: %v", len(got), got)
	}
	if got[0].Bytes != int64(len("binary vdead")) {
		t.Errorf("Bytes = %d, want %d", got[0].Bytes, len("binary vdead"))
	}
}

func TestGCEligibleNeverSelectsAManifestSibling(t *testing.T) {
	opt := t.TempDir()
	stage(t, opt, "bab", "vdead", "console", 7*24*time.Hour)
	got, err := GCEligible(opt, nil, time.Now(), DefaultGCGrace)
	if err != nil {
		t.Fatalf("GCEligible: %v", err)
	}
	for _, c := range got {
		if filepath.Ext(c.Path) == ".json" {
			t.Fatalf("manifest sibling selected on its own: %s", c.Path)
		}
	}
	if len(got) != 1 {
		t.Fatalf("selected %d files, want 1 (the binary alone): %v", len(got), got)
	}
}

func TestGCEligibleSeparatesAccountsSharingAVersionName(t *testing.T) {
	opt := t.TempDir()
	week := 7 * 24 * time.Hour
	mine := stage(t, opt, "bae", "v1", "blog", week)
	theirs := stage(t, opt, "bdk", "v1", "blog", week)
	if err := PointLive(opt, "theirs.example.com", "bdk", "v1", "blog"); err != nil {
		t.Fatalf("PointLive: %v", err)
	}
	got, err := GCEligible(opt, nil, time.Now(), DefaultGCGrace)
	if err != nil {
		t.Fatalf("GCEligible: %v", err)
	}
	have := paths(got)
	if have[theirs] {
		t.Errorf("live version of another account selected: %s", theirs)
	}
	if !have[mine] {
		t.Errorf("unreferenced same-named version not selected: %s", mine)
	}
}

func TestGCEligibleFailsClosedOnUnreadableLiveDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	opt := t.TempDir()
	stage(t, opt, "bab", "vdead", "console", 7*24*time.Hour)
	if err := PointLive(opt, "h.example.com", "bab", "vdead", "console"); err != nil {
		t.Fatalf("PointLive: %v", err)
	}
	dir := filepath.Join(opt, "live")
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })

	got, err := GCEligible(opt, nil, time.Now(), DefaultGCGrace)
	if err == nil {
		t.Fatalf("unreadable live dir returned no error; selected %v", got)
	}
	if got != nil {
		t.Fatalf("unreadable live dir still selected %v", got)
	}
}

func TestGCEligibleEmptyStoreIsNotAnError(t *testing.T) {
	got, err := GCEligible(t.TempDir(), nil, time.Now(), DefaultGCGrace)
	if err != nil {
		t.Fatalf("GCEligible on a box that never adopted: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("selected %v from an empty store", got)
	}
}

func TestGCEligibleResolvesRelativeLiveLinks(t *testing.T) {
	opt := t.TempDir()
	target := stage(t, opt, "bab", "vrel", "console", 7*24*time.Hour)
	if err := os.MkdirAll(filepath.Join(opt, "live"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	rel, err := filepath.Rel(filepath.Join(opt, "live"), target)
	if err != nil {
		t.Fatalf("Rel: %v", err)
	}
	if err := os.Symlink(rel, filepath.Join(opt, "live", "h.example.com")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	got, err := GCEligible(opt, nil, time.Now(), DefaultGCGrace)
	if err != nil {
		t.Fatalf("GCEligible: %v", err)
	}
	if paths(got)[target] {
		t.Fatalf("relative live link failed to protect %s", target)
	}
}

func TestDanglingLiveLinksNamesBrokenRoutesAndProtectsNothing(t *testing.T) {
	opt := t.TempDir()
	if err := os.MkdirAll(filepath.Join(opt, "live"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	link := filepath.Join(opt, "live", "gone.example.com")
	if err := os.Symlink(filepath.Join(opt, "versions", "vgone", "app"), link); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	dangling, err := DanglingLiveLinks(opt)
	if err != nil {
		t.Fatalf("DanglingLiveLinks: %v", err)
	}
	if len(dangling) != 1 || dangling[0] != link {
		t.Fatalf("DanglingLiveLinks = %v, want [%s]", dangling, link)
	}
	// A dangling link must not abort selection.
	if _, err := GCEligible(opt, nil, time.Now(), DefaultGCGrace); err != nil {
		t.Fatalf("dangling link aborted selection: %v", err)
	}
}
```

- [ ] **Step 3: Run the tests to verify they fail**

```bash
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off \
  go test ./internal/release/ -run 'TestGC|TestDangling' -count=1
```

Expected: FAIL — `undefined: GCEligible`, `undefined: Collectable`,
`undefined: DefaultGCGrace`, `undefined: DanglingLiveLinks`.

- [ ] **Step 4: Write the implementation**

Create `internal/release/gc.go`:

```go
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
// Manifest siblings are never selected on their own: they travel with their
// binary in Collect. An absent version store is not an error — a box that has
// never adopted anything has nothing to collect.
func GCEligible(optDir string, routes []registry.Route, now time.Time, grace time.Duration) ([]Collectable, error) {
	root := versionsDir(optDir)
	if _, err := os.Stat(root); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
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
		if strings.HasSuffix(path, stagedManifestSuffix) {
			return nil // collected with its binary, never alone
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		// <ver>/<app> (ops) or <ver>/<acct>/<app> (everyone else). Any other
		// depth is not a shape this store writes, so it is not ours to delete.
		switch len(strings.Split(filepath.ToSlash(rel), "/")) {
		case 2, 3:
		default:
			return nil
		}
		clean := filepath.Clean(path)
		if protected[clean] {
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
```

- [ ] **Step 5: Run the tests to verify they pass**

```bash
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off \
  go test ./internal/release/ -run 'TestGC|TestDangling' -count=1
```

Expected: PASS (7 tests).

- [ ] **Step 6: Run the full gate**

```bash
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off \
  go build ./... && go vet ./... && go test ./... -count=1
gofmt -l internal/release/gc.go internal/release/gc_test.go internal/release/versions.go
```

Expected: all pass; `gofmt -l` prints nothing.

- [ ] **Step 7: Commit**

```bash
git add internal/release/gc.go internal/release/gc_test.go internal/release/versions.go
git commit -m "release GC: select unreferenced staged binaries (#221)

The bucket sibling is prune.go; this is the same fail-closed posture over
the on-box store. Protected: anything live/* resolves to, anything a route
pins via Version/PrevVersion, and anything inside a 24h grace window — the
race guard, since ensureStaged writes the binary before swapping the
symlink."
```

---

### Task 2: Collector

**Files:**
- Modify: `internal/release/gc.go` (append)
- Modify: `internal/release/gc_test.go` (append)

**Interfaces:**
- Consumes: `Collectable`, `stagedManifestSuffix`, `versionsDir` (Task 1).
- Produces: `Collect(optDir string, cs []Collectable) (freed int64, errs []error)`,
  `HumanBytes(b int64) string`.

- [ ] **Step 1: Write the failing tests**

Append to `internal/release/gc_test.go`:

```go
func TestCollectRemovesBinaryAndSiblingAndPrunesEmptyDirs(t *testing.T) {
	opt := t.TempDir()
	week := 7 * 24 * time.Hour
	dead := stage(t, opt, "bae", "vdead", "blog", week)
	keep := stage(t, opt, "bae", "vkeep", "blog", week)

	freed, errs := Collect(opt, []Collectable{{Path: dead, Bytes: 12}})
	if len(errs) != 0 {
		t.Fatalf("Collect errors: %v", errs)
	}
	if freed != 12 {
		t.Errorf("freed = %d, want 12", freed)
	}
	if _, err := os.Stat(dead); !os.IsNotExist(err) {
		t.Errorf("binary survived: %v", err)
	}
	if _, err := os.Stat(dead + stagedManifestSuffix); !os.IsNotExist(err) {
		t.Errorf("manifest sibling survived: %v", err)
	}
	// <ver>/<acct> and <ver> both emptied by that removal, so both go.
	if _, err := os.Stat(filepath.Join(opt, "versions", "vdead")); !os.IsNotExist(err) {
		t.Errorf("emptied version dir survived: %v", err)
	}
	// The untouched version is entirely intact.
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("unrelated version disturbed: %v", err)
	}
}

func TestCollectKeepsAVersionDirAnotherAccountStillOccupies(t *testing.T) {
	opt := t.TempDir()
	week := 7 * 24 * time.Hour
	mine := stage(t, opt, "bae", "v1", "blog", week)
	theirs := stage(t, opt, "bdk", "v1", "blog", week)

	if _, errs := Collect(opt, []Collectable{{Path: mine, Bytes: 1}}); len(errs) != 0 {
		t.Fatalf("Collect errors: %v", errs)
	}
	if _, err := os.Stat(theirs); err != nil {
		t.Fatalf("another account's binary in the same version dir was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(opt, "versions", "v1")); err != nil {
		t.Fatalf("shared version dir removed while still occupied: %v", err)
	}
}

func TestCollectIsIdempotent(t *testing.T) {
	opt := t.TempDir()
	dead := stage(t, opt, "bab", "vdead", "console", 7*24*time.Hour)
	cs := []Collectable{{Path: dead, Bytes: 5}}
	if _, errs := Collect(opt, cs); len(errs) != 0 {
		t.Fatalf("first Collect: %v", errs)
	}
	freed, errs := Collect(opt, cs)
	if len(errs) != 0 {
		t.Fatalf("re-running Collect errored: %v", errs)
	}
	if freed != 5 {
		t.Errorf("freed = %d on the idempotent re-run, want 5 (already-absent counts as removed)", freed)
	}
}

func TestHumanBytes(t *testing.T) {
	for _, tc := range []struct {
		in   int64
		want string
	}{{512, "512B"}, {2048, "2.0KB"}, {5 << 20, "5.0MB"}, {3 << 30, "3.0GB"}} {
		if got := HumanBytes(tc.in); got != tc.want {
			t.Errorf("HumanBytes(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

```bash
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off \
  go test ./internal/release/ -run 'TestCollect|TestHumanBytes' -count=1
```

Expected: FAIL — `undefined: Collect`, `undefined: HumanBytes`.

- [ ] **Step 3: Write the implementation**

Append to `internal/release/gc.go`:

```go
// Collect unlinks each Collectable and its staged manifest sibling, then
// removes any directory the removal left empty.
//
// Idempotent: an already-absent file counts as removed, so a re-run after a
// partial failure — or a race with another sweep — finishes the job instead
// of erroring. A per-file failure does NOT stop the sweep: one busy or
// permission-odd file is no reason to leave the other eight hundred in place,
// so the error is collected and the rest still runs.
//
// Directory pruning is os.Remove, NEVER os.RemoveAll. A version directory
// that still holds another account's binary must survive by construction
// rather than by a check that could be wrong — os.Remove simply fails on a
// non-empty directory, and that failure is the guard. It climbs from the
// deleted file's parent toward the version store root, stopping at the first
// directory that will not go, and never removes the root itself.
func Collect(optDir string, cs []Collectable) (int64, []error) {
	root := filepath.Clean(versionsDir(optDir))
	var freed int64
	var errs []error
	parents := map[string]bool{}
	for _, c := range cs {
		if err := removeIfPresent(c.Path); err != nil {
			errs = append(errs, err)
			continue
		}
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
	sort.Slice(ordered, func(i, j int) bool { return len(ordered[i]) > len(ordered[j]) })
	for _, d := range ordered {
		for d != root && strings.HasPrefix(d, root+string(os.PathSeparator)) {
			if err := os.Remove(d); err != nil {
				break // still occupied, or already gone: stop climbing
			}
			d = filepath.Dir(d)
		}
	}
	return freed, errs
}

func removeIfPresent(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("gc: remove %s: %w", path, err)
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
```

- [ ] **Step 4: Run the tests to verify they pass**

```bash
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off \
  go test ./internal/release/ -run 'TestCollect|TestHumanBytes|TestGC|TestDangling' -count=1
```

Expected: PASS (11 tests).

- [ ] **Step 5: Run the full gate**

```bash
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off \
  go build ./... && go vet ./... && go test ./... -count=1
gofmt -l internal/release/gc.go internal/release/gc_test.go
```

Expected: all pass; `gofmt -l` prints nothing.

- [ ] **Step 6: Commit**

```bash
git add internal/release/gc.go internal/release/gc_test.go
git commit -m "release GC: collect selected files and prune emptied dirs (#221)

os.Remove, never os.RemoveAll: a version dir another account still occupies
survives because the removal simply fails, not because a check said so.
Idempotent, and a per-file error never stops the sweep."
```

---

### Task 3: Run it in the adoption pass

**Files:**
- Create: `internal/host/gc.go`
- Create: `internal/host/gc_test.go`
- Modify: `internal/host/agent.go` (in `RunAdopt`, immediately before the
  `passOpts := []release.PassOption{...}` line)

**Interfaces:**
- Consumes: `release.GCEligible`, `release.Collect`, `release.DanglingLiveLinks`,
  `release.HumanBytes`, `release.DefaultGCGrace` (Tasks 1-2).
- Produces: `gcPass(reg *registry.Registry, optDir string, grace time.Duration)`.

- [ ] **Step 1: Write the failing test**

Create `internal/host/gc_test.go`:

```go
package host

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func TestGCPassCollectsUnreferencedAndSparesLive(t *testing.T) {
	opt := t.TempDir()
	week := 7 * 24 * time.Hour
	for _, v := range []string{"vlive", "vdead"} {
		if err := release.StageArtifact(opt, "bab", v, "console", []byte("bin")); err != nil {
			t.Fatalf("StageArtifact %s: %v", v, err)
		}
		p := release.VersionPath(opt, "bab", v, "console")
		old := time.Now().Add(-week)
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatalf("Chtimes: %v", err)
		}
	}
	if err := release.PointLive(opt, "console.example.com", "bab", "vlive", "console"); err != nil {
		t.Fatalf("PointLive: %v", err)
	}

	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("registry.Open: %v", err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := reg.Upsert(registry.Route{Host: "console.example.com", App: "console", Version: "vlive"}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	gcPass(reg, opt, release.DefaultGCGrace)

	if _, err := os.Stat(release.VersionPath(opt, "bab", "vlive", "console")); err != nil {
		t.Errorf("live version collected: %v", err)
	}
	if _, err := os.Stat(release.VersionPath(opt, "bab", "vdead", "console")); !os.IsNotExist(err) {
		t.Errorf("unreferenced version survived the pass: %v", err)
	}
}

func TestGCPassSurvivesAnUnusableStore(t *testing.T) {
	// A path that is a FILE, not a directory: walking it must be reported and
	// swallowed, never panic and never take the adoption pass down.
	opt := t.TempDir()
	if err := os.WriteFile(filepath.Join(opt, "versions"), []byte("not a dir"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("registry.Open: %v", err)
	}
	t.Cleanup(func() { reg.Close() })

	gcPass(reg, opt, release.DefaultGCGrace) // must simply return
}
```

- [ ] **Step 2: Run the test to verify it fails**

```bash
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off \
  go test ./internal/host/ -run TestGCPass -count=1
```

Expected: FAIL — `undefined: gcPass`.

- [ ] **Step 3: Write the implementation**

Create `internal/host/gc.go`:

```go
// The box-side release GC leg (issue #221, spec
// 2026-08-22-release-gc-design.md §5): collect the on-box version store of
// staged binaries nothing references.
//
// This runs in the ROOT carlos adopt pass, not in the agent, and the reason is
// permissions rather than taste: carlos-edge.service runs ProtectSystem=strict
// with ReadWritePaths=/data /run/carlos, so the agent process cannot unlink
// under /opt/carlos at all — the same constraint that makes release staging
// relay to carlos-stage.path. That is why this cannot sit beside
// retentionPass, its conceptual sibling, which sweeps the BUCKET from inside
// that sandbox.
//
// Never fatal, by design: a box that cannot collect must still converge.
package host

import (
	"log"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func gcPass(reg *registry.Registry, optDir string, grace time.Duration) {
	routes, err := reg.List()
	if err != nil {
		log.Printf("adopt: gc: list routes: %v", err)
		return
	}
	// Named, never silent: a live link with no binary behind it is a route
	// that cannot start, and this sweep is the one pass positioned to see it.
	if dangling, err := release.DanglingLiveLinks(optDir); err != nil {
		log.Printf("adopt: gc: %v", err)
	} else {
		for _, l := range dangling {
			log.Printf("adopt: gc: live link %s points at a binary that is gone", l)
		}
	}
	cs, err := release.GCEligible(optDir, routes, time.Now(), grace)
	if err != nil {
		log.Printf("adopt: gc: %v", err)
		return
	}
	if len(cs) == 0 {
		return
	}
	freed, errs := release.Collect(optDir, cs)
	for _, e := range errs {
		log.Printf("adopt: gc: %v", e)
	}
	log.Printf("adopt: gc: collected %d staged file(s), %s reclaimed", len(cs), release.HumanBytes(freed))
}
```

- [ ] **Step 4: Run the test to verify it passes**

```bash
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off \
  go test ./internal/host/ -run TestGCPass -count=1
```

Expected: PASS (2 tests).

- [ ] **Step 5: Wire it into RunAdopt**

In `internal/host/agent.go`, immediately **before** the line
`passOpts := []release.PassOption{release.WithCapabilities(caps.Ops{}), release.BakeDir(dataDir())}`,
insert:

```go
	// Release GC (issue #221, spec §5): collect the on-box version store —
	// BEFORE release.Pass, never after.
	//
	// The ordering is load-bearing. release.Pass is fatal on error, so a sweep
	// below it would be skipped on exactly the boxes this exists to rescue: a
	// full disk is itself a cause of staging failure, and the tito IE box that
	// motivated this wedged at 97% with 900 stale versions on it. restartPass
	// sits above that call for the same reason. Running first also means the
	// pass downloads into reclaimed space rather than competing with the
	// graveyard for it.
	//
	// Never fatal — a box that cannot collect must still converge.
	gcPass(reg, release.OptDir(), release.DefaultGCGrace)
```

- [ ] **Step 6: Run the full gate**

```bash
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off \
  go build ./... && go vet ./... && go test ./... -count=1
GOOS=darwin GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off go build ./...
gofmt -l internal/host/gc.go internal/host/gc_test.go internal/host/agent.go
```

Expected: all pass; `gofmt -l` prints nothing. The `GOOS=darwin` build is the
CI gate's cross-compile leg — `internal/host` links into the CLI people run on
Macs.

- [ ] **Step 7: Commit**

```bash
git add internal/host/gc.go internal/host/gc_test.go internal/host/agent.go
git commit -m "release GC: sweep the version store in the root adopt pass (#221)

Before release.Pass, not after: that call is fatal on error, so a sweep
below it would be skipped on exactly the boxes a full disk has already
broken. Root-side because the sandboxed agent cannot unlink under
/opt/carlos, which is why this cannot live beside retentionPass."
```

---

### Task 4: `carlos ops gc`

**Files:**
- Create: `internal/ops/gc.go`
- Create: `internal/ops/gc_test.go`
- Modify: `internal/ops/ops.go:29-51` (dispatch) and `:54-71` (usage)

**Interfaces:**
- Consumes: `release.GCEligible`, `release.Collect`, `release.HumanBytes`,
  `release.DefaultGCGrace`, `release.OptDir`, `dataDir` (existing in package).
- Produces: `runGC(args []string)`, and `gcReport(w io.Writer, optDir string,
  routes []registry.Route, now time.Time, grace time.Duration, dryRun bool) error`
  as the testable core.

- [ ] **Step 1: Write the failing test**

Create `internal/ops/gc_test.go`:

```go
package ops

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func stageOld(t *testing.T, opt, ver string) string {
	t.Helper()
	if err := release.StageArtifact(opt, "bab", ver, "console", []byte("binary")); err != nil {
		t.Fatalf("StageArtifact: %v", err)
	}
	p := release.VersionPath(opt, "bab", ver, "console")
	old := time.Now().Add(-7 * 24 * time.Hour)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	return p
}

func TestGCReportDryRunListsButDeletesNothing(t *testing.T) {
	opt := t.TempDir()
	dead := stageOld(t, opt, "vdead")

	var out bytes.Buffer
	if err := gcReport(&out, opt, nil, time.Now(), release.DefaultGCGrace, true); err != nil {
		t.Fatalf("gcReport: %v", err)
	}
	if !strings.Contains(out.String(), dead) {
		t.Errorf("dry-run did not name %s; got:\n%s", dead, out.String())
	}
	if !strings.Contains(out.String(), "would collect") {
		t.Errorf("dry-run output does not say it is a preview; got:\n%s", out.String())
	}
	if _, err := os.Stat(dead); err != nil {
		t.Errorf("dry-run DELETED %s: %v", dead, err)
	}
}

func TestGCReportCollectsWhenNotDryRun(t *testing.T) {
	opt := t.TempDir()
	dead := stageOld(t, opt, "vdead")

	var out bytes.Buffer
	if err := gcReport(&out, opt, nil, time.Now(), release.DefaultGCGrace, false); err != nil {
		t.Fatalf("gcReport: %v", err)
	}
	if _, err := os.Stat(dead); !os.IsNotExist(err) {
		t.Errorf("file survived a non-dry-run sweep: %v", err)
	}
	if !strings.Contains(out.String(), "collected") {
		t.Errorf("output does not report the collection; got:\n%s", out.String())
	}
}

func TestGCReportHonoursRoutePins(t *testing.T) {
	opt := t.TempDir()
	pinned := stageOld(t, opt, "vpinned")
	routes := []registry.Route{{Host: "console.example.com", App: "console", Version: "vpinned"}}

	var out bytes.Buffer
	if err := gcReport(&out, opt, routes, time.Now(), release.DefaultGCGrace, false); err != nil {
		t.Fatalf("gcReport: %v", err)
	}
	if _, err := os.Stat(pinned); err != nil {
		t.Errorf("pinned version collected: %v", err)
	}
	if !strings.Contains(out.String(), "nothing to collect") {
		t.Errorf("output should say there was nothing to do; got:\n%s", out.String())
	}
}
```

- [ ] **Step 2: Run the test to verify it fails**

```bash
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off \
  go test ./internal/ops/ -run TestGCReport -count=1
```

Expected: FAIL — `undefined: gcReport`.

- [ ] **Step 3: Write the implementation**

Create `internal/ops/gc.go`:

```go
// carlos ops gc — collect the on-box version store (issue #221, spec
// 2026-08-22-release-gc-design.md §6).
//
// The ambient sweep in the root adopt pass keeps a box flat on its own; this
// verb exists so an operator watching a filling box can SEE what would go
// before it goes (-dry-run), and force the sweep now rather than waiting for
// the hourly timer.
//
// Like `carlos adopt -restart-only`, it needs no release key, no store and no
// network: a box whose credentials have rotted must still be collectable, and
// a box that cannot reach S3 is a box especially likely to be full.
package ops

import (
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func runGC(args []string) {
	fs := flag.NewFlagSet("ops gc", flag.ExitOnError)
	dryRun := fs.Bool("dry-run", false, "list what would be collected and delete nothing")
	grace := fs.Duration("grace", release.DefaultGCGrace, "protect anything staged more recently than this")
	regPath := fs.String("registry", "", "registry database (default <data>/registry.db)")
	data := fs.String("data", "", "data directory holding registry.db (default $CARLOS_DATA_DIR or /data)")
	optDir := fs.String("opt", release.OptDir(), "on-box install root holding versions/ and live/")
	_ = fs.Parse(args)

	rp := *regPath
	if rp == "" {
		rp = dataDir(*data) + "/registry.db"
	}
	reg, err := registry.Open(rp)
	if err != nil {
		log.Fatalf("gc: open registry %s: %v", rp, err)
	}
	defer reg.Close()
	routes, err := reg.List()
	if err != nil {
		log.Fatalf("gc: list routes: %v", err)
	}
	if err := gcReport(os.Stdout, *optDir, routes, time.Now(), *grace, *dryRun); err != nil {
		log.Fatalf("gc: %v", err)
	}
}

// gcReport is the verb's testable core: select, print, and (unless dryRun)
// collect. Selection errors are fatal to the VERB — an operator who typed this
// wants to know it could not answer, which is the opposite of the ambient
// pass's posture, where a failure must never take the adoption pass down.
func gcReport(w io.Writer, optDir string, routes []registry.Route, now time.Time, grace time.Duration, dryRun bool) error {
	cs, err := release.GCEligible(optDir, routes, now, grace)
	if err != nil {
		return err
	}
	if len(cs) == 0 {
		fmt.Fprintf(w, "gc: nothing to collect under %s\n", optDir)
		return nil
	}
	var total int64
	for _, c := range cs {
		total += c.Bytes
		fmt.Fprintf(w, "  %s  %s\n", release.HumanBytes(c.Bytes), c.Path)
	}
	if dryRun {
		fmt.Fprintf(w, "gc: would collect %d file(s), %s — nothing deleted (-dry-run)\n",
			len(cs), release.HumanBytes(total))
		return nil
	}
	freed, errs := release.Collect(optDir, cs)
	for _, e := range errs {
		fmt.Fprintf(w, "gc: %v\n", e)
	}
	fmt.Fprintf(w, "gc: collected %d file(s), %s reclaimed\n", len(cs), release.HumanBytes(freed))
	return nil
}
```

- [ ] **Step 4: Add the dispatch and usage entry**

In `internal/ops/ops.go`, add to the `switch verb` in `Run`, after the
`"hibernate-verify"` case:

```go
	case "gc":
		runGC(args)
```

And in `usage()`, after the `hibernate-verify` paragraph and before the
closing "No verb for your task?" line:

```
  carlos ops gc              collect staged binaries under <opt>/versions that
                             no live symlink, route pin or grace window
                             protects; -dry-run lists them and deletes nothing
```

- [ ] **Step 5: Run the tests to verify they pass**

```bash
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off \
  go test ./internal/ops/ -run TestGCReport -count=1
```

Expected: PASS (3 tests).

- [ ] **Step 6: Run the full gate**

```bash
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off \
  go build ./... && go vet ./... && go test ./... -count=1
GOOS=darwin GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off go build ./...
gofmt -l internal/ops/gc.go internal/ops/gc_test.go internal/ops/ops.go
```

Expected: all pass; `gofmt -l` prints nothing.

- [ ] **Step 7: Verify the verb by hand against a fake opt dir**

```bash
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off go build -o /tmp/carlos-gc .
mkdir -p /tmp/gcbox/versions/vold /tmp/gcbox/live
echo binary > /tmp/gcbox/versions/vold/console
touch -d '10 days ago' /tmp/gcbox/versions/vold/console
/tmp/carlos-gc ops gc -opt /tmp/gcbox -registry /tmp/gcbox/registry.db -dry-run
```

Expected: lists `/tmp/gcbox/versions/vold/console` and says "would collect 1
file(s)"; the file still exists afterward.

- [ ] **Step 8: Commit**

```bash
git add internal/ops/gc.go internal/ops/gc_test.go internal/ops/ops.go
git commit -m "carlos ops gc: preview or force a version-store sweep (#221)

Needs no release key, store or network — a box whose credentials have
rotted must still be collectable, and a box that cannot reach S3 is a box
especially likely to be full."
```

---

## Self-Review

**Spec coverage:**

| Spec section | Task |
|---|---|
| §3 cache ruling (referenced-or-recent, not keep-N) | 1 (`GCEligible` doc + grace) |
| §4 live/ protection, readlink not EvalSymlinks | 1 (`liveTargets`) |
| §4 registry Version/PrevVersion pins | 1 |
| §4 grace window as the `ensureStaged` race guard | 1 |
| §4 leaf-scoped deletion, manifest sibling travels with binary | 1 (skip) + 2 (removal) |
| §4 `os.Remove` never `RemoveAll`, empty-parent pruning | 2 |
| §4 fail-closed selection | 1 |
| §4 dangling live link logged, protects nothing | 1 (`DanglingLiveLinks`) + 3 (log) |
| §5 root adopt full pass, before `release.Pass` | 3 |
| §5 not on `-config-only`/`-stage-only`/`-restart-only` | 3 (insertion point is below every early `return`) |
| §5 never fatal, per-error isolation | 2 (`errs`) + 3 (`log.Printf`) |
| §6 `carlos ops gc [-dry-run] [-grace] [-registry]` | 4 |
| §6 no key, no store, no network | 4 |
| §9 every listed test case | 1, 2, 3, 4 |
| §10 rollout | below |

Two spec items are deliberately **not** tasks: §10's rollout is operator
work after the PR, and §11's non-goals are non-goals.

**Placeholder scan:** none — every step carries the code it needs.

**Type consistency:** `Collectable{Path, Bytes}` is defined in Task 1 and used
unchanged in Tasks 2-4. `GCEligible(optDir, routes, now, grace)` keeps that
signature at all four call sites. `Collect(optDir, cs) (int64, []error)` is
consistent in Tasks 2, 3, 4. `release.HumanBytes(int64) string` (Task 2) is
what Tasks 3 and 4 call — distinct from `cli.go:humanBytes(*int64)`, which is
untouched.

---

## Rollout (after the PR merges)

1. Deploy the platform binary to both boxes.
2. `carlos ops gc -dry-run` on tito **and** flagship. Read both lists before
   anything is deleted. Tito's is the empirical check on §4's assumption: its
   graveyard is already hand-swept, so the remainder should be almost entirely
   pinned, and a long list there means a protection rule is wrong.
3. Let the hourly timer take over; re-read `disk_free_bytes` in each box's
   status snapshot the next day.

Expected: flagship reclaims a share of the ~6.4 GB currently outside `/data`;
tito holds near 30 GB free instead of climbing back toward 97%.
