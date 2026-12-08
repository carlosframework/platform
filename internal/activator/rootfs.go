// rootfs.go is the agent's half of a rootfs start (rootfs apps spec §5.2,
// C1, C4): the refusals a rootfs row meets before anything is asked of
// root, the two-file launch (the agent's environment, root's command), the
// start through RootfsControl and the web process's 120 s health bound.
// The binary spawn (spawnUnitFrom) is not touched: a rootfs row never
// reaches it (nestedGate refuses one).
package activator

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The approved copy this file carries (rootfs apps copy deck). RFS-2-C09
// is this file's own row. RFS-2-C01 and RFS-2-C07 are the agent's forms of
// rows whose deck cells name internal/host/rootfsplacement.go and
// internal/instancectl/rootfs.go, with the same texts.
const (
	rootfsHealthText       = "the web process did not answer on its socket within 120 s"                 // RFS-2-C09
	rootfsNotNestedText    = "rootfs instances need nested isolation, and this box does not have it yet" // RFS-2-C01
	rootfsBinaryStagedText = "the staged release for this instance is a binary, not a rootfs image"      // RFS-2-C07
)

// rootfsHealthTimeout is a rootfs web process's health bound (spec §5.2:
// at most 120 s). A var so tests can shrink it; Plan 3's healthBoundFor
// reads it.
var rootfsHealthTimeout = release.RootfsHealthTimeout

// rootfsTier is a rootfs row's memory tier (R9, deviation 9): tier and
// GenTier answer it for a rootfs row before Tier or TierOf is consulted.
// It is the base tier, which #328's operator sizes wrap (SizedLimit(rt,
// base)), so it is answered in the one place the base is computed
// (ExecBackend.tier).
var rootfsTier = cgroup.TierChildren

var errNoRootfsControl = errors.New("activator: the instance control channel cannot start a rootfs instance")

// errRootfsRefused marks every refusal a rootfs start makes before
// anything of its build runs or is asked of root: the gates, the agent's
// RFS-2-C07 check, a binary launch path refusing a rootfs row. verdictOf
// reads it as a refusal, never a failure of the build. It is matched
// through rootfsRefusal, which leaves the refusal's own text as it is.
var errRootfsRefused = errors.New("activator: rootfs start refused")

type rootfsRefusal struct{ err error }

func (e rootfsRefusal) Error() string        { return e.err.Error() }
func (e rootfsRefusal) Unwrap() error        { return e.err }
func (e rootfsRefusal) Is(target error) bool { return target == errRootfsRefused }

// refuseRootfs marks err as a rootfs refusal; nil stays nil.
func refuseRootfs(err error) error {
	if err == nil {
		return nil
	}
	return rootfsRefusal{err: err}
}

// errRootfsBinaryLaunch is a binary unit's start asked for a rootfs row
// (nestedGate): the row's processes start only from its image.
var errRootfsBinaryLaunch = errors.New("activator: a rootfs instance does not start through a binary unit")

// rootfsOwnedNames are set by the agent on every rootfs launch, whatever
// the instance's files say (rootfsVars).
var rootfsOwnedNames = []string{"CARLOS_SOCKET", "CARLOS_DB"}

// rootfsVars is vars with the web process's socket and database set (spec
// §5.2): a rootfs process has no argv of the agent's, so these two reach
// it as environment, and a tenant's file cannot redirect either.
func rootfsVars(vars map[string]string, sock, dbPath string) map[string]string {
	return withVar(withVar(vars, "CARLOS_SOCKET", sock), "CARLOS_DB", dbPath)
}

// rootfsLaunchEnv is a rootfs launch file's environment: vars alone, one
// entry per name, sorted. Unlike childEnv it inherits nothing from the
// agent's own process: the image's environment (PATH, HOME and the rest)
// is root's launch file's, from the staged manifest, and a variable in this
// list overrides it for the process and every child it runs (Task 6's
// MergeRootfsEnv). A tenant that sets PATH in its own files means to.
func rootfsLaunchEnv(vars map[string]string) []string {
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	env := make([]string, 0, len(keys))
	for _, k := range keys {
		env = append(env, k+"="+vars[k])
	}
	return env
}

// rootfsControl is Control's rootfs half, or errNoRootfsControl.
func (b *ExecBackend) rootfsControl() (RootfsControl, error) {
	if b.Control == nil {
		return nil, errNoRootfsControl
	}
	rc, ok := b.Control.(RootfsControl)
	if !ok {
		return nil, errNoRootfsControl
	}
	return rc, nil
}

