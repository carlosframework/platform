package provision

// Census removals through the real scanner (Astra review of R0, P1 and
// P2): a temp module scanned by rootReadProduction, so the absence proof
// is the scanner's and the filesystem's, not a cleared map. A retired or
// removed path must be absent by Lstat: no file, directory or symlink
// there, and no symlinked ancestor.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// removalTree is a small module: a kept package, a package to delete (a Go
// unit and a shell helper, both frozen legacy, and a test file), a package
// whose one unit is declared per GOOS, and a helper under testdata, which
// the scanner skips, for a symlink to point at.
func removalTree(t *testing.T) string {
	t.Helper()
	// The temp module may sit inside someone's git tree; the census's own
	// run (the Makefile) disables VCS stamping the same way.
	t.Setenv("GOFLAGS", "-buildvcs=false")
	root := t.TempDir()
	tagged := func(goos string) string {
		return "//go:build " + goos + "\n\npackage tagged\n\nimport \"os\"\n\nfunc L() { os.Stat(\"/data/" + goos + "\") }\n"
	}
	writeTree(t, root, map[string]string{
		"go.mod":                       "module fixture/root\n\ngo 1.24\n",
		"main.go":                      "package main\n\nfunc main() {}\n",
		"internal/keep/keep.go":        "package keep\n\nimport \"os\"\n\nfunc Read() ([]byte, error) { return os.ReadFile(\"/data/keep\") }\n",
		"internal/gone/gone.go":        "package gone\n\nimport \"os\"\n\nfunc Gone() ([]byte, error) { return os.ReadFile(\"/data/gone\") }\n",
		"internal/gone/run.sh":         "cat /data/gone\n",
		"internal/gone/gone_test.go":   "package gone\n\nimport \"testing\"\n\nfunc TestGone(t *testing.T) {}\n",
		"internal/tagged/t_linux.go":   tagged("linux"),
		"internal/tagged/t_darwin.go":  tagged("darwin"),
		"internal/tagged/t_windows.go": tagged("windows"),
		"testdata/helper/run.sh":       "cat /data/elsewhere\n",
		"testdata/helper/gone.go":      "package gone\n\nimport \"os\"\n\nfunc Gone() ([]byte, error) { return os.ReadFile(\"/data/elsewhere\") }\n",
	})
	return root
}

func scanTree(t *testing.T, root string) rootReadScan {
	t.Helper()
	got, err := rootReadProduction(root)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// inventoryOf classifies a clean scan: the units in legacy as frozen
// accepted-legacy, the rest as authority, every envelope pinned.
func inventoryOf(scan rootReadScan, legacy ...string) (rootReadInventory, string) {
	frozen := map[string]bool{}
	for _, k := range legacy {
		frozen[k] = true
	}
	inv := rootReadInventory{Entries: map[string]classifiedRootRead{}, Frozen: map[string]classifiedRootRead{}, Legacy: map[string]bool{}, Coverage: cloneMap(scan.Coverage), Fields: strings.Join(scan.Fields, ",")}
	for _, e := range scan.Entries {
		key := e.File + ":" + e.Unit
		c := classifiedRootRead{rootReadEntry: e, Class: "authority", Task: "E4", Basis: "fixture"}
		if frozen[key] {
			c = classifiedRootRead{rootReadEntry: e, Class: "legacy", Task: "accepted-legacy", Basis: "accepted-legacy;rev3=J1;basis=fixture"}
			inv.Frozen[key] = c
			inv.Legacy[rootReadLegacyFingerprint(c)] = true
		}
		inv.Entries[key] = c
	}
	return inv, rootReadLegacySeal(inv)
}

const (
	goneUnit  = "internal/gone/gone.go:Gone"
	goneShell = "internal/gone/run.sh:external"
)

func TestCensusRemovalThroughTheScanner(t *testing.T) {
	root := removalTree(t)
	base := scanTree(t, root)
	for _, k := range []string{goneUnit, goneShell, "internal/tagged/t_linux.go:L", "internal/tagged/t_darwin.go:L", "internal/tagged/t_windows.go:L"} {
		if !rootReadScanned(base, k) {
			t.Fatalf("the scan lacks %s: %v", k, base.Entries)
		}
	}
	inv, seal := inventoryOf(base, goneUnit, goneShell)
	if errs := censusDiscrepancies(base, inv, seal); len(errs) != 0 {
		t.Fatalf("fixture census: %v", errs)
	}
	gone := filepath.Join(root, "internal/gone")
	helper := filepath.Join(root, "testdata/helper")
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}

	got := scanTree(t, root)
	classes := classesOf(classifyRootReads(got, inv, seal))
	for _, k := range []string{goneUnit, goneShell, "internal/gone"} {
		if classes[k] != censusRemoved {
			t.Fatalf("class of %s = %q (all %v)", k, classes[k], classes)
		}
	}
	p, err := proposeRootReads(got, inv, seal, "drop-gone", nil)
	if err != nil {
		t.Fatal(err)
	}
	after := cloneRootReadInventory(inv)
	if err := loadRootReadInventory(writeOverlay(t, p.Overlay), &after, true); err != nil {
		t.Fatal(err)
	}
	if errs := censusDiscrepancies(got, after, p.Seal); len(errs) != 0 || p.Seal != seal {
		t.Fatalf("after the overlay: %v (seal %s, was %s)\n%s", errs, p.Seal, seal, p.Overlay)
	}

	// After the retirement, each way back fails the census.
	for name, back := range map[string]func(){
		"a tests-only directory": func() {
			writeTree(t, root, map[string]string{"internal/gone/gone_test.go": "package gone\n"})
		},
		"the directory with its source": func() {
			writeTree(t, root, map[string]string{"internal/gone/gone.go": "package gone\n\nfunc Gone() {}\n"})
		},
		"a symlink to a directory the scanner skips": func() {
			if err := os.Symlink(helper, gone); err != nil {
				t.Fatal(err)
			}
		},
		"a symlink to nowhere": func() {
			if err := os.Symlink(filepath.Join(root, "nowhere"), gone); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			back()
			defer os.RemoveAll(gone)
			again := scanTree(t, root)
			errs := censusDiscrepancies(again, after, p.Seal)
			if !containsPrefix(errs, "retired root source envelope still present internal/gone") {
				t.Fatalf("came back unseen: %v", errs)
			}
		})
	}
	// The symlinked helper's shell file is invisible to the walk: the
	// census sees the resurrection only through the Lstat proof.
	if err := os.Symlink(helper, gone); err != nil {
		t.Fatal(err)
	}
	if again := scanTree(t, root); rootReadScanned(again, goneShell) || again.Dirs["internal/gone"] {
		t.Fatalf("the walk followed the symlink; this test no longer pins the Lstat proof")
	}
}

