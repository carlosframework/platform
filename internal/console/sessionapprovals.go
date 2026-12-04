package console

// Session approvals (spec
// docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md §7.3):
// one row per passkey approval a CLI asked for, of a session (`carlos
// console`, `carlos run -it`) or of a settings loosening.
//
// The invariants this file holds:
//
//   - every transition is one conditional UPDATE naming the from-state, and
//     every transition except into expired or cancelled also requires
//     expires_at > now (§7.3.1); a transition that does not land is refused,
//     never retried into validity;
//   - the transitions that grant something (an approval, the owner's
//     approval, the door's return to ready, the consume) also require, in
//     the same UPDATE, that the row's app lifetime still names a live app
//     row of the same account and name (§6.1): an approval never outlives,
//     or moves to, another life of the app;
//   - an approval is created under the app's name lock and re-checks the
//     lifetime in its own transaction, so a request that resolved the app
//     and paused across a purge and recreate inserts nothing;
//   - the requester stage is the requester's own and the owner stage is
//     never the requester's, checked in the UPDATE too.
//
// What this file does NOT check: that the approval is the replay of a bound
// step-up attempt whose gesture was the first (§7.4, §7.4.1). The approve
// handler checks that (AttemptGesture) before it calls approveTx.

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Approval states (§7.3.1).
const (
	approvalPending      = "pending"
	approvalOwnerPending = "owner-pending"
	approvalReady        = "ready"
	approvalUsed         = "used"
	approvalDenied       = "denied"
	approvalExpired      = "expired"
	approvalCancelled    = "cancelled"
)

// approvalLiveSQL is the live states as an SQL list: the states a row can
// still leave. It spells out approvalPending, approvalOwnerPending and
// approvalReady.
const approvalLiveSQL = `('pending', 'owner-pending', 'ready')`

// Approval kinds.
const (
	approvalKindSession = "session"
	approvalKindSetting = "setting"
)

// Approval stages: which approval a bound step-up attempt is for
// (stepUpBinding.Stage).
const (
	approvalStageRequester = "requester"
	approvalStageOwner     = "owner"
)

// Why a row was cancelled (§8): stored on the row, so whoever reports the
// cancellation (the waiting door, the CLI's poll) can say why.
const (
	approvalCancelGone           = "gone"            // the CLI went
	approvalCancelRevoked        = "revoked"         // authority lost at the door's re-check
	approvalCancelMoot           = "moot"            // the passkey gate was turned off meanwhile
	approvalCancelRestart        = "restart"         // the console process holding the door ended
	approvalCancelTrashed        = "app-trashed"     // the app was trashed (or expired)
	approvalCancelRenamed        = "app-renamed"     // the app was renamed
	approvalCancelMoved          = "app-moved"       // the app moved to another account
	approvalCancelRemoved        = "app-removed"     // the app's row was deleted
	approvalCancelInteractiveOff = "interactive-off" // interactive sessions were turned off
	approvalCancelRules          = "rules"           // a settings change broke the §6.2 rules at apply
	approvalCancelCLI            = "cli"             // the CLI cancelled its settings approval
	approvalCancelClaimMode      = "claim-mode"      // the console started with the claim SQL gate armed
)

const (
	// approvalTTL is how long an approval may wait (§6.2).
	approvalTTL = 10 * time.Minute
	// approvalKeep is how long rows are kept for the trail (§7.3).
	approvalKeep = 90 * 24 * time.Hour
	// approvalCapInstance and approvalCapRequester bound one requester's
	// live session approvals in this console process (§7.2 step 5).
	approvalCapInstance  = 1
	approvalCapRequester = 3
	// approvalCodeTries is how many fresh codes a create tries when one
	// collides with a live row's.
	approvalCodeTries = 5
)

