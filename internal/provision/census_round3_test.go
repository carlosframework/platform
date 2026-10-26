package provision

// Astra round 3 on C2 and Paul's ruling on #280 (2026-10-26): every file
// infra installs or a root unit runs is fingerprinted whatever its
// extension; cgo is refused, not half covered; a deletion's absence holds
// outside scope too; and census-propose writes a row for every class, for
// the independent reviewer to approve or reject.

import (
	"strings"
	"testing"
)

// execFiles adds an infra module that installs an extensionless script and
// a unit that runs it as root, as infra/modules/scanner-host does.
func execFiles() map[string]string {
	return map[string]string{
		"infra/modules/scan/main.tf":                "locals {\n  selftest = base64encode(file(\"${path.module}/files/selftest\"))\n}\n",
		"infra/modules/scan/files/selftest":         "#!/bin/sh\nclamdscan --ping 1 || exit 1\n",
		"infra/modules/scan/files/selftest.service": "[Service]\nType=oneshot\nExecStart=/usr/local/sbin/selftest\n",
		"infra/modules/scan/README.md":              "notes\n",
	}
}

// The P1's mutation proof: the extensionless script root runs is a census
// unit, the guard sees every execution input fingerprinted, and editing
// the script fails the census.
func TestCensusRootExecutedScriptIsFingerprinted(t *testing.T) {
	root := scopeTree(t)
	writeTree(t, root, execFiles())
	inv, seal := inventoryOf(scopedTree(t, root))
	got := scopedTree(t, root)
	if !rootReadScanned(got, "infra/modules/scan/files/selftest:external") {
		t.Fatal("the extensionless script root runs is not a census unit")
	}
	if rootReadScanned(got, "infra/modules/scan/README.md:external") {
		t.Fatal("infra documentation became a census unit")
	}
	if errs, err := checkRootExecInputs(root, got); err != nil || len(errs) != 0 {
		t.Fatalf("guard: %v %v", errs, err)
	}
	editFile(t, root, "infra/modules/scan/files/selftest", "clamdscan --ping 1 || exit 1", "exit 0")
	if errs := censusDiscrepancies(scopedTree(t, root), inv, seal); !containsPrefix(errs, "changed root read infra/modules/scan/files/selftest:external") {
		t.Fatalf("an edit to the script root runs: %v", errs)
	}
	// The guard fails when a file terraform installs, or a unit runs, has
	// no fingerprint.
	unprinted := got
	unprinted.Entries = nil
	for _, e := range got.Entries {
		if e.File != "infra/modules/scan/files/selftest" {
			unprinted.Entries = append(unprinted.Entries, e)
		}
	}
	errs, err := checkRootExecInputs(root, unprinted)
	if err != nil {
		t.Fatal(err)
	}
	if !containsPrefix(errs, "infra/modules/scan/main.tf installs infra/modules/scan/files/selftest") || !containsPrefix(errs, "infra/modules/scan/files/selftest.service runs infra/modules/scan/files/selftest") {
		t.Fatalf("guard on an unprinted script: %v", errs)
	}
}

// cgo is refused: no package of the root binary may hold cgo files on a
// linux build with cgo on, since the census scans the build with it off.
func TestCensusCgoIsRefused(t *testing.T) {
	root := scopeTree(t)
	if errs, err := checkRootNoCgo(root); err != nil || len(errs) != 0 {
		t.Fatalf("a module with no cgo: %v %v", errs, err)
	}
	writeTree(t, root, map[string]string{"internal/host/c_linux.go": "package host\n\n// #include <stdlib.h>\nimport \"C\"\n\nfunc cRead() { C.free(nil) }\n"})
	errs, err := checkRootNoCgo(root)
	if err != nil {
		t.Fatal(err)
	}
	if !containsPrefix(errs, "internal/host holds cgo files") {
		t.Fatalf("a cgo file in a root package: %v", errs)
	}
}

