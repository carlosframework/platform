package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/carlosframework/platform/internal/hafresh"
	"log"
	"strconv"
	"strings"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/awsterminations"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootaws"
	"github.com/carlosframework/platform/internal/termfence"
)

const departureQueueEnv = "CARLOS_TERMINATION_QUEUE_URL"
const departureBindingsEnv = "CARLOS_HA_FIXED_BOX_IDENTITIES"

var boxDepartureInventory = &provision.DepartureInventory{}

type departureArm struct {
	Admitted   func() bool
	BeginWork  func(context.Context) (context.Context, func(), bool)
	Getenv     func(string) string
	Registry   *registry.Registry
	Service    *activator.Service
	Backend    *activator.ExecBackend
	Confirmer  *termfence.Confirmer
	Inventory  *provision.DepartureInventory
	OpenStore  func(context.Context) (release.Store, error)
	MakeQueue  func(context.Context) (hadeparture.Queue, error)
	ProofStore func(context.Context, string, string) (termfence.ProofStore, error)
	Verifier   boxid.Verifier
	Self       hadeparture.Box
}

func armHADepartures(ctx context.Context, a departureArm) (*Controller, hadeparture.Lifecycle, error) {
	enabled, _ := strconv.ParseBool(a.Getenv("CARLOS_REGION_HA"))
	if !enabled {
		return nil, nil, nil
	}
	fail := func(stage string, err error) (*Controller, hadeparture.Lifecycle, error) {
		log.Printf("Termination recovery has not started: %s.", stage)
		return nil, nil, &hadeparture.InitError{Stage: stage, Err: err}
	}
	if groupReferenced(a.Getenv) && (a.Admitted == nil || a.BeginWork == nil) {
		return fail("admission", errDepartureScope)
	}
	if a.Registry == nil || a.Service == nil || a.Backend == nil || a.Confirmer == nil || a.Inventory == nil || a.OpenStore == nil {
		return fail("dependencies", errDepartureScope)
	}
	if a.Self.Ref == "" {
		self := lease.CurrentSelf()
		a.Self = hadeparture.Box{Ref: self.Ref, InstanceID: self.IID, Account: self.Account, Scope: hadeparture.Scope{CloudRegion: self.Region, Placement: a.Getenv("CARLOS_REGION"), DataBucket: a.Backend.Cfg.Bucket, SecretsKeyFP: edgesFileSecretsFP(a.Getenv)}}
	}
	if !departureCloud(a.Self).Complete() || a.Self.Scope.DataBucket == "" || a.Self.Scope.SecretsKeyFP == "" || a.Self.Scope.DataBucket != a.Backend.Cfg.Bucket || a.Self.Scope.CloudRegion != a.Backend.Cfg.Region {
		return fail("identity", errDepartureScope)
	}
	fixed := map[string]string{a.Self.Ref: a.Self.InstanceID}
	if raw := a.Getenv(departureBindingsEnv); raw != "" {
		if json.Unmarshal([]byte(raw), &fixed) != nil || fixed == nil {
			return fail("identity_bindings", errDepartureIdentity)
		}
		if iid, ok := fixed[a.Self.Ref]; ok && iid != a.Self.InstanceID {
			return fail("identity_bindings", errDepartureIdentity)
		}
		fixed[a.Self.Ref] = a.Self.InstanceID
	}
	if a.Verifier.Certs == nil {
		certs, err := boxid.EmbeddedCerts()
		if err != nil {
			return fail("certificates", err)
		}
		a.Verifier = boxid.Verifier{Account: a.Self.Account, Certs: certs}
	}
	repo := &departureIdentities{Registry: a.Registry, OpenStore: a.OpenStore, Verifier: a.Verifier, Fixed: fixed, Region: a.Self.Scope.CloudRegion}
	cache := &termfence.ProofCache{}
	if a.ProofStore == nil {
		gate := make(chan struct{}, 1)
		var api termfence.ProofStore
		a.ProofStore = func(ctx context.Context, bucket, region string) (termfence.ProofStore, error) {
			if bucket != a.Self.Scope.DataBucket || region != a.Self.Scope.CloudRegion {
				return nil, errDepartureScope
			}
			select {
			case gate <- struct{}{}:
				defer func() { <-gate }()
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			if api != nil {
				return api, nil
			}
			data, err := release.NewS3StoreIn(ctx, bucket, region)
			if err != nil {
				return nil, err
			}
			api = termfence.NewProofStore(data.Client)
			return api, nil
		}
	}
	c, err := NewController(DepartureConfig{Admitted: a.Admitted, BeginWork: a.BeginWork, Registry: a.Registry, OpenStore: a.OpenStore, NewReader: defaultDepartureReader, Prefix: func(host string) string { return activator.HibernatePrefix(a.Backend.Cfg.Prefix, host) }, Identities: repo, Confirmer: a.Confirmer, Cache: cache, ProofStore: a.ProofStore, Self: a.Self, DeploymentBucket: a.Getenv("CARLOS_DEPLOYMENT_BUCKET"), Inventory: func() provision.InventorySnapshot { return departureInventorySnapshot(a.Inventory) }, RequestInventory: requestDepartureInventory, Policy: func() LocalPolicy {
		return LocalPolicy{Scope: a.Self.Scope, Pools: provisionTickConfig(a.Getenv).Pools, Inbound: provisionTickConfig(a.Getenv).Inbound}
	}, TrashRetired: func(ctx context.Context, account, app string) (bool, error) {
		// The box's own retirement decision: the same bucket and release
		// key its reconcile reads (provisionTickConfig, productionClear).
		store, err := a.OpenStore(ctx)
		if err != nil {
			return false, err
		}
		return release.TrashRetired(ctx, store, provisionTickConfig(a.Getenv).ReleasePub, account, app)
	}, Invalidate: a.Service.InvalidateDutyHolder, PageIdentity: pageDeparturePending, Page: func(ctx context.Context, d registry.HADeparture, hosts []provision.DepartureHost) error {
		messages := []string{fmt.Sprintf("Duties from box %s have not been recovered. The scan will retry automatically. Check the box's wake state before removing its records.", d.Box.Ref)}
		for _, h := range hosts {
			if h.Kind != "sidecar" || h.HA {
				if h.Placement != a.Self.Scope.Placement {
					messages = append(messages, fmt.Sprintf("host=%s code=placement", h.Host))
					continue
				}
				policy := LocalPolicy{Scope: a.Self.Scope, Pools: provisionTickConfig(a.Getenv).Pools, Inbound: provisionTickConfig(a.Getenv).Inbound}
				if CanAdopt(h, policy) {
					messages = append(messages, fmt.Sprintf("host=%s code=unsupported_wake", h.Host))
					continue
				}
				pool := h.Pool
				if pool == "" {
					pool = "shared"
				}
				messages = append(messages, fmt.Sprintf("Duties for instance %s need a box that serves pool %s. Recovery is incomplete.", h.Host, pool))
				continue
			}
			messages = append(messages, fmt.Sprintf("Duties for sidecar %s cannot be recovered by this version. Keep the departure records. The departure stays open. Upgrading alone will not recover the sidecar.", h.Host))
		}
		return PageOperator(ctx, alerting.LevelWarning, fmt.Sprintf("Duties from box %s need attention", d.Box.Ref), strings.Join(messages, "\n"))
	}})
	if err != nil {
		return fail("controller", err)
	}
	metricsDepartures.Store(c)
	var queueError error
	makeQueue := a.MakeQueue
	if makeQueue == nil {
		queueError = awsterminations.ValidateURL(a.Getenv(departureQueueEnv), departureCloud(a.Self))
		makeQueue = func(ctx context.Context) (hadeparture.Queue, error) {
			if queueError != nil {
				return nil, queueError
			}
			cfg, err := rootaws.LoadDefaultConfig(ctx, awsconfig.WithRegion(a.Self.Scope.CloudRegion), awsconfig.WithRetryMaxAttempts(1))
			if err != nil {
				return nil, err
			}
			return awsterminations.New(ctx, cfg, a.Getenv(departureQueueEnv), departureCloud(a.Self))
		}
	}
	queue := func(ctx context.Context) (hadeparture.Queue, error) {
		if _, err := repo.store(ctx); err != nil {
			return nil, err
		}
		if _, err := a.ProofStore(ctx, a.Self.Scope.DataBucket, a.Self.Scope.CloudRegion); err != nil {
			return nil, err
		}
		return makeQueue(ctx)
	}
	a.Backend.Page = PageOperator
	a.Confirmer.OnConfirmed = c.confirmed
	a.Backend.TerminationProofs = &lease.TerminationProofAdapter{Cache: cache, Confirmer: a.Confirmer, Resolve: repo.Proof, Lifetime: func(ctx context.Context, bucket, prefix, region string) (string, error) {
		if bucket != a.Backend.Cfg.Bucket || region != a.Backend.Cfg.Region {
			return "", errDepartureScope
		}
		host := strings.TrimPrefix(prefix, strings.Trim(a.Backend.Cfg.Prefix, "/")+"/")
		if a.Backend.Cfg.Prefix == "" {
			host = prefix
		}
		host = strings.TrimSuffix(host, "/")
		if activator.HibernatePrefix(a.Backend.Cfg.Prefix, host) != prefix || !provision.ValidHostShape(host) {
			return "", errDepartureScope
		}
		return a.Backend.TerminationLifetime(ctx, host)
	}}
	a.Service.AdoptionIdentity = func(ctx context.Context, ref, iid string) (bool, error) {
		o, known, err := repo.Resolve(ctx, ref, iid)
		return known && o.Known && !o.PlacementNull && o.Box.Account == a.Self.Account && o.Box.Scope == a.Self.Scope, err
	}
	c.cfg.ValidateSuccessor = a.Service.AdoptionIdentity
	c.cfg.Adopt = func(ctx context.Context, h provision.DepartureHost, d registry.HADeparture, v hafresh.View) (activator.AdoptResult, error) {
		ctx, done, allowed := c.beginWork(ctx)
		if !allowed {
			return activator.Deferred, errDeparturePending
		}
		defer done()
		rt, err := a.Registry.Get(h.Host)
		if err != nil {
			return activator.Deferred, err
		}
		if rt == nil || rt.Account != h.Account || rt.App != h.App || rt.Pool != h.Pool || rt.Region != h.Placement {
			return activator.Deferred, registry.ErrHAChanged
		}
		pair := registry.Pair{Incarnation: rt.Incarnation, ServingSeq: rt.ServingSeq}
		duty, ok, err := a.Registry.HADuty(h.Host, h.Lifetime)
		if err != nil {
			return activator.Deferred, err
		}
		if !ok {
			bound, e := a.Registry.BindHADuty(ctx, h.Host, pair, h.Lifetime, duty.Revision)
			if e != nil || !bound {
				return activator.Deferred, errors.Join(e, registry.ErrHAChanged)
			}
			duty, err = a.Registry.LoadDuty(ctx, h.Host, h.Lifetime)
			if err != nil {
				return activator.Deferred, err
			}
		}
		return a.Service.AdoptHost(ctx, *rt, activator.Adoption{Departure: d.ID, Ref: d.Box.Ref, IID: d.Box.InstanceID, Lifetime: h.Lifetime, Pair: pair, Revision: duty.Revision, Observed: v, ScanObservation: true})
	}
	a.Service.OnDepartureSuspect = c.Suspect
	life, err := c.Start(ctx, queue)
	if err != nil {
		return c, life, err
	}
	if queueError != nil {
		return c, life, &hadeparture.InitError{Stage: "queue_setting", Err: queueError}
	}
	return c, life, nil
}

func departureInventorySnapshot(inventory *provision.DepartureInventory) provision.InventorySnapshot {
	s := inventory.Snapshot()
	if view := armedRecordView.Load(); view != nil {
		if sn := view.Snapshot(); sn != nil && !strings.HasPrefix(s.Generation, fmt.Sprintf("%d/", sn.Epoch)) {
			s.Complete = false
		}
	}
	return s
}

// pageDeparturePending is the controller's PageIdentity. The page-once path
// records delivery, so "no sink" must not read as sent (alerting.PageDelivered).
func pageDeparturePending(ctx context.Context, h registry.HAPendingTermination, code string) error {
	return alerting.PageDelivered(ctx, alerting.LevelWarning, "ha_departure_pending", fmt.Sprintf("code=%s account=%s region=%s iid=%s", code, h.Account, h.Region, h.IID))
}
