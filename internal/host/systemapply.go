package host

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/cliflag"
	"github.com/carlosframework/platform/internal/hostfloor"
	"github.com/carlosframework/platform/internal/layout"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/version"
)

// The root half of the platform self-update (spec §6). Runs as root from
// carlos-system-update.service (or --recover from carlos-system-recover).
// Every box-changing step is journaled first; every run begins with
// recovery; root reads ONE file under /data and treats it as a hint.
//
// The layout guard (layoutReversalReasons) also touches /data: it opens
// the registry, lists /data/layout, and Lstats the journals there. That
// grants no new privilege. Root's adopt, stage and restart passes already
// open the same registry, the listing and the Lstats follow no symlink
// and read no journal's contents, and all the guard can do with what it
// finds is refuse the install.

const (
	systemEdgeUnit      = "carlos-edge"
	systemRelayUnit     = "carlos-relay"
	systemLockFile      = "lock"
	systemMaxRequest    = 4 << 10
	systemGateWait      = 20 * time.Second
	systemGateSoak      = 15 * time.Second
	systemVersionWait   = 30 * time.Second
	systemBootstrapWait = 120 * time.Second

	// How long --recover waits for the apply lock, and how often it asks.
	// See waitForLock.
	systemRecoverLockWait = 30 * time.Second
	systemRecoverLockPoll = 500 * time.Millisecond
)

// systemQuiesceUnits are the root units that exec /opt/carlos/carlos
// against the running edge. Stopped (services too — stopping a timer does
// not stop the pass it already started) before the rename, re-armed after
// the gate.
var systemQuiesceUnits = []string{
	"carlos-adopt.timer", "carlos-adopt.path", "carlos-stage.path", "carlos-restart.path",
	"carlos-adopt.service", "carlos-config-sync.service", "carlos-stage.service", "carlos-restart.service",
}

var (
	errSystemRefused  = errors.New("refused")
	errSystemDeferred = errors.New("deferred")

	// errSystemUnsupported is what the non-linux build's primitives return.
	// It is declared here so Run can tell it from a lock another apply holds
	// without knowing which build it is in.
	errSystemUnsupported = errors.New("carlos system apply: unsupported on this platform")
)

// sysOps is the seam between the apply and the box: systemctl, exec with a
// deadline, the clock, sleep, the edge probe. Tests record and answer.
type sysOps struct {
	systemctl           func(args ...string) (string, error)
	run                 func(ctx context.Context, timeout time.Duration, name string, args ...string) (string, error)
	now                 func() time.Time
	sleep               func(time.Duration)
	probeEdge           func() error
	edgeStartedThisBoot func() bool
	logf                func(format string, args ...any)
}

// RunSystemApply is `carlos system apply [-recover]`: the root oneshot
// behind carlos-system-update.service, and with -recover the boot and
// OnFailure= unit that puts an interrupted apply back together.
func RunSystemApply(args []string) {
	fs := flag.NewFlagSet("system apply", flag.ExitOnError)
	recover := fs.Bool("recover", false, "recover an interrupted apply (files only) and exit: the boot and OnFailure unit")
	fs.Usage = cliflag.Usage(fs, "")
	_ = fs.Parse(args)
	if os.Geteuid() != 0 {
		log.Fatal("carlos system apply is the root oneshot behind carlos-system-update.service; it is not for operators")
	}
	ctx := context.Background()
	channel, invalidChannel := systemChannel(os.Getenv)
	if invalidChannel != "" {
		log.Printf("system apply: %s=%q is not a channel; this box follows %s", systemChannelEnv, invalidChannel, channel)
	}
	a := &systemApplier{
		ops: productionSysOps(), openStore: openSystemStore, channel: channel,
		optDir: release.OptDir(), dataDir: dataDir(), etcDir: "/etc", build: version.Build,
		platform: runtime.GOOS + "-" + runtime.GOARCH, gateWait: systemGateWait, soak: systemGateSoak,
		regionHA: regionHAEnabled(os.Getenv),
	}
	a.floorHook = installFloorHook // decided under the apply lock, in Run
	if err := a.Run(ctx, *recover); err != nil {
		log.Fatalf("%v", err)
	}
}

