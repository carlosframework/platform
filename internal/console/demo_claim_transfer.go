package console

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"sort"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

type demoClaimProgress struct {
	SourceCopied                                               bool
	Wire                                                       []byte
	Action, SHA, Reason                                        string
	HoldReady, HoldAck, Copied, Cleanup, AbortAck, HoldCleared bool
	Bytes, RetryAt, Until                                      int64
}

func (s *Store) demoClaimOp(ctx context.Context, id string) (claimOp, error) {
	return scanDemoClaimOp(s.db.QueryRowContext(ctx, `SELECT `+demoClaimOpColumns+` FROM demo_claim_ops WHERE id=?`, id))
}
func (s *Server) claimProgress(ctx context.Context, id string) (demoClaimProgress, error) {
	var p demoClaimProgress
	err := s.store.db.QueryRowContext(ctx, `SELECT work,action,hold_ready,hold_ack,snapshot_sha,snapshot_bytes,copied,cleanup,abort_ack,reason,retry_at,phase_until,hold_cleared,source_copied FROM demo_claim_progress WHERE operation_id=?`, id).Scan(&p.Wire, &p.Action, &p.HoldReady, &p.HoldAck, &p.SHA, &p.Bytes, &p.Copied, &p.Cleanup, &p.AbortAck, &p.Reason, &p.RetryAt, &p.Until, &p.HoldCleared, &p.SourceCopied)
	return p, err
}
func (s *Server) claimBoundary(at string) error {
	if s.demoClaimBoundary != nil {
		return s.demoClaimBoundary(at)
	}
	return nil
}

func (s *Server) demoClaimCapabilitiesReady(ctx context.Context, op claimOp) error {
	_, err := s.demoClaimCapabilityGates(ctx, op)
	return err
}

func (s *Server) demoClaimCapabilityGates(ctx context.Context, op claimOp) (demoClaimGates, error) {
	var gates demoClaimGates
	found := false
	for _, p := range s.demoEligiblePeers() {
		if p.box() == op.SourceBox && p.ready.ClaimCapability == democlaim.Capability && p.ready.MovedCapability == democlaim.MovedCapability {
			found = true
		}
	}
	gates.check("worker-peer", found)
	if err := gates.err(); err != nil {
		return gates, err
	}
	gates = s.demoClaimSeedGates(ctx, op.Target.Region)
	if err := gates.err(); err != nil {
		return gates, err
	}
	return s.demoClaimMovedGates(ctx)
}

// The operation mutex serializes pickup, upload, abort and recovery. It is
// separate from lifecycle locks, which are acquired in the normal order.
func (s *Server) advanceDemoClaim(ctx context.Context, id string) error {
	h, unhold := s.holdSigninShape() // spec §4.3: first, before any other lock
	defer unhold()
	defer s.acctLocks.lock("demo-claim:" + id)()
	return s.advanceDemoClaimLocked(ctx, h, id)
}
func (s *Server) advanceDemoClaimLocked(ctx context.Context, h signinHold, id string) error {
	if !demobuild.ValidJobID(id) || s.cfg.HostClaim || s.store.claimGated() {
		return ErrDemoToken
	}
	return s.lifetimesStep(withDemoClaimOperation(ctx, id), true, func(ctx context.Context) error {
		op, err := s.store.demoClaimOp(ctx, id)
		if err != nil {
			return err
		}
		if op.Phase == "done" || op.Phase == "aborted" {
			return nil
		}
		if _, err = s.store.db.ExecContext(ctx, `INSERT OR IGNORE INTO demo_claim_progress(operation_id) VALUES(?)`, id); err != nil {
			return err
		}
		p, err := s.claimProgress(ctx, id)
		if err != nil {
			return err
		}
		if op.Phase == "committed" {
			return s.finishDemoClaim(ctx, h, op)
		}
		if op.Phase == "aborting" {
			return s.continueDemoClaimAbort(ctx, h, op)
		}
		now := time.Now()
		if !now.Before(op.Deadline) || now.Unix() >= op.SourceExpiresAt || (p.Until != 0 && now.UnixNano() >= p.Until) {
			return s.beginDemoClaimAbort(ctx, h, op, "deadline")
		}
		bounded, cancel := context.WithDeadline(ctx, op.Deadline)
		defer cancel()
		ctx = bounded
		// Older in-flight claims must not cross the new commit prerequisite.
		if op.Phase != "reserved" && !p.SourceCopied {
			return s.beginDemoClaimAbort(ctx, h, op, "source_unready")
		}
		switch op.Phase {
		case "reserved":
			if !s.demoClaimEnabled() {
				return s.beginDemoClaimAbort(ctx, h, op, "disabled")
			}
			if gates, err := s.demoClaimCapabilityGates(ctx, op); err != nil {
				return s.beginDemoClaimAbort(ctx, h, op, "capability", gates...)
			}
			if err = s.pinDemoClaim(ctx, &op); err != nil {
				return s.beginDemoClaimAbort(ctx, h, op, "source_unready")
			}
			if err = s.claimBoundary("source-pin"); err != nil {
				return err
			}
			if !p.SourceCopied {
				if err = s.copyDemoClaimSource(ctx, &op); err != nil {
					if errors.Is(err, errClaimSourceInvalid) || errors.Is(err, os.ErrNotExist) {
						return s.beginDemoClaimAbort(ctx, h, op, "source_unready")
					}
					return err
				}
			}
			if _, err = release.SetPipeline(ctx, s.cfg.Releases, s.cfg.Key, op.Target.Sqid, op.Target.App, release.DefaultPipelineChannels(), op.Person); err != nil {
				return err
			}
			if err = s.claimBoundary("pipeline"); err != nil {
				return err
			}
			if _, err = s.createDemoClaimSeed(ctx, h, op); err != nil {
				return err
			}
			if err = s.claimBoundary("seed-record"); err != nil {
				return err
			}
			if !p.Copied {
				if err = s.copyDemoClaimArtifact(ctx, op); err != nil {
					return err
				}
				if _, err = s.store.db.ExecContext(ctx, `UPDATE demo_claim_progress SET copied=1 WHERE operation_id=?`, id); err != nil {
					return err
				}
				if err = s.claimBoundary("artifact"); err != nil {
					return err
				}
			}
			// Persist the phase before setting the record hold. Recovery of freezing
			// re-ensures the hold before delivering signed work.
			if _, err = s.store.db.ExecContext(ctx, `UPDATE demo_claim_ops SET phase='freezing' WHERE id=? AND phase='reserved'`, id); err != nil {
				return err
			}
			if err = s.claimBoundary("freezing"); err != nil {
				return err
			}
			op.Phase = "freezing"
			if err = s.setDemoClaimWork(ctx, op, "freeze", 30*time.Second); err != nil {
				return err
			}
			return s.ensureDemoClaimHold(ctx, op, false)
		case "freezing":
			if !p.HoldReady && !s.demoClaimEnabled() {
				return s.beginDemoClaimAbort(ctx, h, op, "disabled")
			}
			if !p.HoldAck {
				if len(p.Wire) == 0 {
					if err = s.setDemoClaimWork(ctx, op, "freeze", 30*time.Second); err != nil {
						return err
					}
				}
				if p.HoldReady {
					return nil
				}
				return s.ensureDemoClaimHold(ctx, op, false)
			}
			if p.Action != "export" {
				if err = s.setDemoClaimWork(ctx, op, "export", 120*time.Second); err != nil {
					return err
				}
			}
			_, err = s.store.db.ExecContext(ctx, `UPDATE demo_claim_ops SET phase='copying' WHERE id=? AND phase='freezing'`, id)
			s.wakeDemoBox(op.SourceBox)
			if err != nil {
				return err
			}
			return s.claimBoundary("copying")
		case "copying":
			if p.SHA != "" {
				stored, _, err := release.OpenObjectStreaming(ctx, s.cfg.SeedData, seeds.SnapshotKey(op.Target.Host, op.Target.SeedID))
				if errors.Is(err, os.ErrNotExist) {
					return nil
				}
				if err != nil {
					return err
				}
				defer stored.Close()
				return s.acceptDemoClaimSnapshotLocked(ctx, op.ID, stored, p.SHA, p.Bytes)
			}
			return nil // The upload owns this transition; no store polling.
		case "verifying":
			ready, err := s.verifyDemoClaim(ctx, op, true)
			if err != nil {
				return err
			}
			if !ready {
				return nil
			}
			if err = s.claimBoundary("before-commit"); err != nil {
				return err
			}
			if err = s.commitDemoClaim(ctx, op); err != nil {
				return err
			}
			if err = s.claimBoundary("commit"); err != nil {
				return err
			}
			op.Phase = "committed"
			return s.finishDemoClaim(ctx, h, op)
		default:
			return ErrDemoToken
		}
	})
}

