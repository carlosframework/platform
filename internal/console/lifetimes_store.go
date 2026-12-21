package console

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

// Pending lifetimes: the console's durable intents on a claims-off host's
// incarnation slot. An intent is written before the bucket step it
// describes, so a restart finds it and finishes or cancels it. account is the
// account sqid throughout.
//
// States an intent moves through: pending until its bucket step is settled,
// then committed, superseded (another operation took the slot), void
// (cancelled before it took effect) or refused.
const (
	lifetimePending    = "pending"
	lifetimeCommitted  = "committed"
	lifetimeSuperseded = "superseded"
	lifetimeVoid       = "void"
	lifetimeRefused    = "refused"
)

// Retirement kinds.
const (
	retireNormal  = "normal"
	retireOrphan  = "orphan"
	retireCleanup = "cleanup"
)

func lifetimeKnownState(st string) bool {
	switch st {
	case lifetimePending, lifetimeCommitted, lifetimeSuperseded, lifetimeVoid, lifetimeRefused:
		return true
	}
	return false
}

// Allocation is one pending claim of a host incarnation for an app.
// AppLifetime is the apps row's lifetime id at allocation time.
type Allocation struct {
	OpID, Account, App, Host string
	Incarnation              uint64
	State                    string
	Body                     []byte
	PredecessorETag          string
	StaleETag                string
	AppLifetime              string
	// PrevOwnerKey is the record key of a stale body under the replaced
	// slot's previous owner (createPlan.owner*), "" for none. The create
	// removes it at step 5; recovery removes it, observed afresh, before
	// it commits the allocation.
	PrevOwnerKey string
	// RestoreOrigin marks the allocation of a fresh create a later instance
	// restore may build on (restore_origin.go; the create core sets it).
	// RestoreOf is, on a restore's own allocation, the op id of the
	// retirement it restores, "" otherwise.
	RestoreOrigin bool
	RestoreOf     string
}

// Retirement is one pending retirement of a record or a slot. Cancels names
// the allocation an orphan retirement cancels, "" otherwise.
type Retirement struct {
	OpID, Kind, Account, App, Host string
	Incarnation                    uint64
	RecordETag, SlotETag           string
	SlotIntent, Cancels, State     string
	// RecordBody is the record's body as retired, kept for a restore; nil
	// for none.
	RecordBody []byte
}

// RetirementEvidence is a retirement row with its restorable flag. The
// record body is the embedded Retirement's RecordBody.
type RetirementEvidence struct {
	Retirement
	Restorable bool
}

// Migration is one pending migration of a record into the lifetime shape.
type Migration struct {
	OpID, Account, App, Host string
	ExpectETag, MarkedETag   string
	State                    string
}

// sqlInt turns an incarnation into the INTEGER the tables hold. A value
// SQLite cannot store is refused here, before any write.
func sqlInt(incarnation uint64) (int64, error) {
	if incarnation > math.MaxInt64 {
		return 0, fmt.Errorf("%w: incarnation %d does not fit the console store", provision.ErrLifetimeExhausted, incarnation)
	}
	return int64(incarnation), nil
}

// storedIncarnation reads an INTEGER incarnation back. A negative value
// cannot have been written by this package; it is refused as a counter
// outside the range, never wrapped into a huge uint64.
func storedIncarnation(v int64) (uint64, error) {
	if v < 0 {
		return 0, fmt.Errorf("%w: stored incarnation %d is negative", provision.ErrLifetimeExhausted, v)
	}
	return uint64(v), nil
}

func (s *Store) BeginAllocation(a Allocation) error {
	inc, err := sqlInt(a.Incarnation)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO host_allocations
  (op_id, account, app, host, incarnation, state, body, predecessor_etag, stale_etag, app_lifetime, prev_owner_key, restore_origin, restore_of, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.OpID, a.Account, a.App, a.Host, inc, lifetimePending, a.Body, a.PredecessorETag, a.StaleETag, a.AppLifetime, a.PrevOwnerKey, a.RestoreOrigin, a.RestoreOf, time.Now().Unix())
	return err
}

