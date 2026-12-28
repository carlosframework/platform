package console

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/fleetstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// COPY: safe preparation codes and refusal messages await controller review.
var errManagedPreparation = errors.New("managed_preparation_failed")

// errManagedHistoryUnavailable is an admission failure that may pass on a
// retry (the history store could not be read or written, or every CAS
// attempt lost). Closed, invalidated or latched history is permanent.
var errManagedHistoryUnavailable = fmt.Errorf("%w: history unavailable", errManagedPreparation)
var errManagedJoiningDrain = errors.New("this managed box is still joining. wait until it is ready before draining it")

const msgManagedBYO = "this action is unavailable for managed fleets"

// COPY: the needs-operator state, its reason code and the add refusal await
// controller review. A rotation found a delivered key other than keep still
// live; only an operator deleting it in IAM resolves that.
const managedNeedsOperator = "needs-operator"
const managedReasonDeliveredKeyLive = "delivered_key_other_than_keep_still_live"
const msgManagedNeedsOperator = "this fleet needs an operator (needs-operator): an access key delivered to an earlier box, other than the key boxes use now, is still live. an operator must delete that key in IAM before boxes can be added"

var errManagedNeedsOperator = errors.New(managedReasonDeliveredKeyLive)

// COPY: the keep-key reason code and refusal await controller review. A
// complete key listing proved the key boxes use absent (2b-1 carry C2): it
// was deleted outside the console. Minting a replacement is 2c key
// replacement, so the fleet waits for an operator rather than holding
// silently.
const managedReasonKeepKeyMissing = "fleet_access_key_missing"
const msgManagedKeepKeyMissing = "this fleet needs an operator (needs-operator): the access key this fleet's boxes use no longer exists in IAM. boxes cannot be added until the fleet is given a new key, which the console cannot do yet"

var errManagedKeepKeyMissing = fmt.Errorf("%w: %s", errManagedNeedsOperator, managedReasonKeepKeyMissing)

// COPY: the deactivated-key reason code and refusal await controller
// review. A complete listing shows the key boxes use deactivated in IAM
// (Fable F P2-2). Nothing reactivates or replaces it; reactivating it in
// IAM lets the next add's rotation clear the state.
const managedReasonKeepKeyInactive = "fleet_access_key_inactive"
const msgManagedKeepKeyInactive = "this fleet needs an operator (needs-operator): the access key this fleet's boxes use is deactivated in IAM. an operator must make it active again before boxes can be added"

var errManagedKeepKeyInactive = fmt.Errorf("%w: %s", errManagedNeedsOperator, managedReasonKeepKeyInactive)

// The unknown-key reason code and refusal (approved by Paul, 2026-12-27). The
// fleet's IAM user has a key this console has no record of delivering, which
// a box may hold (#2157).
const managedReasonUnknownKeyLive = "unrecorded_fleet_access_key"
const msgManagedUnknownKeyLive = "this fleet needs an operator (needs-operator): it has an access key the console has no record of. an operator must check that key before boxes can be added"

var errManagedUnknownKeyLive = fmt.Errorf("%w: %s", errManagedNeedsOperator, managedReasonUnknownKeyLive)

// managedNeedsOperatorReason is the reason code and refusal for a
// needs-operator error; both are the delivered-key ones unless err is one
// of the more specific errors.
func managedNeedsOperatorReason(err error) (reason, msg string) {
	if errors.Is(err, errManagedUnknownKeyLive) {
		return managedReasonUnknownKeyLive, msgManagedUnknownKeyLive
	}
	if errors.Is(err, errManagedKeepKeyMissing) {
		return managedReasonKeepKeyMissing, msgManagedKeepKeyMissing
	}
	if errors.Is(err, errManagedKeepKeyInactive) {
		return managedReasonKeepKeyInactive, msgManagedKeepKeyInactive
	}
	return managedReasonDeliveredKeyLive, msgManagedNeedsOperator
}

