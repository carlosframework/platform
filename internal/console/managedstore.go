package console

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/fleetstore"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/registry"
)

type managedOp struct {
	ID, RequestID, Account, Fleet, Kind, State, CreatedBy, Error, Region, Size string
	Requested                                                                  int
	PreparationStartedAt, CreatedAt, UpdatedAt                                 time.Time
}
type managedBox struct {
	// Keep the exact SQL bytes: re-encoding an older envelope adds fields
	// that were absent when it was written and cannot identify its revision.
	EnrolUsedAt             time.Time `json:"-"`
	storedLaunch            string
	RecoveryReason          string `json:"recovery_reason"`
	TokenRevoked            bool   `json:"token_revoked"`
	TerminationConfirmed    bool   `json:"termination_confirmed"`
	TerminateAttemptCloudID string `json:"terminate_attempt_cloud_id"`

	Fleet, Label, OpID, Account, Region, Size, ClientToken, CloudID, State, LastError, EnrolHash, ObservedVersion string
	Launch                                                                                                        compute.LaunchSpec
	Checks                                                                                                        map[string]managedCheck
	EnrolExpires, CreatedAt, UpdatedAt                                                                            time.Time
	ReadyAt                                                                                                       time.Time `json:"ready_at"`
	DrainClearCompleted                                                                                           bool      `json:"drain_clear_completed"`
	LaunchStartedAt                                                                                               time.Time `json:"launch_started_at"`
	TerminateAttemptedAt                                                                                          time.Time `json:"terminate_attempted_at"`
	TerminateSentAt                                                                                               time.Time `json:"terminate_sent_at"`
	NextCleanupAt                                                                                                 time.Time `json:"next_cleanup_at"`
	LastHeartbeatAt                                                                                               time.Time `json:"last_heartbeat_at"`
	ReadinessCheckedAt                                                                                            time.Time `json:"readiness_checked_at"`
	EnrolDrainStart                                                                                               int64     `json:"enrol_drain_start"`
	ConfigGeneration                                                                                              uint64    `json:"config_generation"`
	Storage                                                                                                       fleetstore.FleetStorage
	// Boot is frozen in the reserved-to-launching commit and never changes:
	// every launch retry renders the same user data from it.
	Boot managedboot.Frozen `json:"boot"`
	// BootDiagnosed records, before the call, the one console-output read a
	// box that missed its readiness deadline gets; BootBreadcrumbs holds the
	// sanitized breadcrumb codes that read returned (newline-separated,
	// fixed codes only). Both are set once.
	// BootRead is set with them when the read itself succeeded, so show can
	// tell "no progress" from "could not be read".
	BootDiagnosed   bool   `json:"boot_diagnosed,omitempty"`
	BootRead        bool   `json:"boot_read,omitempty"`
	BootBreadcrumbs string `json:"boot_breadcrumbs,omitempty"`
	// Removal is the box's removal stamp and Lost its loss stamp (managed
	// fleets 2c-lite, managedremove.go). Pointers, so a row without one
	// keeps its exact bytes and SQL can test for the key.
	Removal *managedRemoval `json:"removal,omitempty"`
	Lost    *managedLost    `json:"lost,omitempty"`
	// LaunchReason is the fixed provider-neutral reason a first dispatch
	// was rejected (compute.LaunchRejectionReason); set only with that
	// terminated state, never provider text.
	LaunchReason compute.LaunchReason `json:"launch_reason,omitempty"`
}

type managedRequest struct {
	RequestID, Account, Fleet, Kind, Region, Size, CreatedBy string
	Boxes                                                    int
	// Places is what the account paid for, read for this request (nil where
	// a box needs no place). It is no part of the payload: a replay with
	// other places is still the same request.
	Places *boxPlaces `json:"-"`
}

// COPY: store refusal messages await controller copy review.
const msgManagedAccountDeleted = "this account has been deleted"
const msgManagedAccountUnreadable = "could not check this account. nothing changed. try again in a minute"
const msgManagedAliasLimit = "this operation has too many request IDs. retry with a request ID you already sent"

type managedStoreError struct {
	Status       int
	OpID, Reason string
	// Code names a refusal a client can act on.
	Code string
}

func (e *managedStoreError) Error() string { return e.Reason }
func managedRefusal(status int, reason, op string) error {
	return &managedStoreError{Status: status, OpID: op, Reason: reason}
}

// managedAliasLimit bounds the request IDs one operation accepts, including
// the request that opened it.
const managedAliasLimit = 64

var managedRequestID = regexp.MustCompile(`^[A-Za-z0-9_-]{22,64}$`)
var managedHashRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

func deriveManagedEnrolToken(key []byte, token string) (string, string) {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("managed-enrol/" + token))
	plain := hex.EncodeToString(mac.Sum(nil))
	hash := sha256.Sum256([]byte(plain))
	return plain, hex.EncodeToString(hash[:])
}