// rootfsGates is every refusal a rootfs start makes before it touches
// anything, in this order (preflight 2.28): the box's nested readiness
// (nestedReady); a row that is not nested (RFS-2-C01: a rootfs row never
// runs flat; a fenced or conflicting row keeps its own reason); the rootfs
// probe on this boot (RootfsOK); the placement rules (RootfsPlacement);
// claim control armed; a control channel with no rootfs half. A nil
// RootfsOK or RootfsPlacement refuses. It runs before LiveIdentity, so a
// refused start never materializes the live link (whose hook relays a
// stage to root), binds a listener, writes a launch file or asks root
// anything. Every refusal is marked errRootfsRefused. ctx bounds the two
// gates that do I/O (the readiness ask, the owner read): the Service asks
// them before the lease (rootfsStartable) under its own bound.
func (b *ExecBackend) rootfsGates(ctx context.Context, rt registry.Route) error {
	return refuseRootfs(b.rootfsGateCheck(ctx, rt))
}

// rootfsStartable is the Service's early ask of rootfsGates (Plan 3 Task
// 7, INV-3): the same gates, before Acquire, Restore and LiveIdentity, so
// a refused rootfs row takes no lease and materializes nothing.
func (b *ExecBackend) rootfsStartable(ctx context.Context, rt registry.Route) error {
	return b.rootfsGates(ctx, rt)
}

func (b *ExecBackend) rootfsGateCheck(ctx context.Context, rt registry.Route) error {
	if err := b.nestedReady(rt); err != nil {
		return err
	}
	switch p := b.pathsFor(rt); p.layout {
	case LayoutNested:
	case LayoutFenced, LayoutConflict:
		return fmt.Errorf("%s: refusing to wake: %s", rt.Host, p.reason)
	default:
		return fmt.Errorf("%s: %s", rt.Host, rootfsNotNestedText)
	}
	if b.RootfsOK == nil {
		return fmt.Errorf("%s: %w: no rootfs probe on this box", rt.Host, errNoRootfsControl)
	}
	if err := b.RootfsOK(ctx); err != nil {
		return fmt.Errorf("%s: refusing to wake a rootfs instance: %w", rt.Host, err)
	}
	if b.RootfsPlacement == nil {
		return fmt.Errorf("%s: %w: no rootfs placement check on this box", rt.Host, errNoRootfsControl)
	}
	if err := b.RootfsPlacement(ctx, rt); err != nil {
		return fmt.Errorf("%s: %w", rt.Host, err)
	}
	if b.Cfg.HostWrites.Enabled {
		return ErrClaimIsolationUnavailable
	}
	if _, err := b.rootfsControl(); err != nil {
		return fmt.Errorf("%s: %w", rt.Host, err)
	}
	return nil
}

// startRootfsFromLive is a rootfs start of what the live link names, once
// rootfsGates has passed: LiveIdentity (the Materialize hook and its
// root-stage relay run only now), the box's live exec gate when it has one,
// the digest checked, then startRootfs. A started process comes back with
// the identity root was asked to run (Astra R1 3), so its generation names
// the image, not the link; a failure answers the zero identity.
func (b *ExecBackend) startRootfsFromLive(ctx context.Context, rt registry.Route, sock string, n uint64) (Proc, release.StagedIdentity, error) {
	id, err := b.LiveIdentity(ctx, rt)
	if err != nil {
		return nil, release.StagedIdentity{}, err
	}
	if b.LiveExecGate != nil {
		if err := b.LiveExecGate(rt, id.Version); err != nil {
			return nil, release.StagedIdentity{}, err
		}
	}
	if err := release.VerifyStaged(id); err != nil {
		return nil, release.StagedIdentity{}, fmt.Errorf("%s: not started on %s: %w", rt.Host, id.Version, err)
	}
	proc, ver, err := b.startRootfs(ctx, rt, sock, n, id)
	if err != nil {
		return proc, release.StagedIdentity{}, err
	}
	id.Version = ver
	return proc, id, nil
}