// openSystemStore is the production openStore: the deploy store and the
// release public key, opened at the moment the pointer is about to be read
// and not one step sooner.
//
// The lateness is the point. `carlos system apply --recover` runs at boot,
// before the network is up (its unit deliberately carries no
// After=network-online.target, because the whole job is to put the box's
// FILES back so the edge can start at all), and reads nothing from any
// store. Opening a bucket and parsing CARLOS_RELEASE_PUBKEY up front made
// recovery — the one path that must work on a broken box — depend on two
// things a broken box is most likely to be missing.
func openSystemStore(ctx context.Context) (release.Store, ed25519.PublicKey, error) {
	store, err := openDeployStore(ctx)
	if err != nil {
		return nil, nil, err
	}
	pub, err := release.ParsePublicKey(os.Getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY")
	if err != nil {
		return nil, nil, err
	}
	return store, pub, nil
}

// openSystemRegistry is the production openRegistry: the box's registry,
// opened as the root passes open it so any WAL files the open creates end
// up owned by the service user, and wrapped with its path so a refusal
// that names an open error says which file.
func openSystemRegistry(dataDir string) (*registry.Registry, error) {
	path := filepath.Join(dataDir, "registry.db")
	reg, err := openServiceRegistry(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return reg, nil
}

// productionSysOps is the real box behind the seam.
func productionSysOps() sysOps {
	return sysOps{
		systemctl: func(args ...string) (string, error) {
			out, err := exec.Command("systemctl", args...).CombinedOutput()
			if err != nil {
				return string(out), fmt.Errorf("systemctl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
			}
			return string(out), nil
		},
		run: func(ctx context.Context, timeout time.Duration, name string, args ...string) (string, error) {
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			out, err := exec.CommandContext(ctx, name, args...).Output()
			if err != nil {
				// Output() keeps stderr out of the returned bytes so the
				// caller can parse them; a command that failed is the one
				// case where what it said matters more than what it printed.
				var ee *exec.ExitError
				if errors.As(err, &ee) && len(ee.Stderr) > 0 {
					return string(out), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(ee.Stderr)))
				}
				return string(out), fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
			}
			return string(out), nil
		},
		now:   time.Now,
		sleep: time.Sleep,
		probeEdge: func() error {
			// The edge's :80 listener answers on every box — ACME HTTP-01
			// and the redirect to https — so any HTTP answer on loopback
			// proves the process serves. A redirect is an answer, and a box
			// with no route yet must still pass (spec §6 step 10).
			c := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			resp, err := c.Get("http://127.0.0.1/")
			if err != nil {
				return err
			}
			resp.Body.Close()
			return nil
		},
		edgeStartedThisBoot: func() bool {
			out, err := exec.Command("systemctl", "show", "-p", "ActiveEnterTimestampMonotonic", "--value", systemEdgeUnit).Output()
			return err == nil && strings.TrimSpace(string(out)) != "" && strings.TrimSpace(string(out)) != "0"
		},
		logf: log.Printf,
	}
}

type systemApplier struct {
	floor *hostfloor.Disk
	// floorHook, when set, decides legacy or floor-guarded state once Run
	// holds the apply lock, so a concurrent run's marker write is never read.
	floorHook func(*systemApplier) error
	guardOpen func(string) (*os.File, error)
	ops       sysOps
	// openStore is called once, by verifyPointer, and only on a run that
	// has a request to answer. --recover never calls it: see
	// openSystemStore for why that matters at boot.
	openStore func(ctx context.Context) (release.Store, ed25519.PublicKey, error)
	// openRegistry is called only when the candidate predates the instance
	// layout, to see whether anything on the box is still nested. Nil means
	// openSystemRegistry over dataDir.
	openRegistry   func() (*registry.Registry, error)
	channel        string
	optDir         string
	dataDir        string
	etcDir         string // "/etc" in production; a temp dir in tests
	build          string // version.Build of THIS process
	platform       string // "<goos>-<goarch>"; the caller sets it from runtime
	gateWait, soak time.Duration
	// regionHA is CARLOS_REGION_HA: root writes its update-begun marker and
	// refuses an update while this box takes part in a claim operation
	// (region HA spec 1 §5.10; systemparticipation.go).
	regionHA bool
}

func (a *systemApplier) rootDir() string         { return systemRootDir(a.optDir) }
func (a *systemApplier) stagingDir() string      { return filepath.Join(a.rootDir(), "staging") }
func (a *systemApplier) lockPath() string        { return filepath.Join(a.rootDir(), systemLockFile) }
func (a *systemApplier) file(name string) string { return filepath.Join(a.rootDir(), name) }

// Run is the whole oneshot. It returns an error only for a failure the
// caller should exit non-zero on (an apply that rolled back, a rollback
// that failed, a broken box); refusals and no-ops are recorded in
// result.json and return nil.
//
// A run whose RECOVERY rolled the box back exits 0, unlike a rollback
// inside install: the result and the heartbeat carry the truth, the
// journal is closed, and re-firing OnFailure= over a finished recovery
// would only start it again with nothing left to do.
func (a *systemApplier) Run(ctx context.Context, recover bool) (retErr error) {
	if err := os.MkdirAll(a.rootDir(), 0o755); err != nil {
		return err
	}
	lock, err := os.OpenFile(a.lockPath(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if recover {
		got, err := a.waitForLock(lock)
		if err != nil {
			return err
		}
		if !got {
			a.ops.logf("system apply: an apply holds the lock; it recovers at its own start")
			return nil
		}
	} else if err := flockExclusiveNonblock(lock); err != nil {
		if errors.Is(err, errSystemUnsupported) {
			a.ops.logf("system apply: %v", err)
			return err
		}
		a.ops.logf("system apply: another apply is running; leaving it to finish")
		return nil
	}
	if a.floorHook != nil {
		if err := a.floorHook(a); err != nil {
			return err
		}
	}
	// Rejected floor recovery must retain staging and the journal.
	if err := a.checkGuardRecovery(); err != nil {
		return err
	}
	defer func() {
		active, err := a.activeFloor()
		if err != nil {
			retErr = errors.Join(retErr, err)
			return
		}
		if !active {
			a.settleUpdateBegun()
			_ = os.RemoveAll(a.stagingDir())
			return
		}
		if j, e := readSystemJournal(a.optDir); e == nil && j == nil {
			if err := a.checkGuardRecovery(); err != nil {
				retErr = errors.Join(retErr, err)
				return
			}
			a.settleUpdateBegun()
			_ = os.RemoveAll(a.stagingDir())
		}
	}()

	recovered, err := a.recoverIfNeeded(ctx)
	if err != nil {
		return err
	}
	if recover {
		return nil
	}
	if recovered {
		// The recovery moved the box and wrote the result this run answers
		// with — an apply on top of that would overwrite that result and
		// restart the edge a second time. The agent re-touches the marker
		// if it still wants the update, and by then it can read the result.
		return nil
	}
	req, err := a.readRequest()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		a.ops.logf("system apply: request: %v", err)
		return nil // nothing to record against: the request itself is unreadable
	}
	// A tuple this box has already rolled back is not tried again: the
	// build failed its gate here, and re-applying it on every marker touch
	// would restart the edge in a loop. Only those two outcomes stick —
	// refused, deferred and noted are all worth another go.
	if r, _ := readSystemResult(a.optDir); r.matches(a.channel, req.Version, req.PromotedAt) &&
		(r.Outcome == systemOutcomeRolledBack || r.Outcome == systemOutcomeRollbackFailed) {
		a.ops.logf("system apply: %s %s was already %s on this box; not applying it again", a.channel, req.Version, r.Outcome)
		return nil
	}
	p, err := a.verifyPointer(ctx)
	if err != nil {
		return a.record(req, err)
	}
	if req.Version != p.Current.Version || !req.PromotedAt.Equal(p.PromotedAt) {
		return a.record(req, fmt.Errorf("%w: request names %s@%s, pointer is %s@%s", errSystemRefused,
			req.Version, req.PromotedAt.Format(time.RFC3339), p.Current.Version, p.PromotedAt.Format(time.RFC3339)))
	}
	seen, err := readSystemSeen(a.optDir)
	if err != nil {
		return a.record(req, fmt.Errorf("%w: seen.json unreadable: %v", errSystemRefused, err))
	}
	if wm, ok := seen[a.channel]; ok && p.PromotedAt.Before(wm) {
		return a.record(req, fmt.Errorf("%w: replay — pointer promoted %s is older than the %s watermark %s", errSystemRefused,
			p.PromotedAt.Format(time.RFC3339), a.channel, wm.Format(time.RFC3339)))
	}
	seen[a.channel] = p.PromotedAt
	if err := writeJSONDurable(a.file("seen.json"), seen, 0o644); err != nil {
		return err
	}
	if req.NoOp || p.Current.Version == a.onDiskBuild(ctx) {
		return a.writeResult(req, systemOutcomeNoted, "")
	}
	if err := a.beginGuard(ctx, p); err != nil {
		return err
	}
	staged, err := a.stageCandidate(ctx, p, req)
	if err != nil {
		return a.record(req, fmt.Errorf("%w: %v", errSystemRefused, err))
	}
	return a.install(ctx, req, p, staged)
}

// waitForLock is --recover's bounded wait for the apply lock: poll
// systemRecoverLockPoll apart for up to systemRecoverLockWait, then give up.
// It reports whether it got the lock; an unsupported platform is the one
// error it returns.
//
// The bound is the fix for a real deadlock. An update run holds this lock
// across `systemctl restart carlos-edge`, and carlos-system-recover.service
// is ordered Before=carlos-edge.service — so if a recover unit's start job
// is queued while an apply is mid-restart, systemd makes the edge's restart
// wait on the recovery, and a recovery that blocked on the lock would wait
// on the apply that is waiting on the restart. Both then sit there until
// their unit timeouts fire. There is nothing for a recovery to do in that
// window anyway: the apply owns the journal it would read, and finishes by
// recovering from it itself if it dies.
func (a *systemApplier) waitForLock(lock *os.File) (bool, error) {
	deadline := a.ops.now().Add(systemRecoverLockWait)
	for {
		err := flockExclusiveNonblock(lock)
		if err == nil {
			return true, nil
		}
		if errors.Is(err, errSystemUnsupported) {
			return false, err
		}
		if !a.ops.now().Before(deadline) {
			return false, nil
		}
		a.ops.sleep(systemRecoverLockPoll)
	}
}

// install is steps 6–12: decide .prev, stage both unit sets, then the
// box-changing dance — each step journaled before it happens, and any
// failure from the quiesce on going to the rollback of step 13.
func (a *systemApplier) install(ctx context.Context, req systemRequest, p *release.SystemPointer, staged string) error {
	target := p.Current.Version
	if err := a.guardImage(staged); err != nil {
		return err
	}
	prevOK, err := a.decidePrev(ctx)
	if err != nil {
		return a.record(req, fmt.Errorf("%w: %v", errSystemRefused, err))
	}
	if !prevOK {
		return a.record(req, fmt.Errorf("%w: no known-good carlos.prev to fall back to", errSystemRefused))
	}
	newDir, prevDir := filepath.Join(a.stagingDir(), "new"), filepath.Join(a.stagingDir(), "prev")
	newPlan, newUnits, err := a.stagePlan(ctx, staged, newDir)
	if err != nil {
		return a.record(req, fmt.Errorf("%w: candidate bootstrap: %v", errSystemRefused, err))
	}
	// A release before the instance layout ships no data-instances.mount,
	// so installing it disables the mount units and then serves every
	// nested row from an empty mountpoint directory (design §8.2, "That
	// order is enforced"). The candidate's own staged unit set is the
	// evidence of which kind of release it is. Refused here, before the
	// journal, so a refusal leaves the box exactly as it was.
	//
	// The unit set is not the whole story: v0.20.0 to v0.24.2 ship the
	// mounts and still cannot wake a nested row (their edge unit keeps
	// RestrictSUIDSGID=, so the agent's openat2 fails; release.LayoutFloor),
	// and `carlos system update --file` reaches this guard with no console
	// check ahead of it. So a candidate whose reported version parses and
	// is below the floor is refused on the same terms. A version that
	// cannot be parsed (a local build named by a sha) is judged by its
	// unit set alone, as before; docs/site/cli.md says so.
	if !slices.Contains(newUnits, layoutMountUnit) || release.BelowFloor(target, release.LayoutFloor) {
		if reasons := a.layoutReversalReasons(); len(reasons) > 0 {
			return a.record(req, fmt.Errorf("%w: "+systemApplyLayoutRefusal, errSystemRefused, target, strings.Join(reasons, ", ")))
		}
	}
	// Only the unit set is taken from the return: a rollback picks this
	// staging up as it stands, plan.json and all, rather than exec'ing the
	// previous binary again on a box that is already unhealthy.
	_, prevUnits, err := a.stagePlan(ctx, systemPrevPath(a.optDir), prevDir)
	if err != nil {
		return a.record(req, fmt.Errorf("%w: carlos.prev bootstrap: %v", errSystemRefused, err))
	}
	// Region HA (spec 1 §5.10): the marker, then the participation check,
	// before the first step that changes the box. Either failing defers the
	// update, which the agent retries; the box is left exactly as it was.
	if err := a.beginExecutableChange(target, req.PromotedAt); err != nil {
		if !errors.Is(err, errSystemDeferred) {
			err = fmt.Errorf("%w: update-begun marker: %v", errSystemDeferred, err)
		}
		return a.record(req, err)
	}
	// PromotedAt rides along for the whole transaction: it is half of the
	// tuple a recovery has to answer for.
	j := systemJournal{Phase: systemPhaseInstalling, Target: target, PromotedAt: req.PromotedAt, PrevBuild: a.prevBuild(ctx),
		UnitsAdded: unitsMinus(newUnits, prevUnits), UnitsRemoved: unitsMinus(prevUnits, newUnits), StartedAt: a.ops.now().UTC()}
	if err := a.journal(j); err != nil {
		return err
	}
	fail := func(step string, err error) error {
		return a.rollback(ctx, req, fmt.Sprintf("%s: %v", step, err), &j)
	}
	// Stop the root passes that exec the old binary against the old edge
	// before the rename; one that is already running is killed, and those
	// passes are idempotent.
	if _, err := a.ops.systemctl(append([]string{"stop"}, systemQuiesceUnits...)...); err != nil {
		a.ops.logf("system apply: quiesce: %v (continuing)", err)
	}
	if err := os.Rename(staged, systemBinaryPath(a.optDir)); err != nil {
		return fail("install", err)
	}
	if err := os.Chown(systemBinaryPath(a.optDir), 0, 0); err != nil && !errors.Is(err, os.ErrPermission) {
		a.ops.logf("system apply: chown root: %v", err)
	}
	j.Phase = systemPhaseInstalled
	if err := a.journal(j); err != nil {
		return fail("journal", err)
	}
	if err := a.installUnits(ctx, newDir, j.UnitsRemoved); err != nil {
		return fail("units", err)
	}
	j.Phase = systemPhaseUnits
	if err := a.journal(j); err != nil {
		return fail("journal", err)
	}
	if err := a.restartEdge(); err != nil {
		return fail("restart", err)
	}
	a.restartRelay()
	j.Phase = systemPhaseRestarted
	if err := a.journal(j); err != nil {
		return fail("journal", err)
	}
	if err := a.gate(ctx, target); err != nil {
		return fail("gate", err)
	}
	j.Phase = systemPhaseGated
	if err := a.journal(j); err != nil {
		return fail("journal", err)
	}
	return a.finish(req, target, newPlan)
}

// finish is steps 11–12, and what recovery runs forward from phase gated.
func (a *systemApplier) finish(req systemRequest, target string, plan bootstrapPlan) error {
	reason := ""
	if err := a.arm(plan); err != nil {
		// The gate passed, so this run is an apply and rolling back now
		// would undo a build that proved itself. But `enable` is one
		// batched call: one bad unit leaves the box on the new binary with
		// nothing armed, and a fleet-visible reason is the only way anyone
		// finds out.
		a.ops.logf("system apply: arm: %v", err)
		reason = "armed with errors: " + err.Error()
	}
	if err := writeJSONDurable(a.file("applied.json"), systemApplied{Version: target, Channel: a.channel, At: a.ops.now().UTC()}, 0o644); err != nil {
		return err
	}
	if err := a.writeResult(req, systemOutcomeApplied, reason); err != nil {
		return err
	}
	return a.closeGuardJournal()
}

// removeJournal closes the transaction, durably: an unsynced removal can
// come back after a power loss, and a journal that outlives the run it
// belongs to is one the next run recovers from.
func (a *systemApplier) removeJournal() {
	os.Remove(a.file("journal.json"))
	if err := syncDir(a.rootDir()); err != nil {
		a.ops.logf("system apply: fsync %s: %v", a.rootDir(), err)
	}
}

// decidePrev refreshes carlos.prev from the on-disk binary only when that
// binary is known good — applied.json names it, or nothing has ever been
// applied and there is no .prev (a hand-rolled box whose running binary
// passed the script's own post-condition). Otherwise it leaves .prev alone
// and reports whether there is one to fall back to at all.
//
// The backup is deliberately NOT journaled, though every other box-changing
// step is. copyFileDurable is whole-or-nothing — it writes carlos.prev.tmp
// and renames — so a kill here leaves either the old .prev or the new one,
// never a torn file, and a stray .prev.tmp is truncated by the next write.
// A journal would make it WORSE: a phase written before the copy is a phase
// the exec shim in carlos-system-recover.service reads at the next boot,
// and it would then run a .prev that is one release older than the box, for
// a whole apply, on the strength of a backup that had nothing to recover.
// (recoverIfNeeded still knows systemPhaseBackingUp: journals written by
// the version that did write one outlive the upgrade to this one.)
func (a *systemApplier) decidePrev(ctx context.Context) (bool, error) {
	prev := systemPrevPath(a.optDir)
	if err := a.guardImage(systemBinaryPath(a.optDir)); err != nil {
		return false, err
	}
	_, prevErr := os.Stat(prev)
	applied, err := readSystemApplied(a.optDir)
	if err != nil {
		return false, err
	}
	disk := a.onDiskBuild(ctx)
	known := (applied != nil && applied.Version == disk && disk != "") || (applied == nil && prevErr != nil)
	if !known {
		if prevErr == nil {
			if err := a.guardImage(prev); err != nil {
				return false, err
			}
		}
		return prevErr == nil, nil
	}
	if err := copyFileDurable(systemBinaryPath(a.optDir), prev, 0o755); err != nil {
		return false, err
	}
	return true, nil
}

func (a *systemApplier) prevBuild(ctx context.Context) string {
	out, err := a.guardRun(ctx, systemVersionWait, systemPrevPath(a.optDir), "version")
	if err != nil {
		return ""
	}
	return carlosVersionOf(out)
}

// stagePlan runs `<binary> bootstrap -root <dir> -plan-json` and returns
// that binary's arming plan and the unit files it staged. The plan is left
// in <dir>/plan.json next to them, so a later step can pick up the whole
// staging (stagedPlan) without exec'ing the binary a second time.
func (a *systemApplier) stagePlan(ctx context.Context, binary, dir string) (bootstrapPlan, []string, error) {
	os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return bootstrapPlan{}, nil, err
	}
	out, err := a.guardRun(ctx, systemBootstrapWait, binary, "bootstrap", "-root", dir, "-plan-json")
	if err != nil {
		return bootstrapPlan{}, nil, err
	}
	var plan bootstrapPlan
	if err := json.Unmarshal([]byte(out), &plan); err != nil {
		return bootstrapPlan{}, nil, fmt.Errorf("plan: %w", err)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "etc", "systemd", "system"))
	if err != nil {
		return bootstrapPlan{}, nil, err
	}
	var units []string
	for _, e := range entries {
		if !e.IsDir() {
			units = append(units, e.Name())
		}
	}
	if err := writeJSONDurable(filepath.Join(dir, "plan.json"), plan, 0o600); err != nil {
		return bootstrapPlan{}, nil, err
	}
	return plan, units, nil
}

