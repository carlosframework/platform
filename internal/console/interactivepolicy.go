package console

// The interactive session policy (spec
// docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md §6):
// per app, whether each session needs a passkey approval, whether a second
// owner must approve too, and a session limit.
//
// The policy lives in the console database, keyed by the app row's
// lifetime (apps.lifetime, minted by insertAppRow), not by account and
// name. So it belongs to one life of the app:
//
//   - rename and move keep the row's lifetime, so the policy follows with
//     no copy, and the old name is back at the defaults;
//   - trash keeps the row and its lifetime, so the policy survives restore;
//   - every path that deletes the row (purge, a linked app's delete, a
//     claim-mode purge, demo expiry, a demo claim's abort, an account reap)
//     ends the lifetime: the next app of that name has a new one and starts
//     at the defaults. Each of them forgets dead lifetimes in its own
//     transaction (forgetDeadLifetimesTx), and the sweep (SweepInteractive)
//     is the backstop for any that does not.
//
// No row means the defaults, which are the strictest passkey setting: a
// missing or lost row is gated.

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const (
	// interactiveLimitMin and interactiveLimitMax bound a per-app session
	// limit (spec §6.2): whole minutes from 5 minutes to the 6 hour maximum.
	interactiveLimitMin = 5 * 60
	interactiveLimitMax = 6 * 60 * 60
)

var (
	// errPolicyOwnerNeedsPasskey: owner approval is a second passkey
	// approval, after the requester's, so it needs passkey approval on.
	errPolicyOwnerNeedsPasskey = errors.New("console: owner approval needs passkey approval on")
	// errPolicyOwnerNeedsTwoOwners: someone other than the requester must
	// be able to approve.
	errPolicyOwnerNeedsTwoOwners = errors.New("console: owner approval needs at least two owners in the account")
	// errPolicyLimitRange: a limit outside 5 minutes to 6 hours, or not in
	// whole minutes.
	errPolicyLimitRange = errors.New("console: the session limit must be whole minutes from 5 minutes to 6 hours")
	// errAppLifetimeNone: the account holds no app row of that name, or the
	// lifetime names no app row.
	errAppLifetimeNone = errors.New("console: no app holds that name or lifetime")
)

// InteractivePolicy is one app's interactive session policy. The zero value
// is the defaults: passkey approval on, owner approval off, no app limit.
type InteractivePolicy struct {
	// PasskeyOff turns the per-session passkey approval off (an owner's
	// approved loosening).
	PasskeyOff bool
	// OwnerApproval asks a second owner to approve each session too.
	OwnerApproval bool
	// LimitSeconds is the app's session limit; 0 is none (the 6 hour
	// maximum).
	LimitSeconds int
}

// Valid applies the combination rules (spec §6.2) for an account with
// owners owners.
func (p InteractivePolicy) Valid(owners int) error {
	if p.OwnerApproval && p.PasskeyOff {
		return errPolicyOwnerNeedsPasskey
	}
	if p.OwnerApproval && owners < 2 {
		return errPolicyOwnerNeedsTwoOwners
	}
	if p.LimitSeconds != 0 && (p.LimitSeconds < interactiveLimitMin || p.LimitSeconds > interactiveLimitMax || p.LimitSeconds%60 != 0) {
		return errPolicyLimitRange
	}
	return nil
}

// Loosens reports whether moving from p to next takes any protection away:
// passkey approval turned off, owner approval turned off, or the limit
// raised or removed. A change that loosens anything is a loosening, whatever
// else it tightens (spec §6.3).
func (p InteractivePolicy) Loosens(next InteractivePolicy) bool {
	switch {
	case !p.PasskeyOff && next.PasskeyOff:
		return true
	case p.OwnerApproval && !next.OwnerApproval:
		return true
	case p.LimitSeconds != 0 && (next.LimitSeconds == 0 || next.LimitSeconds > p.LimitSeconds):
		return true
	}
	return false
}

