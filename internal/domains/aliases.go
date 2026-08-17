// Alias reconcile pass — derives the registry's route_aliases table AND its
// wildcard_domains table from the global claims recorded in the bucket
// (#151). A claim contributes an ordinary alias row when it names a Route
// (see the loop below); a Wildcard claim additionally contributes a
// wildcard_domains row (a delegated-ACME wildcard-cert parent), and a
// Wildcard+Catchall claim also contributes a "*.<host>" route_aliases row
// pointing at the same primary. See claims.go for the claim shape and
// registry.go's RouteAlias/WildcardDomain for the storage shapes; this file
// is the seam that turns one into the other.
package domains

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// maxWildcardDomains caps wildcard_domains per box: every delegated parent
// shares one ACME account's new-order budget, so an unbounded claim set
// could starve platform issuance. Deterministic (claims come in list
// order); drops are logged, never silent.
const maxWildcardDomains = 32

// sidecarSuffix mirrors provision.SidecarSuffix, pinned here rather than
// imported — the same reason claims.go's hostLabelRe gives: internal/provision
// (its reconcile.go) already imports internal/domains for account/route
// materialization, so importing provision back would be a cycle.
//
// A sidecar host is refused a route at the structural level (edge.go's
// Reload skips Kind=="sidecar"), but that guarantee protects only the
// SIDECAR row itself. This constant guards the other direction, at the ONE
// place that can mint a route_aliases row from nothing: a claim naming a
// reserved-suffix host as either end of an alias would insert that host
// into the edge's routing map serving an ORDINARY route's upstream — which
// Reload's Kind check never sees, because the row it reads is the alias's
// primary, not a Kind=="sidecar" row at all.
const sidecarSuffix = ".sidecar.internal"

