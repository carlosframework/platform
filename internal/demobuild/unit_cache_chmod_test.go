//go:build linux

package demobuild

import (
	"os"
	"path/filepath"
	"testing"
)

// The systemd-family build cache is made world-writable directory by
// directory, as root, on a tree the previous build's tenant wrote. A
// directory swapped for a link to somewhere else between the walk listing
// it and the chmod must not hand that somewhere else mode 0777: the chmod
// goes through a descriptor opened beneath the cache with no link at any
// component, so the swap is refused, and ordinary directories still end
// 0777.
func TestCacheDirsChmodThroughFD(t *testing.T) {
	root := t.TempDir()
	cache := filepath.Join(root, "cache")
	outside := filepath.Join(root, "outside")
	for _, d := range []string{filepath.Join(cache, "a", "deep"), filepath.Join(cache, "swap"), outside} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cache, "a", "file"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}

	if err := chmodCacheDirs(cache, 0777); err != nil {
		t.Fatalf("ordinary tree: %v", err)
	}
	for _, d := range []string{cache, filepath.Join(cache, "a"), filepath.Join(cache, "a", "deep"), filepath.Join(cache, "swap")} {
		if m := cachePerm(t, d); m != 0777 {
			t.Errorf("%s is %v, want 0777", d, m)
		}
	}
	if m := cachePerm(t, filepath.Join(cache, "a", "file")); m != 0600 {
		t.Errorf("a file was chmodded: %v", m)
	}

	if err := os.Chmod(filepath.Join(cache, "swap"), 0700); err != nil {
		t.Fatal(err)
	}
	swap := filepath.Join(cache, "swap")
	prev := beforeCacheChmod
	t.Cleanup(func() { beforeCacheChmod = prev })
	beforeCacheChmod = func(p string) {
		if p != swap {
			return
		}
		if err := os.Remove(swap); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, swap); err != nil {
			t.Fatal(err)
		}
	}
	if err := chmodCacheDirs(cache, 0777); err == nil {
		t.Error("a directory swapped for a link was chmodded without an error")
	}
	if m := cachePerm(t, outside); m != 0700 {
		t.Errorf("the link's target is %v after the walk, want 0700: the chmod followed the swapped-in link", m)
	}
}

func cachePerm(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}