// Replacing a directory with a symlink, or leaving its tests behind, is
// not a deletion: quiet, never written as absent. census-propose writes it
// as gone out of scope, and the card names it quiet for the reviewer
// (Paul's ruling on #280, 2026-10-26).
func TestCensusRemovalWritesWhatIsStillThereAsQuiet(t *testing.T) {
	for name, edit := range map[string]func(t *testing.T, root string){
		"replaced by a symlink": func(t *testing.T, root string) {
			if err := os.RemoveAll(filepath.Join(root, "internal/gone")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(root, "testdata/helper"), filepath.Join(root, "internal/gone")); err != nil {
				t.Fatal(err)
			}
		},
		"its tests left behind": func(t *testing.T, root string) {
			for _, f := range []string{"internal/gone/gone.go", "internal/gone/run.sh"} {
				if err := os.Remove(filepath.Join(root, f)); err != nil {
					t.Fatal(err)
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := removalTree(t)
			inv, seal := inventoryOf(scanTree(t, root), goneUnit, goneShell)
			edit(t, root)
			got := scanTree(t, root)
			classes := classesOf(classifyRootReads(got, inv, seal))
			if classes["internal/gone"] != censusQuiet {
				t.Fatalf("envelope class %q (all %v)", classes["internal/gone"], classes)
			}
			if name == "replaced by a symlink" && (classes[goneUnit] != censusQuiet || classes[goneShell] != censusQuiet) {
				t.Fatalf("units behind a symlinked directory: %v", classes)
			}
			p, err := proposeRootReads(got, inv, seal, "x", nil)
			if err != nil {
				t.Fatal(err)
			}
			// The directory is still there: never retired as gone. Units
			// behind a symlink are not written absent either.
			symlinked := name == "replaced by a symlink" && strings.Contains(p.Overlay, ";absent;")
			if symlinked || strings.Contains(p.Overlay, "@coverage\tinternal/gone\t-") || !strings.Contains(p.Card, "quiet `internal/gone`") {
				t.Fatalf("written as a deletion:\n%s\n%s", p.Overlay, p.Card)
			}
			after := cloneRootReadInventory(inv)
			if err := loadRootReadInventory(writeOverlay(t, p.Overlay), &after, true); err != nil {
				t.Fatal(err)
			}
			if errs := censusDiscrepancies(got, after, p.Seal); len(errs) != 0 {
				t.Fatalf("after the proposal: %v\n%s", errs, p.Overlay)
			}
		})
	}
}

// One GOOS's declaration deleted: that unit is removed, the package's
// envelope re-pinned, and the other two stay as they were.
func TestCensusRemovalOfATaggedDeclaration(t *testing.T) {
	root := removalTree(t)
	inv, seal := inventoryOf(scanTree(t, root), goneUnit, goneShell)
	if err := os.Remove(filepath.Join(root, "internal/tagged/t_darwin.go")); err != nil {
		t.Fatal(err)
	}
	got := scanTree(t, root)
	classes := classesOf(classifyRootReads(got, inv, seal))
	want := map[string]string{"internal/tagged/t_darwin.go:L": censusRemoved, "internal/tagged": censusEnvelope}
	if len(classes) != len(want) || classes["internal/tagged/t_darwin.go:L"] != censusRemoved || classes["internal/tagged"] != censusEnvelope {
		t.Fatalf("classes %v, want %v", classes, want)
	}
	p, err := proposeRootReads(got, inv, seal, "drop-darwin", nil)
	if err != nil {
		t.Fatal(err)
	}
	after := cloneRootReadInventory(inv)
	if err := loadRootReadInventory(writeOverlay(t, p.Overlay), &after, true); err != nil {
		t.Fatal(err)
	}
	if errs := censusDiscrepancies(got, after, p.Seal); len(errs) != 0 {
		t.Fatalf("after the overlay: %v", errs)
	}
}

func TestRootReadPathAbsent(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"real/x": "x", "target/x": "x", "file": "f"})
	if err := os.Symlink(filepath.Join(root, "target"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "nowhere"), filepath.Join(root, "dangling")); err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]bool{
		"none":        true,
		"none/x":      true,
		"real/none":   true,
		"real":        false,
		"real/x":      false,
		"link":        false,
		"link/x":      false,
		"link/none":   false,
		"dangling":    false,
		"dangling/x":  false,
		"file/x":      false,
		"real/../x":   false,
		"":            false,
		"/abs":        false,
		"real//none":  false,
		"./real/none": false,
	} {
		if got := rootReadPathAbsent(root, rel); got != want {
			t.Errorf("rootReadPathAbsent(%q) = %v, want %v", rel, got, want)
		}
	}
}
