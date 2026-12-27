package host

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/activator"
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
//
// A fixed box on CARLOS_HA_GENERATIONS=single (single-box generations,
// #2161) has a second floor beside it, the same in every way, with its own
// feature (replica-generations-single-1) and record
// (/etc/carlos/ha-generations-single-floor). A build with only the first
// feature reads single as off: it would refuse every generations lock, and
// no other box serves those instances. single arms both floors; on and
// fast arm the first alone.

// generationsFeature is the feature the guard asks a binary for.
const generationsFeature = version.FeatureReplicaGenerations1

// generationsSwitchKey is the box's storage-generations switch, as the
// activator reads it (internal/activator, generationsSwitchEnv).
const generationsSwitchKey = "CARLOS_HA_GENERATIONS"

// generationsFloorMarker is the sticky record's name under <etc>/carlos.
const generationsFloorMarker = "ha-generations-floor"

// generationsSingleFeature is the feature a single box's floor asks for,
// and generationsSingleFloorMarker its record's name.
const (
	generationsSingleFeature     = version.FeatureReplicaGenerationsSingle1
	generationsSingleFloorMarker = "ha-generations-single-floor"
)

// generationsFloor is one of the two floors: the feature it asks of a
// binary, its sticky record's name under <etc>/carlos (its content is the
// feature and a newline; only its presence is read), and which switch
// settings arm it.
type generationsFloor struct {
	feature, marker string
	set             func(getenv func(string) string) bool
}

var (
	generationsAnyFloor    = generationsFloor{generationsFeature, generationsFloorMarker, generationsSwitchSet}
	generationsSingleFloor = generationsFloor{generationsSingleFeature, generationsSingleFloorMarker, generationsSwitchSingle}
	// generationsFloors is both, in the order their features are asked for.
	generationsFloors = []generationsFloor{generationsAnyFloor, generationsSingleFloor}
)

// generationsFeatureRefusal is the guard's refusal of binary; single is
// the single box's floor.
type generationsFeatureRefusal struct {
	binary string
	single bool
}

func (e *generationsFeatureRefusal) Error() string {
	was, feature := "on", generationsFeature
	if e.single {
		was, feature = "single", generationsSingleFeature
	}
	return "this box serves region HA storage generations (CARLOS_HA_GENERATIONS is or was " + was + "); " + e.binary +
		" does not, so it cannot run here. Roll forward, or to a build at or above the first one with " + feature + "."
}

// generationsSwitchSet is the guard's own reading of the switch: any value
// but empty, whitespace, "0" or "off" arms it. The activator turns
// generations on only for "on", "fast" and "single"; the guard fails closed on
// anything else that is not plainly off, so a mistyped value never lets a
// build below the floor back.
func generationsSwitchSet(getenv func(string) string) bool {
	switch strings.TrimSpace(getenv(generationsSwitchKey)) {
	case "", "0", "off":
		return false
	}
	return true
}

// generationsSwitchSingle is whether the switch is single, spaces around
// it aside.
func generationsSwitchSingle(getenv func(string) string) bool {
	return strings.TrimSpace(getenv(generationsSwitchKey)) == "single"
}

// path is the floor's sticky record under etcDir.
func (f generationsFloor) path(etcDir string) string {
	return filepath.Join(etcDir, "carlos", f.marker)
}

// generationsFloorMarkerPath is the first floor's sticky record.
func generationsFloorMarkerPath(etcDir string) string { return generationsAnyFloor.path(etcDir) }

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

// recordGenerationsFloor is record for the first floor.
func recordGenerationsFloor(etcDir string) error { return generationsAnyFloor.record(etcDir) }