// Caller holds the fleet lock. Holding the history mutex through the CAS
// makes a local invalidation win regardless of which writer arrives first.
func (s *Server) admitManagedHistory(ctx context.Context, f registry.Fleet, label string) error {
	if !f.Managed || !registry.ValidTunnelName(f.Name) || f.Bucket == "" || (label != "" && !registry.ValidTunnelName(label)) {
		return errManagedPreparation
	}
	s.hosts.mu.Lock()
	defer s.hosts.mu.Unlock()
	if s.hosts.latched != "" || s.hosts.state.Mode == provision.HostsModeInvalidated || s.cfg.Releases == nil {
		return errManagedPreparation
	}
	for attempts := 0; attempts < 8; attempts++ {
		st, tag, e := provision.ReadHostsState(ctx, s.cfg.Releases)
		if e != nil {
			return errManagedHistoryUnavailable
		}
		if st.Mode == provision.HostsModeIncomplete {
			return nil
		}
		key := "fleet:" + f.Name
		if st.Mode != provision.HostsModeActive || slices.Contains(st.Closed, key) {
			return errManagedPreparation
		}
		union := func(xs []string, x string) []string {
			if !slices.Contains(xs, x) {
				return append(xs, x)
			}
			return xs
		}
		st.Examined = union(st.Examined, key)
		if st.FleetTargets == nil {
			st.FleetTargets = map[string][]string{}
		}
		st.FleetTargets[key] = union(st.FleetTargets[key], "bucket:"+f.Bucket)
		if label != "" {
			st.FleetTargets[key] = union(st.FleetTargets[key], "box:fleet/"+f.Name+"/"+label)
		}
		st.At = time.Now().UTC()
		next, e := provision.WriteHostsState(ctx, s.cfg.Releases, st, tag)
		if errors.Is(e, release.ErrCASConflict) {
			continue
		}
		if e != nil {
			// It may have landed: a first read of the mode still out is made
			// again (lockHosts).
			s.hosts.forgets++
			return errManagedHistoryUnavailable
		}
		s.hosts.state, s.hosts.etag = st, next
		return nil
	}
	return errManagedHistoryUnavailable
}

func validManagedRequest(r managedRequest) bool {
	return managedRequestID.MatchString(r.RequestID) && r.Boxes > 0 && release.ValidAccount(r.Account) && registry.ValidTunnelName(r.Fleet) && (r.Kind == "create" || r.Kind == "add") && r.Region != "" && r.Size != ""
}

// reserveManagedFleet is the authenticated door's admission core. Request
// aliases are resolved before provider/config gates or claiming a new name.
func (s *Server) reserveManagedFleet(ctx context.Context, r managedRequest) (managedOp, []managedBox, bool, error) {
	return s.reserveManagedFleetChecked(ctx, r, nil)
}

