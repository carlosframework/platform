// Package authority is the gateway's one trusted input from the bucket:
// the console-signed authority object (spec §7). Every platform box can
// write the deployment bucket, so the gateway acts only on an object the
// console signed with the deployment's root release key, over a domain
// line of its own, with a revision and a one-hour expiry.
//
// This file holds the object, its shape rules and its wire form. Sign,
// Open and Verify are in sign.go.
package authority

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/inference"
	"github.com/carlosframework/platform/internal/inference/store"
)

const (
	// Domain is signed in front of the base64 payload. It separates an
	// authority signature from every other record the release key signs:
	// release records (bare base64), door keys and app policies (their own
	// domain lines).
	Domain = "carlos inference authority v1\n"
	// Key is where the console writes the object.
	Key = "control/inference/authority.json"
	// HeartbeatPrefix is where each gateway writes its heartbeat, as
	// HeartbeatPrefix + <box label> + ".json" (§7.2).
	HeartbeatPrefix = "control/inference-ack/"
	// Lifetime is the longest ExpiresAt - SignedAt may be (§7, §16
	// decision 9). It bounds any replay after an inference.db restore.
	Lifetime = time.Hour
	// MaxClockSkew is how far ahead of the verifier's clock SignedAt may
	// be, as for door keys.
	MaxClockSkew = 5 * time.Minute
	// MaxWireBytes bounds the signed object. Verify refuses a larger one
	// before parsing it, so Sign refuses to make one.
	MaxWireBytes = 16 << 20
	// MaxCredentials is the most credentials one app entry may carry.
	MaxCredentials = 4
	// MaxAliasTokens caps an alias's InputCap, MaxTokensDefault and
	// MaxTokensCap. With every price at most store.MaxAmount, a hold or a
	// charge then stays inside int64 (preflight F2).
	MaxAliasTokens = 1 << 24
)

const (
	maxEfforts = 8
	maxRegions = 32
)

// Object is the signed authority object (§7). The JSON keys are §7's;
// the wire structs at the end of this file map it.
type Object struct {
	V                   int
	Revision            uint64
	SignedAt, ExpiresAt time.Time
	// GatewayBox is the box label of the one gateway that may serve; ""
	// means unset, and matches no box.
	GatewayBox string
	Apps       []App
	// Aliases is keyed by name; each key equals its alias's Name.
	Aliases  map[string]inference.Alias
	Prices   Prices
	Accounts map[string]AccountState // every account ever credited
	Credits  []Credit                // the last 90 days
}

// App is one enabled app: its key incarnation and its credentials.
type App struct {
	Account, App, Environment, Incarnation string
	Credentials                            []Credential
	Regions                                []string
}

// Credential is one app key: its generation and the lower-case hex
// SHA-256 of its secret.
type Credential struct{ Generation, Hash string }

// Prices is the price table, in micro-units per million tokens.
type Prices struct {
	Version string
	ByAlias map[string]AliasPrices
}

// AliasPrices is one alias's vendor price and its sell prices.
type AliasPrices struct {
	VendorUSD inference.VendorPrice
	// Sell is keyed by currency. The wire carries one version, so each
	// Price.Version is either empty or equal to Prices.Version for Sign,
	// and is set to Prices.Version by Open (preflight F9).
	Sell map[string]inference.Price
}

// AccountState is an account's durable currency.
type AccountState struct{ Currency string }

// Credit is one operator credit (§8.8), applied once by ID.
type Credit struct {
	ID, Account, Currency string
	Amount                inference.Micro
	At                    time.Time
}

// The identifier shapes. Every one applies in both Sign and Open.
var (
	hex16Re        = regexp.MustCompile(`^[0-9a-f]{16}$`) // incarnation, generation
	hex32Re        = regexp.MustCompile(`^[0-9a-f]{32}$`) // credit id
	hex64Re        = regexp.MustCompile(`^[0-9a-f]{64}$`) // credential hash
	aliasRe        = regexp.MustCompile(`^[a-z][a-z0-9._-]{0,63}$`)
	vendorRe       = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	modelRe        = regexp.MustCompile(`^[A-Za-z0-9._:/-]{1,128}$`)
	effortRe       = regexp.MustCompile(`^[a-z]{1,16}$`)
	boxLabelRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	priceVersionRe = regexp.MustCompile(`^[0-9A-Za-z._-]{1,64}$`)
	regionRe       = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
	// environmentRe is appconfig.ValidEnvironmentName's shape, copied
	// because appconfig imports internal/release (R1). "default" is
	// refused beside it, as there.
	environmentRe = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
)

