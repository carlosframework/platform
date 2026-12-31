package edge

import (
	"fmt"
	"strings"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// HubArmed reports whether this box is the hub (fleet public routes spec
// §4.4, the plan's Global Constraints): CARLOS_TUNNEL_HOST set, trimmed, and
// CARLOS_FLEET unset. The one definition of "hub": the edge's Reload, the
// agent's bindings pass (internal/host hubArmed) and the edges-file writer
// all read it here, so serving and publishing cannot disagree about which box
// holds the forward rows.
func HubArmed(getenv func(string) string) bool {
	return strings.TrimSpace(getenv("CARLOS_TUNNEL_HOST")) != "" && getenv("CARLOS_FLEET") == ""
}

// TunnelsArmed reports whether this box's edge enables its tunnel hub
// (enableTunnelsFromEnv): CARLOS_TUNNEL_HOST set, read as it stands. It is
// the edge's dispatch, not the hub test: on every box where it holds, Reload
// sends a fleet-placed row with no Tunnel through the fleet arm, and
// FleetArmVerdict judges it there. HubArmed is narrower (trimmed, and CARLOS_FLEET unset) and gates
// forward rows.
func TunnelsArmed(getenv func(string) string) bool {
	return getenv("CARLOS_TUNNEL_HOST") != ""
}

// FleetServeEligible decides whether rt may take the fleet arm: be served
// through a fleet's tunnel (spec §4.4, with the controller's ruling on
// invalid accounts), or, for a link-placed forward row, through its link's
// channel (linked deployments spec §6.2). It is the one place the rule is
// written; it is asked only through FleetArmVerdict, which applies it in
// Reload's order for Reload, the edges-file writer and the alias pass alike.
// owners.Fleets maps a fleet's name to its owning account, from this box's
// own fleets table, and owners.Links a link's ID to its owning account, from
// its link_channels table (active links only); hub is HubArmed on a box whose
// tunnels are enabled. why is a log fragment: the reason for a refusal, or
// the note that an accountless row was served.
//
//   - A forward row placed on a link (registry.LinkPlacement) is eligible
//     only on the hub, only inert, with no fleet box, label or replica
//     columns, and only when its raw Account is non-empty and equals the
//     link's owner in owners.Links. owners.Fleets never admits it, and
//     owners.Links never admits a fleet-placed row.
//   - A forward row is eligible only on the hub, only inert (every
//     ForwardForbidden field zero), only fleet-placed on a fleet in owners,
//     and only when its raw Account is non-empty and equals the owner.
//   - Any other row that is fleet-placed and has no Tunnel (a Tunnel binding
//     takes its own arm first and is not this rule's business): an empty raw
//     Account is the approved pre-account compatibility case, served and
//     logged; a non-empty raw Account that fails release.ValidAccount is
//     refused, never mapped to OpsAccount by release.RouteAccount and passed
//     on the ops account's own fleet; otherwise RouteAccount must equal the
//     fleet's owner, and a fleet missing from owners is refused. hub does not
//     enter: whether such a row reaches the fleet arm is the caller's
//     dispatch (Reload: tunnels enabled), and wherever it does, the account
//     rule holds.
//   - Any other row is not this rule's business: eligible, nothing to log.
//
// The raw Account is read before RouteAccount, which turns an empty or
// invalid account into OpsAccount.
func FleetServeEligible(rt registry.Route, hub bool, owners ForwardOwners) (ok bool, why string) {
	if link, linked := registry.LinkPlacement(rt.Region); linked && rt.IsForward() {
		return linkServeEligible(rt, link, hub, owners.Links)
	}
	fleet, placed := registry.FleetPlacement(rt.Region)
	if rt.FleetBoxes != "" {
		switch {
		case !hub:
			return false, "replica set row on a box that is not the hub"
		case !rt.ValidReplicaProjection():
			return false, "replica set row has an invalid projection"
		case rt.Account == "" || rt.App == "":
			return false, "replica set row has no account or app"
		case rt.Platform:
			return false, "replica set row is platform-owned"
		case rt.HA || rt.Hibernate:
			return false, "replica set row carries HA or hibernation"
		case rt.Tunnel != "":
			return false, "replica set row carries an explicit tunnel"
		case rt.Kind != "instance" && !rt.IsForward():
			return false, "replica set row has an unsupported kind"
		}
	}
	if rt.IsForward() {
		if !hub {
			return false, "forward row on a box that is not the hub"
		}
		if !rt.InertForward() {
			return false, "forward row carries a forbidden column"
		}
		if !placed {
			return false, fmt.Sprintf("forward row is not fleet-placed (region %q)", rt.Region)
		}
		owner, known := owners.Fleets[fleet]
		switch {
		case !known:
			return false, fmt.Sprintf("fleet %q is not in this hub's fleets table", fleet)
		case rt.Account == "":
			return false, "forward row has no account"
		case rt.Account != owner:
			return false, fmt.Sprintf("account %q does not own fleet %q", rt.Account, fleet)
		}
		return true, ""
	}
	if !placed || rt.Tunnel != "" {
		return true, ""
	}
	if rt.Account == "" {
		return true, fmt.Sprintf("fleet-placed row has no account; served on fleet %q as before accounts", fleet)
	}
	if !release.ValidAccount(rt.Account) {
		return false, fmt.Sprintf("fleet-placed row's account %q is not a valid account", rt.Account)
	}
	owner, known := owners.Fleets[fleet]
	switch {
	case !known:
		return false, fmt.Sprintf("fleet %q is not in this box's fleets table", fleet)
	case release.RouteAccount(rt) != owner:
		return false, fmt.Sprintf("account %q does not own fleet %q", rt.Account, fleet)
	}
	return true, ""
}

// linkServeEligible is FleetServeEligible's rule for a forward row placed on
// link: links maps an active link's ID to its owning account.
func linkServeEligible(rt registry.Route, link string, hub bool, links map[string]string) (bool, string) {
	switch {
	case !hub:
		return false, "forward row on a box that is not the hub"
	case !rt.InertForward():
		return false, "forward row carries a forbidden column"
	case rt.FleetBox != "" || rt.FleetLabel != "" || rt.FleetBoxes != "":
		return false, "link-placed forward row carries a fleet box, label or replica set"
	}
	owner, known := links[link]
	switch {
	case !known:
		return false, fmt.Sprintf("link %s is not an active link on this hub", link)
	case rt.Account == "":
		return false, "forward row has no account"
	case rt.Account != owner:
		return false, fmt.Sprintf("account %q does not own link %s", rt.Account, link)
	}
	return true, ""
}

// FleetVerdict is the fleet arm's judgment of one registry listing.
type FleetVerdict struct {
	// Refused maps every host the fleet arm refuses to the reason, a log
	// fragment. A refused host is in no routing map and is held out
	// through every fold: no alias of it is folded, no attached hostname
	// or regional row serves its name, and no "*.<parent>" catch-all
	// answers it.
	Refused map[string]string
	// Noted maps a served fleet-placed host to a log fragment: the
	// accountless compatibility case.
	Noted map[string]string
	// Arm maps every row the fleet arm takes, by its host, to that row's
	// own fleet or link (FleetServed): which dispatch arm, before any fold.
	// Reload's fleet cases (ArmForward, ArmFleet and ArmReplica) take
	// the fleet from it and nothing else reaches a fleet's tunnel; its
	// link case (ArmLink) takes the link from it and nothing else reaches
	// a link's channel.
	Arm map[string]FleetServed
	// Served maps every host Reload's map sends through a fleet's tunnel
	// or a link's channel to where it goes: Arm after the platform-alias fold
	// (foldPlatformAliases, the same fold Reload applies to its map), so a
	// platform alias goes where its source goes, whatever its own row
	// says. The console's held-host reason (FPR-C08) reads it.
	Served map[string]FleetServed
}

// Arm is the dispatch arm Reload's switch sends a row down (DispatchArm).
type Arm int

// The dispatch arms, in Reload's order.
const (
	ArmNone    Arm = iota // no backend: not served
	ArmForward            // an admitted forward row, through its fleet
	ArmTunnel             // the row's own Tunnel binding
	ArmFleet              // a fleet-placed row with no Tunnel, through its fleet
	ArmSocket             // a unix socket
	ArmAddrs              // TCP upstreams (AddrList)
	ArmStatic             // the edge's static handler
	ArmStatus             // the edge's status handler
	ArmReplica            // a validated set, through healthy assigned copies
	ArmLink               // an admitted link-placed forward row, through its link's channel
)

// FleetServedArm reports whether arm serves its row through a fleet's or a
// link's channel: the tenant code runs on the box at the far end, never on
// this one. It is the set FleetArmVerdict records as Served, the set a hub
// exempts from its own tenant admission (Edge.fleetArmAdmitted, hub HA spec
// §3.3) and the set the edges file publishes as fleet-eligible, so the
// three cannot disagree.
func FleetServedArm(arm Arm) bool {
	switch arm {
	case ArmForward, ArmFleet, ArmReplica, ArmLink:
		return true
	}
	return false
}

// ForwardOwners is what FleetServeEligible judges ownership by, both read
// from the box's own registry: Fleets maps a fleet's name to its owning
// account (registry FleetOwners), Links an active link's ID to its owning
// account (registry LinkOwners). A fleet row is judged by Fleets only and a
// link row by Links only.
type ForwardOwners struct{ Fleets, Links map[string]string }

// DispatchArm is the one statement of Reload's dispatch order for a row it
// serves at all (not a sidecar, ready, not refused): a link-placed forward
// row through ArmLink, and only when fleetArm (FleetVerdict.Arm holds it);
// a validated set through ArmReplica when tunnels are on; otherwise a
// forward row only through the fleet arm, and only when fleetArm; then the
// row's own Tunnel where tunnels are on (none at all when that name fails
// registry.ValidTunnelName); then the fleet arm; then socket,
// TCP upstreams, static and status. Reload switches on it, and
// FleetArmVerdict asks it which rows have an entry before the platform-alias
// fold.
func DispatchArm(rt registry.Route, fleetArm, tunnels bool) Arm {
	if _, linked := registry.LinkPlacement(rt.Region); linked && rt.IsForward() {
		if fleetArm {
			return ArmLink
		}
		return ArmNone
	}
	switch {
	case rt.FleetBoxes != "" && tunnels:
		if fleetArm && rt.ValidReplicaProjection() {
			return ArmReplica
		}
		return ArmNone
	case rt.IsForward():
		if fleetArm {
			return ArmForward
		}
		return ArmNone
	case rt.Tunnel != "" && tunnels:
		// Only a name a fleet box can register under: never a link's
		// channel ("link:<id>/home", outside ValidTunnelName's alphabet),
		// which only ArmLink may reach, and never a malformed one.
		if !registry.ValidTunnelName(rt.Tunnel) {
			return ArmNone
		}
		return ArmTunnel
	case fleetArm:
		return ArmFleet
	case rt.Socket != "":
		return ArmSocket
	case len(rt.AddrList()) > 0:
		return ArmAddrs
	case rt.Kind == "static":
		return ArmStatic
	case rt.Kind == "status":
		return ArmStatus
	}
	return ArmNone
}

// foldPlatformAliases is the platform-alias fold (#338 follow-up,
// PlatformAliasFold) over a map of entries by host, written once for
// Reload's routing map and FleetArmVerdict's destinations: every alias
// PlatformAliasFold refuses leaves the map (returned, for the caller's
// log); every alias it resolves that has an entry takes take(own, its
// source's entry), or leaves the map when its source has none. A source is
// never itself a platform alias, so the order of the folds does not
// matter.
func foldPlatformAliases[V any](m map[string]V, routes []registry.Route, take func(own, src V) V) (refused []string) {
	sources, refusedSet := PlatformAliasFold(routes)
	for host := range refusedSet {
		if _, ok := m[host]; ok {
			delete(m, host)
			refused = append(refused, host)
		}
	}
	for host, src := range sources {
		own, ok := m[host]
		if !ok {
			continue
		}
		up, srcOK := m[src]
		if !srcOK {
			delete(m, host)
			continue
		}
		m[host] = take(own, up)
	}
	return refused
}

// FleetServed is where the fleet arm sends a served row: its fleet (or, for
// a link-placed forward row, its link and no fleet), the row's app, and the
// account it is served for, the fleet's or link's owner in the owners map
// (FleetServeEligible has matched the row's own account to it, and an
// accountless row, the compatibility case, is served on the owner's fleet;
// "" when the fleet is not in the map, which only an accountless row
// reaches).
type FleetServed struct{ Fleet, Link, App, Account string }

// FleetArmVerdict decides, over one registry listing, which hosts the fleet
// arm refuses (fleet public routes spec §4.4). It is the one place the
// decision is made: Reload serves by it, the edges-file writer publishes by
// it, and the alias pass derives wildcard parents by it, each from the
// listing it read. owners is the box's fleets table (fleet name to owning
// account) and its active links (link ID to owning account); hub is
// HubArmed on a box whose tunnels are on; tunnels is
// whether the edge enables its tunnel hub (TunnelsArmed), which is what
// sends a fleet-placed row through the fleet arm at all.
//
// In Reload's order, row by row:
//   - a sidecar serves nothing and is not judged;
//   - a row that is not ready is not served and not judged, except a
//     forward row, which is refused (a forward row is only ever served
//     through the fleet arm);
//   - a forward row is judged by FleetServeEligible always; any other row
//     only where tunnels are on (FleetServeEligible passes a row that is
//     not fleet-placed or carries its own Tunnel);
//
// then over the listing: a platform alias PlatformAliasFold refuses
// and holds out is refused (#1760, aliasHeldOut), and a platform alias whose source is refused is
// refused with it (it is served with its source's own entry,
// PlatformAliasFold), so whatever is attached to or claimed on it goes too.
//
// A row judged and not refused is in Arm when Reload's switch sends it
// through the fleet arm: a forward row (its case comes first; a link-placed
// one with its link, for ArmLink), or a fleet-placed row with no Tunnel (a
// Tunnel takes the tunnel arm ahead of the fleet arm). A host the alias step
// refuses is not in Arm. Served is then every row Reload gives an entry
// (DispatchArm, over the rows it does not skip), with its fleet or link when
// its arm is a fleet's or a link's, after foldPlatformAliases, keeping the
// hosts whose entry goes to a fleet or a link.
func FleetArmVerdict(routes []registry.Route, owners ForwardOwners, hub, tunnels bool) FleetVerdict {
	v := FleetVerdict{Refused: map[string]string{}, Noted: map[string]string{}, Arm: map[string]FleetServed{}, Served: map[string]FleetServed{}}
	for _, rt := range routes {
		if rt.IsSidecar() {
			continue
		}
		if rt.Status != "ready" {
			if rt.IsForward() {
				v.Refused[rt.Host] = "forward row is not ready"
			}
			continue
		}
		if !rt.IsForward() && !tunnels {
			continue
		}
		ok, why := FleetServeEligible(rt, hub, owners)
		if !ok {
			v.Refused[rt.Host] = why
			continue
		}
		if why != "" {
			v.Noted[rt.Host] = why
		}
		if link, linked := registry.LinkPlacement(rt.Region); linked && rt.IsForward() {
			v.Arm[rt.Host] = FleetServed{Link: link, App: rt.App, Account: owners.Links[link]}
		} else if fleet, placed := registry.FleetPlacement(rt.Region); placed && (rt.IsForward() || rt.Tunnel == "") {
			v.Arm[rt.Host] = FleetServed{Fleet: fleet, App: rt.App, Account: owners.Fleets[fleet]}
		}
	}
	sources, aliasRefused := PlatformAliasFold(routes)
	// A platform alias the fold refuses and holds out (aliasHeldOut: one
	// without a socket, #1760 for a static one, or one no route owns) is
	// refused here too, so it is held out of every later fold as any
	// refused row is: no attached hostname, regional row or "*.<parent>"
	// catch-all answers its name, and the edges file publishes none of it.
	for _, rt := range routes {
		if !aliasRefused[rt.Host] {
			continue
		}
		why, held := aliasHeldOut(rt, routes)
		if !held {
			continue
		}
		if _, own := v.Refused[rt.Host]; !own {
			v.Refused[rt.Host] = why
		}
		delete(v.Arm, rt.Host)
	}
	for host, src := range sources {
		if _, refused := v.Refused[src]; refused {
			if _, own := v.Refused[host]; !own {
				v.Refused[host] = fmt.Sprintf("platform alias of %s, which is refused", src)
			}
			delete(v.Arm, host)
		}
	}
	// The entries Reload's loop builds, each with its fleet when it goes
	// to one, folded as Reload folds its map.
	type entry struct {
		at    FleetServed
		fleet bool
	}
	entries := map[string]entry{}
	for _, rt := range routes {
		if rt.IsSidecar() || rt.Status != "ready" {
			continue
		}
		if _, refused := v.Refused[rt.Host]; refused {
			continue
		}
		at, fleetArm := v.Arm[rt.Host]
		switch arm := DispatchArm(rt, fleetArm, tunnels); {
		case arm == ArmNone:
		case FleetServedArm(arm):
			entries[rt.Host] = entry{at: at, fleet: true}
		default:
			entries[rt.Host] = entry{}
		}
	}
	foldPlatformAliases(entries, routes, func(_, src entry) entry { return src })
	for host, e := range entries {
		if e.fleet {
			v.Served[host] = e.at
		}
	}
	return v
}