// reserveManagedFleetChecked is reserveManagedFleet with check, nil for
// none, asked under the fleet's lock for a request not seen before and
// before anything is written.
func (s *Server) reserveManagedFleetChecked(ctx context.Context, r managedRequest, check func() error) (managedOp, []managedBox, bool, error) {
	if !validManagedRequest(r) {
		return managedOp{}, nil, false, managedRefusal(400, "invalid managed fleet request", "")
	}
	// The account's deletion holds this lock from its check for managed
	// boxes to its last write, so a reservation is either seen by that check
	// or finds the account retired below.
	defer s.lockPlatformLifecycle(r.Account)()
	// A replay is answered before the account's places are read.
	if op, bs, found, e := s.store.lookupManagedRequest(ctx, r); found || e != nil {
		return op, bs, found, e
	}
	acct, e := s.store.AccountBySqidContext(ctx, r.Account)
	if e != nil {
		return managedOp{}, nil, false, managedRefusal(503, msgManagedAccountUnreadable, "")
	}
	if acct != nil {
		places, release, e := s.holdBoxPlaces(ctx, acct, time.Now())
		if e != nil {
			return managedOp{}, nil, false, e
		}
		defer release()
		r.Places = places
	} else if s.boxPlacesNeeded() {
		r.Places = &boxPlaces{} // an account that isn't there paid for nothing
	}
	defer s.lockFleet(r.Fleet)()
	if op, bs, found, e := s.store.lookupManagedRequest(ctx, r); found || e != nil {
		return op, bs, found, e
	}
	snap, e := s.managedSnapshot(ctx)
	if e != nil {
		return managedOp{}, nil, false, managedRefusal(503, "managed configuration is unavailable", "")
	}
	if retired, e := s.managedAccountRetired(ctx, r.Account); e != nil {
		return managedOp{}, nil, false, managedRefusal(503, msgManagedAccountUnreadable, "")
	} else if retired {
		return managedOp{}, nil, false, managedRefusal(409, msgManagedAccountDeleted, "")
	}
	if !snap.allowsAccount(r.Account) {
		return managedOp{}, nil, false, managedRefusal(403, managedAccountDenied, "")
	}
	if check != nil {
		if e := check(); e != nil {
			return managedOp{}, nil, false, e
		}
	}
	reg, e := openRegistry(s.cfg.Registry)
	if e != nil {
		return managedOp{}, nil, false, e
	}
	created := false
	if r.Kind == "create" {
		var ref *doorRefusal
		created, ref, e = s.createFleetAboveTheFloor(ctx, func() (bool, error) {
			return reg.CreateFleet(registry.Fleet{Name: r.Fleet, Account: r.Account, Managed: true})
		})
		if ref != nil {
			return managedOp{}, nil, false, managedRefusal(ref.Status, ref.Msg, "")
		}
		if e != nil {
			return managedOp{}, nil, false, e
		}
	}
	cleanup := func() {
		if created {
			var n int
			if e := s.store.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM managed_ops WHERE fleet=?) + (SELECT count(*) FROM managed_boxes WHERE fleet=?)`, r.Fleet, r.Fleet).Scan(&n); e == nil && n == 0 {
				_, _ = reg.DeleteEmptyManagedFleet(r.Fleet, r.Account)
			}
		}
	}
	f, e := reg.GetFleet(r.Fleet)
	if e != nil {
		cleanup()
		return managedOp{}, nil, false, e
	}
	if f == nil || !f.Managed || f.Account != r.Account {
		cleanup()
		return managedOp{}, nil, false, managedRefusal(409, "fleet name is unavailable", "")
	}
	if r.Kind == "create" && !created {
		var n int
		e = s.store.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM managed_ops WHERE fleet=?) + (SELECT count(*) FROM managed_boxes WHERE fleet=?)`, r.Fleet, r.Fleet).Scan(&n)
		bs, be := reg.ListFleetBoxes(r.Fleet)
		if e != nil || be != nil || n != 0 || len(bs) != 0 || f.Bucket != "" {
			return managedOp{}, nil, false, managedRefusal(409, "fleet name is unavailable", "")
		}
	}
	if s.cfg.ManagedCompute == nil || s.cfg.ManagedStorage == nil {
		cleanup()
		return managedOp{}, nil, false, managedRefusal(503, "managed providers are unavailable", "")
	}
	if e = s.managedRecheckCredentials(ctx, r.Fleet, r.Account); e != nil {
		cleanup()
		return managedOp{}, nil, false, e
	}
	snap, e = s.managedSnapshot(ctx)
	if e != nil {
		cleanup()
		return managedOp{}, nil, false, managedRefusal(503, "managed configuration is unavailable", "")
	}
	key, _, e := openManagedEnrolKey(s.cfg.AlertSealKeyPath)
	if e != nil {
		cleanup()
		return managedOp{}, nil, false, errManagedPreparation
	}
	op, bs, existing, e := s.store.ReserveManaged(ctx, r, snap, s.cfg.ManagedDeployment, time.Now().UTC(), func(token string) (string, error) { _, hash := deriveManagedEnrolToken(key, token); return hash, nil })
	if e != nil {
		cleanup()
	}
	if e == nil {
		s.wakeManagedFleets()
	}
	return op, bs, existing, e
}

// managedClearPreparationError clears only the transient preparation error
// of the matching open operation; every other error survives.
const managedClearPreparationError = `UPDATE managed_ops SET error='' WHERE id=? AND account=? AND fleet=? AND state='open' AND error=?`

