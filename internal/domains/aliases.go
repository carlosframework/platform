// Alias reconcile pass — derives the registry's route_aliases table AND its
// wildcard_domains and route_paths tables from the global claims recorded in
// the bucket (#151). A claim contributes an ordinary alias row when it names
// a Route (see the loop below); a Wildcard claim additionally contributes a
// wildcard_domains row (a delegated-ACME wildcard-cert parent), a
// Wildcard+Catchall claim also contributes a "*.<host>" route_aliases row
// pointing at the same primary, and a claim's Paths map contributes one
// route_paths row per prefix (path-based routing). See claims.go for the
// claim shape and registry.go's RouteAlias/WildcardDomain/RoutePath for the
// storage shapes; this file is the seam that turns one into the other.
package domains

import (
	"context"
	"log"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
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

// maxInstanceAliases caps the alias rows instance catch-alls and account
// namespaces derive on one box, together (one budget per pass). Every alias
// row costs a serial DNS lookup in the box's health stamp
// and about 140 bytes in its status snapshot, which readers skip whole
// above 1 MiB — and a skipped box drops out of the deployment's route and
// edge-address folds. The cap keeps a large app from carrying a box past
// that. Deterministic (claims in list order, routes in host order), so a
// rerun keeps the same names; the overflow is logged, never silent. A var
// only so a test can lower it.
var maxInstanceAliases = 1000

// instanceCatchallSaid holds the instance catch-alls whose refusal has
// already been logged by this process, keyed by claim host and reason. The
// pass runs every couple of seconds on every box, and a catch-all left
// without its parent claim is a standing state, not an event.
var instanceCatchallSaid sync.Map

func sayInstanceCatchallOnce(host, reason string) {
	if _, said := instanceCatchallSaid.LoadOrStore(host+"\x00"+reason, true); !said {
		log.Printf("domains: instance catch-all %s: %s", host, reason)
	}
}

// deriveInstanceAliases adds the alias rows the instance catch-alls derive
// (Claim.Instances): for each catch-all "*.<parent>", one row
// <label>.<parent> -> <instance host> per LOCAL instance route of the
// claim's account and app, where <label> is the route's Slug — the first
// label of an instance host, which is what the instance create door makes
// it. The rows are the same rows an exact alias claim for each name would
// produce, so every reader of route_aliases (the edge, the edges file, the
// readings sweep, the issuer) treats them exactly as it treats those.
//
// What a derived name never beats, in order:
//
//   - a claim on that exact name, WHOEVER holds it — judged from the
//     bucket LISTING, so a claim whose body failed to read this pass still
//     wins. An exact claim is a
//     decision somebody made about this one name; a derived name is a
//     default. This is also what lets a same-account exact claim (www,
//     auth) or another app's exact claim sit beside the catch-all without
//     a special case.
//   - a real route on this box, or one any live box in the deployment
//     publishes (deploymentRoutes) — "routes always win", as for every
//     alias.
//
// The catch-all itself is honoured only while its parent's own claim is
// held by the same account (AttachInstanceCatchall's door rule, re-checked
// here because the parent claim can be released afterwards). Any other
// field on the claim (Route, Wildcard, Catchall, Paths) means it was not
// written by the door, and it derives nothing.
//
// Instance routes are taken from this box's registry, so each box derives
// the names of the instances it serves — the same per-box scope the plain
// alias half has — and a name follows its instance when the instance moves.
// Only provisioned, non-sidecar, non-replica rows whose Slug is a single
// label prefixing their host count. That excludes hand-added routes (whose
// account column may be a legacy name that reads as ops), replica rows (a
// replica serves its home's account from another box under its own host;
// the name belongs to the home) and first-route static rows (no Slug).
//
// A label two of the app's instances share derives NO name. That can only
// happen after an operator changed the app's manifest domain between them
// (every host under one domain has its own label), and the two instances
// may well be homed on different boxes: a rule each box applied to its own
// routes would map the one name to two databases depending on which edge a
// request landed on. The duplicate is seen deployment-wide, from the app's
// instance records in the bucket (labelHosts), so every box refuses alike,
// and the refusal is logged.
//
// labelHosts is asked once per catch-all, and only when this box has an
// instance it could name. If it fails, the catch-all's existing rows are
// kept as they are for this pass rather than dropped: a listing blip must
// not take every team's name down.
//
// With lifetimes on (a judge in the pass's context), labelHosts counts only
// the records their lifetimes vouch for, so a stale body left beside a
// retired lifetime does not make a label shared. A label with a record that
// could not be judged (unknown) keeps its existing row as it is and derives
// no new one, unless the judged records alone already share it.
//
// budget is the per-box allowance of derived names (maxInstanceAliases),
// shared with the account namespaces' names (deriveNamespaceAliases, which
// runs after this): each name kept or derived here takes one.
//
// The result is true when the pass was INCOMPLETE here: the label count
// failed (the names were kept, not decided), a label's count was unknown,
// or an alias write failed. The caller folds it into the pass's report.
func deriveInstanceAliases(claims []Claim, listed map[string]bool, routes []registry.Route, byHost map[string]registry.Route, existing []registry.RouteAlias, deploymentRoutes map[string]bool, desired map[string]bool, labelHosts func(account, app string) (map[string]int, map[string]bool, error), budget *int, reg *registry.Registry, now func() time.Time, unstamped func(name string)) (incomplete bool) {
	claimed := make(map[string]Claim, len(claims))
	for _, c := range claims {
		claimed[c.Host] = c
	}
	have := make(map[string]registry.RouteAlias, len(existing))
	for _, a := range existing {
		have[a.Alias] = a
	}
	for _, c := range claims {
		if !c.Instances {
			continue
		}
		parent, ok := ParseInstanceCatchallHost(c.Host)
		if !ok || InstanceCatchallHost(parent) != c.Host {
			sayInstanceCatchallOnce(c.Host, "refused: not a normalised *.<parent> hostname")
			continue
		}
		if c.Route != "" || c.Wildcard || c.Catchall || len(c.Paths) > 0 {
			sayInstanceCatchallOnce(c.Host, "refused: the claim carries a route, wildcard, catchall or paths, which no door writes on a catch-all")
			continue
		}
		if strings.HasSuffix(parent, sidecarSuffix) {
			sayInstanceCatchallOnce(c.Host, "refused: reserved sidecar suffix")
			continue
		}
		// A pending parent (#215) is not held: nobody has proved they
		// control it, so it cannot lend a catch-all its names either.
		if apex, held := claimed[parent]; !held || apex.Account != c.Account || apex.Pending {
			sayInstanceCatchallOnce(c.Host, "inert: its parent "+parent+" is not claimed by account "+c.Account)
			continue
		} else if apex.Regional() {
			// A regional parent (#447) is not held for this purpose: a name
			// under it would be served from whichever box has the
			// instance, whatever the region.
			sayInstanceCatchallOnce(c.Host, "inert: its parent "+parent+" is regional")
			continue
		}
		var hostsOf map[string]int
		var unknownOf map[string]bool
		for _, rt := range routes {
			if !rt.Provisioned || rt.IsSidecar() || rt.Replica || rt.App != c.App || release.RouteAccount(rt) != c.Account {
				continue
			}
			label := rt.Slug
			if !hostLabelRe.MatchString(label) || !strings.HasPrefix(rt.Host, label+".") {
				continue
			}
			if hostsOf == nil {
				counts, unknown, err := labelHosts(c.Account, c.App)
				if err != nil {
					log.Printf("domains: instance catch-all %s: list the app's instances: %v — keeping its names as they are this pass", c.Host, err)
					incomplete = true
					// Kept names take the shared budget like derived ones
					// (each once), so a listing blip cannot let the namespace
					// pass that follows carry the box past the cap.
					for _, a := range existing {
						if a.Account == c.Account && a.App == c.App && strings.HasSuffix(a.Alias, "."+parent) &&
							!strings.Contains(strings.TrimSuffix(a.Alias, "."+parent), ".") && !desired[a.Alias] {
							if *budget <= 0 {
								sayInstanceCatchallOnce(c.Host, "this box is at its cap of "+strconv.Itoa(maxInstanceAliases)+" derived names; the rest of the app's instances here serve on their own hosts only")
								break
							}
							*budget--
							desired[a.Alias] = true
						}
					}
					break
				}
				hostsOf, unknownOf = counts, unknown
			}
			if hostsOf[label] > 1 {
				sayInstanceCatchallOnce(c.Host, "label "+label+" is shared by "+strconv.Itoa(hostsOf[label])+" instances of "+c.App+" (its instance domain was changed); "+label+"."+parent+" serves none of them until one is deleted")
				continue
			}
			name := label + "." + parent
			if n, ok := NormalizeAliasHost(name); !ok || n != name {
				continue // too long once joined to parent
			}
			// listed, not claimed: a claim whose body could not be read this
			// pass is still a claim (ClaimCache.listWithHosts).
			if listed[name] {
				continue
			}
			if _, taken := byHost[name]; taken || deploymentRoutes[name] || desired[name] {
				continue
			}
			if unknownOf[label] {
				// A record under this label could not be judged: whether
				// the label is shared is unknown, so its existing row is
				// kept as it is this pass and no new one is derived. Only
				// the count is uncertain: the name, an exact claim and the
				// routes above outrank it as they outrank any derived name.
				if a, ok := have[name]; ok && a.Account == c.Account && a.App == c.App {
					if *budget <= 0 {
						sayInstanceCatchallOnce(c.Host, "this box is at its cap of "+strconv.Itoa(maxInstanceAliases)+" derived names; the rest of the app's instances here serve on their own hosts only")
						break
					}
					*budget--
					desired[name] = true
				}
				sayInstanceCatchallOnce(c.Host, "a record of label "+label+" could not be judged; its name is kept as it is until it can be")
				incomplete = true
				continue
			}
			if *budget <= 0 {
				sayInstanceCatchallOnce(c.Host, "this box is at its cap of "+strconv.Itoa(maxInstanceAliases)+" derived names; the rest of the app's instances here serve on their own hosts only")
				break
			}
			*budget--
			desired[name] = true
			if a, ok := have[name]; ok && a.Host == rt.Host && a.Account == c.Account && a.App == c.App {
				if a.DNSCheckedAt == 0 && unstamped != nil {
					unstamped(name) // written earlier, never looked at yet (#1516)
				}
				continue // already the row we want: no write, so no reload
			}
			if err := reg.UpsertAlias(registry.RouteAlias{
				Alias: name, Host: rt.Host, Account: c.Account, App: c.App,
				CreatedAt: now().Unix(),
			}); err != nil {
				log.Printf("domains: upsert instance alias %s: %v", name, err)
				incomplete = true
			} else if unstamped != nil {
				unstamped(name)
			}
		}
	}
	return incomplete
}

// ReconcileAliases derives route_aliases, wildcard_domains and route_paths
// from the global claim records. All three tables are wholly pass-owned:
// every row traces to a claim, so removal needs no ownership flag. The
// authoritative tenancy gate is HERE — the door's route check is
// best-effort (it cannot see the registry); a claim only materializes when
// its primary route exists locally AND its account/app match the claim.
// Routes always win a host collision: an alias (plain or catch-all) must
// never shadow a real route.
//
// deploymentRoutes is every hostname a live box in this deployment publishes
// as a REAL route (edgesfile.DeploymentRoutes). It extends "routes always
// win" from this box to the whole fleet, which is the only place the rule
// can be enforced at all: byHost below sees only local routes, and the
// attach door cannot see the registry, because an operator-minted route has
// no instance record to read. nil means "nothing known" and is PERMISSIVE by
// contract — a bucket the fold could not read must never break ordinary
// attach.
// cache, when non-nil, folds the claims through a ClaimCache instead of
// re-reading every claim body. This pass runs on the fast-converge leg — a
// seconds cadence, on every serial bump — so the difference is one bucket
// call against one plus a GET per claim in the deployment, every few
// seconds, on every box. nil is legal and means today's uncached fold.
//
// With no report there is no Region input, so regional claims (#447) derive
// as on a home-region box. A box in another region must call
// ReconcileAliasesReport with AliasReport.Region set, as the agent's
// aliasPassReporting does.
func ReconcileAliases(ctx context.Context, s release.Store, reg *registry.Registry, now func() time.Time, deploymentRoutes map[string]bool, cache *ClaimCache) error {
	return ReconcileAliasesReport(ctx, s, reg, now, deploymentRoutes, cache, nil)
}

// AliasReport is what a ReconcileAliasesReport pass says about itself.
//
// Complete is true only when every input the pass decided from was read and
// every write it made landed. The box advances its domain confirmed time
// (the bound on how stale a path or alias decision may be when the edge asset
// cache acts on it) only after a complete pass, so a pass that logged a
// failure and carried on must say so here, or a stale decision would keep
// being published as current.
//
// The pass can be incomplete and still return nil: the callers' error
// behaviour is unchanged (a failed claim listing is still an error, and an
// errored pass is never complete).
type AliasReport struct {
	// HAIngressRoutes is routing-only input from the existing instance scan.
	// AliasIngress pins accepted names to that target's owner and lifetime.
	HAIngressRoutes map[string]registry.Route
	AliasIngress    map[string]registry.Route

	// RegionalIngress retains accepted regional targets for routing only.
	RegionalIngress map[string]registry.RegionalDomain

	// Complete is the pass's answer; written by ReconcileAliasesReport.
	Complete bool
	// Unstamped is an OUTPUT: the instance catch-all names (deriveInstanceAliases)
	// this pass wrote, or found written, whose DNS has never been checked.
	// Nothing else looks at such a row until the domains loop's next
	// five-minute tick, so the agent hands these to it for an early,
	// host-scoped stamp (StampHealthHosts, #1516): the name's record is the
	// parent's wildcard, there before the instance was.
	Unstamped []string
	// DeploymentRoutesPartial is an INPUT, set by the caller before the pass:
	// the deploymentRoutes it passes came from a read that skipped an
	// unusable edges file (edgesfile.DeploymentRoutesComplete said so). The
	// map is non-nil and still used, but it may be missing the very route a
	// claim conflicts with, so the pass cannot vouch for it.
	DeploymentRoutesPartial bool
	// Region is an INPUT, set by the caller before the pass: this box's
	// region code (ReconcileConfig.Region, "" for the home region). A
	// regional claim (#447) derives its regional_domains rows for this
	// region's placement.
	Region string
	// FleetRefused is an INPUT, set by the caller before the pass: the
	// hosts the edge's fleet arm refuses in a registry listing (fleet public
	// routes spec §4.4, edge.FleetArmVerdict, the decision Reload serves by;
	// this package cannot import the edge, so the agent passes it in). The
	// pass calls it once, on the routes it read. A Wildcard claim whose
	// primary is refused derives no wildcard_domains row, and a row an
	// earlier pass wrote for it goes with the pass's ordinary removal: a
	// refused route must not drive a certificate order anywhere, and this
	// table is the box's own wildcard manager's source. Nil refuses nothing.
	FleetRefused func(routes []registry.Route) map[string]string
	// StartupNoRemoval is an INPUT, set by the caller before the pass, and
	// only by two of the agent's passes: the startup HA ingress pass
	// (runHAIngressStartup), and the alias run of a scoped pass that gave
	// the box a new route (aliasPassAdding, #1653), whose removals are left
	// to the full passes. The pass derives and writes as usual, but removes
	// nothing from route_aliases, wildcard_domains, route_paths,
	// regional_domains or account_namespaces: each row it would have
	// removed is left as it is, and the pass is incomplete.
	// The removal rules themselves are unchanged; the next ordinary pass
	// applies them.
	//
	// Why: removal is only safe on a pass that read every claim, and the
	// startup pass runs under a short deadline with a cold claim cache, so
	// it routinely cannot. On 2026-11-07 (v0.34.14, flagship) it timed out
	// on 75 claim GETs and removed every custom domain those claims had
	// derived; the next pass re-inserted them with a blank dns_status, and
	// the edges file withheld them for about a minute. Before that pass
	// existed (v0.34.4) a restarted box made no removal until its first
	// ordinary pass, which is the behaviour this restores.
	StartupNoRemoval bool
	// AppsDomain is an INPUT, set by the caller before the pass: the
	// deployment's apps domain, from the same PLATFORM_APPS_DOMAIN the
	// domains tick reads (account subdomains spec §4.4). An account
	// namespace claim under it derives <prefix>.<name>.<AppsDomain> beside
	// each of the account's <prefix>.<sqid>.<AppsDomain> routes. "" derives
	// no namespace names and writes no account_namespaces row.
	AppsDomain string
}

// relevantDropped returns the hosts of the listed-but-unread claims that the
// pass cannot afford to have missed. A claim whose GET failed, or whose body
// is unparseable or from a newer schema, always counts: nothing says it is
// not ours. A claim whose GET said "does not exist" is the shape of the fleet
// store door withholding a pending body behind a listing that still shows
// its name (since H5-M8 the door lists only the fleet account's own claims,
// so a foreign one is no longer listed at all; a platform box reads the
// bucket directly), or of a claim detached since the listing; that reaches
// this box's tables only through an account with a route here, since every
// derivation requires the claim's tenancy to match a local route's. So a not-found claim counts only
// if some account it is tied to owns a route in this registry. The account is
// found from what the pass already holds: a local route on the claim's own
// host, an alias row for the host (plain, catch-all star, or an instance name
// under a catch-all parent), or an earlier cached read of the claim. A
// not-found claim tied to no account is not counted. The name reservation
// from the listing is separate and unchanged.
func relevantDropped(dropped []droppedClaim, routes []registry.Route, aliases []registry.RouteAlias) []string {
	var out []string
	var owns map[string]bool
	for _, d := range dropped {
		if !d.notFound {
			out = append(out, d.host)
			continue
		}
		if owns == nil {
			owns = make(map[string]bool, len(routes))
			for _, rt := range routes {
				owns[release.RouteAccount(rt)] = true
			}
		}
		parent, isCatchall := ParseInstanceCatchallHost(d.host)
		isCatchall = isCatchall && InstanceCatchallHost(parent) == d.host
		matters := d.account != "" && owns[d.account]
		for _, rt := range routes {
			if rt.Host == d.host && owns[release.RouteAccount(rt)] {
				matters = true
			}
		}
		for _, a := range aliases {
			tied := a.Alias == d.host || a.Alias == "*."+d.host
			if isCatchall && strings.HasSuffix(a.Alias, "."+parent) &&
				!strings.Contains(strings.TrimSuffix(a.Alias, "."+parent), ".") {
				tied = true
			}
			if tied && owns[a.Account] {
				matters = true
			}
		}
		if matters {
			out = append(out, d.host)
		}
	}
	return out
}

// noteUnstamped adds name to Unstamped; a nil report keeps nothing.
func (r *AliasReport) noteUnstamped(name string) {
	if r != nil {
		r.Unstamped = append(r.Unstamped, name)
	}
}

// ReconcileAliasesReport is ReconcileAliases plus a completeness report. A
// nil rep is legal (ReconcileAliases passes one). rep.Complete is false on
// every error return, and is otherwise written once, at the end, true only if
// none of these happened:
//
//   - the label count for an instance catch-all failed
//   - an alias, instance alias, catch-all alias, wildcard or path upsert failed
//   - an alias, wildcard or path delete failed
//   - a regional_domains set write failed, or a regional row was kept
//     because its claim was listed but not read this pass
//   - a listed claim yielded no claim and the pass cannot rule it out
//     (relevantDropped: any read error, unparseable body or newer schema; a
//     not-found body only when its account owns a route on this box; a
//     not-found account namespace body, never: that is a decision)
//   - an account namespace derived-alias write or account_namespaces write
//     failed, or the startup pass left a recorded name it would drop
//   - deploymentRoutes is nil (its read failed, so the "another box serves
//     this as a route" guard was off for the pass) or rep.DeploymentRoutesPartial
//     says the read skipped an unusable edges file
//
// Refusals that are decisions on bytes the pass did read (a reserved suffix, a
// tenancy mismatch, a cap) are not incomplete: the same input refuses the same
// way every pass.
func ReconcileAliasesReport(ctx context.Context, s release.Store, reg *registry.Registry, now func() time.Time, deploymentRoutes map[string]bool, cache *ClaimCache, rep *AliasReport) error {
	if rep != nil {
		rep.Complete = false // any early error return leaves it so
		rep.RegionalIngress = map[string]registry.RegionalDomain{}
		rep.AliasIngress = map[string]registry.Route{}
		rep.Unstamped = nil
	}
	// incomplete is set at every point that logs a failure and carries on;
	// the report is written once, at the end.
	incomplete := deploymentRoutes == nil || (rep != nil && rep.DeploymentRoutesPartial)
	claims, listed, dropped, err := cache.listWithHosts(ctx, s)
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
	// The edge's fleet-arm refusals over this listing (AliasReport.FleetRefused).
	var fleetRefused map[string]string
	if rep != nil && rep.FleetRefused != nil {
		fleetRefused = rep.FleetRefused(routes)
	}
	existing, err := reg.ListAliases()
	if err != nil {
		return err
	}
	existingRegional, err := reg.ListRegional()
	if err != nil {
		return err
	}
	// Account namespaces (spec §4.4) need the apps domain; without one the
	// pass derives none and writes no account_namespaces row. A namespace
	// claim the listing shows but whose body did not read is sorted here:
	// not-found is a decision (the fleet store door 404s only a foreign or
	// pending body; a store error is not a 404), so it keeps nothing and
	// does not make the pass incomplete; any other failure keeps the name's
	// recorded rows below, and relevantDropped counts it as unread.
	appsDomain := ""
	if rep != nil {
		appsDomain = rep.AppsDomain
	}
	var existingNS map[string]string
	var nsUnread []string
	reportDropped := dropped
	if appsDomain != "" {
		if existingNS, err = reg.ListAccountNamespaces(); err != nil {
			return err
		}
		reportDropped = nil
		for _, d := range dropped {
			if name, ok := ParseNamespaceHost(d.host, appsDomain); ok {
				if d.notFound {
					continue
				}
				nsUnread = append(nsUnread, name)
			}
			reportDropped = append(reportDropped, d)
		}
	}
	if h := relevantDropped(reportDropped, routes, existing); len(h) > 0 {
		log.Printf("domains: %d claim(s) listed but unreadable this pass (e.g. %s) — the pass is incomplete", len(h), h[0])
		incomplete = true
	}
	desired := map[string]bool{}
	desiredWild := map[string]registry.WildcardDomain{}
	desiredPaths := newPathSet()
	desiredRegional := map[string]registry.RegionalDomain{}
	boxRegion := ""
	if rep != nil {
		boxRegion = rep.Region
	}
	wildCount := 0
	for _, c := range claims {
		// A pending claim (#215) is a reservation by someone who has not
		// proved they control the hostname, so it derives nothing at all:
		// no alias, no prefix rows, no wildcard parent, no catch-all. That
		// one skip is what keeps an unproven claim from being served and,
		// because the edge orders certificates only for names it routes,
		// from getting a certificate.
		if c.Pending {
			continue
		}
		// A regional claim (#447, spec §7.2) derives regional_domains rows
		// and, where it is bound here, its wildcard parent; then it
		// continues, so the plain-alias, paths and catch-all halves below
		// never see it.
		if c.Regional() {
			if rep != nil {
				if n, ok := NormalizeAliasHost(c.Host); ok && n == c.Host && !strings.HasSuffix(c.Host, sidecarSuffix) {
					keys := []string{c.Host}
					if c.Wildcard && c.Catchall {
						keys = append(keys, "*."+c.Host)
					}
					for _, k := range keys {
						rep.RegionalIngress[k] = registry.RegionalDomain{Host: k, Target: c.PlacementFor(boxRegion), Account: c.Account, App: c.App, Region: boxRegion}
					}
				}
			}
			if deriveRegional(c, byHost, boxRegion, desiredRegional, now) && c.Wildcard {
				if wildCount >= maxWildcardDomains {
					log.Printf("domains: wildcard %s dropped: per-box cap %d reached", c.Host, maxWildcardDomains)
				} else {
					wildCount++
					desiredWild[c.Host] = registry.WildcardDomain{
						Host: c.Host, Account: c.Account, App: c.App, CreatedAt: now().Unix(),
					}
				}
			}
			continue
		}
		deriveHAIngressAliases(c, byHost, deploymentRoutes, rep)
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
			} else if n, ok := NormalizeAliasHost(c.Host); !ok || n != c.Host {
				// The DOOR's own check (NormalizeAliasHost: shape plus an
				// interior dot, already lower-case): both doors normalise,
				// but this row now becomes a key in a file every edge folds
				// (#287), so a hand-written claim must not reach it.
				log.Printf("domains: alias %s refused: not a normalised hostname", c.Host)
			} else if deploymentRoutes[c.Host] {
				// Another box in this deployment serves this hostname as a
				// REAL route. byHost above can only see this box, and the
				// attach door cannot see the registry at all, so this is the
				// only layer that can refuse a claim on someone else's
				// operator-minted route. Because the desired set is rebuilt
				// every pass, a claim that materialized before this rule
				// existed is dropped here too.
				//
				// Ordered AFTER the shape check on purpose: both refusals are
				// log-only (no caller sees them, so there is no ordering
				// oracle here), and a malformed hostname should be named as
				// malformed rather than as somebody else's route.
				log.Printf("domains: alias %s refused: another box serves that hostname as a route", c.Host)
			} else {
				desired[c.Host] = true
				if err := reg.UpsertAlias(registry.RouteAlias{
					Alias: c.Host, Host: c.Route, Account: c.Account, App: c.App,
					CreatedAt: now().Unix(),
				}); err != nil {
					log.Printf("domains: upsert alias %s: %v", c.Host, err)
					incomplete = true
				}
			}
		}

		// Path derivation (prefix routing), on every box (derivePaths).
		// Ordered BEFORE the wildcard section on purpose: Paths is a third
		// claim capability independent of Wildcard (claims.go's comment on
		// the field), and the wildcard section below `continue`s for every
		// non-Wildcard claim — placed after that, a Paths-only claim would
		// never reach this block.
		if len(c.Paths) > 0 {
			derivePaths(c, byHost, desiredPaths)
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
		// A primary the edge refuses (fleet public routes §4.4) derives no
		// parent: not desired, so an earlier row is removed below like any
		// other. The catch-all alias is derived as before; the edge folds
		// nothing onto a refused primary and the edges file publishes none
		// of it.
		if _, refused := fleetRefused[rt.Host]; !refused {
			if wildCount >= maxWildcardDomains {
				log.Printf("domains: wildcard %s dropped: per-box cap %d reached", c.Host, maxWildcardDomains)
				continue
			}
			wildCount++
			desiredWild[c.Host] = registry.WildcardDomain{
				Host: c.Host, Account: c.Account, App: c.App, CreatedAt: now().Unix(),
			}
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
			} else if deploymentRoutes[star] {
				// THE STAR, never c.Host. A first-route claim's own host is
				// published as a real (non-alias) route by the claimant's OWN
				// box — that is what "first route" means — so keying this on
				// c.Host would refuse the catch-all for every wildcard
				// first-route claim in the deployment, on the very box that
				// owns it. The woodstar.app class, live today. What must not
				// be shadowed here is a real route literally NAMED "*.<host>",
				// which is what star asks about.
				log.Printf("domains: catch-all %s refused: another box serves that hostname as a route", star)
			} else {
				desired[star] = true
				if err := reg.UpsertAlias(registry.RouteAlias{
					Alias: star, Host: primaryHost, Account: c.Account, App: c.App,
					CreatedAt: now().Unix(),
				}); err != nil {
					log.Printf("domains: upsert catch-all %s: %v", star, err)
					incomplete = true
				}
			}
		}
	}
	budget := maxInstanceAliases
	if deriveInstanceAliases(claims, listed, routes, byHost, existing, deploymentRoutes, desired,
		func(account, app string) (map[string]int, map[string]bool, error) {
			// The judge rides in the pass's context (provision.WithLifetimes
			// records it here too); none is today's key count.
			return InstanceLabelCountsJudged(ctx, s, InstanceObserverFrom(ctx), account, app, 2)
		}, &budget, reg, now, rep.noteUnstamped) {
		incomplete = true
	}
	noRemoval := rep != nil && rep.StartupNoRemoval
	if appsDomain != "" {
		held, _ := AccountNamespaces(claims, appsDomain)
		kept := map[string]string{}
		for _, name := range nsUnread {
			if sqid, ok := existingNS[name]; ok {
				kept[name] = sqid
			}
		}
		// Kept rows first, so at the cap a name whose body did not read keeps
		// what it had rather than losing it to newly derived names.
		keepNamespaceAliases(kept, appsDomain, existing, listed, byHost, deploymentRoutes, desired, &budget)
		if deriveNamespaceAliases(held, appsDomain, routes, byHost, existing, listed, deploymentRoutes, desired, &budget, reg, now, rep) {
			incomplete = true
		}
		if repairNamespaceStatus(claims, held, kept, appsDomain, existing, listed, desired, reg, now) {
			incomplete = true
		}
		if writeAccountNamespaces(reg, existingNS, held, kept, noRemoval) {
			incomplete = true
		}
	}
	for _, a := range existing {
		if !desired[a.Alias] {
			if noRemoval {
				incomplete = true // left for the next ordinary pass
				continue
			}
			if err := reg.DeleteAlias(a.Alias); err != nil {
				log.Printf("domains: remove alias %s: %v", a.Alias, err)
				incomplete = true
			}
		}
	}

	// regional_domains is wholly pass-owned too, with one exception: a row
	// whose claim the listing shows but whose body this pass did not read
	// (a failed GET, an unparseable body, a not-found) is kept exactly as
	// it is, and the pass is incomplete. Reload judges a kept row again
	// against the routes it serves (spec §7.3), so keeping it never binds a
	// target that has stopped qualifying. A no-removal pass keeps every row
	// it would have removed, as it keeps aliases (#1653, Astra R2).
	unread := make(map[string]bool, len(dropped))
	for _, d := range dropped {
		unread[d.host] = true
	}
	if writeRegional(reg, existingRegional, desiredRegional, unread, noRemoval) {
		incomplete = true
	}

	// wildcard_domains is wholly pass-owned, like route_aliases.
	existingWild, err := reg.ListWildcardDomains()
	if err != nil {
		return err
	}
	// One exception (#447, T4+T5 R1 P2-1): a regional claim listed but not
	// read this pass keeps its rows (above), and its wildcard parent stays
	// with them while the kept binding still serves here, i.e. the kept
	// apex row names a target that release.RegionalTarget accepts on the
	// routes this pass read, for the row's own account, app and region (the
	// test Reload applies to the same row), and the parent row is of that
	// same account and app. It counts against the per-box cap like any
	// other parent. Without it the parent goes, the edges file withdraws
	// the certificate-only entry, and the edge stops presenting the
	// wildcard for names the kept row still serves.
	keptRegional := make(map[string]registry.RegionalDomain, len(existingRegional))
	for _, d := range existingRegional {
		keptRegional[d.Host] = d
	}
	for _, w := range existingWild {
		if _, ok := desiredWild[w.Host]; ok || !unread[w.Host] {
			continue
		}
		row, ok := keptRegional[w.Host]
		if !ok || row.Target == "" || row.Account != w.Account || row.App != w.App {
			continue
		}
		if rt, ok := byHost[row.Target]; !ok || !release.RegionalTarget(rt, row.Account, row.App, row.Region) {
			continue
		}
		if wildCount >= maxWildcardDomains {
			log.Printf("domains: wildcard %s dropped: per-box cap %d reached", w.Host, maxWildcardDomains)
			continue
		}
		wildCount++
		desiredWild[w.Host] = w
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
				incomplete = true
			}
		}
	}
	for _, e := range existingWild {
		if _, ok := desiredWild[e.Host]; !ok {
			if noRemoval {
				incomplete = true // left for the next ordinary pass
				continue
			}
			if err := reg.DeleteWildcardDomain(e.Host); err != nil {
				log.Printf("domains: remove wildcard %s: %v", e.Host, err)
				incomplete = true
			}
		}
	}

	// route_paths is wholly pass-owned, like route_aliases and
	// wildcard_domains: every row traces to a claim's Paths entry, so a
	// prefix removed from a republished map disappears here with no delete
	// verb anywhere. That is exactly how a per-account rollback reaches the
	// edge.
	//
	// The same one exception as regional_domains above: a host whose claim
	// the listing shows but whose body this pass did not read keeps its
	// rows as they are, and the pass is incomplete. Every box holds every
	// path-routed host's rows, so dropping them on one failed read and
	// adding them back on the next would churn the whole map on every box.
	pathsIncomplete, err := writePaths(reg, desiredPaths, noRemoval, unread)
	if err != nil {
		return err
	}
	if pathsIncomplete {
		incomplete = true
	}
	if rep != nil {
		rep.Complete = !incomplete
	}
	return nil
}

