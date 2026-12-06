package host

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/hairpin"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootparticipation"
	"github.com/carlosframework/platform/internal/rootstate"
)

func RunInstanceControl(args []string) {
	if len(args) == 1 && args[0] == "--group-hairpin-verify-identity" {
		if os.Geteuid() != 0 {
			log.Fatal(fmt.Errorf("%w: identity verification requires root", hairpin.ErrConfig))
		}
		if err := hairpin.VerifyIdentity(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(args) == 1 && args[0] == "--group-hairpin-install" {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		if err := instancectl.InstallDormantGroupHairpin(ctx); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(args) == 1 && args[0] == "--group-hairpin-reset" {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		if err := instancectl.ClearGroupHairpin(ctx); err != nil {
			log.Fatal(err)
		}
		return
	}
	configured, effective, sandboxErr := execSandboxConfig(os.Getenv)
	sandbox := instancectl.SandboxSettings{Configured: configured, Effective: effective, Err: sandboxErr}
	wireSandboxReadiness(&sandbox)
	cfg, claimsEnabled, err := instancectl.ControlConfig(os.Getenv, sandbox)
	if err != nil {
		log.Fatal("instance-control: demo box configuration refused")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := registerProductionLaunchVerifier(); err != nil {
		log.Fatal(err)
	}
	if sandbox.Effective == execsandbox.EffectiveGVisor {
		instancectl.RunWithRegistryView(args, instancectl.RegistryView{HostApp: instanceRegistryHostApp(nil), HostRuntime: instanceRegistryHostRuntime, HostDemo: instanceRegistryDemo, DemoRoutes: instanceRegistryDemoRoutes, DemoPurgeGuard: instanceDemoPurgeGuard, ManagedRequired: managedHoldRequiredLive}, nil, sandbox)
		return
	}
	if claimsEnabled {
		if err := claimRecoveryReady(rootparticipation.OpenForUpdate); err != nil {
			log.Print(&ClaimDependencyError{Contracts: []string{"census", "registered verifier", "flag must stay off until Part 3 (G)"}})
			return
		}
	}
	ctx, err = claimEntryContext(ctx, os.Getenv, openDeployStore)
	if err != nil {
		log.Fatal(err)
	}
	if !hostwrite.Enabled(claimEntryEnv(ctx)) {
		// Pre-claim egress (#328): the agent-written registry's columns,
		// read-only, behind the wholly-nested rail.
		var egress *instancectl.EgressAsserter
		if !cfg.BoxMode() {
			egress = newEgressAsserter(registryEgressSource(dataDir(), time.Now), registryEgressHosts(dataDir()))
		}
		instancectl.RunWithRegistryView(args, instancectl.RegistryView{HostApp: instanceRegistryHostApp(nil), HostRuntime: instanceRegistryHostRuntime, HostDemo: instanceRegistryDemo, DemoRoutes: instanceRegistryDemoRoutes, DemoPurgeGuard: instanceDemoPurgeGuard, ManagedRequired: managedHoldRequiredLive}, egress, sandbox)
		return
	}
	reg, err := openServiceRegistry(filepath.Join(dataDir(), "registry.db"))
	if err != nil {
		log.Fatal(err)
	}
	defer reg.Close()
	// The egress asserter is in the resources before the assembly exists
	// (Astra plan R1-5); RunWithClaim and the launch's units get the same one.
	resources := instanceControlClaimResources(reg, dataDir())
	resources.Egress.RestartAllowed = func(context.Context) error { return sandbox.Err }
	ctx = withClaimRuntimeResources(ctx, resources)
	ctx, err = ensureProductionClaimAssembly(ctx)
	if err != nil {
		log.Fatal(err)
	}
	entry, _ := ctx.Value(claimEntryKey{}).(claimEntry)
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := entry.Assembly.Close(cleanup); err != nil {
			log.Printf("instance-control: host claims shutdown: %v", err)
		}
	}()
	startup, finishStartup := context.WithTimeout(ctx, 2*time.Minute)
	defer finishStartup()
	handler, err := NewProductionRootClaimStop(startup)
	if err != nil {
		log.Fatal(err)
	}
	execution := handler.(ClaimRootHTTP).executionRuntime
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := execution.Close(cleanup); err != nil {
			log.Printf("instance-control: host claims shutdown: %v", err)
		}
	}()
	handler, err = WithProductionClaimLaunch(startup, handler)
	if err != nil {
		log.Fatal(err)
	}
	// moves Task 7b: root's held release, only with CARLOS_MOVES_PHASE1 on.
	handler, err = WithProductionMovesHeldRelease(startup, handler, reg, claimEntryEnv(ctx))
	if err != nil {
		log.Fatal(err)
	}
	if err := activateClaimRoot(ctx, startup, handler); err != nil {
		log.Fatal(err)
	}
	finishStartup()
	fenceDone := make(chan struct{})
	go func() { defer close(fenceDone); runHostFencePass(ctx) }()
	defer func() { cancel(); <-fenceDone }()
	runClaimControl(ctx, args, handler, func(args []string, handler, heldRelease http.Handler, hostApp func(string) (string, string, error), egress *instancectl.EgressAsserter) {
		instancectl.RunWithClaim(args, handler, heldRelease, hostApp, managedHoldRequiredLive, egress, sandbox)
	})
}

// claimControlRunner is instancectl.RunWithClaim's shape.
type claimControlRunner func(args []string, handler, heldRelease http.Handler, hostApp func(string) (string, string, error), egress *instancectl.EgressAsserter)

// runClaimControl serves the claim root through run (RunWithClaim in
// production) with the arguments the claims branch builds from ctx's
// claim entry: the held-release route only with both flags on, the root
// installation's host lookup, and the egress asserter from the runtime
// resources (#328, ruling 9), the one the launch's units assert through.
func runClaimControl(ctx context.Context, args []string, handler http.Handler, run claimControlRunner) {
	entry, _ := ctx.Value(claimEntryKey{}).(claimEntry)
	run(args, handler, heldReleaseRouteHandler(handler, claimEntryEnv(ctx)), rootInstallationHostApp(entry.Assembly.Guard, entry.Assembly.Claims), claimRuntimeEgress(ctx))
}

// instanceControlClaimResources is RunInstanceControl's runtime resources
// under host claims. Egress is the claims asserter (ruling 9): it writes
// no allow, and reads the registry, read-only, only to name slices.
func instanceControlClaimResources(reg *registry.Registry, data string) ClaimRuntimeResources {
	return ClaimRuntimeResources{Mode: "instance-control", Registry: reg, DataDir: data, OptDir: release.OptDir(), UnitsDir: "/etc/systemd/system",
		Egress: claimsEgressAsserter(registryEgressHosts(data))}
}

func activateClaimRoot(ctx, startup context.Context, handler http.Handler) error {
	recovery, ok := handler.(interface{ RecoverPending(context.Context) error })
	if !ok {
		return ErrClaimStopUnavailable
	}
	if err := recovery.RecoverPending(startup); err != nil {
		log.Print(err)
	}
	if err := claimActivationReady(startup, rootparticipation.OpenForUpdate); err != nil {
		return err
	}
	lifecycle, ok := handler.(interface{ Start(context.Context) })
	if !ok {
		return ErrClaimStopUnavailable
	}
	lifecycle.Start(ctx)
	return nil
}

// heldReleaseRouteHandler is the handler instancectl registers for the moves
// held-release route: the claim root (which answers the path itself,
// refusing while no held release is wired) only with both CARLOS_HOST_CLAIM
// and CARLOS_MOVES_PHASE1 on; otherwise nil, so the route is not registered
// and main's 404 stands (whole-branch fixes, item 6).
func heldReleaseRouteHandler(handler http.Handler, getenv func(string) string) http.Handler {
	if handler == nil || getenv == nil || !hostwrite.Enabled(getenv) || !moves.Enabled(getenv) {
		return nil
	}
	return handler
}

func instanceRegistryHostApp(shared *registry.Registry) func(string) (string, string, error) {
	return func(host string) (string, string, error) {
		reg := shared
		if reg == nil {
			var err error
			reg, err = openServiceRegistryReadOnly(filepath.Join(dataDir(), "registry.db"))
			if err != nil {
				return "", "", err
			}
			defer reg.Close()
		}
		row, err := reg.Get(host)
		if err != nil {
			return "", "", err
		}
		if row == nil {
			return "", "", os.ErrNotExist
		}
		return row.Account, row.App, nil
	}
}

// instanceRegistryHostRuntime reads a host's Route.Runtime from the
// registry for the control service's rootfs starts (rootfs apps plan 2):
// only a rootfs row is ever started from an image.
func instanceRegistryHostRuntime(host string) (string, error) {
	reg, err := openServiceRegistryReadOnly(filepath.Join(dataDir(), "registry.db"))
	if err != nil {
		return "", err
	}
	defer reg.Close()
	row, err := reg.Get(host)
	if err != nil {
		return "", err
	}
	if row == nil {
		return "", os.ErrNotExist
	}
	if row.IsDemo() {
		return "", demo.ErrPolicy
	}
	return row.Runtime, nil
}

func claimActivationReady(ctx context.Context, open func() (rootparticipation.Ledger, bool, error)) error {
	l, required, err := open()
	if l.State != nil {
		defer l.State.Close()
	}
	if err != nil {
		return err
	}
	if !required {
		return rootparticipation.ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return l.WithLaunchExclusion(ctx, l.ActivationReady)
}

func claimRecoveryReady(open func() (rootparticipation.Ledger, bool, error)) error {
	l, required, err := open()
	if l.State != nil {
		defer l.State.Close()
	}
	if err != nil {
		return err
	}
	if !required {
		return rootparticipation.ErrUnavailable
	}
	_, err = l.RecoveryCensus()
	return err
}

func instanceRegistryDemo(host string) (*registry.Route, error) {
	reg, err := openServiceRegistryReadOnly(filepath.Join(dataDir(), "registry.db"))
	if err != nil {
		return nil, err
	}
	defer reg.Close()
	return reg.Get(host)
}

func instanceRegistryDemoRoutes() ([]registry.Route, error) {
	reg, err := openServiceRegistryReadOnly(filepath.Join(dataDir(), "registry.db"))
	if err != nil {
		return nil, err
	}
	defer reg.Close()
	return reg.List()
}

func instanceDemoPurgeGuard(ctx context.Context, effect func() error) error {
	open := func() (rootstate.Store, error) { return rootstate.Open(rootReleasePrivate, true, false) }
	return withClaimRootRelease(ctx, false, open, func() error {
		unlock, err := lockAdoptPass(dataDir())
		if err != nil {
			return err
		}
		defer unlock()
		if err = ctx.Err(); err != nil {
			return err
		}
		return effect()
	})
}