// setState moves one intent row out of pending into a terminal state. A
// terminal row never changes again, and an unknown or pending target is
// refused; a missing row is an error too, so a recovery pass cannot believe
// it settled something that is not there.
//
// A retirement row also records when it settled (settled_at, the lifetimes
// clock), in the same UPDATE: the sign-in gate's evidence that no second
// record of the app was retired after its touch (spec §4.2).
func (s *Store) setState(table, opID, state string) error {
	if lifetimeKnownState(state) && state != lifetimePending {
		set, args := `state = ?`, []any{state}
		if table == "record_retirements" {
			set, args = `state = ?, settled_at = ?`, append(args, lifetimesNow().Unix())
		}
		res, err := s.db.Exec(`UPDATE `+table+` SET `+set+` WHERE op_id = ? AND state = ?`, append(args, opID, lifetimePending)...)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 1 {
			return err
		}
	}
	var cur string
	switch err := s.db.QueryRow(`SELECT state FROM `+table+` WHERE op_id = ?`, opID).Scan(&cur); {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("console: no %s row for op %q", table, opID)
	case err != nil:
		return err
	}
	return fmt.Errorf("console: %s op %q is %s and cannot move to %s", table, opID, cur, state)
}

// migrateRetirementSettled adds record_retirements.settled_at (sign-in gate
// spec §4.2: 0 for a row still pending) and backfills every row already
// settled without one with the migration's own time, an upper bound on when
// it settled. Each start repeats the backfill, so a row an older binary
// settled in between is covered too.
func (s *Store) migrateRetirementSettled() error {
	ctx := context.Background() // migrate takes no context to pass on
	_, err := s.db.ExecContext(ctx, `ALTER TABLE record_retirements ADD COLUMN settled_at INTEGER NOT NULL DEFAULT 0;`)
	if err != nil && !strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE record_retirements SET settled_at = ? WHERE state != ? AND settled_at = 0`,
		lifetimesNow().Unix(), lifetimePending)
	return err
}

func oneRow(res sql.Result, err error, table, opID string) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("console: no %s row for op %q", table, opID)
	}
	return nil
}

func (s *Store) SetAllocationState(opID, state string) error {
	return s.setState("host_allocations", opID, state)
}

const allocationCols = `op_id, account, app, host, incarnation, state, body, predecessor_etag, stale_etag, app_lifetime, prev_owner_key, restore_origin, restore_of`

func (s *Store) allocations(where string, args ...any) ([]Allocation, error) {
	return s.allocationsOrdered(`rowid`, where, args...)
}

func (s *Store) allocationsOrdered(order, where string, args ...any) ([]Allocation, error) {
	rows, err := s.db.Query(`SELECT `+allocationCols+` FROM host_allocations WHERE `+where+` ORDER BY `+order, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Allocation
	for rows.Next() {
		var a Allocation
		var inc int64
		if err := rows.Scan(&a.OpID, &a.Account, &a.App, &a.Host, &inc, &a.State, &a.Body, &a.PredecessorETag, &a.StaleETag, &a.AppLifetime, &a.PrevOwnerKey, &a.RestoreOrigin, &a.RestoreOf); err != nil {
			return nil, err
		}
		if a.Incarnation, err = storedIncarnation(inc); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// PendingAllocations lists the allocations still pending, oldest first.
func (s *Store) PendingAllocations() ([]Allocation, error) {
	return s.allocations(`state = ?`, lifetimePending)
}

// PendingAllocationsUnder lists the pending allocations whose host is
// suffix or ends in "."+suffix, oldest first (account subdomains §4.2: a
// console create persists its allocation before its record, and recovery
// writes the record later without a door, so the walk of what lives under
// a name must see allocations too). Filtered here rather than with LIKE,
// whose wildcards a hostname could carry. An empty suffix is refused
// rather than read as "every host".
func (s *Store) PendingAllocationsUnder(suffix string) ([]Allocation, error) {
	if suffix == "" {
		return nil, errors.New("console: pending allocations under no suffix")
	}
	all, err := s.PendingAllocations()
	if err != nil {
		return nil, err
	}
	var out []Allocation
	for _, a := range all {
		if a.Host == suffix || strings.HasSuffix(a.Host, "."+suffix) {
			out = append(out, a)
		}
	}
	return out, nil
}

// PendingLifetimesForApp lists the pending allocations of one app.
func (s *Store) PendingLifetimesForApp(account, app string) ([]Allocation, error) {
	return s.allocations(`state = ? AND account = ? AND app = ?`, lifetimePending, account, app)
}

// LastIncarnation is the highest incarnation any allocation of host has held
// in any state but void; 0 when there is none. A void allocation never took
// effect, so its number may be used again.
func (s *Store) LastIncarnation(host string) (uint64, error) {
	var inc int64
	err := s.db.QueryRow(`SELECT COALESCE(MAX(incarnation), 0) FROM host_allocations WHERE host = ? AND state <> ?`,
		host, lifetimeVoid).Scan(&inc)
	if err != nil {
		return 0, err
	}
	return storedIncarnation(inc)
}

func retirementKindKnown(k string) bool {
	return k == retireNormal || k == retireOrphan || k == retireCleanup
}

const retirementInsert = `INSERT INTO record_retirements
  (op_id, kind, account, app, host, incarnation, record_etag, slot_etag, slot_intent, cancels, state, record_body, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

// BeginRetirement records a retirement intent. It never sets Cancels: only
// BeginCancellingRetirement does, together with voiding what it cancels.
func (s *Store) BeginRetirement(r Retirement) error {
	if !retirementKindKnown(r.Kind) {
		return fmt.Errorf("console: unknown retirement kind %q", r.Kind)
	}
	if r.Cancels != "" {
		return fmt.Errorf("console: retirement %q names an allocation to cancel; use BeginCancellingRetirement", r.OpID)
	}
	inc, err := sqlInt(r.Incarnation)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(retirementInsert, r.OpID, r.Kind, r.Account, r.App, r.Host, inc,
		r.RecordETag, r.SlotETag, r.SlotIntent, "", lifetimePending, r.RecordBody, time.Now().Unix())
	return err
}

// BeginCancellingRetirement is the atomic handover of a cancellation: in one
// transaction it records the orphan retirement r with Cancels =
// voidAllocation and moves that pending allocation to void. If the
// allocation is not pending, nothing is written.
func (s *Store) BeginCancellingRetirement(r Retirement, voidAllocation string) error {
	if r.Kind != retireOrphan {
		return fmt.Errorf("console: only an orphan retirement cancels an allocation, not %q", r.Kind)
	}
	if voidAllocation == "" {
		return fmt.Errorf("console: retirement %q names no allocation to cancel", r.OpID)
	}
	inc, err := sqlInt(r.Incarnation)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(retirementInsert, r.OpID, r.Kind, r.Account, r.App, r.Host, inc,
		r.RecordETag, r.SlotETag, r.SlotIntent, voidAllocation, lifetimePending, r.RecordBody, time.Now().Unix()); err != nil {
		return err
	}
	res, err := tx.Exec(`UPDATE host_allocations SET state = ? WHERE op_id = ? AND state = ?`,
		lifetimeVoid, voidAllocation, lifetimePending)
	if err := oneRow(res, err, "pending host_allocations", voidAllocation); err != nil {
		return err
	}
	return tx.Commit()
}

// ConvertRetirementKind is the durable change of a pending normal retirement
// into a cleanup one, carrying the corrupt body's ETag (self-serve moves plan
// 1, Task 4): the body that was to be tombstoned turned out corrupt, so the
// slot retires first and the body is removed on that ETag. Only normal ->
// cleanup is allowed, and only while the row is pending. The same UPDATE
// drops the restore evidence (restorable and record_body, #658): a cleanup
// row never keeps any.
func (s *Store) ConvertRetirementKind(opID, kind, recordETag string) error {
	if kind != retireCleanup {
		return fmt.Errorf("console: a retirement converts only to %s, not %q", retireCleanup, kind)
	}
	res, err := s.db.Exec(`UPDATE record_retirements SET kind = ?, record_etag = ?, restorable = 0, record_body = NULL WHERE op_id = ? AND state = ? AND kind = ?`,
		kind, recordETag, opID, lifetimePending, retireNormal)
	return oneRow(res, err, "pending normal record_retirements", opID)
}

// MarkRetirementRestorable flags a normal retirement as restorable. It
// judges the kind only, not the state: a restore later requires normal,
// committed and restorable together. Idempotent; any other kind or a
// missing row is an error.
func (s *Store) MarkRetirementRestorable(opID string) error {
	res, err := s.db.Exec(`UPDATE record_retirements SET restorable = 1 WHERE op_id = ? AND kind = ?`, opID, retireNormal)
	return oneRow(res, err, "normal record_retirements", opID)
}

// NewestRetirement is the latest retirement row of host: highest
// incarnation, then newest created_at, then last inserted. nil for none.
func (s *Store) NewestRetirement(host string) (*RetirementEvidence, error) {
	var e RetirementEvidence
	var inc int64
	err := s.db.QueryRow(`SELECT op_id, kind, account, app, host, incarnation, record_etag, slot_etag, slot_intent, cancels, state, record_body, restorable
FROM record_retirements WHERE host = ? ORDER BY incarnation DESC, created_at DESC, rowid DESC LIMIT 1`, host).
		Scan(&e.OpID, &e.Kind, &e.Account, &e.App, &e.Host, &inc, &e.RecordETag, &e.SlotETag, &e.SlotIntent, &e.Cancels, &e.State, &e.RecordBody, &e.Restorable)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if e.Incarnation, err = storedIncarnation(inc); err != nil {
		return nil, err
	}
	return &e, nil
}

// RetirementBody is the record body retirement opID kept. A missing row, or
// one that kept no body, is an error.
func (s *Store) RetirementBody(ctx context.Context, opID string) ([]byte, error) {
	var body []byte
	if err := s.db.QueryRowContext(ctx, `SELECT record_body FROM record_retirements WHERE op_id = ?`, opID).Scan(&body); err != nil {
		return nil, fmt.Errorf("read retirement %s: %w", opID, err)
	}
	if len(body) == 0 {
		return nil, fmt.Errorf("retirement %s kept no body", opID)
	}
	return body, nil
}

// HostLineage lists every non-void allocation of host, lowest incarnation
// first.
func (s *Store) HostLineage(host string) ([]Allocation, error) {
	return s.allocationsOrdered(`incarnation, rowid`, `host = ? AND state <> ?`, host, lifetimeVoid)
}

func (s *Store) SetRetirementState(opID, state string) error {
	return s.setState("record_retirements", opID, state)
}

func (s *Store) pendingRetirements(order string) ([]Retirement, error) {
	rows, err := s.db.Query(`SELECT op_id, kind, account, app, host, incarnation, record_etag, slot_etag, slot_intent, cancels, state, record_body
FROM record_retirements WHERE state = ? ORDER BY `+order, lifetimePending)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Retirement
	for rows.Next() {
		var r Retirement
		var inc int64
		if err := rows.Scan(&r.OpID, &r.Kind, &r.Account, &r.App, &r.Host, &inc, &r.RecordETag, &r.SlotETag, &r.SlotIntent, &r.Cancels, &r.State, &r.RecordBody); err != nil {
			return nil, err
		}
		if r.Incarnation, err = storedIncarnation(inc); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PendingRetirements lists the retirements still pending, oldest first.
func (s *Store) PendingRetirements() ([]Retirement, error) {
	return s.pendingRetirements(`rowid`)
}

// PendingRetirementsCancellingFirst is the recovery order: retirements that
// cancel an allocation come before the rest, each group oldest first.
func (s *Store) PendingRetirementsCancellingFirst() ([]Retirement, error) {
	return s.pendingRetirements(`(cancels = '') , rowid`)
}

func (s *Store) BeginMigration(m Migration) error {
	_, err := s.db.Exec(`INSERT INTO record_migrations
  (op_id, account, app, host, expect_etag, marked_etag, state, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		m.OpID, m.Account, m.App, m.Host, m.ExpectETag, m.MarkedETag, lifetimePending, time.Now().Unix())
	return err
}

func (s *Store) SetMigrationMarkedETag(opID, etag string) error {
	res, err := s.db.Exec(`UPDATE record_migrations SET marked_etag = ? WHERE op_id = ?`, etag, opID)
	return oneRow(res, err, "record_migrations", opID)
}

func (s *Store) SetMigrationState(opID, state string) error {
	return s.setState("record_migrations", opID, state)
}

// PendingMigrations lists the migrations still pending, oldest first.
func (s *Store) PendingMigrations() ([]Migration, error) {
	rows, err := s.db.Query(`SELECT op_id, account, app, host, expect_etag, marked_etag, state
FROM record_migrations WHERE state = ? ORDER BY rowid`, lifetimePending)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Migration
	for rows.Next() {
		var m Migration
		if err := rows.Scan(&m.OpID, &m.Account, &m.App, &m.Host, &m.ExpectETag, &m.MarkedETag, &m.State); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// PendingForHost counts the pending allocations, retirements and migrations
// of host, leaving out the operation exceptOpID.
func (s *Store) PendingForHost(host, exceptOpID string) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT
  (SELECT count(*) FROM host_allocations WHERE host = ?1 AND state = ?3 AND op_id <> ?2) +
  (SELECT count(*) FROM record_retirements WHERE host = ?1 AND state = ?3 AND op_id <> ?2) +
  (SELECT count(*) FROM record_migrations WHERE host = ?1 AND state = ?3 AND op_id <> ?2)`,
		host, exceptOpID, lifetimePending).Scan(&n)
	return n, err
}

// ---- the apps row lifetime ---------------------------------------------------

// mintLifetime is a fresh random app lifetime id: 16 hex digits.
func mintLifetime() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// appExecer is what insertAppRow needs; a Store handle and a transaction both
// have it.
type appExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// newAppRow is the data of one new apps row.
type newAppRow struct {
	DemoClaimOp  string
	AccountID    int64
	App          string
	CreatedBy    string
	CreatedAt    int64
	Region       string
	RegionSource string
	ExpiresAt    int64
	// UnclaimedEverywhere inserts only when no account holds the app name at
	// all (the ops backfill's rule).
	UnclaimedEverywhere bool
	// LinkID marks the row a linked app (linked deployments spec §6.0): a
	// publication of the link with this ID, served from its home
	// deployment. "" for every other app.
	LinkID string
	// HAPool is the HA pool an app created with "ha" is born into (G6
	// pool path). "" for every other app.
	HAPool string
}

// insertAppRow is the one place an apps row is inserted, so every row gets a
// lifetime id: equal values mean the same app lifetime, and a purge followed
// by a recreate mints a new one. It reports whether a row was inserted; a
// name the account already holds is not an error. TestEveryAppInsertMintsALifetime
// keeps every other apps insert out of this package.
func insertAppRow(ex appExecer, r newAppRow) (bool, error) {
	id, err := mintLifetime()
	if err != nil {
		return false, err
	}
	unclaimed := 0
	if r.UnclaimedEverywhere {
		unclaimed = 1
	}
	res, err := ex.Exec(`INSERT INTO apps (app, account_id, created_by, created_at, region, region_source, expires_at, lifetime, demo_claim_op, linked_link_id, ha_pool)
SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?
WHERE ? = 0 OR NOT EXISTS (SELECT 1 FROM apps WHERE app = ?)
ON CONFLICT(account_id, app) DO NOTHING`,
		r.App, r.AccountID, r.CreatedBy, r.CreatedAt, r.Region, r.RegionSource, r.ExpiresAt, id, r.DemoClaimOp, r.LinkID, r.HAPool, unclaimed, r.App)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// backfillAppLifetimes mints a lifetime for every row still without one, at
// store open. A row that has one is never rewritten.
func (s *Store) backfillAppLifetimes() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT account_id, app FROM apps WHERE lifetime = ''`)
	if err != nil {
		return err
	}
	type key struct {
		account int64
		app     string
	}
	var empty []key
	for rows.Next() {
		var k key
		if err := rows.Scan(&k.account, &k.app); err != nil {
			rows.Close()
			return err
		}
		empty = append(empty, k)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, k := range empty {
		id, err := mintLifetime()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE apps SET lifetime = ? WHERE account_id = ? AND app = ? AND lifetime = ''`, id, k.account, k.app); err != nil {
			return err
		}
	}
	return tx.Commit()
}
