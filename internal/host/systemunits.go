package host

import (
	"bytes"
	"context"
	"errors"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/systemd"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/managedboot"
)

// systemRecoverUnit is carlos-system-recover.service, spelled out once
// rather than repeated as a string literal at each call site below.
const systemRecoverUnit = "carlos-system-recover.service"

// instanceControlSocket is the root instance-control channel's socket
// (design §5.2). ensureSystemUnits arms it the same way it arms the
// self-update units: this pass is the second belt for any unit a roll
// script forgot, and a box with the socket unarmed has no isolated-exec
// control channel at all.
const instanceControlSocket = "carlos-instance-control.socket"

// ensureSystemArmed is what ensureSystemUnits arms (systemctlPlan: enable,
// and start for the path unit and the sockets); carlos-dbread.socket only
// where host.env arms db reads (dbReadsSocketWanted). The claim census reads
// the same list (claimCensusEnabledUnits), so a unit armed here always has
// its install links classified there.
var ensureSystemArmed = []string{systemUpdatePathUnit, systemRecoverUnit, instanceControlSocket, dbReadSocketUnit}

// carlos-dbread.socket and its service template are the db-read worker's
// (db region forward spec §8.3): installed and the socket armed here, the
// template never started.
// demoBuildsSlice is the demo build budget, rendered per box by claimUnitContent.
const demoBuildsSlice = "carlos-demo-builds.slice"

