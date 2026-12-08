package activator

// The rootfs backend's reads of a staged build (rootfs apps Plan 3).

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
)

// ProcessReader is the one read of a rootfs build's declared processes
// (Plan 3 Task D), shared by the release (Group R) and the workers
// (Group W).
type ProcessReader interface {
	// Processes reads the root-written staged manifest of id for rt's
	// account and app [pf 1.9], with root's own check
	// (instancectl/rootfs.go resolveRootfsLaunch): the manifest beside the
	// image id names, a rootfs manifest, naming an image for this box's
	// platform whose digest is id's. An absent sibling is a refusal, never
	// "no processes", and an id that is not whole refuses before any read
	// [Astra R1 3]. Every refusal is marked refuseRootfs.
	Processes(rt registry.Route, id release.StagedIdentity) (map[string]release.Process, error)
}

var (
	_ ProcessReader = (*ExecBackend)(nil)
	_ ProcessReader = (*SplitBackend)(nil)
)

// rootfsBoxPlatform is release.BoxPlatform, the platform whose image a
// rootfs manifest must name for this box, as root's boxPlatform is; a var
// so a test box on another platform reads an arm64 manifest.
var rootfsBoxPlatform = release.BoxPlatform

// errNoStagedManifest is a staged image with no manifest sibling: its
// processes are unknown, never none.
var errNoStagedManifest = errors.New("activator: the staged image has no manifest beside it")

// Processes implements ProcessReader.
func (b *ExecBackend) Processes(rt registry.Route, id release.StagedIdentity) (map[string]release.Process, error) {
	if id.Version == "" || id.StagedPath == "" || id.Digest == "" {
		return nil, refuseRootfs(fmt.Errorf("%s: %w (build %q, path %q, digest %q)", rt.Host, errPartialStagedIdentity, id.Version, id.StagedPath, id.Digest))
	}
	acct := release.RouteAccount(rt)
	// The manifest is the sibling of the version's own path, and root
	// starts an image only from that path: an identity naming any other
	// path has no manifest of its own here.
	if want := release.VersionPath(b.OptDir, acct, id.Version, rt.App); id.StagedPath != want {
		return nil, refuseRootfs(fmt.Errorf("%s: build %s is staged at %s, not at its version's path %s", rt.Host, id.Version, id.StagedPath, want))
	}
	m, err := release.ReadStagedManifest(b.OptDir, acct, id.Version, rt.App)
	if err != nil {
		return nil, refuseRootfs(fmt.Errorf("%s: build %s: %w", rt.Host, id.Version, err))
	}
	if m == nil {
		return nil, refuseRootfs(fmt.Errorf("%s: build %s: %w", rt.Host, id.Version, errNoStagedManifest))
	}
	if !m.IsRootfs() {
		return nil, refuseRootfs(fmt.Errorf("%s: build %s: the staged manifest is a %s release, not a rootfs one", rt.Host, id.Version, m.Kind))
	}
	art, ok := m.BoxArtifact(rootfsBoxPlatform())
	if !ok {
		return nil, refuseRootfs(fmt.Errorf("%s: build %s: the staged manifest names no image for this box's platform", rt.Host, id.Version))
	}
	if !strings.EqualFold(art.SHA256, id.Digest) {
		return nil, refuseRootfs(fmt.Errorf("%s: build %s: the staged manifest names digest %s, the image is %s", rt.Host, id.Version, art.SHA256, id.Digest))
	}
	if m.Processes == nil {
		return nil, refuseRootfs(fmt.Errorf("%s: build %s: the staged manifest declares no processes", rt.Host, id.Version))
	}
	return m.Processes, nil
}

// declaredProcesses is g's declared processes through the Service's
// backend, refused when g names no whole staged build or the backend
// cannot read them.
func (a *Service) declaredProcesses(rt registry.Route, g Gen) (map[string]release.Process, error) {
	id, err := stagedIdentityOf(g)
	if err != nil {
		return nil, refuseRootfs(err)
	}
	r, ok := a.backend.(ProcessReader)
	if !ok {
		return nil, refuseRootfs(fmt.Errorf("%s: %w", rt.Host, errNoRootfsControl))
	}
	return r.Processes(rt, id)
}