var (
	errApprovalNotFound = errors.New("console: no such approval")
	// errApprovalNotPending is a transition that did not land: the row is
	// not in the from-state, has expired, is of the wrong kind, the approver
	// is not the one the stage needs, or the edge is not in the table.
	errApprovalNotPending = errors.New("console: the approval is not waiting for that")
	// errApprovalAppGone is an approval whose app lifetime no longer names
	// a live app row of its account and name: purged, recreated, trashed,
	// renamed or moved.
	errApprovalAppGone = errors.New("console: the app this approval was for is gone")
	// errApprovalCap is a session approval over the pending cap.
	errApprovalCap = errors.New("console: too many approvals waiting")
	// errSettingApprovalLive is a second live settings approval for one
	// app; the error carrying it is a *settingApprovalLiveError.
	errSettingApprovalLive = errors.New("console: a settings approval is already waiting for this app")
)

// settingApprovalLiveError is errSettingApprovalLive with who asked for the
// live one and when it expires, for the refusal sentence.
type settingApprovalLiveError struct {
	Requester string
	Expires   time.Time
}

func (e *settingApprovalLiveError) Error() string {
	return fmt.Sprintf("%v (asked by %s, expires %s)", errSettingApprovalLive, e.Requester, e.Expires.UTC().Format(time.RFC3339))
}

func (e *settingApprovalLiveError) Is(target error) bool { return target == errSettingApprovalLive }

// SessionApproval is one row of session_approvals (§7.3).
type SessionApproval struct {
	IDHash, Kind, UserCode string
	AccountID              int64
	// App and Lifetime are the app, and its apps.lifetime, when the request
	// resolved it.
	App, Lifetime string
	// Host, Process, Argv and Version are a session's instance and what it
	// runs (the resolved command).
	Host, Process string
	Argv          []string
	Version       string
	// Change is a settings approval's exact change.
	Change *InteractivePolicyChange
	// Requester is the CLI principal's address; CLITokenHash the bearer's
	// hash; ConsoleBoot the console process holding a session's door.
	Requester, CLITokenHash, ClientIP, ConsoleBoot string
	CreatedAt, ExpiresAt                           time.Time
	State                                          string
	// CancelReason is why a cancelled row was cancelled (approvalCancel*).
	CancelReason string
	// ApprovedBy is the requester's approval, OwnerBy the second owner's;
	// the auth times are for the audit trail only.
	ApprovedBy, OwnerBy                                  string
	ApprovedAt, OwnerAt, ApprovedAuthTime, OwnerAuthTime time.Time
	// SessionID is set when a session consumes the approval.
	SessionID string
}

// migrateSessionApprovals creates the approvals table and its indexes.
func (s *Store) migrateSessionApprovals() error {
	// Migrations run at open, before any request: there is no caller's
	// context to pass on.
	ctx := context.Background()
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS session_approvals (
  id_hash            TEXT PRIMARY KEY,
  kind               TEXT NOT NULL,
  user_code          TEXT NOT NULL,
  account_id         INTEGER NOT NULL,
  app                TEXT NOT NULL,
  lifetime           TEXT NOT NULL,
  host               TEXT NOT NULL DEFAULT '',
  process            TEXT NOT NULL DEFAULT '',
  argv               TEXT NOT NULL DEFAULT '',
  version            TEXT NOT NULL DEFAULT '',
  change             TEXT NOT NULL DEFAULT '',
  requester          TEXT NOT NULL,
  cli_token_hash     TEXT NOT NULL,
  client_ip          TEXT NOT NULL DEFAULT '',
  console_boot       TEXT NOT NULL DEFAULT '',
  created_at         INTEGER NOT NULL,
  expires_at         INTEGER NOT NULL,
  state              TEXT NOT NULL,
  cancel_reason      TEXT NOT NULL DEFAULT '',
  approved_by        TEXT NOT NULL DEFAULT '',
  approved_at        INTEGER NOT NULL DEFAULT 0,
  approved_auth_time INTEGER NOT NULL DEFAULT 0,
  owner_by           TEXT NOT NULL DEFAULT '',
  owner_at           INTEGER NOT NULL DEFAULT 0,
  owner_auth_time    INTEGER NOT NULL DEFAULT 0,
  session_id         TEXT NOT NULL DEFAULT ''
);`,
		// A code names one live row: the person types it on the approve page.
		`CREATE UNIQUE INDEX IF NOT EXISTS session_approvals_live_code ON session_approvals (user_code)
WHERE state IN ` + approvalLiveSQL + `;`,
		`CREATE INDEX IF NOT EXISTS session_approvals_lifetime ON session_approvals (lifetime, state);`,
		`CREATE INDEX IF NOT EXISTS session_approvals_requester ON session_approvals (requester, state);`,
		`CREATE INDEX IF NOT EXISTS session_approvals_expiry ON session_approvals (state, expires_at);`,
		`CREATE INDEX IF NOT EXISTS session_approvals_created ON session_approvals (created_at);`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	// audited is 0 on a row that expired, or that the app's lifecycle or
	// a console restart cancelled, until the run sweep has written its
	// activity row (AuditEndedApprovals); every other row, and every row
	// from before this column, is 1. The "duplicate column" error is
	// swallowed so the migration is idempotent.
	if _, err := s.db.ExecContext(ctx, `ALTER TABLE session_approvals ADD COLUMN audited INTEGER NOT NULL DEFAULT 1`); err != nil &&
		!strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS session_approvals_unaudited ON session_approvals (id_hash) WHERE audited = 0`); err != nil {
		return err
	}
	return nil
}