var systemUnitFiles = []string{"carlos-runsc.service", imageEnsureUnit, imageSocketUnit, imageWorkerTemplate, instancectl.UnitPrefixGVisor + ".service", "carlos-instance-gvisor-probe.service", "carlos-demo-build-gvisor@.service", "carlos-system-update.path", "carlos-system-update.service", systemRecoverUnit, instanceControlSocket, "carlos-instance-control.service", dbReadSocketUnit, "carlos-dbread@.service", "carlos-demo-build@.service", demoBuildsSlice}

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
//
// Two systemctl seams, because the two uses want opposite things from an
// exit status: systemctl runs the arming COMMANDS, where non-zero is a
// failure to report, and probe asks the two QUESTIONS, where non-zero is
// half the answer (see the block below).
func ensureSystemUnits(etcDir, lockPath string, systemctl, probe func(args ...string) (string, error), logf func(string, ...any)) {
	// The storage generations floor is sticky (genfloor.go): an adopt pass
	// that runs with the switch on (its unit loads host.env) records it,
	// so the activation guards stay armed once the switch is removed.
	noteGenerationsSwitch(etcDir, os.Getenv, logf)
	a := &systemApplier{etcDir: etcDir, optDir: filepath.Dir(filepath.Dir(filepath.Dir(lockPath))), ops: productionSysOps()}
	ensureSystemUnitsWithGuard(etcDir, lockPath, systemctl, probe, logf, a)
}
func ensureSystemUnitsWithGuard(etcDir, lockPath string, systemctl, probe func(args ...string) (string, error), logf func(string, ...any), a *systemApplier) {
	// The live sandbox directories come first, before the apply lock and
	// every early return below. The first update from a build without them
	// (v0.34.33) leaves both absent: its updater installs and restarts the
	// units but cannot create what it does not know. Any pass of this
	// build, including one that meets that update's apply still holding the
	// lock (a stage request during its soak), creates them. They touch no
	// unit file, so the lock has nothing to protect here. A group member
	// still waits for its maintenance permit below.
	var dirsErr error
	early := !groupMarkerPresent(etcDir)
	if early {
		dirsErr = ensureSandboxDirectories(filepath.Dir(etcDir), a.optDir)
	}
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

	a.resetGroupMaintenance()
	group := groupMarkerPresent(etcDir)
	if group {
		call := systemctl
		systemctl = func(args ...string) (string, error) {
			if err := a.requireGroupMaintenance("repair"); err != nil {
				return "", err
			}
			return call(args...)
		}
		if err := a.requireGroupMaintenance("repair"); err != nil {
			logf("%v", err)
			return
		}
		if err := preserveGroupUnits(etcDir); err != nil {
			logf("%v", err)
			return
		}
	}
	if !early {
		dirsErr = ensureSandboxDirectories(filepath.Dir(etcDir), a.optDir)
	}

	// Managed fleets 2b-2 (decisions rule 12): every unit this pass can
	// publish is gated before anything below writes, reloads, enables or
	// starts a unit: the admission drop-ins of this binary's whole unit set
	// and the declared named units, the control service's ReadWritePaths
	// drop-in, then a reload. Any failure publishes nothing this pass. A
	// rewritten control drop-in takes effect at the control service's next
	// start, so it is try-restarted. BYO: no-op.
	if own, err := unitNames(); err != nil {
		logf("adopt: system units: %v", err)
		return
	} else if _, err := managedGateEtc(etcDir, own, func() error {
		_, err := systemctl("daemon-reload")
		return err
	}); err != nil {
		logf("adopt: managed admission drop-ins: %v; no unit published this pass", err)
		return
	} else if managed, _ := managedEtcRoot(etcDir); managed {
		// After a successful reload: pay a control restart a rewritten
		// control drop-in owes, this pass or an earlier one that failed.
		if err := managedSettleControlRestart(managedRootOf(etcDir), managedUnitUID, func() error {
			_, err := systemctl("try-restart", managedboot.ControlUnit)
			return err
		}); err != nil {
			logf("adopt: managed admission drop-ins: %v", err)
		}
	}

	claimSettings, settingsErr := readClaimUnitSettings(filepath.Join(etcDir, "carlos", "host.env"))
	if settingsErr != nil {
		logf("adopt: instance-control unit settings: %v", settingsErr)
		if errors.Is(settingsErr, demo.ErrConfig) {
			return
		}
	}
	unitDir := filepath.Join(etcDir, "systemd", "system")
	// systemctl answers these two in stdout and spends its EXIT STATUS on
	// the answer's polarity: is-active exits 3 for "inactive", is-enabled
	// exits 1 for "disabled" and again for a unit file that is not there
	// yet. Reading a non-zero exit as a broken systemctl is what made every
	// unarmed box — the exact box this pass exists to arm — look like a box
	// with no systemctl at all, so the printed word is the answer and the
	// exit status is ignored, exactly as probes.go has always done it.
	active, activeErr := probe("is-active", systemUpdatePathUnit)
	// The control socket's own is-active check, alongside the self-update
	// path unit's: the same silent-systemctl-vs-unarmed-unit question, one
	// more unit wide (design §5.2).
	ctlActiveOut, ctlActiveErr := probe("is-active", instanceControlSocket)
	// And the db-read worker's socket (db region forward spec §8.3), which
	// is armed only where host.env arms db reads: elsewhere it must not
	// listen at all, so its enablement is asked too.
	dbrActiveOut, dbrActiveErr := probe("is-active", dbReadSocketUnit)
	dbrEnabledOut, _ := probe("is-enabled", dbReadSocketUnit)
	dbrWant, dbrWhy := dbReadsSocketWanted(filepath.Join(etcDir, "carlos", "host.env"))
	// The is-enabled error is dropped on purpose: its cases are the words
	// parseIsEnabled reads, and "no such unit file" is a perfectly good
	// "not enabled" on the box we are here to fix.
	enabled, _ := probe("is-enabled", systemRecoverUnit)
	// is-active is the probe that tells a silent systemctl from an unarmed
	// unit: it prints a state word even for a unit systemd has never heard
	// of, so no word at all means the question could not be asked — no
	// binary, or an exec that failed outright.
	if group {
		active = "active"
		enabled = "enabled"
	}
	isActive := parseIsActive(active)
	ctlActive := parseIsActive(ctlActiveOut)
	dbrActive := parseIsActive(dbrActiveOut)
	if isActive == nil || ctlActive == nil || dbrActive == nil {
		logf("adopt: system units: systemctl said nothing; not touching the self-update units: %v / %v / %v", activeErr, ctlActiveErr, dbrActiveErr)
		return
	}
	// Units an earlier build installed and this one no longer ships
	// (retiredUnits, exact names): disabled, stopped and removed here, under
	// the apply's lock, before the already-armed early return below, which
	// is where every real box leaves this pass. A failure is logged and
	// leaves the unit for the next pass; it never stops the arming.
	retired, err := retireUnitsIn(unitDir, retiredUnits, func(args ...string) error {
		_, err := systemctl(args...)
		return err
	})
	if err != nil {
		logf("adopt: retired units: %v", err)
	} else if retired {
		logf("adopt: retired units this build no longer ships: %s", strings.Join(retiredUnits, ", "))
	}
	isEnabled := parseIsEnabled(enabled)
	if dirsErr != nil {
		logf("adopt: sandbox directories: %v", dirsErr)
		return
	}
	refreshControlSandboxRootfs(etcDir, a, systemctl, probe, logf)
	missing := false
	for _, u := range systemUnitFiles {
		if group && groupAutomaticUnit(u) {
			continue
		}
		if _, err := os.Stat(filepath.Join(unitDir, u)); err != nil {
			missing = true
		}
	}
	control, err := unitsFS.ReadFile("units/" + claimControlUnit)
	if err != nil {
		logf("adopt: system units: %v", err)
		return
	}
	installed, err := os.ReadFile(filepath.Join(unitDir, claimControlUnit))
	if err != nil && !os.IsNotExist(err) {
		logf("adopt: instance-control unit: %v", err)
		return
	}
	controlChanged := claimControlStale(installed, err, control, claimSettings, settingsErr)
	// The demo build budget slice is rendered from host.env too: the build
	// concurrency and the effective exec sandbox size it. A host.env change
	// alone (a box switched to gVisor) touches no other unit, so without this
	// comparison the pass would return as already armed and leave the slice
	// sized for the old sandbox, and every build would refuse at its budget
	// check. A missing slice is already a reinstall (missing).
	sliceChanged := false
	if settingsErr == nil {
		sliceRaw, err := unitsFS.ReadFile("units/" + demoBuildsSlice)
		if err != nil {
			logf("adopt: system units: %v", err)
			return
		}
		sliceInstalled, err := os.ReadFile(filepath.Join(unitDir, demoBuildsSlice))
		if err != nil && !os.IsNotExist(err) {
			logf("adopt: demo build slice: %v", err)
			return
		}
		want := claimUnitContent(demoBuildsSlice, sliceRaw, claimSettings)
		sliceChanged = err == nil && !bytes.Equal(sliceInstalled, want)
		// Matching bytes are not enough: a pass that wrote the slice and then
		// failed its daemon-reload (or lost its group permit before it) leaves
		// systemd on the old budget with nothing left to compare. Ask systemd
		// what it has loaded; only a definite mismatch counts.
		if err == nil && !sliceChanged {
			out, _ := probe("show", demoBuildsSlice, "-p", "MemoryMax,TasksMax")
			sliceChanged = sliceLoadedDiffers(out, want)
		}
	}
	// The image helper's socket is rendered from host.env as the slice is
	// (its MaxConnections is the box's slot count), so a changed
	// CARLOS_IMAGE_SLOTS, or a box whose vCPUs changed, is a rewrite and a
	// reload. A missing socket unit is already a reinstall (missing).
	imageChanged := false
	if raw, err := unitsFS.ReadFile("units/" + imageSocketUnit); err != nil {
		logf("adopt: system units: %v", err)
		return
	} else if installed, err := os.ReadFile(filepath.Join(unitDir, imageSocketUnit)); err == nil {
		imageChanged = !bytes.Equal(installed, claimUnitContent(imageSocketUnit, raw, claimSettings))
		// Matching bytes are not enough, as with the slice: a pass that wrote
		// the socket and then failed its daemon-reload leaves systemd on the
		// old count. systemd says when its loaded unit is older than the file.
		if !imageChanged {
			out, _ := probe("show", imageSocketUnit, "-p", "NeedDaemonReload")
			imageChanged = strings.TrimSpace(out) == "NeedDaemonReload=yes"
		}
	} else if !os.IsNotExist(err) {
		logf("adopt: image helper socket: %v", err)
		return
	}
	dbrEnabled := parseIsEnabled(dbrEnabledOut)
	// Dark: neither listening nor enabled for the next boot.
	dbrDark := !*dbrActive && (dbrEnabled == nil || !*dbrEnabled)
	dbrSettled := (dbrWant && *dbrActive) || (!dbrWant && dbrDark)
	demoChanged := false
	if settingsErr == nil {
		demoChanged, err = installDemoUnitsIn(unitDir, claimSettings.demo)
		if err != nil {
			logf("adopt: demo unit settings: %v", err)
			return
		}
	}
	if !demoChanged && !missing && !controlChanged && !sliceChanged && !imageChanged && *isActive && isEnabled != nil && *isEnabled && *ctlActive && dbrSettled {
		return
	}
	if err := os.MkdirAll(unitDir, 0o755); err != nil {
		logf("adopt: system units: %v", err)
		return
	}
	for _, u := range systemUnitFiles {
		if group && groupAutomaticUnit(u) {
			continue
		}
		// A host.env this pass cannot parse says nothing about the claim
		// (6b-N2): a control unit rendered for an enabled box stays as it is.
		if u == claimControlUnit && settingsErr != nil && claimControlRendered(installed) {
			continue
		}
		b, err := unitsFS.ReadFile("units/" + u)
		if err != nil {
			logf("adopt: system units: %v", err)
			return
		}
		if err := writeFileDurable(filepath.Join(unitDir, u), claimUnitContent(u, b, claimSettings), 0o644); err != nil {
			logf("adopt: system units: %v", err)
			return
		}
	}
	arm := ensureSystemArmed
	if group {
		arm = groupManualUnits(arm)
	}
	if !dbrWant {
		arm = slices.DeleteFunc(slices.Clone(arm), func(u string) bool { return u == dbReadSocketUnit })
		if !dbrDark {
			logf("adopt: system units: db reads are not armed here (%s); stopping %s", dbrWhy, dbReadSocketUnit)
			if _, err := systemctl("disable", "--now", dbReadSocketUnit); err != nil {
				logf("adopt: system units: systemctl disable --now %s: %v", dbReadSocketUnit, err)
				return
			}
		}
	}
	for _, args := range systemctlPlan(arm) {
		if _, err := systemctl(args...); err != nil {
			logf("adopt: system units: systemctl %s: %v", strings.Join(args, " "), err)
			return
		}
	}
	if settingsErr == nil {
		if err := restartClaimControl(filepath.Join(unitDir, claimControlUnit), installed, claimUnitContent(claimControlUnit, control, claimSettings), systemctl); err != nil {
			logf("adopt: system units: %v", err)
			return
		}
	}
	logf("adopt: self-update units installed and armed")
}

