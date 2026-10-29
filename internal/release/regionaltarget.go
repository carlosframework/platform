package release

import "github.com/carlosframework/platform/internal/registry"

// RegionalTarget is the one eligibility predicate for a regional domain's
// target (#447, spec §7.2, D10): whether rt may serve a regional claim of
// account and app on a box in region. The alias pass's derivation
// (internal/domains) asks it when it writes a regional_domains row, and the
// edge's Reload asks it again of the routes the same Reload read, so a row
// kept from an earlier pass can never bind a target that has since stopped
// qualifying.
//
// True only for a ready, provisioned instance of exactly that account and
// app, served on a local unix socket (no TCP upstream, no tunnel), that is
// neither a sidecar, a replica nor fleet-placed, and whose own region is the
// box's. The home region is "" on both sides.
func RegionalTarget(rt registry.Route, account, app, region string) bool {
	if rt.Status != "ready" {
		return false
	}
	if RouteAccount(rt) != account || rt.App != app {
		return false
	}
	if rt.Kind != "" && rt.Kind != "instance" {
		return false
	}
	if !rt.Provisioned || rt.IsSidecar() || rt.Replica {
		return false
	}
	if _, fleet := registry.FleetPlacement(rt.Region); fleet {
		return false
	}
	if rt.Tunnel != "" || rt.Socket == "" {
		return false
	}
	return rt.Region == region
}
