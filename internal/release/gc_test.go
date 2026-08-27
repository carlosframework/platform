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

func TestGCEligibleProtectsAccountScopedPins(t *testing.T) {
	opt := t.TempDir()
	week := 7 * 24 * time.Hour

	v9 := stage(t, opt, "bae", "v9", "blog", week)
	v8 := stage(t, opt, "bae", "v8", "blog", week)
	unreferenced := stage(t, opt, "bae", "vold", "blog", week)

	routes := []registry.Route{{
		Host: "b.example.com", App: "blog", Account: "bae",
		Version: "v9", PrevVersion: "v8",
	}}

	got, err := GCEligible(opt, routes, time.Now(), DefaultGCGrace)
	if err != nil {
		t.Fatalf("GCEligible: %v", err)
	}
	have := paths(got)
	for name, p := range map[string]string{"v9": v9, "v8": v8} {
		if have[p] {
			t.Errorf("pinned %s version was selected for collection", name)
		}
	}
	if !have[unreferenced] {
		t.Errorf("unreferenced version %s was NOT selected; got %v", unreferenced, got)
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

func TestCollectDoesNotRemoveVersionStoreRoot(t *testing.T) {
	opt := t.TempDir()
	week := 7 * 24 * time.Hour
	// Stage the ONLY version in the store (with the OpsAccount).
	dead := stage(t, opt, "bab", "vonly", "console", week)

	// Collect the only staged version.
	freed, errs := Collect(opt, []Collectable{{Path: dead, Bytes: 100}})
	if len(errs) != 0 {
		t.Fatalf("Collect errors: %v", errs)
	}
	if freed != 100 {
		t.Errorf("freed = %d, want 100", freed)
	}

	// The versions root itself must survive, even though all its contents are gone.
	versionRoot := filepath.Join(opt, "versions")
	if _, err := os.Stat(versionRoot); err != nil {
		t.Errorf("version store root was removed: %v", err)
	}

	// Verify the versions root is actually empty (proving all contents were pruned).
	ents, err := os.ReadDir(versionRoot)
	if err != nil {
		t.Errorf("ReadDir versions root: %v", err)
	}
	if len(ents) != 0 {
		t.Errorf("versions root not empty after collection: %v", ents)
	}

	// Nothing above opt itself should be touched (opt dir still exists).
	if _, err := os.Stat(opt); err != nil {
		t.Errorf("temp dir above version store was removed: %v", err)
	}
}

func TestCollectRefusesPathsOutsideVersionStore(t *testing.T) {
	opt := t.TempDir()
	week := 7 * 24 * time.Hour
	stage(t, opt, "bab", "vgood", "console", week)

	// Try to collect a path outside the version store.
	outsidePath := filepath.Join(opt, "live", "somewhere")
	freed, errs := Collect(opt, []Collectable{{Path: outsidePath, Bytes: 50}})

	// Should error and collect nothing.
	if freed != 0 {
		t.Errorf("freed = %d for out-of-store path, want 0", freed)
	}
	if len(errs) == 0 {
		t.Fatalf("Collect accepted out-of-store path, expected error")
	}

	// The in-store version should be untouched.
	goodPath := filepath.Join(opt, "versions", "vgood", "console")
	if _, err := os.Stat(goodPath); err != nil {
		t.Errorf("unrelated in-store version was disturbed: %v", err)
	}
}

func TestCollectSkipsNowLiveTargets(t *testing.T) {
	opt := t.TempDir()
	week := 7 * 24 * time.Hour
	old := stage(t, opt, "bab", "vold", "console", week)
	live := stage(t, opt, "bab", "vlive", "console", week)

	// Point a live symlink at the version we're about to try to collect.
	if err := PointLive(opt, "h.example.com", "bab", "vlive", "console"); err != nil {
		t.Fatalf("PointLive: %v", err)
	}

	// Try to collect both old (unreferenced) and live (now pointed at).
	freed, errs := Collect(opt, []Collectable{
		{Path: old, Bytes: 60},
		{Path: live, Bytes: 80},
	})

	if freed != 60 {
		t.Errorf("freed = %d, want 60 (only old, not live)", freed)
	}

	// Should have an error about the live path.
	if len(errs) != 1 {
		t.Errorf("got %d errors, want 1 (the live path)", len(errs))
	}

	// Old version should be gone.
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("old unreferenced version survived: %v", err)
	}

	// Live version must still exist.
	if _, err := os.Stat(live); err != nil {
		t.Errorf("live version was deleted: %v", err)
	}
}

func TestCollectRefusesTheVersionStoreRootItself(t *testing.T) {
	opt := t.TempDir()
	week := 7 * 24 * time.Hour
	// Stage a version so the store is not empty.
	stage(t, opt, "bab", "v1", "console", week)

	// Get the full path to the version store root.
	root := filepath.Join(opt, "versions")

	// First sweep empties it out.
	candidates, err := GCEligible(opt, nil, time.Now(), DefaultGCGrace)
	if err != nil {
		t.Fatalf("GCEligible: %v", err)
	}
	if len(candidates) == 0 {
		t.Fatalf("no candidates to collect, cannot empty the store")
	}
	_, _ = Collect(opt, candidates)

	// Verify the store is now empty.
	ents, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("ReadDir root: %v", err)
	}
	if len(ents) != 0 {
		t.Fatalf("store not empty after collection: %v", ents)
	}

	// Now try to collect the root itself. This must be refused.
	freed, errs := Collect(opt, []Collectable{{Path: root, Bytes: 999}})

	// Should refuse it and report an error.
	if freed != 0 {
		t.Errorf("freed = %d for store root, want 0", freed)
	}
	if len(errs) == 0 {
		t.Fatalf("Collect accepted the version store root itself, expected error")
	}

	// Root must still exist (not removed).
	if _, err := os.Stat(root); err != nil {
		t.Errorf("version store root was removed: %v", err)
	}
}