// ReleaseBackend is the backend half of a rootfs build's release process
// (Group R): the environment it launches with and its start in the rootfs
// cmd unit. ExecBackend has it; SplitBackend forwards it for an exec row.
type ReleaseBackend interface {
	// ReleaseEnv is the environment a release of rt launches with [pf
	// R1.3]: the run role's admin token, instance key and file environment
	// (minted if absent, as a web start mints them), the replica key gate,
	// then rootfsReleaseVars. File I/O: never under a.mu.
	ReleaseEnv(ctx context.Context, rt registry.Route) (map[string]string, error)
	// StartRelease starts id's release process in the rootfs cmd unit (see
	// startRootfsCmd), its output written to out a line at a time. It may
	// return a unit together with an error: the start may have begun, and
	// the unit must still be stopped and settled. A refusal before root ran
	// anything returns no unit and an error marked refuseRootfs or
	// launchRefused.
	StartRelease(ctx context.Context, rt registry.Route, id release.StagedIdentity, env map[string]string, out io.Writer) (CmdUnit, error)
}

var (
	_ ReleaseBackend = (*ExecBackend)(nil)
	_ ReleaseBackend = (*SplitBackend)(nil)
)

// stagedImageOf is id as root's rootfs verbs name an image, beside
// stagedExeOf: the staged path, version and digest, with the declared
// process root runs from it, or an operator's argv (process "").
func stagedImageOf(id release.StagedIdentity, process string, argv []string) instancectl.StagedImage {
	return instancectl.StagedImage{Path: id.StagedPath, Version: id.Version, Digest: id.Digest, Process: process, Argv: argv}
}

// ReleaseEnv implements ReleaseBackend [pf R1.3]. It takes the three
// steps a web start's prepare takes for the run role (prepare.go), so a
// first boot's release has the admin token and the instance key, and the
// web start after it finds the same ones; then the replica gate a cmd
// start asks; then the release's composition over the file environment.
// The environment is never logged.
func (b *ExecBackend) ReleaseEnv(ctx context.Context, rt registry.Route) (map[string]string, error) {
	if !rt.Rootfs() {
		return nil, refuseRootfs(fmt.Errorf("%s: a release command runs only on a rootfs instance", rt.Host))
	}
	// Nothing is minted on a row that is not nested: a fenced or
	// conflicting row's paths name the box's flat directory, which may be
	// a host mid-migration (ensureInstanceKeyAt).
	p := b.pathsFor(rt)
	switch p.layout {
	case LayoutNested:
	case LayoutFenced, LayoutConflict:
		return nil, refuseRootfs(fmt.Errorf("%s: refusing a release command: %s", rt.Host, p.reason))
	default:
		return nil, refuseRootfs(fmt.Errorf("%s: %s", rt.Host, rootfsNotNestedText))
	}
	if err := os.MkdirAll(p.dataDir, 0o700); err != nil {
		return nil, err
	}
	hctx, cancel := context.WithTimeout(ctx, haSecretsBudget)
	defer cancel()
	if err := b.ensureAdminTokenFor(hctx, rt, p); err != nil {
		return nil, fmt.Errorf("admin token for %s: %w", rt.Host, err)
	}
	if _, err := b.ensureInstanceKeyFor(hctx, rt, p); err != nil {
		return nil, fmt.Errorf("instance key for %s: %w", rt.Host, err)
	}
	env, layer, err := b.launchEnvLayer(hctx, rt)
	if err != nil {
		return nil, err
	}
	if err := b.replicaKeyGate(rt, env, layer, false); err != nil {
		return nil, err
	}
	return b.rootfsReleaseVars(rt, env, p.dbPath), nil
}

// releaseConfigGate is the optional backend half of R20 (#511 drill 1):
// whether a stateless release of rt must wait for its config file.
type releaseConfigGate interface {
	releaseConfigWait(ctx context.Context, rt registry.Route) error
}

// errReleaseConfigWait is a stateless release, or launch (round 1, Fable
// I1), that waits for its instance's config file (#511 drill 1, R20): the configuration renders an
// environment and this box has not written it yet, so a release now would
// run without it. Nothing ran and no attempt began. It is a refusal
// (ErrFenced to every classifier), never the build's failure; an always-on
// copy asks again after releaseConfigPace (residentOwnerWait).
type releaseConfigWait struct{ err error }

// copy SR-4-C84
func (e *releaseConfigWait) Error() string {
	text := "this copy waits until the instance's configuration is written on this box. nothing ran yet"
	if e.err != nil {
		text += ": " + e.err.Error()
	}
	return text
}
func (e *releaseConfigWait) Unwrap() error        { return e.err }
func (e *releaseConfigWait) Is(target error) bool { return target == ErrFenced }

// releaseConfigPace is how long an always-on copy waits before it asks
// again: a few config sync ticks, so the wait costs few bucket reads.
const releaseConfigPace = 5 * time.Second

