package parity

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/docsite"
)

// The checked-in table, its packages and its page, read by the tests
// below. The console's coverage test (package console) reads the same
// table.
const (
	repoTable    = "../../parity/parity.tsv"
	repoPackages = "../../parity/packages.tsv"
	repoPage     = "../../docs/parity.md"
	repoMain     = "../../main.go"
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

// TestParityCLITopLevel is spec C5: every command main.go dispatches
// starts some row's CLI member, and every CLI member starts with a command
// main.go dispatches, except the __ plumbing words dispatched before the
// switch, which Check holds to shape only.
func TestParityCLITopLevel(t *testing.T) {
	rows, _ := loadRepo(t)
	words, err := docsite.TopLevelCommands(repoMain)
	if err != nil {
		t.Fatal(err)
	}
	if len(words) == 0 {
		t.Fatal("docsite.TopLevelCommands found no commands in main.go")
	}
	dispatched := map[string]bool{}
	for _, w := range words {
		dispatched[w] = true
	}
	first := map[string]bool{}
	for _, r := range rows {
		for _, m := range r.CLI {
			w, _, _ := strings.Cut(m.Text, " ")
			first[w] = true
			if strings.HasPrefix(w, "__") {
				continue
			}
			if !dispatched[w] {
				t.Errorf("parity/parity.tsv:%d: row %s: `%s` is not a command main.go dispatches", r.Line, r.ID, w)
			}
		}
	}
	for _, w := range words {
		if !first[w] {
			t.Errorf("main.go dispatches `%s` but no row's CLI member starts with it: add a row", w)
		}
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
