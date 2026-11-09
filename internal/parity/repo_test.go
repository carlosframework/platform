package parity

import (
	"bytes"
	"os"
	"testing"
)

// The checked-in table, its packages and its page, read by the tests
// below. The console's coverage test (package console) reads the same
// table.
const (
	repoTable    = "../../parity/parity.tsv"
	repoPackages = "../../parity/packages.tsv"
	repoPage     = "../../docs/parity.md"
	repoCLI      = "../../parity/cli.tsv" // the command tree's projection
)

func loadRepo(t *testing.T) ([]Row, []Package) {
	t.Helper()
	rows, err := Load(repoTable)
	if err != nil {
		t.Fatal(err)
	}
	pkgs, err := LoadPackages(repoPackages)
	if err != nil {
		t.Fatal(err)
	}
	return rows, pkgs
}

// TestParityTableIsValid applies the structural rules (spec C1 to C4) to
// the real table.
func TestParityTableIsValid(t *testing.T) {
	rows, pkgs := loadRepo(t)
	for _, p := range Check(rows, pkgs) {
		t.Error(p)
	}
	customer := 0
	for _, r := range rows {
		if r.Status.Customer() {
			customer++
		}
	}
	if customer < 100 {
		t.Errorf("the table has %d customer rows, want at least 100; was it truncated?", customer)
	}
}

func loadRepoCLI(t *testing.T) []CLIEntry {
	t.Helper()
	es, err := LoadCLI(repoCLI)
	if err != nil {
		t.Fatal(err)
	}
	if len(es) < 100 {
		t.Fatalf("parity/cli.tsv lists %d commands, want at least 100; run make parity-doc", len(es))
	}
	return es
}

// TestParityCLIPaths is registry spec D2 and D3: every command the binary
// runs (parity/cli.tsv, internal ones aside) is some row's CLI member,
// every CLI member is a command it runs, and flags in qualifiers are
// flags the command declares.
func TestParityCLIPaths(t *testing.T) {
	rows, _ := loadRepo(t)
	for _, p := range CheckCLIPaths(rows, loadRepoCLI(t)) {
		t.Error(p)
	}
}

// TestParityCLIAudience is registry spec D5: customer commands are in a
// customer row, operator, box-local and internal ones only in outside
// rows.
func TestParityCLIAudience(t *testing.T) {
	rows, _ := loadRepo(t)
	for _, p := range CheckCLIAudience(rows, loadRepoCLI(t)) {
		t.Error(p)
	}
}

// TestParityMCPColumn is registry spec D4: each row's mcp column is the
// tools of its CLI members.
func TestParityMCPColumn(t *testing.T) {
	rows, _ := loadRepo(t)
	for _, p := range CheckMCPColumn(rows, loadRepoCLI(t)) {
		t.Error(p)
	}
}

// TestParityPageIsCurrent is spec C6's stale check: docs/parity.md is
// exactly what make parity-doc writes from the table.
func TestParityPageIsCurrent(t *testing.T) {
	rows, pkgs := loadRepo(t)
	got, err := os.ReadFile(repoPage)
	if err != nil {
		t.Fatalf("%v: run make parity-doc", err)
	}
	if !bytes.Equal(got, Render(rows, pkgs)) {
		t.Error("docs/parity.md is stale: run make parity-doc")
	}
}

// TestParityPackagesFiled holds every work package to an amadan
// discussion: a package with no discussion number is work nobody can
// pick up.
func TestParityPackagesFiled(t *testing.T) {
	_, pkgs := loadRepo(t)
	if len(pkgs) == 0 {
		t.Fatal("parity/packages.tsv lists no packages")
	}
	for _, p := range pkgs {
		if p.Discussion == 0 {
			t.Errorf("parity/packages.tsv:%d: package %s has no discussion number: file it with amadan discuss new and record the number", p.Line, p.ID)
		}
	}
}