func (s *Server) prepareManagedFleet(ctx context.Context, op managedOp, boxes []managedBox) (result error) {
	defer func() {
		// Prepared storage is never newly marked with the transient error,
		// e.g. by a pass cancelled after an earlier pass finished preparing.
		if result != nil {
			_, _ = s.store.db.ExecContext(context.WithoutCancel(ctx), `UPDATE managed_ops SET error=CASE WHEN error='' THEN ? ELSE error END WHERE id=? AND account=? AND fleet=? AND state='open' AND NOT EXISTS (SELECT 1 FROM managed_fleet_storage WHERE fleet=? AND account=? AND prepared=1)`, errManagedPreparation.Error(), op.ID, op.Account, op.Fleet, op.Fleet, op.Account)
		}
	}()
	defer s.lockFleet(op.Fleet)()
	// Never trust a caller's stale deadline or operation state.
	stored, e := scanManagedOp(s.store.db.QueryRowContext(ctx, `SELECT `+managedOpCols+` FROM managed_ops WHERE id=? AND account=? AND fleet=?`, op.ID, op.Account, op.Fleet))
	if e != nil {
		return e
	}
	op = stored
	if op.State != "open" {
		return errManagedPreparation
	}
	if complete, err := s.store.managedPreparationComplete(ctx, op); err != nil {
		return err
	} else if complete {
		// Prepared storage still needs a usable credential: a lost seal is
		// recovered here, before this operation's boxes launch.
		if _, err = s.managedCredentialsHeld(ctx, op.Fleet, op.Account, false); err != nil {
			return s.managedCredentialRefusal(ctx, op, err)
		}
		_, err = s.store.db.ExecContext(ctx, managedClearPreparationError, op.ID, op.Account, op.Fleet, errManagedPreparation.Error())
		return err
	}
	deadline := op.PreparationStartedAt.Add(30 * time.Minute)
	expired := func() error {
		if !time.Now().Before(deadline) {
			if e := s.store.failManagedPreparation(context.WithoutCancel(ctx), op, "managed_preparation_timeout"); e != nil {
				return e
			}
			return errManagedPreparation
		}
		return nil
	}
	if e = expired(); e != nil {
		return e
	}
	if s.cfg.ManagedStorage == nil {
		return errManagedPreparation
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	reg, e := openRegistry(s.cfg.Registry)
	if e != nil {
		return e
	}
	f, e := reg.GetFleet(op.Fleet)
	if e != nil {
		return e
	}
	if f == nil || !f.Managed || f.Account != op.Account {
		return errManagedPreparation
	}
	var saved fleetstore.FleetStorage
	var owner string
	e = s.store.db.QueryRowContext(ctx, `SELECT account,bucket,region FROM managed_fleet_storage WHERE fleet=?`, op.Fleet).Scan(&owner, &saved.Bucket, &saved.Region)
	if e != nil && e != sql.ErrNoRows {
		return e
	}
	if e == nil && owner != op.Account {
		return errManagedPreparation
	}
	region := op.Region
	if saved.Region != "" {
		region = saved.Region
	}
	got, e := s.cfg.ManagedStorage.EnsureFleetStorage(ctx, op.Fleet, region)
	if timeout := expired(); timeout != nil {
		return timeout
	}
	if e != nil {
		return errManagedPreparation
	}
	if got.Bucket == "" || got.Region != region || (saved.Bucket != "" && got != saved) || (f.Bucket != "" && f.Bucket != got.Bucket) {
		return errManagedPreparation
	}
	_, e = s.store.db.ExecContext(ctx, `INSERT INTO managed_fleet_storage(fleet,account,bucket,region) VALUES(?,?,?,?) ON CONFLICT(fleet) DO NOTHING`, op.Fleet, op.Account, got.Bucket, got.Region)
	if e != nil {
		return e
	}
	// Check even a conflict: another owner or different persisted storage is
	// never overwritten, including after an ambiguous provider result.
	e = s.store.db.QueryRowContext(ctx, `SELECT account,bucket,region FROM managed_fleet_storage WHERE fleet=?`, op.Fleet).Scan(&owner, &saved.Bucket, &saved.Region)
	if e != nil {
		return e
	}
	if owner != op.Account || saved != got {
		return errManagedPreparation
	}
	f.Bucket = got.Bucket
	if e = s.admitManagedHistory(ctx, *f, ""); e != nil {
		return e
	}
	ok, e := reg.SetManagedFleetBucket(f.Name, f.Account, f.Bucket)
	if e != nil {
		return e
	}
	if !ok {
		return errManagedPreparation
	}
	if e = s.writeFleetOwner(ctx, *f); e != nil {
		return errManagedPreparation
	}
	if _, e = s.managedCredentialsHeld(ctx, op.Fleet, op.Account, false); e != nil {
		return s.managedCredentialRefusal(ctx, op, e)
	}
	if e = expired(); e != nil {
		return e
	}
	// Storage on already reserved create boxes is filled only after all
	// preparation checks. Zero-box adds are allocated by the worker next.
	_, bs, e := s.store.ManagedFleet(ctx, op.Account, op.Fleet)
	if e != nil {
		return e
	}
	for _, b := range bs {
		if b.OpID == op.ID && b.State == "reserved" {
			next := b
			next.Storage = got
			ok, e := s.store.AdvanceManagedBox(ctx, b, next)
			if e != nil {
				return e
			}
			if !ok {
				return errManagedPreparation
			}
		}
	}
	if e = expired(); e != nil {
		return e
	}
	return s.store.managedTransaction(ctx, func(c *sql.Conn) error {
		if _, err := c.ExecContext(ctx, `UPDATE managed_fleet_storage SET prepared=1 WHERE fleet=? AND account=?`, op.Fleet, op.Account); err != nil {
			return err
		}
		_, err := c.ExecContext(ctx, managedClearPreparationError, op.ID, op.Account, op.Fleet, errManagedPreparation.Error())
		return err
	})
}

// managedCredentialRefusal closes an operation whose credential rotation
// stopped for an operator. Nothing has launched for it, so its reserved
// boxes are released; every other error stays a retryable failure.
func (s *Server) managedCredentialRefusal(ctx context.Context, op managedOp, err error) error {
	if errors.Is(err, errManagedNeedsOperator) {
		reason, _ := managedNeedsOperatorReason(err)
		if e := s.store.failManagedPreparation(context.WithoutCancel(ctx), op, reason); e != nil {
			return e
		}
	}
	return err
}

// The enrolment caller holds the fleet lock and persists the delivered ID
// before sending the response. Preparation seals without advancing that ID.
func (s *Server) managedFleetCredentials(ctx context.Context, fleet, account string) (fleetstore.Credentials, error) {
	return s.managedCredentialsHeld(ctx, fleet, account, true)
}
func (s *Server) managedCredentialsHeld(ctx context.Context, fleet, account string, deliver bool) (fleetstore.Credentials, error) {
	var id, keep string
	var sealed []byte
	e := s.store.db.QueryRowContext(ctx, `SELECT credential_id,credential_sealed,delivered_key_id FROM managed_fleet_storage WHERE fleet=? AND account=?`, fleet, account).Scan(&id, &sealed, &keep)
	if e != nil {
		return fleetstore.Credentials{}, e
	}
	seal, created, e := s.managedSeal()
	if e != nil {
		return fleetstore.Credentials{}, e
	}
	var secret []byte
	if !created && len(sealed) > 0 {
		secret, e = seal.Open(sealed)
	}
	if created || e != nil || len(secret) == 0 || id == "" {
		cred, e := s.rotateManagedCredentials(ctx, fleet, account, keep, seal)
		if e != nil {
			return fleetstore.Credentials{}, e
		}
		id, secret = cred.ID, cred.Secret
	}
	if deliver {
		if e = s.store.recordManagedDelivery(ctx, fleet, account, id); e != nil {
			return fleetstore.Credentials{}, e
		}
	}
	return fleetstore.Credentials{ID: id, Secret: secret}, nil
}

// managedSeal opens the connector seal for fleet credentials, which needs an
// exact regular 0600 key file.
func (s *Server) managedSeal() (*connectorSeal, bool, error) {
	seal, created, e := openConnectorSeal(s.cfg.AlertSealKeyPath)
	if e != nil {
		return nil, false, errManagedPreparation
	}
	info, statErr := os.Stat(s.cfg.AlertSealKeyPath)
	if statErr != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return nil, false, errManagedPreparation
	}
	return seal, created, nil
}