// releaseConfigWait implements releaseConfigGate. A rootfs row whose
// config file is present goes on with no read. Otherwise the instance
// directory is made, as the release's own environment read makes it, so
// config sync's next tick writes the file (it skips a row whose directory
// is not made yet), and the bucket is asked whether the configuration
// renders anything: if it does, the release waits; if it renders nothing,
// there is no file to wait for. A configuration that cannot be read waits.
func (b *ExecBackend) releaseConfigWait(ctx context.Context, rt registry.Route) error {
	if !rt.Rootfs() || b.ConfiguredEnv == nil {
		return nil
	}
	p := b.pathsFor(rt)
	if p.layout != LayoutNested {
		return nil // ReleaseEnv refuses it with its own reason
	}
	if fi, err := os.Lstat(p.configEnv); err == nil && fi.Mode().IsRegular() {
		return nil
	}
	if err := os.MkdirAll(p.dataDir, 0o700); err != nil {
		return err
	}
	expected, err := b.ConfiguredEnv(ctx, rt)
	switch {
	case err != nil:
		return &releaseConfigWait{err: err}
	case expected:
		return &releaseConfigWait{}
	}
	return nil
}

// StartRelease implements ReleaseBackend: startRootfsCmd naming id's
// release process in the cmd unit, both streams written into out through
// one capped line writer (releaseOutput) [pf R1.5].
func (b *ExecBackend) StartRelease(ctx context.Context, rt registry.Route, id release.StagedIdentity, env map[string]string, out io.Writer) (CmdUnit, error) {
	ctx = b.admissionContext(ctx, rt)
	o := newReleaseOutput(rt.Host, out, runs.MaxOutputBytes)
	return b.startRootfsCmd(ctx, rt, instancectl.RoleCmd, id, rootfsCmdLaunch{Process: release.ProcessRelease}, env, oneShotSinks{Stdout: o.stream(), Stderr: o.stream()})
}

// rootfsCmdLaunch is what a rootfs one-shot unit runs from its image: a
// declared process (release.ProcessRelease for Group R, release.
// ProcessConsole for a console session), or an operator's command (carlos
// run, run -it). Exactly one of the two is set.
type rootfsCmdLaunch struct {
	// Process is a declared process of the image, "" for an argv.
	Process string
	// Argv is the operator's command, found on the image's PATH; nil for a
	// process.
	Argv []string
}

// processName is the launch file's name for what l runs: its process, or
// "cmd" for an operator's command, in either role.
func (l rootfsCmdLaunch) processName() string {
	if l.Process != "" {
		return l.Process
	}
	return string(instancectl.RoleCmd)
}

// oneShotSinks is where a rootfs one-shot's I/O goes: a run's or a
// release's two streams (the cmd role), or a session's terminal (the tty
// role, TTY set).
type oneShotSinks struct {
	Stdout, Stderr io.Writer
	TTY            *TTYSpec
}

