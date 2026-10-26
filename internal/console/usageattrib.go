package console

// Usage attribution (#390): whose is a sampled unit's reading?
//
// The readings are fleet-wide: every box writes metrics/boxes/<box>/ and the
// sweeps read all of it. Until #390 the owner of each reading came from the
// console box's own registry, so an instance on any other box matched no
// route and was charged to the ops account as platform overhead, and the
// statements pass, which re-sweeps the whole month, moved an instance's
// earlier hours to ops as soon as it left the console's box.
//
// The rule now: a reading is an account's only on evidence that holds for
// the whole time the reading covers. Two things qualify.
//
//  1. The box's own tag on the reading (metrics.UnitSample.Owner,
//     docs/superpowers/notes/remote-instance-metrics.md): the box vouches
//     that everything the reading measured was that tenant's. A day
//     rollup's hour carries, per unit, each tenant's tagged samples
//     aggregated alone (metrics.HourAgg.Owned), so the statements count the
//     tagged part of an hour for its tenant and the untagged part for none.
//  2. A hostname that names its account by construction: <...>.<sqid>.<apps
//     domain>, the account's own platform namespace (the console pins a
//     self-serve app's domain to it, handleAPIInstanceEnable), or a
//     sidecar's synthetic <name>.<app>.<sqid>.sidecar.internal
//     (provision.SidecarHost). No other account can ever hold such a host,
//     before, during or after any move, delete or recreate, and account
//     sqids are never reused. The sqid must be a live console account.
//
// What does not qualify, and why (Astra, round 1): a record's created_at says
// when the record was written, not whose process the box was running (a box
// can keep a predecessor's row and process after a successor's record
// exists); a box's report and the console box's routes say who holds a host
// now, not who held it during an earlier hour of the month; and a unit name
// stamped on a console-box route is not an identity on any other box. So an
// instance unit (carlos-exec@<host>, carlos-app@<host>.service) on a host
// outside every account's namespace, with no tag, and a unit stamped on a
// tenant's console-box route, are counted against no account, not even the
// platform's, and the sweep logs them. Any other unit is the platform's own
// overhead, charged to release.OpsAccount as before.
//
// Nothing here reads the bucket: the namespace needs only the console's
// account list and apps domain. Records are read only for display, to name
// an instance's app (appNames).

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// unitClass is what a sampled unit is, for usage.
type unitClass int

const (
	// unitPlatform is not a tenant's workload: the platform's own
	// overhead, charged to release.OpsAccount.
	unitPlatform unitClass = iota
	// unitTenant is a reading whose account is established.
	unitTenant
	// unitUnknown is a tenant's workload whose account cannot be
	// established. It is counted against no account.
	unitUnknown
)

// unitOwnership is one reading's owner. owner.App is set only when the
// evidence names it (a tag, a sidecar's host); the account is what
// attribution establishes.
type unitOwnership struct {
	class unitClass
	host  string
	owner metrics.Owner
}

// usageAttribution answers unitOwnership for every reading of one pass. It is
// built once per pass (newUsageAttribution) and reads nothing after that.
type usageAttribution struct {
	// appsDomain is the console's platform apps domain; "" switches the
	// namespace rule off, and then only tags attribute instances.
	appsDomain string
	// accounts is every live console account's sqid.
	accounts map[string]bool
	// tenantStamped is every unit stamped on a console-box route of a
	// tenant (an account other than the platform's own).
	tenantStamped map[string]bool
}

// newUsageAttribution builds the attribution: the console's accounts and
// apps domain, and the units stamped on the console box's routes (routes
// may be nil when it has no registry).
func (s *Server) newUsageAttribution(routes []registry.Route) (*usageAttribution, error) {
	accts, err := s.store.Accounts()
	if err != nil {
		return nil, fmt.Errorf("accounts: %w", err)
	}
	a := &usageAttribution{
		appsDomain:    strings.ToLower(strings.TrimSuffix(s.cfg.AppsDomain, ".")),
		accounts:      map[string]bool{},
		tenantStamped: map[string]bool{},
	}
	for _, acct := range accts {
		a.accounts[acct.Sqid] = true
	}
	for _, rt := range routes {
		if rt.Unit != "" && release.RouteAccount(rt) != release.OpsAccount {
			a.tenantStamped[rt.Unit] = true
		}
	}
	return a, nil
}

// passAttribution is newUsageAttribution for a pass that writes: the console
// box's registry must open (openPassRegistry: never an empty one created in
// its place), or the pass writes nothing.
func (s *Server) passAttribution() (*usageAttribution, error) {
	reg, err := s.openPassRegistry()
	if err != nil {
		return nil, err
	}
	routes, err := reg.List()
	if err != nil {
		return nil, err
	}
	return s.newUsageAttribution(routes)
}