// ReconcileAliases derives route_aliases and wildcard_domains from the
// global claim records. Both tables are wholly pass-owned: every row traces
// to a claim, so removal needs no ownership flag. The authoritative tenancy
// gate is HERE — the door's route check is best-effort (it cannot see the
// registry); a claim only materializes when its primary route exists
// locally AND its account/app match the claim. Routes always win a host
// collision: an alias (plain or catch-all) must never shadow a real route.
func ReconcileAliases(ctx context.Context, s release.Store, reg *registry.Registry, now func() time.Time) error {
	claims, err := ListClaims(ctx, s)
	if err != nil {
		return err
	}
	routes, err := reg.List()
	if err != nil {
		return err
	}
	byHost := make(map[string]registry.Route, len(routes))
	for _, rt := range routes {
		byHost[rt.Host] = rt
	}
	existing, err := reg.ListAliases()
	if err != nil {
		return err
	}
	desired := map[string]bool{}
	desiredWild := map[string]registry.WildcardDomain{}
	wildCount := 0
	for _, c := range claims {
		// Plain alias derivation (#164): a routeless (first-route) claim is
		// not an alias — that skip is scoped to THIS half only, so a
		// routeless Wildcard claim still falls through to the wildcard
		// derivation below.
		if c.Route != "" {
			rt, ok := byHost[c.Route]
			if strings.HasSuffix(c.Route, sidecarSuffix) || strings.HasSuffix(c.Host, sidecarSuffix) {
				// Refused on EITHER end: a reserved-suffix primary must
				// never be given a routable name, and an alias whose OWN
				// name is under the suffix would insert a sidecar
				// hostname into the routing map serving an ordinary
				// route's upstream — the direction edge.go's Kind check
				// cannot see, because this row's Kind is never "sidecar".
				log.Printf("domains: alias %s refused: reserved sidecar suffix (primary %s)", c.Host, c.Route)
			} else if !ok {
				// primary not on this box — another box's claim
			} else if rt.App != c.App || release.RouteAccount(rt) != c.Account {
				log.Printf("domains: alias %s refused: route %s belongs to %s/%s, claim says %s/%s",
					c.Host, c.Route, release.RouteAccount(rt), rt.App, c.Account, c.App)
			} else if _, taken := byHost[c.Host]; taken {
				log.Printf("domains: alias %s skipped: a real route owns that host", c.Host)
			} else {
				desired[c.Host] = true
				if err := reg.UpsertAlias(registry.RouteAlias{
					Alias: c.Host, Host: c.Route, Account: c.Account, App: c.App,
					CreatedAt: now().Unix(),
				}); err != nil {
					log.Printf("domains: upsert alias %s: %v", c.Host, err)
				}
			}
		}

		// Wildcard/catch-all derivation. A claim with Catchall but not
		// Wildcard cannot come from the write path (SetClaimCapabilities
		// refuses it), but a hand-written or pre-migration claim could carry
		// it — tolerated, logged, nothing derived.
		if c.Catchall && !c.Wildcard {
			log.Printf("domains: catch-all %s skipped: claim has catchall without wildcard", c.Host)
		}
		if !c.Wildcard {
			continue
		}
		if !validHostShape(c.Host) {
			log.Printf("domains: wildcard %s refused: invalid host shape", c.Host)
			continue
		}
		primaryHost := c.Route
		if primaryHost == "" {
			primaryHost = c.Host // first-route claim: its own materialized primary
		}
		// A named-Route claim's own Host can itself be a local route (e.g. a
		// domain already routed AND also carrying a wildcard cert opt-in for
		// its subdomains). That's fine when the tenant matches; a mismatched
		// tenant means a different app/account already owns this hostname
		// directly, and the wildcard claim must not shadow it. The
		// empty-Route (first-route) case is safe by construction: there
		// primaryHost == c.Host, so this is the same route checked below.
		if c.Route != "" {
			if hostRt, taken := byHost[c.Host]; taken {
				if hostRt.App != c.App || release.RouteAccount(hostRt) != c.Account {
					log.Printf("domains: wildcard %s refused: a real route owns that host under %s/%s",
						c.Host, release.RouteAccount(hostRt), hostRt.App)
					continue
				}
			}
		}
		rt, ok := byHost[primaryHost]
		if !ok {
			continue // primary not on this box — another box's claim
		}
		if rt.App != c.App || release.RouteAccount(rt) != c.Account {
			log.Printf("domains: wildcard %s refused: route %s belongs to %s/%s, claim says %s/%s",
				c.Host, primaryHost, release.RouteAccount(rt), rt.App, c.Account, c.App)
			continue
		}
		if wildCount >= maxWildcardDomains {
			log.Printf("domains: wildcard %s dropped: per-box cap %d reached", c.Host, maxWildcardDomains)
			continue
		}
		wildCount++
		desiredWild[c.Host] = registry.WildcardDomain{
			Host: c.Host, Account: c.Account, App: c.App, CreatedAt: now().Unix(),
		}
		if c.Catchall {
			star := "*." + c.Host
			if strings.HasSuffix(star, sidecarSuffix) || strings.HasSuffix(primaryHost, sidecarSuffix) {
				// Same both-ends guard as the plain-alias derivation above,
				// through this route_aliases writer's OTHER call site: a
				// catch-all's alias name is star, and star inherits c.Host's
				// suffix, so this also catches a wildcard host minted under
				// the reserved suffix.
				log.Printf("domains: catch-all %s refused: reserved sidecar suffix (primary %s)", star, primaryHost)
			} else if _, taken := byHost[star]; taken {
				log.Printf("domains: catch-all %s skipped: a real route owns that host", star)
			} else {
				desired[star] = true
				if err := reg.UpsertAlias(registry.RouteAlias{
					Alias: star, Host: primaryHost, Account: c.Account, App: c.App,
					CreatedAt: now().Unix(),
				}); err != nil {
					log.Printf("domains: upsert catch-all %s: %v", star, err)
				}
			}
		}
	}
	for _, a := range existing {
		if !desired[a.Alias] {
			if err := reg.DeleteAlias(a.Alias); err != nil {
				log.Printf("domains: remove alias %s: %v", a.Alias, err)
			}
		}
	}

	// wildcard_domains is wholly pass-owned, like route_aliases.
	existingWild, err := reg.ListWildcardDomains()
	if err != nil {
		return err
	}
	for h, w := range desiredWild {
		cur := false
		for _, e := range existingWild {
			if e.Host == h && e.Account == w.Account && e.App == w.App {
				cur = true
				break
			}
		}
		if !cur {
			if err := reg.UpsertWildcardDomain(w); err != nil {
				log.Printf("domains: upsert wildcard %s: %v", h, err)
			}
		}
	}
	for _, e := range existingWild {
		if _, ok := desiredWild[e.Host]; !ok {
			if err := reg.DeleteWildcardDomain(e.Host); err != nil {
				log.Printf("domains: remove wildcard %s: %v", e.Host, err)
			}
		}
	}
	return nil
}
