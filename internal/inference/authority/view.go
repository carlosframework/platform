package authority

import (
	"maps"
	"slices"

	"github.com/carlosframework/platform/internal/inference"
)

// credKey finds one app key: the account, the app and the key's
// generation.
type credKey struct{ Account, App, Generation string }

// view is one accepted object made ready for the request path. buildView
// builds it once per accepted object, from its own copy of the object,
// and nothing changes it afterwards, so its lookups take no lock and a
// request that reads one view never sees half of the next.
//
// Every lookup answers false on a nil view: a Reader that holds nothing
// grants nothing.
type view struct {
	obj     Object                               // immutable after build; the fold reads it
	creds   map[credKey]inference.AppCredential  // Environment "" entries only
	parents map[inference.Parent]map[string]bool // parent -> live generations
	// envSkipped counts the App entries with an owned environment, which
	// confer nothing in v1 (§6, §16 decision 3). The Reader logs it once
	// per accepted revision.
	envSkipped int
}

// buildView makes the view of o. It copies o first, so the caller may
// reuse or change o afterwards.
//
// An entry with a non-empty Environment gives no credential and no live
// parent: it is counted and skipped. A later plan makes owned-environment
// identities additive.
//
// valid() refuses two default entries for one (account, app) and a
// repeated generation within an app, so a verified object never has two
// credentials under one credKey. If o has them anyway, buildView fails
// closed: that key is found nowhere, and a parent left with no key is not
// live.
func buildView(o Object) *view {
	v := &view{
		obj:     cloneObject(o),
		creds:   map[credKey]inference.AppCredential{},
		parents: map[inference.Parent]map[string]bool{},
	}
	owner := map[credKey]inference.Parent{}
	contested := map[credKey]bool{}
	for _, a := range v.obj.Apps {
		if a.Environment != "" {
			v.envSkipped++
			continue
		}
		p := inference.Parent{Account: a.Account, App: a.App, Incarnation: a.Incarnation}
		for _, c := range a.Credentials {
			k := credKey{Account: a.Account, App: a.App, Generation: c.Generation}
			if _, dup := v.creds[k]; dup || contested[k] {
				contested[k] = true
				continue
			}
			v.creds[k] = inference.AppCredential{Parent: p, Generation: c.Generation, HashHex: c.Hash}
			owner[k] = p
			if v.parents[p] == nil {
				v.parents[p] = map[string]bool{}
			}
			v.parents[p][c.Generation] = true
		}
	}
	for k := range contested {
		if p, ok := owner[k]; ok {
			delete(v.creds, k)
			delete(v.parents[p], k.Generation)
			if len(v.parents[p]) == 0 {
				delete(v.parents, p)
			}
		}
	}
	return v
}

// cloneObject is a deep copy of o: no slice or map in the result is
// shared with o.
func cloneObject(o Object) Object {
	c := o
	c.Apps = make([]App, len(o.Apps))
	for i, a := range o.Apps {
		a.Credentials = slices.Clone(a.Credentials)
		a.Regions = slices.Clone(a.Regions)
		c.Apps[i] = a
	}
	c.Aliases = make(map[string]inference.Alias, len(o.Aliases))
	for k, al := range o.Aliases {
		al.ReasoningEfforts = slices.Clone(al.ReasoningEfforts)
		c.Aliases[k] = al
	}
	c.Prices.ByAlias = make(map[string]AliasPrices, len(o.Prices.ByAlias))
	for k, ap := range o.Prices.ByAlias {
		ap.Sell = maps.Clone(ap.Sell)
		c.Prices.ByAlias[k] = ap
	}
	c.Accounts = maps.Clone(o.Accounts)
	c.Credits = slices.Clone(o.Credits)
	return c
}

// appCredential finds the key with this account, app and generation, in
// a default (Environment "") entry.
func (v *view) appCredential(account, app, generation string) (inference.AppCredential, bool) {
	if v == nil {
		return inference.AppCredential{}, false
	}
	c, ok := v.creds[credKey{Account: account, App: app, Generation: generation}]
	return c, ok
}

