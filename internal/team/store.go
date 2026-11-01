package team

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// SchemaVersion is the one schema this binary writes. A database with a
// newer version is refused (ErrStaleStore): the binary would not know the
// rows it was reading.
const SchemaVersion = 2

// Adapter executes one operation class against an external system. Execute
// runs an admitted dispatch and returns its receipt; an error from Execute
// means the reply was lost and the outcome is unknown, never that nothing
// happened. Reconcile asks whether the dispatch with that key happened;
// Classify declares how the operation may be replayed. Adapters are pure
// with respect to the store: they never see a transaction.
type Adapter interface {
	Classify(op Operation) (ReplayClass, error)
	Execute(ctx context.Context, d Dispatch) (Receipt, error)
	Reconcile(ctx context.Context, d Dispatch) (ReconcileResult, error)
}

// Options configures Open. Clock and Authority are required; Adapters maps
// each external operation the store may dispatch. Marker is the path of
// the incarnation marker kept outside the database; it defaults to the
// database path plus ".incarnation".
type Options struct {
	Clock      Clock
	Authority  Authority
	Adapters   map[Operation]Adapter
	Marker     string
	commitHook func(string) error // tests terminate a process at exact commit boundaries
}

// Store is the durable core. A process-shared guard serializes each SQLite
// commit with its external witness. Open launches no goroutine or network
// connection. The database, witness and lock live in trusted local storage.
type Store struct {
	db          *sql.DB
	path        string
	marker      string
	clock       Clock
	auth        Authority
	adapters    map[Operation]Adapter
	incarnation int64
	recoveryMu  sync.Mutex
	commitHook  func(string) error
	writeMu     sync.Mutex
	broken      error // guarded by writeMu; only a new Open can recover it
}

// Open opens or creates the database at path. Admission is paused on every
// open; Resume lifts it after online revalidation. A database whose marker
// is missing, names another incarnation or records an unclean shutdown
// opens in quarantine.
func Open(ctx context.Context, path string, o Options) (*Store, error) {
	if o.Clock == nil || o.Authority == nil {
		return nil, fail(CodeInvalid, "open needs a clock and an authority")
	}
	path, err := canonicalStorePath(path)
	if err != nil {
		return nil, err
	}
	if o.Marker == "" {
		o.Marker = path + ".incarnation"
	}
	o.Marker, err = filepath.Abs(o.Marker)
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path), OmitHost: true}
	dsn := u.String() + "?_txlock=immediate&_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fail(CodeInvalid, "open: %v", err)
	}
	db.SetMaxOpenConns(4)
	s := &Store{db: db, path: path, marker: o.Marker, clock: o.Clock, auth: o.Authority, adapters: o.Adapters}
	if s.adapters == nil {
		s.adapters = map[Operation]Adapter{}
	}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	s.commitHook = o.commitHook
	if err := s.start(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close pauses admission, records a clean shutdown in the marker and
// closes the database.
func (s *Store) Close() error {
	ctx := context.Background()
	err := s.transact(ctx, true, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE service SET admission_paused=1 WHERE id=1`)
		return err
	})
	if cerr := s.db.Close(); err == nil {
		err = cerr
	}
	return err
}

// Status reports the service row.
func (s *Store) Status(ctx context.Context) (Status, error) {
	var st Status
	var paused, quarantine int
	err := s.tx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT schema_version, incarnation, admission_paused, quarantine, quarantine_why FROM service WHERE id=1`).
			Scan(&st.SchemaVersion, &st.Incarnation, &paused, &quarantine, &st.QuarantineWhy)
	})
	if err != nil {
		return st, err
	}
	st.AdmissionPaused = paused != 0
	st.Quarantine = quarantine != 0
	return st, nil
}

