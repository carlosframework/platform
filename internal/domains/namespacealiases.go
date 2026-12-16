package domains

// Account subdomains on each box (spec
// docs/superpowers/specs/2026-11-11-account-subdomains-design.md §4.4, §4.7).
// An account holding the name N has every one of its app URLs
// <prefix>.<sqid>.<apps> served at <prefix>.N.<apps> too. Each box derives
// those names from its own routes as ordinary route_aliases rows, beside the
// instance catch-all's, and records the held names in account_namespaces.

import (
	"log"
	"maps"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// namespaceSaid holds the namespace notices this process has already logged.
// The pass runs every couple of seconds on every box, and a capped box is a
// standing state, not an event.
var namespaceSaid sync.Map

func sayNamespaceOnce(key, msg string) {
	if _, said := namespaceSaid.LoadOrStore(key, true); !said {
		log.Print(msg)
	}
}

// SplitUnderApps splits a host under appsDomain into the label directly
// under the apps domain and everything before it: "c1.shop.bdq.apps.test"
// gives prefix "c1.shop" and label "bdq". ok is false for a host that is not
// at least two labels under appsDomain. Exported, unchanged, for the sign-in
// gate's console (#852 spec §3.5 step 4a).
func SplitUnderApps(host, appsDomain string) (prefix, label string, ok bool) {
	if appsDomain == "" {
		return "", "", false
	}
	rest, ok := strings.CutSuffix(host, "."+appsDomain)
	if !ok {
		return "", "", false
	}
	i := strings.LastIndexByte(rest, '.')
	if i <= 0 || i == len(rest)-1 {
		return "", "", false
	}
	return rest[:i], rest[i+1:], true
}

// namespaceDerivedName is the name a host under sqid's label derives under
// name: "<prefix>.<name>.<appsDomain>". ok is false when the host is not
// under sqid's label or the result is not a normalised alias hostname (too
// long once joined).
func namespaceDerivedName(host, sqid, name, appsDomain string) (string, bool) {
	prefix, label, ok := SplitUnderApps(host, appsDomain)
	if !ok || label != sqid {
		return "", false
	}
	derived := prefix + "." + name + "." + appsDomain
	if n, ok := NormalizeAliasHost(derived); !ok || n != derived || strings.HasSuffix(derived, sidecarSuffix) {
		return "", false
	}
	return derived, true
}

// isNamespaceDerived reports whether a is a row the namespace pass derives:
// its name sits under a held name of a's own account and it points at that
// name's sqid twin (<prefix>.<sqid>.<appsDomain> for <prefix>.<name>.<appsDomain>).
// held is account_namespaces (name to sqid).
func isNamespaceDerived(a registry.RouteAlias, held map[string]string, appsDomain string) bool {
	prefix, name, ok := SplitUnderApps(a.Alias, appsDomain)
	if !ok {
		return false
	}
	sqid, ok := held[name]
	return ok && a.Account == sqid && a.Host == prefix+"."+sqid+"."+appsDomain
}

// namespaceDNSStatus is the DNS status every derived row carries, whatever
// its sqid twin's stamp says (Task 3 fix round 1, controller ruling over
// brief rule 8). The edges file publishes a route under the apps domain
// whatever its stamp, but withholds an alias that is not "pointing"; the
// apps domain's wildcard answers the derived name exactly as it answers the
// twin (spec §4.7), so the derived name is published exactly when its twin
// is, from the pass that writes it.
const namespaceDNSStatus = "pointing"

// deriveNamespaceAliases adds the alias rows the account namespaces derive
// (spec §4.4) to desired and writes them, after deriveInstanceAliases and
// before the pass's removal sweep. held is the names in force (name to
// sqid, AccountNamespaces' byName). For each held name and each route on
// this box that is Provisioned or Platform, not a sidecar or replica row, of
// the name's account, and whose host is <prefix>.<sqid>.<appsDomain> with a
// prefix, the row <prefix>.<name>.<appsDomain> -> that host is derived.
//
// A derived name never beats an exact claim on that name, whoever holds it
// (judged from the listing, so an unread claim still wins), a real route on
// this box or on any live box (deploymentRoutes), or a name the pass already
// desires. The rows share budget with the instance catch-all's names; past
// it nothing more is derived, and that is logged once.
//
// A derived row is written "pointing" (namespaceDNSStatus) and kept so:
// StampHealth leaves these rows alone (isNamespaceDerived), and this pass
// repairs a row of its own that is not "pointing" (repairNamespaceStatus
// does the same for exact claims of the same shape and kept rows).
//
// With a report, HA instances (which are never local routes) derive their
// names into rep.AliasIngress instead, from rep.HAIngressRoutes: an entry
// under the sqid's label that is HA, has a host and is the account's, or a
// zeroed entry under the label (evidence refuses forwarding), which keeps
// the derived name present but unavailable. The precedence is the same,
// plus a name the HA scan knows as its own host or one already accepted.
//
// existing is the alias table as the pass read it, so a row that is already
// right is not rewritten. The result is true when a write failed.
func deriveNamespaceAliases(held map[string]string, appsDomain string, routes []registry.Route, byHost map[string]registry.Route, existing []registry.RouteAlias, listed map[string]bool, deploymentRoutes map[string]bool, desired map[string]bool, budget *int, reg *registry.Registry, now func() time.Time, rep *AliasReport) (incomplete bool) {
	if appsDomain == "" || len(held) == 0 {
		return false
	}
	// Names by account, each sorted, so the cap truncates the same way on
	// every pass.
	namesOf := map[string][]string{}
	for name, sqid := range held {
		namesOf[sqid] = append(namesOf[sqid], name)
	}
	for _, names := range namesOf {
		sort.Strings(names)
	}
	have := make(map[string]registry.RouteAlias, len(existing))
	for _, a := range existing {
		have[a.Alias] = a
	}
	free := func(derived string) bool {
		if listed[derived] || desired[derived] || deploymentRoutes[derived] {
			return false
		}
		_, taken := byHost[derived]
		return !taken
	}
	// routes come from reg.List, in host order.
routes:
	for _, rt := range routes {
		if !(rt.Provisioned || rt.Platform) || rt.IsSidecar() || rt.Replica {
			continue
		}
		sqid := release.RouteAccount(rt)
		for _, name := range namesOf[sqid] {
			derived, ok := namespaceDerivedName(rt.Host, sqid, name, appsDomain)
			if !ok || !free(derived) {
				continue
			}
			if *budget <= 0 {
				sayNamespaceOnce("cap", "domains: account namespaces: this box is at its cap of "+strconv.Itoa(maxInstanceAliases)+
					" derived names; the rest of its app URLs serve on their <sqid> hosts only")
				break routes
			}
			*budget--
			desired[derived] = true
			a, had := have[derived]
			if !had || a.Host != rt.Host || a.Account != sqid || a.App != rt.App {
				if err := reg.UpsertAlias(registry.RouteAlias{
					Alias: derived, Host: rt.Host, Account: sqid, App: rt.App,
					DNSStatus: namespaceDNSStatus, DNSCheckedAt: now().Unix(), CreatedAt: now().Unix(),
				}); err != nil {
					log.Printf("domains: upsert account namespace alias %s: %v", derived, err)
					incomplete = true
					continue
				}
			}
			// UpsertAlias never rewrites dns_status on a row that exists.
			if had && a.DNSStatus != namespaceDNSStatus {
				if err := reg.SetAliasDNSStatus(derived, namespaceDNSStatus, now().Unix()); err != nil {
					log.Printf("domains: stamp account namespace alias %s: %v", derived, err)
					incomplete = true
				}
			}
		}
	}
	if rep == nil || len(rep.HAIngressRoutes) == 0 {
		return incomplete
	}
	keys := make([]string, 0, len(rep.HAIngressRoutes))
	for k := range rep.HAIngressRoutes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		_, sqid, ok := SplitUnderApps(key, appsDomain)
		if !ok {
			continue
		}
		rt := rep.HAIngressRoutes[key]
		if rt.Host == "" || !rt.HA {
			rt = registry.Route{} // known, but its evidence refuses forwarding
		} else if rt.Host != key || rt.Account != sqid {
			continue
		}
		for _, name := range namesOf[sqid] {
			derived, ok := namespaceDerivedName(key, sqid, name, appsDomain)
			if !ok || listed[derived] || deploymentRoutes[derived] {
				continue
			}
			if _, taken := byHost[derived]; taken {
				continue
			}
			if _, taken := rep.HAIngressRoutes[derived]; taken {
				continue
			}
			if _, taken := rep.AliasIngress[derived]; taken {
				continue
			}
			rep.AliasIngress[derived] = rt
		}
	}
	return incomplete
}

