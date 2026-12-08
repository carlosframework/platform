package authority

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/inference"
)

// viewAuthority answers inference.Authority from one view, serving
// always. It exists so the compiler checks that the view covers every
// lookup the interface declares: when plan 1 adds a method, this stops
// compiling. Serving is the Reader's (the lease), not the view's; the
// production assertion is on *Reader.
type viewAuthority struct{ v *view }

var _ inference.Authority = viewAuthority{}

func (a viewAuthority) AppCredential(account, app, generation string) (inference.AppCredential, bool) {
	return a.v.appCredential(account, app, generation)
}
func (a viewAuthority) ParentLive(p inference.Parent) bool        { return a.v.parentLive(p) }
func (a viewAuthority) Alias(name string) (inference.Alias, bool) { return a.v.alias(name) }
func (a viewAuthority) AliasNames() []string                      { return a.v.aliasNames() }
func (a viewAuthority) SellPrice(al, cur string) (inference.Price, bool) {
	return a.v.sellPrice(al, cur)
}
func (a viewAuthority) VendorPrice(al string) (inference.VendorPrice, string, bool) {
	return a.v.vendorPrice(al)
}
func (a viewAuthority) Offer(al, cur string) (inference.Offer, bool) { return a.v.offer(al, cur) }
func (a viewAuthority) Serving() error                               { return nil }

// The fixture's parents and generations, named for the tests.
var (
	shopParent  = inference.Parent{Account: "shopacct", App: "shop", Incarnation: "0123456789abcdef"}
	blogParent  = inference.Parent{Account: "blogacct", App: "blog", Incarnation: "fedcba9876543210"} // environment team-a
	otherParent = inference.Parent{Account: "otheracct", App: "shop", Incarnation: "1111111111111111"}
	genA        = "aaaaaaaaaaaaaaaa"
	genB        = "bbbbbbbbbbbbbbbb"
	genC        = "cccccccccccccccc" // blog's, in environment team-a
	genD        = "dddddddddddddddd" // otheracct's
)

// viewFixture is the fixture plus a third app: otheracct's own "shop",
// so an app name appears under two accounts. It is a shape Sign and Open
// accept, so every view test runs on an object the gateway could hold.
func viewFixture(t *testing.T) Object {
	t.Helper()
	o := fixture()
	o.Apps = append(o.Apps, App{
		Account: otherParent.Account, App: otherParent.App, Incarnation: otherParent.Incarnation,
		Credentials: []Credential{{Generation: genD, Hash: strings.Repeat("d", 64)}},
	})
	mustValid(t, o)
	return o
}

func mustValid(t *testing.T, o Object) {
	t.Helper()
	if err := valid(o); err != nil {
		t.Fatalf("test object is not a valid shape: %v", err)
	}
}

func TestAppCredentialLookup(t *testing.T) {
	v := buildView(viewFixture(t))
	for _, tc := range []struct {
		name, gen string
		want      inference.Parent
		hash      string
	}{
		{"first generation", genA, shopParent, strings.Repeat("a", 64)},
		{"second generation", genB, shopParent, strings.Repeat("b", 64)},
	} {
		got, ok := v.appCredential("shopacct", "shop", tc.gen)
		want := inference.AppCredential{Parent: tc.want, Generation: tc.gen, HashHex: tc.hash}
		if !ok || got != want {
			t.Errorf("%s: appCredential = %+v, %v; want %+v, true", tc.name, got, ok, want)
		}
	}
	if got, ok := v.appCredential("otheracct", "shop", genD); !ok || got.Parent != otherParent {
		t.Errorf("otheracct/shop: appCredential = %+v, %v; want its own parent", got, ok)
	}
	for _, tc := range []struct{ name, account, app, gen string }{
		{"wrong generation", "shopacct", "shop", "eeeeeeeeeeeeeeee"},
		{"another app's generation", "shopacct", "shop", genD},
		{"wrong app", "shopacct", "blog", genA},
		{"other account's app of the same name", "otheracct", "shop", genA},
		{"own generation under another account", "shopacct", "shop", genC},
		{"empty generation", "shopacct", "shop", ""},
		{"empty everything", "", "", ""},
	} {
		if got, ok := v.appCredential(tc.account, tc.app, tc.gen); ok {
			t.Errorf("%s: appCredential(%q, %q, %q) = %+v, true; want false", tc.name, tc.account, tc.app, tc.gen, got)
		}
	}
}

