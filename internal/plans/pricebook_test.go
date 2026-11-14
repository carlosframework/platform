package plans

import (
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"
)

// The example book carries Paul's prices of 2026-10-25 (Personal and the
// five packs, yearly, usd/eur/gbp). It stays a draft: approval is a new
// version.
const exampleBookPath = "testdata/example-pricebook.json"

func exampleBookBytes(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(exampleBookPath)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exampleBook(t *testing.T) *PriceBook {
	t.Helper()
	b, err := LoadPriceBook(exampleBookPath, exampleCatalog(t))
	if err != nil {
		t.Fatalf("load example book: %v", err)
	}
	return b
}

func TestParsePriceBookExample(t *testing.T) {
	b := exampleBook(t)
	if !regexp.MustCompile(`^example-v1@[0-9a-f]{12}$`).MatchString(b.ID()) {
		t.Errorf("ID = %q", b.ID())
	}
	if b.ID() != b.Version+"@"+b.Digest() {
		t.Errorf("ID %q is not version@digest (%q)", b.ID(), b.Digest())
	}
	if b.Approved() {
		t.Error("example book is a draft, Approved() = true")
	}
	if got, ok := b.PlanPrice("personal", "gbp"); !ok || got != 2200 {
		t.Errorf("PlanPrice(personal, gbp) = %d, %v", got, ok)
	}
	if got, ok := b.PackPrice("apps", "usd"); !ok || got != 1200 {
		t.Errorf("PackPrice(apps, usd) = %d, %v", got, ok)
	}
	if _, ok := b.PlanPrice("free", "usd"); ok {
		t.Error("PlanPrice(free) found a price")
	}
	if _, ok := b.PackPrice("apps", "jpy"); ok {
		t.Error("PackPrice(apps, jpy) found a price")
	}
}

func TestPriceBookRefusesGaps(t *testing.T) {
	base := exampleBookBytes(t)
	cases := []struct {
		name, from, to, want string
	}{
		{"personal missing gbp", `"personal": {"usd": 2800, "eur": 2400, "gbp": 2200}`, `"personal": {"usd": 2800, "eur": 2400}`, `plan "personal"`},
		{"pack email missing", `"email": {"usd": 2400, "eur": 2100, "gbp": 1900},`, ``, `pack "email"`},
		{"extra pack seats", `"packs": {`, `"packs": {"seats": {"usd": 1, "eur": 1, "gbp": 1},`, `no such pack`},
		{"extra plan", `"plans": {`, `"plans": {"gold": {"usd": 1, "eur": 1, "gbp": 1},`, `no such plan`},
		{"free plan priced", `"plans": {`, `"plans": {"free": {"usd": 1, "eur": 1, "gbp": 1},`, `plan "free"`},
		{"amount zero", `"usd": 2800`, `"usd": 0`, `must be positive`},
		{"amount negative", `"usd": 2800`, `"usd": -1`, `must be positive`},
		{"amount too large", `"usd": 2800`, `"usd": 100000001`, `too large`},
		{"currency USD", `"currencies": ["usd", "eur", "gbp"]`, `"currencies": ["USD", "eur", "gbp"]`, `currency`},
		{"currency jpy", `"currencies": ["usd", "eur", "gbp"]`, `"currencies": ["usd", "eur", "gbp", "jpy"]`, `currency`},
		{"currency twice", `"currencies": ["usd", "eur", "gbp"]`, `"currencies": ["usd", "eur", "gbp", "eur"]`, `currency`},
		{"no currencies", `"currencies": ["usd", "eur", "gbp"]`, `"currencies": []`, `currenc`},
		{"default not sold", `"default_currency": "usd"`, `"default_currency": "jpy"`, `default_currency`},
		{"status live", `"status": "draft"`, `"status": "live"`, `status`},
		{"no version", `"version": "example-v1"`, `"version": ""`, `version`},
		{"country lower case", `"gbp": ["GB"]`, `"gbp": ["gb"]`, `country`},
		{"country three letters", `"gbp": ["GB"]`, `"gbp": ["GBR"]`, `country`},
		{"country under two currencies", `"gbp": ["GB"]`, `"gbp": ["GB", "IE"]`, `country`},
		{"country under the default", `"gbp": ["GB"]`, `"gbp": ["GB"], "usd": ["US"]`, `country`},
		{"country currency not sold", `"currencies": ["usd", "eur", "gbp"]`, `"currencies": ["usd", "eur"]`, `gbp`},
		{"catalog version mismatch", `"catalog_version": "2026-11-14-v1"`, `"catalog_version": "2026-01-01-v0"`, `catalog_version`},
		{"unknown field", `"status": "draft",`, `"status": "draft", "stripe_prices": {},`, `unknown field`},
		{"duplicate key", `"personal": {"usd": 2800,`, `"personal": {"usd": 2800, "usd": 2900,`, `twice`},
		{"trailing content", `"bandwidth": {"usd": 4800, "eur": 4100, "gbp": 3800}
  }
}`, `"bandwidth": {"usd": 4800, "eur": 4100, "gbp": 3800}
  }
} {}`, `trailing`},
	}
	cat := exampleCatalog(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(base, tc.from) {
				t.Fatalf("mutation source %q not in the example book", tc.from)
			}
			_, err := ParsePriceBook([]byte(strings.Replace(base, tc.from, tc.to, 1)), cat)
			if err == nil {
				t.Fatal("accepted")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not contain %q", err, tc.want)
			}
		})
	}
}