const approvalCols = `id_hash, kind, user_code, account_id, app, lifetime, host, process, argv, version, change,
requester, cli_token_hash, client_ip, console_boot, created_at, expires_at, state, cancel_reason,
approved_by, approved_at, approved_auth_time, owner_by, owner_at, owner_auth_time, session_id`

// approvalAppAlive is the SQL condition that a session_approvals row's app
// lifetime still names a live app row of the row's account and name.
const approvalAppAlive = `EXISTS (SELECT 1 FROM apps WHERE apps.account_id = session_approvals.account_id
  AND apps.app = session_approvals.app AND apps.lifetime = session_approvals.lifetime AND apps.deleted_at = 0)`

func unixTime(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.Unix(v, 0)
}

func unixOf(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func scanApproval(sc interface{ Scan(...any) error }) (*SessionApproval, error) {
	var a SessionApproval
	var argv, change string
	var created, expires, approvedAt, approvedAuth, ownerAt, ownerAuth int64
	if err := sc.Scan(&a.IDHash, &a.Kind, &a.UserCode, &a.AccountID, &a.App, &a.Lifetime, &a.Host, &a.Process,
		&argv, &a.Version, &change, &a.Requester, &a.CLITokenHash, &a.ClientIP, &a.ConsoleBoot, &created, &expires,
		&a.State, &a.CancelReason, &a.ApprovedBy, &approvedAt, &approvedAuth, &a.OwnerBy, &ownerAt, &ownerAuth,
		&a.SessionID); err != nil {
		return nil, err
	}
	if argv != "" {
		if err := json.Unmarshal([]byte(argv), &a.Argv); err != nil {
			return nil, fmt.Errorf("console: approval argv: %w", err)
		}
	}
	if change != "" {
		a.Change = new(InteractivePolicyChange)
		if err := json.Unmarshal([]byte(change), a.Change); err != nil {
			return nil, fmt.Errorf("console: approval change: %w", err)
		}
	}
	a.CreatedAt, a.ExpiresAt = unixTime(created), unixTime(expires)
	a.ApprovedAt, a.ApprovedAuthTime = unixTime(approvedAt), unixTime(approvedAuth)
	a.OwnerAt, a.OwnerAuthTime = unixTime(ownerAt), unixTime(ownerAuth)
	return &a, nil
}

// NewSessionApproval records a new approval request a and returns its id
// (32 random bytes in hex, held only by the door or the CLI; the row keeps
// its hash) and its typed code. It holds the app's name lock; a caller that
// already holds it uses newSessionApprovalLocked.
//
// In one transaction it re-checks that (a.AccountID, a.App) still names a
// live app of lifetime a.Lifetime (errApprovalAppGone), and applies the
// caps: for a session, at most approvalCapInstance live approvals per
// requester per instance and approvalCapRequester in all, counting only
// this console process's rows (a.ConsoleBoot; errApprovalCap); for a
// setting, one live per app (a *settingApprovalLiveError). The row starts
// pending and expires approvalTTL after now. The caller's IDHash, UserCode,
// CreatedAt, ExpiresAt, State and approval fields are ignored.
func (s *Store) NewSessionApproval(ctx context.Context, a SessionApproval, now time.Time) (id, userCode string, err error) {
	defer s.lockAppNames(appNameKey{a.AccountID, a.App})()
	return s.newSessionApprovalLocked(ctx, a, now)
}

// newSessionApprovalLocked is NewSessionApproval for a caller holding the
// app's name lock.
func (s *Store) newSessionApprovalLocked(ctx context.Context, a SessionApproval, now time.Time) (id, userCode string, err error) {
	var argv, change []byte
	switch a.Kind {
	case approvalKindSession:
		if a.Change != nil || a.Host == "" {
			return "", "", errors.New("console: a session approval names an instance and no settings change")
		}
		if argv, err = json.Marshal(a.Argv); err != nil {
			return "", "", err
		}
	case approvalKindSetting:
		if a.Change == nil {
			return "", "", errors.New("console: a settings approval needs its change")
		}
		if change, err = json.Marshal(a.Change); err != nil {
			return "", "", err
		}
		// Settings approvals have no door, so no console process holds them.
		a.ConsoleBoot = ""
	default:
		return "", "", fmt.Errorf("console: unknown approval kind %q", a.Kind)
	}
	if a.Requester == "" || a.CLITokenHash == "" || a.Lifetime == "" {
		return "", "", errors.New("console: an approval needs its requester, credential and app lifetime")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback()
	// Lapsed rows leave the live states first, so neither the caps nor the
	// live-code index count them. It is also the transaction's first
	// statement and a write, so the transaction holds SQLite's write lock
	// before it counts: two creations under different name locks (the
	// requester-wide cap spans apps) still count and insert one after the
	// other, even on a pool with more than one connection.
	if err := expireLapsedApprovalsTx(ctx, tx, now); err != nil {
		return "", "", err
	}
	life, trashed, err := appLifetimeQ(ctx, tx, a.AccountID, a.App)
	switch {
	case errors.Is(err, errAppLifetimeNone):
		return "", "", errApprovalAppGone
	case err != nil:
		return "", "", err
	case trashed || life != a.Lifetime:
		return "", "", errApprovalAppGone
	}
	if err := approvalCapsTx(ctx, tx, a, now); err != nil {
		return "", "", err
	}
	for try := 0; ; try++ {
		var raw [32]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return "", "", err
		}
		id = hex.EncodeToString(raw[:])
		if userCode, err = newUserCode(); err != nil {
			return "", "", err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO session_approvals (id_hash, kind, user_code, account_id, app, lifetime,
  host, process, argv, version, change, requester, cli_token_hash, client_ip, console_boot, created_at, expires_at, state)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			hashToken(id), a.Kind, userCode, a.AccountID, a.App, a.Lifetime, a.Host, a.Process, string(argv), a.Version,
			string(change), a.Requester, a.CLITokenHash, a.ClientIP, a.ConsoleBoot, now.Unix(), now.Add(approvalTTL).Unix(),
			approvalPending)
		if err == nil {
			break
		}
		// A code another live row holds: draw again.
		if !isUniqueViolation(err) || try+1 >= approvalCodeTries {
			return "", "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", "", err
	}
	return id, userCode, nil
}

// approvalCapsTx refuses a over its kind's cap (see NewSessionApproval).
func approvalCapsTx(ctx context.Context, tx *sql.Tx, a SessionApproval, now time.Time) error {
	if a.Kind == approvalKindSetting {
		var requester string
		var expires int64
		err := tx.QueryRowContext(ctx, `SELECT requester, expires_at FROM session_approvals
WHERE kind = ? AND lifetime = ? AND state = ? AND expires_at > ? ORDER BY created_at LIMIT 1`,
			approvalKindSetting, a.Lifetime, approvalPending, now.Unix()).Scan(&requester, &expires)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return &settingApprovalLiveError{Requester: requester, Expires: time.Unix(expires, 0)}
	}
	var all, here int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(account_id = ? AND app = ? AND host = ?), 0)
FROM session_approvals
WHERE kind = ? AND requester = ? AND console_boot = ? AND state IN (?, ?) AND expires_at > ?`,
		a.AccountID, a.App, a.Host, approvalKindSession, a.Requester, a.ConsoleBoot,
		approvalPending, approvalOwnerPending, now.Unix()).Scan(&all, &here); err != nil {
		return err
	}
	if here >= approvalCapInstance || all >= approvalCapRequester {
		return errApprovalCap
	}
	return nil
}

// ApprovalByID is the approval whose id is id, in any state.
func (s *Store) ApprovalByID(ctx context.Context, id string) (*SessionApproval, error) {
	return s.ApprovalByHash(ctx, hashToken(id))
}

// ApprovalByHash is the approval whose id hashes to hash, in any state.
func (s *Store) ApprovalByHash(ctx context.Context, hash string) (*SessionApproval, error) {
	return approvalByHashQ(ctx, s.db, hash)
}

func approvalByHashQ(ctx context.Context, q rowQuerier, hash string) (*SessionApproval, error) {
	a, err := scanApproval(q.QueryRowContext(ctx, `SELECT `+approvalCols+` FROM session_approvals WHERE id_hash = ?`, hash))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errApprovalNotFound
	}
	return a, err
}

// ApprovalByCode is the LIVE approval (pending, owner-pending or ready, and
// unexpired at now) whose code is code, as a person typed it. A decided,
// expired or unknown code is errApprovalNotFound: codes are unique only
// among live rows.
func (s *Store) ApprovalByCode(ctx context.Context, code string, now time.Time) (*SessionApproval, error) {
	a, err := scanApproval(s.db.QueryRowContext(ctx, `SELECT `+approvalCols+` FROM session_approvals
WHERE user_code = ? AND state IN `+approvalLiveSQL+` AND expires_at > ?`, NormalizeUserCode(code), now.Unix()))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errApprovalNotFound
	}
	return a, err
}

// approveEdges are the transitions a person's replayed step-up makes
// (§7.3.1), each with its kind and the stage it records.
var approveEdges = map[[2]string]struct{ kind, stage string }{
	{approvalPending, approvalReady}:        {approvalKindSession, approvalStageRequester},
	{approvalPending, approvalOwnerPending}: {approvalKindSession, approvalStageRequester},
	{approvalPending, approvalUsed}:         {approvalKindSetting, approvalStageRequester},
	{approvalOwnerPending, approvalReady}:   {approvalKindSession, approvalStageOwner},
}

// approveTx records an approval by by, inside tx: the row hash moves from
// from to to, with by, now and authTime recorded as the requester's stage
// (from pending) or the owner's (from owner-pending). One conditional
// UPDATE: the row must be in from, of the edge's kind, unexpired, its app
// lifetime alive, and by must be the requester (requester stage) or not
// the requester (owner stage). Otherwise nothing changes and the answer is
// errApprovalNotPending (errApprovalAppGone when only the app is gone).
//
// The caller (the approve handler) has already checked that this is the
// replay of a step-up attempt bound to this row and stage whose gesture was
// the first, and for an owner stage that by is an owner now. A settings
// approval's policy write goes in the same tx.
func approveTx(ctx context.Context, tx *sql.Tx, hash, from, to, by string, authTime, now time.Time) error {
	e, ok := approveEdges[[2]string{from, to}]
	if !ok || by == "" {
		return errApprovalNotPending
	}
	set, who := `approved_by = ?, approved_at = ?, approved_auth_time = ?`, `requester = ?`
	if e.stage == approvalStageOwner {
		set, who = `owner_by = ?, owner_at = ?, owner_auth_time = ?`, `requester != ?`
	}
	res, err := tx.ExecContext(ctx, `UPDATE session_approvals SET state = ?, `+set+`
WHERE id_hash = ? AND kind = ? AND state = ? AND expires_at > ? AND `+who+` AND `+approvalAppAlive,
		to, by, now.Unix(), unixOf(authTime), hash, e.kind, from, now.Unix(), by)
	return approvalLanded(ctx, tx, res, err, hash, now)
}

// approvalLanded turns a transition's result into its answer: nil when it
// changed the row; otherwise errApprovalAppGone if the row is live and
// unexpired but its app is gone, errApprovalNotFound if there is no row,
// else errApprovalNotPending.
func approvalLanded(ctx context.Context, q rowQuerier, res sql.Result, err error, hash string, now time.Time) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 1 {
		return nil
	}
	var live, alive int
	err = q.QueryRowContext(ctx, `SELECT state IN `+approvalLiveSQL+` AND expires_at > ?, `+approvalAppAlive+`
FROM session_approvals WHERE id_hash = ?`, now.Unix(), hash).Scan(&live, &alive)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return errApprovalNotFound
	case err != nil:
		return err
	case live == 1 && alive == 0:
		return errApprovalAppGone
	}
	return errApprovalNotPending
}

// moveAllowed reports whether the door (or the CLI, the sweep, a
// lifecycle path) may move a row from from to to (§7.3.1). Approvals by a
// person are approveTx's; the consume is ConsumeApproval's.
func moveAllowed(from, to string) bool {
	switch to {
	case approvalCancelled, approvalExpired:
		return from == approvalPending || from == approvalOwnerPending || from == approvalReady
	case approvalDenied:
		return from == approvalPending || from == approvalOwnerPending
	case approvalReady:
		return from == approvalOwnerPending
	case approvalOwnerPending:
		return from == approvalReady
	}
	return false
}

// MoveApproval is a door transition: the row hash moves from any of from to
// to, by one conditional UPDATE. Into expired the row must be past
// expires_at, and it is left audited = 0: whoever expires a row, the door
// or the sweep, the run sweep writes its one activity row
// (AuditEndedApprovals). Into cancelled anything live goes; every other target needs
// the row unexpired, and ready and owner-pending (a session's, as owner
// approval is turned off or on during the wait) need its app alive. An edge
// outside the table, or a row that is not in from, is
// errApprovalNotPending.
func (s *Store) MoveApproval(ctx context.Context, hash string, from []string, to string, now time.Time) error {
	return s.moveApproval(ctx, hash, from, to, "", now)
}

// CancelApproval cancels the live row hash, recording why (approvalCancel*).
func (s *Store) CancelApproval(ctx context.Context, hash, reason string, now time.Time) error {
	return s.moveApproval(ctx, hash, []string{approvalPending, approvalOwnerPending, approvalReady}, approvalCancelled, reason, now)
}

func (s *Store) moveApproval(ctx context.Context, hash string, from []string, to, reason string, now time.Time) error {
	if len(from) == 0 {
		return errApprovalNotPending
	}
	args := []any{to, reason, hash}
	for _, f := range from {
		if !moveAllowed(f, to) {
			return errApprovalNotPending
		}
		args = append(args, f)
	}
	cond, set := ``, ``
	switch to {
	case approvalCancelled:
	case approvalExpired:
		cond, set = ` AND expires_at <= ?`, `, audited = 0`
		args = append(args, now.Unix())
	case approvalDenied:
		cond = ` AND expires_at > ?`
		args = append(args, now.Unix())
	default: // ready, owner-pending
		cond = ` AND expires_at > ? AND kind = ? AND ` + approvalAppAlive
		args = append(args, now.Unix(), approvalKindSession)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE session_approvals SET state = ?, cancel_reason = ?`+set+`
WHERE id_hash = ? AND state IN (?`+strings.Repeat(`, ?`, len(from)-1)+`)`+cond, args...)
	return approvalLanded(ctx, s.db, res, err, hash, now)
}

