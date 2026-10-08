package console

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// ConfigureClaimRuntime builds the enabled runtime exactly once, after
// NewServer and before any Start* goroutine or handler can run. It replaces
// every raw handle in s.cfg with its boundary; the raw bucket survives only
// inside the ControlWriter and the boundary's private fields.
func (s *Server) ConfigureClaimRuntime(ctx context.Context) error {
	if !s.cfg.HostClaim {
		return nil
	}
	if s.cfg.Releases == nil || s.cfg.DBVersions == nil || s.cfg.Bucket == "" || s.cfg.HostConsoleID == "" || len(s.cfg.Key) == 0 || len(s.cfg.ReleasePub) == 0 {
		return hostops.ErrContract
	}
	if s.claimRuntimeConfigured {
		return hostops.ErrContract
	}
	raw := s.cfg.Releases
	control, err := hostops.NewControlWriter(raw, s.cfg.ReleasePub, time.Now)
	if err != nil {
		return err
	}
	check, err := hostops.NewProductionMutationCheck(raw, control)
	if err != nil {
		return err
	}
	records, err := hostops.NewConditionalRecordStore(raw, s.cfg.ReleasePub)
	if err != nil {
		return err
	}
	data, err := hostops.NewObservedMutationBoundary(true, records, check, s.claimMutationObserver)
	if err != nil {
		return err
	}
	var dataBuckets []string
	if s.cfg.HibernateBucket != "" && s.cfg.HibernateBucket != s.cfg.Bucket {
		dataBuckets = append(dataBuckets, s.cfg.HibernateBucket)
	}
	versions, err := hostops.NewVersionedBoundary(true, s.cfg.DBVersions, raw, control, s.cfg.Bucket, dataBuckets, s.claimMutationObserver)
	if err != nil {
		return err
	}
	guard := backendGuard{data: data, control: control, observe: s.claimBackendObserver, deployment: s.cfg.StoreDeployment}

	d := hostactors.Directory{Store: data, PublicKey: s.cfg.ReleasePub, Bucket: s.cfg.Bucket}
	roster, err := d.Read(ctx)
	if err != nil {
		return err
	}
	self, ok := roster.Roster.Consoles[s.cfg.HostConsoleID]
	if !ok || len(self.Namespaces) != 1 {
		return hostops.ErrContract
	}
	if err = s.store.migrateClaimAppIdentity(); err != nil {
		return err
	}
	a := &hostops.ProductionAuthority{Store: data, Control: control, Directory: d, Now: time.Now, ConsoleID: s.cfg.HostConsoleID, Enrollment: self.Enrollment, Namespace: self.Namespaces[0], Signer: release.RootSigner(s.cfg.Key)}
	a.Backfill = &hostops.Backfill{Store: data, Directory: d}
	a.Evidence = hostactors.ExactEvidence{PublicKey: s.cfg.ReleasePub, Store: data, Boxes: d.PrivateBoxReport, Self: s.localHostReport}
	c := hostops.Controller{Store: data, Control: control, Authority: a, Now: time.Now, NewID: claimOperationID}
	owner := hostops.RegistrationOwner{Console: s.cfg.HostConsoleID, Enrollment: self.Enrollment, Controller: claimOperationID()}
	if owner.Controller == "" {
		return hostops.ErrContract
	}

	if err = hostops.BindMutationRunner(data, control, owner, s.mutationAppID); err != nil {
		return err
	}
	if err = s.store.bindClaimSQLMutations(data); err != nil {
		return err
	}
	// From here on no field of s.cfg refers to a raw handle.
	s.cfg.Releases = data
	if s.cfg.WakeRetryReset != nil {
		door := *s.cfg.WakeRetryReset
		door.Claims = data
		s.cfg.WakeRetryReset = &door
	}
	s.rebindGeoipStore()
	s.cfg.DBVersions = versions
	s.cfg.StoreProvisioner = newClaimStoreProvisioner(s.cfg.StoreProvisioner, guard)
	s.cfg.StoreScanner = newClaimStoreScanner(s.cfg.StoreScanner, guard)
	s.cfg.MailProvisioner = newClaimMailProvisioner(s.cfg.MailProvisioner, guard)
	s.cfg.DNSWriter = newClaimDNSWriter(s.cfg.DNSWriter, guard)

	purge := &ClaimPurgeCoordinator{Server: s, Controller: c, Authority: a, Versions: versions, ControlBucket: s.cfg.Bucket, Owner: owner}
	placement := &ClaimPlacementCoordinator{Server: s, Controller: c, Authority: a, Owner: owner}
	s.cfg.ClaimAuthority = a
	s.cfg.HostClaimOps = &c
	s.cfg.ClaimPurge = purge
	s.cfg.ClaimPlacement = placement
	s.claimOwner = owner
	s.claimRuntimeConfigured = true
	s.cfg.HostClaimRecovery = &hostops.Recovery{
		Controller:   c,
		SweepRecords: func(ctx context.Context) error { return c.SweepAllRecords(ctx) },
		SweepPurges: func(ctx context.Context) error {
			scanErr := hostops.SweepAllPurges(ctx, c.Store, func(ctx context.Context, app hostops.App, p hostops.Purge) error {
				adm, err := hostops.ReadCanonicalAdmission(ctx, c.Store, app.Account, app.Name)
				if err != nil {
					return err
				}
				j, _, err := hostops.ReadPurgeJournal(ctx, c.Store, app.Account, app.Name, p.ID, adm.Value.AppID)
				if err != nil {
					return err
				}
				return purge.Resume(ctx, app.Account, app.Name, j.ID, j.AppID)
			})
			return errors.Join(scanErr, s.SweepClaimPurgeRequests(ctx))
		},
		Purge: func(ctx context.Context, obs hostclaim.Observed) error {
			if obs.Claim == nil {
				return hostops.ErrIdentity
			}
			if obs.Claim.Holder == nil {
				return hostops.ErrPending
			}
			h := obs.Claim.Holder
			adm, err := hostops.ReadCanonicalAdmission(ctx, c.Store, h.Account, h.App)
			if err != nil {
				return err
			}
			j, _, err := hostops.ReadPurgeJournal(ctx, c.Store, h.Account, h.App, obs.Claim.Op.ID, adm.Value.AppID)
			if err != nil {
				return err
			}
			return purge.Resume(ctx, h.Account, h.App, j.ID, j.AppID)
		},
		Placement: func(ctx context.Context, obs hostclaim.Observed) error {
			if obs.Claim == nil || obs.Claim.Holder == nil {
				return hostops.ErrIdentity
			}
			h := obs.Claim.Holder
			return placement.Resume(ctx, h.Account, h.App, obs.Claim.Op.Intent["app_id"], obs.Claim.Op.ID)
		},
		SweepAdmissions: s.SweepClaimAdmissions,
	}
	return nil
}

