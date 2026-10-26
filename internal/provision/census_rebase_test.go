package provision

// The census re-base (C2; Paul's ruling 2 on #280, 2026-10-25): the
// 117-overlay chain is archived (testdata/archive) behind one new base,
// census-base.tsv. The base is the archived chain's effective inventory
// narrowed to code root runs, every row and freeze carried over unchanged.
// Envelopes are pinned afresh, since they now hash reached declarations
// rather than whole directories (rootReadScope).

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestCensusRebaseCarriesDispositions is the re-base's own check: every
// row and every frozen declaration in the base is the archived chain's,
// byte for byte; the base removes nothing and retires nothing; the
// registry schema is the archive's; and the base's seal is the one the
// chain starts from.
func TestCensusRebaseCarriesDispositions(t *testing.T) {
	root := censusRoot(t)
	archived, _ := rootReadArchivedChain(t, root)
	base := rootReadInventory{Entries: map[string]classifiedRootRead{}, Coverage: map[string]string{}}
	if err := loadRootReadInventory(filepath.Join(root, rootReadBase), &base, false); err != nil {
		t.Fatal(err)
	}
	scope, err := readRebaseScope(filepath.Join(root, rootReadBaseScope))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range checkRebaseMembership(archived, base, scope) {
		t.Error(e)
	}
	if len(base.Removed) != 0 || len(base.Retired) != 0 {
		t.Errorf("the base removes or retires: %v %v", base.Removed, base.Retired)
	}
	if base.Fields != archived.Fields {
		t.Error("the base's registry schema is not the archive's")
	}
	if got := rootReadLegacySeal(base); got != rootReadBaseSeal {
		t.Errorf("base seal %s, want %s", got, rootReadBaseSeal)
	}
	t.Logf("base: %d units, %d frozen, %d envelopes; archived: %d units, %d frozen, %d envelopes", len(base.Entries), len(base.Frozen), len(base.Coverage), len(archived.Entries), len(archived.Frozen), len(archived.Coverage))
}

// rootReadBaseScope lists the files in the census's scope when the base
// was written: the fixed scope the base's membership is checked against.
const rootReadBaseScope = "internal/provision/testdata/census-base-scope.txt"

func readRebaseScope(path string) (map[string]bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	scope := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			scope[line] = true
		}
	}
	return scope, nil
}

// checkRebaseMembership is the base's exact membership (Astra round 3 on
// C2): every archived row of a file in the fixed scope is in the base,
// byte for byte, and nothing else is; the same for live freezes.
func checkRebaseMembership(archived, base rootReadInventory, scope map[string]bool) []string {
	var errs []string
	for key, a := range archived.Entries {
		if !scope[a.File] {
			continue
		}
		if e, ok := base.Entries[key]; !ok {
			errs = append(errs, "archived row "+key+" is in scope but not in the base")
		} else if e != a {
			errs = append(errs, "base row "+key+" is not the archived chain's")
		}
	}
	for key, e := range base.Entries {
		if a, ok := archived.Entries[key]; !ok || a != e || !scope[e.File] {
			errs = append(errs, "base row "+key+" is not an archived row in scope")
		}
	}
	for key, f := range archived.Frozen {
		if !scope[f.File] || archived.Removed[key] != "" {
			continue
		}
		if b, ok := base.Frozen[key]; !ok || b != f {
			errs = append(errs, "archived freeze "+key+" is in scope but not in the base")
		}
	}
	for key, f := range base.Frozen {
		if a, ok := archived.Frozen[key]; !ok || a != f || archived.Removed[key] != "" || !scope[f.File] {
			errs = append(errs, "base freeze "+key+" is not a live archived freeze in scope")
		}
	}
	sort.Strings(errs)
	return errs
}

// Deleting a row with no read sites, which nothing else would miss, fails
// the membership check.
func TestCensusRebaseMembershipCatchesAMissingRow(t *testing.T) {
	root := censusRoot(t)
	archived, _ := rootReadArchivedChain(t, root)
	base := rootReadInventory{Entries: map[string]classifiedRootRead{}, Coverage: map[string]string{}}
	if err := loadRootReadInventory(filepath.Join(root, rootReadBase), &base, false); err != nil {
		t.Fatal(err)
	}
	scope, err := readRebaseScope(filepath.Join(root, rootReadBaseScope))
	if err != nil {
		t.Fatal(err)
	}
	victim := ""
	for key, e := range base.Entries {
		if e.Kinds == "" && base.Frozen[key].File == "" && (victim == "" || key < victim) {
			victim = key
		}
	}
	if victim == "" {
		t.Fatal("no row without sites to delete")
	}
	delete(base.Entries, victim)
	if errs := checkRebaseMembership(archived, base, scope); !containsPrefix(errs, "archived row "+victim+" is in scope but not in the base") {
		t.Fatalf("a deleted row %s: %v", victim, errs)
	}
}

