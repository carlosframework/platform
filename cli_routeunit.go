package main

import "github.com/carlosframework/platform/internal/registry"

// routeUnitRefusal is why a route may not be stamped with unit, or "" when
// it may: not a service unit name (hint follows that reason), or a name in
// the instance templates' namespace (registry.ReservedUnitName, #1981).
func routeUnitRefusal(unit, hint string) string {
	if !registry.ValidUnitName(unit) {
		return "want a systemd service unit name (e.g. console.service)" + hint
	}
	if registry.ReservedUnitName(unit) {
		return registry.ErrReservedUnit.Error()
	}
	return ""
}
