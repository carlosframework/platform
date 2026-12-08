// Package store is the inference gateway's SQLite ledger: balances, credits,
// holds, settlements and grants (§8.2), with one writer and one write gate.
//
// Every mutating method runs its statements through (*Store).write, the
// only place a write transaction begins. write reads the restore flag
// inside the transaction it commits and bumps meta.write_seq in that same
// transaction, so the gate and the rollback counter cannot drift from the
// data they guard.
//
// # Restore detection (interfaces R2, R13)
//
// The database holds a random marker, meta.home. A sidecar file beside it,
// <path>.home, which is never replicated, holds {"marker", "seq"}. Open
// sets restore_pending when the sidecar is missing or unreadable, names
// another marker (the file was copied or restored), or records a seq above
// the database's write_seq (the same box rolled back to an older copy). A
// higher write_seq is normal: the sidecar is rewritten at most every 10
// seconds and at Close, so it may lag. While the flag is set every write
// but SetRestorePending and ConfirmRestore returns ErrRestorePending, and
// nothing rewrites the sidecar. ConfirmRestore clears the flag, rotates the
// marker and writes the sidecar at once.
//
// What stays undetected is a hand restore of a snapshot taken within 10
// seconds of the last sidecar write (plan 3 states the window).
//
// # Storage
//
// Times are INTEGER Unix nanoseconds (UTC). Money columns are INTEGER
// micro-units. Every table is STRICT, so a float or a string can never land
// in a money column.
package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/safefile"
	_ "modernc.org/sqlite"
)

// schemaVersion is PRAGMA user_version for the tables below.
const schemaVersion = 1

// sidecarInterval is the most the sidecar's seq may lag the database's
// write_seq while the gateway runs (R13).
const sidecarInterval = 10 * time.Second

var (
	// ErrRestorePending is every gated write while the database awaits
	// `carlos inference restore confirm`. Callers compare with errors.Is.
	ErrRestorePending = errors.New("inference store: restored database awaits restore confirm")
	// ErrNewerSchema refuses a database a newer gateway wrote.
	ErrNewerSchema = errors.New("inference store: database written by a newer gateway")
)

// checkBetweenReads, when set by a test, runs in Check between its reads.
var checkBetweenReads func()

// errClosed is a write after Close.
var errClosed = errors.New("store closed")

var markerRe = regexp.MustCompile(`^[0-9a-f]{16}$`)

// OpenOptions are Open's choices. The unexported fields are test seams.
type OpenOptions struct {
	// NewIsPending makes a database this Open creates start
	// restore-pending (R2: plan 3's serve, so the first switch-on needs one
	// confirm and a gateway moved and started empty is caught). An existing
	// database ignores it.
	NewIsPending bool

	clock    clock
	interval time.Duration
}

// Store is the gateway's single-writer database handle.
type Store struct {
	db      *sql.DB
	path    string
	sidecar string

	// beforeBegin, when set by a test, runs in write just before the
	// transaction begins.
	beforeBegin func()
	// afterCommit, when set by a test, runs in write just after the
	// commit, with pubMu held.
	afterCommit func()
	// afterTokenInsert, when set by a test, runs in AddToken just after the
	// new token's insert; an error from it fails the transaction.
	afterTokenInsert func() error

	clock    clock
	interval time.Duration

	// pubMu makes a commit and the publication of its state one step for
	// every sidecar writer. write holds it from just before tx.Commit until
	// the committed state is in cur (and the sidecar flushed if due); the
	// timer, Close, Open and ConfirmRestore's retry hold it while they
	// flush. So no flush can write the state from before a commit that has
	// already happened (a flush after SetRestorePending's commit sees the
	// flag). Lock order: the connection, then pubMu, then sideMu. Nothing
	// holding pubMu or sideMu waits for the connection.
	pubMu sync.Mutex
	// writers counts writes in progress; Close waits for them, so every
	// commit is published before Close's final flush.
	writers sync.WaitGroup

	// sideMu guards the fields below. It is never held across a database
	// call.
	sideMu    sync.Mutex
	cur       homeState // the newest committed state this process knows
	written   homeState // what the sidecar on disk says, as far as we wrote it
	lastWrite time.Time
	stopTimer func() bool
	closed    bool
}

// homeState is what restore detection reads from meta.
type homeState struct {
	marker  string
	seq     int64
	pending bool
}

// sidecarBody is the sidecar file's JSON.
type sidecarBody struct {
	Marker string `json:"marker"`
	Seq    int64  `json:"seq"`
}

