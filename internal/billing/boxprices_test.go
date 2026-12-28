package billing

import (
	"strings"
	"testing"
)

const goodBoxPrices = `{"sell":true,"sizes":{
 "small":{"usd":{"price":"price_su","amount":1000,"earlier":["price_su0"]},"eur":{"price":"price_se","amount":900},"gbp":{"price":"price_sg","amount":800}},
 "large":{"usd":{"price":"price_lu","amount":3000},"eur":{"price":"price_le","amount":2700},"gbp":{"price":"price_lg","amount":2400}}}}`

func TestParseBoxPrices(t *testing.T) {
	p, err := ParseBoxPrices(goodBoxPrices)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Sell || p.Sizes["large"]["eur"].Amount != 2700 {
		t.Fatalf("prices = %+v", p)
	}
	for id, want := range map[string]BoxPriceRef{
		"price_su": {"small", "usd"}, "price_su0": {"small", "usd"}, "price_lg": {"large", "gbp"},
	} {
		if got, ok := p.Lookup(id); !ok || got != want {
			t.Errorf("Lookup(%s) = %v, %v, want %v", id, got, ok, want)
		}
	}
	if _, ok := p.Lookup("price_other"); ok {
		t.Error("an unknown price was found")
	}
	var none *BoxPrices
	if _, ok := none.Lookup("price_su"); ok {
		t.Error("a nil BoxPrices found a price")
	}
	for name, edit := range map[string][2]string{
		"unknown field":        {`"sell":true`, `"sell":true,"sel":1`},
		"unknown price field":  {`"amount":900`, `"amount":900,"amonut":1`},
		"missing currency":     {`,"gbp":{"price":"price_sg","amount":800}`, ``},
		"unsold currency":      {`"small":{`, `"small":{"sek":{"price":"price_k","amount":1},`},
		"no amount":            {`"amount":900`, `"amount":0`},
		"not a price":          {`price_se`, `prod_se`},
		"one price twice":      {`price_se`, `price_su`},
		"earlier price in use": {`price_su0`, `price_lg`},
		"bad size":             {`"small"`, `"Small one"`},
		"trailing content":     {`{"sell"`, `{"sizes":{}} {"sell"`},
	} {
		raw := strings.Replace(goodBoxPrices, edit[0], edit[1], 1)
		if raw == goodBoxPrices {
			t.Fatalf("%s: the edit changed nothing", name)
		}
		if _, err := ParseBoxPrices(raw); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, raw := range []string{``, `null`, `{}`, `{"sell":true,"sizes":{}}`, `[]`} {
		if _, err := ParseBoxPrices(raw); err == nil {
			t.Errorf("%q: accepted", raw)
		}
	}
}
