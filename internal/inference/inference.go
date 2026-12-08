// Package inference is the platform inference gateway's server: the
// OpenAI-compatible model plane (spec §2.2) and the /carlos/v1/
// management plane (§4.2), with admission, holds and settlement over the
// store, the per-grant gates, cut and drain, the sweeper and startup
// recovery.
//
// It has no platform around it. Who may call it, which aliases exist and
// what they cost come from an Authority: plan 2's signed-object reader in
// production, StaticAuthority in tests. Money lives in a store.Store, and
// model providers are vendor.Vendor values.
package inference

import (
	"time"

	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/vendor"
)

// Micro is an amount in micro-units of a currency (R3: defined in store).
type Micro = store.Micro

// ParseMicro is store.ParseMicro, the one money parser (R3, F21). It is a
// function, not a variable, so nothing can swap the parser at run time.
func ParseMicro(s string) (Micro, error) { return store.ParseMicro(s) }

// FormatMicro is store.FormatMicro: m as a decimal string in major units
// with six places (R3, F21).
func FormatMicro(m Micro) string { return store.FormatMicro(m) }

// Parent is the app a credential belongs to. Incarnation changes when an
// app is disabled and enabled again, so a credential from an earlier life
// never matches a later one.
type Parent struct{ Account, App, Incarnation string }

// AppCredential is one app key as the authority holds it: its parent, its
// generation and the hex SHA-256 of its secret. Never the secret.
type AppCredential struct {
	Parent              Parent
	Generation, HashHex string
}

// Alias is a model name the gateway offers and what it maps to (§2.2).
// The caps are in tokens.
type Alias struct {
	Name, Vendor, Model                      string
	InputCap, MaxTokensDefault, MaxTokensCap int64
	Reasoning                                bool
	ReasoningEfforts                         []string
	ReasoningInCap                           bool
}

// Price is an alias's sell price in one currency, per 1M tokens.
type Price struct {
	Version                    string
	Input, CachedInput, Output Micro
}

// VendorPrice is what the vendor charges for an alias, in USD per 1M
// tokens.
type VendorPrice struct{ Input, CachedInput, Output Micro }

// Offer is one alias as one authority view sells it in one currency: the
// alias, its sell price there, and its vendor price with the prices
// table's version. Admission reads it in one call, so the model it dials
// and the prices it holds and settles at describe one offer, never an
// alias from one view and prices from the next (Astra final 2).
type Offer struct {
	Alias         Alias
	Sell          Price
	Sold          bool // Sell is set: the alias is sold in the currency
	Vendor        VendorPrice
	VendorVersion string
	Priced        bool // Vendor is set: the alias has a vendor price
}

// Authority is what the server needs from the signed authority object
// (§7). Plan 2's *authority.Reader implements it in production;
// StaticAuthority is the test and injected implementation. Every method
// is called on the request path, so an implementation answers from
// memory and never blocks on I/O.
type Authority interface {
	// AppCredential finds one app key by account, app and generation.
	AppCredential(account, app, generation string) (AppCredential, bool)
	// ParentLive reports whether p is still an enabled app.
	ParentLive(p Parent) bool
	// Alias finds an alias by name.
	Alias(name string) (Alias, bool)
	// AliasNames lists every alias (R3).
	AliasNames() []string
	// SellPrice is alias's price in currency, if it is sold there.
	SellPrice(alias, currency string) (Price, bool)
	// VendorPrice is alias's vendor cost and the price table's version.
	VendorPrice(alias string) (VendorPrice, string, bool)
	// Offer is alias, its sell price in currency and its vendor price,
	// all read from one view of the authority; false when there is no
	// such alias.
	Offer(alias, currency string) (Offer, bool)
	// Serving is nil while the lease is live and the box label matches.
	// While it errors the server answers 503, except grant GET and DELETE
	// (reading 9).
	Serving() error
}

// Config is NewServer's input. Authority and Store are required. A zero
// limit means the spec's starting value (the Default constants); a
// negative one is refused.
type Config struct {
	Authority Authority
	Store     *store.Store
	// Vendors are keyed by Alias.Vendor. An alias whose vendor is missing
	// answers 503 when used, and NewServer logs it.
	Vendors map[string]vendor.Vendor
	// Now is the wall clock; nil is time.Now.
	Now func() time.Time
	// BoxLabel is this box's label, recorded on each grant.
	BoxLabel string

	// Limits (§8.6, §4.2, §8.3).
	AccountInflight, MintsPerSecond, OpenGrantsPerApp int
	FirstByte, IdleGap, MaxStream, HoldTTL            time.Duration
	MaxBody                                           int64

	// Logf receives the server's log lines; nil is log.Printf. A line
	// carries ids, status, code and reason only, never a body byte, a
	// label, an error param or a vendor body (§17).
	Logf func(format string, args ...any)
}

// The spec's starting values, used where Config leaves a limit zero.
const (
	DefaultAccountInflight  = 32
	DefaultMintsPerSecond   = 20
	DefaultOpenGrantsPerApp = 2000
	DefaultFirstByte        = 60 * time.Second
	DefaultIdleGap          = 120 * time.Second
	DefaultMaxStream        = 20 * time.Minute
	DefaultHoldTTL          = 30 * time.Minute
	DefaultMaxBody          = 4 << 20

	// DrainFor is how long a SIGTERM drain waits for open upstreams (§5.4).
	DrainFor = 30 * time.Second
	// DrainBudget is the ctx timeout to give Drain: DrainFor, then the
	// flush's and the last join's own bounds. Drain returns within it,
	// inside the unit's 35 s TimeoutStopSec. A shorter ctx shortens only the
	// wait for upstreams, never the flush.
	DrainBudget = DrainFor + drainReserve
)

// writeTimeout bounds each downstream write (reading 7). It is a variable
// only so a test may lower it (F10); production never changes it.
var writeTimeout = 10 * time.Second
