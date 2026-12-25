package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// What an operator stopped (spec 2026-12-23-operator-review-and-suspension
// §5). One row per action, and the rows not undone are the only record of
// what is off: the hosts, the refused changes, the email, push and storage
// holds and the refused sign-ins are all worked out from them.

// The kinds of operator action. Stored; keep the strings.
const (
	actionAccount = "account"
	actionPerson  = "person"
	actionApp     = "app"
)

// actionLimitWindow is what a moderator's daily limit counts over.
const actionLimitWindow = 24 * time.Hour

// OperatorAction is one suspension or takedown.
type OperatorAction struct {
	ID        int64
	Kind      string
	Address   string // a person's
	AccountID int64  // an account's or an app's; 0 for a person
	Account   string // the account's sqid
	App       string // an app's
	Reason    string
	Evidence  string
	By        string // who acted; for a credential, the address of its minter
	// Credential is the moderator's credential_id, which survives a rotate
	// and is fresh on every mint. "" when a person acted.
	Credential   string
	At           time.Time
	UndoneAt     time.Time // zero while it is open
	UndoneBy     string
	UndoneReason string
	// Parts is how far each part of it has got (partApps and the rest):
	// partDone or partFailed, and none before the first try.
	Parts map[string]string
}

// target is a's stored target: an address, a sqid, or sqid/app.
func (a OperatorAction) target() string {
	switch a.Kind {
	case actionPerson:
		return a.Address
	case actionApp:
		return a.Account + "/" + a.App
	}
	return a.Account
}

// ActionOpenError is a second action on a target that is already stopped.
type ActionOpenError struct{ ID int64 }

func (e *ActionOpenError) Error() string { return fmt.Sprintf("already stopped by action %d", e.ID) }

var (
	// ErrActionLimit is a moderator past its daily limit.
	ErrActionLimit = errors.New("the daily limit is reached")
	// ErrActionUndone is an undo of an action already undone, or unknown.
	ErrActionUndone = errors.New("the action is not open")
)

// The emails an action owes: one to each ops owner when an agent acts, and
// the owners' notice. Stored; keep the strings.
const (
	opMailOps    = "ops"
	opMailOwner  = "owner"
	opMailQueued = "queued"
	opMailHeld   = "held"
)

// operatorMailRow is one email to write with an action.
type operatorMailRow struct{ Kind, To, State string }

