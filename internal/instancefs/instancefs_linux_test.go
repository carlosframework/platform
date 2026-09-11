//go:build linux

package instancefs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenBeneathReadsAPlainFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "h.env"), []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadBeneath(dir, "h.env")
	if err != nil {
		t.Fatalf("ReadBeneath: %v", err)
	}
	if string(got) != "A=1\n" {
		t.Errorf("got %q", got)
	}
}

func TestOpenBeneathRefusesASymlinkAtTheLeaf(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("token"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, "h.env")); err != nil {
		t.Fatal(err)
	}
	_, err := ReadBeneath(dir, "h.env")
	if !errors.Is(err, ErrSymlink) {
		t.Fatalf("ReadBeneath through a symlink: err = %v, want ErrSymlink", err)
	}
}

func TestOpenBeneathRefusesASymlinkedDirectory(t *testing.T) {
	dir := t.TempDir()
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "x"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(dir, "sub")); err != nil {
		t.Fatal(err)
	}
	_, err := ReadBeneath(dir, "sub/x")
	if !errors.Is(err, ErrSymlink) {
		t.Fatalf("err = %v, want ErrSymlink", err)
	}
}

func TestOpenBeneathRefusesDotDotAndAbsolute(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"../x", "a/../../x", "/etc/passwd"} {
		_, err := ReadBeneath(dir, name)
		if !errors.Is(err, ErrEscapes) {
			t.Errorf("ReadBeneath(%q): err = %v, want ErrEscapes", name, err)
		}
	}
}

func TestWriteAtomicReplacesAndNeverFollows(t *testing.T) {
	dir := t.TempDir()
	if err := WriteAtomic(dir, "h.config.env", []byte("one\n"), 0o600); err != nil {
		t.Fatalf("WriteAtomic: %v", err)
	}
	if err := WriteAtomic(dir, "h.config.env", []byte("two\n"), 0o600); err != nil {
		t.Fatalf("WriteAtomic (replace): %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "h.config.env"))
	if err != nil || string(got) != "two\n" {
		t.Fatalf("got %q, %v", got, err)
	}
	fi, err := os.Stat(filepath.Join(dir, "h.config.env"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, %v", fi.Mode(), err)
	}
	// A symlink planted at the destination is REPLACED as a directory
	// entry; its target is untouched.
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "h.config.env")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(dir, "h.config.env")); err != nil {
		t.Fatal(err)
	}
	if err := WriteAtomic(dir, "h.config.env", []byte("three\n"), 0o600); err != nil {
		t.Fatalf("WriteAtomic over a symlink: %v", err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Errorf("symlink target was written through: %q", b)
	}
	if fi, err := os.Lstat(filepath.Join(dir, "h.config.env")); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Errorf("destination is still a symlink: %v %v", fi, err)
	}
	// No temp file is left behind.
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

func TestMountNoSymfollowReadsMountinfo(t *testing.T) {
	// / is a mount and does not carry nosymfollow on any ordinary box; a
	// path that is not a mountpoint is reported as not a nosymfollow mount
	// with a nil error (the caller's message names the path).
	got, err := MountNoSymfollow("/")
	if err != nil {
		t.Fatalf("MountNoSymfollow(/): %v", err)
	}
	if got {
		t.Error("/ reported as nosymfollow")
	}
	got, err = MountNoSymfollow(t.TempDir())
	if err != nil || got {
		t.Errorf("temp dir: %v %v", got, err)
	}
	// The parser, against a fixture line, since a real nosymfollow mount
	// needs root to create.
	line := "36 35 98:0 /.instances /data/instances rw,nosuid,nodev,noexec,nosymfollow,relatime - ext4 /dev/root rw"
	if !mountinfoLineHas(line, "/data/instances", "nosymfollow") {
		t.Error("parser missed nosymfollow on a fixture line")
	}
	if mountinfoLineHas(line, "/data", "nosymfollow") {
		t.Error("parser matched the wrong mountpoint")
	}
}
