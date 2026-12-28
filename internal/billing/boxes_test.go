package billing

import (
	"errors"
	"maps"
	"testing"
)

func TestClassifySubscription(t *testing.T) {
	p, err := ParseBoxPrices(goodBoxPrices)
	if err != nil {
		t.Fatal(err)
	}
	item := func(price string, q int64) Item { return Item{PriceID: price, Quantity: q, Currency: "usd"} }
	for _, tc := range []struct {
		name   string
		role   string
		items  []Item
		edit   func(*Subscription)
		none   bool // no box prices configured
		kind   SubscriptionKind
		places map[string]int
	}{
		{name: "a plan", items: []Item{item("price_plan", 1)}, kind: SubPlan},
		{name: "a plan the price map lacks", items: []Item{item("price_x", 3)}, kind: SubPlan},
		{name: "a plan whose items are incomplete", items: []Item{item("price_plan", 1)}, edit: func(s *Subscription) { s.ItemsComplete = false }, kind: SubPlan},
		{name: "boxes", role: "boxes", items: []Item{item("price_su", 2), item("price_lu", 1)}, kind: SubBoxes, places: map[string]int{"small": 2, "large": 1}},
		{name: "boxes on an earlier price", role: "boxes", items: []Item{item("price_su0", 4)}, kind: SubBoxes, places: map[string]int{"small": 4}},
		{name: "another role", role: "support", items: []Item{item("price_su", 1)}, kind: SubUnknown},
		{name: "a box price with no role", items: []Item{item("price_plan", 1), item("price_su", 1)}, kind: SubUnknown},
		{name: "a yearly line among boxes", role: "boxes", items: []Item{item("price_su", 1), item("price_plan", 1)}, kind: SubUnknown},
		{name: "a price of another currency", role: "boxes", items: []Item{item("price_se", 1)}, kind: SubUnknown},
		{name: "a line in another currency", role: "boxes", items: []Item{{PriceID: "price_su", Quantity: 1, Currency: "eur"}}, kind: SubUnknown},
		{name: "a size twice", role: "boxes", items: []Item{item("price_su", 1), item("price_su0", 1)}, kind: SubUnknown},
		{name: "none of a size", role: "boxes", items: []Item{item("price_su", 0)}, kind: SubUnknown},
		{name: "too many", role: "boxes", items: []Item{item("price_su", 5000)}, kind: SubUnknown},
		{name: "no items", role: "boxes", kind: SubUnknown},
		{name: "items not all sent", role: "boxes", items: []Item{item("price_su", 1)}, edit: func(s *Subscription) { s.ItemsComplete = false }, kind: SubUnknown},
		{name: "no box prices, a role", role: "boxes", items: []Item{item("price_su", 1)}, none: true, kind: SubUnknown},
		{name: "no box prices, no role", items: []Item{item("price_su", 1)}, none: true, kind: SubPlan},
	} {
		sub := &Subscription{ID: "sub_1", Role: tc.role, Currency: "usd", Items: tc.items, ItemsComplete: true}
		if tc.edit != nil {
			tc.edit(sub)
		}
		prices := p
		if tc.none {
			prices = nil
		}
		kind, places, err := ClassifySubscription(sub, prices)
		if kind != tc.kind || !maps.Equal(places, tc.places) {
			t.Errorf("%s: %v, %v, %v; want %v, %v", tc.name, kind, places, err, tc.kind, tc.places)
		}
		if (kind == SubUnknown) != errors.Is(err, ErrUnrecognised) {
			t.Errorf("%s: err = %v", tc.name, err)
		}
	}
	if it, ok := BoxItem(&Subscription{Items: []Item{item("price_su0", 4)}}, p, "small"); !ok || it.Quantity != 4 {
		t.Errorf("BoxItem = %+v, %v", it, ok)
	}
	if _, ok := BoxItem(nil, p, "small"); ok {
		t.Error("BoxItem found a line on no subscription")
	}
}