func (s *Server) SweepClaimAdmissions(ctx context.Context) error {
	if !s.cfg.HostClaim {
		return nil
	}
	c := s.cfg.HostClaimOps
	if c == nil || c.Control == nil || s.cfg.ClaimPlacement == nil || s.cfg.ClaimPurge == nil {
		return hostops.ErrContract
	}
	// A projection error on one console row must not stop independent
	// canonical operations on every other app.
	identityErr := s.SweepClaimAppIdentities(ctx)
	apps, err := hostops.Apps(ctx, c.Store)
	if err != nil {
		return errors.Join(identityErr, err)
	}
	all := []error{identityErr}
	for _, app := range apps {
		if err := s.sweepOneClaimAdmission(ctx, app); err != nil && !errors.Is(err, hostops.ErrPending) {
			all = append(all, err)
		}
	}
	return errors.Join(all...)
}

func (s *Server) sweepOneClaimAdmission(ctx context.Context, app hostops.App) error {
	c := s.cfg.HostClaimOps
	a, err := hostops.ReadCanonicalAdmission(ctx, c.Store, app.Account, app.Name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	appID := a.Value.AppID
	if op := a.Value.Op; op != nil {
		switch op.Kind {
		case hostops.OpAppMutation:
			if hostops.IsRestoreOp(op) {
				// Review P2-4: a receipt-bound restore is finished from the
				// receipt (prepared receipt with no effect included); a
				// receipt-less one is AbandonRestore's (sql-work), which
				// never settles an issued or uncertain effect.
				return s.reconcileClaimRestore(ctx, app.Account, app.Name, appID)
			}
			// Mail members reopen only after their gate is released or
			// reconciled (RecoverMutation's mail branch).
			return c.Control.RecoverMutation(ctx, app.Account, app.Name, appID, op.ID)
		case hostops.OpPlacing:
			return s.cfg.ClaimPlacement.Resume(ctx, app.Account, app.Name, appID, op.ID)
		case hostops.OpPurging:
			return s.cfg.ClaimPurge.Resume(ctx, app.Account, app.Name, op.ID, appID)
		case hostops.OpDeleting:
			// Resume auxiliary cleanup even after the host claim became free.
			return s.retireClaimHostRecord(ctx, provision.RetireRef{Account: app.Account, App: app.Name, Host: op.Intent["host"], Family: op.Intent["family"], Name: op.Intent["name"], Incarnation: op.Intent["incarnation"], By: "console-recovery"})
		default:
			return hostops.ErrContract
		}
	}
	var all []error
	for id := range a.Value.Registrations {
		if err := c.Control.SettleRegistration(ctx, app.Account, app.Name, appID, id, c.Now()); err != nil && !errors.Is(err, hostops.ErrPending) {
			all = append(all, err)
		}
	}
	return errors.Join(all...)
}