// ConsumeApproval spends a ready session approval for the session about to
// be admitted, inside tx (the door's re-check transaction): ready → used,
// recording sessionID, only while unexpired and its app alive.
func (s *Store) ConsumeApproval(ctx context.Context, tx *sql.Tx, hash, sessionID string, now time.Time) error {
	res, err := tx.ExecContext(ctx, `UPDATE session_approvals SET state = ?, session_id = ?
WHERE id_hash = ? AND kind = ? AND state = ? AND expires_at > ? AND `+approvalAppAlive,
		approvalUsed, sessionID, hash, approvalKindSession, approvalReady, now.Unix())
	return approvalLanded(ctx, tx, res, err, hash, now)
}

// The three app-lifecycle cancels below, and every expiry, leave the row
// audited = 0: the store has no server to write the activity row (§8), so
// the run sweep writes it (AuditEndedApprovals) from the row alone.
//
// cancelAppApprovalsTx cancels, inside tx, every live unexpired approval of
// the app lifetime, recording reason. A row already past expires_at is
// left for the sweep to mark expired: no transition but that one, or
// cancelled, can take it anyway.
func cancelAppApprovalsTx(ctx context.Context, tx *sql.Tx, lifetime, reason string, now time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE session_approvals SET state = ?, cancel_reason = ?, audited = 0
WHERE lifetime = ? AND state IN `+approvalLiveSQL+` AND expires_at > ?`,
		approvalCancelled, reason, lifetime, now.Unix())
	return err
}

// cancelNamedAppApprovalsTx is cancelAppApprovalsTx for the lifetime of the
// app row (accountID, app) as tx sees it; no row cancels nothing.
func cancelNamedAppApprovalsTx(ctx context.Context, tx *sql.Tx, accountID int64, app, reason string, now time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE session_approvals SET state = ?, cancel_reason = ?, audited = 0
WHERE lifetime IN (SELECT lifetime FROM apps WHERE account_id = ? AND app = ?)
  AND state IN `+approvalLiveSQL+` AND expires_at > ?`,
		approvalCancelled, reason, accountID, app, now.Unix())
	return err
}