// upsertPathHook, when set, is called for each route_paths row the reconcile
// pass is about to upsert (writePaths, pathwrite.go). nil in production; the
// cost tests count writes with it.
var upsertPathHook func(registry.RoutePath)

// deriveRegional adds a regional claim's desired regional_domains rows (#447,
// spec §7.2) for a box in boxRegion: the claim's host and, with Wildcard and
// Catchall, "*.<host>", each naming the claim's placement for boxRegion when
// that route is on this box and release.RegionalTarget accepts it, and ""
// (deny here) otherwise. The rows are desired on every box, bound or not, and
// whether or not a real route holds the key: the edge's Reload gives the key
// a deny entry over such a route (ruling 5b), so the row is never shadowed.
//
// A regional claim's capabilities are fixed from its creation (ruling 6), so
// the set of keys never changes: the first pass that reads the claim writes
// the apex and the star together.
//
// It reports whether this box is bound (a target was kept). A claim host that
// is not a normalised hostname, or is under the reserved sidecar suffix,
// derives nothing: the key would become an edge routing key.
func deriveRegional(c Claim, byHost map[string]registry.Route, boxRegion string, desired map[string]registry.RegionalDomain, now func() time.Time) (bound bool) {
	if n, ok := NormalizeAliasHost(c.Host); !ok || n != c.Host || strings.HasSuffix(c.Host, sidecarSuffix) {
		log.Printf("domains: regional %s refused: not a normalised hostname", c.Host)
		return false
	}
	t := c.PlacementFor(boxRegion)
	if rt, ok := byHost[t]; t == "" || !ok || !release.RegionalTarget(rt, c.Account, c.App, boxRegion) {
		t = ""
	}
	keys := []string{c.Host}
	if c.Wildcard && c.Catchall {
		keys = append(keys, "*."+c.Host)
	}
	for _, k := range keys {
		desired[k] = registry.RegionalDomain{
			Host: k, Target: t, Account: c.Account, App: c.App, Region: boxRegion,
			CreatedAt: now().Unix(),
		}
	}
	return t != ""
}