func TestEnvironmentEntriesConferNothing(t *testing.T) {
	o := viewFixture(t)
	// A second owned environment of an app that also has a default
	// entry, with a credential and an incarnation of its own.
	teamParent := inference.Parent{Account: "shopacct", App: "shop", Incarnation: "2222222222222222"}
	o.Apps = append(o.Apps, App{
		Account: "shopacct", App: "shop", Environment: "team-a", Incarnation: teamParent.Incarnation,
		Credentials: []Credential{{Generation: "eeeeeeeeeeeeeeee", Hash: strings.Repeat("e", 64)}},
	})
	mustValid(t, o)
	v := buildView(o)

	if c, ok := v.appCredential("blogacct", "blog", genC); ok {
		t.Errorf("blog (environment team-a): appCredential = %+v, true; want false", c)
	}
	if v.parentLive(blogParent) {
		t.Error("blog (environment team-a): parentLive = true; want false")
	}
	if c, ok := v.appCredential("shopacct", "shop", "eeeeeeeeeeeeeeee"); ok {
		t.Errorf("shop team-a credential: appCredential = %+v, true; want false", c)
	}
	if v.parentLive(teamParent) {
		t.Error("shop team-a incarnation: parentLive = true; want false")
	}
	// The app's default entry is untouched by its environment's.
	if _, ok := v.appCredential("shopacct", "shop", genA); !ok || !v.parentLive(shopParent) {
		t.Error("shop's default entry lost its credential or its parent")
	}
	if v.envSkipped != 2 {
		t.Errorf("envSkipped = %d; want 2", v.envSkipped)
	}
}

func TestParentLiveByIncarnation(t *testing.T) {
	before := viewFixture(t)
	v1 := buildView(before)
	if !v1.parentLive(shopParent) || !v1.parentLive(otherParent) {
		t.Fatal("parentLive false for an enabled app")
	}

	// Disable and enable shop again: a new incarnation and a new key.
	after := viewFixture(t)
	reborn := shopParent
	reborn.Incarnation = "3333333333333333"
	after.Apps[0].Incarnation = reborn.Incarnation
	after.Apps[0].Credentials = []Credential{{Generation: "ffffffffffffffff", Hash: strings.Repeat("f", 64)}}
	mustValid(t, after)
	v2 := buildView(after)

	if v2.parentLive(shopParent) {
		t.Error("old incarnation live after re-enable")
	}
	if !v2.parentLive(reborn) {
		t.Error("new incarnation not live")
	}
	if _, ok := v2.appCredential("shopacct", "shop", genA); ok {
		t.Error("old incarnation's key still found after re-enable")
	}
	for _, p := range []inference.Parent{
		{Account: "shopacct", App: "shop"},
		{Account: "otheracct", App: "shop", Incarnation: shopParent.Incarnation},
		{Account: "shopacct", App: "blog", Incarnation: shopParent.Incarnation},
		{},
	} {
		if v2.parentLive(p) {
			t.Errorf("parentLive(%+v) = true; want false", p)
		}
	}
}

