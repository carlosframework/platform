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
	"fmt"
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
	// Environment is the named config bundle this route is wired to ("" =
	// the app's default bundle, config.json, alone — see
	// internal/appconfig.LoadMerged). Independent of Channel: channel is
	// how mature a build is, environment is what glue it's wired to
	// (2026-08-02-pipelines-design.md §2/§4a).
	//
	// Written INTENTIONALLY only by `carlos route -environment` (cli.go's
	// runRoute), through the narrow setters below (SetEnvironment,
	// SetEnvironments, SetChannelsAndEnvironments). An earlier revision of
	// this comment claimed that was the only writer at all; it was wrong —
	// every full-row Upsert (`carlos add`, reconcile.go's two mint paths)
	// also writes this column, and did so with the zero value, silently
	// unbinding a route on re-add or re-mint (2026-08-02 review, IMPORTANT
	// 3). Upsert now preserves a non-empty existing value instead; see its
	// doc comment. Clearing therefore has exactly one door: `-environment -`.
	//
	// Platform+Canary routes are refused by `carlos route -environment`
	// (platformCanaryOwnedRow, cli.go) for the same structural reason
	// Channel is: the reconciler owns those rows and re-Upserts them
	// whenever its `followed` check goes false. Upsert's preservation makes
	// that survivable rather than silent, but a column the reconciler
	// rebuilds is not one this verb should be handing an operator.
	Environment string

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

	// Platform marks a route the domains reconcile pass minted
	// (<app>.<sqid>.<apps-domain>). Only platform routes are ever
	// auto-removed by reconciliation; custom domains are operator/owner
	// property and never touched.
	Platform bool
	// Provisioned marks a route the instance-provisioning reconcile pass
	// (internal/provision) minted from a bucket instance record. Only
	// provisioned routes are ever auto-removed by that pass — the same
	// authority rule Platform carries for the domains pass, kept as a
	// SEPARATE flag because Platform means "alias to another route's
	// upstream" to three consumers (config sync, upstream picking, apex
	// candidacy) and a provisioned instance is the opposite: it owns a
	// process.
	//
	// Because it carries AUTHORITY, false is not a value a full-row Upsert
	// may impose: `carlos add` on a provisioned host would otherwise revoke
	// the pass's removal right permanently (the environment precedent, with
	// worse stakes — see Upsert). Upsert preserves an existing true; the
	// only clear is the row's own deletion, which is what the removal phase
	// does anyway.
	Provisioned bool
	// Seed is the app's first-boot init argv as a JSON array (e.g.
	// ["seed"]), materialized from the app's instances.json by the
	// provision pass; "" = no seed. Run by the activator only on a wake
	// where restore-on-miss found no replica (backend_exec.go).
	//
	// Same preservation rule as Provisioned and for the same reason: a
	// full-row Upsert from a caller that knows nothing about seeding must
	// not erase one, so Upsert keeps a non-empty existing value and SetSeed
	// (the provision pass's narrow converge) is the only door that clears
	// it — which it must be able to do, for a manifest whose seed was
	// removed.
	Seed string
	// DNSStatus is the last DNS health verdict for this host: "pointing"
	// (resolves to a deployment edge IP), "elsewhere", or "" — unknown, the
	// honest answer for a resolver failure, never a guess.
	DNSStatus    string
	DNSCheckedAt int64 // unix seconds of the last DNS check; 0 = never checked
	// CertExpiresAt is the NotAfter of the host's cached ACME cert, unix
	// seconds; 0 = no cert known (absent or unparseable — unknown, not "bad").
	CertExpiresAt int64
	// Account is the app→account linkage carried on the route rows
	// (consistent with the registry's route-centric shape); "" displays as
	// the built-in "ops" account.
	Account string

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

// Close releases the long-lived handle. Long-running processes (edge, agent,
// console) deliberately never call this — they hold one handle for the
// process lifetime — but a test that rebuilds a registry file from scratch
// must be able to let go of it first.
func (r *Registry) Close() error { return r.sql.Close() }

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
		`ALTER TABLE routes ADD COLUMN platform INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE routes ADD COLUMN dns_status TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE routes ADD COLUMN dns_checked_at INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE routes ADD COLUMN cert_expires_at INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE routes ADD COLUMN account TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE routes ADD COLUMN environment TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE routes ADD COLUMN provisioned INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE routes ADD COLUMN seed TEXT NOT NULL DEFAULT ''`,
	} {
		if _, err := r.sql.Exec(stmt); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	return r.migrateAccounts()
}