// claimControlStale reports whether the adopt pass must rewrite the
// installed control unit: it is claim- or demo-rendered (or should be) and
// differs from what this binary renders from its own template, or is
// missing. This is what heals an older updater's render of a newer
// template (#1291).
func claimControlStale(installed []byte, installedErr error, control []byte, settings claimUnitSettings, settingsErr error) bool {
	return settingsErr == nil && (settings.enabled || settings.demo.BoxMode() || claimControlRendered(installed)) && (installedErr != nil || !bytes.Equal(installed, claimUnitContent(claimControlUnit, control, settings)))
}

// parseIsEnabled maps `systemctl is-enabled`'s vocabulary onto "armed for
// the next boot, or not", as probes.go's parseIsActive maps is-active's onto
// "running now". enabled and enabled-runtime are the wants-symlink states;
// static, indirect, alias and generated are units that cannot be enabled at
// all, so an enable would be a no-op and there is nothing there to fix.
// Everything else — disabled, masked, linked, the empty answer a unit file
// that is not installed gets, a word a future systemd invents — is nil, and
// the caller arms a nil, because the answer this must never invent is the
// reassuring one.
func parseIsEnabled(out string) *bool {
	yes, no := true, false
	switch strings.TrimSpace(out) {
	case "enabled", "enabled-runtime", "static", "indirect", "alias", "generated":
		return &yes
	case "disabled", "masked", "masked-runtime", "linked", "linked-runtime", "transient", "bad":
		return &no
	}
	return nil
}

