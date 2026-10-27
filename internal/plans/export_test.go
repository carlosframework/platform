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
		Paid        bool             `json:"paid"`
		MemoryMB    int              `json:"memory_mb"`
		AnnualMinor map[string]int64 `json:"annual_minor"`
		Limits      Limits           `json:"limits"`
		MaxMembers  int              `json:"max_members"`
		Team        *struct {
			Base       string   `json:"base"`
			PerMember  string   `json:"per_member"`
			MinMembers int      `json:"min_members"`
			Pooled     []string `json:"pooled"`
		} `json:"team"`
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

// A team plan is priced per member per year, carries its team block, and
// exports the pooled limits it has at its minimum; other plans carry no
// team block, and max_members only where the catalog sets one.
func TestPublicExportSchema3Team(t *testing.T) {
	_, e := exampleExport(t)
	by := map[string]int{}
	for i, p := range e.Plans {
		by[p.Key] = i
	}
	com := e.Plans[by["community"]]
	if com.Team == nil {
		t.Fatal("community has no team block")
	}
	if com.Team.Base != "personal" || com.Team.PerMember != "0.2" || com.Team.MinMembers != 10 {
		t.Errorf("community team = %+v", com.Team)
	}
	if !slices.Equal(com.Team.Pooled, PooledLimits) || slices.Contains(com.Team.Pooled, "disk_bytes") {
		t.Errorf("community pooled = %v, want %v", com.Team.Pooled, PooledLimits)
	}
	if com.AnnualMinor["usd"] != 600 {
		t.Errorf("community annual usd = %d, want 600 per member", com.AnnualMinor["usd"])
	}
	if com.Limits.RunningThings != 50 || com.Limits.DiskBytes != 10737418240 {
		t.Errorf("community limits = running_things %d disk_bytes %d, want 50 and 10 GiB", com.Limits.RunningThings, com.Limits.DiskBytes)
	}
	want, err := exampleCatalog(t).Effective("community", nil, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if com.Limits != want {
		t.Errorf("community limits = %+v, want Effective at min_members %+v", com.Limits, want)
	}
	per := e.Plans[by["personal"]]
	if per.Team != nil || per.MaxMembers != 3 {
		t.Errorf("personal team %v max_members %d, want none and 3", per.Team, per.MaxMembers)
	}
	if free := e.Plans[by["free"]]; free.Team != nil || free.MaxMembers != 3 {
		t.Errorf("free team %v max_members %d, want none and 3", free.Team, free.MaxMembers)
	}
	if bus := e.Plans[by["business"]]; bus.Team == nil || bus.Team.PerMember != "2" || bus.MaxMembers != 0 {
		t.Errorf("business = %+v", bus)
	}
}

// The order multiplies a team plan's per-member price by its minimum, so
// a plan is ranked by the cheapest bill it can have.
func TestPublicExportOrderCountsMinMembers(t *testing.T) {
	_, e := exampleExport(t)
	var prev int64 = -1
	for _, p := range e.Plans {
		if !p.Paid {
			continue
		}
		total := p.AnnualMinor["usd"] * 1
		if p.Team != nil {
			total *= int64(p.Team.MinMembers)
		}
		if total < prev {
			t.Errorf("%s (%d) is out of order after %d", p.Key, total, prev)
		}
		prev = total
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
		e.CatalogVersion != "2026-10-20-v1" || !strings.HasPrefix(e.CatalogID, "2026-10-20-v1@") || e.DefaultCurrency != "usd" {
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