func TestSellPriceOnlyInCurrency(t *testing.T) {
	o := viewFixture(t)
	v := buildView(o)
	if p, ok := v.sellPrice("think", "usd"); ok {
		t.Errorf(`sellPrice("think", "usd") = %+v, true; think is sold in eur only`, p)
	}
	if p, ok := v.sellPrice("fast", "gbp"); ok {
		t.Errorf(`sellPrice("fast", "gbp") = %+v, true; want false`, p)
	}
	want := inference.Price{Version: "2026-12-01.1", Input: 6_000_000, CachedInput: 600_000, Output: 30_000_000}
	if p, ok := v.sellPrice("think", "eur"); !ok || p != want {
		t.Errorf(`sellPrice("think", "eur") = %+v, %v; want %+v`, p, ok, want)
	}
	for _, tc := range []struct{ alias, cur string }{{"nope", "eur"}, {"", "eur"}, {"fast", ""}, {"fast", "EUR"}} {
		if p, ok := v.sellPrice(tc.alias, tc.cur); ok {
			t.Errorf("sellPrice(%q, %q) = %+v, true; want false", tc.alias, tc.cur, p)
		}
	}

	// Sign accepts an empty Sell version; the view stamps the table's.
	o.Prices.ByAlias["fast"].Sell["usd"] = inference.Price{Input: 1, CachedInput: 2, Output: 3}
	mustValid(t, o)
	if p, ok := buildView(o).sellPrice("fast", "usd"); !ok || p.Version != "2026-12-01.1" {
		t.Errorf(`sellPrice with an empty sell version = %+v, %v; want the table's version`, p, ok)
	}
}

func TestVendorPriceAndVersion(t *testing.T) {
	o := viewFixture(t)
	// An alias with no row in the price table.
	o.Aliases["bare"] = inference.Alias{Name: "bare", Vendor: "openai", Model: "m",
		InputCap: 1, MaxTokensDefault: 1, MaxTokensCap: 1}
	mustValid(t, o)
	v := buildView(o)

	want := inference.VendorPrice{Input: 150_000, CachedInput: 75_000, Output: 600_000}
	if p, ver, ok := v.vendorPrice("fast"); !ok || p != want || ver != "2026-12-01.1" {
		t.Errorf(`vendorPrice("fast") = %+v, %q, %v; want %+v, "2026-12-01.1", true`, p, ver, ok, want)
	}
	for _, name := range []string{"bare", "nope", ""} {
		if p, ver, ok := v.vendorPrice(name); ok {
			t.Errorf("vendorPrice(%q) = %+v, %q, true; want false", name, p, ver)
		}
	}
	if _, ok := v.alias("bare"); !ok {
		t.Error(`alias("bare") false; an unpriced alias is still an alias`)
	}
}

func TestOfferIsOneView(t *testing.T) {
	o := viewFixture(t)
	o.Aliases["bare"] = inference.Alias{Name: "bare", Vendor: "openai", Model: "m",
		InputCap: 1, MaxTokensDefault: 1, MaxTokensCap: 1}
	mustValid(t, o)
	v := buildView(o)

	for _, tc := range []struct {
		alias, cur   string
		sold, priced bool
	}{
		{"fast", "eur", true, true},
		{"fast", "usd", true, true},
		{"think", "eur", true, true},
		{"think", "usd", false, true},
		{"bare", "eur", false, false},
	} {
		of, ok := v.offer(tc.alias, tc.cur)
		if !ok || of.Sold != tc.sold || of.Priced != tc.priced {
			t.Errorf("offer(%q, %q) = ok %v, sold %v, priced %v; want true, %v, %v",
				tc.alias, tc.cur, ok, of.Sold, of.Priced, tc.sold, tc.priced)
			continue
		}
		al, _ := v.alias(tc.alias)
		sell, _ := v.sellPrice(tc.alias, tc.cur)
		vp, ver, _ := v.vendorPrice(tc.alias)
		want := inference.Offer{Alias: al, Sell: sell, Sold: tc.sold, Vendor: vp, VendorVersion: ver, Priced: tc.priced}
		if !reflect.DeepEqual(of, want) {
			t.Errorf("offer(%q, %q) = %+v; want the view's own lookups %+v", tc.alias, tc.cur, of, want)
		}
	}
	if of, ok := v.offer("nope", "eur"); ok {
		t.Errorf(`offer("nope") = %+v, true; want false`, of)
	}
}