// versionKey is the price version's key inside the wire's "prices"
// object, beside one key per alias (§7). ValidAlias refuses it as an
// alias name, so no alias's prices can collide with the version.
const versionKey = "version"

// ValidAlias reports whether name may name an alias.
func ValidAlias(name string) bool { return name != versionKey && aliasRe.MatchString(name) }

// ValidVendor reports whether name may name a vendor (R9).
func ValidVendor(name string) bool { return vendorRe.MatchString(name) }

// ValidBoxLabel reports whether label is a box label's shape. It refuses
// "", which callers treat as unset where that is allowed.
func ValidBoxLabel(label string) bool {
	return boxLabelRe.MatchString(label) && !strings.Contains(label, "..")
}

func validCurrency(c string) bool { return c == "usd" || c == "eur" || c == "gbp" }

func validEnvironment(e string) bool { return e != "default" && environmentRe.MatchString(e) }

// invalid is a shape error: it wraps ErrInvalid.
func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// ValidateAlias applies every alias rule Sign applies (R15). The error
// wraps ErrInvalid and names the rule.
func ValidateAlias(a inference.Alias) error {
	if !ValidAlias(a.Name) {
		return invalid("alias name is not %s, or is %q", aliasRe, versionKey)
	}
	bad := func(format string, args ...any) error {
		return invalid("alias %q: %s", a.Name, fmt.Sprintf(format, args...))
	}
	inRange := func(n int64) bool { return n > 0 && n <= MaxAliasTokens }
	switch {
	case !ValidVendor(a.Vendor):
		return bad("vendor is not %s", vendorRe)
	case !modelRe.MatchString(a.Model):
		return bad("model is not %s", modelRe)
	case !inRange(a.InputCap):
		return bad("input_cap is not 1 to %d", MaxAliasTokens)
	case !inRange(a.MaxTokensDefault):
		return bad("max_tokens_default is not 1 to %d", MaxAliasTokens)
	case !inRange(a.MaxTokensCap):
		return bad("max_tokens_cap is not 1 to %d", MaxAliasTokens)
	case a.MaxTokensDefault > a.MaxTokensCap:
		return bad("max_tokens_default is above max_tokens_cap")
	case len(a.ReasoningEfforts) > maxEfforts:
		return bad("%d reasoning efforts, at most %d", len(a.ReasoningEfforts), maxEfforts)
	case a.Reasoning && !a.ReasoningInCap:
		return bad("reasoning without reasoning_in_cap")
	case a.Reasoning && len(a.ReasoningEfforts) == 0:
		return bad("reasoning without reasoning efforts")
	case !a.Reasoning && len(a.ReasoningEfforts) > 0:
		return bad("reasoning efforts without reasoning")
	}
	for _, e := range a.ReasoningEfforts {
		if !effortRe.MatchString(e) {
			return bad("a reasoning effort is not %s", effortRe)
		}
	}
	return nil
}

