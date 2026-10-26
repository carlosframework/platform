package metrics

import (
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/registry"
)

// Owner is the tenant whose process a unit's reading measured: the account
// and app of the route the box's activator started it for. The console
// shows a reading on an instance that lives on another box only when this
// names the account and app of the record it is showing
// (docs/superpowers/notes/remote-instance-metrics.md). A tenant, not a
// lifetime: a hostname changes hands between tenants only through its
// row's account or app changing.
type Owner struct {
	Account string `json:"account"`
	App     string `json:"app"`
}

// Live is the activator's word on one host: the tenant of the route its
// live entry was started for, and that entry's number, which is new for
// every new entry (activator.Service.Tenancies).
type Live struct {
	Account, App string
	Entry        uint64
}

// Vouch is one exec cgroup's tenant at one moment, with the entry that
// started its processes.
type Vouch struct {
	Owner Owner
	Entry uint64
}

// Vouched is the box's one statement of whose processes its exec cgroups
// hold: carlos-exec@<host> is vouched for tenant T only while the
// activator's live entry for host was started for T, the registry row for
// host names T too, and host is not a cgroup a previous agent left
// populated. Nothing else is ever vouched: not carlos-app@ units (systemd
// runs them, and they can outlive the agent), not stamped or platform
// units. An empty account or app vouches nothing.
func Vouched(rows []registry.Route, live map[string]Live, leftover func(host string) bool) map[string]Vouch {
	if len(live) == 0 {
		return nil
	}
	out := make(map[string]Vouch, len(live))
	for _, rt := range rows {
		l, ok := live[rt.Host]
		if !ok || rt.Account == "" || rt.App == "" || rt.Account != l.Account || rt.App != l.App {
			continue
		}
		if leftover != nil && leftover(rt.Host) {
			continue
		}
		out[cgroup.ExecName(rt.Host)] = Vouch{Owner: Owner{Account: rt.Account, App: rt.App}, Entry: l.Entry}
	}
	return out
}

// TagUnits stamps each unit's reading with its owner when the box vouched
// for that unit both before and after the cgroup read, for the same tenant
// and the same activator entry. A wake, a stop or a change of tenant
// during the read leaves the reading untagged, which no console shows on
// an instance that lives on another box.
func TagUnits(units map[string]UnitSample, before, after map[string]Vouch) {
	for name, u := range units {
		b, okB := before[name]
		a, okA := after[name]
		if !okB || !okA || a != b {
			continue
		}
		o := b.Owner
		u.Owner = &o
		units[name] = u
	}
}

// CarryTags applies the second half of the tag rule: a unit's CPU fraction
// is the delta from the previous tick's counter of the same cgroup, so its
// reading stays tagged only when the previous tick read that unit for the
// same tenant, or did not read it at all (then there is no delta). prev is
// the previous tick's vouched owner per unit read (nil for one it did not
// vouch); the result is this tick's, made before anything is untagged
// here, for the next call.
func CarryTags(units map[string]UnitSample, prev map[string]*Owner) map[string]*Owner {
	next := make(map[string]*Owner, len(units))
	for name, u := range units {
		next[name] = u.Owner
		if u.Owner == nil {
			continue
		}
		p, read := prev[name]
		if read && (p == nil || *p != *u.Owner) {
			u.Owner = nil
			units[name] = u
		}
	}
	return next
}