func (s *Server) pinDemoClaim(ctx context.Context, op *claimOp) error {
	d, err := s.store.demoByID(ctx, op.DemoID)
	if err != nil {
		return err
	}
	defer s.lockApp(d.AccountSqid, d.App)()
	d, err = s.store.demoByID(ctx, op.DemoID)
	if err != nil {
		return err
	}
	life, err := s.store.AppLife(d.AccountID, d.App)
	if err != nil {
		return err
	}
	if !demoClaimSourceMatches(*op, d, life) || d.ActiveJobID != "" {
		return ErrDemoBusy
	}
	var busy int
	if err = s.store.db.QueryRowContext(ctx, `SELECT count(*) FROM demo_jobs WHERE demo_id=? AND (state IN ('queued','picked','ready') OR publish_stage LIKE 'settling:%' OR publish_stage LIKE 'rollback:%' OR publish_stage LIKE 'restoring:%')`, d.ID).Scan(&busy); err != nil {
		return err
	}
	if busy != 0 {
		return ErrDemoBusy
	}
	ptr, err := release.Channel(ctx, s.cfg.Releases, s.cfg.ReleasePub, d.AccountSqid, d.App, "edge")
	if err != nil {
		return err
	}
	if ptr == nil || ptr.Version == "" {
		return ErrDemoToken
	}
	m, err := release.GetManifest(ctx, s.cfg.Releases, d.AccountSqid, d.App, ptr.Version)
	if err != nil {
		return err
	}
	art := m.Artifacts["linux-arm64"]
	if m.Kind != "binary" || len(m.Artifacts) != 1 || !demobuild.ValidDigest(art.SHA256) || art.Size <= 0 || art.Size > demobuild.BinaryMaxBytes {
		return ErrDemoToken
	}
	rows, err := s.store.db.QueryContext(ctx, `SELECT id,job FROM demo_jobs WHERE demo_id=? AND state='published' AND binary_sha256=? AND ('v0.0.0-demo.' || generation)=?`, d.ID, art.SHA256, ptr.Version)
	if err != nil {
		return err
	}
	var selected demobuild.Job
	count := 0
	for rows.Next() {
		var id string
		var raw []byte
		if err = rows.Scan(&id, &raw); err != nil {
			break
		}
		var j demobuild.Job
		if json.Unmarshal(raw, &j) != nil || j.ID != id || j.DemoID != d.ID || j.Account != d.AccountSqid || j.App != d.App || j.Lifetime != op.SourceLifetime || demoVersion(j) != ptr.Version || !demobuild.ValidJobID(j.ID) || !demobuild.ValidDigest(j.SourceSHA256) {
			err = ErrDemoToken
			break
		}
		selected = j
		count++
	}
	err = errors.Join(err, rows.Err(), rows.Close())
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrDemoToken
	}
	var artifactCopied bool
	if err = s.store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM demo_claim_progress WHERE operation_id=? AND copied=1)`, op.ID).Scan(&artifactCopied); err != nil {
		return err
	}
	if artifactCopied && (op.Version != ptr.Version || op.ArtifactSHA256 != art.SHA256) {
		return ErrDemoToken
	}
	if op.SourceJobID != "" && (op.SourceJobID != selected.ID || op.SourceSHA256 != selected.SourceSHA256 || op.Version != ptr.Version || op.ArtifactSHA256 != art.SHA256) {
		return ErrDemoToken
	}
	op.Version, op.ArtifactSHA256 = ptr.Version, art.SHA256
	op.SourceJobID, op.SourceSHA256 = selected.ID, selected.SourceSHA256
	_, err = s.store.db.ExecContext(ctx, `UPDATE demo_claim_ops SET version=?,artifact_sha256=?,source_job_id=?,source_sha256=? WHERE id=? AND phase='reserved'`, op.Version, op.ArtifactSHA256, op.SourceJobID, op.SourceSHA256, op.ID)
	return err
}
func demoClaimSourceMatches(op claimOp, d DemoRow, life *AppLife) bool {
	return demoLifeValid(d, life, time.Now()) && d.ID == op.DemoID && life.Lifetime == op.SourceLifetime && life.ExpiresAt == op.SourceExpiresAt && d.Generation == op.Generation && d.AssignedBox == op.SourceBox
}
func claimDescriptor(op claimOp, d DemoRow) demo.Descriptor {
	return demo.Descriptor{ID: d.ID, Host: d.Host, Lifetime: op.SourceLifetime, ExpiresAt: op.SourceExpiresAt}
}
func (s *Server) ensureDemoClaimHold(ctx context.Context, op claimOp, clear bool) error {
	d, err := s.store.demoByID(ctx, op.DemoID)
	if err != nil {
		return err
	}
	defer s.lockApp(d.AccountSqid, d.App)()
	life, err := s.store.AppLife(d.AccountID, d.App)
	if err != nil {
		return err
	}
	if !demoClaimSourceMatches(op, d, life) {
		return ErrDemoToken
	}
	fresh, err := s.store.demoClaimOp(ctx, op.ID)
	if err != nil {
		return err
	}
	if fresh.Target != op.Target || fresh.SourceLifetime != op.SourceLifetime || fresh.Generation != op.Generation || fresh.SourceBox != op.SourceBox {
		return ErrDemoToken
	}
	if clear {
		p, err := s.claimProgress(ctx, op.ID)
		if err != nil {
			return err
		}
		if fresh.Phase != "aborting" || !p.Cleanup {
			return ErrDemoToken
		}
		if p.HoldCleared {
			return nil
		}
	} else if fresh.Phase != "freezing" {
		return ErrDemoToken
	}
	before, _, err := s.readRecord(ctx, d.AccountSqid, d.App, d.Host)
	if err != nil {
		return err
	}
	changed := clear && before.DemoClaim != nil || !clear && before.DemoClaim == nil
	if err = provision.SetDemoClaimHold(ctx, s.cfg.Releases, d.AccountSqid, d.App, claimDescriptor(op, d), op.SourceBox, democlaim.Hold{ID: op.ID, Generation: uint64(op.Generation)}, clear); err != nil {
		return err
	}
	column := "hold_ready"
	if clear {
		column = "hold_cleared"
	}
	if _, err = s.store.db.ExecContext(ctx, "UPDATE demo_claim_progress SET "+column+"=1 WHERE operation_id=?", op.ID); err != nil {
		return err
	}
	if changed || !clear {
		s.NotifyDemoBox(op.SourceBox)
	}
	if !clear {
		return s.claimBoundary("hold")
	}
	return nil
}
func (s *Server) setDemoClaimWork(ctx context.Context, op claimOp, action string, window time.Duration) error {
	d, err := s.store.demoByID(ctx, op.DemoID)
	if err != nil {
		return err
	}
	until := time.Now().Add(window)
	if action != "abort" && op.Deadline.Before(until) {
		until = op.Deadline
	}
	work := democlaim.Work{ID: op.ID, Demo: claimDescriptor(op, d), Account: d.AccountSqid, App: d.App, Fleet: d.Fleet, Box: op.SourceBox, Generation: uint64(op.Generation), Action: action, Deadline: until}
	wire, err := democlaim.SignWork(s.cfg.Key, work)
	if err != nil {
		return err
	}
	_, err = s.store.db.ExecContext(ctx, `UPDATE demo_claim_progress SET work=?,action=?,phase_until=?,retry_at=0 WHERE operation_id=?`, wire, action, until.UnixNano(), op.ID)
	if err == nil {
		s.wakeDemoBox(op.SourceBox)
	}
	return err
}

func (s *Server) copyDemoClaimArtifact(ctx context.Context, op claimOp) error {
	d, err := s.store.demoByID(ctx, op.DemoID)
	if err != nil {
		return err
	}
	m, err := release.GetManifest(ctx, s.cfg.Releases, d.AccountSqid, d.App, op.Version)
	if err != nil {
		return err
	}
	a := m.Artifacts["linux-arm64"]
	if a.SHA256 != op.ArtifactSHA256 || a.Size <= 0 || a.Size > demobuild.BinaryMaxBytes || len(m.Artifacts) != 1 {
		return ErrDemoToken
	}
	if s.seedScratch == nil {
		return errors.New(demoClaimUnavailable)
	}
	free, ref := s.seedScratch.reserve(op.Target.Sqid+"/"+op.Target.App, 768<<20)
	if ref != nil {
		return errors.New(demoClaimUnavailable)
	}
	defer free()
	f, err := os.CreateTemp(s.seedScratch.dir(), seedScratchPrefix+"claim-artifact-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	body, _, err := release.OpenObjectStreaming(ctx, s.cfg.Releases, release.ArtifactKey(d.AccountSqid, d.App, op.Version, a.File))
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(body, a.Size+1))
	closeErr := body.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if n != a.Size || hex.EncodeToString(h.Sum(nil)) != op.ArtifactSHA256 {
		return ErrDemoToken
	}
	if err = f.Close(); err != nil {
		return err
	}
	m.App = op.Target.App
	if err = release.ShipSpooled(ctx, s.cfg.Releases, op.Target.Sqid, *m, map[string]string{"linux-arm64": f.Name()}); err != nil {
		return err
	}
	_, err = release.RootSigner(s.cfg.Key).PromoteOnLadder(ctx, s.cfg.Releases, op.Target.Sqid, op.Target.App, "edge", op.Version, release.PromoteOptions{Actor: op.Person, Authorize: func(*release.Pipeline) error {
		fresh, e := s.store.demoClaimOp(ctx, op.ID)
		if e != nil {
			return e
		}
		if fresh.Phase != "reserved" || !time.Now().Before(fresh.Deadline) {
			return ErrDemoToken
		}
		return nil
	}})
	return err
}

// The console independently hashes and integrity-checks every request, even
// an identical retry. Only metadata is held in memory. Publication happens
// after all bytes are checked and while the operation still owns its seed.
func (s *Server) acceptDemoClaimSnapshot(ctx context.Context, id string, body io.Reader, sha string, size int64) error {
	if size <= 0 || size > democlaim.MaxSnapshotBytes || !demobuild.ValidDigest(sha) {
		return ErrDemoToken
	}
	defer s.acctLocks.lock("demo-claim:" + id)()
	return s.acceptDemoClaimSnapshotLocked(ctx, id, body, sha, size)
}
func (s *Server) acceptDemoClaimSnapshotLocked(ctx context.Context, id string, body io.Reader, sha string, size int64) error {
	op, err := s.store.demoClaimOp(ctx, id)
	if err != nil {
		return err
	}
	p, err := s.claimProgress(ctx, id)
	if err != nil {
		return err
	}
	if (op.Phase != "copying" && op.Phase != "verifying") || !p.HoldAck || !time.Now().Before(op.Deadline) {
		return ErrDemoToken
	}
	if p.SHA != "" && (p.SHA != sha || p.Bytes != size) {
		return ErrDemoToken
	}
	until := min(op.Deadline.UnixNano(), p.Until)
	if until == 0 || time.Now().UnixNano() >= until {
		return ErrDemoToken
	}
	ctx, cancel := context.WithDeadline(withDemoClaimOperation(ctx, id), time.Unix(0, until))
	defer cancel()
	if s.seedScratch == nil {
		return errors.New(demoClaimUnavailable)
	}
	free, ref := s.seedScratch.reserve(op.Target.Sqid+"/"+op.Target.App, 768<<20)
	if ref != nil {
		return errors.New(demoClaimUnavailable)
	}
	defer free()
	dir, err := os.MkdirTemp(s.seedScratch.dir(), seedScratchPrefix+"claim-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	f, err := os.CreateTemp(dir, "snapshot-")
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(body, size+1))
	if err != nil {
		return err
	}
	if n != size || hex.EncodeToString(h.Sum(nil)) != sha {
		return ErrDemoToken
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = lease.CheckDBContext(ctx, f.Name()); err != nil {
		return err
	}
	if op.Phase == "verifying" {
		return nil
	}
	// Pin the first fully checked upload before any object PUT. An ambiguous
	// upload cannot replace these bytes on its next attempt.
	if _, err = s.store.db.ExecContext(ctx, `UPDATE demo_claim_progress SET snapshot_sha=?,snapshot_bytes=? WHERE operation_id=? AND (snapshot_sha='' OR (snapshot_sha=? AND snapshot_bytes=?))`, sha, size, id, sha, size); err != nil {
		return err
	}
	if err = s.claimBoundary("snapshot-metadata"); err != nil {
		return err
	}
	return s.lifetimesStep(ctx, true, func(ctx context.Context) error {
		if err := s.publishDemoClaimSeed(ctx, op, f.Name(), sha, size); err != nil {
			return err
		}
		if err := s.claimBoundary("snapshot-object"); err != nil {
			return err
		}
		tx, err := s.store.demoTx(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		res, err := tx.ExecContext(ctx, `UPDATE demo_claim_ops SET phase='verifying' WHERE id=? AND phase='copying' AND deadline>?`, id, time.Now().Unix())
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrDemoToken
		}
		if _, err = tx.ExecContext(ctx, `UPDATE demo_claim_progress SET phase_until=?,retry_at=0,retry_delay=0 WHERE operation_id=?`, min(op.Deadline.UnixNano(), time.Now().Add(60*time.Second).UnixNano()), id); err != nil {
			return err
		}
		if err = tx.Commit(); err != nil {
			return err
		}
		s.signalDemoJobs()
		return s.claimBoundary("snapshot")
	})
}

func (s *Server) verifyDemoClaim(ctx context.Context, op claimOp, gated bool) (bool, error) {
	rec, _, err := s.readRecord(ctx, op.Target.Sqid, op.Target.App, op.Target.Host)
	if err != nil {
		return false, err
	}
	want := seeds.StateCommitted
	if gated {
		want = seeds.StatePlaced
	}
	if !demoClaimRecordMatches(rec, op) || (rec.Seed.State != want && !(gated && rec.Seed.State == seeds.StateReady)) {
		return false, nil
	}
	if op.Target.Host != s.apexHost(op.Target.Sqid, op.Target.App) || !provision.ValidHost(op.Target.Host, op.Target.Sqid+"."+s.cfg.AppsDomain) {
		return false, ErrDemoToken
	}
	token := ""
	if gated {
		token, err = s.demoClaimSeedVerifyToken(ctx, op)
		if err != nil {
			return false, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", "https://"+op.Target.Host+"/", nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Cache-Control", "no-cache")
	if gated {
		req.Header.Set("Carlos-Import-Verify", token)
	}
	transport := s.demoTransport
	if transport == nil {
		transport = &http.Transport{Proxy: nil, DisableKeepAlives: true, TLSHandshakeTimeout: 5 * time.Second}
	}
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || resp.Header.Get("X-Carlos-Version") != op.Version {
		return false, nil
	}
	if gated {
		// The authenticated GET wakes a ready seed. Placement (including the
		// first replica) is checked after that wake, never as its prerequisite.
		placed, _, err := s.readRecord(ctx, op.Target.Sqid, op.Target.App, op.Target.Host)
		if err != nil {
			return false, err
		}
		return demoClaimRecordMatches(placed, op) && placed.Seed.State == seeds.StatePlaced, nil
	}
	return true, nil
}

func (s *Server) lockDemoClaimApps(d DemoRow, op claimOp) func() {
	keys := [][2]string{{d.AccountSqid, d.App}, {op.Target.Sqid, op.Target.App}}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i][0] != keys[j][0] {
			return keys[i][0] < keys[j][0]
		}
		return keys[i][1] < keys[j][1]
	})
	a := s.lockApp(keys[0][0], keys[0][1])
	b := s.lockApp(keys[1][0], keys[1][1])
	return func() { b(); a() }
}
func (s *Server) commitDemoClaim(ctx context.Context, op claimOp) error {
	defer s.lockAccount(op.Target.Sqid)()
	d, err := s.store.demoByID(ctx, op.DemoID)
	if err != nil {
		return err
	}
	defer s.lockDemoClaimApps(d, op)()
	defer s.lockHostname(op.Target.Host)()
	acct, err := s.store.AccountByID(op.Target.AccountID)
	if err != nil {
		return err
	}
	if acct == nil || acct.Sqid != op.Target.Sqid {
		return ErrDemoToken
	}
	if err = s.checkRunningThings(ctx, acct, addsNothing); err != nil {
		return err
	}
	life, err := s.store.AppLife(d.AccountID, d.App)
	if err != nil {
		return err
	}
	d, err = s.store.demoByID(ctx, op.DemoID)
	if err != nil {
		return err
	}
	if !demoClaimSourceMatches(op, d, life) || d.ActiveJobID != "" {
		return ErrDemoToken
	}
	source, _, err := s.readRecord(ctx, d.AccountSqid, d.App, d.Host)
	if err != nil {
		return err
	}
	if source.Demo == nil || *source.Demo != claimDescriptor(op, d) || source.DemoClaim == nil || source.DemoClaim.ID != op.ID || source.DemoClaim.Generation != uint64(op.Generation) {
		return ErrDemoToken
	}
	target, _, err := s.readRecord(ctx, op.Target.Sqid, op.Target.App, op.Target.Host)
	if err != nil {
		return err
	}
	if !demoClaimRecordMatches(target, op) || target.Seed.State != seeds.StatePlaced {
		return ErrDemoToken
	}
	tx, err := s.store.demoTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	err = tx.QueryRowContext(ctx, `SELECT count(*) FROM demo_claim_ops o JOIN demo_claim_progress p ON p.operation_id=o.id
 JOIN apps a ON a.account_id=o.account_id AND a.app=o.app
 JOIN memberships m ON m.account_id=o.account_id AND m.address=o.person
 JOIN accounts c ON c.id=o.account_id
 JOIN demo_apps d ON d.demo_id=o.demo_id JOIN apps src ON src.account_id=d.account_id AND src.app=d.app
 WHERE o.id=? AND o.phase='verifying' AND o.deadline>? AND o.source_expires_at>?
 AND p.source_copied=1 AND o.source_job_id!='' AND o.source_sha256!='' AND o.source_bytes>0 AND p.hold_ack=1 AND p.snapshot_sha!='' AND p.phase_until>?
 AND a.demo_claim_op=o.id AND a.lifetime=o.target_lifetime AND a.deleted_at=0 AND a.expires_at=0 AND a.demo_id='' AND a.restoring=0
 AND c.deleted_at=0 AND c.sqid=o.target_sqid AND m.role IN ('owner','member')
 AND d.state='anonymous' AND d.purged_at=0 AND d.active_job_id='' AND d.claim_token_hash IS NOT NULL
 AND d.generation=o.generation AND d.assigned_box=o.source_box
 AND src.demo_id=d.demo_id AND src.lifetime=o.source_lifetime AND src.expires_at=o.source_expires_at AND src.deleted_at=0 AND src.restoring=0`, op.ID, time.Now().Unix(), time.Now().Unix(), time.Now().UnixNano()).Scan(&n)
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrDemoToken
	}
	if op.Target.Host != s.apexHost(op.Target.Sqid, op.Target.App) || !democlaim.MovedDomains(democlaim.Moved{Host: d.Host, TargetHost: op.Target.Host}, s.cfg.Demo.Domain, s.cfg.AppsDomain) {
		return democlaim.ErrMoved
	}
	if err = reserveDemoMovedCapacity(ctx, tx, nil, time.Now()); err != nil {
		return err
	}
	snapshot := claimedSource{Schema: 1, Operation: op.ID, Lifetime: op.Target.Lifetime, Job: op.SourceJobID, SHA256: op.SourceSHA256, Bytes: op.SourceBytes, Version: op.Version, ClaimedAt: time.Now().UTC().Truncate(time.Second)}
	if !snapshot.valid() {
		return ErrDemoToken
	}
	descriptor, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE apps SET claimed_source=? WHERE account_id=? AND app=? AND demo_claim_op=?`, []any{string(descriptor), op.Target.AccountID, op.Target.App, op.ID}},
		{`INSERT INTO demo_claim_commits(operation_id,demo_id,committed_at) VALUES(?,?,?)`, []any{op.ID, op.DemoID, snapshot.ClaimedAt.Unix()}},
		{`UPDATE demo_claim_ops SET phase='committed' WHERE id=?`, []any{op.ID}},
		{`INSERT INTO demo_spent_tokens(hash,reason,spent_at,kind) SELECT claim_token_hash,'kept',?,CASE claim_code_minted WHEN 1 THEN 'update' ELSE 'token' END FROM demo_apps WHERE demo_id=? AND claim_token_hash IS NOT NULL`, []any{time.Now().Unix(), op.DemoID}},
		{`INSERT INTO demo_spent_tokens(hash,reason,spent_at,kind) SELECT claim_code_hash,'kept',?,'code' FROM demo_apps WHERE demo_id=? AND claim_code_hash IS NOT NULL`, []any{time.Now().Unix(), op.DemoID}},
		{`UPDATE demo_apps SET claim_token_hash=NULL,claim_code_hash=NULL WHERE demo_id=?`, []any{op.DemoID}},
		{`DELETE FROM demo_claim_flows WHERE demo_id=?`, []any{op.DemoID}},
		{`INSERT INTO demo_moved_notices(demo_id,host,target_host,expires_at) VALUES(?,?,?,?)`, []any{op.DemoID, d.Host, op.Target.Host, op.SourceExpiresAt}},
		{`INSERT INTO demo_claim_outbox(operation_id,step) VALUES(?,'open'),(?,'moved'),(?,'retire')`, []any{op.ID, op.ID, op.ID}},
	} {
		if _, err = tx.ExecContext(ctx, q.sql, q.args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Server) finishDemoClaim(ctx context.Context, h signinHold, op claimOp) error {
	for _, step := range []string{"open", "moved", "retire"} {
		var n int
		if err := s.store.db.QueryRowContext(ctx, `SELECT count(*) FROM demo_claim_outbox WHERE operation_id=? AND step=?`, op.ID, step).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		var err error
		switch step {
		case "open":
			err = func() error {
				defer s.lockApp(op.Target.Sqid, op.Target.App)()
				if _, err := s.demoClaimSeedOperation(ctx, op); err != nil {
					return err
				}
				rec, _, err := s.readRecord(ctx, op.Target.Sqid, op.Target.App, op.Target.Host)
				if err != nil {
					return err
				}
				if !demoClaimRecordMatches(rec, op) {
					return ErrDemoToken
				}
				if rec.Seed.State != seeds.StateCommitted {
					if _, err = provision.SetRecordSeed(ctx, s.cfg.Releases, op.Target.Sqid, op.Target.App, op.Target.Host, provision.SeedCommitDemoClaim(op.Target.SeedID, op.ID)); err != nil {
						return err
					}
					s.bumpSerial(ctx)
				}
				return nil
			}()
			if err == nil {
				var ok bool
				ok, err = s.verifyDemoClaim(ctx, op, false)
				if err == nil && !ok {
					return nil
				}
			}
		case "moved":
			err = s.publishDemoMoved(ctx)
		case "retire":
			var d DemoRow
			d, err = s.store.demoByID(ctx, op.DemoID)
			if err == nil {
				func() {
					defer s.lockApp(d.AccountSqid, d.App)()
					err = s.retireDemoLocked(ctx, h, d, time.Now(), "claimed")
				}()
			}
		}
		if err != nil {
			return err
		}
		if err = s.claimBoundary(step); err != nil {
			return err
		}
		if _, err = s.store.db.ExecContext(ctx, `DELETE FROM demo_claim_outbox WHERE operation_id=? AND step=?`, op.ID, step); err != nil {
			return err
		}
	}
	defer s.lockAccount(op.Target.Sqid)()
	defer s.lockApp(op.Target.Sqid, op.Target.App)()
	tx, err := s.store.demoTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE apps SET demo_claim_op='' WHERE account_id=? AND app=? AND lifetime=? AND demo_claim_op=?`, op.Target.AccountID, op.Target.App, op.Target.Lifetime, op.ID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE demo_claim_ops SET phase='done' WHERE id=? AND phase='committed' AND NOT EXISTS(SELECT 1 FROM demo_claim_outbox WHERE operation_id=?)`, op.ID, op.ID); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return s.claimBoundary("done")
}