// ValidatePrices applies every price rule Sign applies (R15): the version
// shape, each ByAlias key a key of aliases, Sell keys currencies, each
// Sell version empty or Prices.Version, and every amount in
// [0, store.MaxAmount]. The error wraps ErrInvalid and names the rule.
func ValidatePrices(p Prices, aliases map[string]inference.Alias) error {
	if (p.Version != "" || len(p.ByAlias) > 0) && !priceVersionRe.MatchString(p.Version) {
		return invalid("prices: version is not %s", priceVersionRe)
	}
	for _, name := range slices.Sorted(maps.Keys(p.ByAlias)) {
		if !ValidAlias(name) {
			return invalid("prices: a key is not an alias name")
		}
		if _, ok := aliases[name]; !ok {
			return invalid("prices: %q is not an alias", name)
		}
		ap := p.ByAlias[name]
		v := ap.VendorUSD
		if !validAmounts(v.Input, v.CachedInput, v.Output) {
			return invalid("prices %q: a vendor_usd amount is not 0 to %d", name, store.MaxAmount)
		}
		for _, c := range slices.Sorted(maps.Keys(ap.Sell)) {
			s := ap.Sell[c]
			switch {
			case !validCurrency(c):
				return invalid("prices %q: a sell currency is not usd, eur or gbp", name)
			case s.Version != "" && s.Version != p.Version:
				return invalid("prices %q: sell %s has a version other than the table's", name, c)
			case !validAmounts(s.Input, s.CachedInput, s.Output):
				return invalid("prices %q: a sell %s amount is not 0 to %d", name, c, store.MaxAmount)
			}
		}
	}
	return nil
}

func validAmounts(ms ...inference.Micro) bool {
	for _, m := range ms {
		if m < 0 || m > store.MaxAmount {
			return false
		}
	}
	return true
}

// valid is the shape both Sign and Open require. Its errors wrap
// ErrInvalid. They name a rule and an index, never an account or a credit
// id, so a caller may log them.
func valid(o Object) error {
	switch {
	case o.V != 1:
		return invalid("v is %d, want 1", o.V)
	case o.Revision == 0:
		return invalid("revision is 0")
	case o.Revision > math.MaxInt64:
		// The store keeps revisions as int64 and refuses a larger one.
		return invalid("revision is above %d", int64(math.MaxInt64))
	case o.SignedAt.IsZero() || o.ExpiresAt.IsZero():
		return invalid("signed_at or expires_at is unset")
	case !o.ExpiresAt.After(o.SignedAt):
		return invalid("expires_at is not after signed_at")
	case o.ExpiresAt.Sub(o.SignedAt) > Lifetime:
		return invalid("expires_at is more than %v after signed_at", Lifetime)
	case o.GatewayBox != "" && !ValidBoxLabel(o.GatewayBox):
		return invalid("gateway_box is not a box label")
	}
	if err := validApps(o.Apps); err != nil {
		return err
	}
	for _, k := range slices.Sorted(maps.Keys(o.Aliases)) {
		a := o.Aliases[k]
		if err := ValidateAlias(a); err != nil {
			return err
		}
		if k != a.Name {
			return invalid("alias %q is filed under another key", a.Name)
		}
	}
	if err := ValidatePrices(o.Prices, o.Aliases); err != nil {
		return err
	}
	for _, k := range slices.Sorted(maps.Keys(o.Accounts)) {
		if !controlname.ValidAccount(k) {
			return invalid("accounts: a key is not an account")
		}
		if !validCurrency(o.Accounts[k].Currency) {
			return invalid("accounts: a currency is not usd, eur or gbp")
		}
	}
	return validCredits(o.Credits, o.Accounts)
}