// layoutMountUnit is the unit whose presence in a candidate's staged set
// marks a release that understands the nested layout.
const layoutMountUnit = "data-instances.mount"

// systemApplyLayoutRefusal takes the release and the rows in its way.
const systemApplyLayoutRefusal = "%s predates the instance layout, and this box still has: %s. revert the layout and wait for every row to report flat before installing it"

// layoutReversalReasons opens the registry and lists what stands in the
// way of a release before the layout. A registry that will not open cannot
// vouch that nothing is nested, so its error is itself a reason.
func (a *systemApplier) layoutReversalReasons() []string {
	open := a.openRegistry
	if open == nil {
		open = func() (*registry.Registry, error) { return openSystemRegistry(a.dataDir) }
	}
	reg, err := open()
	if err != nil {
		return []string{err.Error()}
	}
	defer reg.Close()
	return layoutReversalIncomplete(reg, a.dataDir)
}

// layoutReversalIncomplete names, once each and sorted, every host a
// release before the layout would mishandle: a row whose paths are nested
// by shape (provision.NestedPaths, whatever its flags, so a row that left
// management is still seen), a row the layout pass's own classification
// calls fenced or in conflict, and a host with a migration journal whether
// or not its row still exists. A registry that cannot be listed, or a
// journal directory that cannot be read, is named as such rather than
// taken for an empty box.
func layoutReversalIncomplete(reg *registry.Registry, dataDir string) []string {
	named := map[string]bool{}
	var extra []string
	routes, err := reg.List()
	if err != nil {
		extra = append(extra, err.Error())
	}
	pass := layout.Pass{Registry: reg, DataDir: dataDir}
	for _, rt := range routes {
		if provision.NestedPaths(dataDir, rt) {
			named[rt.Host] = true
			continue
		}
		if l, _ := pass.Classify(rt, routes); l == activator.LayoutFenced || l == activator.LayoutConflict {
			named[rt.Host] = true
		}
	}
	entries, err := os.ReadDir(filepath.Join(dataDir, "layout"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		extra = append(extra, err.Error())
	}
	for _, e := range entries {
		if host, ok := strings.CutSuffix(e.Name(), ".json"); ok && !strings.HasPrefix(host, ".") && layout.JournalPresent(dataDir, host) {
			named[host] = true
		}
	}
	reasons := make([]string, 0, len(named)+len(extra))
	for h := range named {
		reasons = append(reasons, h)
	}
	slices.Sort(reasons)
	return append(reasons, extra...)
}

func (a *systemApplier) journal(j systemJournal) error {
	return writeJSONDurable(a.file("journal.json"), j, 0o600)
}

// installUnits removes what the target build dropped, copies its units in,
// then sysusers BEFORE tmpfiles — tmpfiles silently drops a line whose
// group does not resolve, and carlos-edge never starts again after the
// next boot — then daemon-reload. Never the staging root's data/: it holds
// a 0-byte registry.db.
func (a *systemApplier) installUnits(ctx context.Context, stagedRoot string, remove []string) error {
	unitDir := filepath.Join(a.etcDir, "systemd", "system")
	if err := os.MkdirAll(unitDir, 0o755); err != nil {
		return err
	}
	for _, u := range remove {
		if _, err := a.ops.systemctl("disable", "--now", u); err != nil {
			a.ops.logf("system apply: disable %s: %v", u, err)
		}
		os.Remove(filepath.Join(unitDir, u))
	}
	entries, err := os.ReadDir(filepath.Join(stagedRoot, "etc", "systemd", "system"))
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if err := copyFileDurable(filepath.Join(stagedRoot, "etc", "systemd", "system", e.Name()), filepath.Join(unitDir, e.Name()), 0o644); err != nil {
			return err
		}
	}
	sys := filepath.Join(stagedRoot, "etc", "sysusers.d", "carlos.conf")
	if _, err := os.Stat(sys); err == nil {
		if err := os.MkdirAll(filepath.Join(a.etcDir, "sysusers.d"), 0o755); err != nil {
			return err
		}
		dst := filepath.Join(a.etcDir, "sysusers.d", "carlos.conf")
		if err := copyFileDurable(sys, dst, 0o644); err != nil {
			return err
		}
		if _, err := a.ops.run(ctx, systemVersionWait, "systemd-sysusers", dst); err != nil {
			return fmt.Errorf("systemd-sysusers: %w", err)
		}
	}
	// The journal cap (discussion #111). This is how a box that was
	// bootstrapped before the cap existed actually gets it: the drop-in is a
	// named file in the staged etc/ tree, exactly like sysusers and tmpfiles
	// below, and copying it here means the fleet converges on the cap through
	// the self-update relay rather than one box at a time by hand.
	//
	// Stat-guarded like sysusers: a ROLLBACK stages carlos.prev, and a
	// previous build whose bootstrap wrote no drop-in must leave whatever is
	// on the box alone rather than fail the restore.
	//
	// journald is restarted, not just reloaded, because that is the only way
	// it re-reads its configuration; failure is logged and the apply
	// continues, since an uncapped journal must not roll back a good build.
	jrnl := filepath.Join(stagedRoot, "etc", "systemd", "journald.conf.d", journaldConfName)
	if _, err := os.Stat(jrnl); err == nil {
		if err := os.MkdirAll(filepath.Join(a.etcDir, "systemd", "journald.conf.d"), 0o755); err != nil {
			return err
		}
		if err := copyFileDurable(jrnl, filepath.Join(a.etcDir, "systemd", "journald.conf.d", journaldConfName), 0o644); err != nil {
			return err
		}
		if _, err := a.ops.systemctl(journaldReload...); err != nil {
			a.ops.logf("system apply: restart systemd-journald: %v (continuing; the journal cap takes effect at the next restart)", err)
		}
	}
	tmp := filepath.Join(stagedRoot, "etc", "tmpfiles.d", "carlos.conf")
	if err := os.MkdirAll(filepath.Join(a.etcDir, "tmpfiles.d"), 0o755); err != nil {
		return err
	}
	dst := filepath.Join(a.etcDir, "tmpfiles.d", "carlos.conf")
	if err := copyFileDurable(tmp, dst, 0o644); err != nil {
		return err
	}
	if _, err := a.ops.run(ctx, systemVersionWait, "systemd-tmpfiles", "--create", dst); err != nil {
		a.ops.logf("system apply: systemd-tmpfiles: %v (continuing, as the script does)", err)
	}
	_, err = a.ops.systemctl("daemon-reload")
	return err
}

