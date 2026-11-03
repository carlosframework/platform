//go:build linux

package demobuild

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func bundleFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{"VERSION": "go1.26.10\n", "bin/go": "compiler", "pkg/tool/linux_arm64/compile": "compiler", "pkg/tool/linux_arm64/link": "linker", "src/runtime/runtime.go": "source", "mod/cache/download/seed": "module", "cache/00/seed-a": "cache"}
	keys := []string{}
	for p := range files {
		keys = append(keys, p)
	}
	sort.Strings(keys)
	manifest := "go\t1.26.10\nmodules\t" + testLock(t).ModulesDigest() + "\n"
	for _, p := range keys {
		b := []byte(files[p])
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), b, 0444); err != nil {
			t.Fatal(err)
		}
		manifest += fmt.Sprintf("%s\t0444\t%d\t%x\n", p, len(b), sha256.Sum256(b))
	}
	if err := os.WriteFile(filepath.Join(dir, "MANIFEST"), []byte(manifest), 0444); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestDemoBuildBundle(t *testing.T) {
	for _, mutation := range []string{"none", "changed", "extra", "link", "lock", "missing-cache"} {
		t.Run(mutation, func(t *testing.T) {
			dir := bundleFixture(t)
			lock := testLock(t)
			switch mutation {
			case "changed":
				os.Chmod(filepath.Join(dir, "VERSION"), 0644)
				os.WriteFile(filepath.Join(dir, "VERSION"), []byte("go1.26.11\n"), 0444)
				os.Chmod(filepath.Join(dir, "VERSION"), 0444)
			case "extra":
				os.WriteFile(filepath.Join(dir, "extra"), []byte("extra"), 0444)
			case "link":
				os.Remove(filepath.Join(dir, "VERSION"))
				os.Symlink("bin/go", filepath.Join(dir, "VERSION"))
			case "lock":
				lock.Modules[0].Version = "v0.0.1"
			case "missing-cache":
				os.Remove(filepath.Join(dir, "cache/00/seed-a"))
			}
			digest, err := checkBundle(dir, lock, func(os.FileInfo) bool { return true })
			if (err == nil) != (mutation == "none") {
				t.Fatalf("digest=%s err=%v", digest, err)
			}
			if err == nil && !ValidDigest(digest) {
				t.Fatal(digest)
			}
		})
	}
	if _, err := CheckBundle("relative", testLock(t)); err == nil {
		t.Fatal("relative bundle")
	}
	if _, err := CheckBundle(strings.Repeat("/", 2)+"opt/toolchain", testLock(t)); err == nil {
		t.Fatal("aliased bundle")
	}
}
