package console

// Platform accounts' console record (spec 2026-11-19-platform-accounts-design.md).
//
// An operator grants an account the platform role (platform_grants). The
// platform then creates customer accounts linked to it: an accounts row
// whose platform column holds the platform's sqid and whose platform_ref is
// the platform's own reference for the customer. A customer create is
// promised before the bucket is touched (platform_pending_mints) and the
// promise is finished in one transaction (CreateLinkedAccount), so a
// promised customer uses capacity and holds its reference from the moment
// it is promised until it exists.
//
// A grant has a generation. Every credential minted under the grant records
// the generation it was minted in (cli_tokens.platform_generation), and is
// valid only while that generation is the active one (PlatformGenerationLive).
// Revoking a grant ends its generation and sweeps the platform's credentials
// revoked in the same transaction; a re-grant runs under the next generation.
//
// The link column holds the platform's sqid, not its id, so materialization
// never depends on the order accounts are listed in.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/carlosframework/platform/internal/svcrole"
)

// A platform grant's states.
const (
	PlatformGrantActive  = "active"
	PlatformGrantRevoked = "revoked"
)

// PlatformGrant is an account's platform role, as an operator granted it.
type PlatformGrant struct {
	AccountID    int64
	State        string
	Generation   int64 // starts at 1; every revoke adds 1 (Astra r1-2)
	MaxCustomers int
	Plans        []string // sorted, deduped; nil with no catalog
	DefaultPlan  string   // "" with no catalog
	Reason       string
	GrantedBy    string
	GrantedAt    time.Time
	RevokedBy    string
	RevokeReason string
	RevokedAt    time.Time
}

// LinkedCustomer is one live customer account of a platform.
type LinkedCustomer struct {
	ID        int64
	Sqid      string
	Name      string
	Ref       string
	CreatedAt time.Time
	Owners    int // owner memberships; > 0 means claimed
}

// PendingMint is a customer create the console has promised and not finished (Astra r1-1).
type PendingMint struct {
	MintID     string // 32 hex, crypto/rand
	Platform   string
	Ref        string
	Name       string
	Plan       string
	PlanReason string
	By         string
	CreatedAt  time.Time
}

// NewLinkedAccount is a customer account CreateLinkedAccount records. Plan
// "" writes no plan row.
type NewLinkedAccount struct {
	ID         int64
	Sqid       string
	Name       string
	Platform   string
	Ref        string
	MintID     string
	Plan       string
	PlanReason string
	By         string
}

var (
	// ErrNotPlatform is an account with no grant row, or one not active.
	ErrNotPlatform          = errors.New("console: this account is not a platform account")
	ErrPlatformHasCustomers = errors.New("console: this platform account still has customer accounts")
	ErrPlatformRefTaken     = errors.New("console: that reference already names a customer account")
	// errPlatformMintUsed is a mint id already reserved, or already carried
	// by an account. Mint ids are 128 random bits minted fresh for each
	// create, so this is a caller's bug, never a customer's mistake.
	errPlatformMintUsed = errors.New("console: that mint id is already in use")
	// errLinkedIDTaken is an account id this console already holds for an
	// account that is not this mint's (another sqid, platform or mint id).
	// The bucket allocated the id because it has no manifest for that
	// account: the bucket and the console disagree, and an operator repairs
	// it. The pending mint stays.
	errLinkedIDTaken = errors.New("console: that account id belongs to another account")
)