func (s *Store) migrateManaged() error {
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS managed_ops (id TEXT PRIMARY KEY, request_id TEXT NOT NULL, account TEXT NOT NULL, fleet TEXT NOT NULL, kind TEXT NOT NULL, state TEXT NOT NULL CHECK(state IN ('open','done','failed')), requested INTEGER NOT NULL, region TEXT NOT NULL, size TEXT NOT NULL, created_by TEXT NOT NULL, error TEXT NOT NULL, preparation_started_at TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL, UNIQUE(account,request_id))`,
		`CREATE UNIQUE INDEX IF NOT EXISTS managed_open_fleet ON managed_ops(fleet) WHERE state='open'`,
		`CREATE TABLE IF NOT EXISTS managed_request_aliases (account TEXT NOT NULL, request_id TEXT NOT NULL, op_id TEXT NOT NULL, payload BLOB NOT NULL, UNIQUE(account,request_id))`,
		`CREATE INDEX IF NOT EXISTS managed_request_aliases_op ON managed_request_aliases(op_id)`,
		`CREATE TABLE IF NOT EXISTS managed_boxes (fleet TEXT NOT NULL, label TEXT NOT NULL, op_id TEXT NOT NULL, account TEXT NOT NULL, state TEXT NOT NULL CHECK(state IN ('reserved','launching','booting','enrolled','publishing','ready','failed','terminating','terminated')), client_token TEXT NOT NULL UNIQUE, cloud_id TEXT NOT NULL, launch BLOB NOT NULL, PRIMARY KEY(fleet,label))`,
		`CREATE TABLE IF NOT EXISTS managed_fleet_storage (fleet TEXT PRIMARY KEY, account TEXT NOT NULL, bucket TEXT NOT NULL, region TEXT NOT NULL, prepared INTEGER NOT NULL DEFAULT 0, credential_id TEXT NOT NULL DEFAULT '', credential_sealed BLOB, delivered_key_id TEXT NOT NULL DEFAULT '')`,
		// Every key ID ever delivered to a box. Rows are never removed: a
		// box may still hold any of them.
		`CREATE TABLE IF NOT EXISTS managed_fleet_delivered_keys (fleet TEXT NOT NULL, account TEXT NOT NULL, key_id TEXT NOT NULL, UNIQUE(fleet,account,key_id))`,
		// The orphan sweep's last start (managed fleets 2c-lite branch
		// review r1), unix nanoseconds: the worker schedules its first sweep
		// from it. Sweep bookkeeping only; no box, fleet or app.
		`CREATE TABLE IF NOT EXISTS managed_sweep_state (id INTEGER PRIMARY KEY CHECK(id = 1), last_run INTEGER NOT NULL DEFAULT 0)`,
		`INSERT INTO managed_sweep_state(id) VALUES(1) ON CONFLICT(id) DO NOTHING`,
	} {
		if _, e := s.db.Exec(q); e != nil {
			return e
		}
	}
	for _, q := range []string{
		`ALTER TABLE managed_boxes ADD COLUMN enrol_used_at INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE managed_fleet_storage ADD COLUMN credential_state TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE managed_fleet_storage ADD COLUMN credential_reason TEXT NOT NULL DEFAULT ''`,
		// The fleet-removal gate (managed fleets 2c-lite Task 6): set by
		// carlos fleets remove before it reads placed apps, refused by every
		// placement write in its own UPDATE, cleared by the worker with the
		// fleet's last live box.
		`ALTER TABLE managed_fleet_storage ADD COLUMN removing INTEGER NOT NULL DEFAULT 0`,
		// The gate's accepted state (branch review r2, Paul 2026-11-30): set
		// by carlos fleets remove before it touches any box, cleared only
		// with the gate by the write that terminates the fleet's last live
		// box. A gate not accepted is provisional: a refusing request
		// clears it.
		`ALTER TABLE managed_fleet_storage ADD COLUMN removal_accepted INTEGER NOT NULL DEFAULT 0`,
	} {
		if _, e := s.db.Exec(q); e != nil && !strings.Contains(e.Error(), "duplicate column name") {
			return e
		}
	}
	// A database written before the set kept only the last delivered ID.
	if _, e := s.db.Exec(`INSERT OR IGNORE INTO managed_fleet_delivered_keys(fleet,account,key_id) SELECT fleet,account,delivered_key_id FROM managed_fleet_storage WHERE delivered_key_id!=''`); e != nil {
		return e
	}
	_, e := s.db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS managed_enrol_hash ON managed_boxes(json_extract(CAST(launch AS TEXT),'$.EnrolHash')) WHERE json_extract(CAST(launch AS TEXT),'$.EnrolHash') != ''`)
	return e
}

// managedObligationsSQL names the fleets that keep an account from being
// deleted: one with a box not terminated, or with an operation still open,
// which may launch one. It takes the account id twice.
const managedObligationsSQL = `SELECT b.fleet FROM managed_boxes b JOIN accounts a ON a.sqid = b.account WHERE a.id = ? AND b.state != 'terminated'
 UNION SELECT o.fleet FROM managed_ops o JOIN accounts a ON a.sqid = o.account WHERE a.id = ? AND o.state = 'open'`