// cancelDeadLifetimeApprovalsTx cancels the live approvals of lifetimes no
// app row names (forgetDeadLifetimesTx).
func cancelDeadLifetimeApprovalsTx(ctx context.Context, tx *sql.Tx, now time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE session_approvals SET state = ?, cancel_reason = ?, audited = 0
WHERE state IN `+approvalLiveSQL+` AND expires_at > ?
  AND NOT EXISTS (SELECT 1 FROM apps WHERE apps.lifetime = session_approvals.lifetime)`,
		approvalCancelled, approvalCancelRemoved, now.Unix())
	return err
}

// expireLapsedApprovalsTx marks every live row past its expires_at expired,
// for the run sweep's activity row (audited = 0).
func expireLapsedApprovalsTx(ctx context.Context, tx *sql.Tx, now time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE session_approvals SET state = ?, audited = 0
WHERE state IN `+approvalLiveSQL+` AND expires_at <= ?`, approvalExpired, now.Unix())
	return err
}

// CancelOtherBootApprovals cancels, at console start, every live session
// approval another console process holds: its door died with that process
// (§7.2 step 5). Settings approvals have no door and are untouched. A
// console with the claim SQL gate armed refuses interactive sessions and
// holds none.
func (s *Store) CancelOtherBootApprovals(ctx context.Context, boot string, now time.Time) error {
	if s.claimGated() {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE session_approvals SET state = ?, cancel_reason = ?, audited = 0
WHERE kind = ? AND console_boot != ? AND state IN `+approvalLiveSQL+` AND expires_at > ?`,
		approvalCancelled, approvalCancelRestart, approvalKindSession, boot, now.Unix())
	return err
}

// endApprovalsForClaimMode runs in a gated store's trusted boot seam
// (OpenGated), BEFORE the claim gate is armed: every live approval is ended
// (lapsed rows expired, the rest cancelled with approvalCancelClaimMode).
// A host-claim console refuses interactive sessions, and the gate refuses
// every write of session_approvals, so a row left live by the console's
// claims-off life could never be decided there; worse, the app lifecycle's
// cancels would hit the gate and roll back a trash or purge. After this a
// gated store holds no live approval, so those cancels match no row.
func (s *Store) endApprovalsForClaimMode(ctx context.Context, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := expireLapsedApprovalsTx(ctx, tx, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE session_approvals SET state = ?, cancel_reason = ?
WHERE state IN `+approvalLiveSQL, approvalCancelled, approvalCancelClaimMode); err != nil {
		return err
	}
	return tx.Commit()
}

