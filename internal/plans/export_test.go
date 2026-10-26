package plans

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

const examplePublicPath = "testdata/example-public-pricebook.json"

type exportShape struct {
	Schema          int               `json:"schema"`
	PriceBook       string            `json:"price_book"`
	PriceBookID     string            `json:"price_book_id"`
	Status          string            `json:"status"`
	CatalogVersion  string            `json:"catalog_version"`
	CatalogID       string            `json:"catalog_id"`
	DefaultCurrency string            `json:"default_currency"`
	CountryCurrency map[string]string `json:"country_currency"`
	Plans           []struct {
		Key      string `json:"key"`
		Paid     bool   `json:"paid"`
		MemoryMB int    `json:"memory_mb"`
	} `json:"plans"`
	Packs []struct {
		Key string `json:"key"`
	} `json:"packs"`
}

func exampleExport(t *testing.T) (raw []byte, e exportShape) {
	t.Helper()
	raw, err := PublicExport(exampleCatalog(t), exampleBook(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatal(err)
	}
	return raw, e
}

// The golden is written by the command (go run ./cmd/pricebook-export ...),
// never by hand.
func TestPublicExportGolden(t *testing.T) {
	raw, _ := exampleExport(t)
	want, err := os.ReadFile(examplePublicPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, want) {
		t.Errorf("export differs from %s:\n%s", examplePublicPath, raw)
	}
}

func TestPublicExportOrder(t *testing.T) {
	raw, e := exampleExport(t)
	var plans, packs []string
	for _, p := range e.Plans {
		plans = append(plans, p.Key)
	}
	for _, p := range e.Packs {
		packs = append(packs, p.Key)
	}
	if !slices.Equal(plans, []string{"free", "personal"}) {
		t.Errorf("plans = %v", plans)
	}
	if !slices.IsSorted(packs) || len(packs) != 5 {
		t.Errorf("packs = %v", packs)
	}
	if e.Schema != 2 || e.Status != "draft" || e.PriceBook != "example-v1" || !strings.HasPrefix(e.PriceBookID, "example-v1@") ||
		e.CatalogVersion != "2026-10-20-v1" || !strings.HasPrefix(e.CatalogID, "2026-10-20-v1@") || e.DefaultCurrency != "usd" {
		t.Errorf("header = %+v", e)
	}
	if !bytes.HasSuffix(raw, []byte("}\n")) {
		t.Error("export does not end in a newline")
	}
	// Field order is part of the contract: schema first, packs last.
	if !bytes.HasPrefix(raw, []byte("{\n  \"schema\": 2,\n  \"price_book\": ")) {
		t.Errorf("export does not open with schema, price_book: %.60s", raw)
	}
	// Provider price ids never reach the export.
	if bytes.Contains(raw, []byte("price_")) && bytes.Contains(raw, []byte("\"price_1")) {
		t.Error("export carries a provider price id")
	}
}

func TestPublicExportMemory(t *testing.T) {
	_, e := exampleExport(t)
	got := map[string]int{}
	for _, p := range e.Plans {
		got[p.Key] = p.MemoryMB
	}
	if got["personal"] != 512 || got["free"] != 0 {
		t.Errorf("memory_mb = %v, want personal 512 and free 0", got)
	}
}

func TestPublicExportCountryMap(t *testing.T) {
	_, e := exampleExport(t)
	if e.CountryCurrency["IE"] != "eur" || e.CountryCurrency["GB"] != "gbp" {
		t.Errorf("country_currency IE %q GB %q", e.CountryCurrency["IE"], e.CountryCurrency["GB"])
	}
	if _, ok := e.CountryCurrency["US"]; ok {
		t.Error("US is in country_currency: the default currency needs no entry")
	}
}
