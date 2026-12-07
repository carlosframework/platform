package host

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/managedboot"
)

// managedIdentityAt is managedboot.LoadIdentity: whether the root at root
// is a managed box. A var so an unprivileged test can own its fake root.
var managedIdentityAt = managedboot.LoadIdentity

// managedUnitUID is the owner every file and directory on the admission
// drop-in path must carry: root. A var so an unprivileged test can own its
// fake root.
var managedUnitUID = 0

// namedUnitRoot is the box root InstallNamedUnits publishes under.
var namedUnitRoot = "/"

const (
	mbUnitDir            = "/etc/systemd/system"
	mbNamedUnitsPath     = "/etc/carlos/named-units.json"
	maxNamedUnitsBytes   = 1 << 20
	managedDropInMode    = 0o644
	managedDropInDirMode = 0o755
)

// managedRootOf is the filesystem root an etc directory belongs to.
func managedRootOf(etcDir string) string { return filepath.Dir(filepath.Clean(etcDir)) }

// managedEtcRoot reports whether etcDir is a valid managed box's /etc.
func managedEtcRoot(etcDir string) (bool, error) {
	if filepath.Base(filepath.Clean(etcDir)) != "etc" {
		return false, nil
	}
	_, managed, err := managedIdentityAt(managedRootOf(etcDir))
	return managed && err == nil, err
}

// managedGateEtc is managedGateUnits for a publisher that writes under
// etcDir: the drop-ins land in <root>/etc/systemd/system, so an etcDir that
// is not <root>/etc on a managed box is refused rather than gated elsewhere.
func managedGateEtc(etcDir string, units []string, reload func() error) (control bool, err error) {
	root := managedRootOf(etcDir)
	if filepath.Base(filepath.Clean(etcDir)) != "etc" {
		if _, managed, _ := managedIdentityAt(root); managed {
			return false, fmt.Errorf("managed admission drop-ins: %s is not a box's /etc", etcDir)
		}
		return false, nil
	}
	return managedGateUnits(root, units, nil, reload)
}

// managedGateUnits is the step every unit publication on a managed box
// takes first (decisions rule 12, ruling T3-Q3 reversed): before any unit
// file of units is written, every unit of the set being published that is
// not a maintenance unit, every unit the live declaration names and every
// extraNamed unit carries the root-owned admission drop-in, the control
// service carries its ReadWritePaths drop-in, and systemd has reloaded.
// Any failure (identity, declaration, scope, write, reload) is returned
// and the caller publishes nothing. A BYO box is a no-op.
func managedGateUnits(root string, units, extraNamed []string, reload func() error) (control bool, err error) {
	_, managed, err := managedIdentityAt(root)
	if !managed {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("managed box identity is unreadable, so no unit is published: %w", err)
	}
	_, control, err = managedGateUnitsOwing(root, managedUnitUID, units, extraNamed, reload, true)
	return control, err
}

// managedGateUnitsKnown is managedGateUnits for a caller that already knows
// the box is managed (managed boot, before its identity can be re-read).
// changed says any drop-in was written; control that the control
// service's was. reload, when not nil, always runs last.
func managedGateUnitsKnown(root string, uid int, units, extraNamed []string, reload func() error) (changed, control bool, err error) {
	return managedGateUnitsOwing(root, uid, units, extraNamed, reload, false)
}

// managedControlRestartOwed records, in root's /run, that the running
// instance-control process predates a rewritten control drop-in and owes a
// restart (Astra R2 P2-1). Written before the drop-in is rewritten and
// removed only after a try-restart succeeds after a successful reload, so a
// failed reload or restart cannot lose it; a reboot starts the service
// fresh with the drop-in, which is why /run is the right place.
const managedControlRestartOwed = "/run/carlos-managed-control-restart"

// managedGateUnitsOwing is the gate; owe records an owed control restart
// before the control drop-in is rewritten (every publisher but managed
// boot, which runs before the control service can be up).
func managedGateUnitsOwing(root string, uid int, units, extraNamed []string, reload func() error, owe bool) (changed, control bool, err error) {
	named, err := managedDeclaredUnits(root, uid)
	if err != nil {
		return false, false, err
	}
	gated, err := managedboot.GatedUnits(units, append(named, extraNamed...))
	if err != nil {
		return false, false, err
	}
	for _, u := range gated {
		c, err := managedEnsureDropIn(root, uid, u, managedboot.AdmissionDropInName, managedboot.AdmissionDropIn)
		if err != nil {
			return changed, false, err
		}
		changed = changed || c
	}
	if owe && !managedDropInExact(root, uid, managedboot.ControlUnit, managedboot.ControlDropInName, managedboot.ControlDropIn) {
		if err = mbWriteRootFile(root, managedControlRestartOwed, []byte("owed\n"), 0o600, uid, -1); err != nil {
			return changed, false, fmt.Errorf("managed admission drop-ins: record the owed control restart: %w", err)
		}
	}
	if control, err = managedEnsureDropIn(root, uid, managedboot.ControlUnit, managedboot.ControlDropInName, managedboot.ControlDropIn); err != nil {
		return changed, false, err
	}
	changed = changed || control
	if reload != nil {
		if err = reload(); err != nil {
			return changed, control, fmt.Errorf("managed admission drop-ins: daemon-reload: %w", err)
		}
	}
	return changed, control, nil
}