// managedAccountDeleted reports whether this console has marked the account
// deleted.
func (s *Store) managedAccountDeleted(ctx context.Context, account string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM accounts WHERE sqid=? AND deleted_at!=0`, account).Scan(&n)
	return n > 0, err
}

// ManagedFleetObligations lists, sorted, the managed fleets of an account
// that still have a box or an operation under way.
func (s *Store) ManagedFleetObligations(ctx context.Context, accountID int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, managedObligationsSQL+` ORDER BY 1`, accountID, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var f string
		if err := rows.Scan(&f); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// The console database has one connection; BEGIN IMMEDIATE makes quota
// counting and insertion one write transaction across all process handles.
// A claim-bound store is refused rather than bypassing its SQL gate.
func (s *Store) managedTransaction(ctx context.Context, fn func(*sql.Conn) error) error {
	pool, ok := s.db.(*sql.DB)
	if !ok {
		return ErrClaimSQLScope
	}
	conn, e := pool.Conn(ctx)
	if e != nil {
		return e
	}
	defer conn.Close()
	if _, e = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); e != nil {
		return e
	}
	defer conn.ExecContext(context.Background(), "ROLLBACK")
	if e = fn(conn); e != nil {
		return e
	}
	_, e = conn.ExecContext(ctx, "COMMIT")
	return e
}

const managedOpCols = `id,request_id,account,fleet,kind,state,requested,region,size,created_by,error,preparation_started_at,created_at,updated_at`

type managedScanner interface{ Scan(...any) error }

func scanManagedOp(row managedScanner) (managedOp, error) {
	var o managedOp
	var prep, created, updated string
	e := row.Scan(&o.ID, &o.RequestID, &o.Account, &o.Fleet, &o.Kind, &o.State, &o.Requested, &o.Region, &o.Size, &o.CreatedBy, &o.Error, &prep, &created, &updated)
	if e != nil {
		return o, e
	}
	for _, x := range []struct {
		s string
		p *time.Time
	}{{prep, &o.PreparationStartedAt}, {created, &o.CreatedAt}, {updated, &o.UpdatedAt}} {
		*x.p, e = time.Parse(time.RFC3339Nano, x.s)
		if e != nil {
			return o, e
		}
	}
	return o, nil
}
func managedStamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
func managedPayload(r managedRequest) []byte {
	r.RequestID = ""
	r.CreatedBy = ""
	b, _ := json.Marshal(r)
	return b
}
func managedMatches(o managedOp, r managedRequest) bool {
	return o.Account == r.Account && o.Fleet == r.Fleet && o.Kind == r.Kind && o.Requested == r.Boxes && o.Region == r.Region && o.Size == r.Size
}
func managedLoadBoxes(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, where string, args ...any) ([]managedBox, error) {
	rows, e := q.QueryContext(ctx, `SELECT launch,enrol_used_at FROM managed_boxes `+where+` ORDER BY fleet,length(label),label`, args...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var out []managedBox
	for rows.Next() {
		var data []byte
		var b managedBox
		var used int64
		if e = rows.Scan(&data, &used); e != nil {
			return nil, e
		}
		if e = json.Unmarshal(data, &b); e != nil {
			return nil, e
		}
		if used != 0 {
			b.EnrolUsedAt = time.Unix(0, used).UTC()
		}
		b.storedLaunch = string(data)
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) ReserveManaged(ctx context.Context, r managedRequest, snap managedConfigSnapshot, deployment string, now time.Time, enrolHash func(string) (string, error)) (op managedOp, boxes []managedBox, existing bool, err error) {
	if !managedRequestID.MatchString(r.RequestID) || r.Boxes <= 0 || r.Account == "" || !registry.ValidTunnelName(r.Fleet) || (r.Kind != "create" && r.Kind != "add") || r.Region == "" || r.Size == "" {
		return op, nil, false, managedRefusal(400, "invalid managed fleet request", "")
	}
	// Stored request IDs replay before the registry read and every gate.
	if op, boxes, existing, err = s.lookupManagedRequest(ctx, r); err != nil || existing {
		if err != nil {
			return managedOp{}, nil, false, err
		}
		return op, boxes, true, nil
	}
	if !snap.allowsAccount(r.Account) {
		return managedOp{}, nil, false, managedRefusal(403, managedAccountDenied, "")
	}
	reg, err := s.managedRegistrySnapshot(ctx, r.Fleet, r.Account)
	if errors.Is(err, errManagedRegistryOwner) {
		return managedOp{}, nil, false, managedRefusal(409, "fleet name is unavailable", "")
	}
	if err != nil {
		return managedOp{}, nil, false, err
	}
	err = s.managedTransaction(ctx, func(c *sql.Conn) error {
		var e error
		// A racing request may have opened or joined an operation since the
		// lookup; resolve again inside the write transaction.
		op, boxes, existing, e = managedResolveRequest(ctx, c, r)
		if e != nil || existing {
			return e
		}
		var owner string
		e = c.QueryRowContext(ctx, `SELECT account FROM managed_ops WHERE fleet=? LIMIT 1`, r.Fleet).Scan(&owner)
		if e != nil && e != sql.ErrNoRows {
			return e
		}
		if e == nil && owner != r.Account {
			return managedRefusal(409, "fleet name is unavailable", "")
		}
		labels := append([]string(nil), reg.Labels...)
		var retained int
		if e = c.QueryRowContext(ctx, `SELECT count(*) FROM managed_boxes WHERE fleet=?`, r.Fleet).Scan(&retained); e != nil {
			return e
		}
		if r.Kind == "create" && (retained > 0 || len(labels) > 0) {
			return managedRefusal(409, "fleet already has boxes", "")
		}
		if _, e = resolveManagedConfig(snap, r.Region, r.Size, 1); e != nil {
			return e
		}
		if deployment == "" || enrolHash == nil {
			return errors.New("managed reservation needs deployment and enrolment key")
		}
		// Asked once: from here the operation holds its places, and
		// allocating its boxes later doesn't ask again.
		if e = r.Places.refuse(ctx, c, r.Account, r.Size, r.Boxes); e != nil {
			return e
		}
		id := make([]byte, 16)
		if _, e = rand.Read(id); e != nil {
			return e
		}
		op = managedOp{ID: hex.EncodeToString(id), RequestID: r.RequestID, Account: r.Account, Fleet: r.Fleet, Kind: r.Kind, State: "open", Requested: r.Boxes, Region: r.Region, Size: r.Size, CreatedBy: r.CreatedBy, CreatedAt: now, UpdatedAt: now, PreparationStartedAt: now}
		_, e = c.ExecContext(ctx, `INSERT INTO managed_ops (`+managedOpCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, op.ID, op.RequestID, op.Account, op.Fleet, op.Kind, op.State, op.Requested, op.Region, op.Size, op.CreatedBy, op.Error, managedStamp(op.PreparationStartedAt), managedStamp(now), managedStamp(now))
		if e != nil {
			return e
		}
		if e = managedAlias(ctx, c, r, op.ID); e != nil {
			return e
		}
		if r.Kind == "add" {
			var prepared bool
			e = c.QueryRowContext(ctx, `SELECT prepared FROM managed_fleet_storage WHERE fleet=? AND account=?`, r.Fleet, r.Account).Scan(&prepared)
			if e != nil && e != sql.ErrNoRows {
				return e
			}
			if !prepared {
				return nil
			}
		}
		boxes, e = managedAllocate(ctx, c, op, snap, deployment, now, enrolHash, labels)
		return e
	})
	if err != nil {
		return managedOp{}, nil, false, err
	}
	return
}

// managedAlias stores a new request ID for an operation inside the caller's
// BEGIN IMMEDIATE transaction, so concurrent joins count the same rows. A
// database already past the limit keeps its rows and admits no more.
func managedAlias(ctx context.Context, c *sql.Conn, r managedRequest, id string) error {
	var n int
	if e := c.QueryRowContext(ctx, `SELECT count(*) FROM managed_request_aliases WHERE op_id=?`, id).Scan(&n); e != nil {
		return e
	}
	if n >= managedAliasLimit {
		return managedRefusal(429, msgManagedAliasLimit, "")
	}
	_, e := c.ExecContext(ctx, `INSERT INTO managed_request_aliases(account,request_id,op_id,payload) VALUES (?,?,?,?)`, r.Account, r.RequestID, id, managedPayload(r))
	return e
}
func managedAllocate(ctx context.Context, c *sql.Conn, op managedOp, snap managedConfigSnapshot, deployment string, now time.Time, enrolHash func(string) (string, error), labels []string) ([]managedBox, error) {
	var total, owned int
	// Also covers an add that had to prepare storage before allocation.
	if !snap.allowsAccount(op.Account) {
		return nil, managedRefusal(403, managedAccountDenied, "")
	}
	// A box whose loss is confirmed no longer counts: its machine is
	// proven gone, so a fleet with no surviving box can add one at its
	// limit (managed fleets 2c-lite Task 7). An unconfirmed one still does.
	if e := c.QueryRowContext(ctx, `SELECT count(*),count(CASE WHEN account=? THEN 1 END) FROM managed_boxes WHERE state!='terminated' AND json_extract(launch,'$.lost.confirmed_at') IS NULL`, op.Account).Scan(&total, &owned); e != nil {
		return nil, e
	}
	limit := snap.Config.AccountLimit
	if limit == 0 {
		limit = snap.Config.Ceiling
	}
	if op.Requested <= 0 || total > snap.Config.Ceiling || op.Requested > snap.Config.Ceiling-total || owned > limit || op.Requested > limit-owned {
		return nil, managedRefusal(409, "managed fleet box limit exceeded", "")
	}
	// No box is added to a fleet being removed (C53), in the caller's
	// transaction, so the door's gate and this read are ordered.
	var removing bool
	if e := c.QueryRowContext(ctx, `SELECT removing FROM managed_fleet_storage WHERE fleet=?`, op.Fleet).Scan(&removing); e != nil && e != sql.ErrNoRows {
		return nil, e
	}
	if removing {
		return nil, managedRefusal(409, fmt.Sprintf(msgManagedFleetRemoving, op.Fleet, op.Fleet), "")
	}
	old, e := managedLoadBoxes(ctx, c, `WHERE fleet=?`, op.Fleet)
	if e != nil {
		return nil, e
	}
	for _, b := range old {
		labels = append(labels, b.Label)
	}
	highest := 0
	for _, label := range labels {
		if strings.HasPrefix(label, "box-") {
			n, e := strconv.Atoi(strings.TrimPrefix(label, "box-"))
			if e == nil && n > highest {
				highest = n
			}
		}
	}
	if highest > int(^uint(0)>>1)-op.Requested {
		return nil, errors.New("managed box label overflow")
	}
	var storage fleetstore.FleetStorage
	e = c.QueryRowContext(ctx, `SELECT bucket,region FROM managed_fleet_storage WHERE fleet=? AND account=? AND prepared=1`, op.Fleet, op.Account).Scan(&storage.Bucket, &storage.Region)
	if e != nil && e != sql.ErrNoRows {
		return nil, e
	}
	var out []managedBox
	for n := 1; n <= op.Requested; n++ {
		number := highest + n
		resolved, e := resolveManagedConfig(snap, op.Region, op.Size, number)
		if e != nil {
			return nil, e
		}
		label := fmt.Sprintf("box-%d", number)
		digest := sha256.Sum256([]byte(op.ID + "/" + label))
		token := hex.EncodeToString(digest[:])[:32]
		hash, e := enrolHash(token)
		if e != nil {
			return nil, e
		}
		if !managedHashRE.MatchString(hash) {
			return nil, errors.New("invalid enrolment hash")
		}
		launch := resolved.Launch
		launch.Identity = compute.Identity{Deployment: deployment, Fleet: op.Fleet, Label: label, Operation: op.ID}
		launch.ClientToken = token
		b := managedBox{Fleet: op.Fleet, Label: label, OpID: op.ID, Account: op.Account, Region: op.Region, Size: op.Size, ClientToken: token, State: "reserved", EnrolHash: hash, Launch: launch, ConfigGeneration: snap.Generation, Storage: storage, CreatedAt: now, UpdatedAt: now, Checks: map[string]managedCheck{}}
		data, e := json.Marshal(b)
		if e != nil {
			return nil, e
		}
		if _, e = c.ExecContext(ctx, `INSERT INTO managed_boxes(fleet,label,op_id,account,state,client_token,cloud_id,launch) VALUES (?,?,?,?,?,?,?,?)`, b.Fleet, b.Label, b.OpID, b.Account, b.State, b.ClientToken, b.CloudID, data); e != nil {
			return nil, e
		}
		b.storedLaunch = string(data)
		out = append(out, b)
	}
	return out, nil
}

func (s *Store) ManagedWork(ctx context.Context) ([]managedOp, []managedBox, error) {
	// A ready box with a loss stamp is work whatever its removal, except
	// one whose machine was not found: it waits for an operator.
	return s.managedRead(ctx, `WHERE state='open'`, nil, `WHERE state NOT IN ('ready','terminated') OR (state='ready' AND json_extract(launch,'$.drain_clear_completed') IS NOT 1) OR (state='ready' AND json_extract(launch,'$.removal') IS NOT NULL AND json_extract(launch,'$.removal.stopped') IS NULL) OR (state='ready' AND json_extract(launch,'$.lost') IS NOT NULL AND (json_extract(launch,'$.lost.evidence') IS NOT 'not_found' OR json_extract(launch,'$.lost.confirmed_at') IS NOT NULL))`, nil)
}
func (s *Store) ManagedFleet(ctx context.Context, account, fleet string) ([]managedOp, []managedBox, error) {
	return s.managedRead(ctx, `WHERE account=? AND fleet=?`, []any{account, fleet}, `WHERE account=? AND fleet=?`, []any{account, fleet})
}
func (s *Store) managedRead(ctx context.Context, where string, args []any, boxWhere string, boxArgs []any) (ops []managedOp, boxes []managedBox, err error) {
	err = s.managedTransaction(ctx, func(c *sql.Conn) error {
		rows, e := c.QueryContext(ctx, `SELECT `+managedOpCols+` FROM managed_ops `+where+` ORDER BY created_at,id`, args...)
		if e != nil {
			return e
		}
		for rows.Next() {
			op, e := scanManagedOp(rows)
			if e != nil {
				rows.Close()
				return e
			}
			ops = append(ops, op)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return e
		}
		boxes, e = managedLoadBoxes(ctx, c, boxWhere, boxArgs...)
		return e
	})
	return
}

// AdvanceManagedBox consumes a loaded or newly reserved snapshot. Reload the
// box after a successful update before advancing it again.
func (s *Store) AdvanceManagedBox(ctx context.Context, before, after managedBox) (bool, error) {
	if before.Fleet != after.Fleet || before.Label != after.Label || before.OpID != after.OpID || before.Account != after.Account || before.ClientToken != after.ClientToken || before.EnrolHash != after.EnrolHash || before.Region != after.Region || before.Size != after.Size || before.ConfigGeneration != after.ConfigGeneration || !reflect.DeepEqual(before.Launch, after.Launch) || after.Launch.UserData != "" || !before.CreatedAt.Equal(after.CreatedAt) {
		return false, errors.New("managed launch identity is immutable")
	}
	if !before.EnrolUsedAt.IsZero() && !before.EnrolUsedAt.Equal(after.EnrolUsedAt) {
		return false, errors.New("managed enrolment claim is immutable")
	}
	if before.EnrolDrainStart != 0 && before.EnrolDrainStart != after.EnrolDrainStart {
		return false, errors.New("managed enrolment drain is immutable")
	}
	// Boot is set once, together with the first launch time, and is then
	// immutable; a box that launched without it never gains one.
	if !before.Boot.IsZero() && before.Boot != after.Boot {
		return false, errors.New("managed boot inputs are immutable")
	}
	if before.Boot.IsZero() && !after.Boot.IsZero() && (!before.LaunchStartedAt.IsZero() || after.LaunchStartedAt.IsZero() || after.Boot.Validate() != nil) {
		return false, errors.New("managed boot inputs are frozen only at launch")
	}
	if before.BootDiagnosed && !after.BootDiagnosed || before.BootRead && (!after.BootRead || before.BootBreadcrumbs != after.BootBreadcrumbs) || (after.BootRead || after.BootBreadcrumbs != "") && !after.BootDiagnosed || after.BootBreadcrumbs != "" && !after.BootRead {
		return false, errors.New("managed boot diagnostics are recorded once")
	}
	if before.CloudID != "" && before.CloudID != after.CloudID {
		return false, errors.New("managed cloud identity is immutable")
	}
	if !before.EnrolExpires.IsZero() && !before.EnrolExpires.Equal(after.EnrolExpires) {
		return false, errors.New("managed enrolment expiry is immutable")
	}
	if (!before.ReadyAt.IsZero() && !before.ReadyAt.Equal(after.ReadyAt)) || (!before.LaunchStartedAt.IsZero() && !before.LaunchStartedAt.Equal(after.LaunchStartedAt)) {
		return false, errors.New("managed launch and readiness times are immutable")
	}
	if (after.State == "publishing" || after.State == "ready") && after.ReadyAt.IsZero() {
		return false, errors.New("managed publication requires ready time")
	}
	if (!after.TerminateAttemptedAt.IsZero() || !after.TerminateSentAt.IsZero()) && after.CloudID == "" {
		return false, errors.New("managed termination requires cloud identity")
	}
	if e := managedRemovalGuard(before, after, managedCASClock(ctx)); e != nil {
		return false, e
	}
	if e := managedLostGuard(before, after); e != nil {
		return false, e
	}
	resolvedPublication := before.State == "publishing" && before.LastError == "uncertain" && (after.State == "ready" || after.State == "failed")
	if before.LastError != "" && !resolvedPublication {
		after.LastError = before.LastError
	}
	data, e := json.Marshal(after)
	if e != nil {
		return false, e
	}
	const update = `UPDATE managed_boxes SET state=?,cloud_id=?,launch=?,enrol_used_at=? WHERE fleet=? AND label=? AND op_id=? AND state=? AND client_token=? AND cloud_id=? AND launch=? AND enrol_used_at=?`
	args := []any{after.State, after.CloudID, data, managedUsedStamp(after.EnrolUsedAt), before.Fleet, before.Label, before.OpID, before.State, before.ClientToken, before.CloudID, []byte(before.storedLaunch), managedUsedStamp(before.EnrolUsedAt)}
	if after.State != "terminated" || before.State == "terminated" {
		result, e := s.db.ExecContext(ctx, update, args...)
		if e != nil {
			return false, e
		}
		n, e := result.RowsAffected()
		return n == 1, e
	}
	// The write that terminates a box also clears its fleet's removal gate
	// when no other box of the fleet is live, in one transaction: a crash
	// between two writes would leave placement refused for good.
	var ok bool
	e = s.managedTransaction(ctx, func(c *sql.Conn) error {
		result, e := c.ExecContext(ctx, update, args...)
		if e != nil {
			return e
		}
		if n, e := result.RowsAffected(); e != nil || n != 1 {
			return e
		}
		if managedGateClearHook != nil {
			if e = managedGateClearHook(); e != nil {
				return e
			}
		}
		if _, e = c.ExecContext(ctx, `UPDATE managed_fleet_storage SET removing=0,removal_accepted=0 WHERE fleet=? AND removing=1 AND NOT EXISTS (SELECT 1 FROM managed_boxes WHERE fleet=? AND state!='terminated')`, before.Fleet, before.Fleet); e != nil {
			return e
		}
		ok = true
		return nil
	})
	return ok && e == nil, e
}

// managedGateClearHook runs inside a terminating write's transaction,
// between the box's write and the gate clear; an error rolls both back.
// Test-only (TestManagedFleetRemoveGateClearAtomic); nil in production.
var managedGateClearHook func() error

// errManagedFleetRemoving answers a placement write refused because its
// target fleet is being removed.
var errManagedFleetRemoving = errors.New("managed fleet is being removed")

// SetManagedFleetRemoving sets (on) or clears fleet's removal gate in one
// CAS; changed reports whether this call flipped it. A gate it sets is
// provisional (not accepted). Production only sets it; the clears are
// ClearProvisionalManagedFleetRemoval and the last box's terminating write.
func (s *Store) SetManagedFleetRemoving(ctx context.Context, fleet string, on bool) (changed bool, err error) {
	result, err := s.db.ExecContext(ctx, `UPDATE managed_fleet_storage SET removing=?,removal_accepted=0 WHERE fleet=? AND removing=?`, on, fleet, !on)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

// AcceptManagedFleetRemoval records that fleet's removal was accepted: the
// set gate becomes one that only the last box's terminating write clears.
// It fails unless the gate is set.
func (s *Store) AcceptManagedFleetRemoval(ctx context.Context, fleet string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE managed_fleet_storage SET removal_accepted=1 WHERE fleet=? AND removing=1`, fleet)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.Join(errors.New("managed fleet removal: the gate is not set"), err)
	}
	return nil
}

