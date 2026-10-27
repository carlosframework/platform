package activator

// The rootfs backend's reads of a staged build (rootfs apps Plan 3).

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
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
// build declares beside web. In Group A this box runs web alone, so it
// reads Processes(rt, stagedIdentityOf(g)) and logs, once per call, the
// workers and the release process it does not run yet (D8); a refused
// read logs once. It starts nothing and never fails a wake or a swap.
// Group W's W1 makes the doWake call start the workers and W2 the swap's
// hand them over (ctx and e are theirs); Group R's R1 drops the release
// line. A binary row reads nothing. The caller does not hold a.mu: the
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
	if _, ok := procs[release.ProcessRelease]; ok {
		log.Printf("activator: %s: build %s declares a release process; this box does not run it yet, so the app's web command must prepare its own database", rt.Host, g.Build)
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
