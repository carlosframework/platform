package billing

import (
	"strings"
	"testing"
)

func TestParsePriceMap(t *testing.T) {
	cat := exampleCatalog(t)
	book := exampleBook(t, cat)

	full := fullPrices(book)
	if len(full) != 18 {
		t.Fatalf("example book needs %d prices, want 18", len(full))
	}
	m, err := ParsePriceMap(rawPrices(t, full), book)
	if err != nil {
		t.Fatalf("full set: %v", err)
	}
	ref, ok := m.Lookup(priceIDFor("example-v1/pack/apps/gbp"))
	if !ok || ref != (PriceRef{Book: "example-v1", Kind: KindPack, Name: "apps", Currency: "gbp"}) {
		t.Errorf("Lookup(apps gbp) = %+v, %v", ref, ok)
	}
	if id, ok := m.ID(PriceRef{Book: "example-v1", Kind: KindPlan, Name: "personal", Currency: "usd"}); !ok || id != priceIDFor("example-v1/personal/usd") {
		t.Errorf("ID(personal usd) = %q, %v", id, ok)
	}
	refs := m.Refs("example-v1")
	if len(refs) != 18 {
		t.Errorf("Refs = %d entries", len(refs))
	}
	for i := 1; i < len(refs); i++ {
		if refs[i-1].Key() >= refs[i].Key() {
			t.Errorf("Refs not sorted at %d: %q then %q", i, refs[i-1].Key(), refs[i].Key())
		}
	}

	with := func(edit func(m map[string]string)) string {
		c := map[string]string{}
		for k, v := range full {
			c[k] = v
		}
		edit(c)
		return rawPrices(t, c)
	}

	// An earlier book's key recognises subscriptions bought under it.
	old, err := ParsePriceMap(with(func(m map[string]string) { m["example-v0/personal/usd"] = "price_old1" }), book)
	if err != nil {
		t.Fatalf("earlier book key: %v", err)
	}
	if ref, ok := old.Lookup("price_old1"); !ok || ref.Book != "example-v0" || ref.Kind != KindPlan || ref.Name != "personal" {
		t.Errorf("Lookup(old) = %+v, %v", ref, ok)
	}
	if got := old.Refs("example-v1"); len(got) != 18 {
		t.Errorf("Refs(current) with an old key = %d", len(got))
	}

	for name, raw := range map[string]string{
		"missing key":        with(func(m map[string]string) { delete(m, "example-v1/pack/email/eur") }),
		"duplicate id":       with(func(m map[string]string) { m["example-v0/personal/usd"] = full["example-v1/personal/usd"] }),
		"unsold currency":    with(func(m map[string]string) { m["x/personal/jpy"] = "price_jpy" }),
		"pack with no cur":   with(func(m map[string]string) { m["x/pack/apps"] = "price_noc" }),
		"five parts":         with(func(m map[string]string) { m["x/pack/apps/usd/more"] = "price_five" }),
		"empty book":         with(func(m map[string]string) { m["/personal/usd"] = "price_empty" }),
		"upper currency":     with(func(m map[string]string) { m["x/personal/USD"] = "price_upper" }),
		"product id value":   with(func(m map[string]string) { m["x/personal/usd"] = "prod_x" }),
		"current book extra": with(func(m map[string]string) { m["example-v1/business/usd"] = "price_biz" }),
		"current pack extra": with(func(m map[string]string) { m["example-v1/pack/seats/usd"] = "price_seats" }),
		"not json":           "{",
		"not an object":      `["price_x"]`,
		"over 64 KiB":        `{"x/personal/usd": "price_` + strings.Repeat("a", 64*1024) + `"}`,
	} {
		if _, err := ParsePriceMap(raw, book); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The size limit is on the raw value, checked before parsing.
func TestParsePriceMapSizeLimit(t *testing.T) {
	cat := exampleCatalog(t)
	book := exampleBook(t, cat)
	raw := rawPrices(t, fullPrices(book))
	pad := 64*1024 - len(raw)
	at := strings.Replace(raw, "{", "{"+strings.Repeat(" ", pad), 1)
	if len(at) != 64*1024 {
		t.Fatalf("len = %d", len(at))
	}
	if _, err := ParsePriceMap(at, book); err != nil {
		t.Errorf("exactly 64 KiB: %v", err)
	}
	if _, err := ParsePriceMap(" "+at, book); err == nil {
		t.Error("64 KiB + 1 accepted")
	}
}