// restartEdge resets the failure counter FIRST — a unit that hit its start
// limit refuses restart, and so would the rollback — then restarts.
func (a *systemApplier) restartEdge() error {
	a.ops.systemctl("reset-failed", systemEdgeUnit)
	_, err := a.ops.systemctl("restart", systemEdgeUnit)
	return err
}

// restartRelay mirrors restartEdge for the relay (relay spec §3), with one
// difference that decides its shape: the relay is optional. A box with no
// /etc/carlos/relay-masters must not be handed a relay it never asked for.
//
// What keeps that promise is the unit's own ConditionPathExists, not the
// verb: on an unarmed box `restart` starts nothing, because the condition
// fails and systemd records the unit as skipped — which is exactly what
// bootstrap already relies on when it starts the unit outright. So the verb
// here is `restart`, the same one restartEdge uses, and `try-restart` is
// wrong for a reason that only shows up on a bad day: reset-failed turns a
// crash-looped relay from failed into inactive, and try-restart does nothing
// at all to an inactive unit. A relay that died at boot would then stay down
// until the NEXT platform update happened to run arm(), with the box's
// heartbeat the only sign.
//
// The error is still logged and swallowed. A relay that will not start is not
// a failure of the update — the edge, the binary and the gate are all fine —
// and `carlos relay status` is where a dead region is meant to be read.
func (a *systemApplier) restartRelay() {
	a.ops.systemctl("reset-failed", systemRelayUnit)
	if _, err := a.ops.systemctl("restart", systemRelayUnit); err != nil {
		a.ops.logf("system apply: relay restart: %v", err)
	}
}

