package authority

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference"
	"github.com/carlosframework/platform/internal/inference/store"
)

// t0 is the fixture's signing instant; now is inside its lifetime.
var (
	t0  = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	now = t0.Add(time.Minute)
)

// testKey is a deterministic signing key; seed tells two keys apart.
func testKey(seed byte) (ed25519.PublicKey, ed25519.PrivateKey) {
	priv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize))
	return priv.Public().(ed25519.PublicKey), priv
}

// fixture is a full, valid object: two apps, two aliases (one
// reasoning), prices in eur and usd, two accounts and three credits, one
// of them negative. Every call builds fresh maps and slices.
func fixture() Object {
	return Object{
		V:          1,
		Revision:   7,
		SignedAt:   t0,
		ExpiresAt:  t0.Add(Lifetime),
		GatewayBox: "g-0123456789abcdef0123",
		Apps: []App{
			{
				Account: "shopacct", App: "shop", Environment: "", Incarnation: "0123456789abcdef",
				Credentials: []Credential{
					{Generation: "aaaaaaaaaaaaaaaa", Hash: strings.Repeat("a", 64)},
					{Generation: "bbbbbbbbbbbbbbbb", Hash: strings.Repeat("b", 64)},
				},
				Regions: []string{"eu-west-1"},
			},
			{
				Account: "blogacct", App: "blog", Environment: "team-a", Incarnation: "fedcba9876543210",
				Credentials: []Credential{{Generation: "cccccccccccccccc", Hash: strings.Repeat("c", 64)}},
			},
		},
		Aliases: map[string]inference.Alias{
			"fast": {Name: "fast", Vendor: "openai", Model: "gpt-5-mini",
				InputCap: 128_000, MaxTokensDefault: 4_096, MaxTokensCap: 16_384},
			"think": {Name: "think", Vendor: "my-vendor2", Model: "org/think:v1.5",
				InputCap: 200_000, MaxTokensDefault: 8_192, MaxTokensCap: 32_768,
				Reasoning: true, ReasoningEfforts: []string{"low", "high"}, ReasoningInCap: true},
		},
		Prices: Prices{Version: "2026-12-01.1", ByAlias: map[string]AliasPrices{
			"fast": {
				VendorUSD: inference.VendorPrice{Input: 150_000, CachedInput: 75_000, Output: 600_000},
				Sell: map[string]inference.Price{
					"eur": {Version: "2026-12-01.1", Input: 300_000, CachedInput: 150_000, Output: 1_200_000},
					"usd": {Version: "2026-12-01.1", Input: 320_000, CachedInput: 160_000, Output: 1_300_000},
				},
			},
			"think": {
				VendorUSD: inference.VendorPrice{Input: 3_000_000, CachedInput: 300_000, Output: 15_000_000},
				Sell: map[string]inference.Price{
					"eur": {Version: "2026-12-01.1", Input: 6_000_000, CachedInput: 600_000, Output: 30_000_000},
				},
			},
		}},
		Accounts: map[string]AccountState{"shopacct": {Currency: "eur"}, "blogacct": {Currency: "usd"}},
		Credits: []Credit{
			{ID: strings.Repeat("1", 32), Account: "shopacct", Currency: "eur", Amount: 10_000_000, At: t0.Add(-48 * time.Hour)},
			{ID: strings.Repeat("2", 32), Account: "blogacct", Currency: "usd", Amount: 5_000_000, At: t0.Add(-24 * time.Hour)},
			{ID: strings.Repeat("3", 32), Account: "shopacct", Currency: "eur", Amount: -2_000_000, At: t0.Add(-time.Hour)},
		},
	}
}

// signUnchecked signs o as Sign does but skips valid() and the size
// check, so a test can hand the gateway what the console never would.
func signUnchecked(t testing.TB, priv ed25519.PrivateKey, o Object) []byte {
	t.Helper()
	payload, err := encodePayload(o)
	if err != nil {
		t.Fatalf("encodePayload: %v", err)
	}
	return sealUnder(t, priv, Domain, payload)
}

// sealUnder wraps payload signed over domain + base64(payload). An empty
// domain is the release records' bare-base64 form.
func sealUnder(t testing.TB, priv ed25519.PrivateKey, domain string, payload []byte) []byte {
	t.Helper()
	b64 := base64.StdEncoding.EncodeToString(payload)
	wire, err := json.Marshal(map[string]string{
		"payload": b64,
		"sig":     base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(domain+b64))),
	})
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