func (s *Server) abortDemoClaim(ctx context.Context, id, reason string) error {
	h, unhold := s.holdSigninShape() // spec §4.3: first, before any other lock
	defer unhold()
	defer s.acctLocks.lock("demo-claim:" + id)()
	return s.abortDemoClaimLocked(ctx, h, id, reason)
}
func (s *Server) abortDemoClaimLocked(ctx context.Context, h signinHold, id, reason string) error {
	return s.lifetimesStep(withDemoClaimOperation(ctx, id), true, func(ctx context.Context) error {
		op, err := s.store.demoClaimOp(ctx, id)
		if err != nil {
			return err
		}
		return s.beginDemoClaimAbort(ctx, h, op, reason)
	})
}
func (s *Server) beginDemoClaimAbort(ctx context.Context, h signinHold, op claimOp, reason string, gates ...string) error {
	if op.Phase == "committed" || op.Phase == "done" {
		return ErrDemoToken
	}
	if op.Phase == "aborted" {
		return nil
	}
	tx, err := s.store.demoTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO demo_claim_progress(operation_id) VALUES(?)`, op.ID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE demo_claim_ops SET phase='aborting' WHERE id=? AND phase NOT IN ('committed','done','aborted')`, op.ID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE demo_claim_progress SET reason=CASE WHEN reason!='' THEN reason ELSE ? END,retry_at=0 WHERE operation_id=?`, reason, op.ID); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if op.Phase == "reserved" && reason == "capability" {
		log.Printf("console: demo claim capability: refusing: %s", demoClaimGates(gates).names())
	}
	op.Phase = "aborting"
	return s.continueDemoClaimAbort(ctx, h, op)
}
func (s *Server) continueDemoClaimAbort(ctx context.Context, h signinHold, op claimOp) error {
	p, err := s.claimProgress(ctx, op.ID)
	if err != nil {
		return err
	}
	if !p.Cleanup {
		ok, err := s.abortDemoClaimSeed(ctx, h, op)
		if err != nil || !ok {
			return err
		}
		if _, err = s.store.db.ExecContext(ctx, `UPDATE demo_claim_progress SET cleanup=1 WHERE operation_id=?`, op.ID); err != nil {
			return err
		}
		p.Cleanup = true
	}
	d, err := s.store.demoByID(ctx, op.DemoID)
	if err != nil {
		return err
	}
	// Never release an expired or independently retired source.
	if time.Now().Unix() >= op.SourceExpiresAt || d.State != "anonymous" || p.Reason == "operator" {
		if err = func() error {
			defer s.lockApp(d.AccountSqid, d.App)()
			reason := "expired"
			if p.Reason == "operator" {
				reason = "operator"
			}
			return s.retireDemoLocked(ctx, h, d, time.Now(), reason)
		}(); err != nil {
			return err
		}
		p.AbortAck = true
	} else if !p.AbortAck && p.Action == "" {
		p.AbortAck = true
	} else if !p.AbortAck {
		if !p.HoldCleared {
			if err = s.ensureDemoClaimHold(ctx, op, true); err != nil {
				return err
			}
		}
		work, e := democlaim.VerifyWork(s.cfg.ReleasePub, p.Wire, time.Now())
		if e != nil || work.Action != "abort" {
			return s.setDemoClaimWork(ctx, op, "abort", democlaim.AbortDeliveryWindow)
		}
		return nil
	}
	if !p.AbortAck {
		return nil
	}
	return s.finishDemoClaimAbort(ctx, h, op)
}
func (s *Server) finishDemoClaimAbort(ctx context.Context, h signinHold, op claimOp) error {
	// The reserved target holds no gate (set refuses it); asked before the
	// trash marker all the same, as every purge asks (sign-in spec §4).
	if err := s.signinGuard(ctx, h, op.Target.Sqid, op.Target.App); err != nil {
		return err
	}
	defer s.lockAccount(op.Target.Sqid)()
	defer s.lockApp(op.Target.Sqid, op.Target.App)()
	if _, err := s.demoClaimSeedOperation(ctx, op); err != nil {
		return err
	}
	// No destination can run and its seed/instance cleanup is acknowledged.
	// Keep the app reservation until every operation-owned object is removed.
	at := time.Unix(op.Deadline.Unix(), 0)
	if err := release.TrashApp(ctx, s.cfg.Releases, op.Target.Sqid, op.Target.App, "demo-claim", at); err != nil {
		return err
	}
	// The purge's guards, then the target app's media jobs, before its
	// content goes (media conversion spec §5.3): a purge the guards refuse
	// retires nothing, and a later run resumes while a task stops.
	if err := release.PurgeAppGuards(ctx, s.cfg.Releases, s.cfg.ReleasePub, op.Target.Sqid, op.Target.App, at, time.Now()); err != nil {
		return err
	}
	if refusal, err := s.mediaPurgeRetire(ctx, op.Target.Sqid, op.Target.App); err != nil {
		return err
	} else if refusal != "" {
		return errors.New(refusal)
	}
	if err := release.PurgeAppExcept(ctx, s.cfg.Releases, s.cfg.ReleasePub, op.Target.Sqid, op.Target.App, at, time.Now(), func(key string) bool { return provision.IsRecordKey(key) }); err != nil {
		return err
	}
	tx, err := s.store.demoTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `DELETE FROM apps WHERE account_id=? AND app=? AND lifetime=? AND demo_claim_op=? AND linked_link_id=''`, op.Target.AccountID, op.Target.App, op.Target.Lifetime, op.ID); err != nil {
		return err
	}
	// The name's sign-in gate row goes with the row (spec §5.2); a demo
	// target can hold none, so this deletes nothing in practice.
	if _, err = tx.ExecContext(ctx, `DELETE FROM signin_gates WHERE account_id=? AND app=?`, op.Target.AccountID, op.Target.App); err != nil {
		return err
	}
	// The target's lifetime ended with its row (interactivepolicy.go),
	// and its per-app alert settings go with it (alertappstore.go).
	if err = forgetDeadLifetimesTx(ctx, tx, time.Now()); err != nil {
		return err
	}
	if err = forgetAppAlertRulesTx(ctx, tx, op.Target.Sqid, op.Target.App); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE demo_claim_ops SET phase='aborted' WHERE id=? AND phase='aborting'`, op.ID); err != nil {
		return err
	}
	return tx.Commit()
}

