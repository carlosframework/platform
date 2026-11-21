package edge

import (
	"strings"

	"github.com/carlosframework/platform/internal/edgesfile"
)

// Path routes across boxes (#186, spec §5.1): the home map's view of another
// box's exact route rows, for deciding whether a request may be sent there as
// a path front or target.

// pathRouteInfo is one exact route row another box published, as the dial
// winner for its name: the route's own account and app and its two path
// marks (edgesfile route_account, route_app, path_front, path_target), with
// where to dial it and the identity a backhaul checks before it does.
type pathRouteInfo struct {
	Account, App  string
	Front, Target bool
	Dial, Box     string
	Owner         backhaulOwner // backhaulOwnerOf(resolution.Authority)
	Stamp         int64
	Incarnation   uint64
}

// exactPathRoute answers the exact (never wildcard) dialable route row another
// box published for host, from one snapshot. false when absent, held, an alias
// or "*." row, or published without route_account, and before the map has
// completed a hosts read (AssetsFor's rule: the empty snapshot a restart
// starts from is not an answer), so no cross-box selection is made from it.
func (m *homeMap) exactPathRoute(host string) (pathRouteInfo, bool) {
	if m == nil || m.self == "" || strings.HasPrefix(host, "*.") {
		return pathRouteInfo{}, false
	}
	snap := m.snapshot()
	if !snap.read {
		return pathRouteInfo{}, false
	}
	hosts := snap.hosts
	r := resolveHomeName(host, nil, true, hosts)
	if r.State != edgesfile.NameDialable || r.Authority.Class != edgesfile.NameRoute || r.Serving.Name != host {
		return pathRouteInfo{}, false
	}
	// The fold kept the serving claim's own entry for the name; the box check
	// keeps an entry from ever lending its fields to another box's claim.
	h, ok := hosts[host]
	if !ok || !h.dial || h.box != r.Serving.Box || h.routeAccount == "" {
		return pathRouteInfo{}, false
	}
	return pathRouteInfo{
		Account: h.routeAccount, App: h.routeApp,
		Front: h.pathFront, Target: h.pathTarget,
		Dial: r.Serving.Dial, Box: r.Serving.Box,
		Owner: backhaulOwnerOf(r.Authority),
		Stamp: r.Serving.Stamp, Incarnation: r.Serving.Incarnation,
	}, true
}