// sweepApprovalsTx is the approvals' share of SweepInteractive: lapsed rows
// expired, and rows past the 90-day trail pruned.
func sweepApprovalsTx(ctx context.Context, tx *sql.Tx, now time.Time) error {
	if err := expireLapsedApprovalsTx(ctx, tx, now); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM session_approvals WHERE created_at < ?`, now.Add(-approvalKeep).Unix())
	return err
}

// trashWithApprovals runs one trash UPDATE of the app row (accountID, app)
// and, when it hid the row, cancels the app's live approvals in the same
// transaction (§6.1: trash keeps the policy and cancels approvals). It
// reports whether the UPDATE changed a row.
func (s *Store) trashWithApprovals(ctx context.Context, accountID int64, app, query string, args ...any) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n > 0 {
		if err := cancelNamedAppApprovalsTx(ctx, tx, accountID, app, approvalCancelTrashed, time.Now()); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return n > 0, nil
}

// AuditEndedApprovals writes the activity row (§8) of every approval that
// has none yet, then marks it audited: interactive-approval-cancelled for
// one the app's lifecycle (trash, rename, move, removal) or a console
// restart cancelled, by the console; interactive-approval-expired for one
// that expired, whoever expired it (the door, the sweep, or another
// approval's creation), in the requester's name, as the door wrote it. It
// runs from the run sweep; each row gets one activity row, written before
// the mark, so a crash between the two repeats a line rather than losing
// it.
func (s *Store) AuditEndedApprovals(ctx context.Context, now time.Time) error {
	if s.claimGated() {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+approvalCols+` FROM session_approvals
WHERE audited = 0 AND state IN (?, ?) ORDER BY created_at`, approvalCancelled, approvalExpired)
	if err != nil {
		return err
	}
	var todo []*SessionApproval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			rows.Close()
			return err
		}
		todo = append(todo, a)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, a := range todo {
		addr, action, detail := endedApprovalRow(a)
		if err := s.RecordEventContext(ctx, a.AccountID, a.App, addr, action, detail, now); err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE session_approvals SET audited = 1 WHERE id_hash = ?`, a.IDHash); err != nil {
			return err
		}
	}
	return nil
}

