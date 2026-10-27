package billing

import (
	"errors"
	"reflect"
	"testing"
)

func recogniseFixture(t *testing.T, extra map[string]string) (PriceMap, func(key string, qty int64, cur string) Item) {
	t.Helper()
	cat := exampleCatalog(t)
	book := exampleBook(t, cat)
	full := fullPrices(book)
	for k, v := range extra {
		full[k] = v
	}
	m, err := ParsePriceMap(rawPrices(t, full), book)
	if err != nil {
		t.Fatal(err)
	}
	item := func(key string, qty int64, cur string) Item {
		id, ok := full[key]
		if !ok {
			id = "price_unknown"
		}
		return Item{PriceID: id, Quantity: qty, Currency: cur}
	}
	return m, item
}

func TestRecognisePersonalWithPacks(t *testing.T) {
	m, item := recogniseFixture(t, nil)
	sub := &Subscription{
		ID: "sub_1", Currency: "usd", State: StatePaid, ItemsComplete: true,
		Items: []Item{
			item("example-v1/personal/usd", 1, "usd"),
			item("example-v1/pack/apps/usd", 2, "usd"),
			item("example-v1/pack/email/usd", 1, "usd"),
		},
	}
	got, err := Recognise(sub, m, exampleCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	want := Purchase{Book: "example-v1", Currency: "usd", Plan: "personal", Packs: map[string]int{"apps": 2, "email": 1}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Recognise = %+v, want %+v", got, want)
	}

	// Personal alone has an empty, non-nil pack map.
	sub.Items = sub.Items[:1]
	got, err = Recognise(sub, m, exampleCatalog(t))
	if err != nil || got.Packs == nil || len(got.Packs) != 0 {
		t.Errorf("personal alone = %+v, %v", got, err)
	}
}

// A subscription bought under an earlier book keeps it: its keys alone say
// what was bought.
func TestRecogniseEarlierBook(t *testing.T) {
	m, item := recogniseFixture(t, map[string]string{
		"example-v0/personal/eur":  "price_v0personaleur",
		"example-v0/pack/apps/eur": "price_v0appseur",
	})
	sub := &Subscription{ID: "sub_1", Currency: "eur", ItemsComplete: true, Items: []Item{
		item("example-v0/personal/eur", 1, "eur"), item("example-v0/pack/apps/eur", 3, "eur"),
	}}
	got, err := Recognise(sub, m, exampleCatalog(t))
	if err != nil || got.Book != "example-v0" || got.Packs["apps"] != 3 {
		t.Errorf("Recognise = %+v, %v", got, err)
	}
}

// A team plan item's quantity is the billed seats: from the plan's minimum
// to plans.MaxTeamMembers.
func TestRecogniseTeamSeats(t *testing.T) {
	m, item := recogniseFixture(t, nil)
	cat := exampleCatalog(t)
	for _, tc := range []struct {
		key   string
		qty   int64
		plan  string
		seats int
	}{
		{"example-v1/community/usd", 10, "community", 10},
		{"example-v1/community/usd", 37, "community", 37},
		{"example-v1/business/usd", 10000, "business", 10000},
	} {
		sub := &Subscription{ID: "sub_1", Currency: "usd", ItemsComplete: true, Items: []Item{
			item(tc.key, tc.qty, "usd"), item("example-v1/pack/apps/usd", 2, "usd"),
		}}
		got, err := Recognise(sub, m, cat)
		if err != nil {
			t.Fatalf("%s x%d: %v", tc.key, tc.qty, err)
		}
		if got.Plan != tc.plan || got.Seats != tc.seats || got.Packs["apps"] != 2 {
			t.Errorf("%s x%d: %+v", tc.key, tc.qty, got)
		}
	}
	// A plan that is not a team plan has no seats.
	sub := &Subscription{ID: "sub_1", Currency: "usd", ItemsComplete: true, Items: []Item{item("example-v1/personal/usd", 1, "usd")}}
	if got, err := Recognise(sub, m, cat); err != nil || got.Seats != 0 {
		t.Errorf("personal: %+v, %v", got, err)
	}
}

func TestRecogniseTeamRefuses(t *testing.T) {
	m, item := recogniseFixture(t, nil)
	cat := exampleCatalog(t)
	for name, qty := range map[string]int64{
		"below the minimum": 9,
		"one":               1,
		"zero":              0,
		"above the maximum": 10001,
	} {
		sub := &Subscription{Currency: "usd", ItemsComplete: true, Items: []Item{item("example-v1/community/usd", qty, "usd")}}
		if _, err := Recognise(sub, m, cat); !errors.Is(err, ErrUnrecognised) {
			t.Errorf("%s (%d): err = %v, want ErrUnrecognised", name, qty, err)
		}
	}
	// A team plan and another plan together are still two plan items.
	sub := &Subscription{Currency: "usd", ItemsComplete: true, Items: []Item{
		item("example-v1/community/usd", 10, "usd"), item("example-v1/personal/usd", 1, "usd"),
	}}
	if _, err := Recognise(sub, m, cat); !errors.Is(err, ErrUnrecognised) {
		t.Errorf("team and personal: err = %v", err)
	}
}

func TestFindItem(t *testing.T) {
	m, item := recogniseFixture(t, nil)
	plan := item("example-v1/community/usd", 12, "usd")
	plan.ItemID = "si_plan"
	apps := item("example-v1/pack/apps/usd", 3, "usd")
	apps.ItemID = "si_apps"
	sub := &Subscription{Currency: "usd", Items: []Item{plan, apps, {ItemID: "si_unknown", PriceID: "price_nope", Quantity: 1}}}

	if got, ok := FindItem(sub, m, KindPack, "apps"); !ok || got.ItemID != "si_apps" || got.Quantity != 3 {
		t.Errorf("apps = %+v, %v", got, ok)
	}
	if got, ok := FindItem(sub, m, KindPlan, "community"); !ok || got.ItemID != "si_plan" {
		t.Errorf("community = %+v, %v", got, ok)
	}
	// An empty name finds the item of that kind, whatever it is: the plan
	// item when the plan is not known yet.
	if got, ok := FindItem(sub, m, KindPlan, ""); !ok || got.ItemID != "si_plan" {
		t.Errorf("any plan = %+v, %v", got, ok)
	}
	for _, q := range [][2]string{{KindPack, "email"}, {KindPlan, "personal"}, {KindPack, "community"}} {
		if got, ok := FindItem(sub, m, q[0], q[1]); ok {
			t.Errorf("%s %s found %+v", q[0], q[1], got)
		}
	}
	if _, ok := FindItem(nil, m, KindPlan, ""); ok {
		t.Error("nil subscription found an item")
	}
}

func TestRenewing(t *testing.T) {
	cases := []struct {
		live, cancel, want bool
	}{{true, false, true}, {true, true, false}, {false, false, false}}
	for _, c := range cases {
		s := &Subscription{Live: c.live, CancelAtPeriodEnd: c.cancel}
		if got := s.Renewing(); got != c.want {
			t.Errorf("live %v cancel %v: Renewing = %v", c.live, c.cancel, got)
		}
	}
}

func TestRecogniseRefuses(t *testing.T) {
	m, item := recogniseFixture(t, map[string]string{
		"example-v0/personal/usd": "price_v0personalusd",
		"example-v0/free/usd":     "price_v0freeusd",
	})
	personal := item("example-v1/personal/usd", 1, "usd")
	apps := func(q int64) Item { return item("example-v1/pack/apps/usd", q, "usd") }
	cases := map[string]*Subscription{
		"items incomplete":  {Currency: "usd", ItemsComplete: false, Items: []Item{personal}},
		"unknown price":     {Currency: "usd", ItemsComplete: true, Items: []Item{personal, {PriceID: "price_nope", Quantity: 1, Currency: "usd"}}},
		"plan qty 2":        {Currency: "usd", ItemsComplete: true, Items: []Item{item("example-v1/personal/usd", 2, "usd")}},
		"no plan item":      {Currency: "usd", ItemsComplete: true, Items: []Item{apps(1)}},
		"no items":          {Currency: "usd", ItemsComplete: true},
		"two plan items":    {Currency: "usd", ItemsComplete: true, Items: []Item{personal, personal}},
		"apps twice":        {Currency: "usd", ItemsComplete: true, Items: []Item{personal, apps(1), apps(2)}},
		"apps qty 0":        {Currency: "usd", ItemsComplete: true, Items: []Item{personal, apps(0)}},
		"apps qty 21":       {Currency: "usd", ItemsComplete: true, Items: []Item{personal, apps(21)}},
		"eur pack on usd":   {Currency: "usd", ItemsComplete: true, Items: []Item{personal, item("example-v1/pack/apps/eur", 1, "eur")}},
		"sub currency eur":  {Currency: "eur", ItemsComplete: true, Items: []Item{personal}},
		"item currency off": {Currency: "usd", ItemsComplete: true, Items: []Item{{PriceID: personal.PriceID, Quantity: 1, Currency: "eur"}}},
		"two books":         {Currency: "usd", ItemsComplete: true, Items: []Item{item("example-v0/personal/usd", 1, "usd"), apps(1)}},
		"free plan priced":  {Currency: "usd", ItemsComplete: true, Items: []Item{item("example-v0/free/usd", 1, "usd")}},
	}
	for name, sub := range cases {
		if _, err := Recognise(sub, m, exampleCatalog(t)); !errors.Is(err, ErrUnrecognised) {
			t.Errorf("%s: err = %v, want ErrUnrecognised", name, err)
		}
	}
}