// writeRegional brings regional_domains to desired, one claim at a time
// (#447, ruling 7). A claim's rows are its apex and, for a catch-all,
// "*.<apex>"; they are grouped by the apex and written only as a whole set,
// by registry.ReplaceRegionalSet in one transaction, so a box never holds
// one without the other: a box holding a catch-all claim's apex holds its
// star (spec §7.2), and a failed write leaves the claim's rows exactly as
// they were. A claim whose rows already match is not written. A claim no
// longer desired has its rows removed as a set, unless the claim (the
// apex) is in unread, in which case they are kept as they are. It reports
// whether the result is incomplete: a set write failed, or rows were kept.
//
// With noRemoval (AliasReport.StartupNoRemoval) it adds and updates only: a
// claim no longer desired keeps its rows as they are, and a desired set is
// written with any existing key it lacks kept beside it, each time leaving
// the pass incomplete for the next ordinary pass to settle. This holds for
// both passes that set the flag, the startup pass and a scoped pass's alias
// run, because the flag's reason is the same for every table: removal is
// safe only on a pass that read every claim, and neither can vouch for
// that. A regional claim missing from the listing or pending, on a pass
// that also failed elsewhere, would otherwise lose its binding here while
// the box's last HA ingress projection still names it.
func writeRegional(reg *registry.Registry, existing []registry.RegionalDomain, desired map[string]registry.RegionalDomain, unread map[string]bool, noRemoval bool) (incomplete bool) {
	claimOf := func(key string) string { return strings.TrimPrefix(key, "*.") }
	have := map[string][]registry.RegionalDomain{}
	for _, d := range existing {
		have[claimOf(d.Host)] = append(have[claimOf(d.Host)], d)
	}
	want := map[string][]registry.RegionalDomain{}
	for _, d := range desired {
		want[claimOf(d.Host)] = append(want[claimOf(d.Host)], d)
	}
	claims := make([]string, 0, len(have)+len(want))
	for c := range want {
		claims = append(claims, c)
	}
	for c := range have {
		if _, ok := want[c]; !ok {
			claims = append(claims, c)
		}
	}
	sort.Strings(claims)
	for _, c := range claims {
		rows, desiredHere := want[c]
		if !desiredHere && unread[c] {
			incomplete = true // kept as they are: the claim was not read
			continue
		}
		if noRemoval {
			if !desiredHere {
				incomplete = true // left for the next ordinary pass
				continue
			}
			if kept := keptRegionalRows(have[c], rows); len(kept) > 0 {
				rows = append(slices.Clip(rows), kept...)
				incomplete = true // its dropped keys are left for the next ordinary pass
			}
		}
		if regionalSetEqual(have[c], rows) {
			continue // already the rows we want: no write
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].Host < rows[j].Host })
		if err := reg.ReplaceRegionalSet(c, rows); err != nil {
			log.Printf("domains: write regional %s (%d row(s)): %v; its rows are left as they were", c, len(rows), err)
			incomplete = true
		}
	}
	return incomplete
}

