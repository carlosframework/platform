// The stamped shape: a route that names the systemd unit owning its
// process (registry.Route.Unit, issue #110). Config delivery for it is the
// ROOT pass's (spec 2026-09-07-named-unit-config-delivery-design.md §3.1):
// the agent's exec sweep never touches it. The predicates and rails here
// are shared by Sync (the pass), AwaitingRestart (the notice) and the CLI
// doors (`carlos add`, `carlos route --unit/--hibernate`), so that the
// three cannot disagree on which routes are stamped, or on why one is
// refused.
package appconfig

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/carlosframework/platform/internal/registry"
)

// Stamped reports whether rt names its own unit and is a route the root
// pass may deliver config to. NOT Adoptable narrowed: `carlos route --unit`
// admits service and platform rows (cli.go unitRail), so delivery admits
// them too, or a supported stamp would belong to neither delivery half.
// A row that is not ready is left alone as everywhere else.
func Stamped(rt registry.Route) bool {
	return rt.Unit != "" && rt.App != "" &&
		(rt.Kind == "instance" || rt.Kind == "service") &&
		(rt.Status == "" || rt.Status == "ready")
}

// unitDelivered is Sync's eligibility: the carlos-app@ shape (unit backing
// on an adoptable row) or a stamped route. UnitConfigApps and the unit
// fingerprint use the same test, for the reason each says beside itself.
func unitDelivered(rt registry.Route) bool {
	return (syncable(rt) && rt.Backing == registry.BackingUnit) || Stamped(rt)
}

// stampedForDelivery is the stamped half's own share of unitDelivered: a
// stamped route whose process is NOT the derived carlos-app@<host> unit.
// The doors refuse a stamp on a unit-backed row and unit backing on a
// stamped row (cli.go unitRail, backingRail), but registry.Upsert validates
// nothing, so a row can carry both. Such a row stays on the carlos-app@
// path, exactly as it is delivered on main today: rendered to
// /etc/carlos/apps/<host>.env and restarted through the host-keyed
// callback, whose named-unit arm already reaches rt.Unit with the release
// pass's guards (internal/host/rootrestart.go). The drop-in, the probe and
// the by-unit restart are for the shape the stamp was made for.
func stampedForDelivery(rt registry.Route) bool {
	return Stamped(rt) && rt.Backing != registry.BackingUnit
}

// StampShape is the supported shape of a stamped route (spec §3.1): an
// addr upstream, no socket, no hibernation. A socket route is the
// activator's to spawn, so no unit can own it; a hibernating route is woken
// by the activator, and a config restart would start it behind the
// activator's back. The error's text is stampShapeReason's.
func StampShape(rt registry.Route) error {
	if r := stampShapeReason(rt); r != "" {
		return errors.New(r)
	}
	return nil
}

// stampShapeReason is StampShape's refusal as the fixed string per rail
// that the pass logs and the notice carries as BlockedHost.Reason (spec
// §3.4), "" for a supported shape. A string rather than an error's text on
// purpose: the Reason field reaches a person through the CLI's sentence,
// and the copy gate (approved_moves_copy_test.go) refuses an error's text
// there.
func stampShapeReason(rt registry.Route) string {
	switch {
	case rt.Socket != "":
		return fmt.Sprintf("names unit %s but has a socket upstream: a socket route is the activator's to spawn, so no unit can own it", rt.Unit)
	case rt.Addr == "" && rt.Addrs == "":
		return fmt.Sprintf("names unit %s but has no addr upstream", rt.Unit)
	case rt.Hibernate:
		return fmt.Sprintf("names unit %s and hibernates: a config restart would start it behind the activator's back", rt.Unit)
	}
	return ""
}

// DeliverableUnitName is the rail at the root write (spec §3.2): a concrete
// service name whose drop-in directory applies to that unit alone. A
// template name (carlos-app@.service) has a directory systemd applies to
// every instance; a prefix name (carlos-.service) has one systemd applies
// to every unit sharing the prefix; an instance name (x@y.service) is
// refused with them for simplicity, since nothing stamps one. The error's
// text is unitNameReason's.
func DeliverableUnitName(unit string) error {
	if r := unitNameReason(unit); r != "" {
		return errors.New(r)
	}
	return nil
}

// unitNameReason is DeliverableUnitName's refusal as a fixed string, for
// the same reason stampShapeReason is one; "" for a deliverable name.
func unitNameReason(unit string) string {
	if unit == "" || !registry.ValidUnitName(unit) {
		return fmt.Sprintf("%q is not a systemd service unit name", unit)
	}
	if strings.Contains(unit, "@") {
		return fmt.Sprintf("%s is a template or instance name; its drop-in directory would apply to every instance of the template", unit)
	}
	if registry.ReservedUnitName(unit) {
		return fmt.Sprintf("%s: %v", unit, registry.ErrReservedUnit)
	}
	if strings.HasSuffix(strings.TrimSuffix(unit, ".service"), "-") {
		return fmt.Sprintf("%s is a prefix name; systemd applies its drop-in directory to every unit sharing the prefix", unit)
	}
	return ""
}

var hostLabelRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?$`)

// BareHostname: labels of [A-Za-z0-9-] joined by '.', no label empty or
// edged with '-', at most 253 bytes. syncHost's basename check stops a path
// separator; this stops a newline, which matters once a host is written
// into a file systemd parses as directives (spec §3.2).
func BareHostname(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	for _, l := range strings.Split(host, ".") {
		if !hostLabelRe.MatchString(l) {
			return false
		}
	}
	return true
}

// HostRailReason is the refusal text for a route whose host fails
// BareHostname, shared so planStamped (the pass) and BlockedStamps (the
// notice) report the SAME reason for the same fact — the drift this whole
// file exists to end. It stays a string rather than an error: planStamped
// keys a map on it and BlockedStamps carries it as BlockedHost.Reason,
// neither of which wants an error to unwrap.
func HostRailReason(host string) string {
	return fmt.Sprintf("%q is not a bare hostname; refusing to write it into a systemd drop-in", host)
}
