package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/plans"
)

const (
	catalogPath = "../../internal/plans/testdata/example-catalog.json"
	bookPath    = "../../internal/plans/testdata/example-pricebook.json"
)

func TestRunWritesExport(t *testing.T) {
	out := filepath.Join(t.TempDir(), "public.json")
	if err := run([]string{"-catalog", catalogPath, "-book", bookPath, "-o", out}, new(bytes.Buffer)); err != nil {
		t.Fatal(err)
	}
	cat, err := plans.LoadCatalog(catalogPath)
	if err != nil {
		t.Fatal(err)
	}
	book, err := plans.LoadPriceBook(bookPath, cat)
	if err != nil {
		t.Fatal(err)
	}
	want, err := plans.PublicExport(cat, book)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Error("written export differs from PublicExport")
	}
	if !bytes.HasPrefix(got, []byte("{\n  \"schema\": 3,\n")) || !bytes.Contains(got, []byte(`"name": "Teams",`)) || bytes.Contains(got, []byte(`"team"`)) {
		t.Errorf("export is not schema 3 with flat, named plans: %.60s", got)
	}

	var stdout bytes.Buffer
	if err := run([]string{"-catalog", catalogPath, "-book", bookPath}, &stdout); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stdout.Bytes(), want) {
		t.Error("stdout export differs from PublicExport")
	}
}

func TestRunRefusesMissingFlags(t *testing.T) {
	for _, args := range [][]string{{"-book", bookPath}, {"-catalog", catalogPath}, {}} {
		err := run(args, new(bytes.Buffer))
		if err == nil || !(strings.Contains(err.Error(), "-catalog") || strings.Contains(err.Error(), "-book")) {
			t.Errorf("run(%v) = %v, want an error naming -catalog or -book", args, err)
		}
	}
}

func TestRunRefusesABookForAnotherCatalog(t *testing.T) {
	dir := t.TempDir()
	b, err := os.ReadFile(bookPath)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "book.json")
	if err := os.WriteFile(other, bytes.Replace(b, []byte(`"2026-11-14-v1"`), []byte(`"2026-01-01-v0"`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"-catalog", catalogPath, "-book", other}, new(bytes.Buffer)); err == nil {
		t.Fatal("a book over another catalog version was exported")
	}
}

// The repo's newest book exports against the example catalog, flat (#1033).
func TestRunExportsTheDraftFlatBook(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"-catalog", catalogPath, "-book", "../../deploy/billing/pricebook-2026-11-14-v1.json"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"price_book": "2026-11-14-v1"`, `"status": "draft"`, `"name": "Teams"`, `"eur": 50000`} {
		if !bytes.Contains(out.Bytes(), []byte(want)) {
			t.Errorf("export lacks %s", want)
		}
	}
}
