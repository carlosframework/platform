package host

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/version"
)

// The storage generations activation floor (region HA storage generations,
// branch review P1), the same guard as PROXY protocol's (proxyfeature.go)
// on its own trigger. A box whose storage-generations switch is on serves
// hosts whose locks are in generations mode; a build that does not know
// that mode reads such a lock as an ordinary HA lock, can take it once it
// expires, restores the stale root replica and replicates over it. So such
// a box activates no binary that does not report replica-generations-1 in
// `carlos version --json`, on the same activation paths and with the same
// checks as the PROXY protocol guard (featureDigest, restoreCopyAllowed,
// the recovery unit's generations-allows-prev gate and guard-exec's choice
// of carlos.prev).
//
// The guard is sticky. Once a root process on the box has seen the switch
// on, it records /etc/carlos/ha-generations-floor (beside host.env, owned
// like it: the process's user, root on a box, mode 0600), and the guard
// stays armed while that file is there, whatever host.env says later.
// Hosts that went to generations mode stay in it after the switch is
// removed, so removing the switch must not lift the floor. The file is
// recorded by the adopt pass's unit repair (ensureSystemUnits: hourly, at
// boot and on the agent's stage and config passes), and by every
// activation guard that finds the switch on. Only root can create
// or remove it; nothing in the platform removes it.

// generationsFeature is the feature the guard asks a binary for.
const generationsFeature = version.FeatureReplicaGenerations1

// generationsSwitchKey is the box's storage-generations switch, as the
// activator reads it (internal/activator, generationsSwitchEnv).
const generationsSwitchKey = "CARLOS_HA_GENERATIONS"

// generationsFloorMarker is the sticky record's name under <etc>/carlos.
const generationsFloorMarker = "ha-generations-floor"

// generationsFloorMarkerBody is the record's content. Only its presence
// is read.
const generationsFloorMarkerBody = generationsFeature + "\n"

// generationsFeatureRefusal is the guard's refusal of binary.
type generationsFeatureRefusal struct{ binary string }

func (e *generationsFeatureRefusal) Error() string {
	return "this box serves region HA storage generations (CARLOS_HA_GENERATIONS is or was on); " + e.binary +
		" does not, so it cannot run here. Roll forward, or to a build at or above the first one with replica-generations-1."
}

// generationsSwitchSet is the guard's own reading of the switch: any value
// but empty, whitespace, "0" or "off" arms it. The activator turns
// generations on only for "on" and "fast"; the guard fails closed on
// anything else that is not plainly off, so a mistyped value never lets a
// build below the floor back.
func generationsSwitchSet(getenv func(string) string) bool {
	switch strings.TrimSpace(getenv(generationsSwitchKey)) {
	case "", "0", "off":
		return false
	}
	return true
}

// generationsFloorMarkerPath is the sticky record under etcDir.
func generationsFloorMarkerPath(etcDir string) string {
	return filepath.Join(etcDir, "carlos", generationsFloorMarker)
}