// endedApprovalRow is the activity row of the ended approval a, as
// AuditEndedApprovals writes it: the address, the action and the detail.
func endedApprovalRow(a *SessionApproval) (addr, action, detail string) {
	change := policyChangeWords(derefChange(a.Change))
	if a.State == approvalExpired {
		if a.Kind == approvalKindSetting {
			return a.Requester, auditActionApprovalExpired, fmt.Sprintf(auditPolicyExpired, change, a.App)
		}
		return a.Requester, auditActionApprovalExpired, fmt.Sprintf(auditSessionExpired, a.Host)
	}
	why := auditCancelWhy(a.CancelReason)
	if a.Kind == approvalKindSetting {
		return auditAddressConsole, auditActionApprovalCancelled, fmt.Sprintf(auditPolicyRefusedAtApply, change, a.App, why)
	}
	return auditAddressConsole, auditActionApprovalCancelled, fmt.Sprintf(auditSessionRequestCancelled, a.Host, why)
}

// auditCancelWhy is the sentence for an app-lifecycle or console-restart
// cancel reason.
func auditCancelWhy(reason string) string {
	switch reason {
	case approvalCancelTrashed:
		return auditCancelAppTrashed
	case approvalCancelRenamed:
		return auditCancelAppRenamed
	case approvalCancelMoved:
		return auditCancelAppMoved
	case approvalCancelRestart:
		return auditCancelConsoleRestarted
	default:
		return auditCancelAppRemoved
	}
}