// startRootfsCmd starts l, a declared process of id or an operator's
// command, in rt's rootfs one-shot unit of role, cmd or tty [pf R0.1,
// R1.4; Plan 6 Task 8, PF-1], in this order: every rootfs gate; a whole
// identity, exactly one of l's two fields, a role that is a one-shot's
// whose I/O matches sinks (a terminal for tty alone), and a control
// channel with a rootfs half, and with the session verbs for tty
// (ErrNoTTY); the instance's directories; the two stream listeners the
// cmd unit writes stdout and stderr to, or the session's pty and the
// handoff socket the tty unit's stdin connects to; a schema-2 launch file
// for role with env alone (rootfsLaunchEnv, never the agent's own
// environment), naming l's process or "cmd", never an argv; the caller's
// exec gate, the last thing before root is asked; then CmdRootfs or
// TTYRootfs at the row's tier naming the image with l's process or argv.
// Root's answers given before systemctl start are refusals (marked, no
// unit): nothing of the build ran. Any other error after the POST hands
// back a unit with the error, since the unit may be running and must
// still be stopped and settled. The binary path (StartCmd's binary arm)
// is a separate function and stays as it is (INV-6).
func (b *ExecBackend) startRootfsCmd(ctx context.Context, rt registry.Route, role instancectl.Role, id release.StagedIdentity, l rootfsCmdLaunch, env map[string]string, sinks oneShotSinks) (CmdUnit, error) {
	if err := b.sandboxLaunch(rt, string(role), 0, true); err != nil {
		return nil, err
	}
	if !rt.Rootfs() {
		return nil, refuseRootfs(fmt.Errorf("%s: a rootfs command runs only on a rootfs instance", rt.Host))
	}
	if (l.Process == "") == (len(l.Argv) == 0) {
		return nil, refuseRootfs(fmt.Errorf("%s: a rootfs command names a declared process or an argv, exactly one", rt.Host))
	}
	if !instancectl.OneShot(role) || (role == instancectl.RoleTTY) != (sinks.TTY != nil) {
		return nil, refuseRootfs(fmt.Errorf("%s: role %s with a terminal %t is no rootfs one-shot", rt.Host, role, sinks.TTY != nil))
	}
	process := l.processName()
	if err := b.rootfsGates(ctx, rt); err != nil {
		return nil, err
	}
	if id.Version == "" || id.StagedPath == "" || id.Digest == "" {
		return nil, refuseRootfs(fmt.Errorf("%s: %w (build %q, path %q, digest %q)", rt.Host, errPartialStagedIdentity, id.Version, id.StagedPath, id.Digest))
	}
	rc, err := b.rootfsControl()
	if err != nil {
		return nil, refuseRootfs(fmt.Errorf("%s: %w", rt.Host, err))
	}
	var tc TTYControl
	if role == instancectl.RoleTTY {
		if tc, err = b.ttyControl(); err != nil {
			return nil, refuseRootfs(fmt.Errorf("%s: %w", rt.Host, err))
		}
	}
	p, _, _, _, err := b.prepare(rt, role)
	if err != nil {
		return nil, err
	}
	ios, err := b.listenOneShot(rt.Host, role, sinks.Stdout, sinks.Stderr, sinks.TTY)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (CmdUnit, error) {
		ios.close()
		return nil, err
	}
	if err := b.writeRootfsLaunchFor(p, role, 0, rt.Host, process, rootfsLaunchEnv(env)); err != nil {
		return fail(err)
	}
	// The caller's exec gate (withExecGate), right before root is asked;
	// runExecGate also writes ctx's pending wake record between two asks
	// of the gate (runPendingRecord). A refusal is launchRefused: no /cmd
	// or /tty is sent.
	if err := runExecGate(ctx); err != nil {
		return fail(err)
	}
	unit := instancectl.RootfsUnitName(role, rt.Host)
	memMax := b.tier(rt).MemoryMax
	img := stagedImageOf(id, l.Process, l.Argv)
	var inv instancectl.StartResponse
	if tc != nil {
		inv, err = tc.TTYRootfs(ctx, rt.Host, memMax, img)
	} else {
		inv, err = rc.CmdRootfs(ctx, rt.Host, memMax, img)
	}
	if err == nil {
		err = instancectl.ValidateStartIdentity(inv, b.SandboxEffective, rt.Host, role, 0, true, "")
	}
	if errors.Is(err, instancectl.ErrStagedImage) || errors.Is(err, instancectl.ErrStartRefused) {
		// Answered before systemctl start: a refusal, never the build's
		// failure (INV-4).
		return fail(refuseRootfs(fmt.Errorf("%s: start %s: %w", rt.Host, process, err)))
	}
	if err != nil {
		// The request may have reached systemd before it failed, so the
		// unit may be running: a unit with no invocation still stops the
		// host's rootfs unit of role and waits for its cgroup.
		log.Printf("activator: %s: start of %s (%s of build %s) failed, it may have begun: %v", rt.Host, unit, process, id.Version, err)
		return &cmdUnit{b: b, rt: rt, role: role, io: ios}, fmt.Errorf("%s: start %s: %w", rt.Host, process, err)
	}
	log.Printf("activator: %s: started %s (%s of build %s) memory.max=%d", rt.Host, unit, process, id.Version, memMax)
	return &cmdUnit{b: b, rt: rt, role: role, inv: inv.InvocationID, unit: inv.Unit, io: ios}, nil
}

