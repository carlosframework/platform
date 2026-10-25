//go:build unix

package rootfsimage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A directory source written twice is the same image, its hardlinks are one
// copy of the bytes, and an epoch-0 time stays 0.
func TestWriteSquashfsIsDeterministicForADirectory(t *testing.T) {
	dir := t.TempDir()
	writeSrc(t, filepath.Join(dir, "srv", "big.bin"), bigBody(), 0o644)
	if err := os.Link(filepath.Join(dir, "srv", "big.bin"), filepath.Join(dir, "srv", "big.link")); err != nil {
		t.Fatal(err)
	}
	writeSrc(t, filepath.Join(dir, "config", "master.key"), "secret", 0o600)
	writeSrc(t, filepath.Join(dir, "bin", "run"), "#!/bin/sh\n", 0o750)
	writeSrc(t, filepath.Join(dir, "epoch"), "built at 0", 0o644)
	if err := os.Symlink("bin/run", filepath.Join(dir, "start")); err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1_700_000_000, 0)
	for _, p := range []string{"srv/big.bin", "config/master.key", "bin/run", "srv", "config", "bin", "."} {
		if err := os.Chtimes(filepath.Join(dir, p), at, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(filepath.Join(dir, "epoch"), time.Unix(0, 0), time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}
	assertSameImage(t, dir)

	img, _ := writeImage(t, openForShip(t, dir))
	sb := openSquashfs(t, img)
	a, err := sb.Lstat("srv/big.bin")
	if err != nil {
		t.Fatal(err)
	}
	b, err := sb.Lstat("srv/big.link")
	if err != nil {
		t.Fatal(err)
	}
	if inodeOf(t, a).StartBlock != inodeOf(t, b).StartBlock {
		t.Error("the directory's hardlinks have separate data")
	}
	if e, err := sb.Lstat("epoch"); err != nil || e.ModTime().Unix() != 0 {
		t.Errorf("epoch: %v, want the epoch as its time", err)
	}
	if k, err := sb.Lstat("config/master.key"); err != nil || k.Mode() != 0o604 {
		t.Errorf("config/master.key: %v, want mode 0604", err)
	}
}

// A file that changes size after the tree was read (a directory source is
// read in place) fails the write instead of making a corrupt image.
func TestWriteSquashfsRefusesAFileThatChanged(t *testing.T) {
	dir := t.TempDir()
	writeSrc(t, filepath.Join(dir, "log"), "short", 0o644)
	tr, err := OpenDir(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeSrc(t, filepath.Join(dir, "log"), "much longer now", 0o644)
	if _, _, err := writeLimited(t, tr, 1<<30); err == nil || !strings.Contains(err.Error(), "changed size") {
		t.Errorf("err = %v, want the file's change named", err)
	}
}
