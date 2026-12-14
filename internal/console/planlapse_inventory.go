package console

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/provision"
)

// The kinds of thing a lapse can turn off (plans 4d). Stored in
// plan_lapse_items.kind; keep the strings.
const (
	lapseApp      = "app"
	lapseInstance = "instance"
	lapseSidecar  = "sidecar"
	lapseDomain   = "domain"
)

// lapseRecordsMax bounds one app's instance records in a lapse inventory;
// more is an error, never a partial count.
const lapseRecordsMax = 1000

// lapseThing is one thing a lapse governs.
type lapseThing struct {
	Kind, App, Ref string
	CreatedAt      time.Time
	Catchall       bool // a domain claimed with its catch-all alias
	Keep           bool
}

// lapseInventory is everything a lapsed account runs that its limits
// govern. Things holds apps and instances (the running-things cap).
type lapseInventory struct{ Things, Sidecars, Domains []lapseThing }

// lapseInventory reads the account's live apps, their instance and worker
// records and its custom domain claims. Any read that fails, and any
// record that does not decode, fails the whole call: unknown is not over.
func (s *Server) lapseInventory(ctx context.Context, acct *Account) (*lapseInventory, error) {
	if s.cfg.Releases == nil {
		return nil, errors.New("no bucket")
	}
	apps, err := s.store.LiveAppsCreated(acct.ID)
	if err != nil {
		return nil, err
	}
	items, err := s.store.LapseItems(acct.ID)
	if err != nil {
		return nil, err
	}
	kept := map[string]int64{}
	for _, it := range items {
		if it.Keep {
			kept[it.Kind+"\x00"+it.Ref] = unixOrZero(it.ThingCreated)
		}
	}
	names := make([]string, 0, len(apps))
	for app := range apps {
		names = append(names, app)
	}
	slices.Sort(names)
	inv := &lapseInventory{}
	for _, app := range names {
		inv.Things = append(inv.Things, lapseThing{Kind: lapseApp, App: app, Ref: app, CreatedAt: apps[app]})
		recs, unreadable, err := s.listRecordsStrict(ctx, acct.Sqid, app, lapseRecordsMax)
		if err != nil {
			return nil, err
		}
		if len(unreadable) > 0 {
			return nil, fmt.Errorf("%d unreadable instance records in %s", len(unreadable), app)
		}
		for _, r := range recs {
			inv.Things = append(inv.Things, lapseThing{Kind: lapseInstance, App: app, Ref: strings.ToLower(r.Host), CreatedAt: r.CreatedAt})
		}
		scs, err := provision.ListSidecarRecordsStrict(ctx, s.cfg.Releases, acct.Sqid, app)
		if err != nil {
			return nil, err
		}
		for _, r := range scs {
			inv.Sidecars = append(inv.Sidecars, lapseThing{Kind: lapseSidecar, App: app, Ref: strings.ToLower(r.Host), CreatedAt: r.CreatedAt})
		}
	}
	claims, unread, err := s.claims.ListWithUnread(ctx, s.cfg.Releases)
	if err != nil {
		return nil, err
	}
	if err := s.lapseUnreadClaims(acct, items, unread); err != nil {
		return nil, err
	}
	for _, c := range claims {
		host := strings.ToLower(c.Host)
		if c.Account != acct.Sqid {
			continue
		}
		if _, live := apps[c.App]; !live || !s.customDomain(strings.TrimPrefix(host, "*."), acct.Sqid) {
			continue
		}
		created, _ := time.Parse(time.RFC3339, c.CreatedAt)
		inv.Domains = append(inv.Domains, lapseThing{Kind: lapseDomain, App: c.App, Ref: host, CreatedAt: created, Catchall: c.Catchall})
	}
	for _, list := range [][]lapseThing{inv.Things, inv.Sidecars, inv.Domains} {
		for i := range list {
			if at, ok := kept[list[i].Kind+"\x00"+list[i].Ref]; ok && at == unixOrZero(list[i].CreatedAt) {
				list[i].Keep = true
			}
		}
	}
	return inv, nil
}

// lapseUnreadClaims fails the inventory when a claim that could matter to
// the account could not be read (Astra finding 2): one already turned off,
// one an earlier read knew was the account's, or any unread claim of
// unknown account while the account's custom domains are over. Unknown is
// not gone.
func (s *Server) lapseUnreadClaims(acct *Account, items []lapseItem, unread []domains.UnreadClaim) error {
	if len(unread) == 0 {
		return nil
	}
	known := map[string]bool{}
	for _, it := range items {
		if it.Kind == lapseDomain {
			known[it.Ref] = true
		}
	}
	states, err := s.store.CapStates(acct.ID)
	if err != nil {
		return err
	}
	domainsOver := false
	for _, st := range states {
		domainsOver = domainsOver || (st.Cap == capCustomDomains && st.Level.over())
	}
	for _, u := range unread {
		host := strings.ToLower(u.Host)
		if known[host] || u.Account == acct.Sqid || (u.Account == "" && domainsOver) {
			return fmt.Errorf("claim %s could not be read", host)
		}
	}
	return nil
}