// startRootfsGen is StartGen and StartGenExe for a rootfs row: the gates
// first, then generation n on its own socket (perGen: g<n>/app.sock in
// the instance run dir, the sock rootfsVars hands the process) or the
// canonical one. A nil id is the live link (StartGen); otherwise it is the
// recorded image, checked against its digest before it is named to root.
// Either way the started Gen carries the full identity of the image root
// was asked to run (Astra R1 3), so stagedIdentityOf never refuses a rootfs
// generation that is running.
func (b *ExecBackend) startRootfsGen(ctx context.Context, rt registry.Route, n uint64, perGen bool, id *release.StagedIdentity) (Proc, Gen, error) {
	if err := b.rootfsGates(ctx, rt); err != nil {
		return nil, Gen{}, err
	}
	sock := rt.Socket
	if perGen {
		sock = nestedGenSocketIn(b.pathsFor(rt).runDir, n)
	}
	var (
		proc Proc
		ran  release.StagedIdentity
		err  error
	)
	if id == nil {
		proc, ran, err = b.startRootfsFromLive(ctx, rt, sock, n)
	} else {
		if verr := release.VerifyStaged(*id); verr != nil {
			return nil, Gen{}, fmt.Errorf("%s: not started on %s: %w", rt.Host, id.Version, verr)
		}
		ran = *id
		proc, ran.Version, err = b.startRootfs(ctx, rt, sock, n, *id)
	}
	g := Gen{N: n, Socket: sock, Control: sock + ".control"}
	if err != nil {
		// As startGenFrom: a handle that came back may still run, and its
		// number is what the caller proves it stopped by.
		return proc, g, err
	}
	g.Build, g.StagedPath, g.Digest, g.Demand, g.Tier = ran.Version, ran.StagedPath, ran.Digest, ran.Demand, b.GenTier(rt, ran.Version)
	return proc, g, nil
}

// startStagedRootfs is StartStaged for a rootfs row (Task N1): a swap's
// successor, a hold's pinned build and every planned wake. It keeps
// StartStaged's contract (Astra R1 2): it returns the generation as soon
// as its unit runs, and the caller does the one bounded health check
// (genHealthy, at healthBoundFor), so it never waits for health itself and
// never goes through startRootfs. In order: g's full staged identity (a
// swap never starts the live link: a Gen with no staged path or digest is
// refused), rootfsGates, the image checked against its digest, then
// spawnRootfs on the generation's own socket. A refusal asks root nothing.
// The caller's exec gate rides in on ctx (withExecGate) and spawnRootfs
// asks it right before root is. Errors keep spawnRootfs's contract: a
// start whose unit may have run says so (startMayHaveRun,
// genStartUnproven); spawnRootfs hands back no process with an error.
func (b *ExecBackend) startStagedRootfs(ctx context.Context, rt registry.Route, g Gen) (Gen, Proc, error) {
	id, err := stagedIdentityOf(g)
	if err != nil {
		return g, nil, refuseRootfs(fmt.Errorf("%s: a staged rootfs start: %w", rt.Host, err))
	}
	if err := b.rootfsGates(ctx, rt); err != nil {
		return g, nil, err
	}
	if g.Tier == (cgroup.Limit{}) {
		g.Tier = b.GenTier(rt, g.Build)
	}
	if err := release.VerifyStaged(id); err != nil {
		return g, nil, fmt.Errorf("%s: not started on %s: %w", rt.Host, id.Version, err)
	}
	sock := nestedGenSocketIn(b.pathsFor(rt).runDir, g.N)
	// g.Tier is the limit the caller chose (a swap keeps the incumbent's
	// larger tier while a shrink waits for a cold start): root is asked
	// for exactly that limit (census P1-1), never a recomputed one.
	up, ver, err := b.spawnRootfs(ctx, rt, sock, g.N, id, g.Tier)
	if err != nil {
		if up != nil {
			return g, up, err
		}
		return g, nil, err
	}
	g.Socket, g.Control, g.Build = sock, sock+".control", ver
	return g, up, nil
}

