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
		{"zero transfer price", `"transfer": {"gbp": 1400}`, `"transfer": {"gbp": 0}`},
		{"invalid transfer currency", `"transfer": {"gbp": 1400}`, `"transfer": {"GBP": 1400}`},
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

func transferCheck(domain string, minor int64) registrar.TransferCheck {
	return registrar.TransferCheck{Domain: domain, Transferable: true, Cost: registrar.Money{Currency: "eur", Minor: minor}}
}

func TestLoadCatalogAcceptsTransferFields(t *testing.T) {
	c := testCatalog(t)
	com, example := c.TLDs["com"], c.TLDs["example"]
	if !com.Transferable || len(com.Transfer) != 1 || com.Transfer["gbp"] != 1400 {
		t.Fatalf("com = %+v; want transferable with a gbp transfer price", com)
	}
	if example.Transferable || example.Transfer != nil {
		t.Fatalf("example = %+v; want not transferable and no transfer prices", example)
	}
}

func TestQuoteTransferDefaultsToRenewPrice(t *testing.T) {
	c := testCatalog(t)
	check := transferCheck("shop.com", 1000)
	q, err := c.QuoteTransfer("Shop.COM.", "eur", check)
	want := Quote{Domain: "shop.com", TLD: "com", Currency: "eur", Price: 1900, Cost: check.Cost}
	if err != nil || q != want {
		t.Fatalf("QuoteTransfer = %+v, %v; want %+v (renew price, no transfer price in eur)", q, err, want)
	}
	tld := c.TLDs["com"]
	tld.Transfer = nil
	c.TLDs["com"] = tld
	q, err = c.QuoteTransfer("shop.com", "gbp", check)
	want = Quote{Domain: "shop.com", TLD: "com", Currency: "gbp", Price: 1600, Cost: check.Cost}
	if err != nil || q != want {
		t.Fatalf("QuoteTransfer without transfer map = %+v, %v; want %+v", q, err, want)
	}
	if q, err := c.QuoteTransfer("shop.com", "usd", check); !errors.Is(err, ErrTLDNotOffered) || q != (Quote{}) {
		t.Fatalf("unpriced currency: QuoteTransfer = %+v, %v; want ErrTLDNotOffered", q, err)
	}
}

func TestQuoteTransferUsesTransferPriceWhenSet(t *testing.T) {
	c := testCatalog(t)
	check := transferCheck("shop.com", 1200)
	q, err := c.QuoteTransfer("shop.com", "gbp", check)
	want := Quote{Domain: "shop.com", TLD: "com", Currency: "gbp", Price: 1400, Cost: check.Cost}
	if err != nil || q != want {
		t.Fatalf("QuoteTransfer = %+v, %v; want %+v", q, err, want)
	}
}

func TestQuoteTransferRefusesUnmarkedTLD(t *testing.T) {
	c := testCatalog(t)
	for _, tt := range []struct {
		name, domain string
		want         error
	}{
		{"not marked transferable", "shop.example", ErrTLDNotOffered},
		{"not in catalog", "shop.net", ErrTLDNotOffered},
		{"not registrable", "www.shop.com", ErrNotRegistrable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			q, err := c.QuoteTransfer(tt.domain, "gbp", transferCheck(tt.domain, 1000))
			if !errors.Is(err, tt.want) || q != (Quote{}) {
				t.Fatalf("QuoteTransfer = %+v, %v; want empty quote, %v", q, err, tt.want)
			}
		})
	}
	check := transferCheck("shop.com", 1000)
	check.Premium = true
	if q, err := c.QuoteTransfer("shop.com", "gbp", check); !errors.Is(err, ErrPremium) || q != (Quote{}) {
		t.Fatalf("premium: QuoteTransfer = %+v, %v; want ErrPremium", q, err)
	}
}