// record creates the floor's sticky record under etcDir when it is not
// there: create-only (a symlink or anything else at the path is
// left alone and already counts), 0600, synced with its directory. It
// never creates <etc>/carlos: a box without it has no host.env.
func (f generationsFloor) record(etcDir string) error {
	path := f.path(etcDir)
	if marked, err := generationsFloorMarked(path); err != nil || marked {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := file.WriteString(f.feature + "\n"); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

// generationsGuardArmed is armed for the first floor.
func generationsGuardArmed(getenv func(string) string, readHostEnv func() (func(string) string, error), marked func() (bool, error), record func() error) bool {
	return generationsAnyFloor.armed(getenv, readHostEnv, marked, record)
}

// armed is whether the floor applies: the switch set for it in the process
// environment, or in host.env read from disk (an error arms the first
// floor, as for PROXY protocol, but is no sign of single: the second goes
// by its record then), or its sticky record there (an error reading it
// arms it too). Seeing the switch on records the sticky record (record; best
// effort: the guard is armed either way, and the adopt pass logs a
// failure). A nil seam is a source this caller does not have.
func (f generationsFloor) armed(getenv func(string) string, readHostEnv func() (func(string) string, error), marked func() (bool, error), record func() error) bool {
	on := getenv != nil && f.set(getenv)
	if !on && readHostEnv != nil {
		fileEnv, err := readHostEnv()
		if err != nil && f.feature != generationsSingleFeature {
			return true
		}
		on = err == nil && f.set(fileEnv)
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

// generationsRequiredAt is the features the armed floors ask for, for a
// root process over etcDir: its environment, <etc>/carlos/host.env through
// the protected reader (sandboxHostEnvironmentAt) and the sticky records
// beside it. Empty, no floor applies.
func generationsRequiredAt(etcDir string, getenv func(string) string) []string {
	hostEnv := func() (func(string) string, error) {
		return sandboxHostEnvironmentAt(filepath.Join(etcDir, "carlos", "host.env"))
	}
	var required []string
	for _, f := range generationsFloors {
		marked := func() (bool, error) { return generationsFloorMarked(f.path(etcDir)) }
		record := func() error { return f.record(etcDir) }
		if f.armed(getenv, hostEnv, marked, record) {
			required = append(required, f.feature)
		}
	}
	return required
}

// productionGenerationsRequired is generationsRequiredAt for a root process
// outside an applier: its own environment and /etc.
func productionGenerationsRequired() []string {
	return generationsRequiredAt("/etc", os.Getenv)
}

// generationsRequiredHere is generationsRequiredAt for this applier: its
// process environment seam (proxyEnv: os.Getenv in production, nil in
// tests), and host.env and the sticky records under its etcDir. With no
// etcDir only the environment counts.
func (a *systemApplier) generationsRequiredHere() []string {
	if a.etcDir != "" {
		return generationsRequiredAt(a.etcDir, a.proxyEnv)
	}
	var required []string
	for _, f := range generationsFloors {
		if f.armed(a.proxyEnv, nil, nil, nil) {
			required = append(required, f.feature)
		}
	}
	return required
}

// generationsPrevAllowed is the guard for a predecessor outside an applier
// (the recovery unit's gate and guard-exec's choice of carlos.prev): nil
// when no floor is armed, without running anything, or when prev reports
// every feature they ask for; otherwise the refusal for the first it
// lacks.
func generationsPrevAllowed(ctx context.Context, prev string, required func() []string, run func(ctx context.Context, binary string, args ...string) ([]byte, error)) error {
	want := required()
	if len(want) == 0 {
		return nil
	}
	features, ok := binaryFeatures(ctx, run, prev)
	for _, feature := range want {
		if !ok || !slices.Contains(features, feature) {
			return featureRefusal(feature, prev)
		}
	}
	return nil
}

// noteGenerationsSwitch records the sticky record of each floor the switch
// arms in getenv: the adopt pass's call (ensureSystemUnits), as root. A failure is
// logged, never fatal: the pass's own work does not depend on it.
func noteGenerationsSwitch(etcDir string, getenv func(string) string, logf func(string, ...any)) {
	for _, f := range generationsFloors {
		if !f.set(getenv) {
			continue
		}
		if err := f.record(etcDir); err != nil {
			logf("ALERT: storage generations floor: cannot record %s: %v", f.path(etcDir), err)
		}
	}
}

// warnSingleSwitch logs once, at the agent's start, when the box has run
// single and its switch now says anything else (an instance with a
// head.json then has no box to start on), or when it is single where the
// activator takes no generations. It reads the switch exactly as the
// activator does. It warns only on a record it can see: the guards, which
// run as root, are what hold the floor.
func warnSingleSwitch(etcDir string, getenv func(string) string, logf func(string, ...any)) {
	if getenv(generationsSwitchKey) == "single" {
		if !activator.TakesGenerationsLocks(getenv) {
			logf("ALERT: storage generations: CARLOS_HA_GENERATIONS=single is ignored here: it needs a fixed box and CARLOS_HIBERNATE_PREFIX=instances")
		}
		return
	}
	if marked, _ := generationsFloorMarked(generationsSingleFloor.path(etcDir)); marked {
		logf("ALERT: storage generations: CARLOS_HA_GENERATIONS is no longer single; instances with head.json cannot start here")
	}
}

// RunSystemGenerationsAllowsPrev is `carlos system generations-allows-prev
// /opt/carlos/carlos.prev`: the recovery unit's gate on running
// carlos.prev for the storage generations floor, the same shape and exit
// contract as proxy-allows-prev. Exit 0 when the box is not armed, without
// running anything, or when carlos.prev passes the exec-sandbox rule and
// reports what the armed floors ask for; 1 when it is armed and
// carlos.prev does not, or the exec-sandbox rule refuses it (then it is never run); 2 for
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
	required := func() []string { return generationsRequiredAt(etcDir, getenv) }
	sandbox := func(path string) error { return sandboxAllowsPrev(hostEnv, path) }
	return generationsAllowsPrev(ctx, args, prev, required, sandbox, run, logf)
}

// generationsAllowsPrev is the verb with its seams, proxyAllowsPrev's
// shape: the one path it accepts, what the box's floors ask for, the
// exec-sandbox rule, how a binary is run, and where a refusal is logged.
func generationsAllowsPrev(ctx context.Context, args []string, prev string, required func() []string, sandbox func(string) error, run func(ctx context.Context, binary string, args ...string) ([]byte, error), logf func(string, ...any)) int {
	if len(args) != 1 || args[0] != prev {
		logf("usage: carlos system generations-allows-prev %s", prev)
		return 2
	}
	want := required()
	if len(want) == 0 {
		return 0
	}
	if err := sandbox(prev); err != nil {
		logf("%s: %v; not running it", prev, err)
		return 1
	}
	if err := generationsPrevAllowed(ctx, prev, func() []string { return want }, run); err != nil {
		logf("%v", err)
		return 1
	}
	return 0
}