// ReconcileDemoClaims reads only SQL when idle or waiting for a worker.
// Object work has a persisted retry clock and uses the existing job loop.
func (s *Server) ReconcileDemoClaims(ctx context.Context, _ bool) error {
	return s.reconcileDemoClaims(ctx, time.Now())
}

func (s *Server) reconcileDemoClaims(ctx context.Context, now time.Time) error {
	started := time.Now()
	if s.cfg.HostClaim || s.store.claimGated() {
		return nil
	}
	if err := s.pruneDemoClaims(ctx, now); err != nil {
		return err
	}
	// A process restart is not progress. Keep the persisted retry budget.
	rows, err := s.store.db.QueryContext(ctx, `SELECT o.id FROM demo_claim_ops o LEFT JOIN demo_claim_progress p ON p.operation_id=o.id
 WHERE o.phase NOT IN ('done','aborted') AND (p.operation_id IS NULL OR p.retry_at<=?)
 ORDER BY o.id LIMIT ?`, now.UnixNano(), demobuild.QueueLimit)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			break
		}
		ids = append(ids, id)
	}
	err = errors.Join(err, rows.Err(), rows.Close())
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		func() {
			// The sign-in shape lock, shared, first (spec §4.3), per item.
			h, unhold := s.holdSigninShape()
			defer unhold()
			unlock, ok := s.acctLocks.tryLock("demo-claim:" + id)
			if !ok {
				return
			}
			defer unlock()
			// The loop and backstop can select the same due row. Recheck after
			// acquiring its lock so a completed pass cannot spend this budget twice.
			var due bool
			if e := s.store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM demo_claim_ops o LEFT JOIN demo_claim_progress p ON p.operation_id=o.id WHERE o.id=? AND o.phase NOT IN ('done','aborted') AND coalesce(p.retry_at,0)<=?)`, id, now.UnixNano()).Scan(&due); e != nil {
				errs = append(errs, e)
				return
			}
			if !due {
				return
			}
			before, e := s.demoClaimCheckpoint(ctx, id)
			if e != nil {
				errs = append(errs, e)
				return
			}
			if e = s.advanceDemoClaimLocked(ctx, h, id); e != nil {
				errs = append(errs, e)
			}
			after, e := s.demoClaimCheckpoint(ctx, id)
			if e != nil {
				errs = append(errs, e)
				return
			}
			if e = s.backoffDemoClaim(ctx, id, before != after, now.Add(time.Since(started))); e != nil {
				errs = append(errs, e)
			}
		}()
	}
	return errors.Join(errs...)
}

// A checkpoint contains durable forward progress, excluding retry clocks and
// refreshed delivery signatures. Reissuing the same work is still an idle wait.
type demoClaimCheckpoint struct {
	Phase, Version, Artifact, Action, SHA, Reason              string
	HoldReady, HoldAck, Copied, Cleanup, AbortAck, HoldCleared bool
	Bytes, Outbox                                              int64
}

func (s *Server) demoClaimCheckpoint(ctx context.Context, id string) (demoClaimCheckpoint, error) {
	var c demoClaimCheckpoint
	err := s.store.db.QueryRowContext(ctx, `SELECT o.phase,o.version,o.artifact_sha256,
 coalesce(p.action,''),coalesce(p.snapshot_sha,''),coalesce(p.reason,''),
 coalesce(p.hold_ready,0),coalesce(p.hold_ack,0),coalesce(p.copied,0),coalesce(p.cleanup,0),coalesce(p.abort_ack,0),coalesce(p.hold_cleared,0),coalesce(p.snapshot_bytes,0),
 (SELECT count(*) FROM demo_claim_outbox WHERE operation_id=o.id)
 FROM demo_claim_ops o LEFT JOIN demo_claim_progress p ON p.operation_id=o.id WHERE o.id=?`, id).
		Scan(&c.Phase, &c.Version, &c.Artifact, &c.Action, &c.SHA, &c.Reason, &c.HoldReady, &c.HoldAck, &c.Copied, &c.Cleanup, &c.AbortAck, &c.HoldCleared, &c.Bytes, &c.Outbox)
	return c, err
}

// Every coordinator attempt shares this persisted budget, including errors and
// partial cleanup. A future safety deadline may shorten the next wait once;
// an overdue deadline must not bypass backoff on every subsequent tick.
func (s *Server) backoffDemoClaim(ctx context.Context, id string, progress bool, now time.Time) error {
	tx, err := s.store.demoTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Admission or mutation setup can fail before advance creates progress.
	if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO demo_claim_progress(operation_id) VALUES(?)`, id); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE demo_claim_progress SET
 retry_delay=CASE WHEN ? THEN ? ELSE min(max(retry_delay*2,?),?) END
 WHERE operation_id=?`, progress, int64(2*time.Second), int64(2*time.Second), int64(5*time.Minute), id)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE demo_claim_progress SET retry_at=min(?+retry_delay,
 CASE WHEN phase_until>? AND EXISTS(SELECT 1 FROM demo_claim_ops WHERE id=operation_id AND phase NOT IN ('committed','done','aborted')) THEN phase_until ELSE ?+retry_delay END,
 coalesce((SELECT CASE WHEN phase NOT IN ('aborting','committed','done','aborted') AND deadline*1000000000>? THEN deadline*1000000000
 WHEN phase='aborting' AND source_expires_at*1000000000>? THEN source_expires_at*1000000000 ELSE ?+retry_delay END FROM demo_claim_ops WHERE id=operation_id),?+retry_delay))
 WHERE operation_id=?`, now.UnixNano(), now.UnixNano(), now.UnixNano(), now.UnixNano(), now.UnixNano(), now.UnixNano(), now.UnixNano(), id)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// Target changes arrive through the existing watch. Consume each generation
