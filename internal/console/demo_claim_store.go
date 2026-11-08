package console

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/democlaim"
)

const ChallengeDemoClaim = "demo-claim"

type claimFlow struct {
	Hash, DemoID, Lifetime, Address, Person, Method string
	Generation                                      int64
	ExpiresAt                                       time.Time
}

func (s *Store) migrateDemoClaims() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS demo_claim_flows (
 hash TEXT PRIMARY KEY, demo_id TEXT NOT NULL, lifetime TEXT NOT NULL,
 generation INTEGER NOT NULL, address TEXT NOT NULL,
 person TEXT NOT NULL DEFAULT '', method TEXT NOT NULL DEFAULT '',
 expires_at INTEGER NOT NULL);
 CREATE INDEX IF NOT EXISTS demo_claim_flows_demo ON demo_claim_flows(demo_id);
 CREATE TABLE IF NOT EXISTS demo_claim_browsers (
 hash TEXT PRIMARY KEY, flow_hash TEXT NOT NULL, purpose TEXT NOT NULL, expires_at INTEGER NOT NULL);
 CREATE INDEX IF NOT EXISTS demo_claim_browsers_flow ON demo_claim_browsers(flow_hash);
 CREATE TABLE IF NOT EXISTS demo_claim_ops (
 id TEXT PRIMARY KEY, flow_hash TEXT NOT NULL, demo_id TEXT NOT NULL,
 source_lifetime TEXT NOT NULL, source_box TEXT NOT NULL, person TEXT NOT NULL,
 version TEXT NOT NULL, artifact_sha256 TEXT NOT NULL, phase TEXT NOT NULL,
 generation INTEGER NOT NULL, account_id INTEGER NOT NULL, target_sqid TEXT NOT NULL,
 app TEXT NOT NULL, host TEXT NOT NULL, target_lifetime TEXT NOT NULL,
 region TEXT NOT NULL, seed_id TEXT NOT NULL, deadline INTEGER NOT NULL, source_expires_at INTEGER NOT NULL);
 CREATE UNIQUE INDEX IF NOT EXISTS demo_claim_flow_active ON demo_claim_ops(flow_hash) WHERE flow_hash != '';
 CREATE TABLE IF NOT EXISTS demo_claim_progress (
 operation_id TEXT PRIMARY KEY, work BLOB NOT NULL DEFAULT X'', action TEXT NOT NULL DEFAULT '',
 hold_ready INTEGER NOT NULL DEFAULT 0, hold_ack INTEGER NOT NULL DEFAULT 0, snapshot_sha TEXT NOT NULL DEFAULT '', snapshot_bytes INTEGER NOT NULL DEFAULT 0,
 copied INTEGER NOT NULL DEFAULT 0, cleanup INTEGER NOT NULL DEFAULT 0, abort_ack INTEGER NOT NULL DEFAULT 0,
 reason TEXT NOT NULL DEFAULT '', retry_at INTEGER NOT NULL DEFAULT 0, phase_until INTEGER NOT NULL DEFAULT 0);
 CREATE TABLE IF NOT EXISTS demo_claim_commits (operation_id TEXT PRIMARY KEY, demo_id TEXT NOT NULL UNIQUE, committed_at INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS demo_claim_outbox (operation_id TEXT NOT NULL, step TEXT NOT NULL, PRIMARY KEY(operation_id,step));
 CREATE TABLE IF NOT EXISTS demo_moved_notices (demo_id TEXT PRIMARY KEY, host TEXT NOT NULL, target_host TEXT NOT NULL, expires_at INTEGER NOT NULL);
 CREATE UNIQUE INDEX IF NOT EXISTS demo_claim_active ON demo_claim_ops(demo_id) WHERE phase != 'aborted';`)
	if err != nil {
		return err
	}
	for _, stmt := range []string{
		`ALTER TABLE demo_claim_ops ADD COLUMN kept_hash TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE demo_claim_browsers ADD COLUMN operation_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE demo_claim_browsers ADD COLUMN reveal INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE apps ADD COLUMN claimed_source TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE demo_claim_ops ADD COLUMN source_job_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE demo_claim_ops ADD COLUMN source_sha256 TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE demo_claim_ops ADD COLUMN source_bytes INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE demo_claim_progress ADD COLUMN source_copied INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE demo_claim_progress ADD COLUMN hold_cleared INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE demo_claim_progress ADD COLUMN retry_delay INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE demo_claim_progress ADD COLUMN target_generation INTEGER NOT NULL DEFAULT 0`,
	} {
		if _, err = s.db.Exec(stmt); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	_, err = s.db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS demo_claim_kept ON demo_claim_ops(kept_hash) WHERE kept_hash!=''`)
	return err
}