// generationsFloorMarked reports whether the sticky record is there:
// anything at its path counts (it is never opened). An error other than
// "not there" is reported, and the guard arms on it.
func generationsFloorMarked(path string) (bool, error) {
	_, err := os.Lstat(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

// recordGenerationsFloor creates the sticky record under etcDir when it
// is not there: create-only (a symlink or anything else at the path is
// left alone and already counts), 0600, synced with its directory. It
// never creates <etc>/carlos: a box without it has no host.env.
func recordGenerationsFloor(etcDir string) error {
	path := generationsFloorMarkerPath(etcDir)
	if marked, err := generationsFloorMarked(path); err != nil || marked {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := f.WriteString(generationsFloorMarkerBody); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

// generationsGuardArmed is whether the guard applies: the switch set in
// the process environment, or in host.env read from disk (an error arms
// it, as for PROXY protocol), or the sticky record there (an error
// reading it arms it too). Seeing the switch on records the sticky record
// (record; best effort: the guard is armed either way, and the adopt pass
// logs a failure). A nil seam is a source this caller does not have.
func generationsGuardArmed(getenv func(string) string, readHostEnv func() (func(string) string, error), marked func() (bool, error), record func() error) bool {
	on := getenv != nil && generationsSwitchSet(getenv)
	if !on && readHostEnv != nil {
		fileEnv, err := readHostEnv()
		if err != nil {
			return true
		}
		on = generationsSwitchSet(fileEnv)
	}
	if on {
		if record != nil {
			_ = record()
		}
		return true
	}
	if marked == nil {
		return false
	}
	m, err := marked()
	return err != nil || m
}

// generationsArmedAt is generationsGuardArmed for a root process over
// etcDir: its environment, <etc>/carlos/host.env through the protected
// reader (sandboxHostEnvironmentAt) and the sticky record beside it.
func generationsArmedAt(etcDir string, getenv func(string) string) bool {
	hostEnv := func() (func(string) string, error) {
		return sandboxHostEnvironmentAt(filepath.Join(etcDir, "carlos", "host.env"))
	}
	marked := func() (bool, error) { return generationsFloorMarked(generationsFloorMarkerPath(etcDir)) }
	record := func() error { return recordGenerationsFloor(etcDir) }
	return generationsGuardArmed(getenv, hostEnv, marked, record)
}

// productionGenerationsArmed is generationsArmedAt for a root process
// outside an applier: its own environment and /etc.
func productionGenerationsArmed() bool {
	return generationsArmedAt("/etc", os.Getenv)
}

// generationsArmedHere is the guard for this applier: its process
// environment seam (proxyEnv: os.Getenv in production, nil in tests), and
// host.env and the sticky record under its etcDir. With no etcDir only
// the environment counts.
func (a *systemApplier) generationsArmedHere() bool {
	if a.etcDir == "" {
		return generationsGuardArmed(a.proxyEnv, nil, nil, nil)
	}
	return generationsArmedAt(a.etcDir, a.proxyEnv)
}

// generationsPrevAllowed is the guard for a predecessor outside an applier
// (the recovery unit's gate and guard-exec's choice of carlos.prev): nil
// when the box is not armed, without running anything, or when prev
// reports the feature; otherwise the refusal.
func generationsPrevAllowed(ctx context.Context, prev string, armed func() bool, run func(ctx context.Context, binary string, args ...string) ([]byte, error)) error {
	if !armed() || binaryHasFeature(ctx, run, prev, generationsFeature) {
		return nil
	}
	return &generationsFeatureRefusal{binary: prev}
}

// noteGenerationsSwitch records the sticky record when the switch is set
// in getenv: the adopt pass's call (ensureSystemUnits), as root. A failure is
// logged, never fatal: the pass's own work does not depend on it.
func noteGenerationsSwitch(etcDir string, getenv func(string) string, logf func(string, ...any)) {
	if !generationsSwitchSet(getenv) {
		return
	}
	if err := recordGenerationsFloor(etcDir); err != nil {
		logf("ALERT: storage generations floor: cannot record %s: %v", generationsFloorMarkerPath(etcDir), err)
	}
}

// RunSystemGenerationsAllowsPrev is `carlos system generations-allows-prev
// /opt/carlos/carlos.prev`: the recovery unit's gate on running
// carlos.prev for the storage generations floor, the same shape and exit
// contract as proxy-allows-prev. Exit 0 when the box is not armed, without
// running anything, or when carlos.prev passes the exec-sandbox rule and
// reports replica-generations-1; 1 when it is armed and carlos.prev does
// not, or the exec-sandbox rule refuses it (then it is never run); 2 for
// any other arguments. Any non-zero exit makes the unit run the current
// binary's recovery, which refuses the same carlos.prev itself.
func RunSystemGenerationsAllowsPrev(args []string) {
	run := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		out, err := productionSysOps().run(ctx, systemVersionWait, name, args...)
		return []byte(out), err
	}
	os.Exit(generationsAllowsPrevAt(context.Background(), args, "/opt/carlos/carlos.prev", "/etc", os.Getenv, run, log.Printf))
}

// generationsAllowsPrevAt is the verb as production wires it, over the
// predecessor and etc paths: arming from the process environment, host.env
// and the sticky record, and the exec-sandbox rule (sandboxAllowsPrev),
// through the protected host.env reader.
func generationsAllowsPrevAt(ctx context.Context, args []string, prev, etcDir string, getenv func(string) string, run func(ctx context.Context, binary string, args ...string) ([]byte, error), logf func(string, ...any)) int {
	hostEnv := func() (func(string) string, error) {
		return sandboxHostEnvironmentAt(filepath.Join(etcDir, "carlos", "host.env"))
	}
	armed := func() bool { return generationsArmedAt(etcDir, getenv) }
	sandbox := func(path string) error { return sandboxAllowsPrev(hostEnv, path) }
	return generationsAllowsPrev(ctx, args, prev, armed, sandbox, run, logf)
}

// generationsAllowsPrev is the verb with its seams, proxyAllowsPrev's
// shape: the one path it accepts, whether the box is armed, the
// exec-sandbox rule, how a binary is run, and where a refusal is logged.
func generationsAllowsPrev(ctx context.Context, args []string, prev string, armed func() bool, sandbox func(string) error, run func(ctx context.Context, binary string, args ...string) ([]byte, error), logf func(string, ...any)) int {
	if len(args) != 1 || args[0] != prev {
		logf("usage: carlos system generations-allows-prev %s", prev)
		return 2
	}
	if !armed() {
		return 0
	}
	if err := sandbox(prev); err != nil {
		logf("%s: %v; not running it", prev, err)
		return 1
	}
	if err := generationsPrevAllowed(ctx, prev, func() bool { return true }, run); err != nil {
		logf("%v", err)
		return 1
	}
	return 0
}