const schema = `
CREATE TABLE IF NOT EXISTS service (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  schema_version INTEGER NOT NULL,
  incarnation INTEGER NOT NULL,
  revision INTEGER NOT NULL DEFAULT 0,
  restore_uncertain INTEGER NOT NULL DEFAULT 0,
  admission_paused INTEGER NOT NULL,
  quarantine INTEGER NOT NULL,
  quarantine_why TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS jobs (
  id INTEGER PRIMARY KEY,
  account TEXT NOT NULL,
  parent INTEGER NOT NULL,
  depth INTEGER NOT NULL,
  requester TEXT NOT NULL,
  target TEXT NOT NULL,
  evidence TEXT NOT NULL,
  policy_version INTEGER NOT NULL,
  policy TEXT NOT NULL,
  grant_ref TEXT NOT NULL,
  grant_version INTEGER NOT NULL,
  grant_epoch INTEGER NOT NULL,
  grant_observed_at TEXT NOT NULL,
  state TEXT NOT NULL,
  wait TEXT NOT NULL,
  revision INTEGER NOT NULL,
  outcome TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS jobs_account ON jobs(account, state);
CREATE TABLE IF NOT EXISTS steps (
  id INTEGER PRIMARY KEY,
  job_id INTEGER NOT NULL REFERENCES jobs(id),
  key TEXT NOT NULL,
  capability TEXT NOT NULL,
  version INTEGER NOT NULL,
  depends_on TEXT NOT NULL,
  state TEXT NOT NULL,
  fence INTEGER NOT NULL,
  holder INTEGER NOT NULL,
  attempts INTEGER NOT NULL,
  UNIQUE(job_id, key)
);
CREATE TABLE IF NOT EXISTS attempts (
  id INTEGER PRIMARY KEY,
  job_id INTEGER NOT NULL REFERENCES jobs(id),
  step_id INTEGER NOT NULL REFERENCES steps(id),
  number INTEGER NOT NULL,
  runner TEXT NOT NULL,
  workspace TEXT NOT NULL,
  fence INTEGER NOT NULL,
  lease_deadline TEXT NOT NULL,
  state TEXT NOT NULL,
  containment TEXT NOT NULL,
  stop_requested TEXT NOT NULL,
  stop_acked TEXT NOT NULL,
  provider TEXT NOT NULL,
  model TEXT NOT NULL,
  effort TEXT NOT NULL,
  outcome TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  UNIQUE(job_id, workspace)
);
CREATE UNIQUE INDEX IF NOT EXISTS attempts_one_live ON attempts(step_id) WHERE containment = 'pending';
CREATE INDEX IF NOT EXISTS attempts_job ON attempts(job_id, containment);
CREATE TABLE IF NOT EXISTS reservations (
  id INTEGER PRIMARY KEY,
  account TEXT NOT NULL,
  job_id INTEGER NOT NULL REFERENCES jobs(id),
  step_id INTEGER NOT NULL,
  attempt_id INTEGER NOT NULL,
  action_id INTEGER NOT NULL,
  r_calls INTEGER NOT NULL, r_input INTEGER NOT NULL, r_output INTEGER NOT NULL, r_cost INTEGER NOT NULL,
  s_calls INTEGER NOT NULL, s_input INTEGER NOT NULL, s_output INTEGER NOT NULL, s_cost INTEGER NOT NULL,
  state TEXT NOT NULL,
  receipt_id TEXT NOT NULL,
  settled_by TEXT NOT NULL,
  created_at TEXT NOT NULL,
  settled_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS reservations_job ON reservations(job_id, state);
CREATE INDEX IF NOT EXISTS reservations_account ON reservations(account, state);
CREATE TABLE IF NOT EXISTS actions (
  id INTEGER PRIMARY KEY,
  job_id INTEGER NOT NULL REFERENCES jobs(id),
  step_id INTEGER NOT NULL,
  attempt_id INTEGER NOT NULL,
  fence INTEGER NOT NULL,
  key TEXT NOT NULL,
  operation TEXT NOT NULL,
  class TEXT NOT NULL,
  payload_hash TEXT NOT NULL,
  payload BLOB NOT NULL,
  state TEXT NOT NULL,
  reservation_id INTEGER NOT NULL,
  grant_ref TEXT NOT NULL,
  grant_version INTEGER NOT NULL,
  grant_epoch INTEGER NOT NULL,
  admitted_at TEXT NOT NULL,
  admission_ends TEXT NOT NULL,
  receipt TEXT NOT NULL,
  last_error TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  admitted_incarnation INTEGER NOT NULL DEFAULT 0,
  UNIQUE(job_id, key)
);
CREATE INDEX IF NOT EXISTS actions_state ON actions(state);
CREATE TABLE IF NOT EXISTS events (
  job_id INTEGER NOT NULL REFERENCES jobs(id),
  seq INTEGER NOT NULL,
  type TEXT NOT NULL,
  actor TEXT NOT NULL,
  payload BLOB NOT NULL,
  source_at TEXT NOT NULL,
  PRIMARY KEY(job_id, seq)
);
CREATE TABLE IF NOT EXISTS artifacts (
  id INTEGER PRIMARY KEY,
  job_id INTEGER NOT NULL REFERENCES jobs(id),
  step_id INTEGER NOT NULL,
  attempt_id INTEGER NOT NULL,
  fence INTEGER NOT NULL,
  role TEXT NOT NULL,
  hash TEXT NOT NULL,
  media_type TEXT NOT NULL,
  size INTEGER NOT NULL,
  provenance TEXT NOT NULL,
  payload BLOB NOT NULL,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS artifacts_job ON artifacts(job_id, role);
`

