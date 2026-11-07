package console

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const demoClaimBrowserPurpose = "demo-claim-browser"
const demoClaimBrowserStatusPurpose = "demo-claim-status"

func demoClaimResultExpiry(op claimOp) time.Time {
	return time.Unix(op.SourceExpiresAt, 0).Add(24 * time.Hour)
}

// Browser credentials are independent of agent flow tokens. Only their hashes
// are persisted, so even a cookie submitted to an agent door grants nothing.
func (s *Store) attachDemoClaimBrowser(ctx context.Context, raw string, f claimFlow) error {
	tx, err := s.demoTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `DELETE FROM demo_claim_browsers WHERE expires_at<=?`, time.Now().Unix()); err != nil {
		return err
	}
	purpose, expires := demoClaimBrowserPurpose, f.ExpiresAt
	// Link completion can race reservation in the original browser.
	op, opErr := scanDemoClaimOp(tx.QueryRowContext(ctx, `SELECT `+demoClaimOpColumns+` FROM demo_claim_ops WHERE flow_hash=?`, f.Hash))
	if opErr == nil {
		purpose, expires = demoClaimBrowserStatusPurpose, demoClaimResultExpiry(op)
	} else if !errors.Is(opErr, sql.ErrNoRows) {
		return opErr
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO demo_claim_browsers(hash,flow_hash,purpose,expires_at) VALUES(?,?,?,?)`, hashToken(raw), f.Hash, purpose, expires.Unix())
	if err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) demoClaimBrowserHash(ctx context.Context, raw string, now time.Time) (string, error) {
	if s.claimGated() || raw == "" {
		return "", ErrDemoToken
	}
	var hash string
	err := s.db.QueryRowContext(ctx, `SELECT b.flow_hash FROM demo_claim_browsers b WHERE b.hash=? AND b.operation_id='' AND b.expires_at>?
 AND (b.purpose=? OR (b.purpose=? AND EXISTS (SELECT 1 FROM demo_claim_ops o WHERE o.flow_hash=b.flow_hash AND o.source_expires_at+86400>?)))`, hashToken(raw), now.Unix(), demoClaimBrowserPurpose, demoClaimBrowserStatusPurpose, now.Unix()).Scan(&hash)
	if err != nil {
		return "", ErrDemoToken
	}
	return hash, nil
}

// This classifies the flow's origin, not its current permissions. An email-link
// completion may still be attaching its cookie when another browser reserves.
func (s *Store) isDemoClaimBrowser(ctx context.Context, hash string) bool {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM demo_claim_browsers WHERE flow_hash=? AND purpose IN (?,?)`, hash, demoClaimBrowserPurpose, demoClaimBrowserStatusPurpose).Scan(&n)
	return err == nil && n > 0
}

// Called under the old flow's lock and the demo lifecycle lock. Replacement,
// old proof invalidation and browser rebinding are one transaction.
func (s *Store) replaceDemoClaimBrowserFlow(ctx context.Context, f claimFlow, address string, now time.Time) (claimFlow, error) {
	raw, err := randomToken()
	if err != nil {
		return claimFlow{}, err
	}
	hash := hashToken(raw)
	tx, err := s.demoTx(ctx)
	if err != nil {
		return claimFlow{}, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO demo_claim_flows(hash,demo_id,lifetime,generation,address,expires_at)
 SELECT ?,demo_id,lifetime,generation,?,expires_at FROM demo_claim_flows
 WHERE hash=? AND person='' AND expires_at>?
 AND NOT EXISTS (SELECT 1 FROM demo_claim_ops WHERE flow_hash=?)
 AND EXISTS (SELECT 1 FROM demo_claim_browsers WHERE flow_hash=? AND purpose=? AND expires_at>?)`, hash, address, f.Hash, now.Unix(), f.Hash, f.Hash, demoClaimBrowserPurpose, now.Unix())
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
	if _, err = tx.ExecContext(ctx, `UPDATE demo_claim_browsers SET flow_hash=? WHERE flow_hash=? AND purpose=?`, hash, f.Hash, demoClaimBrowserPurpose); err != nil {
		return claimFlow{}, err
	}
	if err = deleteBound(tx, ChallengeDemoClaim, f.Hash); err != nil {
		return claimFlow{}, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM demo_claim_flows WHERE hash=?`, f.Hash); err != nil {
		return claimFlow{}, err
	}
	if err = tx.Commit(); err != nil {
		return claimFlow{}, err
	}
	f.Hash, f.Address = hash, address
	return f, nil
}
