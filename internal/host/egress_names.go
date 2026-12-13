package host

// The names loop (#1732): an app's egress allow may name a host, such as
// a managed Redis endpoint whose nodes move, and this loop keeps the
// addresses that name opens current on this box. The policy converge
// writes each name into its rows' egress_allow column as a token with no
// addresses ("<name>="); this loop resolves the name (egressname: the
// box's nameservers, re-asked on the answer's TTL) and rewrites the
// token's addresses ("<name>=10.0.3.17,10.0.4.9") with a compare-and-swap
// on the column (registry.SetEgressAllowIf), so a converge that lands in
// between is never overwritten. The column moving is what the egress
// nudge watches, so root re-asserts the slice within its next beat, and
// root holds every address to the rules an operator's address meets.
//
// Root resolves nothing. Everything this loop writes it could already
// write as an address entry; root's checks do not trust it any more for
// a name.
//
// A name that has not resolved since the agent started keeps whatever its
// token holds, so a restart, or a nameserver outage, never closes an
// address. Each address is checked against the fleet's published box
// addresses (control/edges/, as the console's grant check reads them):
// when those cannot be read the loop resolves nothing that pass, and the
// tokens stay as they are.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/egressaddr"
	"github.com/carlosframework/platform/internal/egressname"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// egressNamesTick is the loop's beat: it lists the registry when the
// snapshot moved or a name is due, and otherwise reads only the
// fingerprint, the way the egress nudge does.
const egressNamesTick = 2 * time.Second

// egressNamesRelist is the longest the loop goes without listing.
const egressNamesRelist = 30 * time.Second

// egressNamesRegistry is what the loop reads and writes;
// *registry.Registry satisfies it.
type egressNamesRegistry interface {
	SnapshotFingerprint() (string, error)
	List() ([]registry.Route, error)
	SetEgressAllowIf(ctx context.Context, host, expect, next string) (bool, error)
}

// egressNames is the loop's state. One goroutine runs pass; State is read
// by the status tick.
type egressNames struct {
	reg   egressNamesRegistry
	cache *egressname.Cache
	// fleet reads the fleet's published box addresses (control/edges/);
	// nil skips the check (tests).
	fleet func(context.Context) (edgesfile.AddrInventory, error)
	now   func() time.Time
	logf  func(string, ...any)

	inv      atomic.Pointer[edgesfile.AddrInventory] // the last inventory read whole
	fp       string
	haveFP   bool
	listedAt time.Time
	retry    bool // a write lost its compare-and-swap: list again next beat
	errs     int
	refused  bool      // the store refused control/edges/ at the last read
	fleetAt  time.Time // when the fleet's addresses were last read whole, or refused
}

// armedEgressNames is the running loop, for the status tick; nil until it
// starts.
var armedEgressNames atomic.Pointer[egressNames]

// runEgressNames runs n's beat for the life of ctx.
func runEgressNames(ctx context.Context, n *egressNames) {
	armedEgressNames.Store(n)
	log.Printf("agent: egress names loop armed (%s beat)", egressNamesTick)
	tick := time.NewTicker(egressNamesTick)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			n.tick(ctx)
		}
	}
}

// egressLoops starts the agent's two egress loops: the nudge, which tells
// root about a changed allow, and the names loop, which keeps the
// addresses of granted names current in the rows.
func egressLoops(ctx context.Context, reg *registry.Registry, c interface {
	Egress(context.Context, string) error
}) {
	go egressNudgeLoop(ctx, reg, c)
	go egressNamesLoopOpening(ctx, reg)
}

// egressNamesLoopOpening runs the loop with the deployment store opened
// on first use and retried until it opens: until then the fleet check
// cannot be made and the loop resolves nothing (readFleet).
func egressNamesLoopOpening(ctx context.Context, reg *registry.Registry) {
	n := newEgressNames(reg, &egressname.Resolver{})
	var store release.Store
	var cache edgesfile.AddrCache
	n.fleet = func(ctx context.Context) (edgesfile.AddrInventory, error) {
		if store == nil {
			s, err := openDeployStore(ctx)
			if err != nil {
				return edgesfile.AddrInventory{}, fmt.Errorf("open the deployment store: %w", err)
			}
			store = s
		}
		return edgesfile.ReadAddrsCached(ctx, store, &cache)
	}
	runEgressNames(ctx, n)
}