// genericPayload is the fixture's payload as plain JSON values, numbers
// kept exact, so a test can add a field anywhere and re-sign it.
func genericPayload(t *testing.T) map[string]any {
	t.Helper()
	payload, err := encodePayload(fixture())
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

func marshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func obj(m map[string]any, path ...string) map[string]any {
	for _, k := range path {
		m = m[k].(map[string]any)
	}
	return m
}

func first(m map[string]any, key string) map[string]any { return m[key].([]any)[0].(map[string]any) }

func TestObjectRoundTrip(t *testing.T) {
	pub, priv := testKey(1)
	for _, tc := range []struct {
		name string
		o    Object
	}{
		{"full", fixture()},
		{"unset box, no prices", func() Object {
			o := fixture()
			o.GatewayBox = ""
			o.Prices = Prices{ByAlias: map[string]AliasPrices{}}
			return o
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire, err := Sign(priv, tc.o)
			if err != nil {
				t.Fatalf("Sign: %v", err)
			}
			got, err := Verify(pub, wire, now)
			if err != nil {
				t.Fatalf("Verify: %v", err)
			}
			if !reflect.DeepEqual(got, tc.o) {
				t.Errorf("round trip differs:\n got %+v\nwant %+v", got, tc.o)
			}
		})
	}
}

func keysOf(m map[string]json.RawMessage) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func TestWireShapeIsSpec7(t *testing.T) {
	_, priv := testKey(1)
	wire, err := Sign(priv, fixture())
	if err != nil {
		t.Fatal(err)
	}
	var w map[string]json.RawMessage
	if err := json.Unmarshal(wire, &w); err != nil {
		t.Fatal(err)
	}
	if got := keysOf(w); !reflect.DeepEqual(got, []string{"payload", "sig"}) {
		t.Fatalf("wrapper keys %v", got)
	}
	var b64 string
	if err := json.Unmarshal(w["payload"], &b64); err != nil {
		t.Fatal(err)
	}
	payload, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatal(err)
	}
	// raw walks the payload as nested raw objects.
	raw := func(t *testing.T, b json.RawMessage) map[string]json.RawMessage {
		t.Helper()
		var m map[string]json.RawMessage
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("%s: %v", b, err)
		}
		return m
	}
	rawList := func(t *testing.T, b json.RawMessage) []json.RawMessage {
		t.Helper()
		var l []json.RawMessage
		if err := json.Unmarshal(b, &l); err != nil {
			t.Fatalf("%s: %v", b, err)
		}
		return l
	}
	top := raw(t, payload)
	apps := rawList(t, top["apps"])
	aliases := raw(t, top["aliases"])
	prices := raw(t, top["prices"])
	fast := raw(t, prices["fast"])
	sell := raw(t, fast["sell"])
	credits := rawList(t, top["credits"])
	accounts := raw(t, top["accounts"])

	for _, tc := range []struct {
		name string
		m    map[string]json.RawMessage
		want string
	}{
		{"top", top, "accounts aliases apps credits expires_at gateway_box prices revision signed_at v"},
		{"apps[0]", raw(t, apps[0]), "account app credentials environment incarnation regions"},
		{"apps[0].credentials[0]", raw(t, rawList(t, raw(t, apps[0])["credentials"])[0]), "generation hash"},
		{"aliases.fast", raw(t, aliases["fast"]), "input_cap max_tokens_cap max_tokens_default model reasoning reasoning_efforts reasoning_in_cap vendor"},
		{"prices", prices, "fast think version"},
		{"prices.fast", fast, "sell vendor_usd"},
		{"prices.fast.vendor_usd", raw(t, fast["vendor_usd"]), "cached_input input output"},
		{"prices.fast.sell", sell, "eur usd"},
		{"prices.fast.sell.eur", raw(t, sell["eur"]), "cached_input input output"},
		{"accounts.shopacct", raw(t, accounts["shopacct"]), "currency"},
		{"credits[0]", raw(t, credits[0]), "account amount at currency id"},
	} {
		if got := strings.Join(keysOf(tc.m), " "); got != tc.want {
			t.Errorf("%s keys = %q, want %q", tc.name, got, tc.want)
		}
	}

	// Money is a JSON string of integer micro-units, never a number and
	// never ParseMicro's major units.
	for _, tc := range []struct {
		name string
		v    json.RawMessage
		want string
	}{
		{"prices.fast.vendor_usd.input", raw(t, fast["vendor_usd"])["input"], `"150000"`},
		{"prices.fast.sell.eur.output", raw(t, sell["eur"])["output"], `"1200000"`},
		{"prices.fast.sell.usd.cached_input", raw(t, sell["usd"])["cached_input"], `"160000"`},
		{"credits[2].amount", raw(t, credits[2])["amount"], `"-2000000"`},
		{"prices.version", prices["version"], `"2026-12-01.1"`},
		{"v", top["v"], `1`},
		{"revision", top["revision"], `7`},
		{"signed_at", top["signed_at"], `"2026-12-01T10:00:00Z"`},
	} {
		if string(tc.v) != tc.want {
			t.Errorf("%s = %s, want %s", tc.name, tc.v, tc.want)
		}
	}
}

