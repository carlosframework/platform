// The root pass's real UnitOps (spec §3.2): systemctl for the probe, the
// reload and the restart; a flock for the pass. Kept in one file, beside
// the batched-probe shape adopt_advice.go already uses, so what the pass
// runs on a box is readable in one place.
package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/namedunits"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootstate"
	"github.com/carlosframework/platform/internal/systemd"
)

// dropInRoot is where systemd looks for a unit's drop-ins whichever tree
// the unit file itself lives in.
const dropInRoot = "/etc/systemd/system"

// productionUnitOps: the declaration file is the one the release path
// reads (rootNamedUnits); here it is the only authority for config
// delivery (invariant A, appconfig/declarations.go). No proof binding and
// no bucket read: the decider is appconfig's, over one root-read file.
func productionUnitOps(envDir string) *appconfig.UnitOps {
	return &appconfig.UnitOps{
		DropInRoot:     dropInRoot,
		BaseEnvDir:     appconfig.DefaultUnitBaseDir,
		NamedUnitsPath: appconfig.DefaultNamedUnitsPath,
		Lock:           func() (func(), error) { return lockConfigSync(envDir + "/.sync") },
		Probe:          probeUnits,
		Reload:         daemonReload,
		Restart:        systemctlRestartUnit,
	}
}

// InstallNamedUnits is the one carlos writer of the declaration file
// (Paul's ruling of 2026-10-28, serialisation). It refuses raw unless both
// readers accept it (validateForInstall); then it takes the same
// config-sync flock SyncUnits holds for a whole pass, and under it refuses
// raw on a box whose console guard names a host unless that host stays
// console's (checkInstallGuard), and replaces the file atomically
// (installNamedUnitsLocked). A pass and an install therefore never
// interleave: the pass's snapshot is the file for the whole pass. envDir
// is where the lock lives (appconfig.DefaultEnvDir in production); dst is
// the declaration path. unguarded is consoleGuardHost's: non-empty when
// the box's guard could not apply and the install went ahead, so the
// caller can say why.
func InstallNamedUnits(envDir, dst string, raw []byte) (unguarded string, err error) {
	if err := validateForInstall(raw); err != nil {
		return "", err
	}
	unlock, err := lockConfigSync(envDir + "/.sync")
	if err != nil {
		return "", fmt.Errorf("config-sync lock: %w", err)
	}
	defer unlock()
	unguarded, err = checkInstallGuard(release.OptDir(), raw)
	if err != nil {
		return "", err
	}
	return unguarded, installNamedUnitsLocked(dst, raw)
}

// validateForInstall: both readers of the declaration file must accept
// raw, config delivery's (appconfig) and the release path's strict one
// (namedunits). The operator's off-box put runs this alone; the guard
// rule needs the box.
func validateForInstall(raw []byte) error {
	if err := appconfig.ValidateDeclarations(raw); err != nil {
		return err
	}
	return namedunits.ValidateStrict(raw)
}

// ValidateNamedUnitsDeclaration is validateForInstall for callers off the
// box: carlos system named-units put runs it before it writes the
// parameter. It never applies the console guard rule, which needs the box.
func ValidateNamedUnitsDeclaration(raw []byte) error { return validateForInstall(raw) }

// checkInstallGuard is the box's console guard rule for an install of raw
// (already validated). The guarded host comes from the marker itself
// (consoleGuardHost), so it is found whether or not any file names it.
// unguarded is consoleGuardHost's reason when the box can hold no guard.
func checkInstallGuard(optDir string, raw []byte) (unguarded string, err error) {
	entries, err := namedunits.Decode(raw)
	if err != nil {
		return "", err
	}
	host, guarded, unguarded, err := consoleGuardHost(optDir)
	if err != nil {
		return "", fmt.Errorf("console guard marker: %w", err)
	}
	return unguarded, checkGuardRule(entries, host, guarded)
}