// keptRegionalRows is the rows of have whose key want lacks: what a
// no-removal pass keeps beside a claim's desired set.
func keptRegionalRows(have, want []registry.RegionalDomain) []registry.RegionalDomain {
	var kept []registry.RegionalDomain
	for _, h := range have {
		if !slices.ContainsFunc(want, func(w registry.RegionalDomain) bool { return w.Host == h.Host }) {
			kept = append(kept, h)
		}
	}
	return kept
}

// regionalSetEqual reports whether two sets of one claim's rows hold the
// same keys with the same target, account, app and region (created_at is
// not part of any decision).
func regionalSetEqual(a, b []registry.RegionalDomain) bool {
	if len(a) != len(b) {
		return false
	}
	byHost := make(map[string]registry.RegionalDomain, len(a))
	for _, d := range a {
		byHost[d.Host] = d
	}
	for _, d := range b {
		h, ok := byHost[d.Host]
		if !ok || h.Target != d.Target || h.Account != d.Account || h.App != d.App || h.Region != d.Region {
			return false
		}
	}
	return true
}

// deriveHAIngressAliases uses this pass's accepted claims and the instance
// scan's metadata. These names never become registry or certificate rows.
func deriveHAIngressAliases(c Claim, local map[string]registry.Route, deployment map[string]bool, rep *AliasReport) {
	if rep == nil || c.Pending || c.Instances || c.Regional() {
		return
	}
	if n, ok := NormalizeAliasHost(c.Host); !ok || n != c.Host || strings.HasSuffix(c.Host, sidecarSuffix) {
		return
	}
	target := c.Route
	if target == "" {
		target = c.Host
	}
	rt, ok := rep.HAIngressRoutes[target]
	if !ok || strings.HasSuffix(target, sidecarSuffix) {
		return
	}
	if rt.Host == "" || !rt.HA {
		// The record scan still knows the target, but cannot authorize it.
		// Keep accepted names unavailable until that scan recovers.
		rt = registry.Route{}
	} else if rt.Host != target || rt.Account != c.Account || rt.App != c.App {
		return
	}
	add := func(name string) {
		if _, taken := local[name]; taken || deployment[name] {
			return
		}
		if _, taken := rep.HAIngressRoutes[name]; taken {
			return
		}
		rep.AliasIngress[name] = rt
	}
	if c.Route != "" {
		add(c.Host)
	}
	if c.Wildcard && c.Catchall {
		if owner, taken := local[c.Host]; taken && (release.RouteAccount(owner) != c.Account || owner.App != c.App) {
			return
		}
		if owner, taken := rep.HAIngressRoutes[c.Host]; taken && (owner.Account != c.Account || owner.App != c.App) {
			return
		}
		add("*." + c.Host)
	}
}