// shapeRows is one row per rule valid() checks itself, each a mutation
// of a valid fixture.
var shapeRows = []struct {
	name string
	mut  func(o *Object)
}{
	{"v 0", func(o *Object) { o.V = 0 }},
	{"v 2", func(o *Object) { o.V = 2 }},
	{"revision 0", func(o *Object) { o.Revision = 0 }},
	{"revision above MaxInt64 (F1)", func(o *Object) { o.Revision = math.MaxInt64 + 1 }},
	{"signed_at zero", func(o *Object) { o.SignedAt = time.Time{} }},
	{"expires_at before signed_at", func(o *Object) { o.ExpiresAt = o.SignedAt.Add(-time.Second) }},
	{"gateway_box with ..", func(o *Object) { o.GatewayBox = "g..x" }},
	{"gateway_box leading hyphen", func(o *Object) { o.GatewayBox = "-box" }},
	{"gateway_box with slash", func(o *Object) { o.GatewayBox = "a/b" }},
	{"gateway_box 129 characters", func(o *Object) { o.GatewayBox = strings.Repeat("a", 129) }},
	{"app account shape", func(o *Object) { o.Apps[0].Account = "Shop" }},
	{"app name shape", func(o *Object) { o.Apps[0].App = "1shop" }},
	{"app environment default", func(o *Object) { o.Apps[0].Environment = "default" }},
	{"app environment shape", func(o *Object) { o.Apps[0].Environment = "Team_A" }},
	{"incarnation shape", func(o *Object) { o.Apps[0].Incarnation = "0123456789ABCDEF" }},
	{"no credentials (F10)", func(o *Object) { o.Apps[1].Credentials = nil }},
	{"five credentials", func(o *Object) {
		for _, g := range []string{"1", "2", "3"} {
			o.Apps[0].Credentials = append(o.Apps[0].Credentials, Credential{Generation: strings.Repeat(g, 16), Hash: strings.Repeat("d", 64)})
		}
	}},
	{"duplicate generation (F10)", func(o *Object) { o.Apps[0].Credentials[1].Generation = o.Apps[0].Credentials[0].Generation }},
	{"generation shape", func(o *Object) { o.Apps[0].Credentials[0].Generation = "aaaa" }},
	{"hash upper case", func(o *Object) { o.Apps[0].Credentials[0].Hash = strings.Repeat("A", 64) }},
	{"second entry for account, app, environment", func(o *Object) {
		dup := o.Apps[0]
		dup.Incarnation = "1111111111111111"
		o.Apps = append(o.Apps, dup)
	}},
	{"region shape (F11)", func(o *Object) { o.Apps[0].Regions = []string{"EU"} }},
	{"duplicate region (F11)", func(o *Object) { o.Apps[0].Regions = []string{"eu-west-1", "eu-west-1"} }},
	{"33 regions (F11)", func(o *Object) {
		o.Apps[0].Regions = nil
		for i := range 33 {
			o.Apps[0].Regions = append(o.Apps[0].Regions, fmt.Sprintf("r%d", i))
		}
	}},
	{"alias rule", func(o *Object) { a := o.Aliases["fast"]; a.Model = ""; o.Aliases["fast"] = a }},
	{"prices version empty (F2)", func(o *Object) { o.Prices.Version = "" }},
	{"price rule", func(o *Object) { o.Prices.ByAlias["fast"].Sell["jpy"] = inference.Price{Version: o.Prices.Version} }},
	{"account key shape", func(o *Object) { o.Accounts["X"] = AccountState{Currency: "eur"} }},
	{"account currency", func(o *Object) { o.Accounts["shopacct"] = AccountState{Currency: "jpy"} }},
	{"credit id shape", func(o *Object) { o.Credits[0].ID = strings.Repeat("A", 32) }},
	{"credit id repeated", func(o *Object) { o.Credits[2].ID = o.Credits[0].ID }},
	{"credit account shape", func(o *Object) { o.Credits[0].Account = "a" }},
	{"credit account not in accounts", func(o *Object) { o.Credits[0].Account = "otheracct" }},
	{"credit currency differs from account's", func(o *Object) { o.Credits[0].Currency = "usd" }},
	{"credit currency jpy", func(o *Object) { o.Credits[0].Currency = "jpy" }},
	{"credit amount 0", func(o *Object) { o.Credits[0].Amount = 0 }},
	{"credit amount above MaxAmount (F1)", func(o *Object) { o.Credits[0].Amount = store.MaxAmount + 1 }},
	{"credit amount below -MaxAmount (F1)", func(o *Object) { o.Credits[2].Amount = -store.MaxAmount - 1 }},
	{"credit at zero", func(o *Object) { o.Credits[0].At = time.Time{} }},
	{"credit at outside Unix nanoseconds (F1)", func(o *Object) { o.Credits[0].At = time.Date(2300, 1, 1, 0, 0, 0, 0, time.UTC) }},
}

