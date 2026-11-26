//go:build linux || darwin

package edge

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// A symlink or a FIFO left in the cache directory under an import's name is
// never followed, read or blocked on (Astra R3 P2-3): the entry itself is
// removed and the bucket's bytes are written as a regular 0600 file, and a
// symlink's target is left untouched.
func TestImportLocalCopyReplacesSymlinksAndFIFOs(t *testing.T) {
	e2eQuietLogs(t)
	ca := newE2ECA(t)
	name := domains.ImportName(importHost)
	body := goodImport(t, ca, importHost, false)
	for _, kind := range []string{"symlink", "fifo"} {
		t.Run(kind, func(t *testing.T) {
			s := release.NewDirStore(t.TempDir())
			putBucket(t, s, name, body)
			dir := t.TempDir()
			p := filepath.Join(dir, name)
			target := filepath.Join(t.TempDir(), "elsewhere")
			const decoy = "not the import"
			switch kind {
			case "symlink":
				if err := os.WriteFile(target, []byte(decoy), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, p); err != nil {
					t.Fatal(err)
				}
			case "fifo":
				if err := syscall.Mkfifo(p, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			m := newCertMirror(s, autocert.DirCache(dir))
			done := make(chan error, 1)
			go func() { done <- m.Refresh(context.Background()) }()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the refresh blocked on the cache entry")
			}
			fi, err := os.Lstat(p)
			if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
				t.Fatalf("the entry is %v (%v); want a regular 0600 file", fi.Mode(), err)
			}
			if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, body) {
				t.Fatalf("the entry does not hold the bucket's bytes (%v)", err)
			}
			if kind == "symlink" {
				if got, err := os.ReadFile(target); err != nil || string(got) != decoy {
					t.Fatalf("the symlink's target was touched (%q, %v)", got, err)
				}
			}
		})
	}
}
