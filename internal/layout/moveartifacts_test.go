package layout

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/moves/archive"
)

// An offline move's own entries in the data directory, a parked one
// (.mvpark-) and an abandoned files staging directory (.mvstage-), are
// never walked as other hosts' storage: one its owner cannot read does
// not fail another host's import check, and one holding a file named for
// another host does not count as that host's, in ImportPathsClear or in
// HostsFromBoxListing. UnattributedEntries still lists them.
func TestMoveArtifactsAreNotOtherHostsStorage(t *testing.T) {
	const host, other = "shop.example.com", "other.example.com"
	for _, name := range []string{
		pubclass.MoveParkPrefix + "0123456789abcdef-1",
		archive.FilesStagingPrefix(filepath.Join("/d", host)) + "12345",
	} {
		t.Run(name, func(t *testing.T) {
			if !pubclass.IsMoveArtifact(name) {
				t.Fatalf("%s is not a move artifact", name)
			}
			dir := t.TempDir()
			tree := filepath.Join(dir, name)
			for _, p := range []string{filepath.Join(tree, "uploads", other), filepath.Join(tree, other+".db"), filepath.Join(tree, "x", "y", other)} {
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			listing := []string{name, name + "/uploads", name + "/uploads/" + other, name + "/" + other + ".db", name + "/x/y/" + other}
			if hosts, unmapped := HostsFromBoxListing(listing); len(hosts) != 0 || len(unmapped) != 0 {
				t.Fatalf("the listing maps %v, unmapped %v", hosts, unmapped)
			}
			if ok, err := ImportPathsClear(dir, other); err != nil || !ok {
				t.Fatalf("a readable artifact holding %s's name: %v %v", other, ok, err)
			}
			if got := UnattributedEntries(dir, nil); !slices.Contains(got, tree) {
				t.Fatalf("UnattributedEntries %v does not list %s", got, tree)
			}
			// Unreadable, and naming no host inside.
			if os.Geteuid() == 0 {
				return
			}
			dir = t.TempDir()
			tree = filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Join(tree, "uploads"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(tree, "uploads", "a"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, d := range []string{filepath.Join(tree, "uploads"), tree} {
				if err := os.Chmod(d, 0); err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() { os.Chmod(tree, 0o700); os.Chmod(filepath.Join(tree, "uploads"), 0o700) })
			for _, h := range []string{other, host} {
				if ok, err := ImportPathsClear(dir, h); err != nil || !ok {
					t.Fatalf("an unreadable artifact, %s: %v %v", h, ok, err)
				}
			}
		})
	}
}

// Only the exact names an offline move writes are its own. A hidden entry
// that only shares a prefix is any other hidden entry: a file named for a
// host inside it still marks that host in the listing and holds its
// import.
func TestMoveArtifactLookAlikesStillCount(t *testing.T) {
	const other = "other.example.com"
	for _, name := range []string{
		".mvpark-0123456789abcdef-1",
		".mvpark-0123456789abcdef-64",
		".mvpark-0123456789abcdef-ABCDEFGHIJKLMNOPQRSTUVWXYZ",
		".mvstage-0123456789abcdef-env-1",
		".mvstage-0123456789abcdef-files-4294967295",
	} {
		if !pubclass.IsMoveArtifact(name) {
			t.Errorf("%s is the move's own and is not taken as one", name)
		}
	}
	for _, name := range []string{
		".mvpark-0123456789abcde-1",                           // 15 hex digits
		".mvpark-0123456789abcdef0-1",                         // 17
		".mvpark-0123456789ABCDEF-1",                          // upper-case hex
		".mvpark-0123456789abcdef-0",                          // no park number 0
		".mvpark-0123456789abcdef-01",                         // a leading zero
		".mvpark-0123456789abcdef-65",                         // past the numbered names
		".mvpark-0123456789abcdef-1x",                         // an extra suffix
		".mvpark-0123456789abcdef-",                           // no suffix
		".mvpark-0123456789abcdef-ABCDEFGHIJKLMNOPQRSTUVWXY1", // not base32
		".mvpark-",
		".mvparked-0123456789abcdef-1",
		".mvstage-0123456789abcdef-env-",            // no digits
		".mvstage-0123456789abcdef-env-12345678901", // eleven
		".mvstage-0123456789abcdef-other-1",
		".mvstage-0123456789abcdef-env-1x",
		".mvstage-0123456789abcde-files-1",
	} {
		t.Run(name, func(t *testing.T) {
			if pubclass.IsMoveArtifact(name) {
				t.Fatalf("%s is taken as the move's own", name)
			}
			if hosts, _ := HostsFromBoxListing([]string{name + "/" + other}); !slices.Contains(hosts, other) {
				t.Fatalf("the listing does not mark %s: %v", other, hosts)
			}
			dir := t.TempDir()
			p := filepath.Join(dir, name, other)
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			if ok, err := ImportPathsClear(dir, other); err != nil || ok {
				t.Fatalf("%s holding %s does not hold its import: %v %v", name, other, ok, err)
			}
		})
	}
}
