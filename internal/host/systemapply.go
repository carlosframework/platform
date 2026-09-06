package host

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// The root half of the platform self-update (spec §6). Runs as root from
// carlos-system-update.service (or --recover from carlos-system-recover).
// Every box-changing step is journaled first; every run begins with
// recovery; root reads ONE file under /data and treats it as a hint.

const (
	systemEdgeUnit      = "carlos-edge"
	systemLockFile      = "lock"
	systemMaxRequest    = 4 << 10
	systemGateWait      = 20 * time.Second
	systemGateSoak      = 15 * time.Second
	systemVersionWait   = 30 * time.Second
	systemBootstrapWait = 120 * time.Second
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

type systemApplier struct {
	ops            sysOps
	store          release.Store
	pub            ed25519.PublicKey
	channel        string
	optDir         string
	dataDir        string
	etcDir         string // "/etc" in production; a temp dir in tests
	build          string // version.Build of THIS process
	platform       string // "<goos>-<goarch>"; the caller sets it from runtime
	gateWait, soak time.Duration
}

func (a *systemApplier) rootDir() string         { return systemRootDir(a.optDir) }
func (a *systemApplier) stagingDir() string      { return filepath.Join(a.rootDir(), "staging") }
func (a *systemApplier) lockPath() string        { return filepath.Join(a.rootDir(), systemLockFile) }
func (a *systemApplier) file(name string) string { return filepath.Join(a.rootDir(), name) }

// Run is the whole oneshot. It returns an error only for a failure the
// caller should exit non-zero on (an apply that rolled back, a rollback
// that failed, a broken box); refusals and no-ops are recorded in
// result.json and return nil.
func (a *systemApplier) Run(ctx context.Context, recover bool) error {
	if err := os.MkdirAll(a.rootDir(), 0o755); err != nil {
		return err
	}
	lock, err := os.OpenFile(a.lockPath(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if recover {
		if err := flockExclusive(lock); err != nil {
			return err
		}
	} else if err := flockExclusiveNonblock(lock); err != nil {
		if errors.Is(err, errSystemUnsupported) {
			a.ops.logf("system apply: %v", err)
			return err
		}
		a.ops.logf("system apply: another apply is running; leaving it to finish")
		return nil
	}
	defer os.RemoveAll(a.stagingDir())

	if err := a.recoverIfNeeded(ctx); err != nil {
		return err
	}
	if recover {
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
	staged, err := a.stageCandidate(ctx, p, req)
	if err != nil {
		return a.record(req, fmt.Errorf("%w: %v", errSystemRefused, err))
	}
	return a.install(ctx, req, p, staged)
}

// install is steps 6–12: decide .prev, stage both unit sets, then the
// box-changing dance — each step journaled before it happens, and any
// failure from the quiesce on going to the rollback of step 13.
func (a *systemApplier) install(ctx context.Context, req systemRequest, p *release.SystemPointer, staged string) error {
	target := p.Current.Version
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
	prevPlan, prevUnits, err := a.stagePlan(ctx, systemPrevPath(a.optDir), prevDir)
	if err != nil {
		return a.record(req, fmt.Errorf("%w: carlos.prev bootstrap: %v", errSystemRefused, err))
	}
	j := systemJournal{Phase: systemPhaseInstalling, Target: target, PrevBuild: a.prevBuild(ctx),
		UnitsAdded: unitsMinus(newUnits, prevUnits), UnitsRemoved: unitsMinus(prevUnits, newUnits), StartedAt: a.ops.now().UTC()}
	if err := a.journal(j); err != nil {
		return err
	}
	fail := func(step string, err error) error {
		return a.rollback(ctx, req, fmt.Sprintf("%s: %v", step, err), &j, prevPlan)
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
	a.removeJournal()
	return nil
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
func (a *systemApplier) decidePrev(ctx context.Context) (bool, error) {
	prev := systemPrevPath(a.optDir)
	_, prevErr := os.Stat(prev)
	applied, err := readSystemApplied(a.optDir)
	if err != nil {
		return false, err
	}
	disk := a.onDiskBuild(ctx)
	known := (applied != nil && applied.Version == disk && disk != "") || (applied == nil && prevErr != nil)
	if !known {
		return prevErr == nil, nil
	}
	if err := a.journal(systemJournal{Phase: systemPhaseBackingUp, Target: "", PrevBuild: disk, StartedAt: a.ops.now().UTC()}); err != nil {
		return false, err
	}
	if err := copyFileDurable(systemBinaryPath(a.optDir), prev, 0o755); err != nil {
		return false, err
	}
	a.removeJournal()
	return true, nil
}

func (a *systemApplier) prevBuild(ctx context.Context) string {
	out, err := a.ops.run(ctx, systemVersionWait, systemPrevPath(a.optDir), "version")
	if err != nil {
		return ""
	}
	return carlosVersionOf(out)
}

// stagePlan runs `<binary> bootstrap -root <dir> -plan-json` and returns
// that binary's arming plan and the unit files it staged.
func (a *systemApplier) stagePlan(ctx context.Context, binary, dir string) (bootstrapPlan, []string, error) {
	os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return bootstrapPlan{}, nil, err
	}
	out, err := a.ops.run(ctx, systemBootstrapWait, binary, "bootstrap", "-root", dir, "-plan-json")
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
	return plan, units, nil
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

// arm is systemctlPlan verbatim: enable all, start timers and paths, never
// a service — which is why apply can call it from inside itself.
func (a *systemApplier) arm(plan bootstrapPlan) error {
	for _, args := range systemctlPlan(plan.Enabled) {
		if _, err := a.ops.systemctl(args...); err != nil {
			return fmt.Errorf("systemctl %s: %w", strings.Join(args, " "), err)
		}
	}
	return nil
}

// rollback is step 13 (Task 8c). Until then it records the outcome the
// box is actually in and fails loudly rather than pretending.
func (a *systemApplier) rollback(ctx context.Context, req systemRequest, reason string, j *systemJournal, prevPlan bootstrapPlan) error {
	_ = a.writeResult(req, systemOutcomeRolledBack, reason)
	return errors.New("rollback not implemented: " + reason)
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

func (a *systemApplier) recoverIfNeeded(ctx context.Context) error {
	j, err := readSystemJournal(a.optDir)
	if err != nil || j == nil {
		return err
	}
	return fmt.Errorf("system apply: journal open at %s — recovery not implemented", j.Phase) // Task 8c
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
func (a *systemApplier) verifyPointer(ctx context.Context) (*release.SystemPointer, error) {
	p, _, err := release.GetSystemPointer(ctx, a.store, a.pub, release.SystemComponentRouter, a.channel)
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
	out, err := a.ops.run(ctx, systemVersionWait, systemBinaryPath(a.optDir), "version")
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
	out, err := a.ops.run(ctx, systemVersionWait, staged, "version")
	if err != nil {
		return "", fmt.Errorf("candidate: running its version: %w", err)
	}
	if carlosVersionOf(out) != p.Current.Version {
		return "", fmt.Errorf("candidate reports %q, not %s", strings.TrimSpace(out), p.Current.Version)
	}
	return staged, nil
}
