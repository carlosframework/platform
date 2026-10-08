package host

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/controlsock"
	"github.com/carlosframework/platform/internal/genselect"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/park"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

type ClaimRuntimeResources struct {
	Mode                      string
	Registry                  *registry.Registry
	Manager                   *cgroup.Manager
	DataDir, OptDir, UnitsDir string
}

type ClaimOwnerBindings struct {
	RetirementAuthority *hostops.ProductionAuthority
	EvidenceKey         ed25519.PrivateKey
	Identity            hostbox.IdentityProvider
	Local               hostbox.LocalAuthority
	Controllers         StopControllerReader
	Data                lease.VersionedStore
	Inputs              ClaimWakeInputs
	InputPolicy         func(context.Context, *hostclaim.Claim, hostbox.Selection, hostwrite.Identity) error
	MovesPolicy         func(context.Context, *hostclaim.Claim, hostbox.Selection, hostwrite.Identity) error
	Evidence            hostbox.RegionalEvidence
	LeaseSet            hostbox.LeaseSet
	View                func(context.Context, hostclaim.Observed) (park.View, error)
	Authorize           func(context.Context, hostclaim.Observed, hostclaim.Obligation) error
	AdmissionEvidence   func(context.Context, hostclaim.Observed, hostclaim.Admission, *genselect.Plan) error
	PublicationEvidence func(context.Context, hostclaim.Observed) error
	Close               func(context.Context) error
}

type ClaimOwnerProvider interface {
	OpenClaimOwners(context.Context, release.Store, ClaimRuntimeResources) (ClaimOwnerBindings, error)
}

var claimOwnerRegistration struct {
	sync.Mutex
	Provider ClaimOwnerProvider
}

// The Plan 8/8b and moves integration registers its typed adapters once at
// process startup. It cannot replace local construction or add a permissive fallback.
func RegisterProductionClaimOwners(p ClaimOwnerProvider) error {
	claimOwnerRegistration.Lock()
	defer claimOwnerRegistration.Unlock()
	if p == nil || claimOwnerRegistration.Provider != nil {
		return hostwrite.ErrUnavailable
	}
	claimOwnerRegistration.Provider = p
	return nil
}
func productionClaimOwners() ClaimOwnerProvider {
	claimOwnerRegistration.Lock()
	defer claimOwnerRegistration.Unlock()
	return claimOwnerRegistration.Provider
}
func withClaimRuntimeResources(ctx context.Context, r ClaimRuntimeResources) context.Context {
	entry, _ := ctx.Value(claimEntryKey{}).(claimEntry)
	entry.Resources = r
	return context.WithValue(ctx, claimEntryKey{}, entry)
}
func ensureProductionClaimAssembly(ctx context.Context) (context.Context, error) {
	entry, _ := ctx.Value(claimEntryKey{}).(claimEntry)
	if !entry.Enabled {
		return ctx, nil
	}
	if entry.Assembly != nil {
		return ctx, nil
	}
	provider := productionClaimOwners()
	if provider == nil {
		return ctx, &ClaimDependencyError{Contracts: []string{"Plan 8 verified local controller/deadline adapter", "Plan 8b signed roster, floor and quarantine adapter", "moves held inputs, publication and regional evidence adapters"}}
	}
	assembly, err := OpenProductionClaimAssembly(ctx, entry.Store, entry.Resources, provider)
	if err != nil {
		return ctx, err
	}
	entry.Assembly = assembly
	return context.WithValue(ctx, claimEntryKey{}, entry), nil
}

