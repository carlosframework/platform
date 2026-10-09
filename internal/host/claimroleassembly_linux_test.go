//go:build linux

package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestClaimExecutablePinsVerifiedBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "binary")
	body := []byte("approved executable bytes")
	if err := os.WriteFile(path, body, 0555); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(body)
	f, err := verifiedClaimExecutable(context.Background(), exec.Command(path), path, hex.EncodeToString(digest[:]))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err = os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("replacement"), 0555); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(f)
	if err != nil || string(got) != string(body) {
		t.Fatalf("pinned bytes=%q %v", got, err)
	}
	if next, err := verifiedClaimExecutable(context.Background(), exec.Command(path), path, hex.EncodeToString(digest[:])); err == nil {
		next.Close()
		t.Fatal("changed bytes admitted")
	}
}
func TestClaimExecutableRefusesSymlinkAndWritableArtifact(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "binary")
	body := []byte("x")
	digest := sha256.Sum256(body)
	if err := os.WriteFile(path, body, 0777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0777); err != nil {
		t.Fatal(err)
	}
	if f, err := verifiedClaimExecutable(context.Background(), exec.Command(path), path, hex.EncodeToString(digest[:])); err == nil {
		f.Close()
		t.Fatal("mutable artifact admitted")
	}
	if err := os.Chmod(path, 0555); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if f, err := verifiedClaimExecutable(context.Background(), exec.Command(link), link, hex.EncodeToString(digest[:])); err == nil {
		f.Close()
		t.Fatal("symlink admitted")
	}
}

func TestClaimExecutableRefusesHardLinkAndSymlinkParent(t *testing.T) {
	for _, kind := range []string{"hardlink", "parent"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "binary")
			body := []byte("approved executable bytes")
			if err := os.WriteFile(path, body, 0555); err != nil {
				t.Fatal(err)
			}
			unsafe := filepath.Join(dir, "unsafe")
			if kind == "hardlink" {
				if err := os.Link(path, unsafe); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Symlink(dir, unsafe); err != nil {
					t.Fatal(err)
				}
				unsafe = filepath.Join(unsafe, "binary")
			}
			digest := sha256.Sum256(body)
			f, err := verifiedClaimExecutable(t.Context(), exec.Command(unsafe), unsafe, hex.EncodeToString(digest[:]))
			if err == nil {
				f.Close()
				t.Fatal("unsafe executable accepted")
			}
		})
	}
}
