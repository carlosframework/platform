package activator

// Tenancy is the tenant whose route a live entry's processes were started
// for, and the entry's number: a new entry is a new number, so a reader
// that sees the same number twice knows no wake or stop came between.
type Tenancy struct {
	Account, App string
	Entry        uint64
}

// tenantKey is a route's tenant: its account and app as the row names them.
type tenantKey struct{ acct, app string }

// putEntryLocked is the one way an entry enters a.entries. Every process the
// activator starts into a host's cgroup is an entry's, so recording each
// entry's tenant here records every tenant whose processes the host's
// cgroup has held in this agent's life: a host whose entries have named two
// tenants is mixed for good (Tenancies). An entry whose wake is later
// refused still counts; that errs toward vouching less. The caller holds
// a.mu. TestEntriesEnterThroughPutEntryLocked keeps every insertion here.
func (a *Service) putEntryLocked(host string, e *actEntry) {
	if a.entries == nil {
		a.entries = make(map[string]*actEntry)
	}
	a.entries[host] = e
	a.noteTenantLocked(host, e.route.Account, e.route.App)
}

// noteTenantLocked records that host's cgroup has held, or may hold, a
// process of tenant (acct, app). A second tenant makes the host mixed.
func (a *Service) noteTenantLocked(host, acct, app string) {
	k := tenantKey{acct, app}
	if a.hostTenants == nil {
		a.hostTenants = make(map[string]tenantKey)
	}
	first, ok := a.hostTenants[host]
	if !ok {
		a.hostTenants[host] = k
		return
	}
	if first != k {
		if a.hostMixed == nil {
			a.hostMixed = make(map[string]bool)
		}
		a.hostMixed[host] = true
	}
}

// Tenancies is the metrics sampler's word from the activator on whose
// processes each host's exec cgroup holds (remote instance metrics note,
// docs/superpowers/notes/remote-instance-metrics.md). A host is vouched
// for tenant T only while it has a live entry and every entry this agent
// has made for it named T: its cgroup persists between entries, so CPU
// counters and charged memory can carry an earlier tenant's use, and a
// host that ever had two tenants is never vouched again in this agent's
// life. A route with no account or app vouches nothing, and an entry whose
// route names another tenant than its host's first makes the host mixed
// too. Claim mode retains processes across agent restarts, so it vouches
// nothing. Entry numbers are given the first time an entry is vouched.
func (a *Service) Tenancies() map[string]Tenancy {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cfg.HostWrites.Enabled {
		return nil
	}
	out := make(map[string]Tenancy, len(a.entries))
	for host, e := range a.entries {
		acct, app := e.route.Account, e.route.App
		a.noteTenantLocked(host, acct, app) // a route changed in place
		if a.hostMixed[host] || acct == "" || app == "" {
			continue
		}
		if e.tenancyNo == 0 {
			a.tenancySeq++
			e.tenancyNo = a.tenancySeq
		}
		out[host] = Tenancy{Account: acct, App: app, Entry: e.tenancyNo}
	}
	return out
}