// derivePaths adds a claim's route_paths rows to desired. A claim's Paths
// map splits its own hostname's traffic by leading URL segment; each entry
// names the hostname of the route that serves that segment.
//
// Every box derives every path-routed host's rows (spec §5.1), so a request
// for the host on any box can select a prefix whose target is homed on any
// box. Each end is checked here only where this box can see it:
//
//   - The host: if it is a local route, its tenancy must match the claim,
//     the same rule the alias half follows. If it is not, the rows are
//     still derived; the host's route owner is checked at request time
//     (§5.3).
//   - A target: if it is a local route, today's checks stand: another
//     account's route is refused, and one that is not ready derives
//     nothing. Any kind passes, a service included; registry.PathTarget is
//     the cross-box rule and is never applied here (global constraints:
//     two eligibility rules, never mixed). A target that is not local
//     derives its row, and the edge checks it at request time (§5.3).
//
// The sidecar-suffix refusals and the cap stand on both kinds of box.
func derivePaths(c Claim, byHost map[string]registry.Route, desired *pathSet) {
	if strings.HasSuffix(c.Host, sidecarSuffix) {
		// The alias half's refusal, for the table path-based
		// routing added afterwards. A route_paths row keyed on a
		// reserved-suffix hostname is the same mistake in a
		// different table: it inserts a sidecar's name into the
		// edge's routing map, and edge.go's Kind check never sees
		// it because the row it reads is a path row, not a
		// Kind=="sidecar" route.
		log.Printf("domains: paths on %s refused: reserved sidecar suffix", c.Host)
		return
	}
	if hostRt, ok := byHost[c.Host]; ok && (hostRt.App != c.App || release.RouteAccount(hostRt) != c.Account) {
		log.Printf("domains: paths on %s refused: route belongs to %s/%s, claim says %s/%s",
			c.Host, release.RouteAccount(hostRt), hostRt.App, c.Account, c.App)
		return
	}
	// Sorted so the cap below truncates DETERMINISTICALLY: every box
	// derives this host's rows, and every box must derive the identical
	// subset, or the same URL would resolve differently depending on which
	// edge answered.
	prefixes := make([]string, 0, len(c.Paths))
	for p := range c.Paths {
		prefixes = append(prefixes, p)
	}
	sort.Strings(prefixes)
	if len(prefixes) > MaxPathsPerClaim {
		log.Printf("domains: paths on %s: %d prefixes exceeds the cap of %d, dropping %d in sorted order",
			c.Host, len(prefixes), MaxPathsPerClaim, len(prefixes)-MaxPathsPerClaim)
		prefixes = prefixes[:MaxPathsPerClaim]
	}
	// Refusals and unresolved targets are counted and named ONCE per host
	// per reason per pass, never logged per prefix: this pass runs every
	// ~2s on every box for every path claim, and the claim's tenant chooses
	// what its map holds, so a per-prefix line would let one tenant write
	// 10k lines every two seconds on every box. The count is the operator's
	// signal; the first few names are enough to identify which map is
	// wrong.
	var badPrefix, sidecar, foreign, unready pathTally
	for _, prefix := range prefixes {
		target := c.Paths[prefix]
		if !validPathPrefix(prefix) {
			badPrefix.add(prefix)
			continue
		}
		if strings.HasSuffix(target, sidecarSuffix) {
			// The sharper half of the same refusal, and the one the
			// account check below cannot make: a sidecar is the claim's
			// OWN account's, so pointing a prefix at it passes every
			// tenancy rule this function has. It must still be refused,
			// because the target is the one field here that becomes a
			// proxied upstream — this is the door through which an
			// account could dial its own undialable member. Refused by
			// name, so a box that does not hold the sidecar refuses it
			// too.
			sidecar.add(target)
			continue
		}
		if tgtRt, local := byHost[target]; local {
			// The authorization rule this feature adds: a prefix must
			// never point another tenant's traffic at your backend.
			// Account only — an account routing between its own apps
			// (classic and Go ARE two apps) is the whole use case.
			// Checked before readiness so a cross-tenant target is named
			// as cross-tenant rather than swept into the unresolved count
			// below.
			if release.RouteAccount(tgtRt) != c.Account {
				foreign.add(target + " (" + release.RouteAccount(tgtRt) + ")")
				continue
			}
			if tgtRt.Status != "ready" {
				// A local route mid-provision. Self-resolving: the row
				// appears on the pass after it goes ready. Until then the
				// prefix falls through to the host's own route — the right
				// failure direction for a migration: a missing destination
				// serves the ORIGIN, never a 404. Silent traffic is the
				// danger here, not broken traffic, which is why this is
				// logged at all.
				unready.add(target)
				continue
			}
		}
		desired.add(registry.RoutePath{
			Host: c.Host, Prefix: prefix, Target: target,
			Account: c.Account, App: c.App,
		})
	}
	if badPrefix.n > 0 {
		log.Printf("domains: paths on %s: %d prefix(es) refused: not a bare path segment (e.g. %s)",
			c.Host, badPrefix.n, badPrefix.examples())
	}
	if sidecar.n > 0 {
		log.Printf("domains: paths on %s: %d prefix(es) refused: target is under the reserved sidecar suffix, and nothing routes to a sidecar (e.g. %s)",
			c.Host, sidecar.n, sidecar.examples())
	}
	if foreign.n > 0 {
		log.Printf("domains: paths on %s: %d prefix(es) refused: target is another account's route here, claim says %s (e.g. %s)",
			c.Host, foreign.n, c.Account, foreign.examples())
	}
	if unready.n > 0 {
		log.Printf("domains: paths on %s: %d prefix(es) name a local route that is not ready (e.g. %s). Those prefixes serve %s's own route.",
			c.Host, unready.n, unready.examples(), c.Host)
	}
}

// pathTally counts one reason derivePaths skipped a claim's prefixes and
// keeps the first three distinct names it was given, for one log line.
type pathTally struct {
	n  int
	eg []string
}

func (t *pathTally) add(name string) {
	t.n++
	if len(t.eg) < 3 && !slices.Contains(t.eg, name) {
		t.eg = append(t.eg, name)
	}
}

func (t *pathTally) examples() string { return strings.Join(t.eg, ", ") }