// startRootfs is Start for a rootfs row after rootfsGates passed: the
// two-file launch, root's start of the image id names, and the web
// process's health wait, bounded by rootfsHealthTimeout. A failed wait
// stops the unit, as startUnitAt does, and carries RFS-2-C09.
func (b *ExecBackend) startRootfs(ctx context.Context, rt registry.Route, sock string, n uint64, id release.StagedIdentity) (Proc, string, error) {
	began := time.Now()
	up, ver, err := b.spawnRootfs(ctx, rt, sock, n, id, cgroup.Limit{})
	if err != nil {
		return nil, "", err
	}
	launched := time.Now()
	if err := waitHealthyCtx(ctx, sock, rootfsHealthTimeout); err != nil {
		if ctx.Err() == nil {
			err = fmt.Errorf("%s: %s: %w", rt.Host, rootfsHealthText, err)
		}
		// Before the Stop, as startUnitAt sets it: the observer must never
		// read our own stop's new invocation as a foreign restart.
		up.stopRequested.Store(true)
		stopCtx, cancel := context.WithTimeout(context.Background(), actStopTimeout)
		defer cancel()
		if serr := up.Stop(stopCtx); serr != nil {
			log.Printf("activator: %s: stop after failed health wait: %v", rt.Host, serr)
			// The unit may still run: its handle goes back with the error
			// so the failed wake's cleanup proves it stopped (P2-13).
			if up.gen != 0 {
				return up, "", fmt.Errorf("%w; %w: stop after failed health wait: %v", err, errGenUnproven, serr)
			}
			return up, "", err
		}
		return nil, "", err
	}
	log.Printf("activator: %s: %s launched in %s, healthy %s later", rt.Host, up.unit,
		launched.Sub(began).Round(time.Millisecond), time.Since(launched).Round(time.Millisecond))
	b.normalizeSocketMode(rt, sock, up)
	return up, ver, nil
}