func (s *Store) migrate(ctx context.Context) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, schema); err != nil {
			return fail(CodeInvalid, "schema: %v", err)
		}
		var v int
		err := tx.QueryRowContext(ctx, `SELECT schema_version FROM service WHERE id=1`).Scan(&v)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			_, err = tx.ExecContext(ctx, `INSERT INTO service(id, schema_version, incarnation, admission_paused, quarantine, quarantine_why) VALUES (1, ?, 0, 1, 0, '')`, SchemaVersion)
			if err != nil {
				return fail(CodeInvalid, "service row: %v", err)
			}
		case err != nil:
			return fail(CodeInvalid, "service row: %v", err)
		case v > SchemaVersion:
			return fail(CodeStaleStore, "schema %d newer than %d", v, SchemaVersion)
		case v == 1:
			for _, statement := range []string{
				`ALTER TABLE service ADD COLUMN revision INTEGER NOT NULL DEFAULT 0`,
				`ALTER TABLE service ADD COLUMN restore_uncertain INTEGER NOT NULL DEFAULT 0`,
				`ALTER TABLE actions ADD COLUMN admitted_incarnation INTEGER NOT NULL DEFAULT 0`,
			} {
				if _, err := tx.ExecContext(ctx, statement); err != nil {
					return fail(CodeInvalid, "migration: %v", err)
				}
			}
			if _, err := tx.ExecContext(ctx, `UPDATE service SET schema_version=? WHERE id=1`, SchemaVersion); err != nil {
				return err
			}
		case v != SchemaVersion:
			return fail(CodeStaleStore, "unsupported schema %d", v)
		}
		return nil
	})
}

// start bumps the incarnation, pauses admission and decides quarantine
// from the marker outside the database.
func (s *Store) start(ctx context.Context) error {
	var next int64
	err := s.transaction(ctx, false, true, func(tx *sql.Tx) error {
		var inc, revision int64
		var previousRestore int
		if err := tx.QueryRowContext(ctx, `SELECT incarnation, revision, restore_uncertain FROM service WHERE id=1`).Scan(&inc, &revision, &previousRestore); err != nil {
			return err
		}
		why, restore := "", previousRestore
		mInc, mRevision, clean, markerErr := readMarker(s.marker)
		if inc == 0 {
			// Establish an empty predecessor before the first commit. A
			// crash during the first Open then has the same one-step gap.
			if errors.Is(markerErr, os.ErrNotExist) && revision == 0 {
				if err := writeMarker(s.marker, 0, 0, false); err != nil {
					return err
				}
				mInc, mRevision, markerErr = 0, 0, nil
			}
			if markerErr != nil || mInc != 0 || mRevision != 0 || revision != 0 {
				return fail(CodeStaleStore, "empty database has no matching empty witness")
			}
		} else {
			switch {
			case markerErr != nil:
				why, restore = "marker missing or unreadable: "+markerErr.Error(), 1
			case revision > 0 && mRevision == revision-1 && (mInc == inc || (inc > 0 && mInc == inc-1)):
				// SQL committed but its witness did not. Repair the witness
				// before another commit, so repeated crashes never widen the gap.
				if err := writeMarker(s.marker, inc, revision, false); err != nil {
					return err
				}
				why = "unclean shutdown after database commit"
			case mInc != inc || mRevision != revision:
				why, restore = fmt.Sprintf("marker position %d/%d, database %d/%d: restored snapshot", mInc, mRevision, inc, revision), 1
			case !clean:
				why = "unclean shutdown"
			}
		}
		if restore != 0 && why == "" {
			why = "restored history requires operator recovery"
		}
		var err error
		next, err = addChecked(max(inc, mInc), 1)
		if err != nil {
			return err
		}
		q := 0
		if why != "" {
			q = 1
		}
		if restore != 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE actions SET state='uncertain', last_error='restored intent may have executed after snapshot' WHERE state='intent'`); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE service SET incarnation=?, admission_paused=1, quarantine=?, quarantine_why=?, restore_uncertain=? WHERE id=1`, next, q, why, restore)
		return err
	})
	if err == nil {
		s.incarnation = next
	}
	return err
}

