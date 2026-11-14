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
		Key         string           `json:"key"`
		Name        string           `json:"name"`
		Paid        bool             `json:"paid"`
		MemoryMB    int              `json:"memory_mb"`
		AnnualMinor map[string]int64 `json:"annual_minor"`
		Limits      Limits           `json:"limits"`
		MaxMembers  int              `json:"max_members"`
		Team        json.RawMessage  `json:"team"`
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
	if !bytes.HasPrefix(want, []byte("{\n  \"schema\": 3,\n")) {
		t.Errorf("golden is not schema 3: %.40s", want)
	}
}

// Every plan is flat (#1033): no team block, a yearly price for the whole
// account, the catalog's own limits, and a display name. Only Free caps
// the account's people.
func TestPublicExportFlatPlans(t *testing.T) {
	_, e := exampleExport(t)
	by := map[string]int{}
	for i, p := range e.Plans {
		by[p.Key] = i
		if p.Team != nil {
			t.Errorf("%s has a team block: %s", p.Key, p.Team)
		}
	}
	cat := exampleCatalog(t)
	for _, tc := range []struct {
		key, name  string
		usd        int64
		maxMembers int
	}{
		{"free", "Free", 0, 3},
		{"personal", "Personal", 2800, 0},
		{"community", "Teams", 6000, 0},
		{"business", "Business", 60000, 0},
	} {
		p := e.Plans[by[tc.key]]
		if p.Name != tc.name || p.AnnualMinor["usd"] != tc.usd || p.MaxMembers != tc.maxMembers {
			t.Errorf("%s: name %q usd %d max_members %d, want %q %d %d", tc.key, p.Name, p.AnnualMinor["usd"], p.MaxMembers, tc.name, tc.usd, tc.maxMembers)
		}
		if p.Limits != cat.Plans[tc.key].Limits {
			t.Errorf("%s limits = %+v, want the catalog's %+v", tc.key, p.Limits, cat.Plans[tc.key].Limits)
		}
	}
}

func TestFormatMinor(t *testing.T) {
	for _, c := range []struct {
		cur   string
		minor int64
		want  string
	}{
		{"usd", 2800, "$28"},
		{"eur", 2400, "€24"},
		{"gbp", 450, "£4.50"},
		{"usd", 7, "$0.07"},
		{"usd", 0, "$0"},
		{"gbp", 2205, "£22.05"},
		{"usd", 60000, "$600"},
		{"usd", 100000, "$1000"},
		{"usd", 99, "$0.99"},
		{"usd", -450, "-$4.50"},
		{"chf", 1500, "CHF 15"},
		{"chf", 1550, "CHF 15.50"},
	} {
		if got := FormatMinor(c.cur, c.minor); got != c.want {
			t.Errorf("FormatMinor(%q, %d) = %q, want %q", c.cur, c.minor, got, c.want)
		}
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
	if !slices.Equal(plans, []string{"free", "personal", "community", "business"}) {
		t.Errorf("plans = %v", plans)
	}
	if !slices.IsSorted(packs) || len(packs) != 5 {
		t.Errorf("packs = %v", packs)
	}
	if e.Schema != 3 || e.Status != "draft" || e.PriceBook != "example-v1" || !strings.HasPrefix(e.PriceBookID, "example-v1@") ||
		e.CatalogVersion != "2026-11-14-v1" || !strings.HasPrefix(e.CatalogID, "2026-11-14-v1@") || e.DefaultCurrency != "usd" {
		t.Errorf("header = %+v", e)
	}
	if !bytes.HasSuffix(raw, []byte("}\n")) {
		t.Error("export does not end in a newline")
	}
	// Field order is part of the contract: schema first, packs last.
	if !bytes.HasPrefix(raw, []byte("{\n  \"schema\": 3,\n  \"price_book\": ")) {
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