// spawnRootfs is spawnUnitFrom's shape for a rootfs row, written apart so
// the binary path stays as it is: the instance's directories, environment
// and listeners (prepareKeyedAt), the schema-2 launch file (environment
// only, with CARLOS_SOCKET and CARLOS_DB agent-owned), the caller's exec
// gate, then StartRootfs naming the image and web. Root resolves the
// command from the image's staged manifest (C4). It returns once the unit
// runs. The failure handling is spawnUnitFrom's, with
// instancectl.ErrStagedImage (root's 403: nothing laid out or started) in
// ErrStagedExe's place; any other failure may have started the unit.
// tier is the limit root is asked for; a zero tier means GenTier's, so a
// caller that chose a limit (startStagedRootfs, a swap's successor) has it
// kept, as spawnChildFrom and spawnUnitFrom keep theirs.
func (b *ExecBackend) spawnRootfs(ctx context.Context, rt registry.Route, sock string, n uint64, id release.StagedIdentity, tier cgroup.Limit) (*unitProc, string, error) {
	if err := b.sandboxLaunch(rt, "run", n, true); err != nil {
		return nil, "", err
	}
	var steps wakeSteps
	steps.begin(time.Now())
	rc, err := b.rootfsControl()
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", rt.Host, err)
	}
	gen, err := b.unitGen(n)
	if err != nil {
		return nil, "", err
	}
	img, err := b.rootfsImage(rt, id)
	if err != nil {
		return nil, "", err
	}
	if tier == (cgroup.Limit{}) {
		tier = b.GenTier(rt, id.Version)
	}
	steps.mark(time.Now(), "build")
	var prep wakeSteps
	p, ctl, logs, fileEnv, keyLayer, err := b.prepareKeyedAt(rt, instancectl.RoleRun, sock, gen, &prep)
	if err != nil {
		return nil, "", err
	}
	fail := func(err error) (*unitProc, string, error) {
		if ctl != nil {
			ctl.Close()
		}
		logs.Close()
		return nil, "", err
	}
	removeGenLaunch := func() {
		if gen != 0 {
			_ = os.Remove(filepath.Join(p.dataDir, instancectl.GenLaunchFileName(gen)))
		}
	}
	// memoryVar is tier, the limit root is asked for below (#892 S1).
	childVars := withMemoryVar(storageVars(rt, rootfsVars(b.agentOwnedVars(rt, sock+".control", fileEnv, ctl != nil), sock, p.dbPath)), tier.MemoryMax)
	b.warnUndeclaredMailBuild(rt, id.Version)
	steps.mark(time.Now(), "prepare ("+prep.String()+")")
	if err := b.writeRootfsLaunchFor(p, instancectl.RoleRun, gen, rt.Host, release.ProcessWeb, rootfsLaunchEnv(childVars)); err != nil {
		return fail(err)
	}
	steps.mark(time.Now(), "launch file")
	if b.launchHook != nil {
		b.launchHook(rt.Host)
	}
	// The caller's exec gate, right before root is asked (final review
	// F1). A refusal starts nothing; the generation's launch file goes.
	if err := runExecGate(ctx); err != nil {
		removeGenLaunch()
		return fail(err)
	}
	steps.mark(time.Now(), "gate")
	inv, err := rc.StartRootfs(ctx, rt.Host, gen, tier.MemoryMax, img)
	if err == nil {
		err = instancectl.ValidateStartIdentity(inv, b.SandboxEffective, rt.Host, instancectl.RoleRun, gen, true, "")
	}
	steps.mark(time.Now(), "root start")
	unit := unitNameFor(rt, instancectl.RoleRun, gen)
	if errors.Is(err, instancectl.ErrStagedImage) || errors.Is(err, instancectl.ErrStartRefused) {
		// Root's 403, and every answer root gives only before systemctl
		// start (ErrStartRefused: 503 not ready or claim-armed, 501
		// unconfigured, 400, 409, 507): refused before it started anything,
		// so nothing is unproven and nothing of the build ran; marked a
		// refusal so verdictOf and classifyStep never record it as the
		// build's failure (final review I1). Every other error, a 502
		// included, may follow a start.
		removeGenLaunch()
		return fail(refuseRootfs(fmt.Errorf("%s: start unit: %w", rt.Host, err)))
	}
	if gen != 0 && (err != nil || inv.InvocationID == "") {
		if err == nil {
			err = exitedUnobserved{unit: unit}
		}
		// The journal's only account of this kill (#861): systemd's own
		// line says no more than "on client request".
		log.Printf("activator: %s: start of %s failed, it may have begun: %v; killing it", rt.Host, unit, err)
		if kerr := b.killFailedRootfsGen(ctx, rt, gen); kerr != nil {
			// Nothing is released: the generation may still be running.
			return nil, "", markStartUncertain(fmt.Errorf("%s: start unit: %w; %w: %v", rt.Host, err, errGenUnproven, kerr))
		}
		removeGenLaunch()
		return fail(markStartUncertain(fmt.Errorf("%s: start unit: %w", rt.Host, err)))
	}
	if err != nil {
		// The original run unit: root was asked, and a queued start job
		// outlives this call, so the wake's cleanup stops the unit and
		// proves it gone before the lease goes (#292, LegacyRunGone).
		return fail(markLegacyStartUncertain(markStartUncertain(fmt.Errorf("%s: start unit: %w", rt.Host, err))))
	}
	if inv.InvocationID == "" {
		return fail(markLegacyStartUncertain(markStartUncertain(fmt.Errorf("%s: %w", rt.Host, exitedUnobserved{unit: inv.Unit}))))
	}
	log.Printf("activator: %s: started %s memory.max=%d (%s)", rt.Host, unit, tier.MemoryMax, steps.String())
	up, err := b.newUnitProcFor(rt, instancectl.RoleRun, gen, p, inv, ctl, logs)
	if err != nil {
		return fail(markStartUncertain(err))
	}
	// The file environment this generation launched with, and its key's
	// layer, kept on the handle as spawnUnitFrom keeps them (merge ruling
	// M3, instance-key ruling 29).
	up.launchEnv, up.launchKeyLayer = maps.Clone(fileEnv), keyLayer
	// The page cache's launch inputs (inputs.go): the image's version and
	// the env this spawn read, before the agent-owned and rootfs
	// variables. Published when the generation becomes current.
	up.inputs = launchInputs(id.Version, fileEnv)
	if b.Cache != nil {
		if n := b.Cache.PurgeHost(rt.Host); n > 0 {
			log.Printf("activator: purged %d cached response(s) for %s on spawn", n, rt.Host)
		}
	}
	return up, id.Version, nil
}

// rootfsImage is what root is asked to run: id's image with web. A release
// staged as a binary under a rootfs row is refused here in root's words
// (RFS-2-C07), before anything is prepared; root checks the image again
// from its own reading of the staged manifest.
func (b *ExecBackend) rootfsImage(rt registry.Route, id release.StagedIdentity) (instancectl.StagedImage, error) {
	if id.Version != "" {
		if m, err := release.ReadStagedManifest(b.OptDir, release.RouteAccount(rt), id.Version, rt.App); err == nil && m != nil && !m.IsRootfs() {
			return instancectl.StagedImage{}, refuseRootfs(fmt.Errorf("%s: %s", rt.Host, rootfsBinaryStagedText))
		}
	}
	return instancectl.StagedImage{Path: id.StagedPath, Version: id.Version, Digest: id.Digest, Process: release.ProcessWeb}, nil
}

