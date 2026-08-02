// Package registry is the host's control DB — the set of routes a deployment
// host serves and how to reach each. Deliberately separate from any app's own
// database: it holds routing + lifecycle state, never app data.
//
// Ported from titogo internal/carlos/registry.go (which carries three fixes
// over Eleven's registry.go: busy_timeout before WAL, List on a fresh
// connection, and — in the edge — first-fingerprint reload), with Eleven's
// activator columns (hibernate, canary, replication, next_due) and the
// platform's placement columns (app, pool, region, channel, addr) restored.
package registry

import (
	"database/sql"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type Registry struct {
	sql  *sql.DB
	path string
}

// Route is one host a deployment serves: an app instance the platform
// lifecycle-manages (kind "instance"), a sibling service it only proxies
// (kind "service"), or a served file tree (kind "static").
type Route struct {
	Host string
	// Slug is the app-account short name usable on a root domain. Empty =
	// subdomain-only.
	Slug   string
	Kind   string // instance | service | static
	Socket string // unix socket upstream; wins over Addr when both set
	Addr   string // TCP upstream host:port — whole-app tenants (Kass v1)
	Status string // pending|creating|starting|issuing|ready|failed

	LastError   string
	DBPath      string
	Version     string
	PrevVersion string

	App     string // which app's releases this route runs
	Pool    string // placement pool ("" = shared)
	Region  string // residency region code ("" = unconstrained)
	Channel string // release channel this route follows ("" = stable)

	Hibernate   bool
	Canary      bool
	Replication string // "" | "stream" | "batched" | "daily"
	NextDue     int64
	StatusNamed bool // publish this route's app by name on the status page — the app's own opt-in

	// Backing is who owns the instance's process: "" = an exec child of the
	// agent (the activator spawns live/<host> itself — the Eleven shape), or
	// BackingUnit = a carlos-app@<host> systemd unit (whole-app tenants:
	// DynamicUser, StateDirectory) that the activator drives via systemctl.
	Backing string

	CreatedAt int64
}

// BackingUnit marks a route whose process is a carlos-app@<host> systemd unit
// rather than an exec child of the agent. The empty string stays the exec
// default so pre-existing rows keep today's behavior byte-identical.
const BackingUnit = "unit"

func Open(path string) (*Registry, error) {
	d, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	// One writer at a time keeps WAL happy.
	d.SetMaxOpenConns(1)
	// busy_timeout FIRST: two processes open this DB concurrently (the edge
	// starting while `carlos add` runs), and journal_mode=WAL takes a lock —
	// with no timeout set yet it fails immediately with SQLITE_BUSY.
	for _, p := range []string{
		"PRAGMA busy_timeout=5000",
		"PRAGMA journal_mode=WAL",
		"PRAGMA synchronous=NORMAL",
	} {
		if _, err := d.Exec(p); err != nil {
			return nil, err
		}
	}
	r := &Registry{sql: d, path: path}
	if err := r.migrate(); err != nil {
		return nil, err
	}
	return r, nil
}

// Path returns the file the registry was opened from.
func (r *Registry) Path() string { return r.path }

// migrate is additive (CREATE TABLE IF NOT EXISTS), so deploying new code
// over an existing registry is always safe. New columns go in the ALTER list —
// the "duplicate column" error is swallowed so the list stays idempotent.
func (r *Registry) migrate() error {
	if _, err := r.sql.Exec(`
CREATE TABLE IF NOT EXISTS routes (
  host         TEXT PRIMARY KEY,
  kind         TEXT NOT NULL,
  socket       TEXT NOT NULL DEFAULT '',
  status       TEXT NOT NULL DEFAULT 'ready',
  last_error   TEXT NOT NULL DEFAULT '',
  db_path      TEXT NOT NULL DEFAULT '',
  version      TEXT NOT NULL DEFAULT '',
  prev_version TEXT NOT NULL DEFAULT '',
  created_at   INTEGER NOT NULL
);`); err != nil {
		return err
	}
	for _, stmt := range []string{
		`ALTER TABLE routes ADD COLUMN slug TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE routes ADD COLUMN addr TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE routes ADD COLUMN app TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE routes ADD COLUMN pool TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE routes ADD COLUMN region TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE routes ADD COLUMN channel TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE routes ADD COLUMN hibernate INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE routes ADD COLUMN canary INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE routes ADD COLUMN replication TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE routes ADD COLUMN next_due INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE routes ADD COLUMN backing TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE routes ADD COLUMN status_named INTEGER NOT NULL DEFAULT 0`,
	} {
		if _, err := r.sql.Exec(stmt); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	return nil
}

const routeCols = `host, slug, kind, socket, addr, status, last_error, db_path,
version, prev_version, app, pool, region, channel, hibernate, canary,
replication, next_due, backing, status_named, created_at`

func scanRoute(scan func(...any) error) (Route, error) {
	var t Route
	var hib, can, sn int
	err := scan(&t.Host, &t.Slug, &t.Kind, &t.Socket, &t.Addr, &t.Status,
		&t.LastError, &t.DBPath, &t.Version, &t.PrevVersion, &t.App, &t.Pool,
		&t.Region, &t.Channel, &hib, &can, &t.Replication, &t.NextDue, &t.Backing,
		&sn, &t.CreatedAt)
	t.Hibernate = hib != 0
	t.Canary = can != 0
	t.StatusNamed = sn != 0
	return t, err
}

// List returns every route, ordered by host, over a FRESH connection — not
// the long-lived pool. modernc/sqlite's long-lived connections can serve a
// stale WAL snapshot for commits made by OTHER processes; a Reload built on a
// stale List sticks permanently because the fingerprint watcher, already
// matching, never retriggers. (Observed live in titogo, 2026-07-25.) List is
// reload-rare, so the ~1ms open cost is nothing.
func (r *Registry) List() ([]Route, error) {
	db, err := sql.Open("sqlite", r.path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	// busy_timeout only: the DB is already WAL, and this connection only reads.
	if _, err := db.Exec("PRAGMA busy_timeout=5000"); err != nil {
		return nil, err
	}
	rows, err := db.Query(`SELECT ` + routeCols + ` FROM routes ORDER BY host`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Route
	for rows.Next() {
		t, err := scanRoute(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Get returns the route for host, or (nil, nil) if there is none.
func (r *Registry) Get(host string) (*Route, error) {
	row := r.sql.QueryRow(`SELECT `+routeCols+` FROM routes WHERE host = ?`, host)
	t, err := scanRoute(row.Scan)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// Delete removes a route by host (data-safe: it stops routing the host but
// never touches its DB).
func (r *Registry) Delete(host string) error {
	_, err := r.sql.Exec(`DELETE FROM routes WHERE host = ?`, host)
	return err
}

// Upsert inserts or updates a route by host.
func (r *Registry) Upsert(t Route) error {
	if t.CreatedAt == 0 {
		t.CreatedAt = time.Now().Unix()
	}
	if t.Status == "" {
		t.Status = "ready"
	}
	if t.Kind == "" {
		t.Kind = "instance"
	}
	b2i := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	_, err := r.sql.Exec(`
INSERT INTO routes (`+routeCols+`)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(host) DO UPDATE SET
  slug=excluded.slug, kind=excluded.kind, socket=excluded.socket,
  addr=excluded.addr, status=excluded.status, last_error=excluded.last_error,
  db_path=excluded.db_path, version=excluded.version,
  prev_version=excluded.prev_version, app=excluded.app, pool=excluded.pool,
  region=excluded.region, channel=excluded.channel,
  hibernate=excluded.hibernate, canary=excluded.canary,
  replication=excluded.replication, next_due=excluded.next_due,
  backing=excluded.backing, status_named=excluded.status_named`,
		t.Host, t.Slug, t.Kind, t.Socket, t.Addr, t.Status, t.LastError,
		t.DBPath, t.Version, t.PrevVersion, t.App, t.Pool, t.Region, t.Channel,
		b2i(t.Hibernate), b2i(t.Canary), t.Replication, t.NextDue, t.Backing,
		b2i(t.StatusNamed), t.CreatedAt)
	return err
}

// SetVersions records a host's current + previous version as a narrow UPDATE,
// so a slow deploy's read-modify-write can never clobber concurrent writes to
// other columns.
func (r *Registry) SetVersions(host, ver, prev string) error {
	_, err := r.sql.Exec(`UPDATE routes SET version = ?, prev_version = ? WHERE host = ?`, ver, prev, host)
	return err
}

// SetHibernate flips the per-host hibernation opt-in as a narrow UPDATE.
func (r *Registry) SetHibernate(host string, on bool) error {
	v := 0
	if on {
		v = 1
	}
	_, err := r.sql.Exec(`UPDATE routes SET hibernate = ? WHERE host = ?`, v, host)
	return err
}

// SetNextDue records the earliest server-side scheduled work for a host, so
// the activator can wake a sleeping instance for its own schedule. 0 = none.
func (r *Registry) SetNextDue(host string, due int64) error {
	_, err := r.sql.Exec(`UPDATE routes SET next_due = ? WHERE host = ?`, due, host)
	return err
}

// DueInstances returns hibernatable instance routes whose next_due has
// arrived (0 means no schedule and never matches).
func (r *Registry) DueInstances(now int64) ([]Route, error) {
	rows, err := r.sql.Query(`SELECT `+routeCols+` FROM routes
WHERE kind = 'instance' AND next_due > 0 AND next_due <= ? ORDER BY host`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Route
	for rows.Next() {
		t, err := scanRoute(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Fingerprint summarizes the route table over a fresh connection, for the
// edge's cheap change poll. It must change on any row insert/delete and on
// the column writes reloads care about; it must see other processes' commits
// (fresh connection, same WAL-snapshot quirk as List).
func (r *Registry) Fingerprint() (string, error) {
	db, err := sql.Open("sqlite", r.path)
	if err != nil {
		return "", err
	}
	defer db.Close()
	if _, err := db.Exec("PRAGMA busy_timeout=5000"); err != nil {
		return "", err
	}
	var fp string
	err = db.QueryRow(`
SELECT COUNT(*) || ':' || COALESCE(MAX(rowid),0) || ':' ||
       COALESCE(SUM(rowid*17 + LENGTH(status)*3 + LENGTH(socket) + LENGTH(addr)
                 + LENGTH(version)*5 + hibernate*7 + LENGTH(channel)
                 + LENGTH(backing)*11),0)
FROM routes`).Scan(&fp)
	return fp, err
}
