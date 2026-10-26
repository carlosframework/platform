package provision

// Census removals (claims cleanup R0; Paul's ruling 1 on #280, 2026-10-25):
// a removed unit, a retired frozen declaration and a deleted directory's
// envelope are approvals when the scan proves them absent, since a deletion
// cannot add a read. These tests pin the retired envelope, the generated
// removal rows and what still fails.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeOverlay(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "overlay.tsv")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// @coverage <dir> - retires the envelope of a directory that is gone. It
// is refused while the directory is still in the tree, even holding only
// tests, and a later pin brings the envelope back.
func TestPlan14RetiredEnvelope(t *testing.T) {
	pinned := func() rootReadInventory {
		return rootReadInventory{Entries: map[string]classifiedRootRead{}, Coverage: map[string]string{"internal/gone": strings.Repeat("c", 64), "internal/kept": strings.Repeat("d", 64)}, Fields: ""}
	}
	scan := rootReadScan{Coverage: map[string]string{"internal/kept": strings.Repeat("d", 64)}, Dirs: map[string]bool{".": true, "internal": true, "internal/kept": true}}

	inv := pinned()
	if errs := compareRootReads(scan, inv); len(errs) != 1 || !strings.Contains(errs[0], "stale root source envelope internal/gone") {
		t.Fatalf("before the retirement: %v", errs)
	}
	if err := loadRootReadInventory(writeOverlay(t, "@coverage\tinternal/gone\t-\n"), &inv, true); err != nil {
		t.Fatal(err)
	}
	if errs := compareRootReads(scan, inv); len(errs) != 0 {
		t.Fatalf("retired envelope of a deleted directory: %v", errs)
	}

	// The directory is still there (only tests left, say): refused.
	present := scan
	present.Dirs = map[string]bool{".": true, "internal": true, "internal/kept": true, "internal/gone": true}
	if errs := compareRootReads(present, inv); len(errs) != 1 || errs[0] != "retired root source envelope still present internal/gone" {
		t.Fatalf("retired envelope of a present directory: %v", errs)
	}
	// A scan that walked no directories proves nothing.
	unwalked := scan
	unwalked.Dirs = nil
	if errs := compareRootReads(unwalked, inv); len(errs) != 1 {
		t.Fatalf("retired envelope with no directory list: %v", errs)
	}
	// The directory back with source: changed, and still retired.
	back := present
	back.Coverage = map[string]string{"internal/kept": strings.Repeat("d", 64), "internal/gone": strings.Repeat("e", 64)}
	if errs := compareRootReads(back, inv); len(errs) != 2 {
		t.Fatalf("retired directory back with source: %v", errs)
	}
	// A later pin ends the retirement.
	if err := loadRootReadInventory(writeOverlay(t, "@coverage\tinternal/gone\t"+strings.Repeat("e", 64)+"\n"), &inv, true); err != nil {
		t.Fatal(err)
	}
	if errs := compareRootReads(back, inv); len(errs) != 0 {
		t.Fatalf("re-pinned envelope: %v", errs)
	}

	for name, tc := range map[string]struct {
		body  string
		delta bool
	}{
		"in the base":          {"@coverage\tinternal/gone\t-\n", false},
		"of an unpinned dir":   {"@coverage\tinternal/never\t-\n", true},
		"twice in one overlay": {"@coverage\tinternal/gone\t-\n@coverage\tinternal/gone\t-\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			inv := pinned()
			if err := loadRootReadInventory(writeOverlay(t, tc.body), &inv, tc.delta); err == nil {
				t.Fatal("retirement loaded")
			}
		})
	}
}

// deletePackage edits the fixture scan as deleting internal/a would: both
// units, their declarations, the envelope and the directory are gone.
func deletePackage(got *rootReadScan) {
	got.Entries = nil
	got.Declarations = map[string]string{}
	got.Coverage = map[string]string{}
	got.Dirs = map[string]bool{".": true, "internal": true}
}

func classesOf(cs []censusChange) map[string]string {
	out := map[string]string{}
	for _, c := range cs {
		out[c.Key] = c.Class
	}
	return out
}