func TestQuoteTransferRefusesLockedWithReason(t *testing.T) {
	c := testCatalog(t)
	for _, reason := range []string{"locked", "recent", "expired", "not_registered", "unsupported"} {
		t.Run(reason, func(t *testing.T) {
			check := transferCheck("shop.com", 1000)
			check.Transferable, check.Reason = false, reason
			q, err := c.QuoteTransfer("shop.com", "gbp", check)
			if !errors.Is(err, ErrNotTransferable) || !strings.Contains(err.Error(), reason) || q != (Quote{}) {
				t.Fatalf("QuoteTransfer = %+v, %v; want empty quote, ErrNotTransferable naming %q", q, err, reason)
			}
			if errors.Is(err, ErrTLDNotOffered) || errors.Is(err, ErrCostAboveCeiling) {
				t.Fatalf("QuoteTransfer error %v also matches another refusal", err)
			}
		})
	}
	check := transferCheck("shop.com", 1000)
	check.Transferable = false
	if _, err := c.QuoteTransfer("shop.com", "gbp", check); !errors.Is(err, ErrNotTransferable) {
		t.Fatalf("no reason: QuoteTransfer error = %v; want ErrNotTransferable", err)
	}
}

func TestQuoteTransferCostCeiling(t *testing.T) {
	c := testCatalog(t)
	for _, tt := range []struct {
		name string
		cost registrar.Money
		want error
	}{
		{"at ceiling", registrar.Money{Currency: "eur", Minor: 1200}, nil},
		{"zero cost", registrar.Money{Currency: "eur", Minor: 0}, nil},
		{"above ceiling", registrar.Money{Currency: "eur", Minor: 1201}, ErrCostAboveCeiling},
		{"different cost currency", registrar.Money{Currency: "usd", Minor: 1000}, ErrCostAboveCeiling},
		{"missing cost currency", registrar.Money{Currency: "", Minor: 1000}, ErrCostAboveCeiling},
		{"negative cost", registrar.Money{Currency: "eur", Minor: -1}, ErrCostAboveCeiling},
	} {
		t.Run(tt.name, func(t *testing.T) {
			check := transferCheck("shop.com", 0)
			check.Cost = tt.cost
			q, err := c.QuoteTransfer("shop.com", "gbp", check)
			if tt.want == nil {
				if err != nil || q.Price != 1400 || q.Cost != tt.cost {
					t.Fatalf("QuoteTransfer = %+v, %v; want price 1400 at cost %+v", q, err, tt.cost)
				}
				return
			}
			if !errors.Is(err, tt.want) || q != (Quote{}) {
				t.Fatalf("QuoteTransfer = %+v, %v; want empty quote, %v", q, err, tt.want)
			}
		})
	}
}

func TestWhoisPrivacy(t *testing.T) {
	data, err := os.ReadFile("testdata/catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	load := func(t *testing.T, tld, field string) (*Catalog, error) {
		t.Helper()
		from := `"` + tld + `": {`
		if !strings.Contains(string(data), from) {
			t.Fatalf("no %s in the test catalog", tld)
		}
		path := filepath.Join(t.TempDir(), "catalog.json")
		if err := os.WriteFile(path, []byte(strings.Replace(string(data), from, from+field, 1)), 0600); err != nil {
			t.Fatal(err)
		}
		return LoadCatalog(path)
	}
	for _, tt := range []struct {
		name, field string
		public      bool
	}{{"absent", "", false}, {"true", `"whois_privacy": true,`, false}, {"false", `"whois_privacy": false,`, true}} {
		t.Run(tt.name, func(t *testing.T) {
			c, err := load(t, "example", tt.field)
			if err != nil {
				t.Fatal(err)
			}
			q, err := c.Quote("shop.example", "gbp", registrar.Availability{Available: true, Cost: registrar.Money{Currency: "eur", Minor: 900}})
			if err != nil || q.PublicWhois != tt.public {
				t.Fatalf("Quote = %+v, %v; want PublicWhois %v", q, err, tt.public)
			}
		})
	}
	if _, err := load(t, "com", `"whois_privacy": false,`); err == nil || !strings.Contains(err.Error(), "transferable") {
		t.Fatalf("a transferable TLD without privacy loaded: %v", err)
	}
}
