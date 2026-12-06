package console

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/demo"
)

const demoSpentTokenRetention = 30 * 24 * time.Hour

var (
	ErrDemoCreateLimit = errors.New("demo: create budget exhausted")
	ErrDemoLiveLimit   = errors.New("demo: live ceiling reached")
	ErrDemoToken       = errors.New("demo: unavailable credential")
	ErrDemoExpired     = fmt.Errorf("%w: expired", ErrDemoToken)
	ErrDemoKept        = fmt.Errorf("%w: kept", ErrDemoToken)
	ErrDemoTakenDown   = fmt.Errorf("%w: taken down", ErrDemoToken)
	ErrDemoUpdateLimit = errors.New("demo: update budget exhausted")
	ErrDemoBusy        = errors.New("demo: job already active")
	ErrDemoNameTaken   = errors.New("demo: name already reserved")
)

// DemoRow contains no claim token or hash. apps remains the lifecycle authority.
// ActiveJobID is occupied in the same transaction as accepted admission.
type DemoRow struct {
	ID, AccountSqid, App, Name, Host, Fleet string
	AccountID, CreatedAt, Generation        int64
	State, AssignedBox, ActiveJobID         string
	UpdateAttempts                          int
	CreatingIP                              string   `json:"-"`
	SourceSHA256                            [32]byte `json:"-"`
	Client                                  string   `json:"-"`
	PurgedAt                                int64
}

type DemoAdmission struct {
	Identity                     demo.Identity
	AccountID                    int64
	AccountSqid, Host, Fleet, IP string
	Now                          time.Time
	Config                       demo.Config
	SourceSHA256                 [32]byte
	Client                       string
	// ClaimCode is the raw claim code claimUrl carries. It can only start a
	// claim; Identity.Token stays the update bearer. Only its hash is stored.
	ClaimCode string `json:"-"`
	job       func(context.Context, *sql.Tx, DemoRow, AppLife) error
}

func (s *Store) migrateDemo() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS demo_settings (
 id INTEGER PRIMARY KEY CHECK(id=1), ip_salt BLOB NOT NULL CHECK(length(ip_salt)=32)
);
CREATE TABLE IF NOT EXISTS demo_admissions (ip_hash BLOB NOT NULL, attempted_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS demo_admissions_time ON demo_admissions(attempted_at);
CREATE INDEX IF NOT EXISTS demo_admissions_ip_time ON demo_admissions(ip_hash, attempted_at);
CREATE TABLE IF NOT EXISTS demo_apps (
 demo_id TEXT PRIMARY KEY, account_id INTEGER NOT NULL, account_sqid TEXT NOT NULL,
 app TEXT NOT NULL, name TEXT NOT NULL, host TEXT UNIQUE, fleet TEXT NOT NULL,
 claim_token_hash BLOB UNIQUE CHECK(claim_token_hash IS NULL OR length(claim_token_hash)=32),
 created_at INTEGER NOT NULL, generation INTEGER NOT NULL DEFAULT 1,
 state TEXT NOT NULL DEFAULT 'anonymous' CHECK(state IN ('anonymous','retiring','retired')),
 assigned_box TEXT NOT NULL DEFAULT '', active_job_id TEXT NOT NULL DEFAULT '',
 update_attempts INTEGER NOT NULL DEFAULT 0 CHECK(update_attempts BETWEEN 0 AND 60),
 creating_ip TEXT NOT NULL, source_sha256 BLOB NOT NULL, client TEXT NOT NULL,
 purged_at INTEGER NOT NULL DEFAULT 0,
 UNIQUE(account_id, app)
);
CREATE TABLE IF NOT EXISTS demo_spent_tokens(hash BLOB PRIMARY KEY CHECK(length(hash)=32), reason TEXT NOT NULL CHECK(reason IN('expired','operator','kept')), spent_at INTEGER NOT NULL) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS demo_host_tombstones(host TEXT PRIMARY KEY, demo_id TEXT NOT NULL, purged_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS demo_retirements(demo_id TEXT PRIMARY KEY, wire BLOB NOT NULL, delivered INTEGER NOT NULL DEFAULT 0, acknowledged INTEGER NOT NULL DEFAULT 0, purging INTEGER NOT NULL DEFAULT 0, initialized_clean INTEGER NOT NULL DEFAULT 0, wait_logged_at INTEGER NOT NULL DEFAULT 0);`)
	if err != nil {
		return err
	}
	salt := make([]byte, 32)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO demo_settings(id,ip_salt) VALUES(1,?) ON CONFLICT(id) DO NOTHING`, salt)
	if err != nil {
		return err
	}
	if err := s.migrateDemoSandboxIntent(); err != nil {
		return err
	}
	if err := s.migrateDemoClaimCode(); err != nil {
		return err
	}
	if err := s.migrateDemoServing(); err != nil {
		return err
	}
	if err := s.migrateDemoReports(); err != nil {
		return err
	}
	if err := s.migrateDemoAlertAdmissions(); err != nil {
		return err
	}
	if err := s.migrateDemoAlerts(); err != nil {
		return err
	}
	if err := s.migrateDemoClaims(); err != nil {
		return err
	}
	return s.migrateDemoJobs()
}