// migrateAccounts brings the accounts table to its multi-account shape:
//
//	id INTEGER PRIMARY KEY (supplied by the caller, NOT autoincrement)
//	sqid TEXT (the frozen encoder over that id — the account's public identity)
//	name TEXT (free text, deliberately NOT unique — see the spec: identity is
//	           the sqid, so there is nothing to squat)
//
// The pre-multi-account shape was `(id INTEGER PRIMARY KEY AUTOINCREMENT,
// name TEXT UNIQUE NOT NULL)`, and its rows are exactly the bug this change
// fixes: ids assigned in bucket-listing order, so a rebuild re-homed every
// platform domain. That table is also a pure MATERIALIZATION — every row
// except the pinned ops row is re-derived from the bucket's own
// accounts/<sqid>/account.json manifests on the next reconcile pass, and it
// holds no truth of its own. So the legacy shape is dropped and rebuilt
// rather than ALTERed: carrying the rows forward would preserve wrong ids,
// and carrying the UNIQUE(name) constraint forward would refuse two accounts
// that are both legitimately called "Blog". This is the one deliberate
// exception to the additive-only migration rule, and it is safe precisely
// because there is nothing here to lose.
func (r *Registry) migrateAccounts() error {
	legacy, err := r.accountsTableIsLegacy()
	if err != nil {
		return err
	}
	if legacy {
		if _, err := r.sql.Exec(`DROP TABLE accounts`); err != nil {
			return err
		}
	}
	if _, err := r.sql.Exec(`
CREATE TABLE IF NOT EXISTS accounts (
  id   INTEGER PRIMARY KEY,
  sqid TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL DEFAULT ''
);`); err != nil {
		return err
	}
	// PARTIAL unique index: real sqids are unique, but a row that predates the
	// sqid column (sqid '') must not collide with another such row — an
	// unmigrated registry has to open before it can be re-materialized.
	if _, err := r.sql.Exec(
		`CREATE UNIQUE INDEX IF NOT EXISTS accounts_sqid ON accounts (sqid) WHERE sqid != ''`); err != nil {
		return err
	}
	// Account #1 is "ops" — the deployment operator's built-in account, created
	// by migration with a PINNED id so its sqid ("bab") is identical on every
	// deployment ever bootstrapped. INSERT OR IGNORE keeps re-runs (every Open
	// migrates) idempotent, and never overwrites a rename.
	_, err = r.sql.Exec(`INSERT OR IGNORE INTO accounts (id, sqid, name) VALUES (1, 'bab', 'ops')`)
	return err
}