// gate: within gateWait the edge is active, answers on loopback, and the
// installed binary reports the target; then a soak across which NRestarts
// stays 0 — step 9's reset-failed zeroed it, so anything above 0 is a
// crash the new build caused — and ActiveEnterTimestampMonotonic does not
// move. A build that starts, answers, and dies a second later is caught
// here, and so is one that crashed once and then settled.
func (a *systemApplier) gate(ctx context.Context, target string) error {
	wait, soak := a.gateWait, a.soak
	if wait <= 0 {
		wait = systemGateWait
	}
	if soak <= 0 {
		soak = systemGateSoak
	}
	deadline := a.ops.now().Add(wait)
	var lastErr error
	for {
		lastErr = a.gateOnce(ctx, target)
		if lastErr == nil {
			break
		}
		if !a.ops.now().Before(deadline) {
			return lastErr
		}
		a.ops.sleep(time.Second)
	}
	before, err := a.edgeRunState()
	if err != nil {
		return err
	}
	if err := before.steady(); err != nil {
		return err
	}
	a.ops.sleep(soak)
	after, err := a.edgeRunState()
	if err != nil {
		return err
	}
	if err := after.steady(); err != nil {
		return err
	}
	if before != after {
		return fmt.Errorf("edge restarted during the soak (%s → %s)", before, after)
	}
	return a.gateOnce(ctx, target)
}