// measureLeftovers measures the two lapse-only caps from an inventory: the
// workers beyond the per-app cap, summed over apps, and the custom domains
// on a plan without them. A cap the plan does not limit is absent.
func measureLeftovers(inv *lapseInventory, l *plans.Limits) map[capID]capMeasure {
	out := map[capID]capMeasure{}
	if l.SidecarsPerApp > 0 {
		per := map[string]int{}
		for _, sc := range inv.Sidecars {
			per[sc.App]++
		}
		var used int64
		for _, n := range per {
			used += int64(max(0, n-l.SidecarsPerApp))
		}
		out[capSidecars] = capMeasure{Used: used, Limit: int64(l.SidecarsPerApp)}
	}
	if !l.CustomDomains {
		out[capCustomDomains] = capMeasure{Used: int64(len(inv.Domains)), Limit: 0}
	}
	return out
}

// lapseOrder is the order things are offered a place: kept things oldest
// first, then the rest oldest first; ties by kind (apps first), then ref.
func lapseOrder(things []lapseThing) []lapseThing {
	out := slices.Clone(things)
	kindRank := func(k string) int {
		if k == lapseApp {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(out, func(a, b lapseThing) int {
		if a.Keep != b.Keep {
			if a.Keep {
				return -1
			}
			return 1
		}
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(kindRank(a.Kind), kindRank(b.Kind)), cmp.Compare(a.Ref, b.Ref))
	})
	return out
}

// lapseApps is things as placesUsed counts them. An instance stands for its
// app too.
func lapseApps(things []lapseThing) appHosts {
	apps := appHosts{}
	for _, x := range things {
		apps.add(x.App)
		if x.Kind == lapseInstance {
			apps.add(x.App, x.Ref)
		}
	}
	return apps
}

// chooseOff is the running things beyond limit: walking lapseOrder, a thing
// stays while what stays, counted as the cap counts (placesUsed), still
// fits. Keeping an instance keeps its app, and an app's first instance
// comes with it. The rest are off, newest first in effect; an off app takes
// its instances with it. At or under the limit, or with no limit, nothing
// is off.
//
// The first walk is the one from before #1936, an app and its instance
// taking a place each; the others fill what is left as the cap counts, the
// owner's choice first. So whatever the old count left on stays on: a lapse
// past its grace turns things off with no further warning. One walk would
// differ only for an instance sorted ahead of its app (an adopted app, or
// an instance kept without it).
func chooseOff(things []lapseThing, limit int) []lapseThing {
	if limit <= 0 || placesUsed(lapseApps(things)) <= limit {
		return nil
	}
	ordered := lapseOrder(things)
	staying := appHosts{}
	stays := map[string]bool{}
	places, each := 0, 0 // what stays: as the cap counts, and a place each
	walk := func(keptOnly, aPlaceEach bool) {
		for _, x := range ordered {
			if stays[lapseKey(x.Kind, x.Ref)] || (keptOnly && !x.Keep) {
				continue
			}
			hosts, appStays := staying[x.App]
			cost, eachCost := 1, 1
			if appStays && (x.Kind == lapseApp || len(hosts) == 0) {
				cost = 0
			}
			if x.Kind == lapseInstance && !appStays {
				eachCost = 2
			} else if x.Kind == lapseApp && appStays {
				eachCost = 0
			}
			if places+cost > limit || (aPlaceEach && each+eachCost > limit) {
				continue
			}
			places, each = places+cost, each+eachCost
			stays[lapseKey(x.Kind, x.Ref)] = true
			staying.add(x.App)
			if x.Kind == lapseInstance {
				staying.add(x.App, x.Ref)
			}
		}
	}
	walk(false, true)
	walk(true, false)
	walk(false, false)
	var off []lapseThing
	for _, x := range ordered {
		if !stays[lapseKey(x.Kind, x.Ref)] {
			off = append(off, x)
		}
	}
	return off
}

// sidecarsOff is each app's workers beyond perApp, chosen the way
// chooseOff chooses: kept first, then oldest; the newest go.
func sidecarsOff(sidecars []lapseThing, perApp int) []lapseThing {
	if perApp <= 0 {
		return nil
	}
	seen := map[string]int{}
	var off []lapseThing
	for _, x := range lapseOrder(sidecars) {
		if seen[x.App] >= perApp {
			off = append(off, x)
			continue
		}
		seen[x.App]++
	}
	return off
}

// lapseHosts is the host list boxes get for what is off: instance and
// worker hosts, every instance and worker host of an off app, and each off
// domain with "*."+domain for a catch-all. Lower case, sorted, deduped.
func lapseHosts(off []lapseThing, inv *lapseInventory) []string {
	var out []string
	for _, x := range off {
		switch x.Kind {
		case lapseInstance, lapseSidecar:
			out = append(out, x.Ref)
		case lapseApp:
			for _, list := range [][]lapseThing{inv.Things, inv.Sidecars} {
				for _, y := range list {
					if y.App == x.App && y.Kind != lapseApp {
						out = append(out, y.Ref)
					}
				}
			}
		case lapseDomain:
			out = append(out, x.Ref)
			if x.Catchall {
				out = append(out, "*."+x.Ref)
			}
		}
	}
	for i := range out {
		out[i] = strings.ToLower(out[i])
	}
	slices.Sort(out)
	return slices.Compact(out)
}