// startRootfsRun is StartCmd's rootfs arm, for a run (carlos run on a
// rootfs row, rootfs apps Plan 6 Task 7a) and a session (carlos console,
// run -it; Task 8), after StartCmd's layout, run-directory or session
// shape checks: the serving generation's image is required (spec.serving,
// which RunCmd sets from the generation it admitted the command against),
// whole, or the command is refused with nothing laid out (errNoCmdExe, or
// errPartialStagedIdentity, both marked); the environment that generation
// launched with is required (errNoGenEnv), and the replica gate is asked
// as for a binary run; then startRootfsCmd runs, in the cmd unit with the
// run's two streams, spec.Args exactly as given, with no live-link prefix
// (the image's PATH finds its first word), with rootfsCmdVars over that
// environment; or, in the tty unit on the session's pty, spec.Process (the
// console) or spec.Args, with rootfsTTYVars. No egress step: #328 checks
// in root's rootfs start.
func (b *ExecBackend) startRootfsRun(ctx context.Context, rt registry.Route, spec CmdSpec) (CmdUnit, error) {
	x := spec.serving
	if x == nil {
		return nil, refuseRootfs(fmt.Errorf("%s: %w", rt.Host, errNoCmdExe))
	}
	id := release.StagedIdentity{Version: x.Version, StagedPath: x.Path, Digest: x.Digest}
	if id.Version == "" || id.StagedPath == "" || id.Digest == "" {
		return nil, refuseRootfs(fmt.Errorf("%s: %w (build %q, path %q, digest %q)", rt.Host, errPartialStagedIdentity, id.Version, id.StagedPath, id.Digest))
	}
	if spec.genEnv == nil {
		return nil, fmt.Errorf("%s: %w", rt.Host, errNoGenEnv)
	}
	// As a binary run's (StartCmd): on a replica the command starts only
	// with its home's key, checked before anything is laid out.
	if err := b.replicaKeyGate(rt, spec.genEnv, spec.genKeyLayer, false); err != nil {
		return nil, err
	}
	dbPath := b.pathsFor(rt).dbPath
	if spec.TTY != nil {
		env := b.rootfsTTYVars(rt, spec.genEnv, dbPath, spec.RunID, spec.TTY.Term)
		return b.startRootfsCmd(ctx, rt, instancectl.RoleTTY, id, rootfsCmdLaunch{Process: spec.Process, Argv: spec.Args}, env, oneShotSinks{TTY: spec.TTY})
	}
	env := b.rootfsCmdVars(rt, spec.genEnv, dbPath, spec.RunID, spec.RunDir)
	return b.startRootfsCmd(ctx, rt, instancectl.RoleCmd, id, rootfsCmdLaunch{Argv: spec.Args}, env, oneShotSinks{Stdout: spec.Stdout, Stderr: spec.Stderr})
}

// oneShotKiller is the lease's kill of a rootfs one-shot unit (rootfs apps
// Plan 6 Task 7a, Call A1; C7): the unit of role (cmd, or tty) killed
// outright by root and proven gone, the moment the instance's lease is
// lost. ExecBackend has it; SplitBackend forwards it.
type oneShotKiller interface {
	KillOneShot(ctx context.Context, rt registry.Route, role instancectl.Role) error
}

var (
	_ oneShotKiller = (*ExecBackend)(nil)
	_ oneShotKiller = (*SplitBackend)(nil)
)

// oneShotKillControlBound is how long KillOneShot waits for root's kill
// (StopRootfs with kill) whatever its caller's context says:
// DeadlineControl. A var so a test can shrink it (fix round 2: the bound a
// lease stop's count is held for).
var oneShotKillControlBound = instancectl.DeadlineControl

// errOneShotKillBinary: a binary row holds no resident lease and its
// commands are not killed at a loss (its stop's own settle decides).
var errOneShotKillBinary = errors.New("activator: a binary row's command has no lease kill")

// KillOneShot implements oneShotKiller, for a rootfs row only: root kills
// the rootfs unit of role outright (StopRootfs with kill: SIGKILL, stop,
// its cgroup proven empty, then its files), on oneShotKillControlBound
// (DeadlineControl, 30 s), then the agent reads that unit's cgroup until
// it is empty or roleEmptyBound (20 s) passes. Neither bound is the
// caller's to cut short or to lengthen: a control service that hangs, or a
// cgroup that never empties, still returns within them. nil is the proof.
func (b *ExecBackend) KillOneShot(ctx context.Context, rt registry.Route, role instancectl.Role) error {
	if !rt.Rootfs() {
		return fmt.Errorf("%s: %w", rt.Host, errOneShotKillBinary)
	}
	if !instancectl.OneShot(role) {
		return fmt.Errorf("%s: role %s is not a one-shot unit", rt.Host, role)
	}
	rc, err := b.rootfsControl()
	if err != nil {
		return fmt.Errorf("%s: %w", rt.Host, err)
	}
	unit := instancectl.RootfsUnitName(role, rt.Host)
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), oneShotKillControlBound)
	err = rc.StopRootfs(sctx, rt.Host, role, 0, "", true)
	cancel()
	if err != nil {
		log.Printf("activator: %s: kill %s: %v", rt.Host, unit, err)
		return fmt.Errorf("%s: kill %s: %w", rt.Host, unit, err)
	}
	wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), roleEmptyBound)
	defer wcancel()
	if err := b.waitRoleCgroupEmpty(wctx, rt, role); err != nil {
		log.Printf("activator: %s: %s after its kill: %v", rt.Host, unit, err)
		return fmt.Errorf("%s: %s after its kill: %w", rt.Host, unit, err)
	}
	return nil
}