// clock is the store's time source; tests replace it.
type clock interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) (stop func() bool)
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }
func (realClock) AfterFunc(d time.Duration, f func()) func() bool {
	return time.AfterFunc(d, f).Stop
}

// dsn builds a file: URI for path. Only the driver reads the underscore
// parameters; SQLite ignores them.
func dsn(path string, query string) string {
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path), OmitHost: true}
	return u.String() + "?" + query
}

// Open opens the database at path, creating it (mode 0600) and every §8.2
// table when absent, and decides whether it was restored (package doc). A
// database whose user_version is above this build's is ErrNewerSchema.
func Open(ctx context.Context, path string, opt OpenOptions) (*Store, error) {
	// Create the file 0600 before SQLite does: SQLite gives -wal and -shm
	// the main file's mode, and its own default would be 0644.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		err = f.Close()
	} else if errors.Is(err, os.ErrExist) {
		err = nil
	}
	if err != nil {
		return nil, fmt.Errorf("inference store: create %s: %w", path, err)
	}
	// busy_timeout first: journal_mode(WAL) takes a lock, and without a
	// timeout a concurrent opener fails at once with SQLITE_BUSY.
	// synchronous(FULL): this is money, a commit must survive power loss.
	db, err := sql.Open("sqlite", dsn(path, "_txlock=immediate"+
		"&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"+
		"&_pragma=synchronous(FULL)&_pragma=foreign_keys(1)"))
	if err != nil {
		return nil, fmt.Errorf("inference store: open: %w", err)
	}
	// One connection: the single writer, and an immediate transaction
	// never waits on another connection of ours.
	db.SetMaxOpenConns(1)
	s := &Store{db: db, path: path, sidecar: path + ".home", clock: opt.clock, interval: opt.interval}
	if s.clock == nil {
		s.clock = realClock{}
	}
	if s.interval == 0 {
		s.interval = sidecarInterval
	}
	// fail abandons the half-open store: no timer, no flush, nothing left
	// that could write the sidecar under whoever opens the path next.
	fail := func(err error) (*Store, error) {
		s.sideMu.Lock()
		s.closed = true
		if s.stopTimer != nil {
			s.stopTimer()
			s.stopTimer = nil
		}
		s.sideMu.Unlock()
		db.Close()
		return nil, err
	}

	// Version check and creation in one immediate transaction, so two
	// openers of a new file cannot both create.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fail(fmt.Errorf("inference store: open: %w", err))
	}
	var version int
	err = tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version)
	created := false
	switch {
	case err != nil:
	case version > schemaVersion:
		err = fmt.Errorf("%w (schema %d, this build reads %d)", ErrNewerSchema, version, schemaVersion)
	case version == 0:
		created = true
		err = createSchema(ctx, tx, opt.NewIsPending)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		tx.Rollback()
		if errors.Is(err, ErrNewerSchema) {
			return fail(err)
		}
		return fail(fmt.Errorf("inference store: open: %w", err))
	}

	st, err := readHome(ctx, db)
	if err != nil {
		return fail(err)
	}
	s.cur = st
	pending := st.pending
	if !created && !pending {
		raw, rerr := readSidecar(s.sidecar)
		pending = restoredReason(st, raw, rerr) != ""
	}
	if pending && !st.pending {
		// Leave the sidecar alone: it is the evidence, and the flag stops
		// every rewrite until ConfirmRestore.
		if err := s.SetRestorePending(ctx); err != nil {
			return fail(err)
		}
		return s, nil
	}
	if !pending {
		// A new home, or the same home again: the sidecar catches up to
		// write_seq now (a crash may have left it behind).
		s.pubMu.Lock()
		s.sideMu.Lock()
		err = s.flushLocked(true)
		s.sideMu.Unlock()
		s.pubMu.Unlock()
		if err != nil {
			return fail(fmt.Errorf("inference store: write %s: %w", s.sidecar, err))
		}
	}
	return s, nil
}