// installNamedUnitsLocked writes raw to dst atomically: a temp file in the
// same directory, mode 0644 (root-owned, since the verb runs as root),
// fsync, rename, fsync of the directory. The caller holds the config-sync
// lock and has validated raw.
//
// Managed fleets 2b-2: first, on a managed box, each unit raw declares
// carries the admission condition, durably and reloaded, before the
// declaration that lets carlos start it exists (decisions rule 12); any
// failure installs nothing. Here, so both writers of the file (the
// install verb and root's named-units step) take it. No-op on a BYO box.
func installNamedUnitsLocked(dst string, raw []byte) error {
	if err := managedNamedUnitDropIns(raw, daemonReload); err != nil {
		return fmt.Errorf("managed admission drop-ins: %w", err)
	}
	tmp := dst + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	write := func() error {
		if _, err := f.Write(raw); err != nil {
			return err
		}
		if err := f.Sync(); err != nil {
			return err
		}
		return f.Chmod(0o644)
	}
	if err := write(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	dir, err := os.Open(filepath.Dir(dst))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// consoleReadyMarker is the console guard's marker: its bytes are the
// LiveLink of the host the guard serves console for.
func consoleReadyMarker(optDir string) string {
	return filepath.Join(optDir, "system", "guard", "console-ready.json")
}

// guardNames is the pure match proofnamed.go does over marker bytes it has
// already read: the marker names host when it is host's LiveLink.
func guardNames(marker []byte, optDir, host string) bool {
	return string(marker) == release.LiveLink(optDir, host)
}

// openConsoleGuardDir is the trusted walk consoleGuardHost opens the
// marker's directory with (rootstate.OpenTrustedDir: every directory from
// / root-owned, not group- or other-writable, r-x for both); a variable so
// tests can anchor the walk at a directory they own. The marker itself is
// opened in it with rootstate.OpenTrustedFileIn.
var openConsoleGuardDir = rootstate.OpenTrustedDir

// consoleGuardUntrustedChain is consoleGuardHost's unguarded reason for a
// box whose directory chain to the marker fails the trust walk.
const consoleGuardUntrustedChain = "console guard not readable here, so treated as unguarded"

// consoleGuardHost is for the install callers only; proofnamed.go keeps its
// own read, its error handling and its binding evidence. A trusted read of
// the marker in two steps, so an untrusted directory chain is told apart
// from an untrusted marker:
//
//   - the directory walk to <opt>/system/guard: absent anywhere is
//     ok=false with no error; refused by the trust checks (os.ErrPermission:
//     a directory not root-owned, group- or other-writable, or not r-x for
//     group and others) is ok=false with no error and unguarded set to
//     consoleGuardUntrustedChain (Paul's ruling, 2026-11-19). Such a box
//     can hold no guard root honours: proofnamed.go reads the same chain
//     with the same rules and refuses there too. The guard rule only keeps
//     a declaration consistent with what the release path accepts; it
//     grants no authority, and the declaration's content comes only from
//     the operator's parameter or local file, so a box agent that breaks
//     the chain changes nothing root installs. Any other walk failure is
//     err.
//   - the marker in that trusted directory: absent is ok=false with no
//     error; any other failure (a symlink, a wrong owner, a group-writable
//     file, a second link, a marker over rootstate.MaxRecord) is err, and
//     the caller refuses the install.
//
// Present, the marker's bytes are the guarded host's LiveLink
// (<opt>/live/<host>), and the host is its base name: only when the marker
// sits in the live directory, the base is a valid host and guardNames
// agrees. A marker that names no valid host is untrusted, so err.
func consoleGuardHost(optDir string) (host string, ok bool, unguarded string, err error) {
	path := consoleReadyMarker(optDir)
	dir, err := openConsoleGuardDir(filepath.Dir(path))
	if errors.Is(err, os.ErrNotExist) {
		return "", false, "", nil
	}
	if errors.Is(err, os.ErrPermission) {
		return "", false, consoleGuardUntrustedChain, nil
	}
	if err != nil {
		return "", false, "", err
	}
	defer dir.Close()
	f, err := rootstate.OpenTrustedFileIn(dir, filepath.Base(path))
	if errors.Is(err, os.ErrNotExist) {
		return "", false, "", nil
	}
	if err != nil {
		return "", false, "", err
	}
	defer f.Close()
	marker, err := io.ReadAll(io.LimitReader(f, rootstate.MaxRecord+1))
	if err != nil {
		return "", false, "", err
	}
	if len(marker) > rootstate.MaxRecord {
		return "", false, "", os.ErrPermission
	}
	named := string(marker)
	base := filepath.Base(named)
	if filepath.Dir(named) != filepath.Dir(release.LiveLink(optDir, "x")) || !controlname.ValidHostShape(base) || !guardNames(marker, optDir, base) {
		return "", false, "", fmt.Errorf("%w: %q names no host under %s", os.ErrPermission, named, filepath.Dir(release.LiveLink(optDir, "x")))
	}
	return base, true, "", nil
}

// checkGuardRule: on a guarded box the guarded host's entry, when the file
// has one, must be console's own (proofnamed.go refuses anything else).
func checkGuardRule(entries []namedunits.Entry, guardHost string, guarded bool) error {
	if !guarded {
		return nil
	}
	for _, u := range entries {
		if u.Host != guardHost {
			continue
		}
		if u.Unit != "console.service" || u.App != "console" || u.Account != "" {
			return fmt.Errorf("named units: host %s is the console guard's host and must be app console, unit console.service, no account", u.Host)
		}
	}
	return nil
}

// RunSystemNamedUnitsInstall is `carlos system named-units install <file>`
// (args is what follows install): the root-only verb that installs a
// validated declaration file under the config-sync lock. Provisioning
// writes the file before the agent starts, or runs this verb; a hand edit
// while carlos runs is unsupported. The operator's off-box verbs, put and
// show, write and read the box's parameter instead (system_namedunits.go).
func RunSystemNamedUnitsInstall(args []string) {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		log.Fatal("usage: carlos system named-units install <file>")
	}
	if os.Geteuid() != 0 {
		log.Fatal("carlos system named-units install: must run as root")
	}
	raw, err := os.ReadFile(args[0])
	if err != nil {
		log.Fatalf("carlos system named-units install: %v", err)
	}
	unguarded, err := InstallNamedUnits(appconfig.DefaultEnvDir, appconfig.DefaultNamedUnitsPath, raw)
	if err != nil {
		log.Fatalf("carlos system named-units install: %v", err)
	}
	if unguarded != "" {
		fmt.Printf("installed %s (%s)\n", appconfig.DefaultNamedUnitsPath, unguarded)
		return
	}
	fmt.Printf("installed %s\n", appconfig.DefaultNamedUnitsPath)
}

// lockConfigSync is lockRestartMarks's shape for the config pass: an
// exclusive flock on <path>.lock held for the whole of one SyncUnits, so
// carlos-adopt.service and carlos-config-sync.service queue rather than
// interleave inside a config transaction (spec §3.2, codex R2-3).
// lockFileEx's LOCK_EX blocks until the other pass releases the lock, so
// contention never surfaces as an error here — the two passes simply queue.
// The only failure this returns is the lock FILE not opening (a missing
// envDir, permissions), and that is what SyncUnits' caller prints and
// returns without touching anything for.
func lockConfigSync(path string) (unlock func(), err error) {
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := lockFileEx(f); err != nil {
		f.Close()
		return nil, err
	}
	return func() { unlockFile(f); f.Close() }, nil
}

// probeUnits: ONE `systemctl show` for every unit, positional like
// unitsAreActive. The three properties are the whole rail: LoadState says
// the unit exists, Id says whether the stamp is its canonical name, and
// EnvironmentFiles is the effective list the drift check and the
// post-reload verification compare against.
func probeUnits(units []string) (map[string]appconfig.UnitState, error) {
	args := append([]string{"show", "-p", "Id,LoadState,EnvironmentFiles"}, units...)
	// Background: probeUnits takes no context; QueryTimeout is this query's deadline.
	out, err := systemd.Command(systemd.Systemctl, args...).Output(context.Background())
	if err != nil && len(out) == 0 {
		return nil, fmt.Errorf("systemctl show: %w", err)
	}
	return parseSystemctlShow(out, units)
}

// parseSystemctlShow splits `systemctl show` output into per-unit blocks
// (blank-line separated, in the order asked) and maps them onto units
// positionally. A block count that does not match cannot be attributed and
// is an error, never a guess (the same rule as parseIsActiveBatch).
// EnvironmentFiles may repeat one path per line or list several on one
// line; each entry is "<path> (ignore_errors=yes|no)" and only the path is
// kept.
func parseSystemctlShow(out []byte, units []string) (map[string]appconfig.UnitState, error) {
	blocks := bytes.Split(bytes.TrimSpace(out), []byte("\n\n"))
	if len(bytes.TrimSpace(out)) == 0 {
		blocks = nil
	}
	if len(blocks) != len(units) {
		return nil, fmt.Errorf("systemctl show answered %d unit(s) for %d asked", len(blocks), len(units))
	}
	res := make(map[string]appconfig.UnitState, len(units))
	for i, unit := range units {
		var st appconfig.UnitState
		for _, line := range strings.Split(string(blocks[i]), "\n") {
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			switch k {
			case "Id":
				st.ID = v
			case "LoadState":
				st.LoadState = v
			case "EnvironmentFiles":
				for _, f := range strings.Fields(v) {
					if strings.HasPrefix(f, "(") {
						continue
					}
					st.EnvFiles = append(st.EnvFiles, f)
				}
			}
		}
		res[unit] = st
	}
	return res, nil
}

func daemonReload() error {
	// Background: daemonReload takes no context; a mutation has no deadline of its own (internal/systemd), as with exec.Command.
	out, err := systemd.Command(systemd.Systemctl, "daemon-reload").CombinedOutput(context.Background())
	if err != nil {
		return fmt.Errorf("daemon-reload: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// systemctlRestartUnit is `systemctl restart`, NOT try-restart: a marked
// unit owes a restart even when a previous one left it inactive (spec
// §3.2 step 4). Logs and returns like systemctlTryRestartUnit.
func systemctlRestartUnit(unit string) error {
	if err := refuseReservedUnit(unit); err != nil {
		return err
	}
	// Background: systemctlRestartUnit takes no context; a mutation has no deadline of its own (internal/systemd), as with exec.Command.
	out, err := systemd.Command(systemd.Systemctl, "restart", unit).CombinedOutput(context.Background())
	if err != nil {
		log.Printf("adopt: restart %s: %v: %s", unit, err, strings.TrimSpace(string(out)))
		return fmt.Errorf("restart %s: %w: %s", unit, err, strings.TrimSpace(string(out)))
	}
	return nil
}