func readMarker(path string) (int64, int64, bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, false, err
	}
	inc, revision := int64(-1), int64(-1)
	clean := false
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return 0, 0, false, fmt.Errorf("invalid marker line")
		}
		switch key {
		case "incarnation":
			inc, err = strconv.ParseInt(value, 10, 64)
		case "revision":
			revision, err = strconv.ParseInt(value, 10, 64)
		case "clean":
			clean, err = strconv.ParseBool(value)
		}
		if err != nil {
			return 0, 0, false, err
		}
	}
	if inc < 0 || revision < 0 {
		return 0, 0, false, fmt.Errorf("marker has no valid position")
	}
	return inc, revision, clean, nil
}

func writeMarker(path string, inc, revision int64, clean bool) error {
	tmp := path + ".tmp"
	body := fmt.Sprintf("incarnation=%d\nclean=%t\nrevision=%d\n", inc, clean, revision)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fail(CodeInvalid, "marker: %v", err)
	}
	if err := os.WriteFile(tmp, []byte(body), 0o600); err != nil {
		return fail(CodeInvalid, "marker: %v", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fail(CodeInvalid, "marker: %v", err)
	}
	return nil
}

// A successful operation commits SQL and then publishes the same position
// externally, under one process-shared guard. A failed witness write poisons
// this handle. Thus a crash leaves either equal positions or exactly one
// unpublished commit; start repairs that gap before advancing again.
// Reads also advance the position in this bounded prototype.
func (s *Store) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	return s.transact(ctx, false, fn)
}

func (s *Store) transact(ctx context.Context, clean bool, fn func(*sql.Tx) error) error {
	return s.transaction(ctx, clean, s.incarnation != 0, fn)
}

func (s *Store) transaction(ctx context.Context, clean, witnessed bool, fn func(*sql.Tx) error) error {
	return s.withStoreGuard(ctx, func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fail(CodeInvalid, "begin: %v", err)
		}
		defer tx.Rollback()
		if s.incarnation != 0 {
			var current, revision int64
			if err := tx.QueryRowContext(ctx, `SELECT incarnation, revision FROM service WHERE id=1`).Scan(&current, &revision); err != nil {
				return err
			}
			if current != s.incarnation {
				return fail(CodeStaleStore, "incarnation %d replaced by %d", s.incarnation, current)
			}
			mInc, mRevision, _, err := readMarker(s.marker)
			if err != nil || mInc != current || mRevision != revision {
				s.broken = fail(CodeStaleStore, "database and witness differ; reopen for recovery")
				return s.broken
			}
		}
		if err := fn(tx); err != nil {
			return err
		}
		var inc, revision int64
		if witnessed {
			if err := tx.QueryRowContext(ctx, `SELECT incarnation, revision FROM service WHERE id=1`).Scan(&inc, &revision); err != nil {
				return err
			}
			revision, err = addChecked(revision, 1)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE service SET revision=? WHERE id=1`, revision); err != nil {
				return err
			}
		}
		if s.commitHook != nil {
			if err := s.commitHook("before_commit"); err != nil {
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			s.broken = err // a commit error may leave its outcome unknown
			return fail(CodeInvalid, "commit: %v", err)
		}
		if s.commitHook != nil {
			if err := s.commitHook("after_commit"); err != nil {
				s.broken = err
				return err
			}
		}
		if witnessed {
			if err := writeMarker(s.marker, inc, revision, clean); err != nil {
				s.broken = err
				return err
			}
		}
		return nil
	})
}

// admissionOpen fails closed while the service is paused or quarantined.
func admissionOpen(ctx context.Context, tx *sql.Tx) error {
	var paused, quarantine int
	var why string
	if err := tx.QueryRowContext(ctx, `SELECT admission_paused, quarantine, quarantine_why FROM service WHERE id=1`).Scan(&paused, &quarantine, &why); err != nil {
		return fail(CodeInvalid, "service row: %v", err)
	}
	if quarantine != 0 {
		return fail(CodeAdmissionPaused, "quarantine: %s", why)
	}
	if paused != 0 {
		return fail(CodeAdmissionPaused, "admission paused until resume")
	}
	return nil
}

// Time columns are RFC3339Nano UTC text; the zero time is the empty string.
func ts(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func parseTS(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}