// migrateInteractivePolicies creates the policy table, and an index on
// apps.lifetime for the dead-lifetime checks here and in the approvals.
func (s *Store) migrateInteractivePolicies() error {
	// Migrations run at open, before any request: there is no caller's
	// context to pass on.
	ctx := context.Background()
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS interactive_policies (
  lifetime       TEXT PRIMARY KEY,
  passkey_off    INTEGER NOT NULL DEFAULT 0,
  owner_approval INTEGER NOT NULL DEFAULT 0,
  limit_seconds  INTEGER NOT NULL DEFAULT 0,
  updated_at     INTEGER NOT NULL,
  updated_by     TEXT NOT NULL
);`,
		`CREATE INDEX IF NOT EXISTS apps_by_lifetime ON apps (lifetime);`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

// rowQuerier is what a lookup needs; a Store handle and a transaction both
// have it.
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// AppLifetimeTx is the lifetime of the app row (account, app) as tx sees
// it, and whether the row is trashed. No row, or a row with no lifetime, is
// errAppLifetimeNone.
func (s *Store) AppLifetimeTx(ctx context.Context, tx *sql.Tx, accountID int64, app string) (lifetime string, trashed bool, err error) {
	return appLifetimeQ(ctx, tx, accountID, app)
}

// AppLifetime is AppLifetimeTx outside a transaction.
func (s *Store) AppLifetime(ctx context.Context, accountID int64, app string) (lifetime string, trashed bool, err error) {
	return appLifetimeQ(ctx, s.db, accountID, app)
}

func appLifetimeQ(ctx context.Context, q rowQuerier, accountID int64, app string) (string, bool, error) {
	var lifetime string
	var deletedAt int64
	err := q.QueryRowContext(ctx, `SELECT lifetime, deleted_at FROM apps WHERE account_id = ? AND app = ?`,
		accountID, app).Scan(&lifetime, &deletedAt)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && lifetime == "") {
		return "", false, errAppLifetimeNone
	}
	if err != nil {
		return "", false, err
	}
	return lifetime, deletedAt != 0, nil
}

// InteractivePolicyOf is the policy of the app lifetime; no row is the zero
// value, the defaults.
func (s *Store) InteractivePolicyOf(ctx context.Context, lifetime string) (InteractivePolicy, error) {
	return interactivePolicyQ(ctx, s.db, lifetime)
}

// interactivePolicyTx is InteractivePolicyOf inside tx, for a caller that
// re-checks the policy in the transaction that acts on it.
func interactivePolicyTx(ctx context.Context, tx *sql.Tx, lifetime string) (InteractivePolicy, error) {
	return interactivePolicyQ(ctx, tx, lifetime)
}

func interactivePolicyQ(ctx context.Context, q rowQuerier, lifetime string) (InteractivePolicy, error) {
	var p InteractivePolicy
	var passkeyOff, owner int
	err := q.QueryRowContext(ctx, `SELECT passkey_off, owner_approval, limit_seconds FROM interactive_policies WHERE lifetime = ?`,
		lifetime).Scan(&passkeyOff, &owner, &p.LimitSeconds)
	if errors.Is(err, sql.ErrNoRows) {
		return InteractivePolicy{}, nil
	}
	if err != nil {
		return InteractivePolicy{}, err
	}
	p.PasskeyOff, p.OwnerApproval = passkeyOff != 0, owner != 0
	return p, nil
}

// putInteractivePolicyTx writes the policy of the app lifetime inside tx.
// The zero value is the defaults and deletes the row. A lifetime that names
// no app row is errAppLifetimeNone and writes nothing, so a write that
// raced a purge cannot leave a row behind. The caller has checked Valid.
func putInteractivePolicyTx(ctx context.Context, tx *sql.Tx, lifetime string, p InteractivePolicy, by string, now time.Time) error {
	if lifetime == "" {
		return errAppLifetimeNone
	}
	if p == (InteractivePolicy{}) {
		_, err := tx.ExecContext(ctx, `DELETE FROM interactive_policies WHERE lifetime = ?`, lifetime)
		return err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO interactive_policies (lifetime, passkey_off, owner_approval, limit_seconds, updated_at, updated_by)
SELECT ?, ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM apps WHERE lifetime = ?)
ON CONFLICT (lifetime) DO UPDATE SET passkey_off = excluded.passkey_off, owner_approval = excluded.owner_approval,
  limit_seconds = excluded.limit_seconds, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
		lifetime, boolInt(p.PasskeyOff), boolInt(p.OwnerApproval), p.LimitSeconds, now.Unix(), by, lifetime)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return errAppLifetimeNone
	}
	return nil
}

// PutInteractivePolicy is putInteractivePolicyTx in a transaction of its
// own.
func (s *Store) PutInteractivePolicy(ctx context.Context, lifetime string, p InteractivePolicy, by string, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := putInteractivePolicyTx(ctx, tx, lifetime, p, by, now); err != nil {
		return err
	}
	return tx.Commit()
}

// forgetDeadLifetimesTx removes, inside tx, the state of every app lifetime
// that no longer names an app row: its interactive policy row, its live
// approvals (cancelled), its icons and when they were last looked for
// (appicon_store.go, appicon_find.go), and its process sizes with their
// publication state (processsizes_store.go). Each path that deletes an app
// row runs it in the transaction of the delete, after it; the sweep runs it as the
// backstop. A lifetime that still names a row, trashed included, is not
// touched, and neither is anything that has no lifetime (the deployment's
// console_obligations).
func forgetDeadLifetimesTx(ctx context.Context, tx *sql.Tx, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM interactive_policies
WHERE NOT EXISTS (SELECT 1 FROM apps WHERE apps.lifetime = interactive_policies.lifetime)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM app_icon_looks
WHERE NOT EXISTS (SELECT 1 FROM apps WHERE apps.lifetime = app_icon_looks.lifetime)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM app_icons
WHERE NOT EXISTS (SELECT 1 FROM apps WHERE apps.lifetime = app_icons.lifetime)`); err != nil {
		return err
	}
	if err := forgetDeadProcessSizesTx(ctx, tx); err != nil {
		return err
	}
	return cancelDeadLifetimeApprovalsTx(ctx, tx, now)
}

