package layout

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestImportPathsClearHiddenInventory(t *testing.T) {
	const host = "shop.example.com"
	for _, path := range []string{
		".escrow/" + host + ".json",
		".escrow/" + host + ".conflict",
		".parked/old/" + host,
		".activator-" + host + ".db-litestream",
		".journal-" + host,
		".seed-" + host + ".db-previous.tmp",
		".moves/" + host + "/copy",
		".hostexec/run/" + host,
	} {
		t.Run(path, func(t *testing.T) {
			names, _ := HostsFromBoxListing([]string{path})
			if !slices.Contains(names, host) {
				t.Fatalf("inventory missed %s", path)
			}
			dir := t.TempDir()
			full := filepath.Join(dir, path)
			if path == ".parked/old/"+host {
				if err := os.MkdirAll(full, 0700); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if ok, err := ImportPathsClear(dir, host); err != nil || ok {
				t.Fatalf("accepted %s: %v %v", path, ok, err)
			}
			if ok, err := ImportPathsClear(dir, "other.example.com"); err != nil || !ok {
				t.Fatalf("unrelated name: %v %v", ok, err)
			}
			if _, err := os.Lstat(full); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestImportPathsClearRefusesLinkedStorage(t *testing.T) {
	for _, path := range []string{".escrow", ".parked", ".parked/old", ".escrow/shop.example.com.json", ".parked/old/shop.example.com"} {
		t.Run(path, func(t *testing.T) {
			dir := t.TempDir()
			full := filepath.Join(dir, path)
			if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(t.TempDir(), full); err != nil {
				t.Fatal(err)
			}
			if ok, _ := ImportPathsClear(dir, "shop.example.com"); ok {
				t.Fatal("accepted linked storage")
			}
		})
	}
}

// TestImportPathsClearTakesTheRoutesOwnConfig pins #2040: config sync's flat
// <host>.config.env for the address-backed route an import replaces does not
// hold the name, while anything else under it still does.
func TestImportPathsClearTakesTheRoutesOwnConfig(t *testing.T) {
	const host = "shop.example.com"
	dir := t.TempDir()
	config := filepath.Join(dir, host+".config.env")
	if err := os.WriteFile(config, []byte("A=1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if ok, err := ImportPathsClear(dir, host); err != nil || !ok {
		t.Fatalf("refused the route's own config: %v %v", ok, err)
	}
	for _, other := range []string{host + ".config.env.tmp", host + ".env", host + ".db", host + ".config.envx"} {
		t.Run(other, func(t *testing.T) {
			p := filepath.Join(dir, other)
			if err := os.WriteFile(p, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			defer os.Remove(p)
			if ok, err := ImportPathsClear(dir, host); err != nil || ok {
				t.Fatalf("accepted %s beside the config: %v %v", other, ok, err)
			}
		})
	}
	t.Run("link", func(t *testing.T) {
		if err := os.Remove(config); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(t.TempDir(), "elsewhere"), config); err != nil {
			t.Fatal(err)
		}
		if ok, _ := ImportPathsClear(dir, host); ok {
			t.Fatal("accepted a linked config file")
		}
	})
}
