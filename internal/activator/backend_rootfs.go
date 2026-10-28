package activator

// The rootfs backend's reads of a staged build (rootfs apps Plan 3).

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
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

// rootfsProcessesHook is where a rootfs wake (doWake, after step 6) and
// an overlap swap (swapOverlap, step 8) meet the processes the serving
// build declares beside web. This box runs web and, before it, the
// release (Group R: every wake and swap site runs it), so it reads
// Processes(rt, stagedIdentityOf(g)) and logs, once per call, the workers
// it does not run yet (D8); a refused read logs once. It starts nothing
// and never fails a wake or a swap. Group W's W1 makes the doWake call
// start the workers and W2 the swap's hand them over (ctx and e are
// theirs). A binary row reads nothing. The caller does not hold a.mu: the
// read is file I/O.
func (a *Service) rootfsProcessesHook(ctx context.Context, e *actEntry, rt registry.Route, g Gen) {
	if !rt.Rootfs() {
		return
	}
	procs, err := a.declaredProcesses(rt, g)
	if err != nil {
		log.Printf("activator: %s: build %s: its declared processes cannot be read, so this box runs web alone: %v", rt.Host, g.Build, err)
		return
	}
	var workers []string
	for name := range procs {
		if release.ValidWorkerName(name) {
			workers = append(workers, name)
		}
	}
	slices.Sort(workers)
	if len(workers) > 0 {
		log.Printf("activator: %s: build %s declares workers (%s); this box does not run workers yet", rt.Host, g.Build, strings.Join(workers, ", "))
	}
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