func validApps(apps []App) error {
	type entry struct{ account, app, environment string }
	seen := make(map[entry]bool, len(apps))
	for i, a := range apps {
		switch {
		case !controlname.ValidAccount(a.Account):
			return invalid("apps[%d]: account is not an account", i)
		case !controlname.ValidApp(a.App):
			return invalid("apps[%d]: app is not an app name", i)
		case a.Environment != "" && !validEnvironment(a.Environment):
			return invalid("apps[%d]: environment is not an environment name", i)
		case !hex16Re.MatchString(a.Incarnation):
			return invalid("apps[%d]: incarnation is not 16 lower-case hex", i)
		case len(a.Credentials) == 0 || len(a.Credentials) > MaxCredentials:
			return invalid("apps[%d]: %d credentials, want 1 to %d", i, len(a.Credentials), MaxCredentials)
		case len(a.Regions) > maxRegions:
			return invalid("apps[%d]: %d regions, at most %d", i, len(a.Regions), maxRegions)
		}
		e := entry{a.Account, a.App, a.Environment}
		if seen[e] {
			return invalid("apps[%d]: a second entry for one account, app and environment", i)
		}
		seen[e] = true
		gens := make(map[string]bool, len(a.Credentials))
		for j, c := range a.Credentials {
			switch {
			case !hex16Re.MatchString(c.Generation):
				return invalid("apps[%d].credentials[%d]: generation is not 16 lower-case hex", i, j)
			case !hex64Re.MatchString(c.Hash):
				return invalid("apps[%d].credentials[%d]: hash is not 64 lower-case hex", i, j)
			case gens[c.Generation]:
				return invalid("apps[%d].credentials[%d]: generation repeats", i, j)
			}
			gens[c.Generation] = true
		}
		regions := make(map[string]bool, len(a.Regions))
		for j, r := range a.Regions {
			switch {
			case !regionRe.MatchString(r):
				return invalid("apps[%d].regions[%d]: not %s", i, j, regionRe)
			case regions[r]:
				return invalid("apps[%d].regions[%d]: repeats", i, j)
			}
			regions[r] = true
		}
	}
	return nil
}

// validCredits also refuses what the store's ApplyCredit refuses as
// malformed, so a signed object never carries a credit the gateway cannot
// fold (preflight F1).
func validCredits(credits []Credit, accounts map[string]AccountState) error {
	ids := make(map[string]bool, len(credits))
	for i, c := range credits {
		switch {
		case !hex32Re.MatchString(c.ID):
			return invalid("credits[%d]: id is not 32 lower-case hex", i)
		case ids[c.ID]:
			return invalid("credits[%d]: id repeats an earlier credit's", i)
		case !controlname.ValidAccount(c.Account):
			return invalid("credits[%d]: account is not an account", i)
		case !validCurrency(c.Currency):
			return invalid("credits[%d]: currency is not usd, eur or gbp", i)
		case c.Amount == 0:
			return invalid("credits[%d]: amount is 0", i)
		case c.Amount > store.MaxAmount || c.Amount < -store.MaxAmount:
			return invalid("credits[%d]: amount is beyond %d either way", i, store.MaxAmount)
		case c.At.IsZero():
			return invalid("credits[%d]: at is unset", i)
		case !time.Unix(0, c.At.UnixNano()).Equal(c.At):
			return invalid("credits[%d]: at is outside int64 Unix nanoseconds", i)
		}
		st, ok := accounts[c.Account]
		if !ok {
			return invalid("credits[%d]: account is not in accounts", i)
		}
		if st.Currency != c.Currency {
			return invalid("credits[%d]: currency differs from its account's", i)
		}
		ids[c.ID] = true
	}
	return nil
}

// strictUnmarshal is the package's only JSON decoder. It refuses unknown
// fields and anything after the first value. A custom UnmarshalJSON gets
// raw bytes, out of reach of the outer decoder's settings, so it must
// decode through this helper too (wirePrices does).
func strictUnmarshal(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("data after the JSON value")
	}
	return nil
}

// The wire structs. Plan 1's types carry no JSON tags; these do. Money is
// an int64 Micro tagged ",string": a JSON string of integer micro-units.
// It is not inference.ParseMicro's major-unit decimal (preflight F3).

type signedWrapper struct {
	Payload string `json:"payload"`
	Sig     string `json:"sig"`
}

type wireObject struct {
	V          int                    `json:"v"`
	Revision   uint64                 `json:"revision"`
	SignedAt   time.Time              `json:"signed_at"`
	ExpiresAt  time.Time              `json:"expires_at"`
	GatewayBox string                 `json:"gateway_box"`
	Apps       []wireApp              `json:"apps"`
	Aliases    map[string]wireAlias   `json:"aliases"`
	Prices     wirePrices             `json:"prices"`
	Accounts   map[string]wireAccount `json:"accounts"`
	Credits    []wireCredit           `json:"credits"`
}

type wireApp struct {
	Account     string           `json:"account"`
	App         string           `json:"app"`
	Environment string           `json:"environment"`
	Incarnation string           `json:"incarnation"`
	Credentials []wireCredential `json:"credentials"`
	Regions     []string         `json:"regions"`
}

