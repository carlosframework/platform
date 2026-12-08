package inference

import (
	"maps"
	"slices"
	"sync"
)

// StaticAuthority is an Authority held in memory and changed by calls:
// the one tests drive, and one a caller may inject. It is safe for
// concurrent use. Values going in and coming out are copied, so a caller
// keeps no handle on its state.
type StaticAuthority struct {
	mu      sync.RWMutex
	apps    map[appGen]AppCredential
	aliases map[string]staticAlias
	serving error
}

type appGen struct{ account, app, generation string }

type staticAlias struct {
	alias   Alias
	vendor  VendorPrice
	version string
	sell    map[string]Price
}

// NewStaticAuthority returns an authority with no apps and no aliases that
// is serving.
func NewStaticAuthority() *StaticAuthority {
	return &StaticAuthority{apps: map[appGen]AppCredential{}, aliases: map[string]staticAlias{}}
}

// AddApp adds one app key, replacing any with the same account, app and
// generation. An app may hold several generations at once.
func (a *StaticAuthority) AddApp(c AppCredential) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.apps[appGen{c.Parent.Account, c.Parent.App, c.Generation}] = c
}

// RemoveApp removes every key of account/app; its parent is then no longer
// live.
func (a *StaticAuthority) RemoveApp(account, app string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k := range a.apps {
		if k.account == account && k.app == app {
			delete(a.apps, k)
		}
	}
}

// SetAlias adds or replaces an alias with its vendor price, the prices
// table version, and its sell price in each currency it is sold in.
func (a *StaticAuthority) SetAlias(al Alias, vendor VendorPrice, sell map[string]Price, version string) {
	al.ReasoningEfforts = slices.Clone(al.ReasoningEfforts)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.aliases[al.Name] = staticAlias{alias: al, vendor: vendor, version: version, sell: maps.Clone(sell)}
}

// SetServing sets what Serving returns; nil is serving.
func (a *StaticAuthority) SetServing(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.serving = err
}

// AppCredential implements Authority.
func (a *StaticAuthority) AppCredential(account, app, generation string) (AppCredential, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	c, ok := a.apps[appGen{account, app, generation}]
	return c, ok
}

// ParentLive implements Authority: p is live while any key of it is held.
func (a *StaticAuthority) ParentLive(p Parent) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, c := range a.apps {
		if c.Parent == p {
			return true
		}
	}
	return false
}

// Alias implements Authority.
func (a *StaticAuthority) Alias(name string) (Alias, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	s, ok := a.aliases[name]
	if !ok {
		return Alias{}, false
	}
	al := s.alias
	al.ReasoningEfforts = slices.Clone(al.ReasoningEfforts)
	return al, true
}

// AliasNames implements Authority, sorted.
func (a *StaticAuthority) AliasNames() []string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return slices.Sorted(maps.Keys(a.aliases))
}

// SellPrice implements Authority.
func (a *StaticAuthority) SellPrice(alias, currency string) (Price, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	s, ok := a.aliases[alias]
	if !ok {
		return Price{}, false
	}
	p, ok := s.sell[currency]
	return p, ok
}

// VendorPrice implements Authority.
func (a *StaticAuthority) VendorPrice(alias string) (VendorPrice, string, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	s, ok := a.aliases[alias]
	if !ok {
		return VendorPrice{}, "", false
	}
	return s.vendor, s.version, true
}

// Offer implements Authority, under one read lock.
func (a *StaticAuthority) Offer(alias, currency string) (Offer, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	s, ok := a.aliases[alias]
	if !ok {
		return Offer{}, false
	}
	o := Offer{Alias: s.alias, Vendor: s.vendor, VendorVersion: s.version, Priced: true}
	o.Alias.ReasoningEfforts = slices.Clone(o.Alias.ReasoningEfforts)
	o.Sell, o.Sold = s.sell[currency]
	return o, true
}

// Serving implements Authority.
func (a *StaticAuthority) Serving() error {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.serving
}