func TestShapeRefusals(t *testing.T) {
	pub, priv := testKey(1)
	for _, tc := range shapeRows {
		t.Run(tc.name, func(t *testing.T) {
			o := fixture()
			tc.mut(&o)
			if _, err := Sign(priv, o); !errors.Is(err, ErrInvalid) {
				t.Errorf("Sign = %v, want ErrInvalid", err)
			}
			if _, err := Verify(pub, signUnchecked(t, priv, o), now); !errors.Is(err, ErrUnverifiable) {
				t.Errorf("Verify of hand-signed = %v, want ErrUnverifiable", err)
			}
		})
	}
	// F9: the wire carries one price version, so a sell price with another
	// cannot be signed, and cannot even be written: hand-signed, it comes
	// back carrying the table's version.
	t.Run("sell version differs (F9)", func(t *testing.T) {
		o := fixture()
		p := o.Prices.ByAlias["fast"].Sell["eur"]
		p.Version = "other"
		o.Prices.ByAlias["fast"].Sell["eur"] = p
		if _, err := Sign(priv, o); !errors.Is(err, ErrInvalid) {
			t.Errorf("Sign = %v, want ErrInvalid", err)
		}
		got, err := Verify(pub, signUnchecked(t, priv, o), now)
		if err != nil || !reflect.DeepEqual(got, fixture()) {
			t.Errorf("Verify of hand-signed = %v; want the fixture, the table's version restored", err)
		}
	})
}

func TestShapeEdgesAccepted(t *testing.T) {
	pub, priv := testKey(1)
	for _, tc := range []struct {
		name string
		mut  func(o *Object)
	}{
		{"credit amount MaxAmount", func(o *Object) { o.Credits[0].Amount = store.MaxAmount }},
		{"credit amount -MaxAmount", func(o *Object) { o.Credits[2].Amount = -store.MaxAmount }},
		{"revision MaxInt64", func(o *Object) { o.Revision = math.MaxInt64 }},
		{"four credentials", func(o *Object) {
			for _, g := range []string{"1", "2"} {
				o.Apps[0].Credentials = append(o.Apps[0].Credentials, Credential{Generation: strings.Repeat(g, 16), Hash: strings.Repeat("d", 64)})
			}
		}},
		{"32 regions", func(o *Object) {
			o.Apps[0].Regions = nil
			for i := range 32 {
				o.Apps[0].Regions = append(o.Apps[0].Regions, fmt.Sprintf("r%d", i))
			}
		}},
		{"128-character box label", func(o *Object) { o.GatewayBox = strings.Repeat("a", 128) }},
		{"same app in two environments", func(o *Object) {
			e := o.Apps[0]
			e.Environment = "team-b"
			e.Credentials = []Credential{{Generation: "dddddddddddddddd", Hash: strings.Repeat("d", 64)}}
			o.Apps = append(o.Apps, e)
		}},
		{"empty sell version", func(o *Object) {
			p := o.Prices.ByAlias["fast"].Sell["eur"]
			p.Version = ""
			o.Prices.ByAlias["fast"].Sell["eur"] = p
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := fixture()
			tc.mut(&o)
			wire, err := Sign(priv, o)
			if err != nil {
				t.Fatalf("Sign: %v", err)
			}
			if _, err := Verify(pub, wire, now); err != nil {
				t.Errorf("Verify: %v", err)
			}
		})
	}
}

