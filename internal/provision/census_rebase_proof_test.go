package provision

// What the re-base (C2) must keep and what it must drop, proved on a
// fixture module through the real scanner and the real package list
// (scopeFiles): a console or template edit passes; an edit anywhere in a
// file of the root binary's packages fails until approved; a new package
// the root binary imports fails until classified; an arm64-only file and
// embed are fingerprinted; a deletion passes through R0's path.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// cleanCensus is a fixture tree and its census, classified clean.
func cleanCensus(t *testing.T) (string, rootReadInventory, string) {
	t.Helper()
	root := scopeTree(t)
	inv, seal := inventoryOf(scopedTree(t, root), readConfigUnit)
	if errs := censusDiscrepancies(scopedTree(t, root), inv, seal); len(errs) != 0 {
		t.Fatalf("fixture census: %v", errs)
	}
	return root, inv, seal
}

// approve is census-propose with a claim for every changed unit: it must
// close the census with an approval, no decision.
func approve(t *testing.T, got rootReadScan, inv rootReadInventory, seal string) {
	t.Helper()
	claims := map[string]string{}
	for _, c := range classifyRootReads(got, inv, seal) {
		if c.OldHash == "" && c.Class != censusEnvelope && c.Class != censusOther && c.Class != censusRemoved && c.Class != censusLeft {
			claims[c.Key] = "test edit"
		}
	}
	p, err := proposeRootReads(got, inv, seal, "fixture", claims)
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

// A console function, its template, the console binary's main, a file
// built only for darwin and a developer script: none needs a card, even
// an edit that adds a new kind of read.
func TestCensusRebaseProofConsoleAndTemplateEditsPass(t *testing.T) {
	root, inv, seal := cleanCensus(t)
	editFile(t, root, "internal/console/console.go", `os.ReadFile("/data/console")`, `os.ReadFile("/data/console"); os.Stat("/data/other")`)
	editFile(t, root, "internal/console/templates/page.html", "hello", "goodbye")
	editFile(t, root, "cmd/console/main.go", "console.Serve()", "console.Serve(); console.Serve()")
	editFile(t, root, "internal/host/other_darwin.go", `os.ReadFile("/data/darwin")`, `os.Open("/data/darwin")`)
	editFile(t, root, "scripts/tool.sh", "cat", "head")
	if errs := censusDiscrepancies(scopedTree(t, root), inv, seal); len(errs) != 0 {
		t.Fatalf("an edit outside the root binary failed the census: %v", errs)
	}
}

// Anywhere in a file of the root binary: the census fails, and an
// approval closes it.
func TestCensusRebaseProofInScopeEditsFailUntilApproved(t *testing.T) {
	for name, tc := range map[string]struct{ file, old, new string }{
		"a directive":                {"internal/host/host.go", "//go:embed units/*.service", "//go:embed units/carlos-adopt.service"},
		"an import alias":            {"internal/host/history.go", `import "fixture/root/internal/safefile"`, `import safefile "os"`},
		"a var _ initializer":        {"internal/host/host.go", "var _ = initValue()", "var _ = initValue() + 1"},
		"a comment":                  {"internal/host/host.go", "func Setup()", "// Setup sets up.\nfunc Setup()"},
		"agent code in a root file":  {"internal/host/host.go", `os.ReadFile("/data/agent")`, `os.ReadFile("/data/agent2")`},
		"a unit file":                {"internal/host/units/carlos-edge.service", "User=carlos\n", ""},
		"a file beside root package": {"internal/host/run.sh", "cat", "head"},
	} {
		t.Run(name, func(t *testing.T) {
			root, inv, seal := cleanCensus(t)
			editFile(t, root, tc.file, tc.old, tc.new)
			got := scopedTree(t, root)
			if errs := censusDiscrepancies(got, inv, seal); len(errs) == 0 {
				t.Fatal("the census passed")
			}
			approve(t, got, inv, seal)
		})
	}
	// A changed read in a root unit is class reads.
	root, inv, seal := cleanCensus(t)
	editFile(t, root, "internal/host/host.go", `func readConfig() { os.ReadFile("/data/config") }`, `func readConfig() { os.ReadFile("/data/config"); os.Stat("/data/x") }`)
	if classes := classesOf(classifyRootReads(scopedTree(t, root), inv, seal)); classes[readConfigUnit] != censusReads {
		t.Fatalf("classes %v", classes)
	}
}

// A package the root binary starts to import is new: it fails the census
// until census-propose writes its rows (frozen accepted-legacy) and the
// reviewer approves them.
func TestCensusRebaseProofNewRootPackageFails(t *testing.T) {
	root, inv, seal := cleanCensus(t)
	writeTree(t, root, map[string]string{"internal/newpkg/new.go": "package newpkg\n\nimport \"os\"\n\nfunc Read() { os.ReadFile(\"/data/new\") }\n"})
	if errs := censusDiscrepancies(scopedTree(t, root), inv, seal); len(errs) != 0 {
		t.Fatalf("a package nothing imports entered the census: %v", errs)
	}
	editFile(t, root, "internal/host/history.go", "import \"fixture/root/internal/safefile\"\n", "import (\n\t\"fixture/root/internal/newpkg\"\n\t\"fixture/root/internal/safefile\"\n)\n\nvar _ = newpkg.Read\n")
	got := scopedTree(t, root)
	if errs := censusDiscrepancies(got, inv, seal); !containsPrefix(errs, "unclassified root read internal/newpkg/new.go:Read") || !containsPrefix(errs, "changed root source envelope internal/newpkg") {
		t.Fatalf("a new root package: %v", errs)
	}
	if classes := classesOf(classifyRootReads(got, inv, seal)); classes["internal/newpkg/new.go:Read"] != censusNew {
		t.Fatalf("classes %v", classes)
	}
	approve(t, got, inv, seal)
}

// A file and an embed only the arm64 build holds are in scope and
// fingerprinted.
func TestCensusRebaseProofArm64Fingerprinted(t *testing.T) {
	for name, tc := range map[string]struct{ file, old, new string }{
		"the arm64 embed": {"internal/host/arm64.txt", "arm", "ARM"},
		"the arm64 file":  {"internal/host/arch_arm64.go", `os.ReadFile("/data/arm")`, `os.ReadFile("/data/arm2")`},
	} {
		t.Run(name, func(t *testing.T) {
			root, inv, seal := cleanCensus(t)
			for _, k := range []string{"internal/host/arm64.txt:external", "internal/host/arch_arm64.go:init"} {
				if _, ok := inv.Entries[k]; !ok {
					t.Fatalf("%s is not a census unit", k)
				}
			}
			editFile(t, root, tc.file, tc.old, tc.new)
			if errs := censusDiscrepancies(scopedTree(t, root), inv, seal); len(errs) == 0 {
				t.Fatal("the census passed")
			}
		})
	}
}

// Deleting a root unit, and a whole root package, passes through R0's
// path: removed, approved, the overlay closes the census.
func TestCensusRebaseProofDeletionPassesThroughR0(t *testing.T) {
	root, inv, seal := cleanCensus(t)
	editFile(t, root, "internal/host/host.go", "\treadConfig()\n", "")
	editFile(t, root, "internal/host/host.go", "func readConfig() { os.ReadFile(\"/data/config\") }\n\n", "")
	editFile(t, root, "internal/host/host.go", "\t_ \"fixture/root/internal/initpkg\"\n", "")
	if err := os.RemoveAll(filepath.Join(root, "internal/initpkg")); err != nil {
		t.Fatal(err)
	}
	got := scopedTree(t, root)
	classes := classesOf(classifyRootReads(got, inv, seal))
	for _, k := range []string{readConfigUnit, "internal/initpkg/init.go:varRead", "internal/initpkg"} {
		if classes[k] != censusRemoved {
			t.Fatalf("class of %s = %q (all %v)", k, classes[k], classes)
		}
	}
	p, err := proposeRootReads(got, inv, seal, "drop-config", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.Overlay, "@coverage\tinternal/initpkg\t-\n") || !strings.Contains(p.Overlay, ";absent;basis=") {
		t.Fatalf("overlay:\n%s", p.Overlay)
	}
	after := cloneRootReadInventory(inv)
	if err := loadRootReadInventory(writeOverlay(t, p.Overlay), &after, true); err != nil {
		t.Fatal(err)
	}
	if errs := censusDiscrepancies(got, after, p.Seal); len(errs) != 0 {
		t.Fatalf("after the overlay: %v", errs)
	}
}