// killFailedRootfsGen is killFailedGen for a rootfs generation, and
// KillGen's rootfs arm (task 11 fix K2: the reaper's and every termination
// proof's kill of a rootfs generation): the generation is killed outright
// (StopRootfs with kill, as killFailedGen's StopGen) and proven gone, on a
// budget the caller's context cannot cancel. Root keeps the generation's
// files, and answers ErrGenUnproven, unless it proved the unit gone; the
// agent then checks the unit's cgroup itself (unitEvents, which also reads
// the group systemd reports for the unit). nil is that proof. Every name
// here is the rootfs gen unit's: the binary gen unit's absence proves
// nothing about it.
func (b *ExecBackend) killFailedRootfsGen(ctx context.Context, rt registry.Route, gen uint64) error {
	unit := unitNameFor(rt, instancectl.RoleRun, gen)
	rc, err := b.rootfsControl()
	if err != nil {
		return err
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), instancectl.DeadlineControl)
	err = rc.StopRootfs(sctx, rt.Host, instancectl.RoleRun, gen, "", true)
	cancel()
	if err != nil {
		log.Printf("activator: %s: kill %s: %v", rt.Host, unit, err)
		return err
	}
	wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), roleEmptyBound)
	defer wcancel()
	if err := b.waitUnitCgroupEmpty(wctx, rt, unit); err != nil {
		log.Printf("activator: %s: %s after its kill: %v", rt.Host, unit, err)
		return err
	}
	return nil
}

// unitEvents is the cgroup evidence for unit of rt: its cgroup.events
// under the host slice, which is every unit's proof; for a rootfs worker
// unit also its group in that worker's own slice; and for a rootfs unit
// also the group systemd reports for it, when that is anywhere else.
//
// A capped worker runs in a sibling of the copy's slice (process sizes,
// spec §6.3). Its proof reads both paths every time, the copy's and the
// canonical worker-slice path built from the unit's own decoded ID and
// name, whatever the setting says and whatever slice a handle recorded
// (spec §6.5, C3): a worker re-adopted after an agent restart, or one
// still running after its size was cleared, is in its own slice, and the
// copy-slice path alone would read it as gone.
//
// Root refuses a rootfs unit its post-start check finds outside the slice
// it asked for (instancectl's rootfsPlaced) and stops it there. If that
// stop is not proven (a 502 "termination unproven"), the unit's processes
// are in the group systemd reports, and the expected paths name no cgroup
// at all, which reads as empty. A binary row's proof is unchanged.
func (b *ExecBackend) unitEvents(ctx context.Context, rt registry.Route, unit string) (exists, populated bool, err error) {
	events := b.CgroupEvents
	if events == nil {
		events = cgroupEventsUnder(b.cgroupRoot())
	}
	slice := instancectl.SliceName(rt.Host)
	exists, populated, err = events(slice, unit)
	if err != nil || exists && populated || rt.Runtime != registry.RuntimeRootfsV1 {
		return exists, populated, err
	}
	read := []string{"/carlos.slice/carlos-instances.slice/" + slice + "/" + unit}
	if esc, name, ok := instancectl.ParseWorkerUnitName(unit); ok {
		// The decoded ID: joining the escaped one would escape it twice
		// and name a path that never exists, which reads as empty.
		iid, ok := instancectl.Unescape(esc)
		if !ok {
			return true, true, fmt.Errorf("worker unit %s: its instance id cannot be decoded", unit) // PZ-R32
		}
		own := instancectl.WorkerSliceNameOf(iid, name)
		e, p, err := events(own, unit)
		if err != nil {
			return true, true, fmt.Errorf("%s in %s: %w", unit, own, err)
		}
		if e && p {
			return true, true, nil
		}
		exists = exists || e
		read = append(read, "/carlos.slice/carlos-instances.slice/"+own+"/"+unit)
	}
	controlGroup := b.ControlGroup
	if controlGroup == nil {
		controlGroup = systemctlControlGroup
	}
	cg, err := controlGroup(ctx, unit)
	if err != nil {
		return true, true, fmt.Errorf("control group of %s: %w", unit, err)
	}
	if cg == "" || slices.Contains(read, cg) {
		// Released by systemd (it removes an empty group), or a path
		// already read.
		return exists, populated, nil
	}
	if !path.IsAbs(cg) || path.Clean(cg) != cg {
		return true, true, fmt.Errorf("control group of %s is %q, not a cgroup path", unit, cg)
	}
	return readCgroupEvents(filepath.Join(b.cgroupRoot(), cg, "cgroup.events"))
}