// migrateOperatorActions creates the actions and their emails, and
// account_plans.operator_disabled, the hosts the open ones turn off
// (opactions_hosts.go).
func (s *Store) migrateOperatorActions() error {
	ctx := context.Background()
	if _, err := s.db.ExecContext(ctx, `ALTER TABLE account_plans ADD COLUMN operator_disabled TEXT NOT NULL DEFAULT ''`); err != nil &&
		!strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	_, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS operator_actions (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  kind          TEXT NOT NULL,
  target        TEXT NOT NULL,
  account_id    INTEGER NOT NULL DEFAULT 0,
  reason        TEXT NOT NULL,
  evidence      TEXT NOT NULL DEFAULT '',
  by            TEXT NOT NULL,
  credential    TEXT NOT NULL DEFAULT '',
  created_at    INTEGER NOT NULL,
  undone_at     INTEGER NOT NULL DEFAULT 0,
  undone_by     TEXT NOT NULL DEFAULT '',
  undone_reason TEXT NOT NULL DEFAULT '',
  parts         TEXT NOT NULL DEFAULT '{}',
  settled_at    INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX IF NOT EXISTS operator_actions_open ON operator_actions (kind, target) WHERE undone_at = 0;
CREATE INDEX IF NOT EXISTS operator_actions_account ON operator_actions (account_id) WHERE undone_at = 0;
CREATE INDEX IF NOT EXISTS operator_actions_agent ON operator_actions (created_at) WHERE credential != '';
CREATE TABLE IF NOT EXISTS operator_mail (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  action_id  INTEGER NOT NULL,
  kind       TEXT NOT NULL,
  address    TEXT NOT NULL,
  state      TEXT NOT NULL,
  attempts   INTEGER NOT NULL DEFAULT 0,
  next_at    INTEGER NOT NULL DEFAULT 0,
  sent_at    INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS operator_mail_action ON operator_mail (action_id);
CREATE INDEX IF NOT EXISTS operator_mail_due ON operator_mail (next_at) WHERE state = 'queued';
CREATE TABLE IF NOT EXISTS operator_holds (
  account TEXT NOT NULL,
  app     TEXT NOT NULL,
  kind    TEXT NOT NULL,
  ref     TEXT NOT NULL,
  prior   TEXT NOT NULL,
  PRIMARY KEY (account, app, kind, ref)
);`)
	return err
}

const operatorActionColumns = `id, kind, target, account_id, reason, evidence, by, credential, created_at,
 undone_at, undone_by, undone_reason, parts`

func scanOperatorAction(sc interface{ Scan(...any) error }) (*OperatorAction, error) {
	var a OperatorAction
	var target, parts string
	var at, undone int64
	if err := sc.Scan(&a.ID, &a.Kind, &target, &a.AccountID, &a.Reason, &a.Evidence, &a.By, &a.Credential,
		&at, &undone, &a.UndoneBy, &a.UndoneReason, &parts); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(parts), &a.Parts); err != nil {
		return nil, fmt.Errorf("action %d: parts: %w", a.ID, err)
	}
	switch a.Kind {
	case actionPerson:
		a.Address = target
	case actionApp:
		a.Account, a.App, _ = strings.Cut(target, "/")
	default:
		a.Account = target
	}
	a.At = time.Unix(at, 0)
	if undone != 0 {
		a.UndoneAt = time.Unix(undone, 0)
	}
	return &a, nil
}

// OpenAction records a and the emails it owes in one commit, and answers
// its id. A target already stopped is an *ActionOpenError. When a
// credential acted, limit is the most any credentials may open in 24 hours,
// all kinds together and restored ones included; the count is part of the
// insert, so calls at the same moment can't pass it together.
func (s *Store) OpenAction(ctx context.Context, a OperatorAction, mail []operatorMailRow, limit int, now time.Time) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO operator_actions (kind, target, account_id, reason, evidence, by, credential, created_at)
 SELECT ?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8
 WHERE ?7 = '' OR (SELECT COUNT(*) FROM operator_actions WHERE credential != '' AND created_at > ?9) < ?10`,
		a.Kind, a.target(), a.AccountID, a.Reason, a.Evidence, a.By, a.Credential, now.Unix(),
		now.Add(-actionLimitWindow).Unix(), limit)
	if err != nil {
		var se *sqlite.Error
		if errors.As(err, &se) && se.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE {
			var id int64
			if err := tx.QueryRowContext(ctx, `SELECT id FROM operator_actions WHERE kind = ? AND target = ? AND undone_at = 0`,
				a.Kind, a.target()).Scan(&id); err != nil {
				return 0, err
			}
			return 0, &ActionOpenError{ID: id}
		}
		return 0, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return 0, err
	} else if n == 0 {
		return 0, ErrActionLimit
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	for _, m := range mail {
		if _, err := tx.ExecContext(ctx, `INSERT INTO operator_mail (action_id, kind, address, state, next_at) VALUES (?, ?, ?, ?, ?)`,
			id, m.Kind, m.To, m.State, now.Unix()); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

// agentActions is how many actions credentials have opened in the limit's
// window, as OpenAction counts them.
func (s *Store) agentActions(ctx context.Context, now time.Time) (n int, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM operator_actions WHERE credential != '' AND created_at > ?`,
		now.Add(-actionLimitWindow).Unix()).Scan(&n)
	return n, err
}

// UndoAction closes an open action; ErrActionUndone when it is not open.
func (s *Store) UndoAction(ctx context.Context, id int64, by, reason string, now time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE operator_actions SET undone_at = ?, undone_by = ?, undone_reason = ?, settled_at = 0, parts = '{}'
 WHERE id = ? AND undone_at = 0`, now.Unix(), by, reason, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrActionUndone
	}
	return nil
}

// OperatorActionByID is one action, open or undone; nil when there is none.
func (s *Store) OperatorActionByID(ctx context.Context, id int64) (*OperatorAction, error) {
	a, err := scanOperatorAction(s.db.QueryRowContext(ctx, `SELECT `+operatorActionColumns+` FROM operator_actions WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return a, err
}

// OpenActionsFor is the open actions on an account and its apps, oldest
// first.
func (s *Store) OpenActionsFor(ctx context.Context, accountID int64) ([]OperatorAction, error) {
	return s.actionsWhere(ctx, `account_id = ? AND undone_at = 0 AND kind != 'person'`, accountID)
}

func (s *Store) actionsWhere(ctx context.Context, where string, args ...any) ([]OperatorAction, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+operatorActionColumns+` FROM operator_actions WHERE `+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OperatorAction
	for rows.Next() {
		a, err := scanOperatorAction(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// anySuspended is whether any account or app is stopped at all, the cheap
// question a change asks first.
func (s *Store) anySuspended(ctx context.Context) (bool, error) {
	var any bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM operator_actions WHERE undone_at = 0 AND kind != 'person')`).Scan(&any)
	return any, err
}

// actionRecheck is how often an account whose actions are fully in force is
// gone over again, for anything that appeared since.
const actionRecheck = 10 * time.Minute

// ActionAccounts is every account with an action still to put in force or to
// take back, and every one with an open action last checked actionRecheck
// ago.
func (s *Store) ActionAccounts(ctx context.Context, now time.Time) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT account_id FROM operator_actions
 WHERE kind != 'person' AND (settled_at = 0 OR (undone_at = 0 AND settled_at <= ?)) ORDER BY 1`, now.Add(-actionRecheck).Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// recheckActions makes an account's open actions due at the next pass, for a
// caller that has just given it a new address.
func (s *Store) recheckActions(ctx context.Context, accountID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE operator_actions SET settled_at = 0 WHERE account_id = ? AND undone_at = 0`, accountID)
	return err
}

// owedActionsFor is OpenActionsFor and the undone ones not yet taken back.
func (s *Store) owedActionsFor(ctx context.Context, accountID int64) ([]OperatorAction, error) {
	return s.actionsWhere(ctx, `account_id = ? AND kind != 'person' AND (undone_at = 0 OR settled_at = 0)`, accountID)
}

// SetActionParts records how far a has got, and that it is settled when it
// is. An action undone since a was read is left alone: what was done for it
// is not what it asks for now.
func (s *Store) SetActionParts(ctx context.Context, a OperatorAction, parts map[string]string, settled bool, now time.Time) error {
	raw, err := json.Marshal(parts)
	if err != nil {
		return err
	}
	var undone, at int64
	if !a.UndoneAt.IsZero() {
		undone = a.UndoneAt.Unix()
	}
	if settled {
		at = now.Unix()
	}
	_, err = s.db.ExecContext(ctx, `UPDATE operator_actions SET parts = ?, settled_at = ? WHERE id = ? AND undone_at = ?`, string(raw), at, a.ID, undone)
	return err
}

// operatorHold is how something was before an operator's hold replaced it:
// a sender's pause, or an app's push pause, as JSON ("" or "null": none).
type operatorHold struct{ Account, App, Kind, Ref, Prior string }

func (s *Store) saveHold(ctx context.Context, h operatorHold) error {
	return s.withMailAppSQL(ctx, h.Account, h.App, "sql.saveHold", func(v *Store) error {
		_, err := v.db.ExecContext(ctx, `INSERT INTO operator_holds (account, app, kind, ref, prior) VALUES (?, ?, ?, ?, ?)
 ON CONFLICT (account, app, kind, ref) DO UPDATE SET prior = excluded.prior`, h.Account, h.App, h.Kind, h.Ref, h.Prior)
		return err
	})
}

func (s *Store) dropHold(ctx context.Context, h operatorHold) error {
	return s.withMailAppSQL(ctx, h.Account, h.App, "sql.dropHold", func(v *Store) error {
		_, err := v.db.ExecContext(ctx, `DELETE FROM operator_holds WHERE account = ? AND app = ? AND kind = ? AND ref = ?`, h.Account, h.App, h.Kind, h.Ref)
		return err
	})
}

// holdsOf is every hold saved for the account.
func (s *Store) holdsOf(ctx context.Context, account string) ([]operatorHold, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT account, app, kind, ref, prior FROM operator_holds WHERE account = ? ORDER BY app, kind, ref`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []operatorHold
	for rows.Next() {
		var h operatorHold
		if err := rows.Scan(&h.Account, &h.App, &h.Kind, &h.Ref, &h.Prior); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