// dbQuerier is the one method both *sql.DB (and the Store's sqlHandle) and
// *sql.Tx have that PlatformGenerationLive needs, so a request's resolution
// and a mint's transaction ask the identical question.
type dbQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// migratePlatformAccounts creates the platform tables and the link columns.
// Additive and idempotent, called last from Store.migrateFeatures: it alters
// accounts and cli_tokens, which earlier steps create. Migration runs at
// start with no request ctx.
func (s *Store) migratePlatformAccounts() error {
	ctx := context.Background()
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS platform_grants (
  account_id    INTEGER PRIMARY KEY,
  state         TEXT NOT NULL,
  max_customers INTEGER NOT NULL,
  plans         TEXT NOT NULL DEFAULT '[]',
  default_plan  TEXT NOT NULL DEFAULT '',
  reason        TEXT NOT NULL,
  granted_by    TEXT NOT NULL,
  granted_at    INTEGER NOT NULL,
  revoked_by    TEXT NOT NULL DEFAULT '',
  revoked_at    INTEGER NOT NULL DEFAULT 0,
  revoke_reason TEXT NOT NULL DEFAULT '',
  updated_at    INTEGER NOT NULL,
  generation    INTEGER NOT NULL DEFAULT 1
);`,
		`CREATE TABLE IF NOT EXISTS platform_pending_mints (
  mint_id     TEXT PRIMARY KEY,
  platform    TEXT NOT NULL,
  ref         TEXT NOT NULL DEFAULT '',
  name        TEXT NOT NULL,
  plan        TEXT NOT NULL DEFAULT '',
  plan_reason TEXT NOT NULL DEFAULT '',
  by          TEXT NOT NULL,
  created_at  INTEGER NOT NULL
);`,
		`CREATE UNIQUE INDEX IF NOT EXISTS platform_pending_mints_ref ON platform_pending_mints (platform, ref) WHERE ref != '';`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	// Every column defaults to an unlinked account's or an ordinary
	// credential's value, so every row written before this reads back as
	// exactly what it was.
	for _, stmt := range []string{
		`ALTER TABLE accounts ADD COLUMN platform TEXT NOT NULL DEFAULT ''`,      // the platform account's sqid
		`ALTER TABLE accounts ADD COLUMN platform_ref TEXT NOT NULL DEFAULT ''`,  // the platform's reference for the customer
		`ALTER TABLE accounts ADD COLUMN platform_mint TEXT NOT NULL DEFAULT ''`, // the manifest's platform_mint (pre-flight C15)
		`ALTER TABLE cli_tokens ADD COLUMN platform_account_id INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE cli_tokens ADD COLUMN platform_generation INTEGER NOT NULL DEFAULT 0`, // Astra r1-2
	} {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	for _, stmt := range []string{
		`CREATE INDEX IF NOT EXISTS accounts_platform ON accounts (platform) WHERE platform != '';`,
		`CREATE UNIQUE INDEX IF NOT EXISTS accounts_platform_ref ON accounts (platform, platform_ref)
  WHERE platform_ref != '' AND deleted_at = 0;`,
		`CREATE INDEX IF NOT EXISTS cli_tokens_platform ON cli_tokens (platform_account_id) WHERE platform_account_id != 0;`,
		// Every platform door asks whether its platform has pending mints
		// (platformGate): one indexed query when it has none.
		`CREATE INDEX IF NOT EXISTS platform_pending_mints_platform ON platform_pending_mints (platform, created_at);`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

// PlatformGrant is the account's grant, or nil, nil when it has none.
func (s *Store) PlatformGrant(ctx context.Context, accountID int64) (*PlatformGrant, error) {
	var g PlatformGrant
	var plans string
	var granted, revoked int64
	err := s.db.QueryRowContext(ctx, `SELECT account_id, state, generation, max_customers, plans, default_plan,
 reason, granted_by, granted_at, revoked_by, revoke_reason, revoked_at
 FROM platform_grants WHERE account_id = ?`, accountID).Scan(&g.AccountID, &g.State, &g.Generation,
		&g.MaxCustomers, &plans, &g.DefaultPlan, &g.Reason, &g.GrantedBy, &granted, &g.RevokedBy,
		&g.RevokeReason, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(plans), &g.Plans); err != nil {
		return nil, err
	}
	if len(g.Plans) == 0 {
		g.Plans = nil
	}
	g.GrantedAt = time.Unix(granted, 0)
	if revoked != 0 {
		g.RevokedAt = time.Unix(revoked, 0)
	}
	return &g, nil
}

// PutPlatformGrant grants the account the platform role, or changes its
// grant: the row is active from now, granted by g.GrantedBy at now, and any
// revoke fields are cleared. g's State, Generation and time fields are not
// read. It never changes the generation, so a re-grant after a revoke runs
// under the generation the revoke moved to. Plans are stored sorted and
// deduped. A deleted or unknown account is ErrAccountGone. Who may hold a
// grant (never ops, never a customer account) is the caller's check.
func (s *Store) PutPlatformGrant(ctx context.Context, g PlatformGrant, now time.Time) error {
	plans := grantPlans(g.Plans)
	if plans == nil {
		plans = []string{}
	}
	pj, err := json.Marshal(plans)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO platform_grants
 (account_id, state, max_customers, plans, default_plan, reason, granted_by, granted_at, updated_at)
 SELECT ?, ?, ?, ?, ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM accounts WHERE id = ? AND deleted_at = 0)
 ON CONFLICT(account_id) DO UPDATE SET state = excluded.state, max_customers = excluded.max_customers,
  plans = excluded.plans, default_plan = excluded.default_plan, reason = excluded.reason,
  granted_by = excluded.granted_by, granted_at = excluded.granted_at, updated_at = excluded.updated_at,
  revoked_by = '', revoked_at = 0, revoke_reason = ''`,
		g.AccountID, PlatformGrantActive, g.MaxCustomers, string(pj), g.DefaultPlan, g.Reason, g.GrantedBy,
		now.Unix(), now.Unix(), g.AccountID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err == nil {
			err = ErrAccountGone
		}
		return err
	}
	return nil
}

