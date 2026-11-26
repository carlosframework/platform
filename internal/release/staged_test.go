package release

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestResolveLiveReadsTheLinkOnce(t *testing.T) {
	opt := t.TempDir()
	if err := StageArtifact(opt, "bab", "v1", "km", []byte("build one")); err != nil {
		t.Fatal(err)
	}
	if err := pointLive(opt, "h.example.com", "bab", "v1", "km"); err != nil {
		t.Fatal(err)
	}
	id, err := ResolveLive(opt, "h.example.com")
	if err != nil {
		t.Fatalf("ResolveLive: %v", err)
	}
	want := StagedIdentity{Version: "v1", StagedPath: VersionPath(opt, "bab", "v1", "km"), Digest: etagOf([]byte("build one"))}
	if id != want {
		t.Fatalf("ResolveLive = %+v, want %+v", id, want)
	}
	if id.StagedPath == LiveLink(opt, "h.example.com") {
		t.Fatal("the identity names the live link, which moves; it must name the staged file")
	}
}

// Review Focus 1: a link an operator made by hand, outside the version store.
func TestResolveLiveOutsideTheStoreStillIdentifiesTheBytes(t *testing.T) {
	opt := t.TempDir()
	elsewhere := filepath.Join(t.TempDir(), "hand-built")
	if err := os.WriteFile(elsewhere, []byte("operator's build"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(opt, "live"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, LiveLink(opt, "h.example.com")); err != nil {
		t.Fatal(err)
	}
	id, err := ResolveLive(opt, "h.example.com")
	if err != nil {
		t.Fatalf("ResolveLive: %v", err)
	}
	want := StagedIdentity{Version: "", StagedPath: elsewhere, Digest: etagOf([]byte("operator's build"))}
	if id != want {
		t.Fatalf("ResolveLive = %+v, want %+v (no version, but the bytes still identified)", id, want)
	}
}

// Review Focus 1: a relative link resolves against live/, and its version
// reads exactly as LiveVersion reads it.
func TestResolveLiveFollowsARelativeLink(t *testing.T) {
	opt := t.TempDir()
	if err := StageArtifact(opt, "bab", "v1", "km", []byte("b")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(opt, "live"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "versions", "v1", "km"), LiveLink(opt, "h.example.com")); err != nil {
		t.Fatal(err)
	}
	id, err := ResolveLive(opt, "h.example.com")
	if err != nil {
		t.Fatalf("ResolveLive: %v", err)
	}
	lv, _ := LiveVersion(opt, "h.example.com")
	if id.StagedPath != VersionPath(opt, "bab", "v1", "km") || id.Digest != etagOf([]byte("b")) || id.Version != lv {
		t.Fatalf("ResolveLive = %+v; want path %s, the file's digest, and version %q", id, VersionPath(opt, "bab", "v1", "km"), lv)
	}
}

// Task 9 fix round 1: the path-only resolution names the same file and
// version as ResolveLive, and hashes nothing.
func TestResolveLivePathIsResolveLiveWithoutTheDigest(t *testing.T) {
	opt := t.TempDir()
	if err := StageArtifact(opt, "bab", "v1", "km", []byte("b")); err != nil {
		t.Fatal(err)
	}
	if err := pointLive(opt, "h.example.com", "bab", "v1", "km"); err != nil {
		t.Fatal(err)
	}
	full, err := ResolveLive(opt, "h.example.com")
	if err != nil {
		t.Fatal(err)
	}
	got, err := ResolveLivePath(opt, "h.example.com")
	if err != nil {
		t.Fatalf("ResolveLivePath: %v", err)
	}
	if want := (StagedIdentity{Version: full.Version, StagedPath: full.StagedPath}); got != want || got.Version != "v1" {
		t.Fatalf("ResolveLivePath = %+v, want %+v", got, want)
	}
	if _, err := ResolveLivePath(t.TempDir(), "h.example.com"); err == nil {
		t.Fatal("ResolveLivePath with no live link returned no error")
	}
}

func TestResolveLiveWithNoLinkIsAnError(t *testing.T) {
	if _, err := ResolveLive(t.TempDir(), "h.example.com"); err == nil {
		t.Fatal("ResolveLive with no live link returned no error")
	}
}

func TestVerifyStaged(t *testing.T) {
	opt := t.TempDir()
	if err := StageArtifact(opt, "bab", "v1", "km", []byte("build one")); err != nil {
		t.Fatal(err)
	}
	if err := pointLive(opt, "h.example.com", "bab", "v1", "km"); err != nil {
		t.Fatal(err)
	}
	id, err := ResolveLive(opt, "h.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyStaged(id); err != nil {
		t.Fatalf("VerifyStaged on untouched bytes: %v", err)
	}
	// Damaged in place, to a different length.
	if err := os.WriteFile(id.StagedPath, []byte("build one, damaged"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := VerifyStaged(id); !errors.Is(err, ErrStagedCopyChanged) {
		t.Fatalf("VerifyStaged on changed bytes = %v, want ErrStagedCopyChanged", err)
	}
	if err := os.Remove(id.StagedPath); err != nil {
		t.Fatal(err)
	}
	if err := VerifyStaged(id); !errors.Is(err, ErrStagedCopyChanged) {
		t.Fatalf("VerifyStaged on a missing file = %v, want ErrStagedCopyChanged", err)
	}
	if err := VerifyStaged(StagedIdentity{Version: "v1"}); !errors.Is(err, ErrStagedCopyChanged) {
		t.Fatalf("VerifyStaged with no retained path or digest = %v, want ErrStagedCopyChanged", err)
	}
}

// aliasedChain builds Astra's r2 N3 layout: live/h -> <tmp>/alias/current,
// where <tmp>/alias is a symlink to the staged version's "links" directory
// and current -> ../km. The OS resolves current's relative target against
// its REAL parent, the links directory, so the chain ends at the staged
// file. A lexical join would end at <tmp>/km instead. It returns the staged
// file's path and the intermediate link as written.
func aliasedChain(t *testing.T, opt string) (staged, current string) {
	t.Helper()
	if err := StageArtifact(opt, "bab", "v1", "km", []byte("build one")); err != nil {
		t.Fatal(err)
	}
	staged = VersionPath(opt, "bab", "v1", "km")
	links := filepath.Join(filepath.Dir(staged), "links")
	if err := os.MkdirAll(links, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "km"), filepath.Join(links, "current")); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(links, alias); err != nil {
		t.Fatal(err)
	}
	current = filepath.Join(alias, "current")
	if err := os.MkdirAll(filepath.Join(opt, "live"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(current, LiveLink(opt, "h.example.com")); err != nil {
		t.Fatal(err)
	}
	return staged, current
}

// A relative hop resolves against the real directory of the link that holds
// it, as the OS resolves it (Astra r2 N3, ruling R17).
func TestResolveLiveResolvesARelativeHopAgainstItsRealParent(t *testing.T) {
	opt := t.TempDir()
	staged, _ := aliasedChain(t, opt)
	osAnswer, err := filepath.EvalSymlinks(LiveLink(opt, "h.example.com"))
	if err != nil {
		t.Fatalf("the OS cannot resolve the chain: %v", err)
	}
	if osAnswer != staged {
		t.Fatalf("setup: the OS resolves the chain to %s, want %s", osAnswer, staged)
	}
	id, err := ResolveLive(opt, "h.example.com")
	if err != nil {
		t.Fatalf("ResolveLive: %v", err)
	}
	if id.StagedPath != osAnswer || id.Digest != etagOf([]byte("build one")) {
		t.Fatalf("ResolveLive = %+v; want the OS's answer %s and the file's digest", id, osAnswer)
	}
}

// A live link that names another link: the identity is the file at the end
// of the chain, not the intermediate link, which can move.
func TestResolveLiveFollowsAChainedLinkToTheFile(t *testing.T) {
	opt := t.TempDir()
	if err := StageArtifact(opt, "bab", "v1", "km", []byte("build one")); err != nil {
		t.Fatal(err)
	}
	current := filepath.Join(t.TempDir(), "operator-current")
	if err := os.Symlink(VersionPath(opt, "bab", "v1", "km"), current); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(opt, "live"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(current, LiveLink(opt, "h.example.com")); err != nil {
		t.Fatal(err)
	}
	id, err := ResolveLive(opt, "h.example.com")
	if err != nil {
		t.Fatalf("ResolveLive: %v", err)
	}
	if id.StagedPath != VersionPath(opt, "bab", "v1", "km") || id.Digest != etagOf([]byte("build one")) {
		t.Fatalf("ResolveLive = %+v; want path %s and the file's digest", id, VersionPath(opt, "bab", "v1", "km"))
	}
}
