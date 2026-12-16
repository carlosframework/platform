package host

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"

	"github.com/carlosframework/platform/internal/demo"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// Only the authenticated assignment stream may initialize an identity. Traffic
// never inserts rows. The small assignment tombstone survives counter purge so
// retries cannot reset an allowance or resurrect a retired lifetime.
type demoTrafficStore struct {
	db     *sql.DB
	failed atomic.Bool
}

// counter is s as the edge's demo.TrafficCounter: a nil interface, never a
// typed nil, when the box has no traffic store.
func (s *demoTrafficStore) counter() demo.TrafficCounter {
	if s == nil {
		return nil
	}
	return s
}

func openDemoTraffic(path string) (*demoTrafficStore, error) {
	if !filepath.IsAbs(path) {
		return nil, demo.ErrTrafficUnavailable
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	if err = f.Chmod(0600); err != nil {
		f.Close()
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	q := u.Query()
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(FULL)")
	q.Add("_pragma", "foreign_keys(ON)")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &demoTrafficStore{db: db}
	_, err = db.Exec(`
 CREATE TABLE IF NOT EXISTS demo_control (id INTEGER PRIMARY KEY CHECK(id=1), revision INTEGER NOT NULL, state BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS demo_assignments (
 demo_id TEXT NOT NULL, lifetime TEXT NOT NULL, host TEXT NOT NULL UNIQUE,
 request_cap INTEGER NOT NULL CHECK(request_cap BETWEEN 1 AND 1000000),
 byte_cap INTEGER NOT NULL CHECK(byte_cap BETWEEN 1 AND 10000000000),
 terminal INTEGER NOT NULL DEFAULT 0 CHECK(terminal IN (0,1)),
 PRIMARY KEY(demo_id,lifetime), UNIQUE(demo_id));
 CREATE TABLE IF NOT EXISTS demo_traffic (
 demo_id TEXT NOT NULL,lifetime TEXT NOT NULL,
 requests INTEGER NOT NULL DEFAULT 0 CHECK(typeof(requests)='integer' AND requests>=0),
 body_bytes INTEGER NOT NULL DEFAULT 0 CHECK(typeof(body_bytes)='integer' AND body_bytes>=0),
 PRIMARY KEY(demo_id,lifetime),
 FOREIGN KEY(demo_id,lifetime) REFERENCES demo_assignments(demo_id,lifetime));`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}
func (s *demoTrafficStore) Close() error { return s.db.Close() }

// BEGIN IMMEDIATE serializes read/check/update across all database handles.
// Returning success requires COMMIT, including SQLite's FULL sync, to succeed.
func (s *demoTrafficStore) transaction(ctx context.Context, f func(*sql.Conn) error) error {
	if s == nil || s.db == nil {
		return demo.ErrTrafficUnavailable
	}
	c, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	// BEGIN can take effect before the driver reports cancellation. Always
	// clean up the connection, including when BEGIN returns an error.
	defer c.ExecContext(context.Background(), "ROLLBACK")
	if _, err = c.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	if err = f(c); err != nil {
		return err
	}
	_, err = c.ExecContext(context.WithoutCancel(ctx), "COMMIT")
	return err
}
func validTrafficIdentity(id demo.TrafficIdentity) bool {
	return id.ID != "" && id.Lifetime != "" && demo.ValidDomain(id.Host)
}

func (s *demoTrafficStore) Initialize(ctx context.Context, id demo.TrafficIdentity, caps demo.TrafficCaps) error {
	if !validTrafficIdentity(id) || !caps.Valid() {
		return demo.ErrTrafficUnavailable
	}
	return s.transaction(ctx, func(c *sql.Conn) error {
		var host string
		var requests, bytes int64
		var terminal int
		err := c.QueryRowContext(ctx, `SELECT host,request_cap,byte_cap,terminal FROM demo_assignments WHERE demo_id=? AND lifetime=?`, id.ID, id.Lifetime).Scan(&host, &requests, &bytes, &terminal)
		if err == nil {
			if host != id.Host || requests != caps.Requests || bytes != caps.BodyBytes || terminal != 0 {
				return demo.ErrTrafficUnavailable
			}
			var exists int
			if err = c.QueryRowContext(ctx, `SELECT 1 FROM demo_traffic WHERE demo_id=? AND lifetime=?`, id.ID, id.Lifetime).Scan(&exists); err != nil {
				return err
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err = c.ExecContext(ctx, `INSERT INTO demo_assignments(demo_id,lifetime,host,request_cap,byte_cap) VALUES(?,?,?,?,?)`, id.ID, id.Lifetime, id.Host, caps.Requests, caps.BodyBytes); err != nil {
			return err
		}
		_, err = c.ExecContext(ctx, `INSERT INTO demo_traffic(demo_id,lifetime) VALUES(?,?)`, id.ID, id.Lifetime)
		return err
	})
}

func (s *demoTrafficStore) debit(ctx context.Context, id demo.TrafficIdentity, n int64, admit bool) (int64, error) {
	if s == nil || s.failed.Load() || !validTrafficIdentity(id) || n < 0 {
		return 0, demo.ErrTrafficUnavailable
	}
	var spent int64
	err := s.transaction(ctx, func(c *sql.Conn) error {
		if s.failed.Load() {
			return demo.ErrTrafficUnavailable
		}
		// Once BEGIN succeeds, finish the debit and FULL-sync commit even if
		// the client leaves. A cancelled caller receives no output allowance.
		txnCtx := context.WithoutCancel(ctx)
		var host string
		var requests, bytes, rc, bc int64
		var terminal int
		err := c.QueryRowContext(txnCtx, `SELECT a.host,t.requests,t.body_bytes,a.request_cap,a.byte_cap,a.terminal FROM demo_assignments a JOIN demo_traffic t USING(demo_id,lifetime) WHERE a.demo_id=? AND a.lifetime=?`, id.ID, id.Lifetime).Scan(&host, &requests, &bytes, &rc, &bc, &terminal)
		if err != nil {
			return err
		}
		if host != id.Host || terminal != 0 || !(demo.TrafficCaps{Requests: rc, BodyBytes: bc}).Valid() || requests < 0 || requests > rc || bytes < 0 || bytes > bc {
			return demo.ErrTrafficUnavailable
		}
		if bytes == bc || admit && requests == rc {
			return demo.ErrTrafficLimit
		}
		if admit {
			requests++
		} else {
			spent = min(n, bc-bytes)
			bytes += spent
		}
		_, err = c.ExecContext(txnCtx, `UPDATE demo_traffic SET requests=?,body_bytes=? WHERE demo_id=? AND lifetime=?`, requests, bytes, id.ID, id.Lifetime)
		return err
	})
	if err != nil {
		if demoTrafficStorageFault(err) {
			s.failed.Store(true)
		}
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return spent, nil
}

// Only SQLite storage failures poison traffic. Cancellation, interruption and
// lock contention refuse this attempt without disabling unrelated lifetimes.
func demoTrafficStorageFault(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var dbErr *sqlite.Error
	if !errors.As(err, &dbErr) {
		return false
	}
	switch dbErr.Code() & 0xff {
	case sqlite3.SQLITE_IOERR, sqlite3.SQLITE_CORRUPT, sqlite3.SQLITE_NOTADB,
		sqlite3.SQLITE_FULL, sqlite3.SQLITE_READONLY, sqlite3.SQLITE_CANTOPEN,
		sqlite3.SQLITE_CONSTRAINT:
		return true
	}
	return false
}

func (s *demoTrafficStore) Admit(ctx context.Context, id demo.TrafficIdentity) error {
	_, err := s.debit(ctx, id, 0, true)
	return err
}
func (s *demoTrafficStore) DebitBytes(ctx context.Context, id demo.TrafficIdentity, n int64) (int64, error) {
	return s.debit(ctx, id, n, false)
}

// The caller first fences and drains the edge's responses and retires the
// local app. Deletion and the permanent refusal commit in one transaction.
func (s *demoTrafficStore) Purge(ctx context.Context, id demo.TrafficIdentity) error {
	if !validTrafficIdentity(id) {
		return demo.ErrTrafficUnavailable
	}
	return s.transaction(ctx, func(c *sql.Conn) error {
		var host string
		err := c.QueryRowContext(ctx, `SELECT host FROM demo_assignments WHERE demo_id=? AND lifetime=?`, id.ID, id.Lifetime).Scan(&host)
		if errors.Is(err, sql.ErrNoRows) {
			// A demo created before traffic protection has no counters to remove.
			// Still remember retirement, so assignment replay cannot create them.
			_, err = c.ExecContext(ctx, `INSERT INTO demo_assignments(demo_id,lifetime,host,request_cap,byte_cap,terminal) VALUES(?,?,?,?,?,1)`, id.ID, id.Lifetime, id.Host, demo.DefaultRequestCap, demo.DefaultBandwidthCapBytes)
			return err
		}
		if err != nil {
			return err
		}
		if host != id.Host {
			return demo.ErrTrafficUnavailable
		}
		if _, err = c.ExecContext(ctx, `UPDATE demo_assignments SET terminal=1 WHERE demo_id=? AND lifetime=?`, id.ID, id.Lifetime); err != nil {
			return err
		}
		_, err = c.ExecContext(ctx, `DELETE FROM demo_traffic WHERE demo_id=? AND lifetime=?`, id.ID, id.Lifetime)
		return err
	})
}

func (s *demoTrafficStore) checkAssignment(ctx context.Context, id demo.TrafficIdentity, caps demo.TrafficCaps) error {
	var host string
	var rc, bc int64
	var terminal int
	err := s.db.QueryRowContext(ctx, `SELECT a.host,a.request_cap,a.byte_cap,a.terminal FROM demo_assignments a JOIN demo_traffic t USING(demo_id,lifetime) WHERE a.demo_id=? AND a.lifetime=?`, id.ID, id.Lifetime).Scan(&host, &rc, &bc, &terminal)
	if err != nil {
		return err
	}
	if host != id.Host || rc != caps.Requests || bc != caps.BodyBytes || terminal != 0 {
		return demo.ErrTrafficUnavailable
	}
	return nil
}

// Fence preserves totals until purge, but permanently refuses this lifetime.
func (s *demoTrafficStore) Fence(ctx context.Context, id demo.TrafficIdentity) error {
	if !validTrafficIdentity(id) {
		return demo.ErrTrafficUnavailable
	}
	return s.transaction(ctx, func(c *sql.Conn) error {
		_, err := c.ExecContext(ctx, `INSERT INTO demo_assignments(demo_id,lifetime,host,request_cap,byte_cap,terminal) VALUES(?,?,?,?,?,1) ON CONFLICT(demo_id,lifetime) DO UPDATE SET terminal=1 WHERE host=excluded.host`, id.ID, id.Lifetime, id.Host, demo.DefaultRequestCap, demo.DefaultBandwidthCapBytes)
		return err
	})
}