// only after its operation lock is available, so a concurrent pass cannot lose
// the reset. Persist the generation so restart cannot replay an old signal.
// The hint grants no authority; the next pass rereads the record.
func (s *Server) dispatchDemoClaimChanges(ctx context.Context, scope string, generation uint64) error {
	if s.cfg.HostClaim || s.store.claimGated() {
		return nil
	}
	rows, err := s.store.db.QueryContext(ctx, `SELECT id FROM demo_claim_ops WHERE 'apps/'||target_sqid||'/'||app=? AND phase NOT IN ('done','aborted')`, scope)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			break
		}
		ids = append(ids, id)
	}
	if err = errors.Join(err, rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, id := range ids {
		unlock, ok := s.acctLocks.tryLock("demo-claim:" + id)
		if !ok {
			return ErrDemoBusy
		}
		_, err = s.store.db.ExecContext(ctx, `INSERT INTO demo_claim_progress(operation_id,target_generation) VALUES(?,?)
 ON CONFLICT(operation_id) DO UPDATE SET retry_at=0,retry_delay=0,target_generation=excluded.target_generation
 WHERE target_generation<excluded.target_generation`, id, generation)
		unlock()
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) pruneDemoClaims(ctx context.Context, now time.Time) error {
	// demoTx acquires the writer lock with a settings-row update. Avoid that
	// write when neither capabilities nor terminal operations need pruning.
	var due bool
	err := s.store.db.QueryRowContext(ctx, `SELECT
 EXISTS(SELECT 1 FROM demo_claim_flows f WHERE f.expires_at<=? AND NOT EXISTS(SELECT 1 FROM demo_claim_ops o WHERE o.flow_hash=f.hash))
 OR EXISTS(SELECT 1 FROM demo_moved_notices WHERE expires_at<=?)
 OR EXISTS(SELECT 1 FROM demo_claim_ops WHERE source_expires_at<=? AND flow_hash!='')
 OR EXISTS(SELECT 1 FROM demo_claim_ops o JOIN demo_apps d ON d.demo_id=o.demo_id WHERE o.phase IN ('done','aborted') AND d.purged_at>0 AND d.purged_at<=?)`,
		now.Unix(), now.Unix(), now.Add(-24*time.Hour).Unix(), now.Add(-7*24*time.Hour).Unix()).Scan(&due)
	if err != nil || !due {
		return err
	}
	tx, err := s.store.demoTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []struct {
		sql string
		arg any
	}{
		{`DELETE FROM demo_moved_notices WHERE expires_at<=?`, now.Unix()},
		{`DELETE FROM demo_claim_flows WHERE expires_at<=? AND NOT EXISTS(SELECT 1 FROM demo_claim_ops o WHERE o.flow_hash=demo_claim_flows.hash)`, now.Unix()},
		{`DELETE FROM demo_claim_flows WHERE hash IN (SELECT flow_hash FROM demo_claim_ops WHERE source_expires_at<=?)`, now.Add(-24 * time.Hour).Unix()},
		{`UPDATE demo_claim_ops SET flow_hash='' WHERE source_expires_at<=? AND flow_hash!=''`, now.Add(-24 * time.Hour).Unix()},
		{`DELETE FROM demo_claim_flows WHERE hash NOT IN (SELECT flow_hash FROM demo_claim_ops WHERE flow_hash!='') AND expires_at<=?`, now.Unix()},
		{`DELETE FROM demo_claim_progress WHERE operation_id IN (SELECT o.id FROM demo_claim_ops o JOIN demo_apps d ON d.demo_id=o.demo_id WHERE o.phase IN ('done','aborted') AND d.purged_at>0 AND d.purged_at<=?)`, now.Add(-7 * 24 * time.Hour).Unix()},
		{`DELETE FROM demo_claim_commits WHERE operation_id IN (SELECT o.id FROM demo_claim_ops o JOIN demo_apps d ON d.demo_id=o.demo_id WHERE o.phase IN ('done','aborted') AND d.purged_at>0 AND d.purged_at<=?)`, now.Add(-7 * 24 * time.Hour).Unix()},
		{`DELETE FROM demo_claim_ops WHERE phase IN ('done','aborted') AND demo_id IN (SELECT demo_id FROM demo_apps WHERE purged_at>0 AND purged_at<=?)`, now.Add(-7 * 24 * time.Hour).Unix()},
	} {
		if _, err = tx.ExecContext(ctx, q.sql, q.arg); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func demoClaimSourceGuard(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id string) error {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM demo_claim_ops WHERE demo_id=? AND phase!='aborted'`, id).Scan(&n); err != nil {
		return err
	}
	if n != 0 {
		return ErrDemoBusy
	}
	return nil
}
