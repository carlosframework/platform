package host

import (
	"log"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/registry"
)

// tenancySource is the activator's half of metricsOwners
// (activator.Service.Tenancies).
type tenancySource interface {
	Tenancies() map[string]activator.Tenancy
}

// metricsOwners is the sampler's one statement of whose processes the box's
// exec cgroups hold (docs/superpowers/notes/remote-instance-metrics.md):
// the activator's live entries joined to the registry's rows by
// metrics.Vouched, leaving out hosts a previous agent left populated. The
// sampler reads it before and after each cgroup read and tags a unit only
// when both agree (metrics.TagUnits). The activator is read first, then the
// registry; nil act (no activator on this box) or an unreadable registry
// vouches nothing, which tags nothing.
func metricsOwners(reg *registry.Registry, act tenancySource, leftover func(string) bool) map[string]metrics.Vouch {
	if act == nil || reg == nil {
		return nil
	}
	ten := act.Tenancies()
	if len(ten) == 0 {
		return nil
	}
	live := make(map[string]metrics.Live, len(ten))
	for host, t := range ten {
		live[host] = metrics.Live{Account: t.Account, App: t.App, Entry: t.Entry}
	}
	routes, err := reg.List()
	if err != nil {
		log.Printf("agent: metrics: read route owners: %v", err)
		return nil
	}
	return metrics.Vouched(routes, live, leftover)
}