// ClearProvisionalManagedFleetRemoval clears fleet's gate only while it
// is provisional (set, never accepted), in one CAS that reads nothing
// first; an accepted gate is left as it is.
func (s *Store) ClearProvisionalManagedFleetRemoval(ctx context.Context, fleet string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE managed_fleet_storage SET removing=0 WHERE fleet=? AND removing=1 AND removal_accepted=0`, fleet)
	return err
}

// ManagedFleetRemovalAccepted reads whether fleet's gate is accepted.
func (s *Store) ManagedFleetRemovalAccepted(ctx context.Context, fleet string) (bool, error) {
	var on bool
	err := s.db.QueryRowContext(ctx, `SELECT removal_accepted FROM managed_fleet_storage WHERE fleet=?`, fleet).Scan(&on)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return on, err
}

// ManagedOrphanSweepLastRun is the orphan sweep's last recorded start;
// zero when it never ran.
func (s *Store) ManagedOrphanSweepLastRun(ctx context.Context) (time.Time, error) {
	var ns int64
	err := s.db.QueryRowContext(ctx, `SELECT last_run FROM managed_sweep_state WHERE id=1`).Scan(&ns)
	if errors.Is(err, sql.ErrNoRows) || err == nil && ns == 0 {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(0, ns).UTC(), nil
}

// SetManagedOrphanSweepLastRun records a sweep's start; a write that
// changes no row fails.
func (s *Store) SetManagedOrphanSweepLastRun(ctx context.Context, at time.Time) error {
	result, err := s.db.ExecContext(ctx, `UPDATE managed_sweep_state SET last_run=? WHERE id=1`, at.UnixNano())
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.Join(errors.New("managed orphan sweep: no sweep state row"), err)
	}
	return nil
}

// ManagedFleetRemoving reads fleet's removal gate; a fleet with no storage
// row has none.
func (s *Store) ManagedFleetRemoving(ctx context.Context, fleet string) (bool, error) {
	var on bool
	err := s.db.QueryRowContext(ctx, `SELECT removing FROM managed_fleet_storage WHERE fleet=?`, fleet).Scan(&on)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return on, err
}
func (s *Store) FinishManagedOp(ctx context.Context, id string, now time.Time) error {
	return s.managedTransaction(ctx, func(c *sql.Conn) error {
		boxes, e := managedLoadBoxes(ctx, c, `WHERE op_id=?`, id)
		if e != nil {
			return e
		}
		if len(boxes) == 0 {
			return nil
		}
		// A removed box is neither ready nor failed: a member's removal is
		// not a provisioning failure, and an op whose every box was removed
		// closes done.
		ready, kept := 0, 0
		for _, b := range boxes {
			if b.Removal != nil {
				continue
			}
			kept++
			switch b.State {
			case "ready":
				if !b.DrainClearCompleted {
					return nil
				}
				ready++
			case "terminated", "failed", "terminating":
			case "publishing":
				if b.NextCleanupAt.IsZero() || now.Before(b.LaunchStartedAt.Add(20*time.Minute)) || b.RecoveryReason != "uncertain" {
					return nil
				}
			default:
				return nil
			}
		}
		state, reason := "done", ""
		if ready == 0 && kept > 0 {
			state = "failed"
			reason = "managed_provisioning_failed"
		} else if ready < kept {
			reason = "managed_partial_failure"
		}
		// A transient preparation error cannot outlive prepared storage.
		_, e = c.ExecContext(ctx, `UPDATE managed_ops SET error='' WHERE id=? AND state='open' AND error=? AND EXISTS (SELECT 1 FROM managed_fleet_storage WHERE fleet=managed_ops.fleet AND account=managed_ops.account AND prepared=1)`, id, errManagedPreparation.Error())
		if e != nil {
			return e
		}
		_, e = c.ExecContext(ctx, `UPDATE managed_ops SET state=?,error=CASE WHEN error='' THEN ? ELSE error END,updated_at=? WHERE id=? AND state='open'`, state, reason, managedStamp(now), id)
		return e
	})
}

// AllocatePreparedManaged resumes a durable zero-box operation only after
// preparation has been recorded. A failed allocation closes the operation
// with its first error; it never leaves a partial batch.
func (s *Store) AllocatePreparedManaged(ctx context.Context, id string, snap managedConfigSnapshot, deployment string, now time.Time, enrolHash func(string) (string, error)) (boxes []managedBox, err error) {
	// Read the identity, fetch the registry snapshot outside any
	// transaction, then re-check everything under BEGIN IMMEDIATE.
	first, err := scanManagedOp(s.db.QueryRowContext(ctx, `SELECT `+managedOpCols+` FROM managed_ops WHERE id=?`, id))
	if err != nil {
		return nil, err
	}
	if boxes, err = managedLoadBoxes(ctx, s.db, `WHERE op_id=?`, id); err != nil || len(boxes) > 0 || first.State != "open" {
		return boxes, err
	}
	reg, err := s.managedRegistrySnapshot(ctx, first.Fleet, first.Account)
	if errors.Is(err, errManagedRegistryOwner) {
		return nil, errors.New("managed fleet ownership changed")
	}
	if err != nil {
		return nil, err
	}
	var allocationErr error
	err = s.managedTransaction(ctx, func(c *sql.Conn) error {
		op, e := scanManagedOp(c.QueryRowContext(ctx, `SELECT `+managedOpCols+` FROM managed_ops WHERE id=?`, id))
		if e != nil {
			return e
		}
		boxes, e = managedLoadBoxes(ctx, c, `WHERE op_id=?`, id)
		if e != nil {
			return e
		}
		if len(boxes) > 0 || op.State != "open" {
			return nil
		}
		var prepared bool
		if e = c.QueryRowContext(ctx, `SELECT prepared FROM managed_fleet_storage WHERE fleet=? AND account=?`, op.Fleet, op.Account).Scan(&prepared); e != nil {
			return e
		}
		if !prepared {
			return errors.New("managed fleet preparation is incomplete")
		}
		if deployment == "" || enrolHash == nil {
			return errors.New("managed reservation needs deployment and enrolment key")
		}
		var foreign int
		if e = c.QueryRowContext(ctx, `SELECT count(*) FROM managed_ops WHERE fleet=? AND account!=?`, op.Fleet, op.Account).Scan(&foreign); e != nil {
			return e
		}
		if foreign != 0 {
			return errors.New("managed fleet ownership changed")
		}
		labels := append([]string(nil), reg.Labels...)
		if _, e = c.ExecContext(ctx, "SAVEPOINT managed_batch"); e != nil {
			return e
		}
		boxes, allocationErr = managedAllocate(ctx, c, op, snap, deployment, now, enrolHash, labels)
		if allocationErr != nil {
			boxes = nil
			if _, e = c.ExecContext(ctx, "ROLLBACK TO managed_batch"); e != nil {
				return e
			}
			reason := "could not allocate managed boxes"
			if !snap.allowsAccount(op.Account) {
				reason = managedAccountDenied
			}
			_, e = c.ExecContext(ctx, `UPDATE managed_ops SET state='failed',error=?,updated_at=? WHERE id=? AND state='open'`, reason, managedStamp(now), id)
			if e != nil {
				return e
			}
		}
		_, e = c.ExecContext(ctx, "RELEASE managed_batch")
		return e
	})
	if err == nil {
		err = allocationErr
	}
	return
}

// managedRegistrySnapshot is the registry state allocation needs, read
// outside any SQL transaction: the console database has one connection, and
// BEGIN IMMEDIATE must never wait on registry I/O.
type managedRegistrySnapshot struct {
	Fleet  registry.Fleet
	Labels []string
}

var errManagedRegistryOwner = errors.New("managed fleet is missing, foreign or not managed")

// managedRegistrySnapshot reads the fleet and its box labels under one shared
// managedCallTimeout. Callers re-check SQL state, ownership and quota in
// their own transaction and combine Labels with retained managed boxes.
func (s *Store) managedRegistrySnapshot(ctx context.Context, fleet, account string) (managedRegistrySnapshot, error) {
	if s.managedRegistry == nil {
		return managedRegistrySnapshot{}, errors.New("managed fleet registry is unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, managedCallTimeout)
	defer cancel()
	f, e := s.managedRegistry.GetFleetContext(ctx, fleet)
	if e != nil {
		return managedRegistrySnapshot{}, e
	}
	if f == nil || f.Account != account || !f.Managed {
		return managedRegistrySnapshot{}, errManagedRegistryOwner
	}
	bs, e := s.managedRegistry.ListFleetBoxesContext(ctx, fleet)
	if e != nil {
		return managedRegistrySnapshot{}, e
	}
	out := managedRegistrySnapshot{Fleet: *f}
	for _, b := range bs {
		out.Labels = append(out.Labels, b.Label)
	}
	return out, nil
}

func (s *Store) lookupManagedRequest(ctx context.Context, r managedRequest) (op managedOp, boxes []managedBox, found bool, err error) {
	err = s.managedTransaction(ctx, func(c *sql.Conn) error {
		var e error
		op, boxes, found, e = managedResolveRequest(ctx, c, r)
		return e
	})
	return
}

func managedResolveRequest(ctx context.Context, c *sql.Conn, r managedRequest) (op managedOp, boxes []managedBox, found bool, err error) {
	var id string
	var payload []byte
	err = c.QueryRowContext(ctx, `SELECT op_id,payload FROM managed_request_aliases WHERE account=? AND request_id=?`, r.Account, r.RequestID).Scan(&id, &payload)
	if err == nil {
		if string(payload) != string(managedPayload(r)) {
			return op, nil, false, managedRefusal(409, "this request ID was already used with different parameters", "")
		}
		op, err = scanManagedOp(c.QueryRowContext(ctx, `SELECT `+managedOpCols+` FROM managed_ops WHERE id=? AND account=?`, id, r.Account))
	} else if err == sql.ErrNoRows {
		op, err = scanManagedOp(c.QueryRowContext(ctx, `SELECT `+managedOpCols+` FROM managed_ops WHERE fleet=? AND state='open'`, r.Fleet))
		if err == sql.ErrNoRows {
			return managedOp{}, nil, false, nil
		}
		if err == nil {
			if op.Account != r.Account {
				return op, nil, false, managedRefusal(409, "fleet name is unavailable", "")
			}
			if !managedMatches(op, r) {
				return op, nil, false, managedRefusal(409, "another operation is in progress for this fleet. wait for it to finish", op.ID)
			}
			err = managedAlias(ctx, c, r, op.ID)
		}
	}
	if err != nil {
		return op, nil, false, err
	}
	boxes, err = managedLoadBoxes(ctx, c, `WHERE op_id=?`, op.ID)
	return op, boxes, true, err
}

func (s *Store) managedPreparationComplete(ctx context.Context, op managedOp) (complete bool, err error) {
	err = s.managedTransaction(ctx, func(c *sql.Conn) error {
		var prepared bool
		var storage fleetstore.FleetStorage
		e := c.QueryRowContext(ctx, `SELECT prepared,bucket,region FROM managed_fleet_storage WHERE fleet=? AND account=?`, op.Fleet, op.Account).Scan(&prepared, &storage.Bucket, &storage.Region)
		if e == sql.ErrNoRows {
			return nil
		}
		if e != nil {
			return e
		}
		if !prepared || storage.Bucket == "" || storage.Region == "" {
			return nil
		}
		boxes, e := managedLoadBoxes(ctx, c, `WHERE op_id=?`, op.ID)
		if e != nil {
			return e
		}
		for _, b := range boxes {
			if b.State == "reserved" && b.Storage != storage {
				return nil
			}
		}
		complete = true
		return nil
	})
	return
}

// failManagedPreparation closes an operation that never got past
// preparation, releasing only reservations that provably never launched.
func (s *Store) failManagedPreparation(ctx context.Context, op managedOp, reason string) error {
	return s.managedTransaction(ctx, func(c *sql.Conn) error {
		bs, e := managedLoadBoxes(ctx, c, `WHERE op_id=?`, op.ID)
		if e != nil {
			return e
		}
		for _, b := range bs {
			// Only positive proof of never dispatching releases a reservation.
			if b.State != "reserved" || !b.LaunchStartedAt.IsZero() || b.CloudID != "" {
				continue
			}
			b.State = "terminated"
			b.LastError = reason
			b.UpdatedAt = time.Now().UTC()
			data, e := json.Marshal(b)
			if e != nil {
				return e
			}
			if _, e = c.ExecContext(ctx, `UPDATE managed_boxes SET state='terminated',launch=? WHERE fleet=? AND label=?`, data, b.Fleet, b.Label); e != nil {
				return e
			}
		}
		_, e = c.ExecContext(ctx, `UPDATE managed_ops SET state='failed',error=CASE WHEN error='' THEN ? ELSE error END,updated_at=? WHERE id=? AND state='open'`, reason, managedStamp(time.Now()), op.ID)
		return e
	})
}

// managedDeliveredKeys is every key ID the fleet ever delivered to a box.
func (s *Store) managedDeliveredKeys(ctx context.Context, fleet, account string) ([]string, error) {
	rows, e := s.db.QueryContext(ctx, `SELECT key_id FROM managed_fleet_delivered_keys WHERE fleet=? AND account=? ORDER BY rowid`, fleet, account)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if e = rows.Scan(&id); e != nil {
			return nil, e
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// recordManagedDelivery adds id to the delivered set and makes it the keep
// selector in one transaction. A box receives no credential unless both are
// durable, and the set only grows.
func (s *Store) recordManagedDelivery(ctx context.Context, fleet, account, id string) error {
	return s.managedTransaction(ctx, func(c *sql.Conn) error {
		res, e := c.ExecContext(ctx, `UPDATE managed_fleet_storage SET delivered_key_id=? WHERE fleet=? AND account=?`, id, fleet, account)
		if e != nil {
			return e
		}
		if n, e := res.RowsAffected(); e != nil || n != 1 {
			return errors.New("managed fleet storage is missing")
		}
		_, e = c.ExecContext(ctx, `INSERT OR IGNORE INTO managed_fleet_delivered_keys(fleet,account,key_id) VALUES(?,?,?)`, fleet, account, id)
		return e
	})
}

func managedUsedStamp(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}