type wireCredential struct {
	Generation string `json:"generation"`
	Hash       string `json:"hash"`
}

// wireAlias has no name: the key it is filed under is its name.
type wireAlias struct {
	Vendor           string   `json:"vendor"`
	Model            string   `json:"model"`
	InputCap         int64    `json:"input_cap"`
	MaxTokensDefault int64    `json:"max_tokens_default"`
	MaxTokensCap     int64    `json:"max_tokens_cap"`
	Reasoning        bool     `json:"reasoning"`
	ReasoningEfforts []string `json:"reasoning_efforts"`
	ReasoningInCap   bool     `json:"reasoning_in_cap"`
}

// wirePrices is §7's "prices" object: a "version" string beside one key
// per alias. Its custom methods do that split; Go's struct tags cannot.
type wirePrices struct {
	Version string
	ByAlias map[string]wireAliasPrices
}

type wireAliasPrices struct {
	VendorUSD wirePrice            `json:"vendor_usd"`
	Sell      map[string]wirePrice `json:"sell"`
}

// wirePrice is a vendor or sell price; the sell version is the table's.
// cached_input is always written. Its default is plan 4's to set.
type wirePrice struct {
	Input       inference.Micro `json:"input,string"`
	CachedInput inference.Micro `json:"cached_input,string"`
	Output      inference.Micro `json:"output,string"`
}

type wireAccount struct {
	Currency string `json:"currency"`
}

type wireCredit struct {
	ID       string          `json:"id"`
	Account  string          `json:"account"`
	Currency string          `json:"currency"`
	Amount   inference.Micro `json:"amount,string"`
	At       time.Time       `json:"at"`
}

func (p wirePrices) MarshalJSON() ([]byte, error) {
	m := make(map[string]any, len(p.ByAlias)+1)
	for name, ap := range p.ByAlias {
		if name == versionKey {
			return nil, errors.New("prices: an alias is named version")
		}
		m[name] = ap
	}
	m[versionKey] = p.Version
	return json.Marshal(m)
}

// UnmarshalJSON decodes the version and each alias's prices with
// strictUnmarshal, so an unknown field inside them is refused as it is
// everywhere else. Never json.Unmarshal here.
func (p *wirePrices) UnmarshalJSON(b []byte) error {
	var raw map[string]json.RawMessage
	if err := strictUnmarshal(b, &raw); err != nil {
		return fmt.Errorf("prices: %w", err)
	}
	v, ok := raw[versionKey]
	if !ok {
		return errors.New("prices: no version")
	}
	if err := strictUnmarshal(v, &p.Version); err != nil {
		return fmt.Errorf("prices: version: %w", err)
	}
	delete(raw, versionKey)
	p.ByAlias = make(map[string]wireAliasPrices, len(raw))
	for name, r := range raw {
		var ap wireAliasPrices
		if err := strictUnmarshal(r, &ap); err != nil {
			return fmt.Errorf("prices: %w", err)
		}
		p.ByAlias[name] = ap
	}
	return nil
}

