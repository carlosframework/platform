package console

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"reflect"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
	"github.com/carlosframework/platform/internal/status"
)

// The token is reproducible after a console restart but never persisted.
func (s *Server) demoClaimVerifyToken(id string) (string, error) {
	if s.cfg.HostClaim || s.store.claimGated() || len(s.cfg.Key) != ed25519.PrivateKeySize || !demobuild.ValidJobID(id) {
		return "", errors.New(demoClaimUnavailable)
	}
	mac := hmac.New(sha256.New, s.cfg.Key.Seed())
	_, _ = mac.Write([]byte("carlos demo claim verify v1\n" + id))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

// Admission requires every ingress reader as well as every destination.
// Protocol 2's existing seeds floor excludes an older rollback binary.
func (s *Server) demoClaimSeedReady(ctx context.Context, region string) error {
	return s.demoClaimSeedGates(ctx, region).err()
}

func (s *Server) demoClaimSeedGates(ctx context.Context, region string) demoClaimGates {
	var gates demoClaimGates
	gates.check("host-claim", !s.cfg.HostClaim)
	gates.check("claim-gated", s.store == nil || !s.store.claimGated())
	gates.check("releases", s.cfg.Releases != nil)
	gates.check("seed-region", region == s.cfg.Region)
	gates.check("ha-region", !s.haCreate(region, ""))
	if s.cfg.Releases == nil {
		return gates
	}
	gates.check("seed-region", s.seedRegionReadyForEdges(ctx, region, false, nil, demoClaimEdge) == nil)
	floor, err := seeds.ReadFloor(ctx, s.cfg.Releases)
	gates.check("seed-floor", err == nil && floor != nil && floor.Min >= seeds.DemoClaimProtocol)
	if floor != nil {
		ok, err := seeds.ReleaseAtOrAbove(floor.MinRelease, floor.MinRelease)
		gates.check("seed-floor-release", ok && err == nil)
	}
	snap, err := s.liveEdges(ctx)
	gates.check("edges-evidence", err == nil && snap.EvidenceComplete() && len(snap.Files) != 0)
	counted, inRegion := 0, 0
	for _, f := range snap.Files {
		if !demoClaimEdge(f) {
			continue
		}
		counted++
		if s.homeRegionIn(f.Placement) == s.homeRegionIn(region) {
			inRegion++
			if floor != nil {
				gates.check("seed-floor-protocol", f.SeedsProtocol >= max(seeds.RequiredProtocol, floor.Min))
			}
			gates.check("edge-moves-floor:"+f.Box, (f.MovesFloorState == "" && f.MovesFloorGeneration == 0) || (f.SeedsFloorState == "accepted" && f.SeedsFloorGeneration != 0))
		}
		gates.check("edge-capability:"+f.Box, slices.Contains(f.Capabilities, seeds.DemoClaimCapability))
		gates.check("edge-protocol:"+f.Box, f.SeedsProtocol >= seeds.DemoClaimProtocol)
		if floor != nil {
			gates.check("edge-floor:"+f.Box, f.SeedsFloorMinRelease == floor.MinRelease)
			gates.check("edge-prev:"+f.Box, f.PrevRelease == "none" || f.PrevSeedsAllowedFor == floor.MinRelease)
		}
		gates.check("edge-floor-state:"+f.Box, (f.SeedsFloorState == "" && f.SeedsFloorGeneration == 0) || (f.SeedsFloorState == "accepted" && f.SeedsFloorGeneration != 0))
	}
	gates.check("no-shared-edges", counted != 0)
	gates.check("seed-region-edges", inRegion != 0)
	boxes, err := status.LoadBoxes(ctx, s.cfg.Releases)
	gates.check("box-status", err == nil)
	byLabel := map[string]status.Box{}
	dup := map[string]bool{}
	for _, b := range boxes {
		if _, ok := byLabel[b.Label]; ok {
			dup[b.Label] = true
		}
		byLabel[b.Label] = b
	}
	for _, f := range snap.Files {
		if !demoClaimEdge(f) {
			continue
		}
		b, ok := byLabel[f.Box]
		gates.check("box-status:"+f.Box, ok && !dup[f.Box] && !status.BoxStale(b, time.Now(), status.SnapshotPeriod) && b.Metrics != nil && slices.Contains(b.Metrics.Capabilities, seeds.DemoClaimCapability))
		if s.homeRegionIn(f.Placement) == s.homeRegionIn(region) {
			gates.check("box-layout:"+f.Box, b.Metrics != nil && b.Metrics.Layout != nil && b.Metrics.Layout.Mode == "nested")
			if b.Metrics != nil {
				gates.check("box-claim-control:"+f.Box, !b.Metrics.HostClaimEnabled)
				gates.check("box-platform:"+f.Box, b.Metrics.Platform == "linux-arm64")
			}
		}
	}
	return gates
}

// Call while holding the app lock. Stored identity, not a caller's target,
// authorizes all operation-owned record and snapshot writes.
func (s *Server) demoClaimSeedOperation(ctx context.Context, op claimOp) (claimOp, error) {
	if s.cfg.HostClaim || s.store.claimGated() {
		return claimOp{}, errors.New(demoClaimUnavailable)
	}
	fresh, err := scanDemoClaimOp(s.store.db.QueryRowContext(ctx, `SELECT `+demoClaimOpColumns+` FROM demo_claim_ops WHERE id=?`, op.ID))
	if err != nil {
		return claimOp{}, err
	}
	if fresh.Target != op.Target || fresh.DemoID != op.DemoID || !demobuild.ValidJobID(fresh.ID) || !seeds.ValidID(fresh.Target.SeedID) {
		return claimOp{}, ErrDemoToken
	}
	life, err := s.store.AppLife(fresh.Target.AccountID, fresh.Target.App)
	if err != nil || life == nil || life.Lifetime != fresh.Target.Lifetime || life.Trashed() || life.Temporary() || life.DemoID != "" {
		return claimOp{}, ErrDemoToken
	}
	var marker string
	if err = s.store.db.QueryRowContext(ctx, `SELECT demo_claim_op FROM apps WHERE account_id=? AND app=?`, fresh.Target.AccountID, fresh.Target.App).Scan(&marker); err != nil || marker != fresh.ID {
		return claimOp{}, ErrDemoToken
	}
	return fresh, nil
}

func demoClaimRecordMatches(rec *provision.Record, op claimOp) bool {
	return rec != nil && rec.Account == op.Target.Sqid && rec.App == op.Target.App && rec.Host == op.Target.Host &&
		rec.Seed.DemoClaim() && rec.Seed.ID == op.Target.SeedID && rec.Seed.ClaimID == op.ID
}

// createDemoClaimSeed reserves exactly the instance counted by Task 2.
// The reserving record mints no route. Its ready transition supplies the
// hash before the reconciler creates a route and traffic gate together.
func (s *Server) createDemoClaimSeed(ctx context.Context, h signinHold, op claimOp) (*provision.Record, error) {
	if err := s.demoClaimSeedReady(ctx, op.Target.Region); err != nil {
		return nil, err
	}
	ctx = withDemoClaimOperation(ctx, op.ID)
	defer s.lockAccount(op.Target.Sqid)()
	defer s.lockApp(op.Target.Sqid, op.Target.App)()
	defer s.lockHostname(op.Target.Host)()
	fresh, err := s.demoClaimSeedOperation(ctx, op)
	if err != nil {
		return nil, err
	}
	if !slices.Contains([]string{"reserved", "freezing", "copying", "verifying"}, fresh.Phase) || !time.Now().Before(fresh.Deadline) {
		return nil, ErrDemoToken
	}
	old, _, err := s.readRecord(ctx, op.Target.Sqid, op.Target.App, op.Target.Host)
	if err == nil {
		if !demoClaimRecordMatches(old, op) {
			return nil, ErrDemoToken
		}
		return old, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if s.cfg.SeedData == nil || !s.leftoverCheckApplies(op.Target.Region, "") {
		return nil, errors.New(demoClaimUnavailable)
	}
	held, err := s.hostHoldsReplicaData(ctx, op.Target.Host)
	if err == nil && !held {
		held, err = s.hostHoldsFiles(ctx, op.Target.Host, true)
	}
	if err != nil {
		return nil, err
	}
	if held {
		return nil, errors.New(demoClaimReserveFailed)
	}
	manifest := provision.Manifest{Schema: 1, App: op.Target.App, Domain: op.Target.Sqid + "." + s.cfg.AppsDomain, Channel: "edge"}
	previous, err := provision.GetManifest(ctx, s.cfg.Releases, op.Target.Sqid, op.Target.App)
	if errors.Is(err, os.ErrNotExist) {
		if err = provision.PutManifestIfMatch(ctx, s.cfg.Releases, op.Target.Sqid, op.Target.App, manifest, ""); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	} else if !reflect.DeepEqual(*previous, manifest) {
		return nil, ErrDemoToken
	}
	rec := provision.Record{Schema: 1, Host: op.Target.Host, Slug: op.Target.App, App: op.Target.App, Account: op.Target.Sqid,
		Channel: "edge", CreatedBy: op.Person, Region: op.Target.Region, CreatedAt: time.Now(),
		Seed: &provision.SeedSource{ID: op.Target.SeedID, ClaimID: op.ID, Kind: seeds.KindDemoClaim, State: seeds.StateReserving, By: op.Person, At: time.Now()}}
	if lifetimesUnit(ctx) {
		return s.createRecordWithLifetimeLocked(ctx, h, rec, op.Target.Lifetime)
	}
	return s.createRecordMarkedLocked(ctx, rec)
}

// publishDemoClaimSeed streams the already checked private snapshot, verifies
// the stored bytes on retries, and publishes only their hash and length.
func (s *Server) publishDemoClaimSeed(ctx context.Context, op claimOp, path, sha string, size int64) error {
	if size <= 0 || size > 268435456 || !demobuild.ValidDigest(sha) {
		return ErrDemoToken
	}
	token, err := s.demoClaimVerifyToken(op.ID)
	if err != nil {
		return err
	}
	hash := seeds.HashToken(token)
	ready, err := func() (bool, error) {
		defer s.lockApp(op.Target.Sqid, op.Target.App)()
		return s.demoClaimSeedPublishState(ctx, op, sha, size, hash)
	}()
	if err != nil || ready {
		return err
	}
	deadline := time.Now().Add(120 * time.Second)
	if op.Deadline.Before(deadline) {
		deadline = op.Deadline
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if s.cfg.SeedData == nil {
		return errors.New(demoClaimUnavailable)
	}
	// A configured wrapper must retain streaming writes. Do not fall back
	// to buffering a database through Store.Put, even below its size cap.
	if _, ok := s.cfg.SeedData.(release.PutStreamer); !ok {
		return errors.New(demoClaimUnavailable)
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	st, err := file.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() != size {
		return ErrDemoToken
	}
	check := func(r io.Reader) error {
		h := sha256.New()
		n, e := io.Copy(h, io.LimitReader(r, size+1))
		if e != nil {
			return e
		}
		if n != size || hex.EncodeToString(h.Sum(nil)) != sha {
			return ErrDemoToken
		}
		return nil
	}
	if err = check(file); err != nil {
		return err
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	key := seeds.SnapshotKey(op.Target.Host, op.Target.SeedID)
	// Read before a retry PUT. A lost response must not cause a second
	// upload when the identical immutable snapshot is already present.
	stored, _, err := release.OpenObjectStreaming(ctx, s.cfg.SeedData, key)
	if errors.Is(err, os.ErrNotExist) {
		_, putErr := release.PutObjectFrom(ctx, s.cfg.SeedData, key, file, size, "")
		stored, _, err = release.OpenObjectStreaming(ctx, s.cfg.SeedData, key)
		if err != nil {
			return errors.Join(putErr, err)
		}
	}
	if err != nil {
		return err
	}
	err = check(stored)
	closeErr := stored.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	defer s.lockApp(op.Target.Sqid, op.Target.App)()
	ready, err = s.demoClaimSeedPublishState(ctx, op, sha, size, hash)
	if err != nil || ready {
		return err
	}
	currentToken, err := s.demoClaimVerifyToken(op.ID)
	if err != nil {
		return err
	}
	if !seeds.TokenMatches(hash, currentToken) {
		return ErrDemoToken
	}
	_, err = provision.SetRecordSeed(withDemoClaimOperation(ctx, op.ID), s.cfg.Releases, op.Target.Sqid, op.Target.App, op.Target.Host,
		provision.SeedPublishDemoClaim(op.Target.SeedID, op.ID, sha, size, hash))
	if err == nil {
		s.bumpSerial(ctx)
	}
	return err
}

// demoClaimSeedPublishState is checked before transfer and again under the
// app lock at publication, so network waits hold no lifecycle lock.
func (s *Server) demoClaimSeedPublishState(ctx context.Context, op claimOp, sha string, size int64, hash string) (bool, error) {
	fresh, err := s.demoClaimSeedOperation(ctx, op)
	if err != nil {
		return false, err
	}
	if !slices.Contains([]string{"copying", "verifying"}, fresh.Phase) || !time.Now().Before(fresh.Deadline) {
		return false, ErrDemoToken
	}
	rec, _, err := s.readRecord(ctx, op.Target.Sqid, op.Target.App, op.Target.Host)
	if err != nil {
		return false, err
	}
	if !demoClaimRecordMatches(rec, op) {
		return false, ErrDemoToken
	}
	if rec.Seed.State == seeds.StateReserving {
		return false, nil
	}
	if slices.Contains([]string{seeds.StateReady, seeds.StatePlaced}, rec.Seed.State) && rec.Seed.SHA256 == sha && rec.Seed.Bytes == size && rec.Seed.VerifyHash == hash {
		return true, nil
	}
	return false, ErrDemoToken
}

// demoClaimSeedVerifyToken refuses a changed signing key. The coordinator
// must abort and obtain new proof before attempting another claim.
func (s *Server) demoClaimSeedVerifyToken(ctx context.Context, op claimOp) (string, error) {
	token, err := s.demoClaimVerifyToken(op.ID)
	if err != nil {
		return "", err
	}
	rec, _, err := s.readRecord(ctx, op.Target.Sqid, op.Target.App, op.Target.Host)
	if err != nil {
		return "", err
	}
	if !demoClaimRecordMatches(rec, op) || !slices.Contains([]string{seeds.StateReady, seeds.StatePlaced}, rec.Seed.State) || !seeds.TokenMatches(rec.Seed.VerifyHash, token) {
		return "", ErrDemoToken
	}
	return token, nil
}

// abortDemoClaimSeed requests a stop. false means the box has not yet
// acknowledged cleanup. The coordinator retains the source hold until true.
func (s *Server) abortDemoClaimSeed(ctx context.Context, h signinHold, op claimOp) (bool, error) {
	ctx = withDemoClaimOperation(ctx, op.ID)
	ready, err := func() (bool, error) {
		defer s.lockApp(op.Target.Sqid, op.Target.App)()
		return s.requestDemoClaimSeedAbort(ctx, op)
	}()
	if err != nil || !ready {
		return false, err
	}
	if err = s.finishSeed(ctx, h, op.Target.Sqid, op.Target.App, op.Target.Host, op.Target.SeedID); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Server) requestDemoClaimSeedAbort(ctx context.Context, op claimOp) (bool, error) {
	ctx = withDemoClaimOperation(ctx, op.ID)
	fresh, err := s.demoClaimSeedOperation(ctx, op)
	if err != nil {
		return false, err
	}
	if !slices.Contains([]string{"reserved", "freezing", "copying", "verifying", "aborting"}, fresh.Phase) {
		return false, ErrDemoToken
	}
	rec, _, err := s.readRecord(ctx, op.Target.Sqid, op.Target.App, op.Target.Host)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if !demoClaimRecordMatches(rec, op) {
		return false, ErrDemoToken
	}
	if rec.Seed.State == seeds.StateRolledBack {
		return true, nil
	}
	if rec.Seed.State == seeds.StateAborted {
		return false, nil
	}
	_, err = provision.SetRecordSeed(ctx, s.cfg.Releases, op.Target.Sqid, op.Target.App, op.Target.Host, func(r *provision.Record) error {
		if !demoClaimRecordMatches(r, op) {
			return provision.ErrSeedConflict
		}
		return provision.SeedAbort(op.Target.SeedID)(r)
	})
	if err == nil {
		s.bumpSerial(ctx)
	}
	return false, err
}
