package s3fake

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// With ListFrom the fake lists from the directory, walking only the
// prefix's own directory; what it lists must be exactly what the store's
// whole-root ListMod lists, for every prefix shape: nested and flat, with
// and without a trailing slash, through a file, a missing directory, a
// staging directory, a symlinked directory, a ".." out of the store, and
// a root that is itself a symlink or a staging directory. Not acceptance:
// a unit test of the fake's listing.
func TestListFromListsWhatTheStoreLists(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "bucket")
	write := func(dir, rel string) {
		t.Helper()
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(rel), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, rel := range []string{
		"top.json",
		"apps/bab/kass/channels/stable.json",
		"apps/bab/kass/channels/canary/x.json",
		"apps/bab/kass/channelsextra.json",
		"apps/bab/kass/releases/v1/manifest.json",
		"apps/bab/kass/releases/v1/manifest.json.tmp",
		"apps/bab/other/channels/stable.json",
		"apps/bab/kass/.carlos-write-1/staged.json",
		"apps/bab/kass/.carlos-write-1/sub/deeper.json",
		"status/boxes/a.json",
		"status/boxes/b.json",
		"status/boxesold/c.json",
	} {
		write(root, rel)
	}
	outside := filepath.Join(parent, "outside")
	write(outside, "hidden.json")
	write(outside, "sub/deep.json")
	symlinks := os.Symlink(outside, filepath.Join(root, "apps", "bab", "link")) == nil

	prefixes := []string{
		"", "top", "apps/", "apps/bab/", "apps/bab/kass/", "apps/bab/kass/channels/", "apps/bab/kass/channels",
		"apps/bab/kass/channels/canary/", "apps/bab/kass/releases/v1/", "apps/bab/kass/releases/v1/manifest.json",
		"apps/bab/kass/.carlos-write-1/", "apps/bab/kass/.carlos-write-1/sub/", "status/boxes/", "status/boxes",
		"status/boxes/a.json/", "top.json/x/", "missing/dir/", "apps//bab/", "apps/./bab/", "apps/../apps/bab/",
		"../outside/", "apps/bab/link/", "apps/bab/link/sub/", "apps/bab/link/sub/deep",
	}
	ctx := context.Background()
	check := func(name, dir string) {
		t.Helper()
		store := release.NewDirStore(dir)
		s := New(store)
		s.ListFrom(dir)
		for _, prefix := range prefixes {
			want, werr := store.ListMod(ctx, prefix)
			got, gerr := s.listMod(ctx, prefix)
			if (werr == nil) != (gerr == nil) || !reflect.DeepEqual(got, want) && !(len(got) == 0 && len(want) == 0) {
				t.Errorf("%s: listMod(%q) = %v, %v; the store lists %v, %v", name, prefix, got, gerr, want, werr)
			}
		}
	}
	check("plain root", root)
	if !symlinks {
		t.Skip("no symlinks here")
	}
	linkRoot := filepath.Join(parent, "linkroot")
	if err := os.Symlink(root, linkRoot); err != nil {
		t.Fatal(err)
	}
	check("symlinked root", linkRoot)
	staging := filepath.Join(parent, ".carlos-write-root")
	if err := os.Rename(root, staging); err != nil {
		t.Fatal(err)
	}
	check("staging-named root", staging)
}