// systemctlProbe is `systemctl <args>` asked as a QUESTION: stdout is the
// answer and the exit status is the caller's to ignore, so it uses Output()
// rather than productionSysOps().systemctl's fail-on-non-zero. The error
// comes back only so a caller left with no word to read can say why.
func systemctlProbe(args ...string) (string, error) {
	// Background: systemctlProbe takes no context; QueryTimeout is this query's deadline.
	out, err := systemd.Command(systemd.Systemctl, args...).Output(context.Background())
	return string(out), err
}

// sliceLoadedDiffers reports a definite difference between the budget
// systemd has loaded for the demo build slice (`systemctl show -p
// MemoryMax,TasksMax`) and the rendered unit. Output missing either
// property says nothing and is not a difference.
func sliceLoadedDiffers(show string, rendered []byte) bool {
	values := func(text string) map[string]string {
		m := map[string]string{}
		for _, line := range strings.Split(text, "\n") {
			k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
			if ok && (k == "MemoryMax" || k == "TasksMax") {
				m[k] = v
			}
		}
		return m
	}
	loaded, want := values(show), values(string(rendered))
	for _, k := range []string{"MemoryMax", "TasksMax"} {
		if loaded[k] == "" || want[k] == "" {
			return false
		}
	}
	return loaded["MemoryMax"] != want["MemoryMax"] || loaded["TasksMax"] != want["TasksMax"]
}