// edgeRunState is the edge's NRestarts and ActiveEnterTimestampMonotonic,
// in that order — the order `show -p` is asked for them.
type edgeRunState struct{ restarts, activeEnter string }

func (s edgeRunState) String() string { return s.restarts + "/" + s.activeEnter }

// steady is the half of the soak that a comparison cannot make: a restart
// that happened before the first sample is still a restart.
func (s edgeRunState) steady() error {
	if s.restarts != "0" {
		return fmt.Errorf("edge has crash-restarted since the install (NRestarts=%s)", s.restarts)
	}
	return nil
}

func (a *systemApplier) edgeRunState() (edgeRunState, error) {
	out, err := a.ops.systemctl("show", "-p", "NRestarts", "-p", "ActiveEnterTimestampMonotonic", "--value", systemEdgeUnit)
	if err != nil {
		return edgeRunState{}, err
	}
	restarts, rest, _ := strings.Cut(strings.TrimSpace(out), "\n")
	return edgeRunState{restarts: strings.TrimSpace(restarts), activeEnter: strings.TrimSpace(rest)}, nil
}

func (a *systemApplier) gateOnce(ctx context.Context, target string) error {
	if out, err := a.ops.systemctl("is-active", systemEdgeUnit); err != nil || strings.TrimSpace(out) != "active" {
		if err != nil {
			return fmt.Errorf("%s is %s: %w", systemEdgeUnit, strings.TrimSpace(out), err)
		}
		return fmt.Errorf("%s is %s", systemEdgeUnit, strings.TrimSpace(out))
	}
	if err := a.ops.probeEdge(); err != nil {
		return fmt.Errorf("edge probe: %w", err)
	}
	if got := a.onDiskBuild(ctx); got != target {
		return fmt.Errorf("installed binary reports %q, not %s", got, target)
	}
	return nil
}

// arm enables every unit in the plan and starts the ones the plan says to
// start: the unit types whose enable-without-start is a silent no-op until
// the next boot, and of the services only carlos-relay, whose
// ConditionPathExists makes the start a no-op on a box with no region master
// (relay spec §3).
//
// It never starts the edge, which is running this very code — that is why
// apply can call it from inside itself. Before #118 that was structural: the
// applier derived the start list itself and could not name a service other
// than the relay. Now the list comes from the target build, so the guarantee
// is enforced here instead, explicitly.
func (a *systemApplier) arm(plan bootstrapPlan) error {
	// plan.Armed is the TARGET build's answer to "and which of these get a
	// start" (discussion #118). Preferring it is what lets a build introduce
	// a unit that must be started at apply time rather than at the next
	// boot; falling back to the local rule keeps a plan.json from an older
	// build — which is what a rollback stages — working unchanged.
	armed := plan.Armed
	if armed == nil {
		armed = armedUnits(plan.Enabled)
	}
	// Two guards on a list that now comes from another build. The edge is
	// never started here, whatever the plan says. And a unit that is not in
	// Enabled is dropped rather than passed to systemctl: `start` is ONE
	// batched call, so a single name this box has no unit file for would
	// fail the whole call and leave nothing armed at all.
	enabled := make(map[string]bool, len(plan.Enabled))
	for _, u := range plan.Enabled {
		enabled[u] = true
	}
	kept := armed[:0:0]
	for _, u := range armed {
		switch {
		case u == systemEdgeUnit || u == systemEdgeUnit+".service":
			a.ops.logf("system apply: arm: refusing to start %s, which is running this code", u)
		case !enabled[u]:
			a.ops.logf("system apply: arm: %s is armed by the plan but not enabled by it; skipping", u)
		default:
			kept = append(kept, u)
		}
	}
	for _, args := range systemctlPlanArming(plan.Enabled, kept) {
		if _, err := a.ops.systemctl(args...); err != nil {
			return fmt.Errorf("systemctl %s: %w", strings.Join(args, " "), err)
		}
	}
	return nil
}

// rollback is step 13: back to carlos.prev and its units, restart, gate,
// arm the previous plan. applied.json is untouched — the .prev build is
// what passed a gate, and it is what applied.json already names.
//
// A rollback that cannot finish leaves the journal open: the box is then
// between two builds — the previous binary under the failed build's units,
// say — and only another recovery puts it right. The one exception is a
// complete restore whose GATE failed: the files are all the previous
// build's, restoring them again would change nothing, and the box needs a
// human rather than a loop.
func (a *systemApplier) rollback(ctx context.Context, req systemRequest, reason string, j *systemJournal) error {
	a.ops.logf("system apply: %s %s: rolling back: %s", a.channel, j.Target, reason)
	failed := func(what string, err error) error {
		_ = a.writeResult(req, systemOutcomeRollbackFailed, reason+"; "+what+": "+err.Error())
		return fmt.Errorf("system apply: rollback of %s failed: %s: %v", j.Target, what, err)
	}
	plan, err := a.restoreFiles(ctx, j)
	if err != nil {
		return failed("restore", err) // journal kept: the restore is half done
	}
	if err := a.restartEdge(); err != nil {
		return failed("restart", err) // journal kept: the edge is still to come back
	}
	a.restartRelay()
	if err := a.gate(ctx, j.PrevBuild); err != nil {
		err := failed("previous build failed its gate too", err)
		if closeErr := a.closeGuardJournal(); closeErr != nil {
			return errors.Join(err, closeErr)
		}
		return err
	}
	if err := a.arm(plan); err != nil {
		a.ops.logf("system apply: arm previous plan: %v", err)
	}
	if err := a.writeResult(req, systemOutcomeRolledBack, reason); err != nil {
		return err
	}
	if err := a.closeGuardJournal(); err != nil {
		return err
	}
	return fmt.Errorf("system apply: %s rolled back: %s", j.Target, reason)
}