// createSchema makes every §8.2 table and the meta rows of a new database.
func createSchema(ctx context.Context, tx *sql.Tx, pending bool) error {
	home, err := newMarker()
	if err != nil {
		return err
	}
	flag := 0
	if pending {
		flag = 1
	}
	stmts := []string{
		`CREATE TABLE meta (key TEXT PRIMARY KEY, value ANY NOT NULL) STRICT`,
		`CREATE TABLE seen (id INTEGER PRIMARY KEY CHECK (id = 1), revision INTEGER NOT NULL) STRICT`,
		`CREATE TABLE accounts (
			account TEXT PRIMARY KEY,
			currency TEXT NOT NULL,
			balance INTEGER NOT NULL
		) STRICT`,
		`CREATE TABLE credits_applied (
			id TEXT PRIMARY KEY,
			account TEXT NOT NULL,
			currency TEXT NOT NULL,
			amount INTEGER NOT NULL,
			applied_at INTEGER NOT NULL,
			refused TEXT NOT NULL DEFAULT ''
		) STRICT`,
		`CREATE TABLE grants (
			id TEXT PRIMARY KEY,
			account TEXT NOT NULL,
			app TEXT NOT NULL,
			incarnation TEXT NOT NULL,
			label_person TEXT,
			label_task TEXT,
			models TEXT,
			cap INTEGER NOT NULL CHECK (cap >= 0),
			spent INTEGER NOT NULL DEFAULT 0,
			max_inflight INTEGER NOT NULL,
			deadline INTEGER NOT NULL,
			created_at INTEGER NOT NULL,
			revoked_at INTEGER,
			box TEXT NOT NULL
		) STRICT`,
		`CREATE INDEX grants_app ON grants (account, app)`,
		// Open grants only: CreateGrant's per-app count, LiveGrants and the
		// heartbeat read these, never every grant ever minted.
		`CREATE INDEX grants_open ON grants (account, app, deadline) WHERE revoked_at IS NULL`,
		`CREATE INDEX grants_deadline ON grants (deadline) WHERE revoked_at IS NULL`,
		// Grants still carrying labels or models, for the 90-day nulling: a
		// grant leaves it once nulled, so the sweep never walks history.
		`CREATE INDEX grants_labelled ON grants (deadline)
			WHERE label_person IS NOT NULL OR label_task IS NOT NULL OR models IS NOT NULL`,
		`CREATE TABLE grant_tokens (
			grant_id TEXT NOT NULL REFERENCES grants (id),
			hash TEXT PRIMARY KEY,
			expires_at INTEGER NOT NULL,
			created_at INTEGER NOT NULL
		) STRICT`,
		`CREATE INDEX grant_tokens_grant ON grant_tokens (grant_id)`,
		`CREATE INDEX grant_tokens_expires ON grant_tokens (expires_at)`,
		`CREATE TABLE holds (
			request_id TEXT PRIMARY KEY,
			account TEXT NOT NULL,
			app TEXT NOT NULL,
			grant_id TEXT REFERENCES grants (id),
			alias TEXT NOT NULL,
			vendor TEXT NOT NULL,
			vendor_model TEXT NOT NULL,
			currency TEXT NOT NULL,
			amount INTEGER NOT NULL CHECK (amount >= 0),
			est_input_tokens INTEGER NOT NULL CHECK (est_input_tokens >= 0),
			max_output_tokens INTEGER NOT NULL CHECK (max_output_tokens >= 0),
			price_version TEXT NOT NULL,
			price_input INTEGER NOT NULL,
			price_cached_input INTEGER NOT NULL,
			price_output INTEGER NOT NULL,
			vendor_prices_version TEXT NOT NULL,
			vendor_input INTEGER NOT NULL,
			vendor_cached_input INTEGER NOT NULL,
			vendor_output INTEGER NOT NULL,
			first_byte INTEGER NOT NULL DEFAULT 0 CHECK (first_byte IN (0, 1)),
			first_byte_at INTEGER,
			opened_at INTEGER NOT NULL,
			expires_at INTEGER NOT NULL
		) STRICT`,
		`CREATE INDEX holds_expires ON holds (expires_at)`,
		`CREATE INDEX holds_account ON holds (account)`,
		`CREATE INDEX holds_grant ON holds (grant_id)`,
		`CREATE TABLE settlements (
			request_id TEXT PRIMARY KEY,
			account TEXT NOT NULL,
			app TEXT NOT NULL,
			grant_id TEXT REFERENCES grants (id),
			alias TEXT NOT NULL,
			vendor TEXT NOT NULL,
			vendor_model TEXT NOT NULL,
			vendor_request_id TEXT NOT NULL DEFAULT '',
			currency TEXT NOT NULL,
			input_tokens INTEGER NOT NULL CHECK (input_tokens >= 0),
			cached_input_tokens INTEGER NOT NULL CHECK (cached_input_tokens >= 0),
			output_tokens INTEGER NOT NULL CHECK (output_tokens >= 0),
			reasoning_tokens INTEGER NOT NULL CHECK (reasoning_tokens >= 0),
			est_input_tokens INTEGER NOT NULL,
			max_output_tokens INTEGER NOT NULL,
			price_version TEXT NOT NULL,
			price_input INTEGER NOT NULL,
			price_cached_input INTEGER NOT NULL,
			price_output INTEGER NOT NULL,
			vendor_prices_version TEXT NOT NULL,
			vendor_input INTEGER NOT NULL,
			vendor_cached_input INTEGER NOT NULL,
			vendor_output INTEGER NOT NULL,
			hold INTEGER NOT NULL CHECK (hold >= 0),
			charge INTEGER NOT NULL CHECK (charge >= 0),
			vendor_cost_usd INTEGER NOT NULL CHECK (vendor_cost_usd >= 0),
			reason TEXT NOT NULL,
			opened_at INTEGER NOT NULL,
			first_byte_at INTEGER,
			settled_at INTEGER NOT NULL
		) STRICT`,
		`CREATE INDEX settlements_meter ON settlements (account, app, settled_at)`,
		`CREATE INDEX settlements_grant ON settlements (grant_id)`,
		// The heartbeat's 24 h at-hold count and the restore evidence's
		// last settlement time.
		`CREATE INDEX settlements_settled ON settlements (settled_at)`,
	}
	for _, q := range stmts {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES
		('home', ?), ('restore_pending', ?), ('write_seq', 0)`, home, flag); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO seen (id, revision) VALUES (1, 0)`); err != nil {
		return err
	}
	// user_version is part of the transaction: a crash leaves 0 and no
	// tables, and the next Open creates again.
	_, err = tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion))
	return err
}

