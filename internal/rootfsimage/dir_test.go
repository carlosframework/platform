//go:build unix

package rootfsimage

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func writeSrc(t *testing.T, p, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

func TestOpenDirOwnsEverythingByRoot(t *testing.T) {
	dir := t.TempDir()
	writeSrc(t, filepath.Join(dir, "bin", "run"), "#!/bin/sh\n", 0o755)
	writeSrc(t, filepath.Join(dir, "bin", "su"), "x", 0o755|os.ModeSetuid)
	writeSrc(t, filepath.Join(dir, "app", "config.ru"), "run App", 0o640)
	if err := os.Chmod(filepath.Join(dir, "app"), 0o750); err != nil {
		t.Fatal(err)
	}
	when := time.Unix(1_650_000_123, 987_654_321)
	if err := os.Chtimes(filepath.Join(dir, "app", "config.ru"), when, when); err != nil {
		t.Fatal(err)
	}

	tr, err := OpenDir(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path string
		mode os.FileMode
	}{
		{"bin", 0o755}, {"bin/run", 0o755}, {"bin/su", 0o755 | os.ModeSetuid}, {"app", 0o750}, {"app/config.ru", 0o640},
	} {
		e := mustLookup(t, tr, c.path)
		if e.UID != 0 || e.GID != 0 {
			t.Errorf("%s owner = %d:%d, want 0:0", c.path, e.UID, e.GID)
		}
		if e.Mode != c.mode {
			t.Errorf("%s mode = %v, want %v", c.path, e.Mode, c.mode)
		}
	}
	e := mustLookup(t, tr, "app/config.ru")
	if want := time.Unix(1_650_000_123, 0).UTC(); !e.ModTime.Equal(want) {
		t.Errorf("app/config.ru mtime = %v, want %v", e.ModTime, want)
	}
	if e.Type != TypeFile || e.Size != int64(len("run App")) {
		t.Errorf("app/config.ru = type %d size %d", e.Type, e.Size)
	}
	if got := readAll(t, tr, e); got != "run App" {
		t.Errorf("bytes = %q", got)
	}
	if tr.Root.UID != 0 || tr.Root.GID != 0 {
		t.Errorf("root owner = %d:%d, want 0:0", tr.Root.UID, tr.Root.GID)
	}
	for _, e := range tr.Entries() {
		if e.UID != 0 || e.GID != 0 {
			t.Errorf("%s owner = %d:%d, want 0:0", e.Path, e.UID, e.GID)
		}
	}
	if tr.Files() != 3 {
		t.Errorf("Files = %d, want 3", tr.Files())
	}
}

func TestOpenDirRootIs0755RootWhateverTheSource(t *testing.T) {
	dir := t.TempDir()
	writeSrc(t, filepath.Join(dir, "f"), "x", 0o644)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	tr, err := OpenDir(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if tr.Root.Mode != 0o755 || tr.Root.UID != 0 || tr.Root.GID != 0 {
		t.Errorf("root = mode %v owner %d:%d, want 0755 0:0", tr.Root.Mode, tr.Root.UID, tr.Root.GID)
	}
}

func TestOpenDirReadsInPlaceAndKeepsHardlinks(t *testing.T) {
	dir := t.TempDir()
	writeSrc(t, filepath.Join(dir, "a"), "same", 0o644)
	if err := os.Link(filepath.Join(dir, "a"), filepath.Join(dir, "b")); err != nil {
		t.Fatal(err)
	}
	writeSrc(t, filepath.Join(dir, "c"), "same", 0o644)
	spool := t.TempDir()

	tr, err := OpenDir(dir, spool)
	if err != nil {
		t.Fatal(err)
	}
	a, b, c := mustLookup(t, tr, "a"), mustLookup(t, tr, "b"), mustLookup(t, tr, "c")
	if a.src != b.src {
		t.Errorf("hardlinks do not share src: %q, %q", a.src, b.src)
	}
	// OpenDir reads from the resolved source, so the expected path is the
	// resolved directory (on macOS a TempDir under /var is /private/var).
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if a.src != filepath.Join(real, "a") {
		t.Errorf("src = %q, want the source path %q", a.src, filepath.Join(real, "a"))
	}
	if c.src != filepath.Join(real, "c") {
		t.Errorf("a separate file's src = %q", c.src)
	}
	if left, _ := os.ReadDir(spool); len(left) != 0 {
		t.Errorf("the spool holds %d files, want none", len(left))
	}
}

func TestOpenDirSkipsSocketsAndPipes(t *testing.T) {
	// A unix socket path is limited to about 100 bytes, which a test's
	// TempDir can pass, so the socket is made by a relative name.
	dir := t.TempDir()
	t.Chdir(dir)
	writeSrc(t, filepath.Join(dir, "keep"), "k", 0o644)
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", "sock")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	tr, err := OpenDir(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if tr.Skipped != 2 {
		t.Errorf("Skipped = %d, want 2", tr.Skipped)
	}
	mustLookup(t, tr, "keep")
	for _, gone := range []string{"pipe", "sock"} {
		if _, ok := tr.Lookup(gone); ok {
			t.Errorf("%s is in the tree", gone)
		}
	}
}

func TestOpenDirKeepsSymlinksAsLinks(t *testing.T) {
	outside := t.TempDir()
	writeSrc(t, filepath.Join(outside, "secret"), "s", 0o644)
	dir := t.TempDir()
	writeSrc(t, filepath.Join(dir, "lib", "real.so"), "so", 0o644)
	if err := os.Symlink("real.so", filepath.Join(dir, "lib", "rel.so")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "abs")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../nowhere", filepath.Join(dir, "dangling")); err != nil {
		t.Fatal(err)
	}

	tr, err := OpenDir(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for p, target := range map[string]string{"lib/rel.so": "real.so", "abs": outside, "dangling": "../../nowhere"} {
		e := mustLookup(t, tr, p)
		if e.Type != TypeSymlink || e.LinkTarget != target {
			t.Errorf("%s = type %d -> %q, want a symlink to %q", p, e.Type, e.LinkTarget, target)
		}
		if e.UID != 0 || e.GID != 0 {
			t.Errorf("%s owner = %d:%d", p, e.UID, e.GID)
		}
	}
	// The walk did not go through the link to the directory outside.
	if _, ok := tr.Lookup("abs/secret"); ok {
		t.Error("the walk followed a symlink out of the source")
	}
	if n := len(tr.Entries()); n != 5 {
		t.Errorf("%d entries, want 5 (lib, lib/real.so, lib/rel.so, abs, dangling)", n)
	}
}

func TestOpenDirFollowsASymlinkedSourceDirectory(t *testing.T) {
	dir := t.TempDir()
	writeSrc(t, filepath.Join(dir, "real", "f"), "f", 0o644)
	link := filepath.Join(dir, "link")
	if err := os.Symlink("real", link); err != nil {
		t.Fatal(err)
	}
	tr, err := OpenDir(link, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mustLookup(t, tr, "f")
}

func TestOpenDirRefusesWhatIsNotADirectory(t *testing.T) {
	f := filepath.Join(t.TempDir(), "file")
	writeSrc(t, f, "x", 0o644)
	if _, err := OpenDir(f, t.TempDir()); err == nil {
		t.Error("a regular file opened as a directory")
	}
	if _, err := OpenDir(filepath.Join(t.TempDir(), "missing"), t.TempDir()); err == nil {
		t.Error("a missing directory opened")
	}
}

func TestOpenDirBoundsTheEntries(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a", "b", "c"} {
		writeSrc(t, filepath.Join(dir, n), n, 0o644)
	}
	tr := NewTree(t.TempDir())
	tr.maxHeaders = 2
	if err := readDir(tr, dir); !errors.Is(err, errTooLarge) {
		t.Errorf("err = %v, want errTooLarge", err)
	}
}

func TestOpenSendsALayoutDirToOpenLayout(t *testing.T) {
	dir := t.TempDir()
	writeLayout(t, dir, false, tImage{platform: "linux/arm64", layers: [][]byte{shopLayer(t, "arm64")}})
	tr, err := Open(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if tr.Config.Architecture != "arm64" {
		t.Errorf("Config.Architecture = %q, want arm64", tr.Config.Architecture)
	}
	mustLookup(t, tr, "app/which")
}

func TestOpenSendsAPlainDirToOpenDir(t *testing.T) {
	dir := t.TempDir()
	writeSrc(t, filepath.Join(dir, "app", "run"), "x", 0o755)
	tr, err := Open(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if tr.Config.Architecture != "" {
		t.Errorf("Config.Architecture = %q, want none for a directory", tr.Config.Architecture)
	}
	mustLookup(t, tr, "app/run")
}