func TestAliasNamesSorted(t *testing.T) {
	o := viewFixture(t)
	for _, n := range []string{"zeta", "alpha", "m.1"} {
		o.Aliases[n] = inference.Alias{Name: n, Vendor: "openai", Model: "m",
			InputCap: 1, MaxTokensDefault: 1, MaxTokensCap: 1}
	}
	mustValid(t, o)
	want := []string{"alpha", "fast", "m.1", "think", "zeta"}
	if got := buildView(o).aliasNames(); !slices.Equal(got, want) {
		t.Errorf("aliasNames = %v; want %v", got, want)
	}
	var nilView *view
	if got := nilView.aliasNames(); len(got) != 0 {
		t.Errorf("nil view aliasNames = %v; want none", got)
	}
}

type revokedCase struct {
	name string
	next func(o *Object) // changes the prev object into the next one
	p    inference.Parent
	cut  bool
}

func TestRevokedPredicate(t *testing.T) {
	for _, tc := range []revokedCase{
		{"parent removed", func(o *Object) { o.Apps = slices.Delete(o.Apps, 0, 1) }, shopParent, true},
		{"generation removed, parent kept", func(o *Object) { o.Apps[0].Credentials = o.Apps[0].Credentials[:1] }, shopParent, true},
		{"generation added", func(o *Object) {
			o.Apps[0].Credentials = append(o.Apps[0].Credentials, Credential{Generation: "9999999999999999", Hash: strings.Repeat("9", 64)})
		}, shopParent, false},
		{"generation replaced", func(o *Object) {
			o.Apps[0].Credentials[1] = Credential{Generation: "9999999999999999", Hash: strings.Repeat("9", 64)}
		}, shopParent, true},
		{"re-enabled: old incarnation", func(o *Object) { o.Apps[0].Incarnation = "3333333333333333" }, shopParent, true},
		{"re-enabled: new incarnation", func(o *Object) { o.Apps[0].Incarnation = "3333333333333333" },
			inference.Parent{Account: "shopacct", App: "shop", Incarnation: "3333333333333333"}, false},
		{"unchanged parent beside a removed one", func(o *Object) { o.Apps = slices.Delete(o.Apps, 0, 1) }, otherParent, false},
		{"unrelated parent", func(o *Object) { o.Apps = slices.Delete(o.Apps, 0, 1) },
			inference.Parent{Account: "nobody", App: "shop", Incarnation: "4444444444444444"}, false},
		{"unchanged object", func(*Object) {}, shopParent, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prevObj, nextObj := viewFixture(t), viewFixture(t)
			tc.next(&nextObj)
			mustValid(t, nextObj)
			if got := revoked(buildView(prevObj), buildView(nextObj))(tc.p); got != tc.cut {
				t.Errorf("revoked(%+v) = %v; want %v", tc.p, got, tc.cut)
			}
		})
	}
	t.Run("prev nil: nothing cut", func(t *testing.T) {
		match := revoked(nil, buildView(viewFixture(t)))
		for _, p := range []inference.Parent{shopParent, otherParent, blogParent, {}} {
			if match(p) {
				t.Errorf("revoked(nil, v)(%+v) = true; want false", p)
			}
		}
	})
	t.Run("next nil: every held parent cut", func(t *testing.T) {
		match := revoked(buildView(viewFixture(t)), nil)
		if !match(shopParent) || !match(otherParent) {
			t.Error("a parent held in prev survives a nil next view")
		}
		if match(blogParent) {
			t.Error("a parent prev never held (environment entry) is cut")
		}
	})
}