// managedDeclaredUnits reads the live named-unit declaration through the
// trusted descriptor walk (root-owned chain, no link followed, regular,
// one link, root-owned, not group/other writable). Absent declares none;
// anything else that fails is a refusal, never an empty set.
func managedDeclaredUnits(root string, uid int) ([]string, error) {
	raw, err := mbReadRootFile(root, mbNamedUnitsPath, uid, maxNamedUnitsBytes, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("named-unit declaration: %w", err)
	}
	return appconfig.DeclaredUnits(raw)
}

// managedHoldRequired is the hold's required unit set (managed fleets
// 2c-lite, rule 21): every workload template (managedboot.WorkloadUnits,
// which TestManagedUnitClassification pins to GatedUnits' answer over the
// embedded units) and every named unit the live declaration names, read as
// managedDeclaredUnits reads it. An unreadable declaration is an error,
// never an empty set. Root commits a hold only when each of these carries
// the current admission drop-in.
func managedHoldRequired(root string) ([]string, error) {
	named, err := managedDeclaredUnits(root, managedUnitUID)
	if err != nil {
		return nil, err
	}
	out := append(slices.Clone(managedboot.WorkloadUnits), named...)
	slices.Sort(out)
	return slices.Compact(out), nil
}

// managedHoldRequiredLive is managedHoldRequired on this box: the
// ManagedRequired hook each instance-control entry point carries.
func managedHoldRequiredLive() ([]string, error) { return managedHoldRequired("/") }

// managedEnsureDropIn makes <unit>.d/<name> under the unit directory an
// exact root-owned 0644 single-link file, in a root-owned directory chain
// with no group/other write. A present exact file is left alone; anything
// else there (absent, altered, another owner, a link, wrong mode) is
// replaced by rename. An unsafe directory on the way is a refusal.
func managedEnsureDropIn(root string, uid int, unit, name, body string) (bool, error) {
	dir := filepath.Join(mbUnitDir, unit+".d")
	if err := mbEnsureDir(root, dir, managedDropInDirMode, uid); err != nil {
		return false, fmt.Errorf("managed admission drop-in %s: %w", unit, err)
	}
	path := filepath.Join(dir, name)
	if managedDropInExact(root, uid, unit, name, body) {
		return false, nil
	}
	if err := mbWriteRootFile(root, path, []byte(body), managedDropInMode, uid, -1); err != nil {
		return false, fmt.Errorf("managed admission drop-in %s: %w", unit, err)
	}
	return true, nil
}

// managedNamedUnitDropIns is installNamedUnitsLocked's step before the declaration
// file is replaced: the units raw declares, beside the live ones and this
// binary's own units, are gated and systemd reloaded.
func managedNamedUnitDropIns(raw []byte, reload func() error) error {
	units, err := appconfig.DeclaredUnits(raw)
	if err != nil {
		return err
	}
	own, err := unitNames()
	if err != nil {
		return err
	}
	_, err = managedGateUnits(namedUnitRoot, own, units, reload)
	return err
}

// managedDropInExact reports whether <unit>.d/<name> is already the exact,
// trusted (root-owned chain, single link, 0644) file.
func managedDropInExact(root string, uid int, unit, name, body string) bool {
	got, err := mbReadRootFile(root, filepath.Join(mbUnitDir, unit+".d", name), uid, 4096, managedDropInMode)
	return err == nil && bytes.Equal(got, []byte(body))
}

// managedSettleControlRestart pays an owed control restart: only after the
// gate's reload succeeded, try-restart the control service and clear the
// record once that succeeds. A failure keeps the record for the next pass.
func managedSettleControlRestart(root string, uid int, tryRestart func() error) error {
	if _, err := mbReadRootFile(root, managedControlRestartOwed, uid, 64, 0o600); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("owed control restart record: %w", err)
	}
	if err := tryRestart(); err != nil {
		return fmt.Errorf("try-restart %s (still owed): %w", managedboot.ControlUnit, err)
	}
	if err := os.Remove(filepath.Join(root, managedControlRestartOwed)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