// TestCollectRechecksLivenessBeforeEachUnlink pins the per-unlink re-read of
// live/ (issue #221 final review, item 1a). The real race is cross-process —
// the agent's fast-converge loop repoints live/<host> on a 2s poll while the
// root sweep unlinks — so it cannot be staged deterministically here; the
// readLiveTargets seam stands in for the other process by repointing between
// the first and second unlink.
func TestCollectRechecksLivenessBeforeEachUnlink(t *testing.T) {
	opt := t.TempDir()
	week := 7 * 24 * time.Hour
	first := stage(t, opt, "bab", "v1", "console", week)
	second := stage(t, opt, "bab", "v2", "console", week)

	calls := 0
	orig := readLiveTargets
	defer func() { readLiveTargets = orig }()
	readLiveTargets = func(optDir string) (map[string]bool, error) {
		calls++
		if calls == 2 {
			// "The fast loop just rolled the route back onto v2."
			if err := PointLive(opt, "h.example.com", "bab", "v2", "console"); err != nil {
				t.Fatalf("PointLive: %v", err)
			}
		}
		return liveTargets(optDir)
	}

	freed, errs := Collect(opt, []Collectable{
		{Path: first, Bytes: 10},
		{Path: second, Bytes: 20},
	})

	if calls != 2 {
		t.Fatalf("live/ read %d time(s), want once per unlink (2)", calls)
	}
	if _, err := os.Stat(first); !os.IsNotExist(err) {
		t.Errorf("first (never live) survived: %v", err)
	}
	if _, err := os.Stat(second); err != nil {
		t.Errorf("second was unlinked AFTER live/ started naming it: %v", err)
	}
	if freed != 10 {
		t.Errorf("freed = %d, want 10 (the never-live file alone)", freed)
	}
	if len(errs) != 1 {
		t.Errorf("got %d error(s), want 1 (the now-live refusal): %v", len(errs), errs)
	}
}

// TestCollectFailsClosedWhenLivenessReadBreaksMidSweep: if live/ stops
// answering between two unlinks, everything not yet unlinked stays — no
// answer from live/ means nothing more is provably unreferenced.
func TestCollectFailsClosedWhenLivenessReadBreaksMidSweep(t *testing.T) {
	opt := t.TempDir()
	week := 7 * 24 * time.Hour
	first := stage(t, opt, "bab", "v1", "console", week)
	second := stage(t, opt, "bab", "v2", "console", week)

	calls := 0
	orig := readLiveTargets
	defer func() { readLiveTargets = orig }()
	readLiveTargets = func(optDir string) (map[string]bool, error) {
		calls++
		if calls == 2 {
			return nil, os.ErrPermission
		}
		return liveTargets(optDir)
	}

	freed, errs := Collect(opt, []Collectable{
		{Path: first, Bytes: 10},
		{Path: second, Bytes: 20},
	})

	if _, err := os.Stat(first); !os.IsNotExist(err) {
		t.Errorf("first (unlinked before the failure) survived: %v", err)
	}
	if _, err := os.Stat(second); err != nil {
		t.Errorf("second was unlinked with no liveness answer: %v", err)
	}
	if freed != 10 {
		t.Errorf("freed = %d, want 10", freed)
	}
	if len(errs) != 1 {
		t.Errorf("got %d error(s), want 1: %v", len(errs), errs)
	}
}