// releaseOutput is where both streams of a release command go [pf R1.5]:
// one sink for both, guarded by a mutex (each stream's copy runs in its own
// goroutine), fed whole lines by a line splitter per stream so the two
// never interleave inside a line, and capped at max bytes, after which the
// rest is dropped with one diagnostic in the journal. A nil out discards.
type releaseOutput struct {
	host string
	max  int64

	mu     sync.Mutex
	out    io.Writer
	n      int64
	capped bool
}

func newReleaseOutput(host string, out io.Writer, max int64) *releaseOutput {
	return &releaseOutput{host: host, max: max, out: out}
}

// stream is one stream's writer into o: its own line splitter, at most
// execLogLineMax bytes a line as the app log's tee cuts them.
func (o *releaseOutput) stream() io.Writer {
	return &releaseStream{lines: applog.NewLineWriter(execLogLineMax, o.line)}
}

// line writes one whole line to out, while the total stays within max.
func (o *releaseOutput) line(s string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.out == nil || o.capped {
		return
	}
	if o.n+int64(len(s)) > o.max {
		o.capped = true
		log.Printf("activator: %s: the release command's output passed %d bytes; the rest is not in the app log", o.host, o.max)
		return
	}
	o.n += int64(len(s))
	_, _ = o.out.Write([]byte(s))
}

// releaseStream is one stream's line splitter. endStream (cmdStream's
// hook at the stream's end) writes a last line that had no newline.
type releaseStream struct{ lines *applog.LineWriter }

func (s *releaseStream) Write(p []byte) (int, error) { return s.lines.Write(p) }
func (s *releaseStream) endStream()                  { _ = s.lines.Close() }

// lineEmitter is a writer handing each Write to emit as one line, for a
// releaseOutput's out; a nil emit discards.
type lineEmitter func(string)

func (e lineEmitter) Write(p []byte) (int, error) {
	if e != nil {
		e(string(p))
	}
	return len(p), nil
}

// RootfsWorkerBackend is the agent's half of a rootfs worker (Group W,
// W1). The control verbs are Plan 2's RootfsControl (StartRootfsWorker,
// StopRootfs). ExecBackend has it; SplitBackend forwards it for an exec
// row.
type RootfsWorkerBackend interface {
	// LaunchRootfsWorker starts worker name of generation g, whose web
	// handle is web, and returns once root has started its unit. A refusal
	// before root started anything returns no handle and an error marked
	// refuseRootfs or launchRefused; any other error may come with a
	// handle whose unit may run, which the caller proves gone
	// (RootfsWorkerGone).
	LaunchRootfsWorker(ctx context.Context, rt registry.Route, name string, g Gen, web Proc) (Proc, error)
	// RootfsWorkerGone stops the worker unit (kill=false) and proves its
	// cgroup empty. nil is the proof.
	RootfsWorkerGone(ctx context.Context, rt registry.Route, name string) error
}

var (
	_ RootfsWorkerBackend = (*ExecBackend)(nil)
	_ RootfsWorkerBackend = (*SplitBackend)(nil)
)