// A unit gone from the tree is removed; a unit still declared that reads
// nothing now is quiet, as is a directory that lost its source but is
// still there. Both get rows (Paul's ruling on #280, 2026-10-26): the quiet
// unit is retired while it reads nothing, the directory's envelope leaves.
func TestCensusClassifiesRemovedAndQuiet(t *testing.T) {
	got, inv, seal := proposeFixture(t)
	deletePackage(&got)
	want := map[string]string{"internal/a/a.go:Wake": censusRemoved, "internal/a/b.go:Route": censusRemoved, "internal/a": censusRemoved}
	if classes := classesOf(classifyRootReads(got, inv, seal)); len(classes) != len(want) {
		t.Fatalf("classes = %v, want %v", classes, want)
	} else {
		for k, v := range want {
			if classes[k] != v {
				t.Errorf("class of %s = %q, want %q", k, classes[k], v)
			}
		}
	}
	if censusNewDisposition(censusRemoved) || !censusNewDisposition(censusQuiet) {
		t.Fatal("removed keeps its disposition; quiet gets a new one")
	}

	quiet, inv, seal := proposeFixture(t)
	quiet.Entries = quiet.Entries[1:]
	quiet.Declarations["internal/a/a.go:Wake"] = strings.Repeat("7", 64)
	delete(quiet.Coverage, "internal/a")
	classes := classesOf(classifyRootReads(quiet, inv, seal))
	if classes["internal/a/a.go:Wake"] != censusQuiet || classes["internal/a"] != censusQuiet {
		t.Fatalf("still declared, or a directory still there: %v", classes)
	}
	if _, err := proposeRootReads(quiet, inv, seal, "x", nil); err == nil || !strings.Contains(err.Error(), "no claim") {
		t.Fatalf("quiet with no claim: %v", err)
	}
	p, err := proposeRootReads(quiet, inv, seal, "x", map[string]string{"internal/a/a.go:Wake": "reads nothing now"})
	if err != nil {
		t.Fatal(err)
	}
	after := cloneRootReadInventory(inv)
	if err := loadRootReadInventory(writeOverlay(t, p.Overlay), &after, true); err != nil {
		t.Fatal(err)
	}
	if errs := censusDiscrepancies(quiet, after, p.Seal); len(errs) != 0 {
		t.Fatalf("after the proposal: %v\n%s", errs, p.Overlay)
	}
}

// Deleting a package is the whole job: the overlay census-propose writes
// loads, leaves the census clean under the same seal, names the ruling on
// every removal and retires the envelope, and the card lists each removed
// unit with its disposition for the reviewer.
func TestCensusProposalRetiresADeletedPackage(t *testing.T) {
	got, inv, seal := proposeFixture(t)
	deletePackage(&got)
	if len(censusDiscrepancies(got, inv, seal)) == 0 {
		t.Fatal("the deletion made no discrepancy")
	}
	p, err := proposeRootReads(got, inv, seal, "drop-a", map[string]string{"internal/a/a.go:Wake": "deleted with internal/a; the wake moved nowhere"})
	if err != nil {
		t.Fatal(err)
	}
	after := cloneRootReadInventory(inv)
	if err := loadRootReadInventory(writeOverlay(t, p.Overlay), &after, true); err != nil {
		t.Fatalf("%v\n%s", err, p.Overlay)
	}
	if errs := censusDiscrepancies(got, after, p.Seal); len(errs) != 0 {
		t.Fatalf("after the proposal: %v\n%s", errs, p.Overlay)
	}
	if p.Seal != seal {
		t.Errorf("a deletion moved the seal: %s -> %s", seal, p.Seal)
	}
	for _, line := range []string{
		"@remove\tinternal/a/a.go\tWake",
		"@removed\tinternal/a/a.go\tWake\tH3\tcensus-ruling-drop-a;absent;basis=deleted with internal/a; the wake moved nowhere",
		"@remove\tinternal/a/b.go\tRoute",
		"@coverage\tinternal/a\t-",
	} {
		if !strings.Contains(p.Overlay, line+"\n") {
			t.Errorf("overlay lacks %q:\n%s", line, p.Overlay)
		}
	}
	// Route was never frozen: its row goes, and no @removed is written.
	if strings.Contains(p.Overlay, "@removed\tinternal/a/b.go") {
		t.Errorf("an unfrozen unit got a frozen removal:\n%s", p.Overlay)
	}
	for _, want := range []string{"internal/a/a.go", "Wake", "internal/a/b.go", "Route", "accepted-legacy;rev3=J1;basis=root-route", "root-route", "Envelopes retired: `internal/a`", censusRemovalQuestion, "deleted with internal/a"} {
		if !strings.Contains(p.Card, want) {
			t.Errorf("card lacks %q:\n%s", want, p.Card)
		}
	}
	if !strings.Contains(p.Card, "nothing goes to the census owner") {
		t.Errorf("card:\n%s", p.Card)
	}
}

