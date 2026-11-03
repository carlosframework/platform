package console

import (
	"context"
	"database/sql"
	"errors"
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
var errManagedJoiningDrain = errors.New("this managed box is still joining. wait until it is ready before draining it")

const msgManagedBYO = "this action is unavailable for managed fleets"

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
			return errManagedPreparation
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
			return errManagedPreparation
		}
		s.hosts.state, s.hosts.etag = st, next
		return nil
	}
	return errManagedPreparation
}

func validManagedRequest(r managedRequest) bool {
	return managedRequestID.MatchString(r.RequestID) && r.Boxes > 0 && release.ValidAccount(r.Account) && registry.ValidTunnelName(r.Fleet) && (r.Kind == "create" || r.Kind == "add") && r.Region != "" && r.Size != ""
}

// reserveManagedFleet is the authenticated door's admission core. Request
// aliases are resolved before provider/config gates or claiming a new name.
func (s *Server) reserveManagedFleet(ctx context.Context, r managedRequest) (managedOp, []managedBox, bool, error) {
	if !validManagedRequest(r) {
		return managedOp{}, nil, false, managedRefusal(400, "invalid managed fleet request", "")
	}
	defer s.lockFleet(r.Fleet)()
	if op, bs, found, e := s.store.lookupManagedRequest(ctx, r); found || e != nil {
		return op, bs, found, e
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
	snap, e := s.managedSnapshot(ctx)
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

func (s *Server) prepareManagedFleet(ctx context.Context, op managedOp, boxes []managedBox) (result error) {
	defer func() {
		if result != nil {
			_, _ = s.store.db.ExecContext(context.WithoutCancel(ctx), `UPDATE managed_ops SET error=CASE WHEN error='' THEN 'managed_preparation_failed' ELSE error END WHERE id=? AND account=? AND fleet=? AND state='open'`, op.ID, op.Account, op.Fleet)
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
	if complete, err := s.store.managedPreparationComplete(ctx, op); err != nil || complete {
		return err
	}
	deadline := op.PreparationStartedAt.Add(30 * time.Minute)
	expired := func() error {
		if !time.Now().Before(deadline) {
			if e := s.store.failManagedPreparation(context.WithoutCancel(ctx), op); e != nil {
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
		return e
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
		_, err := c.ExecContext(ctx, `UPDATE managed_ops SET error='' WHERE id=? AND account=? AND fleet=? AND state='open' AND error='managed_preparation_failed'`, op.ID, op.Account, op.Fleet)
		return err
	})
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
	seal, created, e := openConnectorSeal(s.cfg.AlertSealKeyPath)
	if e != nil {
		return fleetstore.Credentials{}, errManagedPreparation
	}
	info, statErr := os.Stat(s.cfg.AlertSealKeyPath)
	if statErr != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return fleetstore.Credentials{}, errManagedPreparation
	}
	var secret []byte
	if !created && len(sealed) > 0 {
		secret, e = seal.Open(sealed)
	}
	if created || e != nil || len(secret) == 0 || id == "" {
		if s.cfg.ManagedStorage == nil {
			return fleetstore.Credentials{}, errManagedPreparation
		}
		cred, e := s.cfg.ManagedStorage.RotateFleetCredentials(ctx, fleet, keep)
		if e != nil || cred.ID == "" || len(cred.Secret) == 0 {
			return fleetstore.Credentials{}, errManagedPreparation
		}
		sealed, e = seal.Seal(cred.Secret)
		if e != nil {
			return fleetstore.Credentials{}, errManagedPreparation
		}
		_, e = s.store.db.ExecContext(ctx, `UPDATE managed_fleet_storage SET credential_id=?,credential_sealed=? WHERE fleet=? AND account=?`, cred.ID, sealed, fleet, account)
		if e != nil {
			return fleetstore.Credentials{}, e
		}
		id, secret = cred.ID, cred.Secret
	}
	if deliver {
		_, e = s.store.db.ExecContext(ctx, `UPDATE managed_fleet_storage SET delivered_key_id=? WHERE fleet=? AND account=?`, id, fleet, account)
		if e != nil {
			return fleetstore.Credentials{}, e
		}
	}
	return fleetstore.Credentials{ID: id, Secret: secret}, nil
}

// Resolve lazily so an unavailable registry does not prevent console startup.
type managedRegistryPath string

func (p managedRegistryPath) GetFleet(name string) (*registry.Fleet, error) {
	r, e := openRegistry(string(p))
	if e != nil {
		return nil, e
	}
	return r.GetFleet(name)
}
func (p managedRegistryPath) ListFleetBoxes(name string) ([]registry.FleetBox, error) {
	r, e := openRegistry(string(p))
	if e != nil {
		return nil, e
	}
	return r.ListFleetBoxes(name)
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
	if _, err = s.store.db.ExecContext(ctx, `UPDATE managed_fleet_storage SET delivered_key_id=? WHERE fleet=? AND account=?`, id, fleet, account); err != nil {
		return fleetstore.Credentials{}, errManagedPreparation
	}
	return fleetstore.Credentials{ID: id, Secret: secret}, nil
}