// parentLive reports whether p is in the view: a default entry with this
// account, app and incarnation, holding at least one key (preflight F10).
// An earlier incarnation of a re-enabled app is not live.
func (v *view) parentLive(p inference.Parent) bool {
	if v == nil {
		return false
	}
	return len(v.parents[p]) > 0
}

// alias finds an alias by name. Its ReasoningEfforts is the caller's own
// copy.
func (v *view) alias(name string) (inference.Alias, bool) {
	if v == nil {
		return inference.Alias{}, false
	}
	al, ok := v.obj.Aliases[name]
	if !ok {
		return inference.Alias{}, false
	}
	al.ReasoningEfforts = slices.Clone(al.ReasoningEfforts)
	return al, true
}

// prices is alias's row of the price table. An alias that is not in the
// view has none, whatever the table says.
func (v *view) prices(alias string) (AliasPrices, bool) {
	if v == nil {
		return AliasPrices{}, false
	}
	if _, ok := v.obj.Aliases[alias]; !ok {
		return AliasPrices{}, false
	}
	ap, ok := v.obj.Prices.ByAlias[alias]
	return ap, ok
}

// sellPrice is alias's sell price in currency, with Version the table's.
// An alias not sold in currency has none: it is invisible to accounts in
// that currency (§7).
func (v *view) sellPrice(alias, currency string) (inference.Price, bool) {
	ap, ok := v.prices(alias)
	if !ok {
		return inference.Price{}, false
	}
	p, ok := ap.Sell[currency]
	if !ok {
		return inference.Price{}, false
	}
	p.Version = v.obj.Prices.Version
	return p, true
}

// vendorPrice is alias's vendor price in USD and the table's version;
// false when the table has no row for alias.
func (v *view) vendorPrice(alias string) (inference.VendorPrice, string, bool) {
	ap, ok := v.prices(alias)
	if !ok {
		return inference.VendorPrice{}, "", false
	}
	return ap.VendorUSD, v.obj.Prices.Version, true
}

// offer is alias, its sell price in currency and its vendor price, all
// from this one view (interfaces R22): a request is never priced from
// two views. False when there is no such alias; Sold and Priced say
// which prices it has.
func (v *view) offer(alias, currency string) (inference.Offer, bool) {
	al, ok := v.alias(alias)
	if !ok {
		return inference.Offer{}, false
	}
	of := inference.Offer{Alias: al}
	of.Sell, of.Sold = v.sellPrice(alias, currency)
	of.Vendor, of.VendorVersion, of.Priced = v.vendorPrice(alias)
	return of, true
}

// aliasNames is every alias name in the view, sorted (R3); none on a nil
// view.
func (v *view) aliasNames() []string {
	if v == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(v.obj.Aliases))
}

// revoked reports whether a parent held in prev must be cut under v:
// gone from v, or one of its generations in prev is gone from v. A
// parent prev did not hold is never cut here (no flight can have been
// admitted on it before v), and a nil prev cuts nothing. A nil v holds
// nothing, so every parent prev held is cut.
//
// CutWhere matches on Parent only, and rotation is not in increment 1,
// so losing any one generation cuts the whole parent, task-token streams
// included. Every v1 path that removes a generation also ends the
// incarnation (disable, recover), so this cuts nothing those paths would
// keep. Whoever builds rotate refines it.
//
// prev and v are immutable, so the predicate may run under plan 1's
// registry lock and after this tick returns.
func revoked(prev, v *view) func(inference.Parent) bool {
	return func(p inference.Parent) bool {
		if prev == nil {
			return false
		}
		held := prev.parents[p]
		if len(held) == 0 {
			return false
		}
		var now map[string]bool
		if v != nil {
			now = v.parents[p]
		}
		for gen := range held {
			if !now[gen] {
				return true
			}
		}
		return false
	}
}