// restoreFiles is the files-only half shared by rollback and recovery:
// carlos.prev over carlos (keeping .prev), units_added disabled and
// removed, the previous unit set copied back (bringing units_removed back),
// sysusers, tmpfiles, daemon-reload, and `enable` of the previous plan so
// it comes up at the next boot. No restart, no start: what to do about the
// running edge is the caller's, and at boot the answer is nothing.
func (a *systemApplier) restoreFiles(ctx context.Context, j *systemJournal) (bootstrapPlan, error) {
	prev := systemPrevPath(a.optDir)
	if err := a.guardImage(prev); err != nil {
		return bootstrapPlan{}, err
	}
	if _, err := os.Stat(prev); err != nil {
		return bootstrapPlan{}, fmt.Errorf("no carlos.prev: %w", err)
	}
	// The same quiesce the install did: a root pass that is mid-flight
	// against the failed build must not run on across the swap back.
	if _, err := a.ops.systemctl(append([]string{"stop"}, systemQuiesceUnits...)...); err != nil {
		a.ops.logf("system apply: quiesce: %v (continuing)", err)
	}
	if err := copyFileDurable(prev, systemBinaryPath(a.optDir), 0o755); err != nil {
		return bootstrapPlan{}, err
	}
	// The unit set to put back is whatever the binary being restored ships,
	// so it comes from carlos.prev and never from the journal. The install
	// already staged it, and that staging is preferred: re-running a
	// bootstrap on a box that is mid-rollback is one more thing that can
	// fail, and it would wipe the good units before it tried.
	prevDir := filepath.Join(a.stagingDir(), "prev")
	plan, err := stagedPlan(prevDir)
	if err != nil {
		if plan, _, err = a.stagePlan(ctx, prev, prevDir); err != nil {
			return bootstrapPlan{}, fmt.Errorf("carlos.prev bootstrap: %w", err)
		}
	}
	if err := a.installUnits(ctx, prevDir, j.UnitsAdded); err != nil {
		return bootstrapPlan{}, err
	}
	if len(plan.Enabled) > 0 {
		if _, err := a.ops.systemctl(append([]string{"enable"}, plan.Enabled...)...); err != nil {
			return bootstrapPlan{}, err
		}
	}
	return plan, nil
}

// stagedPlan reads back what a stagePlan into dir left there: the plan the
// binary printed and the units it wrote. An empty unit directory or a
// missing plan.json means the staging is not there to be reused.
func stagedPlan(dir string) (bootstrapPlan, error) {
	entries, err := os.ReadDir(filepath.Join(dir, "etc", "systemd", "system"))
	if err != nil {
		return bootstrapPlan{}, err
	}
	if len(entries) == 0 {
		return bootstrapPlan{}, fmt.Errorf("no units staged in %s", dir)
	}
	var plan bootstrapPlan
	if err := readJSONFile(filepath.Join(dir, "plan.json"), &plan); err != nil {
		return bootstrapPlan{}, err
	}
	return plan, nil
}

// unitsMinus is have − drop, order preserved.
func unitsMinus(have, drop []string) []string {
	skip := map[string]bool{}
	for _, d := range drop {
		skip[d] = true
	}
	var out []string
	for _, h := range have {
		if !skip[h] {
			out = append(out, h)
		}
	}
	return out
}

// copyFileDurable is writeFileDurable for a file too large to hold in
// memory — the binary itself — and lands the same way.
func copyFileDurable(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	return writeDurable(dst, mode, func(w io.Writer) error {
		_, err := io.Copy(w, in)
		return err
	})
}

// recoverIfNeeded is step 0: an open journal means a previous run was cut
// off, and nothing else happens until the box is whole again. Before the
// gate → back, files only, restarting the edge only when the edge has
// already started this boot (at boot, systemd is about to start it and a
// restart from an ordering-before unit would deadlock). At gated → forward:
// that build proved itself, and undoing it would throw away a good apply.
// The journal is removed LAST, after the result is written and the restart
// issued, so a recovery that dies partway is recovered again.
//
// It reports whether it moved the box: a run that recovered has written the
// result it answers with, and does not then go on to apply a request.
func (a *systemApplier) recoverIfNeeded(ctx context.Context) (bool, error) {
	j, err := readSystemJournal(a.optDir)
	if err != nil || j == nil {
		return false, err
	}
	// The result belongs to the promote being recovered, which the journal
	// names in full. The request is used only when it is that same promote,
	// version and promoted_at both: a re-promote of the same version is a
	// new tuple, and recording this rollback against it would refuse the
	// operator's retry before it started.
	req, _ := a.readRequest()
	if req.Version != j.Target || !req.PromotedAt.Equal(j.promoted()) {
		req = systemRequest{Version: j.Target, PromotedAt: j.promoted()}
	}
	a.ops.logf("system apply: recovering an apply of %s interrupted at %s", j.Target, j.Phase)
	if j.Phase == systemPhaseBackingUp {
		// A legacy journal: this version no longer writes one for the
		// backup (see decidePrev), but a box killed mid-apply by the
		// version that did comes up running this one. Nothing on the box
		// had changed yet — only a half-written .prev copy can be left,
		// and it is not the file anything reads. The run carries on to the
		// request it was started for.
		os.Remove(systemPrevPath(a.optDir) + ".tmp")
		return false, a.closeGuardJournal()
	}
	// Forward from gated — but only while the build that passed the gate is
	// still the one on disk. A binary that has moved since means this is a
	// pre-gate state whatever the journal says.
	if j.Phase == systemPhaseGated {
		if got := a.onDiskBuild(ctx); got != j.Target {
			a.ops.logf("system apply: recovery: %s passed its gate but the binary on disk reports %q; rolling back instead", j.Target, got)
		} else {
			plan, _, err := a.stagePlan(ctx, systemBinaryPath(a.optDir), filepath.Join(a.stagingDir(), "new"))
			if err != nil {
				return false, fmt.Errorf("system apply: recovery: %w", err)
			}
			return true, a.finish(req, j.Target, plan)
		}
	}
	plan, err := a.restoreFiles(ctx, j)
	if err != nil {
		return false, fmt.Errorf("system apply: recovery: %w", err) // journal kept: the next run recovers again
	}
	if a.ops.edgeStartedThisBoot() {
		a.ops.systemctl("reset-failed", systemEdgeUnit)
		// --no-block: this can be running as the edge's own OnFailure=
		// handler, and a blocking restart of the unit that triggered it
		// would wait on the job that is waiting on this one.
		if _, err := a.ops.systemctl("restart", "--no-block", systemEdgeUnit); err != nil {
			return false, fmt.Errorf("system apply: recovery: restart: %w", err)
		}
		var armed []string
		for _, u := range plan.Enabled {
			if strings.HasSuffix(u, ".timer") || strings.HasSuffix(u, ".path") {
				armed = append(armed, u)
			}
		}
		if len(armed) > 0 {
			a.ops.systemctl(append([]string{"start"}, armed...)...)
		}
	}
	if err := a.writeResult(req, systemOutcomeRolledBack, "interrupted at "+j.Phase); err != nil {
		return false, err
	}
	return true, a.closeGuardJournal()
}