// queryer is what reading meta needs: a *sql.DB or a *sql.Tx.
type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// readHome reads the marker, the flag and write_seq in one statement, so
// they are one snapshot even outside a transaction.
func readHome(ctx context.Context, q queryer) (homeState, error) {
	var st homeState
	var flag int64
	err := q.QueryRowContext(ctx, `SELECT
		(SELECT value FROM meta WHERE key = 'home'),
		(SELECT value FROM meta WHERE key = 'restore_pending'),
		(SELECT value FROM meta WHERE key = 'write_seq')`).Scan(&st.marker, &flag, &st.seq)
	if err != nil {
		return homeState{}, fmt.Errorf("inference store: read meta: %w", err)
	}
	st.pending = flag != 0
	return st, nil
}

// restoredReason says why a database is restore-pending, or "" when it is
// not: the flag is already set, or one of R13's three rules. Open and Check
// both decide with it.
func restoredReason(st homeState, raw []byte, readErr error) string {
	if st.pending {
		return "restore flag set"
	}
	if readErr != nil {
		return "sidecar missing or unreadable"
	}
	sc, err := parseSidecar(raw)
	if err != nil {
		return "sidecar unreadable"
	}
	if sc.Marker != st.marker {
		return "marker differs from the sidecar"
	}
	if st.seq < sc.Seq {
		return "write_seq behind the sidecar"
	}
	return ""
}

// readSidecar reads at most a small, bounded amount: a valid sidecar is
// under 64 bytes.
func readSidecar(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 1024))
}

// parseSidecar accepts exactly {"marker":"<16 hex>","seq":<n >= 0>}.
func parseSidecar(raw []byte) (sidecarBody, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var sc struct {
		Marker *string `json:"marker"`
		Seq    *int64  `json:"seq"`
	}
	if err := dec.Decode(&sc); err != nil {
		return sidecarBody{}, err
	}
	if dec.More() {
		return sidecarBody{}, errors.New("trailing data")
	}
	if sc.Marker == nil || sc.Seq == nil || !markerRe.MatchString(*sc.Marker) || *sc.Seq < 0 {
		return sidecarBody{}, errors.New("not a sidecar")
	}
	return sidecarBody{Marker: *sc.Marker, Seq: *sc.Seq}, nil
}