// accountsTableIsLegacy reports whether an accounts table exists WITHOUT the
// sqid column — i.e. the pre-multi-account shape.
func (r *Registry) accountsTableIsLegacy() (bool, error) {
	rows, err := r.sql.Query(`PRAGMA table_info(accounts)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	exists, hasSqid := false, false
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		exists = true
		if name == "sqid" {
			hasSqid = true
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return exists && !hasSqid, nil
}

// Account is one tenancy root: a console-minted id, its frozen sqid (the
// public identity in every platform domain and every bucket key), and a
// human name that is deliberately not unique.
type Account struct {
	ID   int64
	Sqid string
	Name string
}

// PutAccount materializes an account the BUCKET already decided on —
// idempotent upsert BY ID. The registry never assigns an account id: the id
// arrives from accounts/<sqid>/account.json (or, for ops, from migration),
// which is what makes account identity survive a registry rebuild and be
// identical on every box in a deployment.
func (r *Registry) PutAccount(id int64, sqid, name string) error {
	_, err := r.sql.Exec(`INSERT INTO accounts (id, sqid, name) VALUES (?, ?, ?)
ON CONFLICT(id) DO UPDATE SET sqid = excluded.sqid, name = excluded.name`, id, sqid, name)
	return err
}

// DeleteAccount drops a retired account's row. Called only by the reconcile
// pass, for a manifest the bucket has tombstoned — the bucket decides, this
// follows. Idempotent: an account already gone is a success, because the
// caller's goal is "not here", not "I removed it".
//
// Routes are deliberately untouched. An account cannot be deleted while it
// holds apps, so there should be none; if some route still names this sqid,
// silently unhooking it would take a live site down to tidy up a listing.
// The ops account is pinned and never deletable. The id is duplicated here
// rather than imported from domains.ReservedAccountID because the dependency
// runs the other way — domains imports registry — and a constant is a cheaper
// thing to keep in step than a cycle is to break.
func (r *Registry) DeleteAccount(sqid string) error {
	_, err := r.sql.Exec(`DELETE FROM accounts WHERE sqid = ? AND id != ?`, sqid, opsAccountID)
	return err
}

const opsAccountID = 1

// AccountBySqid resolves an account's public identity to its id and name, or
// (0, "", nil) when absent — "no such account" is an answer, not an error.
func (r *Registry) AccountBySqid(sqid string) (int64, string, error) {
	var id int64
	var name string
	err := r.sql.QueryRow(`SELECT id, name FROM accounts WHERE sqid = ?`, sqid).Scan(&id, &name)
	if err == sql.ErrNoRows {
		return 0, "", nil
	}
	if err != nil {
		return 0, "", err
	}
	return id, name, nil
}

// Accounts returns every materialized account, ordered by id (so ops is
// always first).
func (r *Registry) Accounts() ([]Account, error) {
	rows, err := r.sql.Query(`SELECT id, sqid, name FROM accounts ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Account
	for rows.Next() {
		var a Account
		if err := rows.Scan(&a.ID, &a.Sqid, &a.Name); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

const routeCols = `host, slug, kind, socket, addr, status, last_error, db_path,
version, prev_version, app, pool, region, channel, hibernate, canary,
replication, next_due, backing, status_named, platform, dns_status,
dns_checked_at, cert_expires_at, account, environment, provisioned, seed,
created_at`

func scanRoute(scan func(...any) error) (Route, error) {
	var t Route
	var hib, can, sn, plat, prov int
	err := scan(&t.Host, &t.Slug, &t.Kind, &t.Socket, &t.Addr, &t.Status,
		&t.LastError, &t.DBPath, &t.Version, &t.PrevVersion, &t.App, &t.Pool,
		&t.Region, &t.Channel, &hib, &can, &t.Replication, &t.NextDue, &t.Backing,
		&sn, &plat, &t.DNSStatus, &t.DNSCheckedAt, &t.CertExpiresAt, &t.Account,
		&t.Environment, &prov, &t.Seed, &t.CreatedAt)
	t.Hibernate = hib != 0
	t.Canary = can != 0
	t.StatusNamed = sn != 0
	t.Platform = plat != 0
	t.Provisioned = prov != 0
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

// Upsert inserts or updates a route by host. Three columns are deliberately
// not plain overwrites — `environment`, `provisioned` and `seed` all keep
// the existing row's value when the incoming Route carries the zero one.
//
// The reason is the same for all three, and it is structural: a full-row
// Upsert caller (`carlos add`, the domains reconciler's two mint paths, the
// provision pass's mint) builds its Route from what IT knows, and none of
// them knows about the columns another feature owns. `environment` was the
// first to be caught (2026-08-02 review, IMPORTANT 3): a plain
// excluded.environment silently unbound a route on any re-add or re-mint,
// and the next config sync rendered the default bundle over its env file and
// restarted its unit. `provisioned` and `seed` are the same trap with worse
// stakes — `carlos add` on a provisioned host would write provisioned=0,
// and the reconcile pass would then lose removal authority over that route
// FOREVER: deleting the bucket record could no longer retire it, and only a
// human noticing would.
//
// An explicit non-zero value still wins in every case; clearing keeps
// exactly one door per column, none of which goes through Upsert:
// SetEnvironment (`carlos route -environment -`), SetSeed, and for
// `provisioned` the row's own deletion.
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
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(host) DO UPDATE SET
  slug=excluded.slug, kind=excluded.kind, socket=excluded.socket,
  addr=excluded.addr, status=excluded.status, last_error=excluded.last_error,
  db_path=excluded.db_path, version=excluded.version,
  prev_version=excluded.prev_version, app=excluded.app, pool=excluded.pool,
  region=excluded.region, channel=excluded.channel,
  hibernate=excluded.hibernate, canary=excluded.canary,
  replication=excluded.replication, next_due=excluded.next_due,
  backing=excluded.backing, status_named=excluded.status_named,
  platform=excluded.platform, dns_status=excluded.dns_status,
  dns_checked_at=excluded.dns_checked_at,
  cert_expires_at=excluded.cert_expires_at, account=excluded.account,
  environment=CASE WHEN excluded.environment = '' THEN routes.environment ELSE excluded.environment END,
  provisioned=CASE WHEN excluded.provisioned = 0 THEN routes.provisioned ELSE excluded.provisioned END,
  seed=CASE WHEN excluded.seed = '' THEN routes.seed ELSE excluded.seed END`,
		t.Host, t.Slug, t.Kind, t.Socket, t.Addr, t.Status, t.LastError,
		t.DBPath, t.Version, t.PrevVersion, t.App, t.Pool, t.Region, t.Channel,
		b2i(t.Hibernate), b2i(t.Canary), t.Replication, t.NextDue, t.Backing,
		b2i(t.StatusNamed), b2i(t.Platform), t.DNSStatus, t.DNSCheckedAt,
		t.CertExpiresAt, t.Account, t.Environment, b2i(t.Provisioned), t.Seed,
		t.CreatedAt)
	return err
}

// SetAccount stamps a route's app→account linkage as a narrow UPDATE — the
// reconcile pass re-stamps this every tick from the bucket manifests, and a
// read-modify-write Upsert racing a deploy's SetVersions (or the activator's
// SetNextDue) would clobber those columns.
func (r *Registry) SetAccount(host, account string) error {
	_, err := r.sql.Exec(`UPDATE routes SET account = ? WHERE host = ?`, account, host)
	return err
}

// SetChannel repoints a route's release-channel subscription as a narrow
// UPDATE (same rationale as SetAccount: a read-modify-write Upsert racing a
// deploy's SetVersions or the activator's SetNextDue would clobber those
// columns). Unlike SetAccount it errors when no row matched, so `carlos
// route` can report an unknown host rather than silently doing nothing — this
// is the one setter a human types a hostname into directly.
func (r *Registry) SetChannel(host, channel string) error {
	res, err := r.sql.Exec(`UPDATE routes SET channel = ? WHERE host = ?`, channel, host)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("no route for host %q", host)
	}
	return nil
}

// SetChannels repoints every host in hosts to channel as ONE transaction —
// every row moves or none do. `carlos route -app` uses this for its bulk
// form: the caller runs every route's safety-rail check to completion FIRST
// (see cli.go's runRoute), and only once every route has cleared it does it
// call this to write. Without that, a check-then-write-per-route loop can
// leave an app split across two channels the moment one route mid-batch
// fails the rail (or the process dies mid-loop) — an app that is meant to
// move as one unit (Tito's eighteen routes off canary/platform-adoption)
// must never be left half-moved. Same "error on an unmatched host" contract
// as SetChannel, but any single failure rolls the whole batch back.
func (r *Registry) SetChannels(hosts []string, channel string) error {
	if len(hosts) == 0 {
		return nil
	}
	tx, err := r.sql.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(`UPDATE routes SET channel = ? WHERE host = ?`)
	if err != nil {
		tx.Rollback()
		return err
	}
	for _, h := range hosts {
		res, err := stmt.Exec(channel, h)
		if err != nil {
			stmt.Close()
			tx.Rollback()
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			stmt.Close()
			tx.Rollback()
			return err
		}
		if n == 0 {
			stmt.Close()
			tx.Rollback()
			return fmt.Errorf("no route for host %q", h)
		}
	}
	stmt.Close()
	return tx.Commit()
}

// SetEnvironment repoints a route's named-environment binding as a narrow
// UPDATE — same rationale and same "error on an unmatched host" contract as
// SetChannel (a human types a hostname into `carlos route -environment`
// directly, and a silent no-op on a typo would be worse than a refusal).
// env == "" clears the binding back to the app's default bundle alone; the
// CLI's "-environment -" sentinel resolves to that before calling here, so
// this function itself has no notion of "clear" beyond writing "".
func (r *Registry) SetEnvironment(host, env string) error {
	res, err := r.sql.Exec(`UPDATE routes SET environment = ? WHERE host = ?`, env, host)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("no route for host %q", host)
	}
	return nil
}

// SetEnvironments is SetEnvironment's bulk sibling, mirroring SetChannels:
// one transaction across every host in hosts, so `carlos route -app
// -environment` can never leave an app split across two environments the
// moment one route mid-batch fails — the caller (cli.go's runRoute) runs
// every route's existence-rail check to completion FIRST, and only once
// every route has cleared it does it call this to write.
func (r *Registry) SetEnvironments(hosts []string, env string) error {
	if len(hosts) == 0 {
		return nil
	}
	tx, err := r.sql.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(`UPDATE routes SET environment = ? WHERE host = ?`)
	if err != nil {
		tx.Rollback()
		return err
	}
	for _, h := range hosts {
		res, err := stmt.Exec(env, h)
		if err != nil {
			stmt.Close()
			tx.Rollback()
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			stmt.Close()
			tx.Rollback()
			return err
		}
		if n == 0 {
			stmt.Close()
			tx.Rollback()
			return fmt.Errorf("no route for host %q", h)
		}
	}
	stmt.Close()
	return tx.Commit()
}

// SetChannelsAndEnvironments is SetChannels and SetEnvironments' combined
// sibling for `carlos route -channel X -environment Y`: BOTH columns, for
// every host in hosts, in ONE transaction — so a combined move can never
// commit the channel repoint and then fail the environment repoint (or vice
// versa), leaving a route split between the two writes the caller asked for
// as a single atomic change. Same all-or-nothing contract as its two
// single-column siblings; the caller (runRoute) has already run both rails'
// checks to completion before this is called.
func (r *Registry) SetChannelsAndEnvironments(hosts []string, channel, env string) error {
	if len(hosts) == 0 {
		return nil
	}
	tx, err := r.sql.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(`UPDATE routes SET channel = ?, environment = ? WHERE host = ?`)
	if err != nil {
		tx.Rollback()
		return err
	}
	for _, h := range hosts {
		res, err := stmt.Exec(channel, env, h)
		if err != nil {
			stmt.Close()
			tx.Rollback()
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			stmt.Close()
			tx.Rollback()
			return err
		}
		if n == 0 {
			stmt.Close()
			tx.Rollback()
			return fmt.Errorf("no route for host %q", h)
		}
	}
	stmt.Close()
	return tx.Commit()
}

// SetDNSStatus stamps a route's DNS health verdict + check time, narrowly
// (same rationale as SetAccount; this lands every few minutes on every host).
func (r *Registry) SetDNSStatus(host, status string, checkedAt int64) error {
	_, err := r.sql.Exec(`UPDATE routes SET dns_status = ?, dns_checked_at = ? WHERE host = ?`, status, checkedAt, host)
	return err
}

// SetCertExpiresAt stamps a route's cached-cert NotAfter, narrowly. 0 =
// unknown (no cert in the cache, or one we couldn't parse).
func (r *Registry) SetCertExpiresAt(host string, at int64) error {
	_, err := r.sql.Exec(`UPDATE routes SET cert_expires_at = ? WHERE host = ?`, at, host)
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

// SetSeed stamps a route's first-boot init argv as a narrow UPDATE — same
// rationale as SetAccount (a read-modify-write Upsert racing a deploy's
// SetVersions or the activator's SetNextDue would clobber it). Unlike
// SetAccount it errors when no row matched (the SetChannel contract): the
// instance-provisioning reconcile pass re-stamps this every tick and must
// notice a row that vanished under it rather than silently doing nothing.
func (r *Registry) SetSeed(host, seed string) error {
	res, err := r.sql.Exec(`UPDATE routes SET seed = ? WHERE host = ?`, seed, host)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("no route for host %q", host)
	}
	return nil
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