func (s *Store) demoClaimFlow(ctx context.Context, raw string, now time.Time) (claimFlow, error) {
	b, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	if err != nil || len(b) != 32 || base64.RawURLEncoding.EncodeToString(b) != raw {
		return claimFlow{}, ErrDemoToken
	}
	return s.demoClaimFlowByHash(ctx, hashToken(raw), now)
}

// Read proof flows only while the bound anonymous lifetime and generation live.
// Task 5 supplies the separate status-only path for reserved operations.
func (s *Store) demoClaimFlowByHash(ctx context.Context, hash string, now time.Time) (claimFlow, error) {
	if s.claimGated() {
		return claimFlow{}, ErrDemoToken
	}
	var f claimFlow
	var expires int64
	err := s.db.QueryRowContext(ctx, `SELECT f.hash,f.demo_id,f.lifetime,f.generation,f.address,f.person,f.method,f.expires_at
 FROM demo_claim_flows f JOIN demo_apps d ON d.demo_id=f.demo_id
 JOIN apps a ON a.account_id=d.account_id AND a.app=d.app
 WHERE f.hash=? AND f.expires_at>? AND a.expires_at>?
 AND a.demo_id=d.demo_id AND a.lifetime=f.lifetime AND d.generation=f.generation
 AND a.deleted_at=0 AND a.restoring=0 AND d.state='anonymous' AND d.purged_at=0 AND d.claim_token_hash IS NOT NULL`, hash, now.Unix(), now.Unix()).
		Scan(&f.Hash, &f.DemoID, &f.Lifetime, &f.Generation, &f.Address, &f.Person, &f.Method, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrDemoToken
	}
	f.ExpiresAt = time.Unix(expires, 0)
	return f, err
}