// rotateManagedCredentials runs under the caller's fleet lock, outside any
// SQL transaction. It never deletes a key. The provider sees every delivered
// ID; when one other than keep is still live, or any key this console has no
// record of delivering, it mints nothing and the fleet records
// needs-operator. A completed rotation is the proof that clears it.
//
// A missing delivery record is not proof that no box holds the key: a
// database restored from a backup taken before an enrolment has forgotten it
// (#2157). An empty machine listing is not proof either, because a listing
// can lag. So a mint whose answer was lost waits for an operator too.
func (s *Server) rotateManagedCredentials(ctx context.Context, fleet, account, keep string, seal *connectorSeal) (fleetstore.Credentials, error) {
	if s.cfg.ManagedStorage == nil {
		return fleetstore.Credentials{}, errManagedPreparation
	}
	delivered, e := s.store.managedDeliveredKeys(ctx, fleet, account)
	if e != nil {
		return fleetstore.Credentials{}, e
	}
	cred, e := s.cfg.ManagedStorage.RotateFleetCredentials(ctx, fleet, keep, delivered)
	var stuck error
	switch {
	case errors.Is(e, fleetstore.ErrUnknownKeyLive):
		stuck = errManagedUnknownKeyLive
	case errors.Is(e, fleetstore.ErrDeliveredKeyStillLive):
		stuck = errManagedNeedsOperator
	case keep != "" && errors.Is(e, fleetstore.ErrKeepKeyMissing):
		stuck = errManagedKeepKeyMissing
	case keep != "" && errors.Is(e, fleetstore.ErrKeepKeyInactive):
		stuck = errManagedKeepKeyInactive
	}
	if stuck != nil {
		reason, _ := managedNeedsOperatorReason(stuck)
		if _, e = s.store.db.ExecContext(ctx, `UPDATE managed_fleet_storage SET credential_state=?,credential_reason=? WHERE fleet=? AND account=?`, managedNeedsOperator, reason, fleet, account); e != nil {
			return fleetstore.Credentials{}, e
		}
		return fleetstore.Credentials{}, stuck
	}
	if e != nil || cred.ID == "" || len(cred.Secret) == 0 {
		return fleetstore.Credentials{}, errManagedPreparation
	}
	sealed, e := seal.Seal(cred.Secret)
	if e != nil {
		return fleetstore.Credentials{}, errManagedPreparation
	}
	_, e = s.store.db.ExecContext(ctx, `UPDATE managed_fleet_storage SET credential_id=?,credential_sealed=?,credential_state='',credential_reason='' WHERE fleet=? AND account=?`, cred.ID, sealed, fleet, account)
	if e != nil {
		return fleetstore.Credentials{}, e
	}
	return cred, nil
}