// LaunchRootfsWorker implements RootfsWorkerBackend, in spawnRootfs's
// shape: a rootfs row and a worker name; web's launch environment (a web
// handle that kept none is refused, nothing prepared); every rootfs gate;
// a control channel with a rootfs half; g's whole staged identity, its
// image checked against its digest and named as rootfsImage names it
// (RFS-2-C07 included) with the worker as its process; the worker's
// directories, records and log listener (prepareWorker); its launch file,
// the composed environment alone (rootfsWorkerVars through
// rootfsLaunchEnv); the caller's exec gate, the last thing before root is
// asked; then StartRootfsWorker at g's memory.max, or for a worker with a
// process size on a root that starts worker slices (workerSizingFor)
// StartRootfsWorkerSized with that size, the worker's memoryVar being its
// own limit. Root's answers given before systemctl start are refusals: the
// launch file goes and the listener closes, unless the worker's own slice
// holds something (workerSliceHeld). Any other failure, no invocation, or
// a slice other than the one asked for may have started the unit: a handle
// comes back with the error and the files stay, for the caller's
// RootfsWorkerGone.
func (b *ExecBackend) LaunchRootfsWorker(ctx context.Context, rt registry.Route, name string, g Gen, web Proc) (Proc, error) {
	if err := b.sandboxLaunch(rt, "worker", 0, true); err != nil {
		return nil, err
	}
	ctx = b.admissionContext(ctx, rt)
	if !rt.Rootfs() {
		return nil, refuseRootfs(fmt.Errorf("%s: a worker runs only on a rootfs instance", rt.Host))
	}
	if !release.ValidWorkerName(name) {
		return nil, refuseRootfs(fmt.Errorf("%s: %q is not a worker name", rt.Host, name))
	}
	var genEnv map[string]string
	if le, ok := web.(launchEnvProc); ok {
		genEnv = le.LaunchEnv()
	}
	if genEnv == nil {
		return nil, refuseRootfs(fmt.Errorf("%s: worker %s: its web generation kept no launch environment", rt.Host, name))
	}
	haveControl := false
	if up, ok := web.(*unitProc); ok && up.ctl != nil {
		haveControl = true
	}
	if err := b.rootfsGates(ctx, rt); err != nil {
		return nil, err
	}
	rc, err := b.rootfsControl()
	if err != nil {
		return nil, refuseRootfs(fmt.Errorf("%s: %w", rt.Host, err))
	}
	id, err := stagedIdentityOf(g)
	if err != nil {
		return nil, refuseRootfs(fmt.Errorf("%s: worker %s: %w", rt.Host, name, err))
	}
	if err := release.VerifyStaged(id); err != nil {
		return nil, fmt.Errorf("%s: worker %s not started on %s: %w", rt.Host, name, id.Version, err)
	}
	img, err := b.rootfsImage(rt, id)
	if err != nil {
		return nil, err
	}
	img.Process = name
	p, logs, err := b.prepareWorker(rt, name)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (Proc, error) {
		_ = os.Remove(filepath.Join(p.dataDir, instancectl.WorkerLaunchFileName(name)))
		logs.Close()
		return nil, err
	}
	// The worker's process size (#1743): its own slice at its own size
	// when the row names one and root can do it, else the shared shape.
	// Root is asked for the capability only when a size is named.
	sizing, err := b.workerSizingFor(ctx, rt, name)
	if err != nil {
		return fail(refuseRootfs(err))
	}
	vars := b.rootfsWorkerVars(rt, g, p.dbPath, genEnv, haveControl)
	if sizing.capped {
		vars = b.rootfsCappedWorkerVars(rt, g, p.dbPath, genEnv, haveControl, sizing.size.Limit.MemoryMax)
	}
	if err := b.writeRootfsWorkerLaunch(p, rt.Host, name, rootfsLaunchEnv(vars)); err != nil {
		return fail(err)
	}
	// The caller's exec gate, right before root is asked: a refusal starts
	// nothing.
	if err := runExecGate(ctx); err != nil {
		return fail(err)
	}
	unit := rootfsUnitFor(rt, instancectl.RoleWorker, 0, name)
	var inv instancectl.StartResponse
	if sizing.capped {
		inv, err = sizing.wc.StartRootfsWorkerSized(ctx, rt.Host, name, g.Tier.MemoryMax, sizing.size.Limit.MemoryMax, img)
	} else {
		inv, err = rc.StartRootfsWorker(ctx, rt.Host, name, g.Tier.MemoryMax, img)
	}
	if err == nil {
		err = instancectl.ValidateStartIdentity(inv, b.SandboxEffective, rt.Host, instancectl.RoleWorker, 0, true, name)
	}
	if err == nil {
		// The slice root started it in is the one this start asked for,
		// checked here so that any other takes the uncertain path below
		// with a handle that keeps the listener.
		err = workerStartSlice(rt.Host, name, inv.Slice, sizing.capped)
	}
	if errors.Is(err, instancectl.ErrStagedImage) || errors.Is(err, instancectl.ErrStartRefused) {
		if held := b.workerSliceHeld(rt, name); held != nil {
			// Refused before systemctl start, but not over nothing: the
			// worker's own slice holds something (a capped start asked
			// again after a lost answer, or a worker of the name this
			// launch did not start). It may run, so its files and its
			// listener stay with a handle the caller proves gone by name.
			log.Printf("activator: %s: start of %s (worker %s of build %s) was refused: %v; stopping the worker before it starts again: %v", rt.Host, unit, name, id.Version, held, err) // PZ-R29
			return &uncertainWorkerProc{b: b, rt: rt, name: name, logs: logs}, markStartUncertain(fmt.Errorf("%s: start %s: %w; %v", rt.Host, unit, err, held))
		}
		// Answered before systemctl start: nothing of the build ran
		// (INV-4).
		return fail(refuseRootfs(fmt.Errorf("%s: start %s: %w", rt.Host, unit, err)))
	}
	if err != nil || inv.InvocationID == "" {
		if err == nil {
			err = exitedUnobserved{unit: unit}
		}
		// The request may have reached systemd: the unit may run, so its
		// files and listener stay with a handle the caller proves gone.
		log.Printf("activator: %s: start of %s (worker %s of build %s) failed, it may have begun: %v", rt.Host, unit, name, id.Version, err)
		up, perr := b.newRootfsWorkerProc(rt, name, p, inv, logs)
		if perr != nil {
			return &uncertainWorkerProc{b: b, rt: rt, name: name, logs: logs}, markStartUncertain(fmt.Errorf("%s: start %s: %w; %v", rt.Host, unit, err, perr))
		}
		return up, markStartUncertain(fmt.Errorf("%s: start %s: %w", rt.Host, unit, err))
	}
	if sizing.capped {
		log.Printf("activator: %s: started %s (worker %s of build %s) in its own slice at %s, memory.max=%d", rt.Host, unit, name, id.Version, sizing.size.Name, sizing.size.Limit.MemoryMax) // PZ-R30
	} else {
		log.Printf("activator: %s: started %s (worker %s of build %s) memory.max=%d", rt.Host, unit, name, id.Version, g.Tier.MemoryMax)
	}
	up, err := b.newRootfsWorkerProc(rt, name, p, inv, logs)
	if err != nil {
		// The unit runs and nothing observes it: the handle keeps the
		// listener until the caller has proven the worker gone.
		return &uncertainWorkerProc{b: b, rt: rt, name: name, logs: logs}, markStartUncertain(err)
	}
	return up, nil
}

