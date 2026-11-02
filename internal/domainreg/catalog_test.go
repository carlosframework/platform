package domainreg

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registrar"
)

func testCatalog(t *testing.T) *Catalog {
	t.Helper()
	c, err := LoadCatalog("testdata/catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestQuoteNormalizesAndRefusesNonRegistrable(t *testing.T) {
	c := testCatalog(t)
	for _, tt := range []struct{ input, want, tld string }{
		{"Shop.Example.", "shop.example", "example"},
		{"bücher.example", "xn--bcher-kva.example", "example"},
		{"shop.co.uk", "shop.co.uk", "co.uk"},
		{"www.shop.example", "", ""},
		{"example", "", ""},
		{"co.uk", "", ""},
		{"shop.example.co.uk", "", ""},
		{"", "", ""},
		{"shop..example", "", ""},
		{"shop.example..", "", ""},
		{" shop.example", "", ""},
		{"-shop.example", "", ""},
		{"shop_.example", "", ""},
		{strings.Repeat("a", 64) + ".example", "", ""},
	} {
		t.Run(tt.input, func(t *testing.T) {
			name, err := Normalize(tt.input)
			q, quoteErr := c.Quote(tt.input, "gbp", registrar.Availability{
				Domain: tt.want, Available: true, Cost: registrar.Money{Currency: "eur", Minor: 1000},
			})
			if tt.want == "" {
				if !errors.Is(err, ErrNotRegistrable) || !errors.Is(quoteErr, ErrNotRegistrable) {
					t.Fatalf("Normalize error = %v, Quote error = %v; want ErrNotRegistrable", err, quoteErr)
				}
				if name != "" || q != (Quote{}) {
					t.Fatalf("refused name = %q, quote = %+v", name, q)
				}
				return
			}
			if err != nil || name != tt.want {
				t.Fatalf("Normalize = %q, %v; want %q", name, err, tt.want)
			}
			if quoteErr != nil || q.Domain != tt.want || q.TLD != tt.tld {
				t.Fatalf("Quote = %+v, %v; want domain %q, TLD %q", q, quoteErr, tt.want, tt.tld)
			}
		})
	}
}

func TestQuoteRefusals(t *testing.T) {
	c := testCatalog(t)
	for _, tt := range []struct {
		name, domain, currency string
		available, premium     bool
		cost                   registrar.Money
		want                   error
	}{
		{"unknown TLD", "shop.net", "gbp", true, false, registrar.Money{Currency: "eur", Minor: 1000}, ErrTLDNotOffered},
		{"premium", "shop.com", "gbp", true, true, registrar.Money{Currency: "eur", Minor: 1000}, ErrPremium},
		{"unavailable", "shop.com", "gbp", false, false, registrar.Money{Currency: "eur", Minor: 1000}, ErrNotAvailable},
		{"above ceiling", "shop.com", "gbp", true, false, registrar.Money{Currency: "eur", Minor: 1201}, ErrCostAboveCeiling},
		{"different cost currency", "shop.com", "gbp", true, false, registrar.Money{Currency: "usd", Minor: 1000}, ErrCostAboveCeiling},
		{"missing cost currency", "shop.com", "gbp", true, false, registrar.Money{Currency: "", Minor: 1000}, ErrCostAboveCeiling},
		{"negative cost", "shop.com", "gbp", true, false, registrar.Money{Currency: "eur", Minor: -1}, ErrCostAboveCeiling},
		{"unpriced currency", "shop.com", "usd", true, false, registrar.Money{Currency: "eur", Minor: 1000}, ErrTLDNotOffered},
	} {
		t.Run(tt.name, func(t *testing.T) {
			q, err := c.Quote(tt.domain, tt.currency, registrar.Availability{
				Domain: tt.domain, Available: tt.available, Premium: tt.premium, Cost: tt.cost,
			})
			if !errors.Is(err, tt.want) || q != (Quote{}) {
				t.Fatalf("Quote = %+v, %v; want empty quote, %v", q, err, tt.want)
			}
		})
	}
}

func TestQuotePrice(t *testing.T) {
	c := testCatalog(t)
	if c.Version != "test-v1" || c.DailyCap != 10 || c.TLDs["com"].Renew["gbp"] != 1600 {
		t.Fatalf("catalog = %+v", c)
	}
	for _, minor := range []int64{1000, 1200} {
		cost := registrar.Money{Currency: "eur", Minor: minor}
		q, err := c.Quote("Shop.COM.", "gbp", registrar.Availability{Domain: "shop.com", Available: true, Cost: cost})
		want := Quote{Domain: "shop.com", TLD: "com", Currency: "gbp", Price: 1500, Cost: cost}
		if err != nil || q != want {
			t.Fatalf("Quote = %+v, %v; want %+v", q, err, want)
		}
	}
}

func TestLoadCatalogRejectsUnknownFields(t *testing.T) {
	data, err := os.ReadFile("testdata/catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, from, to string }{
		{"catalog", `"daily_cap":`, `"daily_capp":`},
		{"TLD", `"register":`, `"registerr":`},
		{"money", `"minor":`, `"minorr":`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "catalog.json")
			if err := os.WriteFile(path, []byte(strings.Replace(string(data), tt.from, tt.to, 1)), 0600); err != nil {
				t.Fatal(err)
			}
			if c, err := LoadCatalog(path); err == nil || c != nil || !strings.Contains(err.Error(), "unknown field") {
				t.Fatalf("LoadCatalog = %+v, %v; want unknown field error", c, err)
			}
		})
	}
}

func TestLoadCatalogRejectsInvalidConfiguration(t *testing.T) {
	data, err := os.ReadFile("testdata/catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, from, to string }{
		{"missing version", `"test-v1"`, `""`},
		{"negative daily cap", `"daily_cap": 10`, `"daily_cap": -1`},
		{"subdomain TLD", `"com":`, `"shop.com":`},
		{"missing ceiling currency", `"currency": "eur"`, `"currency": ""`},
		{"negative ceiling", `"minor": 1200`, `"minor": -1`},
		{"zero registration price", `"gbp": 1500`, `"gbp": 0`},
		{"negative renewal price", `"gbp": 1600`, `"gbp": -1`},
		{"invalid price currency", `"gbp": 1500`, `"GBP": 1500`},
		{"missing registration prices", `"register": {"gbp": 1000}`, `"register": {}`},
		{"missing renewal prices", `"renew": {"gbp": 1100}`, `"renew": null`},
		{"trailing document", "", ""},
		{"null catalog", string(data), "null"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := strings.Replace(string(data), tt.from, tt.to, 1)
			if tt.name == "trailing document" {
				body += "{}"
			}
			path := filepath.Join(t.TempDir(), "catalog.json")
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			if c, err := LoadCatalog(path); err == nil || c != nil {
				t.Fatalf("LoadCatalog = %+v, %v; want error and no catalog", c, err)
			}
		})
	}
}