// A deletion beside a changed or new read: census-propose writes both, and
// the card lists the new disposition for the reviewer.
func TestCensusProposalWritesADeletionBesideAChangedRead(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*rootReadScan)
		key  string
	}{
		"a new kind of read in a surviving unit": {func(g *rootReadScan) {
			g.Entries = g.Entries[:1]
			delete(g.Declarations, "internal/a/b.go:Route")
			change(g, "internal/a/a.go:Wake", "registry:Host@10,registry:DBPath@20,file:Open@30", strings.Repeat("8", 64))
		}, "internal/a/a.go:Wake"},
		"the deleted unit's name back in another file": {func(g *rootReadScan) {
			deletePackage(g)
			g.Entries = []rootReadEntry{{File: "internal/z/b.go", Unit: "Route", Kinds: "registry:Host@5", Digest: strings.Repeat("2", 64)}}
			g.Declarations["internal/z/b.go:Route"] = strings.Repeat("2", 64)
			g.Coverage["internal/z"] = strings.Repeat("f", 64)
			g.Dirs["internal/z"] = true
		}, "internal/z/b.go:Route"},
	} {
		t.Run(name, func(t *testing.T) {
			got, inv, seal := proposeFixture(t)
			tc.edit(&got)
			p, err := proposeRootReads(got, inv, seal, "x", map[string]string{tc.key: "a claim"})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(p.Card, "New dispositions") || !strings.Contains(p.Card, tc.key) {
				t.Fatalf("card:\n%s", p.Card)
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

// A generated removal holds only while the unit stays gone. Unlike the H3
// census-ruling retirement (zddr3), it does not tolerate the declaration
// coming back with no read; back with a read is unclassified; the
// directory back fails its retired envelope.
func TestCensusAbsentRemovalNeedsAbsence(t *testing.T) {
	got, inv, seal := proposeFixture(t)
	deletePackage(&got)
	p, err := proposeRootReads(got, inv, seal, "drop-a", nil)
	if err != nil {
		t.Fatal(err)
	}
	after := cloneRootReadInventory(inv)
	if err := loadRootReadInventory(writeOverlay(t, p.Overlay), &after, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.Overlay, "census-ruling-drop-a;absent;basis=deleted: declaration and sites absent from the tree") {
		t.Errorf("default removal basis:\n%s", p.Overlay)
	}
	for name, edit := range map[string]func(*rootReadScan){
		"declared again, no read": func(g *rootReadScan) {
			g.Declarations["internal/a/a.go:Wake"] = strings.Repeat("9", 64)
			g.Dirs["internal/a"] = true
			g.Coverage["internal/a"] = strings.Repeat("9", 64)
		},
		"declared again, reading": func(g *rootReadScan) {
			g.Declarations["internal/a/b.go:Route"] = strings.Repeat("2", 64)
			g.Entries = []rootReadEntry{{File: "internal/a/b.go", Unit: "Route", Kinds: "registry:Host@5", Digest: strings.Repeat("2", 64)}}
		},
		"the directory back, tests only": func(g *rootReadScan) {
			g.Dirs["internal/a"] = true
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := got
			g.Declarations, g.Coverage, g.Dirs = cloneMap(got.Declarations), cloneMap(got.Coverage), cloneMap(got.Dirs)
			edit(&g)
			if errs := censusDiscrepancies(g, after, p.Seal); len(errs) == 0 {
				t.Fatal("accepted")
			}
		})
	}
	// The removal's own check, apart from the envelope: a frozen absent
	// removal refuses a quiet declaration that H3's retirement would pass.
	key := "internal/a/a.go:Wake"
	quiet := rootReadScan{Declarations: map[string]string{key: strings.Repeat("9", 64)}}
	if errs := checkRootReadDeclarations(quiet, after); len(errs) != 1 || errs[0] != "removed legacy declaration still present "+key {
		t.Fatalf("absent removal with the declaration back: %v", errs)
	}
	h3 := cloneRootReadInventory(after)
	h3.Removed[key] = "H3;census-ruling-drop-a: still declared, and reads nothing now"
	if errs := checkRootReadDeclarations(quiet, h3); len(errs) != 0 {
		t.Fatalf("the H3 retirement changed: %v", errs)
	}
	for removal, want := range map[string]bool{
		"H3;census-ruling-drop-a;absent;basis=x": true,
		"C,J4;census-ruling-drop-a;absent":       true,
		"H3;census-ruling-drop-a: absent":        false,
		"H3;drop-a;absent;basis=x":               false,
		"H3;census-ruling-drop-a;absentee":       false,
	} {
		if rootReadAbsentRemoval(removal) != want {
			t.Errorf("rootReadAbsentRemoval(%q) = %v, want %v", removal, !want, want)
		}
	}
}

// J4 (TestPlan14RootInputInventoryCoverage) sees only the overlays up to
// activation-tools, so a later removal is a retirement: the full chain no
// longer carries the row and the tree no longer declares the unit. A
// family whose every row is retired may lose its witnesses in the same
// change; a witness may not go while a surviving row of its family names
// it; a surviving row with no production caller still fails.
func TestPlan14J4RetiresAFamily(t *testing.T) {
	row := func(file, unit, task string) classifiedRootRead {
		return classifiedRootRead{rootReadEntry: rootReadEntry{File: file, Unit: unit}, Class: "authority", Task: task}
	}
	a1, a2, b := row("internal/x/a.go", "One", "A,J4"), row("internal/x/a.go", "Two", "A,J4"), row("internal/y/b.go", "Keep", "B,J4")
	key := func(e classifiedRootRead) string { return e.File + ":" + e.Unit }
	inv := rootReadInventory{Entries: map[string]classifiedRootRead{key(a1): a1, key(a2): a2, key(b): b}}
	callers := map[string]string{key(b): "main.go:main"}
	// Every witness but family A's is in the tree.
	tests := map[string]bool{}
	for name, f := range inputFamilies {
		if name == "A" {
			continue
		}
		for _, w := range []string{f.Hostile, f.Rename, f.Erasure, f.Retry, f.Positive} {
			tests[w] = true
		}
	}
	for _, w := range []string{inputFamilies["A"].Hostile, inputFamilies["A"].Rename, inputFamilies["A"].Erasure, inputFamilies["A"].Retry, inputFamilies["A"].Positive} {
		delete(tests, w)
	}
	check := func(full rootReadInventory, declared map[string]bool, exemptions map[string]inputExemption) []string {
		retired := func(k string) bool { return inputRetired(full, declared[k], k) }
		var failures []string
		for _, e := range inputSurviving(inv, retired) {
			failures = append(failures, checkInputRow(e, callers, tests)...)
		}
		live, liveErrs := inputLiveFamilies(full, func(k string) bool { return declared[k] })
		failures = append(failures, liveErrs...)
		failures = append(failures, checkInputLiveWitnesses(live, tests)...)
		return append(failures, checkInputRetiredExemptions(exemptions, retired)...)
	}
	carried := func(rows ...classifiedRootRead) rootReadInventory {
		full := rootReadInventory{Entries: map[string]classifiedRootRead{}}
		for _, e := range rows {
			full.Entries[key(e)] = e
		}
		return full
	}

	// Family A retired whole, its witnesses gone with it.
	if errs := check(carried(b), map[string]bool{key(b): true}, nil); len(errs) != 0 {
		t.Fatalf("a retired family: %v", errs)
	}
	// One A row survives: its family's witnesses must stay.
	errs := check(carried(a2, b), map[string]bool{key(a2): true, key(b): true}, nil)
	if !containsPrefix(errs, "family A missing") {
		t.Fatalf("a surviving row's witnesses dropped: %v", errs)
	}
	// A surviving row with no production caller still fails.
	if !containsPrefix(errs, key(a2)+": no production caller") {
		t.Fatalf("a callerless surviving row: %v", errs)
	}
	// Removed from the chain but still declared: not retired, still checked.
	if errs := check(carried(b), map[string]bool{key(a1): true, key(b): true}, nil); !containsPrefix(errs, key(a1)+": no production caller") {
		t.Fatalf("a still-declared row escaped J4: %v", errs)
	}
	// A row only a later overlay added (outside J4's inventory) still names
	// family A and is still declared: A's witnesses stay required (Astra
	// review of R0, P1; servingPriorBinding in roster-binding is one).
	later := row("internal/z/later.go", "Bind", "A,J4")
	if errs := check(carried(b, later), map[string]bool{key(b): true, key(later): true}, nil); !containsPrefix(errs, "family A missing") {
		t.Fatalf("a later-only surviving row lost its witnesses: %v", errs)
	}
	// A tag J4 does not know beside a family it does: the census accepts
	// the row for its one recognized owner, so J4 fails on the tag and
	// still keeps A's witnesses (Astra review of R0, round 2).
	mixed := row("internal/z/later.go", "Mixed", "A,J4,unknown")
	errs = check(carried(b, mixed), map[string]bool{key(b): true, key(mixed): true}, nil)
	if !containsPrefix(errs, key(mixed)+": unknown family") || !containsPrefix(errs, "family A missing") {
		t.Fatalf("a later-only row with an unknown tag: %v", errs)
	}
	// Deleted too, it no longer holds them.
	if errs := check(carried(b, later), map[string]bool{key(b): true}, nil); len(errs) != 0 {
		t.Fatalf("a deleted later-only row: %v", errs)
	}
	// Only J4's scope counts: a later row of E4 and J tags alone names no family.
	scoped := row("internal/z/later.go", "Grant", "E4,J4")
	if live, errs := inputLiveFamilies(carried(scoped), func(string) bool { return true }); len(live) != 0 || len(errs) != 0 {
		t.Fatalf("an out-of-scope row named families: %v %v", live, errs)
	}
	// An exemption for a retired unit is stale: delete it with the unit.
	if errs := check(carried(b), map[string]bool{key(b): true}, map[string]inputExemption{key(a1): {Ruling: "x"}}); len(errs) != 1 || !strings.Contains(errs[0], "retired") {
		t.Fatalf("a retired unit's exemption: %v", errs)
	}
}

func containsPrefix(errs []string, prefix string) bool {
	for _, e := range errs {
		if strings.HasPrefix(e, prefix) {
			return true
		}
	}
	return false
}

// inputDeclared answers from the source as the census names declarations.
func TestPlan14J4DeclaredMatchesTheCensus(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "internal/x"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := "package x\n\nimport \"os\"\n\ntype T struct{}\n\nfunc (t *T) M() {}\n\nfunc F() { os.Exit(0) }\n\nvar (\n\ta = 1\n)\n\nconst c = 2\n"
	if err := os.WriteFile(filepath.Join(root, "internal/x/x.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "internal/x/run.sh"), []byte("true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	declared := inputDeclared(root)
	for k, want := range map[string]bool{
		"internal/x/x.go:type T": true, "internal/x/x.go:T.M": true, "internal/x/x.go:F": true,
		"internal/x/x.go:var#1": true, "internal/x/x.go:const c": true, "internal/x/run.sh:external": true,
		"internal/x/x.go:G": false, "internal/x/gone.go:F": false, "internal/x/gone.sh:external": false,
	} {
		got, err := declared(k)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("declared(%s) = %v, want %v", k, got, want)
		}
	}
}