func TestUnknownFieldRefused(t *testing.T) {
	pub, priv := testKey(1)
	// The unchanged generic payload verifies, so each row's refusal is
	// its extra field's doing.
	if _, err := Verify(pub, sealUnder(t, priv, Domain, marshal(t, genericPayload(t))), now); err != nil {
		t.Fatalf("baseline: %v", err)
	}
	for _, tc := range []struct {
		name string
		add  func(m map[string]any)
	}{
		{"top-level grants", func(m map[string]any) { m["grants"] = []any{} }},
		{"aliases.fast.tools", func(m map[string]any) { obj(m, "aliases", "fast")["tools"] = true }},
		{"prices.fast.discount", func(m map[string]any) { obj(m, "prices", "fast")["discount"] = "5" }},
		{"prices.fast.vendor_usd.batch", func(m map[string]any) { obj(m, "prices", "fast", "vendor_usd")["batch"] = "1" }},
		{"prices.fast.sell.eur.batch", func(m map[string]any) { obj(m, "prices", "fast", "sell", "eur")["batch"] = "1" }},
		{"apps[0].scopes", func(m map[string]any) { first(m, "apps")["scopes"] = []any{"admin"} }},
		{"apps[0].credentials[0].scope", func(m map[string]any) { first(first(m, "apps"), "credentials")["scope"] = "admin" }},
		{"accounts.shopacct.limit", func(m map[string]any) { obj(m, "accounts", "shopacct")["limit"] = "0" }},
		{"credits[0].note", func(m map[string]any) { first(m, "credits")["note"] = "x" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := genericPayload(t)
			tc.add(m)
			if _, err := Verify(pub, sealUnder(t, priv, Domain, marshal(t, m)), now); !errors.Is(err, ErrUnverifiable) {
				t.Errorf("Verify = %v, want ErrUnverifiable", err)
			}
		})
	}
	t.Run("second JSON value after the payload", func(t *testing.T) {
		payload := append(marshal(t, genericPayload(t)), []byte(` {}`)...)
		if _, err := Verify(pub, sealUnder(t, priv, Domain, payload), now); !errors.Is(err, ErrUnverifiable) {
			t.Errorf("Verify = %v, want ErrUnverifiable", err)
		}
	})
	t.Run("wrapper field", func(t *testing.T) {
		wire, err := Sign(priv, fixture())
		if err != nil {
			t.Fatal(err)
		}
		var w map[string]any
		if err := json.Unmarshal(wire, &w); err != nil {
			t.Fatal(err)
		}
		w["key"] = "scoped"
		if _, err := Verify(pub, marshal(t, w), now); !errors.Is(err, ErrUnverifiable) {
			t.Errorf("Verify = %v, want ErrUnverifiable", err)
		}
	})
}

func validAlias() inference.Alias {
	return inference.Alias{Name: "fast", Vendor: "openai", Model: "gpt-5-mini",
		InputCap: 128_000, MaxTokensDefault: 4_096, MaxTokensCap: 16_384}
}