func OpenProductionClaimAssembly(ctx context.Context, store release.Store, r ClaimRuntimeResources, provider ClaimOwnerProvider) (result *ClaimAssembly, resultErr error) {
	if ctx == nil || store == nil || provider == nil || r.Registry == nil || (r.Mode != "agent" && r.Mode != "adopt" && r.Mode != "instance-control") || !filepath.IsAbs(r.DataDir) || !filepath.IsAbs(r.OptDir) || !filepath.IsAbs(r.UnitsDir) {
		return nil, hostwrite.ErrUnavailable
	}
	owners, err := provider.OpenClaimOwners(ctx, store, r)
	if err != nil {
		return nil, err
	}
	if owners.Close == nil {
		return nil, hostwrite.ErrUnavailable
	}
	defer func() {
		if resultErr != nil {
			resultErr = errors.Join(resultErr, owners.Close(context.WithoutCancel(ctx)))
		}
	}()
	if owners.Local == nil || owners.Controllers == nil || owners.Data == nil || owners.Inputs == nil || owners.InputPolicy == nil || owners.MovesPolicy == nil || owners.Evidence == nil || owners.LeaseSet == nil || owners.View == nil || owners.Authorize == nil || owners.AdmissionEvidence == nil || owners.PublicationEvidence == nil {
		return nil, hostwrite.ErrUnavailable
	}
	ctx, finishStartup := context.WithTimeout(ctx, 2*time.Minute)
	defer finishStartup()
	actor, err := owners.Identity.Verify(ctx)
	if err != nil {
		return nil, err
	}
	stop, err := owners.claimEvidenceCoordinator(ctx, store, r.Mode, actor)
	if err != nil {
		return nil, err
	}
	if r.Mode == "agent" && r.Manager == nil {
		return nil, hostwrite.ErrUnavailable
	}
	local := filepath.Join(r.DataDir, ".hostclaims")
	if err = prepareClaimStateDirectory(local); err != nil {
		return nil, err
	}
	if err = prepareClaimStateDatabase(filepath.Join(local, "launches.db")); err != nil {
		return nil, err
	}
	launches, err := hostbox.OpenLaunchJournal(filepath.Join(local, "launches.db"))
	if err != nil {
		return nil, err
	}
	defer func() {
		if resultErr != nil {
			resultErr = errors.Join(resultErr, launches.Close())
		}
	}()
	if err = prepareClaimStateDatabase(filepath.Join(local, "inventory.db")); err != nil {
		return nil, err
	}
	inventory, err := hostbox.OpenStopInventoryDB(filepath.Join(local, "inventory.db"))
	if err != nil {
		return nil, err
	}
	defer func() {
		if resultErr != nil {
			resultErr = errors.Join(resultErr, inventory.Close())
		}
	}()
	if err = claimStateDatabaseOwner(filepath.Join(local, "launches.db")); err != nil {
		return nil, err
	}
	if err = claimStateDatabaseOwner(filepath.Join(local, "inventory.db")); err != nil {
		return nil, err
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return nil, err
	}
	processStart, err := claimConstructionProcessStart()
	if err != nil {
		return nil, err
	}
	controller := ""
	if r.Mode == "agent" {
		controller, err = owners.Controllers.VerifiedController(ctx, os.Getpid())
		if err != nil || controller == "" {
			return nil, errors.Join(err, hostwrite.ErrUnavailable)
		}
	}
	newID := func() string {
		var b [16]byte
		if _, err := rand.Read(b[:]); err != nil {
			return ""
		}
		return hex.EncodeToString(b[:])
	}
	roots := map[string]string{"data": r.DataDir, "opt": r.OptDir, "units": r.UnitsDir}
	guard := hostguard.Guard{DataDir: r.DataDir, Claims: hostguard.StoreReader{Store: store}}
	producers := &ClaimProducerSet{}
	wake := &ClaimWakeAssembly{Manager: r.Manager, Inputs: owners.Inputs, LeaseRegion: actor.Cloud.Region}
	wake.Producers = func(ctx context.Context, o hostclaim.Observed) (*ClaimProducers, error) {
		if o.Claim == nil || o.Claim.Holder == nil || controller == "" {
			return nil, hostwrite.ErrUnavailable
		}
		h := o.Claim.Holder
		target := hostguard.FenceTarget{Host: o.Host, Incarnation: h.Incarnation, Stamp: h.Stamp, Session: h.Session, Op: o.Claim.Op.ID, Phase: o.Claim.Op.Phase, Box: actor.Box, Region: actor.Region, Enrollment: actor.Enrollment, BootID: strings.TrimSpace(string(boot)), ControllerID: controller, ClaimETag: o.ETag, DirectoryRevision: strconv.FormatUint(actor.Revision, 10)}
		return producers.Ensure(target, processStart, launches.RecordProducer, launches.CompleteProducer)
	}
	wake.Roles = &ClaimRoleAssembly{Manager: r.Manager, Journal: launches, Inventory: inventory, ManagedRoots: roots, Identity: owners.Identity, BootID: strings.TrimSpace(string(boot)), ControllerID: controller}
	wake.AfterAdmission = coldAdmissionHook(guard, owners.Identity, controlsock.Path)
	wake.RetireArtifacts = func(context.Context, hostclaim.Observed, string) error { return hostbox.ErrChanged }
	wake.Retain = wake.retainCaptured
	wake.ObserveLoss = func(o hostclaim.Observed, err error) { log.Printf("host claim lease loss for %s: %v", o.Host, err) }
	wake.Retries = activator.ServingRetries{Claims: store, Box: actor.Box, Enrollment: actor.Enrollment, BootID: strings.TrimSpace(string(boot)), ControllerID: controller, Now: time.Now, NewID: newID}
	wake.Retries.Inputs = func(ctx context.Context, rt registry.Route) (string, error) {
		o, err := hostclaim.Read(ctx, store, rt.Host)
		if err != nil {
			return "", err
		}
		in, err := owners.Inputs.Select(ctx, rt, o, activator.StartPolicy{MaxStarts: 5, Window: 30 * time.Second})
		if err != nil {
			return "", err
		}
		raw, err := json.Marshal(struct {
			Identity           hostwrite.Identity
			Executable, Digest string
			Args, Env          []string
		}{in.Identity, in.Executable, in.ExecutableSHA256, in.Args, in.Env})
		if err != nil {
			return "", err
		}
		digest := sha256.Sum256(raw)
		return hex.EncodeToString(digest[:]), nil
	}
	// ClaimAssembly.Build binds Retries.StopAttempt to the attempt's persisted
	// boot and controller tuple; a wake runtime cannot be wrapped without it.
	reconcile := &hostbox.ReconcileAdapter{Registry: r.Registry, Inventory: inventory, Retirement: hostbox.TypedRetirement{JournalDir: filepath.Join(local, "retire")}}
	stop.Guard = guard
	stop.Claims = hostguard.StoreReader{Store: store}
	stop.Inventory = inventory
	stop.NewID = newID
	assembly := &ClaimAssembly{RetirementAuthority: owners.RetirementAuthority, SharedPaths: claimGlobalSharedPaths(r), Mode: r.Mode, Producers: producers, Launches: launches, ManagedRoots: roots, Reconcile: reconcile, RootJournal: launches, Controllers: owners.Controllers, Claims: store, Guard: guard, Identity: owners.Identity, Local: owners.Local, Policy: hostbox.Policy{Inputs: owners.InputPolicy, Moves: owners.MovesPolicy, Held: hostbox.RegistryHoldPolicy(r.Registry)}, Data: owners.Data, Wake: wake, Stop: stop, Evidence: owners.Evidence, LeaseSet: owners.LeaseSet, View: owners.View, Authorize: owners.Authorize, AdmissionEvidence: owners.AdmissionEvidence, PublicationEvidence: owners.PublicationEvidence, NewID: newID}
	var closeMu sync.Mutex
	closed := false
	assembly.Close = func(ctx context.Context) error {
		closeMu.Lock()
		defer closeMu.Unlock()
		if closed {
			return nil
		}
		if r.Mode == "agent" {
			if err := wake.Close(ctx); err != nil {
				return err
			}
			if err := wake.closeRetained(ctx); err != nil {
				return err
			}
		}
		closed = true
		return errors.Join(inventory.Close(), launches.Close(), owners.Close(ctx))
	}
	return assembly, nil
}
func claimConstructionProcessStart() (string, error) {
	raw, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return "", err
	}
	end := strings.LastIndexByte(string(raw), ')')
	if end < 0 {
		return "", hostwrite.ErrUnavailable
	}
	fields := strings.Fields(string(raw)[end+1:])
	if len(fields) < 20 {
		return "", hostwrite.ErrUnavailable
	}
	return fields[19], nil
}