// grantPlans is a grant's plans as PutPlatformGrant stores them: sorted and
// deduped, nil for none. The grant door's audit row reads the same form.
func grantPlans(plans []string) []string {
	if len(plans) == 0 {
		return nil
	}
	return slices.Compact(slices.Sorted(slices.Values(plans)))
}

// RevokePlatformGrant ends the account's grant and its generation, in one
// transaction: the grant is revoked, its generation moves on, and every
// credential of the platform (its platform-role service credentials and
// every per-customer credential minted under it) is marked revoked.
//
// Two rules, two jobs. The generation is authorization: every resolution
// and every mint asks PlatformGenerationLive, so a mint in flight across
// the revoke is refused even though its row did not exist when the sweep
// ran. The sweep is bookkeeping: listing, rotation and name reservation
// read revoked_at, and must agree with authentication (Astra r1-2, r2-2).
//
// credentials counts the rows that were still working, so "N credentials
// stopped working" counts what did: expired rows are revoked too but not
// counted (pre-flight C13). An account with no active grant is
// ErrNotPlatform.
func (s *Store) RevokePlatformGrant(ctx context.Context, accountID int64, by, reason string, now time.Time) (credentials int, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE platform_grants SET state = ?, generation = generation + 1,
 revoked_by = ?, revoked_at = ?, revoke_reason = ?, updated_at = ?
 WHERE account_id = ? AND state = ?`,
		PlatformGrantRevoked, by, now.Unix(), reason, now.Unix(), accountID, PlatformGrantActive)
	if err != nil {
		return 0, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return 0, err
	} else if n == 0 {
		return 0, ErrNotPlatform
	}
	// kind 'platform' is a per-customer credential (bound to the customer's
	// account_id, its platform in platform_account_id); a platform-role
	// service credential is bound to the platform's own account_id.
	const platformCreds = `revoked_at = 0 AND ((kind = ? AND platform_account_id = ?)
 OR (kind = ? AND role = ? AND account_id = ?))`
	args := []any{cliKindPlatform, accountID, cliKindService, string(svcrole.Platform), accountID}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM cli_tokens WHERE `+platformCreds+`
 AND (expires_at = 0 OR expires_at > ?)`, append(args, now.Unix())...).Scan(&credentials); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE cli_tokens SET revoked_at = ? WHERE `+platformCreds,
		append([]any{now.Unix()}, args...)...); err != nil {
		return 0, err
	}
	return credentials, tx.Commit()
}

// PlatformGenerationLive is the one check that a credential minted under a
// platform's grant generation still works (Astra r1-2): the grant is active,
// at exactly that generation, and the platform account is live. It answers
// the platform's sqid. q is the pool or a transaction, so the resolver and
// the mint transactions ask the identical question. Any error is "not live".
func (s *Store) PlatformGenerationLive(ctx context.Context, q dbQuerier, platformAccountID, generation int64) (platformSqid string, ok bool) {
	err := q.QueryRowContext(ctx, `SELECT p.sqid FROM platform_grants g JOIN accounts p ON p.id = g.account_id
 WHERE g.account_id = ? AND g.state = ? AND g.generation = ? AND p.deleted_at = 0`,
		platformAccountID, PlatformGrantActive, generation).Scan(&platformSqid)
	if err != nil || platformSqid == "" {
		return "", false
	}
	return platformSqid, true
}

// AccountPlatform is the account's link: its platform's sqid and the
// platform's reference for it. Both are "" for an unlinked or unknown
// account.
func (s *Store) AccountPlatform(ctx context.Context, accountID int64) (platformSqid, ref string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT platform, platform_ref FROM accounts WHERE id = ?`,
		accountID).Scan(&platformSqid, &ref)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return platformSqid, ref, err
}

