// Alias reconcile pass — derives the registry's route_aliases table from
// the global claims recorded in the bucket (#151). See claims.go for the
// claim shape and registry.go's RouteAlias for the storage shape; this file
// is the seam that turns one into the other.
package domains

import (
	"context"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// ReconcileAliases derives route_aliases from the global claim records.
// The table is wholly pass-owned: every row traces to a claim, so removal
// needs no ownership flag. The authoritative tenancy gate is HERE — the
// door's route check is best-effort (it cannot see the registry); a claim
// only materializes when the named route exists locally AND its
// account/app match the claim. Routes always win a host collision: an
// alias must never shadow a real route.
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
	for _, c := range claims {
		if c.Route == "" { // first-route claims (#82's case) are not aliases
			continue
		}
		rt, ok := byHost[c.Route]
		if !ok {
			continue // primary not on this box — another box's claim
		}
		if rt.App != c.App || release.RouteAccount(rt) != c.Account {
			log.Printf("domains: alias %s refused: route %s belongs to %s/%s, claim says %s/%s",
				c.Host, c.Route, release.RouteAccount(rt), rt.App, c.Account, c.App)
			continue
		}
		if _, taken := byHost[c.Host]; taken {
			log.Printf("domains: alias %s skipped: a real route owns that host", c.Host)
			continue
		}
		desired[c.Host] = true
		if err := reg.UpsertAlias(registry.RouteAlias{
			Alias: c.Host, Host: c.Route, Account: c.Account, App: c.App,
			CreatedAt: now().Unix(),
		}); err != nil {
			log.Printf("domains: upsert alias %s: %v", c.Host, err)
		}
	}
	for _, a := range existing {
		if !desired[a.Alias] {
			if err := reg.DeleteAlias(a.Alias); err != nil {
				log.Printf("domains: remove alias %s: %v", a.Alias, err)
			}
		}
	}
	return nil
}