// migrateDemoClaimCode only adds columns (and a partial unique index on the
// new hash). A row created before the claim code existed keeps
// claim_code_minted=0 and NULL claim_code_hash: its claim link still carries
// the update bearer, and LookupDemoClaim accepts that bearer for it alone.
// demo_spent_tokens.kind says which door a spent hash used to open: 'token'
// is the old dual-purpose bearer (every row before this column), 'update' a
// bearer whose demo had a separate claim code, 'code' that claim code.
func (s *Store) migrateDemoClaimCode() error {
	ctx := context.Background()
	for _, stmt := range []string{
		`ALTER TABLE demo_apps ADD COLUMN claim_code_hash BLOB CHECK(claim_code_hash IS NULL OR length(claim_code_hash)=32)`,
		`ALTER TABLE demo_apps ADD COLUMN claim_code_minted INTEGER NOT NULL DEFAULT 0 CHECK(claim_code_minted IN (0,1))`,
		`ALTER TABLE demo_spent_tokens ADD COLUMN kind TEXT NOT NULL DEFAULT 'token' CHECK(kind IN ('token','update','code'))`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	_, err := s.db.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS demo_apps_claim_code ON demo_apps(claim_code_hash) WHERE claim_code_hash IS NOT NULL`)
	return err
}

// demoTx takes SQLite's writer lock before any admission reads. It serialises
// count-and-reserve even when two Store handles open the same database.
func (s *Store) demoTx(ctx context.Context) (*sql.Tx, error) {
	if s.claimGated() {
		return nil, demo.ErrConfig
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE demo_settings SET ip_salt=ip_salt WHERE id=1`)
	if err == nil {
		var n int64
		n, err = res.RowsAffected()
		if err == nil && n != 1 {
			err = demo.ErrConfig
		}
	}
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}

// SpendDemoCreate charges attempts before reading the body. A refusal spends
// nothing; pruning removes only attempts outside the rolling 24-hour window.
func (s *Store) SpendDemoCreate(ctx context.Context, ip string, now time.Time, cfg demo.Config) error {
	if !cfg.Enabled || cfg.Validate() != nil {
		return demo.ErrConfig
	}
	tx, err := s.demoTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `DELETE FROM demo_admissions WHERE attempted_at<=?`, now.Add(-24*time.Hour).UnixNano()); err != nil {
		return err
	}
	hash, err := demoCreateBudget(ctx, tx, ip, now, cfg)
	if err != nil {
		return err
	}
	prefix, err := demoAdmissionPrefixHash(ctx, tx, ip)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO demo_admissions(ip_hash,attempted_at,prefix_hash) VALUES(?,?,?)`, hash, now.UnixNano(), prefix); err != nil {
		return err
	}
	return tx.Commit()
}

// CheckDemoCreateBudget is a read-only refusal before the cached store scan.
// SpendDemoCreate rechecks under the writer lock before charging an attempt.
func (s *Store) CheckDemoCreateBudget(ctx context.Context, ip string, now time.Time, cfg demo.Config) error {
	if !cfg.Enabled || cfg.Validate() != nil || s.claimGated() {
		return demo.ErrConfig
	}
	_, err := demoCreateBudget(ctx, s.db, ip, now, cfg)
	return err
}

func demoCreateBudget(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, ip string, now time.Time, cfg demo.Config) ([]byte, error) {
	ip, err := demo.BudgetIP(ip)
	if err != nil {
		return nil, err
	}
	var salt []byte
	if err := q.QueryRowContext(ctx, `SELECT ip_salt FROM demo_settings WHERE id=1`).Scan(&salt); err != nil {
		return nil, err
	}
	if len(salt) != 32 {
		return nil, demo.ErrConfig
	}
	mac := hmac.New(sha256.New, salt)
	mac.Write([]byte(ip))
	hash := mac.Sum(nil)
	var total, atIP int
	if err := q.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(ip_hash=?),0) FROM demo_admissions WHERE attempted_at>?`, hash, now.Add(-24*time.Hour).UnixNano()).Scan(&total, &atIP); err != nil {
		return nil, err
	}
	if total >= cfg.CreateGlobalDay || atIP >= cfg.CreatePerIPDay {
		return nil, ErrDemoCreateLimit
	}
	return hash, nil
}