// linkedCustomerSelect reads LinkedCustomer rows: live accounts of one
// platform, with their owner count. Callers add their own conditions.
const linkedCustomerSelect = `SELECT a.id, a.sqid, a.name, a.platform_ref, a.created_at,
 (SELECT COUNT(*) FROM memberships m WHERE m.account_id = a.id AND m.role = ?)
 FROM accounts a WHERE a.platform = ? AND a.platform != '' AND a.deleted_at = 0`

func scanLinkedCustomer(sc interface{ Scan(...any) error }) (*LinkedCustomer, error) {
	var c LinkedCustomer
	var created int64
	if err := sc.Scan(&c.ID, &c.Sqid, &c.Name, &c.Ref, &created, &c.Owners); err != nil {
		return nil, err
	}
	c.CreatedAt = time.Unix(created, 0)
	return &c, nil
}

// LinkedCustomers lists the platform's live customer accounts, by id.
func (s *Store) LinkedCustomers(ctx context.Context, platformSqid string) ([]LinkedCustomer, error) {
	rows, err := s.db.QueryContext(ctx, linkedCustomerSelect+` ORDER BY a.id`, RoleOwner, platformSqid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LinkedCustomer
	for rows.Next() {
		c, err := scanLinkedCustomer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// LinkedCustomer is the platform's live customer with this sqid, or nil when
// there is none: unknown, deleted, unlinked, or another platform's.
func (s *Store) LinkedCustomer(ctx context.Context, platformSqid, customerSqid string) (*LinkedCustomer, error) {
	return s.linkedCustomerWhere(ctx, ` AND a.sqid = ?`, platformSqid, customerSqid)
}

// LinkedCustomerByRef is the platform's live customer with this reference,
// or nil. An empty ref names nobody.
func (s *Store) LinkedCustomerByRef(ctx context.Context, platformSqid, ref string) (*LinkedCustomer, error) {
	if ref == "" {
		return nil, nil
	}
	return s.linkedCustomerWhere(ctx, ` AND a.platform_ref = ?`, platformSqid, ref)
}

func (s *Store) linkedCustomerWhere(ctx context.Context, cond, platformSqid, value string) (*LinkedCustomer, error) {
	c, err := scanLinkedCustomer(s.db.QueryRowContext(ctx, linkedCustomerSelect+cond, RoleOwner, platformSqid, value))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return c, err
}

// LinkedCustomerCount is how many customers count against the platform's
// max_customers: its live customer accounts plus the customers it has been
// promised and not given (Astra r1-1). A pending mint whose account
// materialization already made (a live row carrying its mint id) is that
// account, so it counts once (pre-flight C15).
func (s *Store) LinkedCustomerCount(ctx context.Context, platformSqid string) (int, error) {
	if platformSqid == "" {
		return 0, nil
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT
 (SELECT COUNT(*) FROM accounts WHERE platform = ? AND deleted_at = 0)
 + (SELECT COUNT(*) FROM platform_pending_mints m WHERE m.platform = ? AND NOT EXISTS
   (SELECT 1 FROM accounts a WHERE a.platform = m.platform AND a.platform_mint = m.mint_id AND a.deleted_at = 0))`,
		platformSqid, platformSqid).Scan(&n)
	return n, err
}

// ReservePlatformMint records a promised customer create before the bucket
// is touched. A non-empty ref already held by a live customer of the
// platform, or by another of its pending mints, is ErrPlatformRefTaken: the
// first is checked here, the second is the partial unique index's to refuse
// (platform_pending_mints_ref), so a reservation that loses that race gets
// the same answer. A mint id already reserved, or carried by an account, is
// errPlatformMintUsed: a mint id names one promise.
func (s *Store) ReservePlatformMint(ctx context.Context, m PendingMint) error {
	if m.MintID == "" || m.Platform == "" {
		return errors.New("console: a pending mint needs a mint id and a platform")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var used, held int
	if err := tx.QueryRowContext(ctx, `SELECT
 (SELECT COUNT(*) FROM platform_pending_mints WHERE mint_id = ?) + (SELECT COUNT(*) FROM accounts WHERE platform_mint = ?),
 (SELECT COUNT(*) FROM accounts WHERE platform = ? AND platform_ref = ? AND platform_ref != '' AND deleted_at = 0)`,
		m.MintID, m.MintID, m.Platform, m.Ref).Scan(&used, &held); err != nil {
		return err
	}
	if used > 0 {
		return errPlatformMintUsed
	}
	if held > 0 {
		return ErrPlatformRefTaken
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO platform_pending_mints
 (mint_id, platform, ref, name, plan, plan_reason, by, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		m.MintID, m.Platform, m.Ref, m.Name, m.Plan, m.PlanReason, m.By, m.CreatedAt.Unix()); err != nil {
		return pendingMintConstraint(err)
	}
	return tx.Commit()
}

// pendingMintConstraint maps a platform_pending_mints insert's constraint
// failure to its sentinel by SQLite's extended result code: the mint_id
// primary key is SQLITE_CONSTRAINT_PRIMARYKEY (errPlatformMintUsed), and
// the table's only unique index, platform_pending_mints_ref, is
// SQLITE_CONSTRAINT_UNIQUE (ErrPlatformRefTaken). Anything else is err.
func pendingMintConstraint(err error) error {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return err
	}
	switch se.Code() {
	case sqlite3.SQLITE_CONSTRAINT_UNIQUE:
		return ErrPlatformRefTaken
	case sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY:
		return errPlatformMintUsed
	}
	return err
}

// PendingPlatformMints lists the platform's unfinished customer creates,
// oldest first.
func (s *Store) PendingPlatformMints(ctx context.Context, platformSqid string) ([]PendingMint, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT mint_id, platform, ref, name, plan, plan_reason, by, created_at
 FROM platform_pending_mints WHERE platform = ? ORDER BY created_at, mint_id`, platformSqid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingMint
	for rows.Next() {
		var m PendingMint
		var created int64
		if err := rows.Scan(&m.MintID, &m.Platform, &m.Ref, &m.Name, &m.Plan, &m.PlanReason, &m.By, &created); err != nil {
			return nil, err
		}
		m.CreatedAt = time.Unix(created, 0)
		out = append(out, m)
	}
	return out, rows.Err()
}

// accountIDHeld reports whether this console has a row at the account id,
// live or deleted. The bucket allocates ids; a row at an id the bucket
// calls free is an account whose manifest the bucket lacks, and a mint must
// not write a second identity over it.
func (s *Store) accountIDHeld(ctx context.Context, id int64) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts WHERE id = ?`, id).Scan(&n)
	return n > 0, err
}

// unreservePlatformMint withdraws a promise its own create just made and
// could not start: nothing in the bucket names it. Only that create calls
// it (errMintNotWritten); an accepted promise is never withdrawn.
func (s *Store) unreservePlatformMint(ctx context.Context, platformSqid, mintID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM platform_pending_mints WHERE platform = ? AND mint_id = ?`,
		platformSqid, mintID)
	return err
}

// refHolder is the live customer of the platform holding ref: its id and
// the mint id its row carries. ok is false when none does.
func (s *Store) refHolder(ctx context.Context, platformSqid, ref string) (id int64, mintID string, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT id, platform_mint FROM accounts
 WHERE platform = ? AND platform != '' AND platform_ref = ? AND platform_ref != '' AND deleted_at = 0`,
		platformSqid, ref).Scan(&id, &mintID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, err
	}
	return id, mintID, true, nil
}

// LinkedCustomerPlans returns every live customer's plan row and cap rows,
// keyed by account id, with one query each, so a platform's customer list
// never runs two queries per customer. Cap rows come in capOrder, as
// CapStatesContext gives them; a customer with none has no entry.
func (s *Store) LinkedCustomerPlans(ctx context.Context, platformSqid string) (map[int64]AccountPlanRow, map[int64][]capState, error) {
	planRows := map[int64]AccountPlanRow{}
	capRows := map[int64][]capState{}
	if platformSqid == "" {
		return planRows, capRows, nil
	}
	const customers = `SELECT id FROM accounts WHERE platform = ? AND platform != '' AND deleted_at = 0`
	rows, err := s.db.QueryContext(ctx, `SELECT `+accountPlanColumns+`
 FROM account_plans p JOIN accounts a ON a.id = p.account_id WHERE p.account_id IN (`+customers+`)`, platformSqid)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scanAccountPlan(rows)
		if err != nil {
			return nil, nil, err
		}
		planRows[r.AccountID] = *r
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows.Close()

	crows, err := s.db.QueryContext(ctx, `SELECT account_id, cap, period, level, used, cap_limit, first_over,
 grace_ends, warned_at, reminded_at, notice_at, updated_at FROM plan_cap_state
 WHERE account_id IN (`+customers+`)`, platformSqid)
	if err != nil {
		return nil, nil, err
	}
	defer crows.Close()
	byAccount := map[int64]map[capID]capState{}
	for crows.Next() {
		var st capState
		var first, grace, warned, reminded, notice, updated int64
		if err := crows.Scan(&st.AccountID, &st.Cap, &st.Period, &st.Level, &st.Used, &st.Limit, &first, &grace,
			&warned, &reminded, &notice, &updated); err != nil {
			return nil, nil, err
		}
		st.FirstOver, st.GraceEnds, st.WarnedAt = timeOrZero(first), timeOrZero(grace), timeOrZero(warned)
		st.RemindedAt, st.NoticeAt, st.UpdatedAt = timeOrZero(reminded), timeOrZero(notice), timeOrZero(updated)
		if byAccount[st.AccountID] == nil {
			byAccount[st.AccountID] = map[capID]capState{}
		}
		byAccount[st.AccountID][st.Cap] = st
	}
	if err := crows.Err(); err != nil {
		return nil, nil, err
	}
	for id, byCap := range byAccount {
		for _, c := range capOrder {
			if st, ok := byCap[c]; ok {
				capRows[id] = append(capRows[id], st)
			}
		}
	}
	return planRows, capRows, nil
}

// CreateLinkedAccount FINISHES a pending mint, in one transaction (Astra
// r1-1). A row already at the id is this mint's account only when it
// carries the same sqid, platform AND mint id (platform_mint, which
// materialization records from the manifest): mint identity, not just the
// link. Such a row, materialized before the finish, is kept and a platform
// plan replaces only a missing or default-source plan row. With no row at
// the id, the accounts row is inserted with its link and the plan row
// written with source platform. Then the pending mint is deleted.
// Finishing twice is a no-op. A finish over this mint's own tombstone
// (materialized, then deleted) drops the pending mint and is
// ErrAccountGone: the account stays deleted. A row at the id with any other
// identity (another sqid, platform or mint id, live or deleted) is
// errLinkedIDTaken, and the pending mint is kept, writing nothing.
//
// No membership: a customer account has no owner until one claims it. No
// launch sponsorship either: a customer's plan is its platform's (decision
// D9). A ref a live customer of the platform already holds is
// ErrPlatformRefTaken.
func (s *Store) CreateLinkedAccount(ctx context.Context, a NewLinkedAccount, now time.Time) error {
	if a.Platform == "" {
		return errors.New("console: a linked account needs a platform")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var sqid, platform, mint string
	var deleted int64
	err = tx.QueryRowContext(ctx, `SELECT sqid, platform, platform_mint, deleted_at FROM accounts WHERE id = ?`, a.ID).
		Scan(&sqid, &platform, &mint, &deleted)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if err := insertLinkedAccountTx(ctx, tx, a, now); err != nil {
			return err
		}
	case err != nil:
		return err
	case !a.identifiedBy(sqid, platform, mint):
		return errLinkedIDTaken
	case deleted != 0:
		// This customer was materialized and then deleted before the
		// finish. The finish ends here: the promise is dropped (the delete
		// normally did that already) and the account stays deleted.
		if _, err := tx.ExecContext(ctx, `DELETE FROM platform_pending_mints WHERE mint_id = ?`, a.MintID); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		return ErrAccountGone
	default:
		// Materialized first (or finished before): only a default plan
		// gives way to the platform's.
		var source string
		err := tx.QueryRowContext(ctx, `SELECT source FROM account_plans WHERE account_id = ?`, a.ID).Scan(&source)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if errors.Is(err, sql.ErrNoRows) || source == PlanSourceDefault {
			if err := setPlatformPlanTx(ctx, tx, a, now); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM platform_pending_mints WHERE mint_id = ?`, a.MintID); err != nil {
		return err
	}
	return tx.Commit()
}

// identifiedBy reports whether a row carrying sqid, platform and mint is
// this mint's account: the same sqid, platform AND mint id. It is the one
// identity rule of CreateLinkedAccount and linkedIDHeldByAnother.
func (a NewLinkedAccount) identifiedBy(sqid, platform, mint string) bool {
	return sqid == a.Sqid && platform == a.Platform && mint != "" && mint == a.MintID
}

// linkedIDHeldByAnother reports whether a row at a.ID, live or deleted,
// carries another identity than a's (identifiedBy). A recovered mint asks it
// before any effect (finishPlatformMint), so a refused finish writes
// nothing; CreateLinkedAccount asks the same again in its transaction.
func (s *Store) linkedIDHeldByAnother(ctx context.Context, a NewLinkedAccount) (bool, error) {
	var sqid, platform, mint string
	err := s.db.QueryRowContext(ctx, `SELECT sqid, platform, platform_mint FROM accounts WHERE id = ?`, a.ID).
		Scan(&sqid, &platform, &mint)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return !a.identifiedBy(sqid, platform, mint), nil
}

// insertLinkedAccountTx is CreateLinkedAccount's new row and its plan.
func insertLinkedAccountTx(ctx context.Context, tx *sql.Tx, a NewLinkedAccount, now time.Time) error {
	if a.Ref != "" {
		var held int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts
 WHERE platform = ? AND platform_ref = ? AND deleted_at = 0`, a.Platform, a.Ref).Scan(&held); err != nil {
			return err
		}
		if held > 0 {
			return ErrPlatformRefTaken
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO accounts
 (id, sqid, name, created_at, platform, platform_ref, platform_mint) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.Sqid, a.Name, now.Unix(), a.Platform, a.Ref, a.MintID); err != nil {
		return err
	}
	return setPlatformPlanTx(ctx, tx, a, now)
}

// setPlatformPlanTx writes the customer's plan row, source platform, through
// the shared plan write (accountPlanUpsertSQL). Plan "" writes nothing.
func setPlatformPlanTx(ctx context.Context, tx *sql.Tx, a NewLinkedAccount, now time.Time) error {
	if a.Plan == "" {
		return nil
	}
	args, err := accountPlanUpsertArgs(a.ID, a.Plan, nil, PlanSourcePlatform, nil, a.PlanReason, a.By, now)
	if err != nil {
		return err
	}
	var rev int64
	err = tx.QueryRowContext(ctx, accountPlanUpsertSQL, args...).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAccountGone
	}
	return err
}

// EnsureLinkedAccount is EnsureAccount for a customer account materialized
// from its manifest: the same birth-only INSERT OR IGNORE, with the link
// (platform sqid, ref, and the manifest's platform_mint, pre-flight C15)
// kept on the row. A ref a live customer of the same platform already holds
// is dropped to "" so the birth still happens. No launch sponsorship: a
// customer's plan is its platform's.
func (s *Store) EnsureLinkedAccount(id int64, sqid, name, platformSqid, ref, mintID string, created time.Time) (added bool, err error) {
	return s.ensureAccount(id, sqid, name, accountLink{platform: platformSqid, ref: ref, mint: mintID}, created)
}

// RenameAccount sets a live account's name. A deleted or unknown account is
// ErrAccountGone.
func (s *Store) RenameAccount(ctx context.Context, accountID int64, name string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE accounts SET name = ? WHERE id = ? AND deleted_at = 0`, name, accountID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrAccountGone
	}
	return nil
}
