//go:build unix

package hostfiles

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/layout/pubclass"
)

const refuseHost = "shop.example.com"

// mkTree writes files (rel -> body) beneath dir, making parents.
func mkTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// treeImage is every path beneath dir with its mode, size and mtime: what
// a write anywhere in the tree would change.
func treeImage(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		out[p] = fmt.Sprintf("%v %v %d", info.Mode(), info.ModTime().UnixNano(), info.Size())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// RefuseSecretsAt judges the directory the caller opened, not whatever is
// at its path afterwards: the files directory is opened, renamed away and
// a clean directory put at its path, and the refusal still finds the
// instance key in the opened tree.
func TestRefuseSecretsAtUsesTheOpenDescriptor(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, refuseHost)
	mkTree(t, dir, map[string]string{"a.txt": "app", "instance.key": "k1"})
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := os.Rename(dir, filepath.Join(base, "away")); err != nil {
		t.Fatal(err)
	}
	mkTree(t, dir, map[string]string{"a.txt": "clean"})

	err = RefuseSecretsAt(context.Background(), f, pubclass.Nested, refuseHost)
	if !errors.Is(err, pubclass.ErrSecretPath) {
		t.Fatalf("RefuseSecretsAt over the opened tree = %v, want ErrSecretPath", err)
	}
	if !strings.Contains(err.Error(), refuseHost+"/instance.key") {
		t.Fatalf("the refusal %q does not name %s/instance.key", err, refuseHost)
	}

	// The clean directory now at the path passes: the verdict is the
	// tree's, by identity.
	clean, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer clean.Close()
	if err := RefuseSecretsAt(context.Background(), clean, pubclass.Nested, refuseHost); err != nil {
		t.Fatalf("RefuseSecretsAt over the clean tree = %v, want nil", err)
	}
}

// The refusal names the first secret in walk order (sorted), and the walk
// writes nothing: every path keeps its mode, size and mtime. The app's own
// files of the same names deeper down, a symlink to a tree that holds a
// key, and a clean tree all pass.
func TestRefuseSecretsAtNamesTheFirstSecretAndWritesNothing(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	dir := filepath.Join(base, refuseHost)
	mkTree(t, dir, map[string]string{
		"a/x.txt":          "app",
		"a/instance.key":   "the app's own",
		"report.token":     "r1",
		"instance.key":     "k1",
		"z.txt":            "app",
		"sub/report.token": "the app's own",
	})
	before := treeImage(t, base)
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	err = RefuseSecretsAt(ctx, f, pubclass.Nested, refuseHost)
	if !errors.Is(err, pubclass.ErrSecretPath) {
		t.Fatalf("RefuseSecretsAt = %v, want ErrSecretPath", err)
	}
	if !strings.Contains(err.Error(), refuseHost+"/instance.key") || strings.Contains(err.Error(), "report.token") {
		t.Fatalf("the refusal %q does not name exactly the first secret, %s/instance.key", err, refuseHost)
	}
	after := treeImage(t, base)
	if len(before) != len(after) {
		t.Fatalf("the walk changed the tree: %d paths before, %d after", len(before), len(after))
	}
	for p, v := range before {
		if after[p] != v {
			t.Fatalf("the walk changed %s: %q, then %q", p, v, after[p])
		}
	}

	// A directory at a secret's name is refused as a file there would be.
	asDir := filepath.Join(base, "asdir", refuseHost)
	if err := os.MkdirAll(filepath.Join(asDir, "report.token"), 0o755); err != nil {
		t.Fatal(err)
	}
	d, err := os.Open(asDir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := RefuseSecretsAt(ctx, d, pubclass.Nested, refuseHost); !errors.Is(err, pubclass.ErrSecretPath) {
		t.Fatalf("a directory named report.token: %v, want ErrSecretPath", err)
	}

	// Clean: the app's own key files deeper down, and a link to a tree
	// that holds a key at its root, which the walk never follows.
	cleanDir := filepath.Join(base, "clean", refuseHost)
	mkTree(t, cleanDir, map[string]string{"a/instance.key": "app", "b.txt": "app"})
	if err := os.Symlink(dir, filepath.Join(cleanDir, "link")); err != nil {
		t.Fatal(err)
	}
	c, err := os.Open(cleanDir)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := RefuseSecretsAt(ctx, c, pubclass.Nested, refuseHost); err != nil {
		t.Fatalf("a clean tree: %v, want nil", err)
	}

	// No descriptor, or one that is not a directory, is an error, never a
	// pass.
	if err := RefuseSecretsAt(ctx, nil, pubclass.Nested, refuseHost); err == nil {
		t.Fatal("a nil directory passed")
	}
	file, err := os.Open(filepath.Join(cleanDir, "b.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := RefuseSecretsAt(ctx, file, pubclass.Nested, refuseHost); err == nil {
		t.Fatal("a regular file passed as a directory")
	}
}

// A tree past the length cap is refused whole (ErrTooDeep), and quickly:
// each entry is judged once, never once per directory above it.
func TestRefuseSecretsAtRefusesATreePastTheCapQuickly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), refuseHost)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll(strings.TrimSuffix(strings.Repeat("d/", MaxPathBytes/2+2), "/"), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	start := time.Now()
	if err := RefuseSecretsAt(context.Background(), f, pubclass.Nested, refuseHost); !errors.Is(err, ErrTooDeep) {
		t.Fatalf("a tree past the cap: %v, want ErrTooDeep", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("the walk took %v", d)
	}
}