func newEgressNames(reg egressNamesRegistry, r *egressname.Resolver) *egressNames {
	n := &egressNames{reg: reg, now: time.Now, logf: log.Printf}
	n.cache = &egressname.Cache{Lookup: r.Lookup, Check: n.fleetCheck}
	return n
}

// fleetCheck refuses an address a box of this fleet publishes, from the
// inventory the current pass read.
func (n *egressNames) fleetCheck(a netip.Addr) string {
	inv := n.inv.Load()
	if inv == nil {
		return ""
	}
	if box, ok := inv.Holder(a); ok {
		return fmt.Sprintf("%s is an address of box %s", a, box)
	}
	return ""
}

// tick is one beat: a pass when the registry snapshot moved, a name is
// due, a write needs retrying, or egressNamesRelist has passed.
func (n *egressNames) tick(ctx context.Context) {
	fp, err := n.reg.SnapshotFingerprint()
	if err != nil {
		n.regErr("registry poll", err)
		return
	}
	now := n.now()
	due := n.cache.NextDue()
	if n.haveFP && fp == n.fp && !n.retry && (due.IsZero() || now.Before(due)) && now.Sub(n.listedAt) < egressNamesRelist {
		return
	}
	rows, err := n.reg.List()
	if err != nil {
		n.regErr("registry list", err)
		return
	}
	n.errs = 0
	n.fp, n.haveFP, n.listedAt, n.retry = fp, true, now, false
	n.pass(ctx, rows)
}

// pass resolves the names rows use and rewrites each row's tokens whose
// addresses moved.
func (n *egressNames) pass(ctx context.Context, rows []registry.Route) {
	names := rowNames(rows)
	n.seed(rows)
	if len(names) > 0 && n.readFleet(ctx) {
		n.cache.Refresh(ctx, names)
	} else if len(names) == 0 {
		n.cache.Refresh(ctx, nil) // forget every name
	}
	for _, rt := range rows {
		if !nameRow(rt) {
			continue
		}
		next := n.rewrite(rt.EgressAllow)
		if next == rt.EgressAllow {
			continue
		}
		ok, err := n.reg.SetEgressAllowIf(ctx, rt.Host, rt.EgressAllow, next)
		switch {
		case err != nil:
			n.retry = true
			n.logf("agent: egress names: %s: write: %v", rt.Host, err)
		case !ok:
			n.retry = true // the column moved since the list: read it again
		default:
			n.logf("agent: egress names: %s: egress %q -> %q", rt.Host, rt.EgressAllow, next)
		}
	}
}

// seed gives the cache, for a name it does not know yet, the addresses the
// rows already hold for it (egressname.Cache.Seed), so a restarted agent
// keeps them and lets them linger.
func (n *egressNames) seed(rows []registry.Route) {
	held := map[string][]string{}
	var names []string
	for _, rt := range rows {
		if !nameRow(rt) {
			continue
		}
		for _, tok := range strings.Fields(rt.EgressAllow) {
			name, addrs, ok := egressaddr.SplitNameToken(tok)
			if !ok || !egressaddr.ValidStoredName(name) {
				continue
			}
			if _, seen := held[name]; !seen {
				names = append(names, name)
				held[name] = []string{}
			}
			for _, a := range addrs {
				if !slices.Contains(held[name], a) {
					held[name] = append(held[name], a)
				}
			}
		}
	}
	// Every row's addresses for a name together, whatever the rows' order:
	// the cache seeds a name once, from the first call.
	for _, name := range names {
		n.cache.Seed(name, held[name])
	}
}

