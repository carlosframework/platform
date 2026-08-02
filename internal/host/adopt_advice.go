// Adopt-pass advisories: warnings about registry rows whose claims
// disagree with what systemd is actually running. Advisory only — the
// pass never mutates a route to "fix" it; the operator decides (see
// platform issue #14 for the kass incident that motivated this).
package host

import (
	"log"
	"os/exec"

	"github.com/carlosframework/platform/internal/registry"
)

// warnBackingMismatch reports hosts whose route claims exec backing
// ("") while a carlos-app@<host> unit is actively running — the state
// where release adoption still works but config sync silently skips the
// route. Returns the warned hosts; the caller logs them.
func warnBackingMismatch(routes []registry.Route, unitActive func(host string) bool) []string {
	var warned []string
	for _, rt := range routes {
		if rt.Kind != "instance" || rt.Platform || rt.Backing == registry.BackingUnit {
			continue
		}
		if unitActive(rt.Host) {
			warned = append(warned, rt.Host)
		}
	}
	return warned
}

// unitIsActive: the real systemd probe for warnBackingMismatch.
func unitIsActive(host string) bool {
	return exec.Command("systemctl", "is-active", "--quiet", "carlos-app@"+host+".service").Run() == nil
}

// adviseBackingMismatches runs the advisory against live systemd and
// logs each finding — called from RunAdopt, root-side, where systemctl
// is reachable and the hourly log is read.
func adviseBackingMismatches(routes []registry.Route) {
	for _, h := range warnBackingMismatch(routes, unitIsActive) {
		log.Printf("adopt: route %s claims exec backing but carlos-app@%s is ACTIVE — stamp backing='unit' (see platform issue #14), then remove the stray /data/%s.config.env the exec loop materialized — the unit reads /etc/carlos/apps instead", h, h, h)
	}
}
