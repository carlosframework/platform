package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The alias pass's core, under the rules each caller runs it by (#1653).
// aliasPassReporting and aliasPassReportingComplete (agent.go) are the
// ordinary and startup passes; aliasPassAdding is the scoped pass's.

// aliasPassAdding is the alias pass a scoped pass runs when its reconcile
// gave this box a new route (#1653). It derives and writes, as any alias
// pass does, but removes nothing: removal stays with the full pass, the
// instances floor and the backstop, which read the same claims on their own
// schedule. Without this, a scoped pass that met an unreadable claim body
// would delete the aliases that claim derives, a second trigger for what an
// ordinary pass already does.
//
// An incomplete run (a claim it could not read, or a row it would have
// removed and left) leaves what the last alias pass published as it was:
// the HA ingress projection is not marked unknown, and the domain confirmed
// time does not move (assetAuthority.aliasPass ignores an incomplete
// report). So an incomplete adding run publishes exactly what would stand
// had it not run, and the next ordinary pass decides. A complete one
// removed nothing because nothing was to be removed, so it is an ordinary
// pass's answer and publishes as one.
func aliasPassAdding(ctx context.Context, store release.Store, reg *registry.Registry, cache *domains.ClaimCache, auth *assetAuthority, region string) error {
	_, err := aliasPassWith(ctx, store, reg, cache, auth, region, aliasPassRules{noRemoval: true, keepPublished: true})
	return err
}

// aliasPassRules is how one alias pass may change what earlier passes left.
type aliasPassRules struct {
	// noRemoval sets domains.AliasReport.StartupNoRemoval, so the pass
	// removes no route_aliases, wildcard_domains, route_paths,
	// regional_domains or account namespace row, and is incomplete when it
	// left one.
	noRemoval bool
	// keepPublished: an incomplete pass does not publish its HA ingress
	// names (regional and alias), so the last pass's projection stands.
	// Unset, an incomplete pass marks every name it held unknown.
	keepPublished bool
}

// aliasPassWith is one alias pass under rules; aliasPassReportingComplete's
// doc says what it does.
func aliasPassWith(ctx context.Context, store release.Store, reg *registry.Registry, cache *domains.ClaimCache, auth *assetAuthority, region string, rules aliasPassRules) (bool, error) {
	for !aliasPassMu.TryLock() {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	defer aliasPassMu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	start := auth.passBegin()
	defer auth.passEnd()
	// A door box (#966) does not fold: the door refuses a list of the
	// platform-root status/boxes/ (other tenants' snapshots), and a fleet
	// box publishes no edges file. The route set stays unknown, so the pass
	// reports incomplete exactly as the refused list did (ruling 966-b),
	// without the request or its log line.
	var deploymentRoutes map[string]bool
	routesWhole := false
	if doorFleet(os.Getenv) == "" {
		deploymentRoutes, routesWhole = edgesfile.DeploymentRoutesComplete(ctx, store, time.Now())
	}
	rep := domains.AliasReport{DeploymentRoutesPartial: deploymentRoutes != nil && !routesWhole, Region: region, StartupNoRemoval: rules.noRemoval}
	// The apps domain as domainsTickConfig reads it: account subdomains
	// (spec §4.4) derive <prefix>.<name>.<apps> from it, and none without it.
	rep.AppsDomain = strings.TrimSpace(os.Getenv("PLATFORM_APPS_DOMAIN"))
	if routes := boxHAIngress.routes.Load(); routes != nil {
		rep.HAIngressRoutes = *routes
	}
	// The edge's fleet-arm refusal (fleet public routes §4.4): a Wildcard
	// claim on a primary the edge refuses derives no wildcard parent. When
	// the fleets table cannot be read the pass does not run (incomplete),
	// so no row is written or retired on a guess.
	refused, err := fleetRefusedFor(reg, os.Getenv)
	if err != nil {
		auth.aliasPass(start, rep)
		if !rules.keepPublished {
			boxHAIngress.publishRegional(nil, false)
			boxHAIngress.publishAliases(nil, false)
		}
		return false, fmt.Errorf("alias pass: %w", err)
	}
	rep.FleetRefused = refused
	err = domains.ReconcileAliasesReport(ctx, store, reg, time.Now, deploymentRoutes, cache, &rep)
	if ctx.Err() != nil {
		err = errors.Join(err, ctx.Err())
		rep.Complete = false
	}
	auth.aliasPass(start, rep)
	complete := err == nil && rep.Complete
	watchUnstamped(rep.Unstamped, complete, time.Now())
	if complete || !rules.keepPublished {
		boxHAIngress.publishRegional(rep.RegionalIngress, complete)
		boxHAIngress.publishAliases(rep.AliasIngress, complete)
	}
	return complete, err
}