func newMarker() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// Close refuses new writes, stops the sidecar timer, waits for writes in
// flight, closes the database, and then writes the sidecar's latest
// {marker, seq}, unless the database is restore-pending.
func (s *Store) Close() error {
	s.sideMu.Lock()
	if s.closed {
		s.sideMu.Unlock()
		return nil
	}
	s.closed = true
	if s.stopTimer != nil {
		s.stopTimer()
		s.stopTimer = nil
	}
	s.sideMu.Unlock()
	// No write starts after closed is set; wait for those already in
	// flight to commit and publish (or fail).
	s.writers.Wait()
	dbErr := s.db.Close()
	s.pubMu.Lock()
	s.sideMu.Lock()
	err := s.flushLocked(true)
	s.sideMu.Unlock()
	s.pubMu.Unlock()
	return errors.Join(dbErr, err)
}

// writeOption changes one write. skipGate is the only one, and only
// SetRestorePending and ConfirmRestore pass it (preflight F18).
type writeOption int

const skipGate writeOption = 1

// write is the store's one write path, THE gate. It begins the only kind of
// write transaction there is, reads the restore flag inside it (refusing
// with ErrRestorePending unless skipGate), bumps write_seq inside it, runs
// fn, and commits. fn sees the bumped write_seq. After the commit the
// sidecar is brought up to date at most every interval. fn's own error is
// returned unwrapped, so callers can match refusal types.
func (s *Store) write(ctx context.Context, op string, fn func(*sql.Tx) error, opts ...writeOption) error {
	gated := true
	for _, o := range opts {
		if o == skipGate {
			gated = false
		}
	}
	s.sideMu.Lock()
	if s.closed {
		s.sideMu.Unlock()
		return fmt.Errorf("inference store: %s: %w", op, errClosed)
	}
	s.writers.Add(1)
	s.sideMu.Unlock()
	defer s.writers.Done()
	if s.beforeBegin != nil {
		s.beforeBegin()
	}
	tx, err := s.db.BeginTx(ctx, nil) // BEGIN IMMEDIATE (_txlock)
	if err != nil {
		return fmt.Errorf("inference store: %s: %w", op, err)
	}
	defer tx.Rollback()
	st, err := readHome(ctx, tx)
	if err != nil {
		return fmt.Errorf("inference store: %s: %w", op, err)
	}
	if gated && st.pending {
		return fmt.Errorf("inference store: %s: %w", op, ErrRestorePending)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE meta SET value = value + 1 WHERE key = 'write_seq'`); err != nil {
		return fmt.Errorf("inference store: %s: %w", op, err)
	}
	if err := fn(tx); err != nil {
		return err
	}
	// Read again: fn may have set or cleared the flag or rotated the
	// marker, and the sidecar must record the state this commit made.
	if st, err = readHome(ctx, tx); err != nil {
		return fmt.Errorf("inference store: %s: %w", op, err)
	}
	s.pubMu.Lock()
	defer s.pubMu.Unlock()
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("inference store: %s: %w", op, err)
	}
	if s.afterCommit != nil {
		s.afterCommit()
	}
	// The commit stands whatever happens to the sidecar: a sidecar that
	// lags is safe (a higher write_seq is normal), and the timer retries.
	_ = s.committed(st)
	return nil
}

// committed records a commit's state and brings the sidecar up to date
// (s.pubMu is held):
// at once when the marker changed (ConfirmRestore) or the interval has
// passed since the last rewrite, else by one timer for the rest.
func (s *Store) committed(st homeState) error {
	s.sideMu.Lock()
	defer s.sideMu.Unlock()
	if st.seq <= s.cur.seq {
		return nil // a newer commit already reported a newer state
	}
	s.cur = st
	return s.flushLocked(st.marker != s.written.marker)
}

// flushLocked writes s.cur to the sidecar when due (or when force), or arms
// the timer. It never writes while the database is restore-pending.
// s.sideMu is held.
func (s *Store) flushLocked(force bool) error {
	if s.cur.pending || s.cur == s.written {
		return nil
	}
	now := s.clock.Now()
	if !force && !s.closed && now.Sub(s.lastWrite) < s.interval {
		if s.stopTimer == nil {
			s.stopTimer = s.clock.AfterFunc(s.interval-now.Sub(s.lastWrite), s.onTimer)
		}
		return nil
	}
	if s.stopTimer != nil {
		s.stopTimer()
		s.stopTimer = nil
	}
	if err := writeSidecar(s.sidecar, s.cur); err != nil {
		if !s.closed {
			s.stopTimer = s.clock.AfterFunc(s.interval, s.onTimer)
		}
		return err
	}
	s.written = s.cur
	s.lastWrite = now
	return nil
}

func (s *Store) onTimer() {
	s.pubMu.Lock()
	defer s.pubMu.Unlock()
	s.sideMu.Lock()
	defer s.sideMu.Unlock()
	s.stopTimer = nil
	if s.closed {
		return
	}
	_ = s.flushLocked(true)
}

// writeSidecar replaces the sidecar by temp file, fsync, rename and
// directory fsync (safefile), mode 0600.
func writeSidecar(path string, st homeState) error {
	body, err := json.Marshal(sidecarBody{Marker: st.marker, Seq: st.seq})
	if err != nil {
		return err
	}
	return safefile.WriteFile(path, body, 0o600)
}

// RestorePending reports the restore flag.
func (s *Store) RestorePending(ctx context.Context) (bool, error) {
	var flag int64
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'restore_pending'`).Scan(&flag); err != nil {
		return false, fmt.Errorf("inference store: read restore flag: %w", err)
	}
	return flag != 0, nil
}

