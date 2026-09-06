package host

import (
	"os"
	"path/filepath"
	"strings"
)

var systemUnitFiles = []string{"carlos-system-update.path", "carlos-system-update.service", "carlos-system-recover.service"}

// ensureSystemUnits is the second belt of spec §7: a box the roll script
// forgot to arm is armed within the hour by the root adopt pass. It
// installs the embedded units when missing and arms them through
// systemctlPlan (never starting a service). Non-fatal: it runs before
// RunAdopt's registry and pubkey gates, and logs instead of exiting.
func ensureSystemUnits(etcDir string, systemctl func(args ...string) (string, error), logf func(string, ...any)) {
	unitDir := filepath.Join(etcDir, "systemd", "system")
	missing := false
	for _, u := range systemUnitFiles {
		if _, err := os.Stat(filepath.Join(unitDir, u)); err != nil {
			missing = true
		}
	}
	active, _ := systemctl("is-active", systemUpdatePathUnit)
	enabled, _ := systemctl("is-enabled", "carlos-system-recover.service")
	if !missing && strings.TrimSpace(active) == "active" && strings.TrimSpace(enabled) == "enabled" {
		return
	}
	for _, u := range systemUnitFiles {
		b, err := unitsFS.ReadFile("units/" + u)
		if err != nil {
			logf("adopt: system units: %v", err)
			return
		}
		if err := writeFileDurable(filepath.Join(unitDir, u), b, 0o644); err != nil {
			logf("adopt: system units: %v", err)
			return
		}
	}
	for _, args := range systemctlPlan([]string{systemUpdatePathUnit, "carlos-system-recover.service"}) {
		if _, err := systemctl(args...); err != nil {
			logf("adopt: system units: systemctl %s: %v", strings.Join(args, " "), err)
			return
		}
	}
	logf("adopt: self-update units installed and armed")
}