// TestGCEligibleLeavesOffDepthStraysAlone: the store writes exactly
// <ver>/<app> (2 segments under versions/) or <ver>/<acct>/<app> (3). A
// stray at any other depth is not a shape this store writes, so it is not
// ours to delete — the filter's failure direction WIDENS a destructive
// sweep, which is why each side of the boundary gets a row here.
func TestGCEligibleLeavesOffDepthStraysAlone(t *testing.T) {
	opt := t.TempDir()
	week := 7 * 24 * time.Hour
	inRange := stage(t, opt, "bab", "vdead", "console", week)

	root := filepath.Join(opt, "versions")
	old := time.Now().Add(-week)
	strays := []string{
		filepath.Join(root, "junk"),             // 1 segment
		filepath.Join(root, "v", "a", "b", "c"), // 4 segments
	}
	for _, p := range strays {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(p, []byte("stray"), 0o644); err != nil {
			t.Fatalf("WriteFile %s: %v", p, err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatalf("Chtimes %s: %v", p, err)
		}
	}

	got, err := GCEligible(opt, nil, time.Now(), DefaultGCGrace)
	if err != nil {
		t.Fatalf("GCEligible: %v", err)
	}
	have := paths(got)
	for _, p := range strays {
		if have[p] {
			t.Errorf("off-depth stray selected for collection: %s", p)
		}
	}
	if !have[inRange] {
		t.Errorf("in-shape old binary %s was NOT selected; got %v", inRange, got)
	}
}

// TestGCEligibleSelectsOrphanedManifestSiblings (issue #221 final review,
// item 6): a manifest is normally collected only as the sibling of a
// selected binary, so one whose binary is already gone — a past partial
// sweep, tito's hand sweep — was selected by nothing, ever, and kept its
// <ver>/<acct> directories unprunable forever. An orphan older than grace
// is now selected like a binary; one whose binary is present still never
// travels alone; and an orphan of a still-pinned version stays, because the
// dangling-link repair may be about to re-stage right next to it.
func TestGCEligibleSelectsOrphanedManifestSiblings(t *testing.T) {
	opt := t.TempDir()
	week := 7 * 24 * time.Hour

	paired := stage(t, opt, "bab", "vpaired", "console", week)
	orphan := stage(t, opt, "bab", "vgone", "console", week)
	pinnedOrphan := stage(t, opt, "bab", "vpinned", "console", week)
	for _, bin := range []string{orphan, pinnedOrphan} {
		if err := os.Remove(bin); err != nil {
			t.Fatalf("remove binary: %v", err)
		}
	}

	routes := []registry.Route{{Host: "c.example.com", App: "console", Account: "bab", Version: "vpinned"}}
	got, err := GCEligible(opt, routes, time.Now(), DefaultGCGrace)
	if err != nil {
		t.Fatalf("GCEligible: %v", err)
	}
	have := paths(got)
	if !have[orphan+stagedManifestSuffix] {
		t.Errorf("orphaned manifest %s was NOT selected; got %v", orphan+stagedManifestSuffix, got)
	}
	if have[paired+stagedManifestSuffix] {
		t.Errorf("manifest with a living binary was selected alone: %v", got)
	}
	if have[pinnedOrphan+stagedManifestSuffix] {
		t.Errorf("orphaned manifest of a PINNED version was selected: %v", got)
	}

	// And collecting it prunes the directories it was holding hostage.
	freed, errs := Collect(opt, got)
	if len(errs) != 0 {
		t.Fatalf("Collect: %v", errs)
	}
	if freed <= 0 {
		t.Errorf("freed = %d, want the manifest's bytes counted", freed)
	}
	if _, err := os.Stat(filepath.Join(opt, "versions", "vgone")); !os.IsNotExist(err) {
		t.Errorf("vgone's directory survived its orphan manifest: %v", err)
	}
}