// SetRestorePending sets the restore flag (plan 3's restore tooling, and
// Open on a restored database). Setting it again is not an error. It is
// exempt from the gate it sets.
func (s *Store) SetRestorePending(ctx context.Context) error {
	return s.write(ctx, "set restore pending", func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE meta SET value = 1 WHERE key = 'restore_pending'`)
		return err
	}, skipGate)
}

// ConfirmRestore clears the restore flag, rotates the marker, and writes
// the sidecar {new marker, write_seq} at once, so this file is this box's
// home from now on and every copy taken before it reads as restored. It is
// exempt from the gate it clears. An error after the commit means the
// sidecar was not written: the database is confirmed, but the next Open
// will find it pending again.
func (s *Store) ConfirmRestore(ctx context.Context) error {
	home, err := newMarker()
	if err != nil {
		return err
	}
	err = s.write(ctx, "confirm restore", func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE meta SET value = ? WHERE key = 'home'`, home); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE meta SET value = 0 WHERE key = 'restore_pending'`)
		return err
	}, skipGate)
	if err != nil {
		return err
	}
	// write already tried; this reports a failure, retrying once.
	s.pubMu.Lock()
	defer s.pubMu.Unlock()
	s.sideMu.Lock()
	defer s.sideMu.Unlock()
	if err := s.flushLocked(true); err != nil {
		return fmt.Errorf("inference store: confirm restore: write %s: %w", s.sidecar, err)
	}
	return nil
}

// Check answers what Open would decide for the database at path, without
// changing anything (R18, plan 3's replicator): pending when the flag is
// set, or by R13's three rules. It is safe against a live store writing
// meanwhile (sidecar first, see below). It opens the file read-only, not
// immutable, so it sees the WAL; a missing database is an error and is
// never created. It writes neither the flag, the sidecar nor write_seq.
func Check(ctx context.Context, path string) (pending bool, err error) {
	if _, err := os.Stat(path); err != nil {
		return false, fmt.Errorf("inference store: check: %w", err)
	}
	db, err := sql.Open("sqlite", dsn(path, "mode=ro&_pragma=busy_timeout(5000)"))
	if err != nil {
		return false, fmt.Errorf("inference store: check: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return false, fmt.Errorf("inference store: check: %w", err)
	}
	switch {
	case version > schemaVersion:
		return false, fmt.Errorf("%w (schema %d, this build reads %d)", ErrNewerSchema, version, schemaVersion)
	case version < schemaVersion:
		return false, fmt.Errorf("inference store: check: %s is not a gateway database", path)
	}
	// The sidecar is read first. A live store only ever writes committed
	// state to it and write_seq only grows, so a database read after it
	// can never look behind it: no false rollback. A marker the sidecar
	// does not name may be a ConfirmRestore landing between the reads, so
	// a sidecar verdict stands only if the sidecar did not change while we
	// looked; otherwise look again.
	for range checkAttempts {
		raw, rerr := readSidecar(path + ".home")
		if checkBetweenReads != nil {
			checkBetweenReads()
		}
		st, err := readHome(ctx, db)
		if err != nil {
			return false, err
		}
		if restoredReason(st, raw, rerr) == "" {
			return false, nil
		}
		if st.pending {
			return true, nil
		}
		again, rerr2 := readSidecar(path + ".home")
		if (rerr == nil) == (rerr2 == nil) && bytes.Equal(raw, again) {
			return true, nil
		}
	}
	return false, fmt.Errorf("inference store: check: %s.home kept changing while read", path)
}

// checkAttempts bounds Check's re-reads of a sidecar that a live store is
// rewriting (at most once per interval, so one retry almost always does).
const checkAttempts = 3