// keepNamespaceAliases keeps, for this pass, the derived rows of names whose
// namespace claim the listing shows but whose body was not read (kept: name
// to the sqid account_namespaces recorded for it). Only rows that
// isNamespaceDerived says belong to that recorded account are kept, and only
// while no exact claim or real route has taken the name since. They count
// against budget like any derived row.
func keepNamespaceAliases(kept map[string]string, appsDomain string, existing []registry.RouteAlias, listed map[string]bool, byHost map[string]registry.Route, deploymentRoutes map[string]bool, desired map[string]bool, budget *int) {
	if len(kept) == 0 {
		return
	}
	for _, a := range existing {
		if !isNamespaceDerived(a, kept, appsDomain) {
			continue
		}
		if listed[a.Alias] || desired[a.Alias] || deploymentRoutes[a.Alias] {
			continue
		}
		if _, taken := byHost[a.Alias]; taken {
			continue
		}
		if *budget <= 0 {
			sayNamespaceOnce("cap", "domains: account namespaces: this box is at its cap of "+strconv.Itoa(maxInstanceAliases)+
				" derived names; the rest of its app URLs serve on their <sqid> hosts only")
			return
		}
		*budget--
		desired[a.Alias] = true
	}
}

// writeAccountNamespaces brings account_namespaces to the names this pass
// holds (held, from the claims it read) plus the names it kept because their
// claim body did not read (kept, as recorded). It writes once, and only when
// the table differs. With noRemoval (the startup pass) the table does not
// shrink, matching the alias rows that pass leaves: a recorded name the pass
// would drop stays, and the pass is incomplete. The result is true when a
// name was left for the next pass or the write failed.
func writeAccountNamespaces(reg *registry.Registry, existing, held, kept map[string]string, noRemoval bool) (incomplete bool) {
	want := make(map[string]string, len(held)+len(kept))
	for name, sqid := range kept {
		want[name] = sqid
	}
	for name, sqid := range held {
		want[name] = sqid
	}
	if noRemoval {
		for name, sqid := range existing {
			if _, ok := want[name]; !ok {
				want[name] = sqid
				incomplete = true // left for the next ordinary pass
			}
		}
	}
	if maps.Equal(want, existing) {
		return incomplete
	}
	if err := reg.SetAccountNamespaces(want); err != nil {
		log.Printf("domains: write account namespaces (%d name(s)): %v; the table is left as it was", len(want), err)
		return true
	}
	return incomplete
}