// SweepInteractive is the interactive state's housekeeping, run by the run
// sweep: the dead lifetimes' state, for any removal path that did not
// forget it itself, and the approvals' expiry and 90-day prune
// (sweepApprovalsTx). A console with the claim SQL gate armed refuses
// interactive sessions, so it has nothing here to sweep.
func (s *Store) SweepInteractive(ctx context.Context, now time.Time) error {
	if s.claimGated() {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := forgetDeadLifetimesTx(ctx, tx, now); err != nil {
		return err
	}
	if err := sweepApprovalsTx(ctx, tx, now); err != nil {
		return err
	}
	return tx.Commit()
}

// InteractivePolicyChange is a settings approval's exact change: each field
// set is a setting the request changes, nil leaves it alone. It is a
// change, not a whole policy, so applying it re-runs against the policy row
// as it is at approval time (spec §6.3): a tightening that landed
// meanwhile is kept, and the §6.2 rules are re-run on the result.
type InteractivePolicyChange struct {
	PasskeyOff    *bool `json:"passkey_off,omitempty"`
	OwnerApproval *bool `json:"owner_approval,omitempty"`
	LimitSeconds  *int  `json:"limit_seconds,omitempty"`
}

// Apply is p with the change made.
func (c InteractivePolicyChange) Apply(p InteractivePolicy) InteractivePolicy {
	if c.PasskeyOff != nil {
		p.PasskeyOff = *c.PasskeyOff
	}
	if c.OwnerApproval != nil {
		p.OwnerApproval = *c.OwnerApproval
	}
	if c.LimitSeconds != nil {
		p.LimitSeconds = *c.LimitSeconds
	}
	return p
}