// record turns a refusal or deferral into result.json and a nil return.
func (a *systemApplier) record(req systemRequest, err error) error {
	outcome := systemOutcomeRefused
	if errors.Is(err, errSystemDeferred) {
		outcome = systemOutcomeDeferred
	}
	a.ops.logf("system apply: %s %s: %s: %v", a.channel, req.Version, outcome, err)
	return a.writeResult(req, outcome, err.Error())
}

func (a *systemApplier) writeResult(req systemRequest, outcome, reason string) error {
	return writeJSONDurable(a.file("result.json"), systemResult{
		Channel: a.channel, Version: req.Version, PromotedAt: req.PromotedAt,
		Outcome: outcome, Reason: reason, At: a.ops.now().UTC(),
	}, 0o644)
}

// readRequest is the one read under /data: a fixed path reached without
// following a single symlink, a regular file under 4 KiB, a version that
// passes validSystemVersion. Anything else is an error, and root acts on
// nothing.
func (a *systemApplier) readRequest() (systemRequest, error) {
	f, err := openBeneath(a.dataDir, "system", systemComponent, "requested.json")
	if err != nil {
		return systemRequest{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return systemRequest{}, err
	}
	// Regular-file only: a FIFO planted here is refused, having already been
	// opened non-blocking so the open itself could not park root.
	if !st.Mode().IsRegular() || st.Size() > systemMaxRequest {
		return systemRequest{}, fmt.Errorf("request: not a regular file under %d bytes", systemMaxRequest)
	}
	var req systemRequest
	if err := json.NewDecoder(io.LimitReader(f, systemMaxRequest)).Decode(&req); err != nil {
		return systemRequest{}, fmt.Errorf("request: %w", err)
	}
	if !validSystemVersion(req.Version) {
		return systemRequest{}, fmt.Errorf("request: version %q is not a version", req.Version)
	}
	if req.PromotedAt.IsZero() {
		return systemRequest{}, errors.New("request: promoted_at unset")
	}
	return req, nil
}

// verifyPointer fetches THIS box's channel pointer and verifies it with
// the release public key. The channel is root's own (host.env), never the
// request's. A store error is deferred, a bad pointer refused.
//
// This is where the store is opened and the pubkey parsed — a store the box
// cannot reach, or an unset CARLOS_RELEASE_PUBKEY, is deferred like any
// other "could not read the pointer", recorded in result.json where an
// operator sees it, rather than exiting before the run began.
func (a *systemApplier) verifyPointer(ctx context.Context) (*release.SystemPointer, error) {
	store, pub, err := a.openStore(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errSystemDeferred, err)
	}
	p, _, err := release.GetSystemPointer(ctx, store, pub, release.SystemComponentRouter, a.channel)
	switch {
	case err == nil:
		return p, nil
	case errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("%w: no %s pointer for this box's channel", errSystemRefused, a.channel)
	case errors.Is(err, release.ErrBadSystemPointer):
		return nil, fmt.Errorf("%w: %v", errSystemRefused, err)
	default:
		return nil, fmt.Errorf("%w: %v", errSystemDeferred, err)
	}
}

// onDiskBuild asks the installed binary what it is, with a deadline. Not
// version.Build: after an interrupted apply the two can differ.
func (a *systemApplier) onDiskBuild(ctx context.Context) string {
	out, err := a.guardRun(ctx, systemVersionWait, systemBinaryPath(a.optDir), "version")
	if err != nil {
		return ""
	}
	return carlosVersionOf(out)
}

// carlosVersionOf reads `carlos version` output — exactly "carlos <build>",
// nothing else. A build that merely starts with the expected version, or
// output with anything else on the line, yields "" and matches nothing.
func carlosVersionOf(out string) string {
	v, ok := strings.CutPrefix(strings.TrimSpace(out), "carlos ")
	if !ok {
		return ""
	}
	return v
}

// stageCandidate copies the agent's cache into staging/ (0700) as 0600,
// verifies the copy's sha against the pointer, makes it executable, and
// runs its `version`. Nothing under /data is read after the copy.
func (a *systemApplier) stageCandidate(ctx context.Context, p *release.SystemPointer, req systemRequest) (string, error) {
	art, ok := p.Current.Artifacts[a.platform]
	if !ok {
		return "", fmt.Errorf("pointer names no artifact for %s", a.platform)
	}
	os.RemoveAll(a.stagingDir())
	if err := os.MkdirAll(a.stagingDir(), 0o700); err != nil {
		return "", err
	}
	if err := os.Chmod(a.stagingDir(), 0o700); err != nil {
		return "", err
	}
	src, err := openBeneath(a.dataDir, systemCacheParts(req.Version)...)
	if err != nil {
		return "", fmt.Errorf("candidate: %w", err)
	}
	defer src.Close()
	// Regular-file only: a FIFO or device the sandboxed user planted at the
	// cache path is refused here, having already been opened non-blocking.
	if st, err := src.Stat(); err != nil || !st.Mode().IsRegular() {
		return "", errors.New("candidate: not a regular file")
	}
	staged := filepath.Join(a.stagingDir(), "carlos")
	dst, err := os.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(src, systemArtifactLimit+1))
	if cerr := dst.Close(); err == nil {
		err = cerr // a close that fails is a copy that did not land
	}
	if err != nil {
		return "", fmt.Errorf("candidate: copying into staging: %w", err)
	}
	if n > systemArtifactLimit {
		return "", fmt.Errorf("candidate: larger than %d bytes", systemArtifactLimit)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != art.SHA256 {
		return "", fmt.Errorf("candidate: sha256 %s does not match the signed %s", got, art.SHA256)
	}
	if err := os.Chmod(staged, 0o755); err != nil {
		return "", err
	}
	out, err := a.guardRun(ctx, systemVersionWait, staged, "version")
	if err != nil {
		return "", fmt.Errorf("candidate: running its version: %w", err)
	}
	if carlosVersionOf(out) != p.Current.Version {
		return "", fmt.Errorf("candidate reports %q, not %s", strings.TrimSpace(out), p.Current.Version)
	}
	return staged, nil
}