// aliasRefusals is every ValidateAlias refusal row; TestValidateAlias and
// TestSignUsesSharedValidators share it.
var aliasRefusals = []struct {
	name string
	mut  func(a *inference.Alias)
}{
	{"name version", func(a *inference.Alias) { a.Name = "version" }},
	{"name Fast", func(a *inference.Alias) { a.Name = "Fast" }},
	{"name empty", func(a *inference.Alias) { a.Name = "" }},
	{"name 65 characters", func(a *inference.Alias) { a.Name = "f" + strings.Repeat("a", 64) }},
	{"vendor open_ai", func(a *inference.Alias) { a.Vendor = "open_ai" }},
	{"vendor empty", func(a *inference.Alias) { a.Vendor = "" }},
	{"model empty", func(a *inference.Alias) { a.Model = "" }},
	{"model 129 characters", func(a *inference.Alias) { a.Model = strings.Repeat("m", 129) }},
	{"model with a space", func(a *inference.Alias) { a.Model = "gpt 5" }},
	{"9 efforts", func(a *inference.Alias) {
		a.Reasoning, a.ReasoningInCap = true, true
		a.ReasoningEfforts = strings.Split("a b c d e f g h i", " ")
	}},
	{"effort High", func(a *inference.Alias) {
		a.Reasoning, a.ReasoningInCap, a.ReasoningEfforts = true, true, []string{"High"}
	}},
	{"effort 17 characters", func(a *inference.Alias) {
		a.Reasoning, a.ReasoningInCap, a.ReasoningEfforts = true, true, []string{strings.Repeat("e", 17)}
	}},
	{"reasoning without efforts", func(a *inference.Alias) { a.Reasoning, a.ReasoningInCap = true, true }},
	{"reasoning without reasoning_in_cap", func(a *inference.Alias) {
		a.Reasoning, a.ReasoningEfforts = true, []string{"low"}
	}},
	{"efforts without reasoning", func(a *inference.Alias) { a.ReasoningEfforts = []string{"low"} }},
	{"input_cap 0", func(a *inference.Alias) { a.InputCap = 0 }},
	{"input_cap above MaxAliasTokens (F2)", func(a *inference.Alias) { a.InputCap = MaxAliasTokens + 1 }},
	{"max_tokens_default 0", func(a *inference.Alias) { a.MaxTokensDefault = 0 }},
	{"max_tokens_cap 0", func(a *inference.Alias) { a.MaxTokensCap, a.MaxTokensDefault = 0, 0 }},
	{"max_tokens_cap above MaxAliasTokens (F2)", func(a *inference.Alias) { a.MaxTokensCap = MaxAliasTokens + 1 }},
	{"max_tokens_default above max_tokens_cap", func(a *inference.Alias) { a.MaxTokensDefault = a.MaxTokensCap + 1 }},
}

func TestValidateAlias(t *testing.T) {
	for _, tc := range []struct {
		name string
		mut  func(a *inference.Alias)
	}{
		{"plain", func(*inference.Alias) {}},
		{"reasoning with 8 efforts", func(a *inference.Alias) {
			a.Reasoning, a.ReasoningInCap = true, true
			a.ReasoningEfforts = strings.Split("a b c d e f g h", " ")
		}},
		{"caps at MaxAliasTokens", func(a *inference.Alias) {
			a.InputCap, a.MaxTokensDefault, a.MaxTokensCap = MaxAliasTokens, MaxAliasTokens, MaxAliasTokens
		}},
		{"128-character model", func(a *inference.Alias) { a.Model = strings.Repeat("m", 128) }},
		{"64-character name", func(a *inference.Alias) { a.Name = "f" + strings.Repeat("a", 63) }},
	} {
		a := validAlias()
		tc.mut(&a)
		if err := ValidateAlias(a); err != nil {
			t.Errorf("%s: ValidateAlias = %v, want nil", tc.name, err)
		}
	}
	for _, tc := range aliasRefusals {
		a := validAlias()
		tc.mut(&a)
		if err := ValidateAlias(a); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: ValidateAlias = %v, want ErrInvalid", tc.name, err)
		}
	}
}

func validPrices() (Prices, map[string]inference.Alias) {
	o := fixture()
	return o.Prices, o.Aliases
}

// priceRefusals is every ValidatePrices refusal row; TestValidatePrices
// and TestSignUsesSharedValidators share it.
var priceRefusals = []struct {
	name string
	mut  func(p *Prices)
}{
	{"price for an alias not in aliases", func(p *Prices) { p.ByAlias["slow"] = p.ByAlias["fast"] }},
	{"jpy sell key", func(p *Prices) { p.ByAlias["fast"].Sell["jpy"] = inference.Price{Version: p.Version} }},
	{"negative vendor amount", func(p *Prices) {
		ap := p.ByAlias["fast"]
		ap.VendorUSD.CachedInput = -1
		p.ByAlias["fast"] = ap
	}},
	{"negative sell amount", func(p *Prices) {
		s := p.ByAlias["fast"].Sell["eur"]
		s.Output = -1
		p.ByAlias["fast"].Sell["eur"] = s
	}},
	{"vendor amount above MaxAmount (F2)", func(p *Prices) {
		ap := p.ByAlias["fast"]
		ap.VendorUSD.Output = store.MaxAmount + 1
		p.ByAlias["fast"] = ap
	}},
	{"sell amount above MaxAmount (F2)", func(p *Prices) {
		s := p.ByAlias["fast"].Sell["usd"]
		s.Input = store.MaxAmount + 1
		p.ByAlias["fast"].Sell["usd"] = s
	}},
	{"version empty (F2)", func(p *Prices) { p.Version = "" }},
	{"version with a space (F2)", func(p *Prices) { p.Version = "v 1" }},
	{"version 65 characters (F2)", func(p *Prices) { p.Version = strings.Repeat("v", 65) }},
	{"bad version without prices (F2)", func(p *Prices) { p.ByAlias = map[string]AliasPrices{}; p.Version = "v/1" }},
	{"sell version differs (F9)", func(p *Prices) {
		s := p.ByAlias["think"].Sell["eur"]
		s.Version = "older"
		p.ByAlias["think"].Sell["eur"] = s
	}},
}