// encodePayload is the JSON payload Sign signs. Empty lists and maps are
// written as [] and {}, never null.
func encodePayload(o Object) ([]byte, error) {
	w := wireObject{
		V: o.V, Revision: o.Revision,
		SignedAt: o.SignedAt.UTC(), ExpiresAt: o.ExpiresAt.UTC(),
		GatewayBox: o.GatewayBox,
		Apps:       make([]wireApp, 0, len(o.Apps)),
		Aliases:    make(map[string]wireAlias, len(o.Aliases)),
		Prices:     wirePrices{Version: o.Prices.Version, ByAlias: make(map[string]wireAliasPrices, len(o.Prices.ByAlias))},
		Accounts:   make(map[string]wireAccount, len(o.Accounts)),
		Credits:    make([]wireCredit, 0, len(o.Credits)),
	}
	for _, a := range o.Apps {
		wa := wireApp{Account: a.Account, App: a.App, Environment: a.Environment, Incarnation: a.Incarnation,
			Credentials: make([]wireCredential, 0, len(a.Credentials)), Regions: append([]string{}, a.Regions...)}
		for _, c := range a.Credentials {
			wa.Credentials = append(wa.Credentials, wireCredential(c))
		}
		w.Apps = append(w.Apps, wa)
	}
	for k, a := range o.Aliases {
		w.Aliases[k] = wireAlias{Vendor: a.Vendor, Model: a.Model, InputCap: a.InputCap,
			MaxTokensDefault: a.MaxTokensDefault, MaxTokensCap: a.MaxTokensCap, Reasoning: a.Reasoning,
			ReasoningEfforts: append([]string{}, a.ReasoningEfforts...), ReasoningInCap: a.ReasoningInCap}
	}
	for k, ap := range o.Prices.ByAlias {
		wp := wireAliasPrices{VendorUSD: wirePrice(ap.VendorUSD), Sell: make(map[string]wirePrice, len(ap.Sell))}
		for c, s := range ap.Sell {
			wp.Sell[c] = wirePrice{Input: s.Input, CachedInput: s.CachedInput, Output: s.Output}
		}
		w.Prices.ByAlias[k] = wp
	}
	for k, st := range o.Accounts {
		w.Accounts[k] = wireAccount(st)
	}
	for _, c := range o.Credits {
		w.Credits = append(w.Credits, wireCredit{ID: c.ID, Account: c.Account, Currency: c.Currency,
			Amount: c.Amount, At: c.At.UTC()})
	}
	return json.Marshal(w)
}

// decodePayload is encodePayload's inverse. Maps come back non-nil and
// empty lists nil. Each alias's Name is its key; each sell price's
// Version is the table's.
func decodePayload(payload []byte) (Object, error) {
	var w wireObject
	if err := strictUnmarshal(payload, &w); err != nil {
		return Object{}, err
	}
	o := Object{
		V: w.V, Revision: w.Revision,
		SignedAt: w.SignedAt.UTC(), ExpiresAt: w.ExpiresAt.UTC(),
		GatewayBox: w.GatewayBox,
		Aliases:    make(map[string]inference.Alias, len(w.Aliases)),
		Prices:     Prices{Version: w.Prices.Version, ByAlias: make(map[string]AliasPrices, len(w.Prices.ByAlias))},
		Accounts:   make(map[string]AccountState, len(w.Accounts)),
	}
	for _, wa := range w.Apps {
		a := App{Account: wa.Account, App: wa.App, Environment: wa.Environment, Incarnation: wa.Incarnation,
			Regions: nilIfEmpty(wa.Regions)}
		for _, c := range wa.Credentials {
			a.Credentials = append(a.Credentials, Credential(c))
		}
		o.Apps = append(o.Apps, a)
	}
	for k, wa := range w.Aliases {
		o.Aliases[k] = inference.Alias{Name: k, Vendor: wa.Vendor, Model: wa.Model, InputCap: wa.InputCap,
			MaxTokensDefault: wa.MaxTokensDefault, MaxTokensCap: wa.MaxTokensCap, Reasoning: wa.Reasoning,
			ReasoningEfforts: nilIfEmpty(wa.ReasoningEfforts), ReasoningInCap: wa.ReasoningInCap}
	}
	for k, wp := range w.Prices.ByAlias {
		ap := AliasPrices{VendorUSD: inference.VendorPrice(wp.VendorUSD), Sell: make(map[string]inference.Price, len(wp.Sell))}
		for c, s := range wp.Sell {
			ap.Sell[c] = inference.Price{Version: w.Prices.Version, Input: s.Input, CachedInput: s.CachedInput, Output: s.Output}
		}
		o.Prices.ByAlias[k] = ap
	}
	for k, wa := range w.Accounts {
		o.Accounts[k] = AccountState(wa)
	}
	for _, c := range w.Credits {
		o.Credits = append(o.Credits, Credit{ID: c.ID, Account: c.Account, Currency: c.Currency,
			Amount: c.Amount, At: c.At.UTC()})
	}
	return o, nil
}

func nilIfEmpty(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}