// egressNamesFleetEvery is how long one read of the fleet's box addresses
// (or a store's refusal to give them) is used before reading again.
const egressNamesFleetEvery = 2 * time.Minute

// readFleet makes n.inv the fleet's box addresses for this pass, and
// reports whether the pass may resolve. A read is used for
// egressNamesFleetEvery. A read that fails, or names a file it could not
// read or a box publishing no addresses, cannot vouch for every box: the
// last whole read stands in when there is one, and with none the pass
// resolves nothing, so the tokens stay as they are.
//
// A store that refuses control/edges/ (a fleet box: the door lists only
// app policies) cannot check at all, as the console cannot check the
// boxes it names not_checked: the pass resolves, root still refuses this
// box's own addresses, and the console checked the name's answer against
// every published box when it was granted (checkEgressGrant).
func (n *egressNames) readFleet(ctx context.Context) bool {
	if n.fleet == nil {
		return true
	}
	now := n.now()
	if !n.fleetAt.IsZero() && now.Sub(n.fleetAt) < egressNamesFleetEvery {
		return n.refused || n.inv.Load() != nil
	}
	inv, err := n.fleet(ctx)
	if err == nil && (len(inv.Unreadable) > 0 || len(inv.Missing) > 0) {
		err = fmt.Errorf("unreadable %v, publishing no addresses %v", inv.Unreadable, inv.Missing)
	}
	switch {
	case errors.Is(err, release.ErrRefused):
		if !n.refused {
			n.logf("agent: egress names: the fleet's box addresses are not readable from this box (%v); a name's addresses are checked against this box's own addresses only", err)
		}
		n.refused, n.fleetAt = true, now
		n.inv.Store(nil)
		return true
	case err != nil:
		n.regErr("fleet addresses", err)
		return n.inv.Load() != nil
	}
	n.refused, n.fleetAt = false, now
	n.inv.Store(&inv)
	return true
}

// rewrite is col with each name token's addresses as the cache holds them
// now; a name the cache has not resolved keeps its token.
func (n *egressNames) rewrite(col string) string {
	toks := strings.Fields(col)
	for i, tok := range toks {
		name, _, ok := egressaddr.SplitNameToken(tok)
		if !ok {
			continue
		}
		if st, ok := n.cache.State(name); ok && st.Resolved {
			toks[i] = egressaddr.NameToken(name, st.Addrs)
		}
	}
	return strings.Join(toks, " ")
}

// nameRow is whether rt is a row whose name tokens the loop keeps: an
// instance row (the only kind the policy converge writes), not a demo,
// holding at least one name token.
func nameRow(rt registry.Route) bool {
	if rt.Kind != "instance" || rt.IsDemo() || rt.IsSidecar() {
		return false
	}
	for _, tok := range strings.Fields(rt.EgressAllow) {
		if _, _, ok := egressaddr.SplitNameToken(tok); ok {
			return true
		}
	}
	return false
}

// rowNames is every valid name rows' tokens hold, sorted, once each.
func rowNames(rows []registry.Route) []string {
	var out []string
	for _, rt := range rows {
		if !nameRow(rt) {
			continue
		}
		for _, tok := range strings.Fields(rt.EgressAllow) {
			if name, _, ok := egressaddr.SplitNameToken(tok); ok && egressaddr.ValidStoredName(name) {
				out = append(out, name)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (n *egressNames) regErr(what string, err error) {
	n.errs++
	if n.errs == 1 || n.errs%300 == 0 {
		n.logf("agent: egress names: %s error (#%d): %v", what, n.errs, err)
	}
}

// egressNameStates is the names loop's state for each name in names, for
// the status tick; nil when the loop is not running.
func egressNameStates(names []string) map[string]egressname.State {
	n := armedEgressNames.Load()
	if n == nil || len(names) == 0 {
		return nil
	}
	out := make(map[string]egressname.State, len(names))
	for _, name := range names {
		if st, ok := n.cache.State(name); ok {
			out[name] = st
		}
	}
	return out
}