type retainedClaimWork struct {
	Observed hostclaim.Observed
	Process  activator.Proc
	Replica  activator.Rep
	Cause    error
}

func (w *ClaimWakeAssembly) retainCaptured(o hostclaim.Observed, p activator.Proc, r activator.Rep, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.retained = append(w.retained, &retainedClaimWork{o, p, r, err})
}
func (w *ClaimWakeAssembly) closeRetained(ctx context.Context) error {
	w.mu.Lock()
	saved := append([]*retainedClaimWork{}, w.retained...)
	w.mu.Unlock()
	for _, work := range saved {
		if work.Process != nil {
			if err := work.Process.Stop(ctx); err != nil {
				return err
			}
		}
		if work.Replica != nil {
			if err := work.Replica.Close(ctx); err != nil {
				return err
			}
		}
		w.mu.Lock()
		for i, item := range w.retained {
			if item == work {
				w.retained = append(w.retained[:i], w.retained[i+1:]...)
				break
			}
		}
		w.mu.Unlock()
	}
	return nil
}

func refusingRootWake(box string, store release.Store) *activator.ClaimRuntime {
	return &activator.ClaimRuntime{Box: box, Read: func(ctx context.Context, h string) (hostclaim.Observed, error) { return hostclaim.Read(ctx, store, h) }, StopForeign: func(context.Context, string) error { return hostwrite.ErrUnavailable }, Prerequisites: func(context.Context, registry.Route, hostclaim.Observed, activator.StartPolicy) error {
		return hostwrite.ErrUnavailable
	}, Admit: func(context.Context, registry.Route, hostclaim.Observed, activator.StartPolicy) (hostclaim.Observed, error) {
		return hostclaim.Observed{}, hostwrite.ErrUnavailable
	}, Prepare: func(context.Context, registry.Route, hostclaim.Observed, activator.StartPolicy) (activator.ClaimStart, error) {
		return activator.ClaimStart{}, hostwrite.ErrUnavailable
	}, FailedAdmission: func(context.Context, hostclaim.Observed, error) error { return hostwrite.ErrUnavailable }}
}