// repairNamespaceStatus keeps "pointing" the two kinds of derived-shape row
// deriveNamespaceAliases does not write itself, since StampHealth skips
// every row isNamespaceDerived names:
//
//   - a row an exact claim made in the derived shape (bdq's claim on
//     shop.harbour.<apps> naming shop.bdq.<apps>): the claim wins the name,
//     and its row is inserted with no status, which would never publish. It
//     is judged from the claim this pass accepted (desired), so a row the
//     plain-alias half inserted on this very pass is repaired too;
//   - a row kept for a namespace whose body did not read (kept).
//
// Both are judged against held and kept names together: the table keeps a
// kept name, so StampHealth skips an exact claim's derived-shape row under
// it too, and the claim must be repaired while the body stays unread.
//
// The result is true when a write failed.
func repairNamespaceStatus(claims []Claim, held, kept map[string]string, appsDomain string, existing []registry.RouteAlias, listed, desired map[string]bool, reg *registry.Registry, now func() time.Time) (incomplete bool) {
	have := make(map[string]registry.RouteAlias, len(existing))
	for _, a := range existing {
		have[a.Alias] = a
	}
	names := make(map[string]string, len(held)+len(kept))
	for name, sqid := range kept {
		names[name] = sqid
	}
	for name, sqid := range held {
		names[name] = sqid
	}
	fix := func(alias string) {
		if err := reg.SetAliasDNSStatus(alias, namespaceDNSStatus, now().Unix()); err != nil {
			log.Printf("domains: stamp account namespace alias %s: %v", alias, err)
			incomplete = true
		}
	}
	for _, c := range claims {
		if c.Pending || c.Route == "" || c.Regional() || !desired[c.Host] {
			continue
		}
		if !isNamespaceDerived(registry.RouteAlias{Alias: c.Host, Host: c.Route, Account: c.Account}, names, appsDomain) {
			continue
		}
		if a, ok := have[c.Host]; ok && a.DNSStatus == namespaceDNSStatus {
			continue
		}
		fix(c.Host)
	}
	for _, a := range existing {
		if listed[a.Alias] || !desired[a.Alias] || a.DNSStatus == namespaceDNSStatus || !isNamespaceDerived(a, kept, appsDomain) {
			continue
		}
		fix(a.Alias)
	}
	return incomplete
}