// instanceHost is the host of an instance's unit: carlos-exec@<host> (an
// exec-backed or nested instance, or a sidecar) or carlos-app@<host>.service
// (a unit-backed one). Anything else is not an instance's.
func instanceHost(unit string) (string, bool) {
	const app = "carlos-app@"
	switch {
	case strings.HasPrefix(unit, "carlos-exec@"):
		host := strings.TrimPrefix(unit, "carlos-exec@")
		return host, host != "" && activator.ExecName(host) == unit
	case strings.HasPrefix(unit, app) && strings.HasSuffix(unit, ".service"):
		host := strings.TrimSuffix(strings.TrimPrefix(unit, app), ".service")
		return host, host != "" && activator.UnitName(host) == unit
	}
	return "", false
}

// attribute is the owner of a reading of unit. tag is the tenant the box
// tagged the reading with, nil for none (a rollup hour's whole-unit
// aggregate; its tagged parts come with their owner, HourAgg.Owned).
func (a *usageAttribution) attribute(unit string, tag *metrics.Owner) unitOwnership {
	host, ok := instanceHost(unit)
	if !ok {
		if a.tenantStamped[unit] {
			return unitOwnership{class: unitUnknown}
		}
		return unitOwnership{class: unitPlatform}
	}
	if tag != nil && tag.Account != "" && tag.App != "" {
		return unitOwnership{class: unitTenant, host: host, owner: *tag}
	}
	if o, ok := a.namespaceOwner(host); ok {
		return unitOwnership{class: unitTenant, host: host, owner: o}
	}
	return unitOwnership{class: unitUnknown, host: host}
}

// namespaceOwner is the account a host names by construction: a sidecar's
// <name>.<app>.<sqid>.sidecar.internal (with its app), or a host under
// <sqid>.<apps domain> with at least one label before the sqid (a bare
// <x>.<apps domain> may be a pre-accounts app's host whose name happens to
// be a sqid). The sqid must be a live console account.
func (a *usageAttribution) namespaceOwner(host string) (metrics.Owner, bool) {
	host = strings.ToLower(host)
	if rest, ok := strings.CutSuffix(host, provision.SidecarSuffix); ok {
		parts := strings.Split(rest, ".")
		if len(parts) == 3 && provision.ValidSidecarName(parts[0]) && release.ValidApp(parts[1]) && a.accounts[parts[2]] {
			return metrics.Owner{Account: parts[2], App: parts[1]}, true
		}
		return metrics.Owner{}, false
	}
	if a.appsDomain == "" {
		return metrics.Owner{}, false
	}
	rest, ok := strings.CutSuffix(host, "."+a.appsDomain)
	if !ok {
		return metrics.Owner{}, false
	}
	i := strings.LastIndexByte(rest, '.')
	if i <= 0 {
		return metrics.Owner{}, false
	}
	sqid := rest[i+1:]
	if !a.accounts[sqid] {
		return metrics.Owner{}, false
	}
	return metrics.Owner{Account: sqid}, true
}

// unattributedUsage tallies the instance-hours a sweep counted against no
// account, by box and unit, for one log line per sweep.
type unattributedUsage map[[2]string]float64

func (u unattributedUsage) add(box, unit string, hours float64) { u[[2]string{box, unit}] += hours }

// log writes the sweep's one line about readings it attributed to no
// account, naming the ten largest.
func (u unattributedUsage) log(from, to time.Time) {
	if len(u) == 0 {
		return
	}
	keys := make([][2]string, 0, len(u))
	var total float64
	for k, h := range u {
		keys = append(keys, k)
		total += h
	}
	sort.Slice(keys, func(i, j int) bool {
		if u[keys[i]] != u[keys[j]] {
			return u[keys[i]] > u[keys[j]]
		}
		return keys[i][0]+keys[i][1] < keys[j][0]+keys[j][1]
	})
	var b strings.Builder
	for i, k := range keys {
		if i == 10 {
			fmt.Fprintf(&b, "; and %d more", len(keys)-10)
			break
		}
		if i > 0 {
			b.WriteString("; ")
		}
		fmt.Fprintf(&b, "%s on box %s %.2f h", k[1], k[0], u[k])
	}
	log.Printf("console: usage attribution %s..%s: %.2f instance-hours on %d units counted against no account (no box tag, and the host is in no account's namespace): %s",
		usageDay(from), usageDay(to), total, len(keys), b.String())
}

func usageDay(t time.Time) string { return t.UTC().Format("2006-01-02") }

// appNames is the app of every instance record by host, for display only
// (the live view's APP column): read tolerantly, so a record that will not
// read leaves its row's app blank and nothing else. ctx bounds the walk.
func (s *Server) appNames(ctx context.Context) map[string]metrics.Owner {
	out := map[string]metrics.Owner{}
	if s.cfg.Releases == nil {
		return out
	}
	src, _ := s.recordWalkStore(ctx, s.cfg.Releases)
	recs, _, err := provision.ListAllRecordsTolerantJudged(ctx, src, provision.JudgeFrom(ctx))
	if err != nil {
		log.Printf("console: instance records for app names: %v", err)
		return out
	}
	for _, rec := range recs {
		out[rec.Host] = metrics.Owner{Account: rec.Account, App: rec.App}
	}
	return out
}
