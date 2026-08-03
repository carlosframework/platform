// Adopt-pass advisories: warnings about registry rows whose claims
// disagree with what systemd is actually running. Advisory only — the
// pass never mutates a route to "fix" it; the operator decides (see
// platform issue #14 for the kass incident that motivated this).
package host

import (
	"log"
	"os/exec"
	"strings"

	"github.com/carlosframework/platform/internal/registry"
)

// warnBackingMismatch reports hosts whose route claims exec backing
// ("") while a carlos-app@<host> unit is actively running — the state
// where release adoption still works but config sync silently skips the
// route. unitsActive answers for ALL candidates in one probe (one
// systemctl invocation, not one per route). Returns the warned hosts;
// the caller logs them.
func warnBackingMismatch(routes []registry.Route, unitsActive func(hosts []string) map[string]bool) []string {
	var candidates []string
	for _, rt := range routes {
		if rt.Kind != "instance" || rt.Platform || rt.Backing == registry.BackingUnit {
			continue
		}
		candidates = append(candidates, rt.Host)
	}
	if len(candidates) == 0 {
		return nil
	}
	active := unitsActive(candidates)
	var warned []string
	for _, h := range candidates {
		if active[h] {
			warned = append(warned, h)
		}
	}
	return warned
}

// unitsAreActive: the real batched systemd probe. `systemctl is-active`
// prints one state line per named unit, positionally, and exits non-zero
// when ANY unit is not active — the exit code is meaningless for a batch,
// so only stdout is read.
func unitsAreActive(hosts []string) map[string]bool {
	args := []string{"is-active"}
	for _, h := range hosts {
		args = append(args, "carlos-app@"+h+".service")
	}
	out, _ := exec.Command("systemctl", args...).Output()
	return parseIsActiveBatch(out, hosts)
}

// parseIsActiveBatch maps `systemctl is-active` stdout onto hosts
// positionally (named distinctly from probes.go's single-unit parseIsActive,
// whose tri-state *bool shape this is not). A mismatched line count cannot
// be attributed positionally — a short batch would misattribute "active" to
// the wrong host, and the resulting warning tells an operator to delete the
// wrong host's decrypted secrets file. No warnings beats wrong warnings, so
// a length mismatch returns an empty map.
func parseIsActiveBatch(out []byte, hosts []string) map[string]bool {
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(lines) != len(hosts) {
		return map[string]bool{}
	}
	active := make(map[string]bool, len(hosts))
	for i, h := range hosts {
		switch strings.TrimSpace(lines[i]) {
		case "active", "reloading":
			active[h] = true
		}
	}
	return active
}

// adviseBackingMismatches runs the advisory against live systemd and
// logs each finding — called from RunAdopt, root-side, where systemctl
// is reachable and the hourly log is read.
func adviseBackingMismatches(routes []registry.Route) {
	for _, h := range warnBackingMismatch(routes, unitsAreActive) {
		log.Printf("adopt: route %s claims exec backing but carlos-app@%s is ACTIVE — stamp backing='unit' (see platform issue #14), then remove the stray /data/%s.config.env the exec loop materialized — the unit reads /etc/carlos/apps instead", h, h, h)
	}
}