// Called with the demo lifecycle lock held. The INSERT also binds the current
// database state, so another Store cannot insert a flow for a stale lifetime.
func (s *Store) createDemoClaimFlow(ctx context.Context, raw, address string, d DemoRow, life AppLife, now time.Time) (claimFlow, error) {
	f := newDemoClaimFlow(raw, address, d, life, now)
	expires := f.ExpiresAt.Unix()
	tx, err := s.demoTx(ctx)
	if err != nil {
		return claimFlow{}, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO demo_claim_flows(hash,demo_id,lifetime,generation,address,expires_at)
 SELECT ?,d.demo_id,a.lifetime,d.generation,?,? FROM demo_apps d
 JOIN apps a ON a.account_id=d.account_id AND a.app=d.app
 WHERE d.demo_id=? AND a.demo_id=d.demo_id AND a.lifetime=? AND d.generation=?
 AND a.deleted_at=0 AND a.restoring=0 AND d.state='anonymous' AND d.purged_at=0 AND d.claim_token_hash IS NOT NULL AND a.expires_at>?`,
		f.Hash, f.Address, expires, d.ID, life.Lifetime, d.Generation, now.Unix())
	if err != nil {
		return claimFlow{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return claimFlow{}, err
	}
	if n != 1 {
		return claimFlow{}, ErrDemoToken
	}
	if err = tx.Commit(); err != nil {
		return claimFlow{}, err
	}
	return f, nil
}

func newDemoClaimFlow(raw, address string, d DemoRow, life AppLife, now time.Time) claimFlow {
	expires := now.Add(15 * time.Minute).Unix()
	if life.ExpiresAt < expires {
		expires = life.ExpiresAt
	}
	f := claimFlow{Hash: hashToken(raw), DemoID: d.ID, Lifetime: life.Lifetime, Generation: d.Generation, Address: address, ExpiresAt: time.Unix(expires, 0)}
	return f
}

const demoClaimOpColumns = `id,flow_hash,demo_id,source_lifetime,source_box,person,version,artifact_sha256,phase,generation,account_id,target_sqid,app,host,target_lifetime,region,seed_id,deadline,source_expires_at,source_job_id,source_sha256,source_bytes`

func scanDemoClaimOp(row interface{ Scan(...any) error }) (claimOp, error) {
	var op claimOp
	var deadline int64
	err := row.Scan(&op.ID, &op.FlowHash, &op.DemoID, &op.SourceLifetime, &op.SourceBox, &op.Person, &op.Version, &op.ArtifactSHA256, &op.Phase, &op.Generation, &op.Target.AccountID, &op.Target.Sqid, &op.Target.App, &op.Target.Host, &op.Target.Lifetime, &op.Target.Region, &op.Target.SeedID, &deadline, &op.SourceExpiresAt, &op.SourceJobID, &op.SourceSHA256, &op.SourceBytes)
	op.Deadline = time.Unix(deadline, 0)
	return op, err
}
func (s *Store) demoClaimOpForFlow(ctx context.Context, hash string) (claimOp, error) {
	return scanDemoClaimOp(s.db.QueryRowContext(ctx, `SELECT `+demoClaimOpColumns+` FROM demo_claim_ops WHERE flow_hash=?`, hash))
}

// Writer-lock rechecks prevent a removed membership, expired flow or competing
// claim from leaving either a partial app row or an uncharged destination.
func (s *Store) reserveDemoClaimRows(ctx context.Context, f claimFlow, op claimOp, source string) (claimOp, error) {
	tx, err := s.demoTx(ctx)
	if err != nil {
		return claimOp{}, err
	}
	defer tx.Rollback()
	if !demoServingEnabled(ctx, tx) {
		return claimOp{}, ErrDemoToken
	}
	var n int
	err = tx.QueryRowContext(ctx, `SELECT count(*) FROM memberships m JOIN accounts a ON a.id=m.account_id
 WHERE a.id=? AND a.sqid=? AND a.deleted_at=0 AND m.address=? AND m.role IN ('owner','member')`, op.Target.AccountID, op.Target.Sqid, op.Person).Scan(&n)
	if err != nil {
		return claimOp{}, err
	}
	if n != 1 {
		return claimOp{}, errDemoClaimAccount
	}
	now := time.Now()
	err = tx.QueryRowContext(ctx, `SELECT a.expires_at,d.assigned_box,d.generation FROM demo_claim_flows f JOIN demo_apps d ON d.demo_id=f.demo_id
 JOIN apps a ON a.account_id=d.account_id AND a.app=d.app
 WHERE f.hash=? AND f.person=? AND f.demo_id=? AND f.lifetime=? AND f.generation=? AND f.expires_at>?
 AND a.demo_id=d.demo_id AND a.lifetime=f.lifetime AND d.generation=f.generation AND a.expires_at>?
 AND a.deleted_at=0 AND a.restoring=0 AND d.state='anonymous' AND d.purged_at=0 AND d.claim_token_hash IS NOT NULL AND d.active_job_id=''`,
		f.Hash, f.Person, f.DemoID, f.Lifetime, f.Generation, now.Unix(), now.Unix()).Scan(&op.SourceExpiresAt, &op.SourceBox, &op.Generation)
	if errors.Is(err, sql.ErrNoRows) {
		return claimOp{}, ErrDemoToken
	}
	if err != nil {
		return claimOp{}, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM demo_claim_ops WHERE demo_id=? AND phase!='aborted'`, f.DemoID).Scan(&n); err != nil {
		return claimOp{}, err
	}
	if n != 0 {
		return claimOp{}, ErrDemoBusy
	}
	var host string
	if err = tx.QueryRowContext(ctx, `SELECT host FROM demo_apps WHERE demo_id=?`, op.DemoID).Scan(&host); err != nil {
		return claimOp{}, err
	}
	if err = reserveDemoMovedCapacity(ctx, tx, &democlaim.Moved{DemoID: op.DemoID, Host: host, TargetHost: op.Target.Host, ExpiresAt: op.SourceExpiresAt}, now); err != nil {
		return claimOp{}, err
	}
	op.Deadline = now.Add(5 * time.Minute)
	if op.Deadline.Unix() > op.SourceExpiresAt {
		op.Deadline = time.Unix(op.SourceExpiresAt, 0)
	}
	created, err := insertAppRow(tx, newAppRow{AccountID: op.Target.AccountID, App: op.Target.App, CreatedBy: op.Person, CreatedAt: now.Unix(), Region: op.Target.Region, RegionSource: source, DemoClaimOp: op.ID})
	if err != nil {
		return claimOp{}, err
	}
	if !created {
		return claimOp{}, ErrDemoNameTaken
	}
	if err = tx.QueryRowContext(ctx, `SELECT lifetime FROM apps WHERE account_id=? AND app=?`, op.Target.AccountID, op.Target.App).Scan(&op.Target.Lifetime); err != nil {
		return claimOp{}, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO demo_claim_ops (`+demoClaimOpColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, op.ID, op.FlowHash, op.DemoID, op.SourceLifetime, op.SourceBox, op.Person, op.Version, op.ArtifactSHA256, op.Phase, op.Generation, op.Target.AccountID, op.Target.Sqid, op.Target.App, op.Target.Host, op.Target.Lifetime, op.Target.Region, op.Target.SeedID, op.Deadline.Unix(), op.SourceExpiresAt, op.SourceJobID, op.SourceSHA256, op.SourceBytes)
	if err != nil {
		return claimOp{}, err
	}
	if op.keptToken != "" {
		if _, err = tx.ExecContext(ctx, `UPDATE demo_claim_ops SET kept_hash=? WHERE id=?`, hashToken(op.keptToken), op.ID); err != nil {
			return claimOp{}, err
		}
	}
	// Reservation atomically replaces browser proof authority with one-operation
	// status authority. The proof flow's deadline remains unchanged.
	if _, err = tx.ExecContext(ctx, `UPDATE demo_claim_browsers SET purpose=?,expires_at=? WHERE flow_hash=? AND purpose=? AND expires_at>?`, demoClaimBrowserStatusPurpose, demoClaimResultExpiry(op).Unix(), f.Hash, demoClaimBrowserPurpose, now.Unix()); err != nil {
		return claimOp{}, err
	}
	if err = tx.Commit(); err != nil {
		return claimOp{}, err
	}
	return op, nil
}

// Only subtract things the caller's ordinary count actually included. A
// missing/trashed app still reserves both slots until cleanup is confirmed.
func (s *Store) demoClaimReservedThings(ctx context.Context, accountID int64, live map[string]bool, records map[string]bool) (int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT app,host FROM demo_claim_ops WHERE account_id=? AND phase NOT IN ('done','aborted')`, accountID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	extra := 0
	for rows.Next() {
		var app, host string
		if err := rows.Scan(&app, &host); err != nil {
			return 0, err
		}
		extra += 2
		if live[app] {
			extra--
			if records[app+"/"+host] {
				extra--
			}
		}
	}
	return extra, rows.Err()
}

func (s *Store) demoClaimStatusFlow(ctx context.Context, raw string, now time.Time) (claimFlow, error) {
	b, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	if err != nil || len(b) != 32 || base64.RawURLEncoding.EncodeToString(b) != raw || s.claimGated() {
		return claimFlow{}, ErrDemoToken
	}
	hash := hashToken(raw)
	op, err := s.demoClaimOpForFlow(ctx, hash)
	if errors.Is(err, sql.ErrNoRows) {
		return s.demoClaimFlowByHash(ctx, hash, now)
	}
	if err != nil {
		return claimFlow{}, err
	}
	if now.Unix() >= op.SourceExpiresAt+int64((24*time.Hour).Seconds()) {
		return claimFlow{}, ErrDemoToken
	}
	return claimFlow{Hash: hash, DemoID: op.DemoID, Lifetime: op.SourceLifetime, Generation: op.Generation, Person: op.Person}, nil
}
