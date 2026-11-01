package layout

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/provision"
)

func makeEntries(t *testing.T, dir string, names ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		p := filepath.Join(dir, n)
		var err error
		if n[len(n)-1] == '/' {
			err = os.Mkdir(p, 0o755)
		} else {
			err = os.WriteFile(p, []byte("x"), 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestInventoryFlatGivesEachNameToTheLongestHost(t *testing.T) {
	dd := t.TempDir()
	const h = "a.b.example.com"
	makeEntries(t, dd, h+".env", h+"-x.env", h+"/", h+"-blobs/", "blobs/", "registry.db")
	got, err := Inventory(dd, h, pubclass.Flat, []string{h, h + "-x"})
	if err != nil {
		t.Fatal(err)
	}
	want := []InventoryEntry{
		{Rel: h, Dir: true, Class: pubclass.App},
		{Rel: h + "-blobs", Dir: true, Class: pubclass.App},
		{Rel: h + ".env", Class: pubclass.Sealed},
	}
	if !slices.Equal(got, want) {
		t.Errorf("Inventory = %+v, want %+v", got, want)
	}
}

func TestInventoryNestedListsTheWholeInstanceDirectory(t *testing.T) {
	dd := t.TempDir()
	const h = "shop.example.com"
	makeEntries(t, provision.InstanceDir(dd, h), h+"/", h+".env", h+".config.env", h+".db", ".files-gen", "launch.run.json", "notes.txt")
	got, err := Inventory(dd, h, pubclass.Nested, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []InventoryEntry{
		{Rel: ".files-gen", Class: pubclass.Never},
		{Rel: "launch.run.json", Class: pubclass.Never},
		{Rel: "notes.txt", Class: pubclass.App},
		{Rel: h, Dir: true, Class: pubclass.App},
		{Rel: h + ".config.env", Class: pubclass.Regenerated},
		{Rel: h + ".db", Class: pubclass.Replicated},
		{Rel: h + ".env", Class: pubclass.Sealed},
	}
	if !slices.Equal(got, want) {
		t.Errorf("Inventory = %+v, want %+v", got, want)
	}
}

func TestInventoryOfAMissingDirectoryIsEmpty(t *testing.T) {
	dd := filepath.Join(t.TempDir(), "absent")
	for _, l := range []pubclass.Layout{pubclass.Flat, pubclass.Nested} {
		got, err := Inventory(dd, "shop.example.com", l, nil)
		if err != nil || len(got) != 0 {
			t.Errorf("%v: %+v %v, want empty", l, got, err)
		}
	}
}

func TestInventoryRefusesABadHostOrLayout(t *testing.T) {
	dd := t.TempDir()
	if _, err := Inventory(dd, "../x", pubclass.Nested, nil); err == nil {
		t.Error("a bad host was listed")
	}
	if _, err := Inventory(dd, "shop.example.com", pubclass.Layout(0), nil); err == nil {
		t.Error("an unknown layout was listed")
	}
}