// RootfsWorkerGone implements RootfsWorkerBackend: root stops the worker
// unit (kill=false: root kills only a generation) on DeadlineControl, then
// the agent reads the unit's cgroup (unitEvents) until it is empty or
// roleEmptyBound passes. Neither bound is the caller's: a cancelled caller
// still gets its answer. Every StopRootfs error is unproven (root's
// ErrGenUnproven for a stop it could not prove or a start or removal in
// flight, a 502, a transport failure), and so is a group still populated.
// Only nil from both is the proof, and only a caller holding it removes
// the worker's files (removeRootfsWorkerFiles).
func (b *ExecBackend) RootfsWorkerGone(ctx context.Context, rt registry.Route, name string) error {
	if !rt.Rootfs() {
		return refuseRootfs(fmt.Errorf("%s: a worker runs only on a rootfs instance", rt.Host))
	}
	unit := rootfsUnitFor(rt, instancectl.RoleWorker, 0, name)
	if unit == "" {
		return fmt.Errorf("%s: %q is not a worker name", rt.Host, name)
	}
	rc, err := b.rootfsControl()
	if err != nil {
		return fmt.Errorf("%s: %w", rt.Host, err)
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), instancectl.DeadlineControl)
	err = rc.StopRootfs(sctx, rt.Host, instancectl.RoleWorker, 0, name, false)
	cancel()
	if err != nil {
		log.Printf("activator: %s: stop %s: %v", rt.Host, unit, err)
		return fmt.Errorf("%s: stop %s: %w", rt.Host, unit, err)
	}
	wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), roleEmptyBound)
	defer wcancel()
	if err := b.waitUnitCgroupEmpty(wctx, rt, unit); err != nil {
		log.Printf("activator: %s: %s after its stop: %v", rt.Host, unit, err)
		return fmt.Errorf("%s: %s after its stop: %w", rt.Host, unit, err)
	}
	return nil
}

// removeRootfsWorkerFiles removes what the agent wrote for the named
// worker: its launch file in the instance directory and every exit record
// of it in the run directory, with os.Remove (which never follows the
// final component). Another worker's and every generation's files stay.
// It is called only by a caller holding RootfsWorkerGone's nil (INV-2).
func (b *ExecBackend) removeRootfsWorkerFiles(rt registry.Route, name string) {
	p := b.pathsFor(rt)
	if !rt.Rootfs() || p.layout != LayoutNested || !release.ValidWorkerName(name) {
		return
	}
	_ = os.Remove(filepath.Join(p.dataDir, instancectl.WorkerLaunchFileName(name)))
	entries, err := os.ReadDir(p.runDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), instancectl.WorkerExitPrefix(name)) {
			_ = os.Remove(filepath.Join(p.runDir, e.Name()))
		}
	}
}

// An uncertain start has no root-selected identity to observe. It retains only
// the cleanup request and listener until root proves that request's worker gone.
type uncertainWorkerProc struct {
	b    *ExecBackend
	rt   registry.Route
	name string
	logs *logListener
	mu   sync.Mutex
	gone bool
}

func (p *uncertainWorkerProc) Exited() bool   { p.mu.Lock(); defer p.mu.Unlock(); return p.gone }
func (p *uncertainWorkerProc) Released() bool { return p.Exited() }
func (p *uncertainWorkerProc) Stop(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gone {
		return nil
	}
	if err := p.b.RootfsWorkerGone(ctx, p.rt, p.name); err != nil {
		return err
	}
	p.logs.Close()
	p.gone = true
	return nil
}
