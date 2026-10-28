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

// StartRelease implements ReleaseBackend: startRootfsCmd naming id's
// release process, both streams written into out through one capped line
// writer (releaseOutput) [pf R1.5].
func (b *ExecBackend) StartRelease(ctx context.Context, rt registry.Route, id release.StagedIdentity, env map[string]string, out io.Writer) (CmdUnit, error) {
	o := newReleaseOutput(rt.Host, out, runs.MaxOutputBytes)
	return b.startRootfsCmd(ctx, rt, id, release.ProcessRelease, env, o.stream(), o.stream())
}

// startRootfsCmd starts process, a declared process of id, in rt's rootfs
// cmd unit [pf R0.1, R1.4], in this order: every rootfs gate; a whole
// identity and a control channel with a rootfs half; the instance's
// directories; the two stream listeners the unit writes stdout and stderr
// to; a schema-2 launch file with env alone (rootfsLaunchEnv, never the
// agent's own environment); the caller's exec gate, the last thing before
// root is asked; then CmdRootfs at the row's tier. Root's answers given
// before systemctl start are refusals (marked, no unit): nothing of the
// build ran. Any other error after the POST hands back a unit with the
// error, since the unit may be running and must still be stopped and
// settled. StartCmd, the binary path, is a separate function and stays as
// it is (INV-6).
func (b *ExecBackend) startRootfsCmd(ctx context.Context, rt registry.Route, id release.StagedIdentity, process string, env map[string]string, stdout, stderr io.Writer) (CmdUnit, error) {
	if !rt.Rootfs() {
		return nil, refuseRootfs(fmt.Errorf("%s: a rootfs command runs only on a rootfs instance", rt.Host))
	}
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
	p, _, _, _, err := b.prepare(rt, instancectl.RoleCmd)
	if err != nil {
		return nil, err
	}
	out, err := listenCmdStream(b.logSocketNamed(rt.Host, string(instancectl.RoleCmd)), stdout)
	if err != nil {
		return nil, fmt.Errorf("stdout listener for %s: %w", rt.Host, err)
	}
	errs, err := listenCmdStream(b.logSocketNamed(rt.Host, cmdErrSocket), stderr)
	if err != nil {
		out.Close()
		return nil, fmt.Errorf("stderr listener for %s: %w", rt.Host, err)
	}
	fail := func(err error) (CmdUnit, error) {
		out.Close()
		errs.Close()
		return nil, err
	}
	if err := b.writeRootfsLaunchFor(p, instancectl.RoleCmd, 0, rt.Host, process, rootfsLaunchEnv(env)); err != nil {
		return fail(err)
	}
	// The caller's exec gate (withExecGate), right before root is asked;
	// runExecGate also writes ctx's pending wake record between two asks
	// of the gate (runPendingRecord). A refusal is launchRefused: no /cmd
	// is sent.
	if err := runExecGate(ctx); err != nil {
		return fail(err)
	}
	unit := instancectl.RootfsUnitName(instancectl.RoleCmd, rt.Host)
	inv, err := rc.CmdRootfs(ctx, rt.Host, b.tier(rt).MemoryMax, stagedImageOf(id, process, nil))
	if errors.Is(err, instancectl.ErrStagedImage) || errors.Is(err, instancectl.ErrStartRefused) {
		// Answered before systemctl start: a refusal, never the build's
		// failure (INV-4).
		return fail(refuseRootfs(fmt.Errorf("%s: start %s: %w", rt.Host, process, err)))
	}
	if err != nil {
		// The request may have reached systemd before it failed, so the
		// unit may be running: a unit with no invocation still stops the
		// host's rootfs cmd unit and waits for its cgroup.
		log.Printf("activator: %s: start of %s (%s of build %s) failed, it may have begun: %v", rt.Host, unit, process, id.Version, err)
		return &cmdUnit{b: b, rt: rt, out: out, errs: errs}, fmt.Errorf("%s: start %s: %w", rt.Host, process, err)
	}
	log.Printf("activator: %s: started %s (%s of build %s) memory.max=%d", rt.Host, unit, process, id.Version, b.tier(rt).MemoryMax)
	return &cmdUnit{b: b, rt: rt, inv: inv, out: out, errs: errs}, nil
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
// asked; then StartRootfsWorker at g's memory.max. Root's answers given
// before systemctl start are refusals: the launch file goes and the
// listener closes. Any other failure, or no invocation, may have started
// the unit: a handle comes back with the error and the files stay, for
// the caller's RootfsWorkerGone.
func (b *ExecBackend) LaunchRootfsWorker(ctx context.Context, rt registry.Route, name string, g Gen, web Proc) (Proc, error) {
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
	env := rootfsLaunchEnv(b.rootfsWorkerVars(rt, g, p.dbPath, genEnv, haveControl))
	if err := b.writeRootfsWorkerLaunch(p, rt.Host, name, env); err != nil {
		return fail(err)
	}
	// The caller's exec gate, right before root is asked: a refusal starts
	// nothing.
	if err := runExecGate(ctx); err != nil {
		return fail(err)
	}
	unit := rootfsUnitFor(rt, instancectl.RoleWorker, 0, name)
	inv, err := rc.StartRootfsWorker(ctx, rt.Host, name, g.Tier.MemoryMax, img)
	if errors.Is(err, instancectl.ErrStagedImage) || errors.Is(err, instancectl.ErrStartRefused) {
		// Answered before systemctl start: nothing of the build ran
		// (INV-4).
		return fail(refuseRootfs(fmt.Errorf("%s: start %s: %w", rt.Host, unit, err)))
	}
	if err != nil || inv == "" {
		if err == nil {
			err = exitedUnobserved{unit: unit}
		}
		// The request may have reached systemd: the unit may run, so its
		// files and listener stay with a handle the caller proves gone.
		log.Printf("activator: %s: start of %s (worker %s of build %s) failed, it may have begun: %v", rt.Host, unit, name, id.Version, err)
		up, perr := b.newRootfsWorkerProc(rt, name, p, inv, logs)
		if perr != nil {
			return nil, markStartUncertain(fmt.Errorf("%s: start %s: %w; %v", rt.Host, unit, err, perr))
		}
		return up, markStartUncertain(fmt.Errorf("%s: start %s: %w", rt.Host, unit, err))
	}
	log.Printf("activator: %s: started %s (worker %s of build %s) memory.max=%d", rt.Host, unit, name, id.Version, g.Tier.MemoryMax)
	up, err := b.newRootfsWorkerProc(rt, name, p, inv, logs)
	if err != nil {
		return nil, markStartUncertain(err)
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
