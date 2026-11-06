package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"log"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

type demoMovedCache struct {
	mu       sync.Mutex
	notices  []democlaim.Moved
	key      [32]byte
	wire     []byte
	rejected map[string]bool
}

func (s *Server) demoClaimMovedReady(ctx context.Context) error {
	_, err := s.demoClaimMovedGates(ctx)
	return err
}

func (s *Server) demoClaimMovedGates(ctx context.Context) (demoClaimGates, error) {
	var gates demoClaimGates
	gates.check("releases", s.cfg.Releases != nil)
	if s.cfg.Releases == nil {
		return gates, gates.err()
	}
	snap, err := s.liveEdges(ctx)
	gates.check("edges-evidence", err == nil && snap.EvidenceComplete() && len(snap.Files) != 0)
	firstErr := gates.err()
	boxes, err := status.LoadBoxes(ctx, s.cfg.Releases)
	gates.check("box-status", err == nil)
	if firstErr == nil {
		firstErr = err
	}
	capable := map[string]bool{}
	seen := map[string]bool{}
	for _, b := range boxes {
		if seen[b.Label] {
			capable[b.Label] = false
			continue
		}
		seen[b.Label] = true
		capable[b.Label] = !status.BoxStale(b, time.Now(), status.SnapshotPeriod) && b.Metrics != nil && slices.Contains(b.Metrics.Capabilities, democlaim.MovedCapability)
	}
	counted := 0
	for _, f := range snap.Files {
		if !demoClaimEdge(f) {
			continue
		}
		counted++
		gates.check("moved-box:"+f.Box, capable[f.Box])
		gates.check("moved-edge:"+f.Box, slices.Contains(f.Capabilities, democlaim.MovedCapability))
	}
	gates.check("no-shared-edges", counted != 0)
	if firstErr != nil {
		return gates, firstErr
	}
	return gates, gates.err()
}

// Pending operations reserve their eventual wire size in the same writer
// transaction as the app reservation. Commit rechecks this before consuming
// the claim token. Expired notices and aborted reservations consume no space.
func reserveDemoMovedCapacity(ctx context.Context, tx *sql.Tx, candidate *democlaim.Moved, now time.Time) error {
	rows, err := tx.QueryContext(ctx, `SELECT demo_id,host,target_host,expires_at FROM demo_moved_notices WHERE expires_at>?
 UNION ALL SELECT o.demo_id,d.host,o.host,o.source_expires_at FROM demo_claim_ops o JOIN demo_apps d ON d.demo_id=o.demo_id
 WHERE o.phase NOT IN ('aborted','done') AND o.source_expires_at>? AND NOT EXISTS(SELECT 1 FROM demo_moved_notices n WHERE n.demo_id=o.demo_id)`, now.Unix(), now.Unix())
	if err != nil {
		return err
	}
	defer rows.Close()
	var notices []democlaim.Moved
	for rows.Next() {
		var r democlaim.Moved
		if err = rows.Scan(&r.DemoID, &r.Host, &r.TargetHost, &r.ExpiresAt); err != nil {
			return err
		}
		notices = append(notices, r)
		if len(notices) > democlaim.MaxMovedEntries {
			return democlaim.ErrMoved
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if candidate != nil {
		notices = append(notices, *candidate)
	}
	if !democlaim.MovedFits(notices) {
		return democlaim.ErrMoved
	}
	return nil
}

// This source does not join apps or depend on source serving membership.
// Open must have completed before any member of the snapshot is published.
func (s *Server) demoMovedSnapshot(ctx context.Context) ([]byte, error) {
	s.demoMoved.mu.Lock()
	defer s.demoMoved.mu.Unlock()
	rejected := map[string]bool{}
	defer func() { s.demoMoved.rejected = rejected }()
	rows, err := s.store.db.QueryContext(ctx, `SELECT n.demo_id,n.host,n.target_host,n.expires_at,o.target_sqid,o.app
 FROM demo_moved_notices n JOIN demo_claim_ops o ON o.demo_id=n.demo_id
 JOIN demo_claim_commits c ON c.operation_id=o.id
 WHERE n.expires_at>? AND NOT EXISTS(SELECT 1 FROM demo_claim_outbox b WHERE b.operation_id=o.id AND b.step='open') ORDER BY n.host`, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	notices := []democlaim.Moved{}
	for rows.Next() {
		var r democlaim.Moved
		var acct, app string
		if err = rows.Scan(&r.DemoID, &r.Host, &r.TargetHost, &r.ExpiresAt, &acct, &app); err != nil {
			return nil, err
		}
		if r.TargetHost != s.apexHost(acct, app) || !democlaim.MovedDomains(r, s.cfg.Demo.Domain, s.cfg.AppsDomain) || !democlaim.MovedFits([]democlaim.Moved{r}) {
			rejected[r.DemoID] = true
			if !s.demoMoved.rejected[r.DemoID] {
				log.Printf("console: demo moved: skipping invalid notice %s", r.DemoID)
			}
			continue
		}
		notices = append(notices, r)
		if len(notices) > democlaim.MaxMovedEntries {
			return nil, democlaim.ErrMoved
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	key := sha256.Sum256(s.cfg.Key)
	if s.demoMoved.wire != nil && s.demoMoved.key == key && slices.Equal(s.demoMoved.notices, notices) {
		return s.demoMoved.wire, nil
	}
	wire, err := democlaim.SignMoved(s.cfg.Key, notices)
	if err != nil {
		return nil, err
	}
	s.demoMoved.notices, s.demoMoved.key, s.demoMoved.wire = notices, key, wire
	return wire, nil
}
func (s *Server) publishDemoMoved(ctx context.Context) error {
	defer s.acctLocks.lock("demo-moved-publication")()
	for range 4 {
		old, etag, err := s.cfg.Releases.Get(ctx, democlaim.MovedKey)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		wire, err := s.demoMovedSnapshot(ctx)
		if err != nil {
			return err
		}
		if !bytes.Equal(old, wire) {
			if _, err = s.cfg.Releases.Put(ctx, democlaim.MovedKey, wire, etag); errors.Is(err, release.ErrCASConflict) {
				continue
			} else if err != nil {
				return err
			}
			s.bumpSerial(ctx)
		}
		// A store's automatic bump is best effort. Confirm this scope before
		// completing the outbox, because unchanged ticks do no snapshot reads.
		if err = release.BumpChangeIndex(ctx, s.cfg.Releases, democlaim.MovedKey); err != nil {
			return err
		}
		// Wake every connected demo fleet edge, including boxes whose original
		// source has already been purged. The stream never polls the bucket.
		s.demoJobs.mu.Lock()
		for _, p := range s.demoJobs.peers {
			select {
			case p.wake <- struct{}{}:
			default:
			}
		}
		s.demoJobs.mu.Unlock()
		return nil
	}
	return release.ErrCASConflict
}
