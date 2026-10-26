package billing

import (
	"encoding/json"
	"regexp"
	"testing"

	"github.com/carlosframework/platform/internal/plans"
)

func exampleCatalog(t *testing.T) *plans.Catalog {
	t.Helper()
	c, err := plans.LoadCatalog("../plans/testdata/example-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func exampleBook(t *testing.T, c *plans.Catalog) *plans.PriceBook {
	t.Helper()
	b, err := plans.LoadPriceBook("../plans/testdata/example-pricebook.json", c)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var nonAlnum = regexp.MustCompile(`[^A-Za-z0-9]`)

// priceIDFor is the fake provider price id the tests give a key.
func priceIDFor(key string) string { return "price_" + nonAlnum.ReplaceAllString(key, "") }

// fullPrices is every key the book needs, each with its fake id.
func fullPrices(b *plans.PriceBook) map[string]string {
	m := map[string]string{}
	for plan := range b.Plans {
		for _, cur := range b.Currencies {
			k := PriceRef{Book: b.Version, Kind: KindPlan, Name: plan, Currency: cur}.Key()
			m[k] = priceIDFor(k)
		}
	}
	for pack := range b.Packs {
		for _, cur := range b.Currencies {
			k := PriceRef{Book: b.Version, Kind: KindPack, Name: pack, Currency: cur}.Key()
			m[k] = priceIDFor(k)
		}
	}
	return m
}

func rawPrices(t *testing.T, m map[string]string) string {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
