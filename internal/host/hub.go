package host

import (
	"fmt"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
)

// hubArmed reports whether this box is the hub: the box that holds the
// tunnel's reserved hostname (CARLOS_TUNNEL_HOST set) and is not itself a
// fleet box (CARLOS_FLEET unset). Only the hub holds the rows the edge's
// fleet arm serves, so only the hub runs the bindings pass (fleet public
// routes spec §4.5 step 4); every other platform box reading every fleet's
// bindings was work with nothing to apply.
//
// The test itself is edge.HubArmed, the one definition the edge's Reload
// and the edges-file writer read too, so the box that serves forward rows,
// the box that publishes them and the box that binds them are one box.
func hubArmed(getenv func(string) string) bool { return edge.HubArmed(getenv) }

// fleetArmInputs reads what edge.FleetArmVerdict judges a listing by,
// besides the listing: this box's fleets table (fleet name to owning
// account), read only where the edge reads it (tunnels on), and the hub and
// tunnels tests from the environment the edge reads. It decides nothing.
func fleetArmInputs(reg *registry.Registry, getenv func(string) string) (owners map[string]string, hub, tunnels bool, err error) {
	tunnels, hub = edge.TunnelsArmed(getenv), edge.HubArmed(getenv)
	if !tunnels {
		return nil, false, false, nil
	}
	owners, err = hubFleetOwners(reg)()
	if err != nil {
		return nil, false, false, err
	}
	return owners, hub, true, nil
}

// hubFleetOwners is the hub's ReconcileConfig.FleetOwners (fleet public
// routes spec §4.3): each fleet in this box's own fleets table with its
// owning account, read afresh on each call, so a loop that builds its config
// once still sees every fleet created or deleted since. It is also where
// fleetArmInputs reads the owners the edge's fleet arm, the edges file and
// the alias pass judge by, so the forward phase and the edge cannot disagree
// about who owns a fleet.
func hubFleetOwners(reg *registry.Registry) func() (map[string]string, error) {
	return func() (map[string]string, error) {
		fleets, err := reg.ListFleets()
		if err != nil {
			return nil, fmt.Errorf("list fleets: %w", err)
		}
		owners := make(map[string]string, len(fleets))
		for _, f := range fleets {
			owners[f.Name] = f.Account
		}
		return owners, nil
	}
}

// fleetRefusedFor is the alias pass's FleetRefused input: edge.FleetArmVerdict
// over the listing the pass itself reads (internal/domains cannot import the
// edge), with the inputs read here once per pass. It passes the verdict's
// refused set through and decides nothing of its own.
func fleetRefusedFor(reg *registry.Registry, getenv func(string) string) (func([]registry.Route) map[string]string, error) {
	owners, hub, tunnels, err := fleetArmInputs(reg, getenv)
	if err != nil {
		return nil, err
	}
	return func(routes []registry.Route) map[string]string {
		return edge.FleetArmVerdict(routes, owners, hub, tunnels).Refused
	}, nil
}