func TestValidatePrices(t *testing.T) {
	for _, tc := range []struct {
		name string
		mut  func(p *Prices)
	}{
		{"fixture", func(*Prices) {}},
		{"empty table, empty version", func(p *Prices) { *p = Prices{} }},
		{"amounts 0 and MaxAmount", func(p *Prices) {
			ap := p.ByAlias["fast"]
			ap.VendorUSD = inference.VendorPrice{Input: 0, CachedInput: store.MaxAmount, Output: store.MaxAmount}
			p.ByAlias["fast"] = ap
			ap.Sell["eur"] = inference.Price{Version: p.Version, Input: store.MaxAmount}
		}},
		{"gbp sell", func(p *Prices) { p.ByAlias["fast"].Sell["gbp"] = inference.Price{Version: p.Version, Input: 1} }},
		{"alias with no sell price", func(p *Prices) {
			ap := p.ByAlias["think"]
			ap.Sell = nil
			p.ByAlias["think"] = ap
		}},
	} {
		p, aliases := validPrices()
		tc.mut(&p)
		if err := ValidatePrices(p, aliases); err != nil {
			t.Errorf("%s: ValidatePrices = %v, want nil", tc.name, err)
		}
	}
	for _, tc := range priceRefusals {
		p, aliases := validPrices()
		tc.mut(&p)
		if err := ValidatePrices(p, aliases); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: ValidatePrices = %v, want ErrInvalid", tc.name, err)
		}
	}
}

func TestSignUsesSharedValidators(t *testing.T) {
	_, priv := testKey(1)
	check := func(t *testing.T, o Object, want error) {
		t.Helper()
		if want == nil {
			t.Fatal("the validator accepted the row")
		}
		_, err := Sign(priv, o)
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("Sign = %v, want ErrInvalid", err)
		}
		if !strings.Contains(err.Error(), want.Error()) {
			t.Errorf("Sign = %q, want it to contain the validator's %q", err, want)
		}
	}
	for _, tc := range aliasRefusals {
		t.Run("alias/"+tc.name, func(t *testing.T) {
			o := fixture()
			a := o.Aliases["fast"]
			tc.mut(&a)
			// The alias stays filed under its own name, and keeps its
			// price under that name, so only the alias rule is broken.
			delete(o.Aliases, "fast")
			o.Aliases[a.Name] = a
			ap := o.Prices.ByAlias["fast"]
			delete(o.Prices.ByAlias, "fast")
			if a.Name != "version" {
				o.Prices.ByAlias[a.Name] = ap
			}
			check(t, o, ValidateAlias(a))
		})
	}
	for _, tc := range priceRefusals {
		t.Run("prices/"+tc.name, func(t *testing.T) {
			o := fixture()
			tc.mut(&o.Prices)
			check(t, o, ValidatePrices(o.Prices, o.Aliases))
		})
	}
	t.Run("alias filed under another key", func(t *testing.T) {
		o := fixture()
		o.Aliases["quick"] = o.Aliases["fast"]
		if _, err := Sign(priv, o); !errors.Is(err, ErrInvalid) {
			t.Errorf("Sign = %v, want ErrInvalid", err)
		}
	})
}

