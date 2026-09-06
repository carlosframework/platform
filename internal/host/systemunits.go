package host

import (
	"os"
	"path/filepath"
	"strings"
)

// systemRecoverUnit is carlos-system-recover.service, spelled out once
// rather than repeated as a string literal at each call site below.
const systemRecoverUnit = "carlos-system-recover.service"

var systemUnitFiles = []string{"carlos-system-update.path", "carlos-system-update.service", systemRecoverUnit}

// ensureSystemUnits is the second belt of spec §7: a box the roll script
// forgot to arm is armed within the hour by the root adopt pass. It
// installs the embedded units when missing and arms them through
// systemctlPlan (never starting a service). Non-fatal: it runs before
// RunAdopt's registry and pubkey gates, and logs instead of exiting.
//
// It writes into the same <etc>/systemd/system unit files that `carlos
// system apply`'s installUnits copies, using the same durable-write
// staging name — so it takes the apply's own lock, non-blocking, before
// touching anything. An apply in flight wins; this pass leaves it alone
// rather than risk tearing a unit file mid-copy. lockPath is the apply's
// lock file (systemRootDir(release.OptDir())/lock in production; a temp
// path in tests).
func ensureSystemUnits(etcDir, lockPath string, systemctl func(args ...string) (string, error), logf func(string, ...any)) {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		logf("adopt: system units: %v", err)
		return
	}
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		logf("adopt: system units: %v", err)
		return
	}
	defer lock.Close()
	// Any error here — real contention, or errSystemUnsupported on the
	// windows build that has no flock — means don't touch the units: an
	// apply may be mid-copy, or this platform can't tell, and either way
	// leaving it alone is the safe default. The lock's cadence takes care
	// of trying again next tick.
	if err := flockExclusiveNonblock(lock); err != nil {
		logf("adopt: system units: an apply is running; leaving the self-update units to it")
		return
	}

	unitDir := filepath.Join(etcDir, "systemd", "system")
	active, activeErr := systemctl("is-active", systemUpdatePathUnit)
	enabled, enabledErr := systemctl("is-enabled", systemRecoverUnit)
	if activeErr != nil || enabledErr != nil {
		probeErr := activeErr
		if probeErr == nil {
			probeErr = enabledErr
		}
		logf("adopt: system units: systemctl unavailable; not touching the self-update units: %v", probeErr)
		return
	}
	missing := false
	for _, u := range systemUnitFiles {
		if _, err := os.Stat(filepath.Join(unitDir, u)); err != nil {
			missing = true
		}
	}
	if !missing && strings.TrimSpace(active) == "active" && strings.TrimSpace(enabled) == "enabled" {
		return
	}
	if err := os.MkdirAll(unitDir, 0o755); err != nil {
		logf("adopt: system units: %v", err)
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
	for _, args := range systemctlPlan([]string{systemUpdatePathUnit, systemRecoverUnit}) {
		if _, err := systemctl(args...); err != nil {
			logf("adopt: system units: systemctl %s: %v", strings.Join(args, " "), err)
			return
		}
	}
	logf("adopt: self-update units installed and armed")
}