// TestCensusRebaseWrite writes the base from the archived chain and the
// tree as it is (CARLOS_CENSUS_REBASE=1). It refuses unless the archived
// chain is clean against the whole tree and the new chain has no
// overlays yet, so it cannot drop an overlay written on the new base.
func TestCensusRebaseWrite(t *testing.T) {
	if os.Getenv("CARLOS_CENSUS_REBASE") == "" {
		t.Skip("run with CARLOS_CENSUS_REBASE=1 to write the census base")
	}
	root := censusRoot(t)
	if links, err := readRootReadChainManifest(filepath.Join(root, rootReadChainManifest)); err != nil || len(links) != 0 {
		t.Fatalf("the new chain has overlays (%v, %v): the base is not regenerated under them", links, err)
	}
	archived, seal := rootReadArchivedChain(t, root)
	raw, err := rootReadProduction(root)
	if err != nil {
		t.Fatal(err)
	}
	if errs := censusDiscrepancies(raw, archived, seal); len(errs) != 0 {
		t.Fatalf("the archived chain is not clean; land its overlays first:\n%s", strings.Join(errs, "\n"))
	}
	scoped, err := rootReadScoped(root)
	if err != nil {
		t.Fatal(err)
	}
	text, err := rootReadRebase(archived, scoped)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, rootReadBase), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	files := map[string]bool{}
	for key := range scoped.Declarations {
		file, _, _ := strings.Cut(key, ":")
		files[file] = true
	}
	var list []string
	for f := range files {
		list = append(list, f)
	}
	sort.Strings(list)
	scopeText := "# The files in the census's scope when census-base.tsv was written (TestCensusRebaseWrite).\n" + strings.Join(list, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(root, rootReadBaseScope), []byte(scopeText), 0o644); err != nil {
		t.Fatal(err)
	}
	base := rootReadInventory{Entries: map[string]classifiedRootRead{}, Coverage: map[string]string{}}
	if err := loadRootReadInventory(filepath.Join(root, rootReadBase), &base, false); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("census base written: %d units, %d frozen, %d envelopes; seal %s\n", len(base.Entries), len(base.Frozen), len(base.Coverage), rootReadLegacySeal(base))
}

// rootReadRebase is the base: the archived rows and live freezes of every
// unit in scope, the archived registry schema, and the scoped envelopes.
func rootReadRebase(archived rootReadInventory, scoped rootReadScan) (string, error) {
	inScope := func(key string) bool {
		_, ok := scoped.Declarations[key]
		return ok
	}
	row := func(e classifiedRootRead) string {
		return strings.Join([]string{e.File, e.Unit, e.Class, e.Task, e.Basis, e.Kinds, e.Digest}, "\t")
	}
	var legacy, rows, cover []string
	for key, f := range archived.Frozen {
		if archived.Removed[key] == "" && inScope(key) {
			legacy = append(legacy, "@legacy\t"+rootReadLegacyFingerprint(f)+"\t"+row(f))
		}
	}
	for key, e := range archived.Entries {
		if inScope(key) {
			rows = append(rows, row(e))
		}
	}
	// A unit in scope with no archived row (a file the old scanner never
	// took, such as an extensionless script infra installs) is not carried:
	// it is a new unit, written by the first overlay on the base.
	for dir, hash := range scoped.Coverage {
		cover = append(cover, "@coverage\t"+dir+"\t"+hash)
	}
	sort.Strings(legacy)
	sort.Strings(rows)
	sort.Strings(cover)
	header := []string{
		"# The root-read census base (C2, Paul's ruling 2 on #280, 2026-10-25): the archived chain's",
		"# effective inventory (testdata/archive) narrowed to code root runs. Rows and frozen",
		"# declarations are carried over unchanged; envelopes hash the reached declarations of each",
		"# directory. Written by TestCensusRebaseWrite; checked by TestCensusRebaseCarriesDispositions.",
	}
	lines := append(append(append(append(header, legacy...), rows...), cover...), "@fields\t"+archived.Fields)
	return strings.Join(lines, "\n") + "\n", nil
}