func TestMicroWire(t *testing.T) {
	decode := func(v string) (wirePrice, error) {
		var p wirePrice
		err := strictUnmarshal([]byte(`{"input":`+v+`,"cached_input":"0","output":"0"}`), &p)
		return p, err
	}
	for _, tc := range []struct {
		in   string
		want inference.Micro
	}{
		{`"12"`, 12},
		{`"-5"`, -5},
		{`"0"`, 0},
		{`"9223372036854775807"`, math.MaxInt64},
	} {
		p, err := decode(tc.in)
		if err != nil || p.Input != tc.want {
			t.Errorf("%s: got %d, %v; want %d", tc.in, p.Input, err, tc.want)
		}
	}
	for _, in := range []string{`"1.5"`, `"1e3"`, `"9223372036854775808"`, `12`, `""`, `"+5"`, `" 12"`, `"0x1"`, `"1_000"`, `"12.000000"`} {
		if p, err := decode(in); err == nil {
			t.Errorf("%s: decoded as %d, want an error", in, p.Input)
		}
	}
	// The encoder writes integer micro-units, not FormatMicro's major units.
	b, err := json.Marshal(wirePrice{Input: 12_500_000, CachedInput: -1, Output: 0})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"input":"12500000","cached_input":"-1","output":"0"}`; string(b) != want {
		t.Errorf("encoded %s, want %s", b, want)
	}
}

func TestAliasNamedVersionRefused(t *testing.T) {
	pub, priv := testKey(1)
	if ValidAlias("version") {
		t.Error(`ValidAlias("version") = true`)
	}
	a := validAlias()
	a.Name = "version"
	if err := ValidateAlias(a); !errors.Is(err, ErrInvalid) {
		t.Errorf("ValidateAlias = %v, want ErrInvalid", err)
	}
	o := fixture()
	o.Aliases["version"] = a
	if _, err := Sign(priv, o); !errors.Is(err, ErrInvalid) {
		t.Errorf("Sign = %v, want ErrInvalid", err)
	}
	// Hand-made payloads: an alias filed as "version", and alias prices
	// filed as "version" in place of the version string.
	m := genericPayload(t)
	obj(m, "aliases")["version"] = obj(m, "aliases")["fast"]
	if _, err := Verify(pub, sealUnder(t, priv, Domain, marshal(t, m)), now); !errors.Is(err, ErrUnverifiable) {
		t.Errorf("aliases.version: Verify = %v, want ErrUnverifiable", err)
	}
	m = genericPayload(t)
	obj(m, "prices")["version"] = obj(m, "prices")["fast"]
	if _, err := Verify(pub, sealUnder(t, priv, Domain, marshal(t, m)), now); !errors.Is(err, ErrUnverifiable) {
		t.Errorf("prices.version as alias prices: Verify = %v, want ErrUnverifiable", err)
	}
	m = genericPayload(t)
	delete(obj(m, "prices"), "version")
	if _, err := Verify(pub, sealUnder(t, priv, Domain, marshal(t, m)), now); !errors.Is(err, ErrUnverifiable) {
		t.Errorf("prices without version: Verify = %v, want ErrUnverifiable", err)
	}
}

func TestValidVendor(t *testing.T) {
	for _, name := range []string{"a", "openai", "my-vendor2", "v" + strings.Repeat("x", 31)} {
		if !ValidVendor(name) {
			t.Errorf("ValidVendor(%q) = false", name)
		}
	}
	for _, name := range []string{"", "v" + strings.Repeat("x", 32), "1vendor", "-vendor", "OpenAI", "open.ai", "open_ai", "openai\n"} {
		if ValidVendor(name) {
			t.Errorf("ValidVendor(%q) = true", name)
		}
	}
}

func TestValidAliasName(t *testing.T) {
	for _, name := range []string{"fast", "f", "gpt-5.1_mini", "f" + strings.Repeat("a", 63)} {
		if !ValidAlias(name) {
			t.Errorf("ValidAlias(%q) = false", name)
		}
	}
	for _, name := range []string{"", "version", "Fast", "1fast", ".fast", "f" + strings.Repeat("a", 64), "fa st", "fast\n"} {
		if ValidAlias(name) {
			t.Errorf("ValidAlias(%q) = true", name)
		}
	}
}

func TestValidBoxLabel(t *testing.T) {
	for _, label := range []string{"g-0123456789abcdef0123", "web-deploy", "Box1", "a", "a.b_c-d", strings.Repeat("a", 128)} {
		if !ValidBoxLabel(label) {
			t.Errorf("ValidBoxLabel(%q) = false", label)
		}
	}
	for _, label := range []string{"", "-a", ".a", "_a", "a..b", "a/b", "a b", strings.Repeat("a", 129), "box\n", "../x"} {
		if ValidBoxLabel(label) {
			t.Errorf("ValidBoxLabel(%q) = true", label)
		}
	}
}