// A paid plan named "pack" would collide with the pack price keys
// (<book>/pack/<name>/<cur>), so the book refuses it.
func TestPriceBookRefusesPaidPlanNamedPack(t *testing.T) {
	cat := exampleCatalog(t)
	p := cat.Plans["personal"]
	cat.Plans["pack"] = p
	delete(cat.Plans, "personal")
	book := strings.Replace(exampleBookBytes(t), `"personal": {`, `"pack": {`, 1)
	if _, err := ParsePriceBook([]byte(book), cat); err == nil || !strings.Contains(err.Error(), `"pack"`) {
		t.Fatalf("err = %v, want a refusal naming \"pack\"", err)
	}
}

func TestPriceBookIDChangesWithContent(t *testing.T) {
	cat := exampleCatalog(t)
	a := exampleBook(t)
	b, err := ParsePriceBook([]byte(strings.Replace(exampleBookBytes(t), `"status": "draft"`, `"status": "approved"`, 1)), cat)
	if err != nil {
		t.Fatal(err)
	}
	if !b.Approved() {
		t.Error("approved book: Approved() = false")
	}
	if a.Digest() == b.Digest() {
		t.Errorf("draft and approved under one version share digest %q", a.Digest())
	}
	c, err := ParsePriceBook([]byte(strings.Replace(exampleBookBytes(t), `"usd": 2800`, `"usd": 2900`, 1)), cat)
	if err != nil {
		t.Fatal(err)
	}
	if a.ID() == c.ID() || a.Version != c.Version {
		t.Errorf("one price changed: IDs %q and %q", a.ID(), c.ID())
	}
}

func TestChooseCurrency(t *testing.T) {
	b := exampleBook(t)
	for _, tc := range []struct{ explicit, country, want string }{
		{"", "DE", "eur"},
		{"", "gb", "gbp"},
		{"", "US", "usd"},
		{"", "", "usd"},
		{"gbp", "DE", "gbp"},
	} {
		got, err := b.ChooseCurrency(tc.explicit, tc.country)
		if err != nil || got != tc.want {
			t.Errorf("ChooseCurrency(%q, %q) = %q, %v; want %q", tc.explicit, tc.country, got, err, tc.want)
		}
	}
	for _, tc := range []struct{ explicit, country string }{{"jpy", "US"}, {"USD", "US"}} {
		if got, err := b.ChooseCurrency(tc.explicit, tc.country); !errors.Is(err, ErrCurrencyNotSold) {
			t.Errorf("ChooseCurrency(%q, %q) = %q, %v; want ErrCurrencyNotSold", tc.explicit, tc.country, got, err)
		}
	}

	// A book selling only usd and eur.
	src := exampleBookBytes(t)
	for _, r := range [][2]string{
		{`"currencies": ["usd", "eur", "gbp"]`, `"currencies": ["usd", "eur"]`},
		{`,
    "gbp": ["GB"]`, ``},
		{`"personal": {"usd": 2800, "eur": 2400, "gbp": 2200}`, `"personal": {"usd": 2800, "eur": 2400}`},
		{`"community": {"usd": 6000, "eur": 5000, "gbp": 4500}`, `"community": {"usd": 6000, "eur": 5000}`},
		{`"business": {"usd": 60000, "eur": 50000, "gbp": 45000}`, `"business": {"usd": 60000, "eur": 50000}`},
		{`"apps": {"usd": 1200, "eur": 1000, "gbp": 900}`, `"apps": {"usd": 1200, "eur": 1000}`},
		{`"disk": {"usd": 3600, "eur": 3100, "gbp": 2800}`, `"disk": {"usd": 3600, "eur": 3100}`},
		{`"storage": {"usd": 1200, "eur": 1000, "gbp": 900}`, `"storage": {"usd": 1200, "eur": 1000}`},
		{`"email": {"usd": 2400, "eur": 2100, "gbp": 1900}`, `"email": {"usd": 2400, "eur": 2100}`},
		{`"bandwidth": {"usd": 4800, "eur": 4100, "gbp": 3800}`, `"bandwidth": {"usd": 4800, "eur": 4100}`},
	} {
		if !strings.Contains(src, r[0]) {
			t.Fatalf("%q not in the example book", r[0])
		}
		src = strings.Replace(src, r[0], r[1], 1)
	}
	two, err := ParsePriceBook([]byte(src), exampleCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := two.ChooseCurrency("gbp", "GB"); !errors.Is(err, ErrCurrencyNotSold) {
		t.Errorf("usd+eur book: ChooseCurrency(gbp, GB) = %q, %v; want ErrCurrencyNotSold", got, err)
	}
	if got, err := two.ChooseCurrency("", "GB"); err != nil || got != "usd" {
		t.Errorf("usd+eur book: ChooseCurrency(\"\", GB) = %q, %v; want usd", got, err)
	}
}