func TestNilViewAnswersFalse(t *testing.T) {
	var v *view
	if _, ok := v.appCredential("shopacct", "shop", genA); ok {
		t.Error("appCredential true")
	}
	if v.parentLive(shopParent) {
		t.Error("parentLive true")
	}
	if _, ok := v.alias("fast"); ok {
		t.Error("alias true")
	}
	if _, ok := v.sellPrice("fast", "eur"); ok {
		t.Error("sellPrice true")
	}
	if _, _, ok := v.vendorPrice("fast"); ok {
		t.Error("vendorPrice true")
	}
	if _, ok := v.offer("fast", "eur"); ok {
		t.Error("offer true")
	}
	if n := v.aliasNames(); len(n) != 0 {
		t.Errorf("aliasNames = %v", n)
	}
	if revoked(nil, nil)(shopParent) {
		t.Error("revoked(nil, nil) cut a parent")
	}
}

// The view is immutable after build: neither the object it was built
// from nor a value a lookup returned can change what it answers.
func TestViewIsACopy(t *testing.T) {
	o := viewFixture(t)
	v := buildView(o)

	o.Apps[0].Credentials[0].Hash = strings.Repeat("0", 64)
	o.Apps[0].Incarnation = "5555555555555555"
	think := o.Aliases["think"]
	think.ReasoningEfforts[0] = "zzz"
	o.Aliases["think"] = think
	o.Prices.ByAlias["fast"].Sell["eur"] = inference.Price{}
	o.Prices.Version = "changed"
	o.Accounts["shopacct"] = AccountState{Currency: "gbp"}
	o.Credits[0].Amount = 1

	if c, _ := v.appCredential("shopacct", "shop", genA); c.HashHex != strings.Repeat("a", 64) || c.Parent != shopParent {
		t.Errorf("credential changed with the source object: %+v", c)
	}
	if al, _ := v.alias("think"); al.ReasoningEfforts[0] != "low" {
		t.Errorf("alias changed with the source object: %v", al.ReasoningEfforts)
	}
	if p, _ := v.sellPrice("fast", "eur"); p.Input != 300_000 || p.Version != "2026-12-01.1" {
		t.Errorf("sell price changed with the source object: %+v", p)
	}
	if !reflect.DeepEqual(v.obj, viewFixture(t)) {
		t.Error("v.obj changed with the source object")
	}

	al, _ := v.alias("think")
	al.ReasoningEfforts[0] = "zzz"
	of, _ := v.offer("think", "eur")
	of.Alias.ReasoningEfforts[1] = "zzz"
	if again, _ := v.alias("think"); !slices.Equal(again.ReasoningEfforts, []string{"low", "high"}) {
		t.Errorf("a returned alias reaches the view: %v", again.ReasoningEfforts)
	}
}

// valid refuses two default entries for one app and a repeated
// generation, so a verified object never collides on credKey. buildView
// still fails closed if handed one: the colliding key is found nowhere,
// and a parent left with no key is not live.
func TestCredentialCollisionFailsClosed(t *testing.T) {
	o := viewFixture(t)
	twin := inference.Parent{Account: "shopacct", App: "shop", Incarnation: "6666666666666666"}
	o.Apps = append(o.Apps, App{
		Account: twin.Account, App: twin.App, Incarnation: twin.Incarnation,
		Credentials: []Credential{{Generation: genA, Hash: strings.Repeat("6", 64)}},
	})
	if valid(o) == nil {
		t.Fatal("valid accepts two default entries for one app; this test assumes it refuses them")
	}
	v := buildView(o)
	if c, ok := v.appCredential("shopacct", "shop", genA); ok {
		t.Errorf("colliding key found: %+v", c)
	}
	if v.parentLive(twin) {
		t.Error("a parent whose only key collided is live")
	}
	if _, ok := v.appCredential("shopacct", "shop", genB); !ok || !v.parentLive(shopParent) {
		t.Error("the uncontested key of shop was lost")
	}
}
