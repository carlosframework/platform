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