// An R0 deletion's absence holds against declarations outside scope too:
// a removed unit back in a file only darwin builds fails. A left removal
// stays scope-only.
func TestCensusAbsentRemovalHoldsOutsideScope(t *testing.T) {
	root := scopeTree(t)
	const unit = "internal/host/history.go:readHistory"
	inv, seal := inventoryOf(scopedTree(t, root), unit)
	original := scopeFiles()["internal/host/history.go"]
	if err := removeFile(root, "internal/host/history.go"); err != nil {
		t.Fatal(err)
	}
	got := scopedTree(t, root)
	if classes := classesOf(classifyRootReads(got, inv, seal)); classes[unit] != censusRemoved {
		t.Fatalf("classes %v", classes)
	}
	p, err := proposeRootReads(got, inv, seal, "drop-history", nil)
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
	writeTree(t, root, map[string]string{"internal/host/history.go": "//go:build darwin\n\n" + original})
	back := scopedTree(t, root)
	if !back.Outside[unit] {
		t.Fatalf("%s is not declared outside scope", unit)
	}
	if errs := censusDiscrepancies(back, after, p.Seal); !containsPrefix(errs, "removed legacy declaration still present "+unit) {
		t.Fatalf("a deleted unit back outside scope: %v", errs)
	}
}

// Paul's ruling (2026-10-26): census-propose writes a row for every class.
// A new kind of read keeps its disposition with the claim; a new unit is
// frozen accepted-legacy; a unit still declared that reads nothing is
// retired while it reads nothing; a changed registry schema is re-pinned.
// Each closes the census, and the card lists it for the reviewer.
func TestCensusProposalWritesEveryClass(t *testing.T) {
	for name, tc := range map[string]struct {
		edit  func(*rootReadScan)
		key   string
		class string
		row   string
	}{
		"a new kind of read": {
			edit: func(g *rootReadScan) {
				change(g, "internal/a/b.go:Route", "registry:Host@5,file:Open@9", strings.Repeat("4", 64))
			},
			key:   "internal/a/b.go:Route",
			class: censusReads,
			row:   "internal/a/b.go\tRoute\tauthority\tE4\troot-route;rev3=census-ruling-x;basis=a claim\tregistry:Host@5,file:Open@9\t",
		},
		"a new unit": {
			edit: func(g *rootReadScan) {
				g.Entries = append(g.Entries, rootReadEntry{File: "internal/a/c.go", Unit: "New", Kinds: "file:Open@1", Digest: strings.Repeat("5", 64)})
				g.Declarations["internal/a/c.go:New"] = strings.Repeat("5", 64)
			},
			key:   "internal/a/c.go:New",
			class: censusNew,
			row:   "@legacy\t",
		},
		"a unit that reads nothing now": {
			edit: func(g *rootReadScan) {
				g.Entries = g.Entries[1:]
				g.Declarations["internal/a/a.go:Wake"] = strings.Repeat("7", 64)
			},
			key:   "internal/a/a.go:Wake",
			class: censusQuiet,
			row:   "@removed\tinternal/a/a.go\tWake\tH3\tcensus-ruling-x;basis=a claim",
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, inv, seal := proposeFixture(t)
			tc.edit(&got)
			if classes := classesOf(classifyRootReads(got, inv, seal)); classes[tc.key] != tc.class {
				t.Fatalf("classes %v", classes)
			}
			p, err := proposeRootReads(got, inv, seal, "x", map[string]string{tc.key: "a claim"})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(p.Overlay, tc.row) {
				t.Fatalf("overlay lacks %q:\n%s", tc.row, p.Overlay)
			}
			if !strings.Contains(p.Card, tc.key) || !strings.Contains(p.Card, "New dispositions") {
				t.Fatalf("card:\n%s", p.Card)
			}
			after := cloneRootReadInventory(inv)
			if err := loadRootReadInventory(writeOverlay(t, p.Overlay), &after, true); err != nil {
				t.Fatal(err)
			}
			if errs := censusDiscrepancies(got, after, p.Seal); len(errs) != 0 {
				t.Fatalf("after the overlay: %v\n%s", errs, p.Overlay)
			}
		})
	}
	// The registry schema: re-pinned.
	got, inv, seal := proposeFixture(t)
	got.Fields = []string{"Host", "Socket"}
	p, err := proposeRootReads(got, inv, seal, "x", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.Overlay, "@fields\tHost,Socket\n") {
		t.Fatalf("overlay:\n%s", p.Overlay)
	}
	// A new unit still needs its claim.
	got, inv, seal = proposeFixture(t)
	got.Entries = append(got.Entries, rootReadEntry{File: "internal/a/c.go", Unit: "New", Kinds: "file:Open@1", Digest: strings.Repeat("5", 64)})
	got.Declarations["internal/a/c.go:New"] = strings.Repeat("5", 64)
	if _, err := proposeRootReads(got, inv, seal, "x", nil); err == nil || !strings.Contains(err.Error(), "no claim") {
		t.Fatalf("a new unit with no claim: %v", err)
	}
}