// CheckDemoLiveCeiling is a read-only hint before charging a create attempt.
// ReserveDemo must still check the ceiling under its transaction's writer lock.
func (s *Store) CheckDemoLiveCeiling(ctx context.Context, cfg demo.Config) error {
	if !cfg.Enabled || cfg.Validate() != nil || s.claimGated() {
		return demo.ErrConfig
	}
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM demo_apps WHERE purged_at=0`).Scan(&count); err != nil {
		return err
	}
	if count >= cfg.MaxLive {
		return ErrDemoLiveLimit
	}
	return nil
}

// ReserveDemo is the SQL half of a fresh claim. The internal workflow must
// first validate the source and run checkDemoFreshName under the account/app
// locks. The job hook adds the desired job and outbox to this transaction.
func (s *Store) ReserveDemo(ctx context.Context, in DemoAdmission) (DemoRow, error) {
	var zero DemoRow
	c := in.Config
	ip, err := demo.CanonicalIP(in.IP)
	if err != nil {
		return zero, err
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(in.Identity.Token)
	if err != nil || len(raw) != 32 {
		return zero, ErrDemoToken
	}
	hash := sha256.Sum256(raw)
	codeHash, ok := demoSecretHash(in.ClaimCode)
	if !ok || subtle.ConstantTimeCompare(codeHash[:], hash[:]) == 1 {
		return zero, demo.ErrConfig
	}
	id, err := base64.RawURLEncoding.Strict().DecodeString(in.Identity.ID)
	if err != nil || len(id) != 16 || !c.Enabled || !c.EdgeProtections || c.Validate() != nil || in.AccountID == OpsAccountID || in.AccountSqid != c.Account || in.Fleet != c.Fleet || in.Host != in.Identity.Name+"."+c.Domain || !demo.ValidPublicName(in.Identity.Name) || in.Identity.App != demo.AppPrefix+in.Identity.Name || subtle.ConstantTimeCompare(hash[:], in.Identity.TokenHash[:]) != 1 || in.Now.IsZero() {
		return zero, demo.ErrConfig
	}
	tx, err := s.demoTx(ctx)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	if !demoServingEnabled(ctx, tx) {
		return zero, demo.ErrTrafficUnavailable
	}
	var account string
	if err = tx.QueryRowContext(ctx, `SELECT sqid FROM accounts WHERE id=? AND deleted_at=0`, in.AccountID).Scan(&account); err != nil {
		return zero, err
	}
	if account != in.AccountSqid {
		return zero, demo.ErrConfig
	}
	var count int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM demo_apps WHERE purged_at=0`).Scan(&count); err != nil {
		return zero, err
	}
	if count >= c.MaxLive {
		return zero, ErrDemoLiveLimit
	}
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM demo_apps WHERE host=? OR demo_id=? OR (account_id=? AND app=?)`, in.Host, in.Identity.ID, in.AccountID, in.Identity.App).Scan(&count); err != nil {
		return zero, err
	}
	if count != 0 {
		return zero, ErrDemoNameTaken
	}
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM demo_host_tombstones WHERE host=?`, in.Host).Scan(&count); err != nil {
		return zero, err
	}
	if count != 0 {
		return zero, ErrDemoNameTaken
	}
	created, err := insertAppRow(tx, newAppRow{AccountID: in.AccountID, App: in.Identity.App, CreatedBy: "demo", CreatedAt: in.Now.Unix(), ExpiresAt: in.Now.Add(24 * time.Hour).Unix()})
	if err != nil {
		return zero, err
	}
	if !created {
		return zero, ErrDemoNameTaken
	}
	// A demo fleet being removed is refused in the UPDATE (managed fleets
	// 2c-lite Task 6); the reservation then fails whole.
	placed, err := tx.ExecContext(ctx, `UPDATE apps SET demo_id=?, placement=? WHERE account_id=? AND app=?
AND NOT EXISTS (SELECT 1 FROM managed_fleet_storage WHERE removing=1 AND 'fleet/'||fleet=?)`, in.Identity.ID, "fleet/"+in.Fleet, in.AccountID, in.Identity.App, "fleet/"+in.Fleet)
	if err != nil {
		return zero, err
	}
	if n, err := placed.RowsAffected(); err != nil {
		return zero, err
	} else if n != 1 {
		return zero, errManagedFleetRemoving
	}
	client := strings.ToValidUTF8(strings.TrimSpace(in.Client), "")
	if len(client) > 100 {
		client = strings.ToValidUTF8(client[:100], "")
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO demo_apps(demo_id,account_id,account_sqid,app,name,host,fleet,claim_token_hash,claim_code_hash,claim_code_minted,created_at,creating_ip,source_sha256,client) VALUES(?,?,?,?,?,?,?,?,?,1,?,?,?,?)`, in.Identity.ID, in.AccountID, in.AccountSqid, in.Identity.App, in.Identity.Name, in.Host, in.Fleet, hash[:], codeHash[:], in.Now.Unix(), ip, in.SourceSHA256[:], client)
	if err != nil {
		return zero, err
	}
	row, err := scanDemo(tx.QueryRowContext(ctx, `SELECT `+demoCols+` FROM demo_apps WHERE demo_id=?`, in.Identity.ID))
	if err != nil {
		return zero, err
	}
	caps := demo.TrafficCaps{Requests: c.RequestCap, BodyBytes: c.BandwidthCapBytes}
	if !caps.Valid() {
		return zero, demo.ErrConfig
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO demo_caps(demo_id,lifetime,request_cap,byte_cap) SELECT demo_id,lifetime,?,? FROM apps WHERE account_id=? AND app=?`, caps.Requests, caps.BodyBytes, row.AccountID, row.App); err != nil {
		return zero, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE demo_serving SET revision=revision+1 WHERE id=1`); err != nil {
		return zero, err
	}
	if in.job != nil {
		life, err := scanAppLife(tx.QueryRowContext(ctx, `SELECT `+appLifeCols+` FROM apps WHERE account_id=? AND app=?`, row.AccountID, row.App))
		if err != nil {
			return zero, err
		}
		if err := in.job(ctx, tx, row, life); err != nil {
			return zero, err
		}
		row, err = scanDemo(tx.QueryRowContext(ctx, `SELECT `+demoCols+` FROM demo_apps WHERE demo_id=?`, row.ID))
		if err != nil {
			return zero, err
		}
	}
	if err = tx.Commit(); err != nil {
		return zero, err
	}
	return row, nil
}

const demoCols = `demo_id, account_id, account_sqid, app, name, coalesce(host,''), fleet, created_at, generation, state, assigned_box, active_job_id, update_attempts, creating_ip, source_sha256, client, purged_at`

func scanDemo(sc interface{ Scan(...any) error }) (DemoRow, error) {
	var r DemoRow
	var hash []byte
	err := sc.Scan(&r.ID, &r.AccountID, &r.AccountSqid, &r.App, &r.Name, &r.Host, &r.Fleet, &r.CreatedAt, &r.Generation, &r.State, &r.AssignedBox, &r.ActiveJobID, &r.UpdateAttempts, &r.CreatingIP, &hash, &r.Client, &r.PurgedAt)
	copy(r.SourceSHA256[:], hash)
	return r, err
}
func (s *Store) demoByID(ctx context.Context, id string) (DemoRow, error) {
	return scanDemo(s.db.QueryRowContext(ctx, `SELECT `+demoCols+` FROM demo_apps WHERE demo_id=?`, id))
}

// demoSecretHash decodes a 32-byte base64url secret (update bearer or claim
// code) and returns the SHA-256 the store keeps. The raw value is never stored.
func demoSecretHash(secret string) ([32]byte, bool) {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(secret)
	if err != nil || len(raw) != 32 {
		return [32]byte{}, false
	}
	return sha256.Sum256(raw), true
}

// LookupDemoUpdate resolves the update bearer (the create response's
// claimToken). A claim code is never in claim_token_hash, so it cannot update;
// a spent claim code explains nothing here either.
func (s *Store) LookupDemoUpdate(ctx context.Context, token string) (DemoRow, error) {
	hash, ok := demoSecretHash(token)
	if !ok {
		return DemoRow{}, ErrDemoToken
	}
	var id string
	var stored []byte
	err := s.db.QueryRowContext(ctx, `SELECT demo_id,claim_token_hash FROM demo_apps WHERE claim_token_hash=?`, hash[:]).Scan(&id, &stored)
	if errors.Is(err, sql.ErrNoRows) {
		return DemoRow{}, s.spentDemoTokenError(ctx, hash[:], "token", "update")
	}
	if err != nil {
		return DemoRow{}, err
	}
	if subtle.ConstantTimeCompare(hash[:], stored) != 1 {
		return DemoRow{}, ErrDemoToken
	}
	return s.liveDemo(ctx, id)
}

// LookupDemoClaim resolves the credential a claim link carries. A demo minted
// with a claim code accepts only that code, and only while its update bearer
// is unspent, so the code dies exactly when the bearer does. A demo created
// before claim codes existed (claim_code_minted=0) has the update bearer in its
// link, and only such a row accepts the bearer here.
func (s *Store) LookupDemoClaim(ctx context.Context, credential string) (DemoRow, error) {
	hash, ok := demoSecretHash(credential)
	if !ok {
		return DemoRow{}, ErrDemoToken
	}
	var id string
	var stored []byte
	err := s.db.QueryRowContext(ctx, `SELECT demo_id,claim_code_hash FROM demo_apps WHERE claim_code_hash=? AND claim_code_minted=1 AND claim_token_hash IS NOT NULL`, hash[:]).Scan(&id, &stored)
	if errors.Is(err, sql.ErrNoRows) {
		err = s.db.QueryRowContext(ctx, `SELECT demo_id,claim_token_hash FROM demo_apps WHERE claim_token_hash=? AND claim_code_minted=0 AND claim_code_hash IS NULL`, hash[:]).Scan(&id, &stored)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return DemoRow{}, s.spentDemoTokenError(ctx, hash[:], "token", "code")
	}
	if err != nil {
		return DemoRow{}, err
	}
	if subtle.ConstantTimeCompare(hash[:], stored) != 1 {
		return DemoRow{}, ErrDemoToken
	}
	return s.liveDemo(ctx, id)
}

func (s *Store) liveDemo(ctx context.Context, id string) (DemoRow, error) {
	row, err := s.demoByID(ctx, id)
	if err != nil {
		return DemoRow{}, err
	}
	life, err := s.AppLife(row.AccountID, row.App)
	if err != nil {
		return DemoRow{}, err
	}
	if !demoLifeValid(row, life, time.Now()) {
		if row.State == "anonymous" && life != nil && life.DemoID == row.ID && life.ExpiresAt > 0 && life.ExpiresAt <= time.Now().Unix() {
			return DemoRow{}, ErrDemoExpired
		}
		return DemoRow{}, ErrDemoToken
	}
	return row, nil
}

// Spent hashes explain a refusal only; this path never returns a demo row.
// kinds limits the explanation to the credentials the caller's door accepts,
// so a spent claim code reads as invalid at update and a spent update bearer
// reads as invalid at claim.
func (s *Store) spentDemoTokenError(ctx context.Context, hash []byte, kinds ...string) error {
	var stored []byte
	var reason, kind string
	err := s.db.QueryRowContext(ctx, `SELECT hash,reason,kind FROM demo_spent_tokens WHERE hash=?`, hash).Scan(&stored, &reason, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDemoToken
	}
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare(hash, stored) != 1 || !slices.Contains(kinds, kind) {
		return ErrDemoToken
	}
	switch reason {
	case "kept":
		return ErrDemoKept
	case "expired":
		return ErrDemoExpired
	case "operator":
		return ErrDemoTakenDown
	default:
		return ErrDemoToken
	}
}

func demoLifeValid(row DemoRow, life *AppLife, now time.Time) bool {
	return life != nil && life.DemoID == row.ID && life.Lifetime != "" && life.DeletedAt == 0 && !life.Restoring && life.ExpiresAt > now.Unix() && row.State == "anonymous" && row.PurgedAt == 0
}

// SpendDemoUpdate does not acquire a job slot: Task 5 must check the slot again
// and occupy it in its enqueue transaction. Invalid uploads never queue.
func (s *Store) SpendDemoUpdate(ctx context.Context, id string, now time.Time) error {
	tx, err := s.demoTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	row, err := scanDemo(tx.QueryRowContext(ctx, `SELECT `+demoCols+` FROM demo_apps WHERE demo_id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDemoToken
	}
	if err != nil {
		return err
	}
	life, err := scanAppLife(tx.QueryRowContext(ctx, `SELECT `+appLifeCols+` FROM apps WHERE account_id=? AND app=?`, row.AccountID, row.App))
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDemoToken
	}
	if err != nil {
		return err
	}
	if !demoServingEnabled(ctx, tx) {
		return demo.ErrTrafficUnavailable
	}
	if !demoLifeValid(row, &life, now) {
		return ErrDemoToken
	}
	if err = demoClaimSourceGuard(ctx, tx, id); err != nil {
		return err
	}
	if row.ActiveJobID != "" {
		return ErrDemoBusy
	}
	if row.UpdateAttempts >= demo.MaxUpdateAttempts {
		return ErrDemoUpdateLimit
	}
	if _, err = tx.ExecContext(ctx, `UPDATE demo_apps SET update_attempts=update_attempts+1 WHERE demo_id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Server) withDemoLocked(ctx context.Context, id string, fn func(DemoRow, AppLife) error) error {
	row, err := s.store.demoByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDemoToken
	}
	if err != nil {
		return err
	}
	locked := row
	defer s.lockApp(locked.AccountSqid, locked.App)()
	row, err = s.store.demoByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDemoToken
	}
	if err != nil {
		return err
	}
	if row.AccountID != locked.AccountID || row.AccountSqid != locked.AccountSqid || row.App != locked.App {
		return ErrDemoToken
	}
	life, err := s.store.AppLife(row.AccountID, row.App)
	if err != nil {
		return err
	}
	if !demoLifeValid(row, life, time.Now()) {
		return ErrDemoToken
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	s.demoControlMu.RLock()
	defer s.demoControlMu.RUnlock()
	if !s.demoServingOn(ctx) {
		return demo.ErrTrafficUnavailable
	}
	var snapshot int
	if err := s.store.db.QueryRowContext(ctx, `SELECT 1 FROM demo_caps WHERE demo_id=? AND lifetime=?`, row.ID, life.Lifetime).Scan(&snapshot); err != nil {
		return ErrDemoToken
	}
	if err = demoClaimSourceGuard(ctx, s.store.db, id); err != nil {
		return err
	}
	return fn(row, *life)
}

// WipeDemoAbuse removes identifying metadata seven days after confirmed purge.
// Purged history lasts seven days; the minimal host tombstone is permanent.
// The existing expiry pass calls this even with admission disabled.
func (s *Store) WipeDemoAbuse(ctx context.Context, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cutoff := now.Add(-7 * 24 * time.Hour).Unix()
	if _, err = tx.ExecContext(ctx, `DELETE FROM demo_report_attempts WHERE attempted_at<=?`, now.Add(-24*time.Hour).UnixNano()); err != nil {
		return err
	}
	if err = pruneDemoAlertAdmissions(ctx, tx, now); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM demo_reports WHERE demo_id IN (SELECT demo_id FROM demo_apps WHERE purged_at>0 AND purged_at<=?)`, cutoff); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE demo_apps SET creating_ip='',source_sha256=X'',client='' WHERE purged_at>0 AND purged_at<=? AND (creating_ip!='' OR length(source_sha256)>0 OR client!='')`, cutoff); err != nil {
		return err
	}
	const expired = `SELECT d.demo_id FROM demo_apps d JOIN demo_host_tombstones t ON t.demo_id=d.demo_id AND t.host=d.host WHERE d.purged_at>0 AND d.purged_at<=? AND NOT EXISTS (SELECT 1 FROM demo_retirements r WHERE r.demo_id=d.demo_id) AND NOT EXISTS (SELECT 1 FROM demo_claim_ops o WHERE o.demo_id=d.demo_id)`
	if _, err = tx.ExecContext(ctx, `DELETE FROM demo_jobs WHERE demo_id IN (`+expired+`)`, cutoff); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM demo_caps WHERE demo_id IN (`+expired+`)`, cutoff); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM demo_apps WHERE demo_id IN (`+expired+`)`, cutoff); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM demo_spent_tokens WHERE spent_at<?`, now.Add(-demoSpentTokenRetention).Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) purgedDemoApp(ctx context.Context, cfg demo.Config, app string) (bool, error) {
	name, ok := strings.CutPrefix(app, demo.AppPrefix)
	if !ok || !demo.ValidPublicName(name) || cfg.Account == "" {
		return false, nil
	}
	var purged bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM demo_apps WHERE account_sqid=? AND app=? AND purged_at>0)
OR EXISTS(SELECT 1 FROM demo_host_tombstones WHERE substr(host,1,instr(host,'.')-1)=? AND purged_at>0)`, cfg.Account, app, name).Scan(&purged)
	return purged, err
}
