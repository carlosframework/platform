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