// managedRecheckCredentials runs under the fleet lock before an explicit add
// reserves anything. A fleet that needs an operator re-runs the delivered-key
// guard against the provider's complete key listing: still live is 409, a
// completed rotation clears the state and admission continues. Nothing polls.
func (s *Server) managedRecheckCredentials(ctx context.Context, fleet, account string) error {
	var state, keep string
	e := s.store.db.QueryRowContext(ctx, `SELECT credential_state,delivered_key_id FROM managed_fleet_storage WHERE fleet=? AND account=?`, fleet, account).Scan(&state, &keep)
	if e == sql.ErrNoRows {
		return nil
	}
	if e != nil || state != managedNeedsOperator {
		return e
	}
	seal, _, e := s.managedSeal()
	if e != nil {
		return e
	}
	call, cancel := context.WithTimeout(ctx, managedCallTimeout)
	defer cancel()
	_, e = s.rotateManagedCredentials(call, fleet, account, keep, seal)
	if errors.Is(e, errManagedNeedsOperator) {
		_, msg := managedNeedsOperatorReason(e)
		return managedRefusal(409, msg, "")
	}
	return e
}

// Resolve lazily so an unavailable registry does not prevent console startup.
type managedRegistryPath string

func (p managedRegistryPath) GetFleetContext(ctx context.Context, name string) (*registry.Fleet, error) {
	r, e := openRegistry(string(p))
	if e != nil {
		return nil, e
	}
	return r.GetFleetContext(ctx, name)
}
func (p managedRegistryPath) ListFleetBoxesContext(ctx context.Context, name string) ([]registry.FleetBox, error) {
	r, e := openRegistry(string(p))
	if e != nil {
		return nil, e
	}
	return r.ListFleetBoxesContext(ctx, name)
}

// Enrolment only opens the current sealed credential. Recovery/rotation stays
// with preparation; failure here consumes the claim and queues box cleanup.
func (s *Server) openManagedEnrolCredentials(ctx context.Context, fleet, account string) (fleetstore.Credentials, error) {
	var id string
	var sealed []byte
	if err := s.store.db.QueryRowContext(ctx, `SELECT credential_id,credential_sealed FROM managed_fleet_storage WHERE fleet=? AND account=? AND prepared=1`, fleet, account).Scan(&id, &sealed); err != nil {
		return fleetstore.Credentials{}, errManagedPreparation
	}
	seal, created, err := openConnectorSeal(s.cfg.AlertSealKeyPath)
	if err != nil || created || id == "" || len(sealed) == 0 {
		return fleetstore.Credentials{}, errManagedPreparation
	}
	secret, err := seal.Open(sealed)
	if err != nil || len(secret) == 0 {
		return fleetstore.Credentials{}, errManagedPreparation
	}
	if err = s.store.recordManagedDelivery(ctx, fleet, account, id); err != nil {
		return fleetstore.Credentials{}, errManagedPreparation
	}
	return fleetstore.Credentials{ID: id, Secret: secret}, nil
}
