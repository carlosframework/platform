package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strings"
	"time"
)

// The operator pages' reads (/fleet, /fleet/people, /fleet/people/{address},
// /fleet/activity), with
// their column and indexes, kept here so the feature is one file to read.
//
// Every statement below is a package-level constant so that
// TestOperatorQueryPlans can EXPLAIN QUERY PLAN exactly what runs and hold
// each to its intended access pattern: no correlated subquery anywhere, no
// sort of a whole result, and the time-window counts on their indexes.

// migrateOperatorPages adds users.last_seen and the indexes the operator
// reads use. Safe on a live console.db: the ALTER adds a column with a
// constant default (SQLite rewrites no rows for it), and every index is
// CREATE INDEX IF NOT EXISTS, built once and skipped after. A console rolled
// back to an earlier release opens the database unchanged: it never names
// the column, and SQLite maintains the indexes for it.
func (s *Store) migrateOperatorPages() error {
	// When the person was last seen, Unix seconds; 0 = never since the
	// column landed. Written at most once an hour per person (TouchLastSeen).
	if _, err := s.db.Exec(`ALTER TABLE users ADD COLUMN last_seen INTEGER NOT NULL DEFAULT 0;`); err != nil &&
		!strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	for _, stmt := range []string{
		`CREATE INDEX IF NOT EXISTS audit_by_time ON audit (created_at);`,
		`CREATE INDEX IF NOT EXISTS audit_by_account ON audit (account_id, id);`,
		`CREATE INDEX IF NOT EXISTS sessions_by_time ON sessions (created_at, address);`,
		`CREATE INDEX IF NOT EXISTS users_by_created ON users (created_at);`,
		`CREATE INDEX IF NOT EXISTS users_by_last_seen ON users (last_seen);`,
		`CREATE INDEX IF NOT EXISTS memberships_by_address ON memberships (address, added_at);`,
		`CREATE INDEX IF NOT EXISTS apps_by_creator ON apps (created_by);`,
		`CREATE INDEX IF NOT EXISTS audit_by_action ON audit (action, id);`,
		// One person's rows, newest first: the person page and Activity's
		// ?who= filter. audit.address is the actor.
		`CREATE INDEX IF NOT EXISTS audit_by_actor ON audit (address, id);`,
		// Each app's newest deploy (opSQLDirDeploys): the deploys alone, in
		// app order, so the directory's read groups them as it goes.
		// action is last to keep the index covering: SQLite tests the
		// condition again on each entry and would read the row for it.
		`CREATE INDEX IF NOT EXISTS audit_by_deploy ON audit (account_id, app, id, action) WHERE ` + opDeploysOnly + `;`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

// deployActions are the audit actions a deploy writes (server.go and
// apicli.go's promote and rollback doors).
var deployActions = []string{"promote", "rollback"}

// opDeploysOnly is deployActions as SQL: audit_by_deploy's condition, which
// a query must repeat, with the same literals, to use that index.
const opDeploysOnly = `action IN ('promote', 'rollback')`

const opDay = 24 * 60 * 60

const (
	opSQLPeopleTotal    = `SELECT COUNT(*) FROM users`
	opSQLPeopleMatching = `SELECT COUNT(*) FROM users WHERE address LIKE ?1 ESCAPE '\'`
	// Active in a window: seen in it, or signed in during it. Set-based: the
	// two halves are index range reads, and the UNION (a MERGE on this
	// SQLite, each half sorted by address) holds only the addresses in the
	// window. INDEXED BY keeps the users half on its range: left to itself
	// the planner walks every user in address order for the merge.
	opSQLActive = `SELECT COUNT(*) FROM (SELECT address FROM users INDEXED BY users_by_last_seen WHERE last_seen >= ?1
UNION SELECT address FROM sessions WHERE created_at >= ?1)`
	opSQLNewPeople   = `SELECT COUNT(*) FROM users WHERE created_at >= ?1 AND created_at < ?2`
	opSQLNewAccounts = `SELECT COUNT(*) FROM accounts WHERE created_at >= ?1 AND created_at < ?2`
	opSQLApps        = `SELECT COUNT(*), COALESCE(SUM(created_at >= ?1 AND created_at < ?2), 0) FROM apps WHERE deleted_at = 0`
	// Deploys since a time. The unary + keeps the action test off
	// audit_by_action, which would walk every deploy ever made: the day's
	// rows are the small set, read through audit_by_time.
	opSQLDeploys = `SELECT COUNT(*), COUNT(DISTINCT account_id || '/' || app) FROM audit
WHERE created_at >= ?1 AND +action IN (?2, ?3)`
	opSQLPerDay = `SELECT (created_at - ?1) / 86400, COUNT(*) FROM users
WHERE created_at >= ?1 AND created_at < ?2 GROUP BY 1`

	// The people lists. The page is cut first, in users_by_created order,
	// and materialized; each relationship is then counted on its own for
	// the page's people only, so memberships and apps never multiply:
	// held is their live memberships (memberships_by_address, then accounts
	// by id), made their live apps (apps_by_creator). The first account is
	// the bare column beside held's one MIN(): the live membership with the
	// earliest (added_at, account_id). The page is put back in order in Go
	// (scanPeople), which keeps a sort of the page out of the SQL. CROSS
	// JOIN is SQLite's way of fixing the loop order: page outside, so each
	// lookup is an index search per page row, never a walk of the whole
	// table in GROUP BY order with page as an automatic index.
	opSQLPersonPage    = `WITH page AS MATERIALIZED (`
	opSQLPersonLookups = `),
held AS (SELECT memberships.address AS address, COUNT(*) AS n,
    MIN(printf('%020d %020d', memberships.added_at, memberships.account_id)) AS k, accounts.name AS first
  FROM page CROSS JOIN memberships ON memberships.address = page.address
  CROSS JOIN accounts ON accounts.id = memberships.account_id AND accounts.deleted_at = 0
  GROUP BY memberships.address),
made AS (SELECT apps.created_by AS address, COUNT(*) AS n
  FROM page CROSS JOIN apps ON apps.created_by = page.address AND apps.deleted_at = 0
  GROUP BY apps.created_by)
SELECT page.address, page.created_at, page.last_seen, COALESCE(held.n, 0), held.k, held.first, COALESCE(made.n, 0)
FROM page
LEFT JOIN held ON held.address = page.address
LEFT JOIN made ON made.address = page.address`
	opSQLNewestPeople = opSQLPersonPage + `SELECT address, created_at, last_seen FROM users
ORDER BY created_at DESC, address LIMIT ?1` + opSQLPersonLookups
	opSQLPeoplePage = opSQLPersonPage + `SELECT address, created_at, last_seen FROM users
WHERE ?1 = '' OR address LIKE ?2 ESCAPE '\'
ORDER BY created_at DESC, address LIMIT ?3 OFFSET ?4` + opSQLPersonLookups

	// The people list for `carlos operator people` (?1 joined since, ?3
	// the search and ?5 the domain as LIKE patterns, each off when the
	// argument before it is ''): the same page and lookups, walked on
	// users_by_created from the newest down to ?1.
	opSQLPeopleFilter = `FROM users WHERE created_at >= ?1
  AND (?2 = '' OR address LIKE ?3 ESCAPE '\') AND (?4 = '' OR address LIKE ?5 ESCAPE '\')`
	opSQLPeopleFilteredTotal = `SELECT COUNT(*) ` + opSQLPeopleFilter
	opSQLPeopleFiltered      = opSQLPersonPage + `SELECT address, created_at, last_seen ` + opSQLPeopleFilter + `
ORDER BY created_at DESC, address LIMIT ?6 OFFSET ?7` + opSQLPersonLookups

	// The accounts list: live accounts, newest first. An account id is
	// minted as the highest seen plus one (domains.NextAccountID), so id
	// order is creation order and needs no sort. As for people, the page is
	// cut first and each relationship counted on its own: live (apps) and
	// crew (members), so the two never multiply. AccountsPage puts the page
	// back in id order in Go.
	opSQLAccountsTotal = `SELECT COUNT(*) FROM accounts
WHERE deleted_at = 0 AND (?1 = '' OR name LIKE ?2 ESCAPE '\' OR sqid LIKE ?2 ESCAPE '\')`
	opSQLAccountsPage = `WITH page AS MATERIALIZED (SELECT id, sqid, name, created_at FROM accounts
  WHERE deleted_at = 0 AND (?1 = '' OR name LIKE ?2 ESCAPE '\' OR sqid LIKE ?2 ESCAPE '\')
  ORDER BY id DESC LIMIT ?3 OFFSET ?4),
live AS (SELECT apps.account_id AS id, COUNT(*) AS n
  FROM page CROSS JOIN apps ON apps.account_id = page.id AND apps.deleted_at = 0
  GROUP BY apps.account_id),
crew AS (SELECT memberships.account_id AS id, COUNT(*) AS n
  FROM page CROSS JOIN memberships ON memberships.account_id = page.id
  GROUP BY memberships.account_id)
SELECT page.id, page.sqid, page.name, page.created_at, COALESCE(account_plans.plan, ''),
  COALESCE(live.n, 0), COALESCE(crew.n, 0)
FROM page
LEFT JOIN account_plans ON account_plans.account_id = page.id
LEFT JOIN live ON live.id = page.id
LEFT JOIN crew ON crew.id = page.id`

	// One account for `carlos operator account`, deleted or not, with its
	// members, and the live apps of some accounts (?1, a JSON array of
	// ids), each with its newest deploy when that is no older than the app
	// (opSQLDeployedApps says why). Go puts each list in order.
	opSQLAccountDetail = `SELECT accounts.id, accounts.sqid, accounts.name, accounts.created_at, accounts.deleted_at, COALESCE(account_plans.plan, '')
FROM accounts LEFT JOIN account_plans ON account_plans.account_id = accounts.id WHERE accounts.sqid = ?1`
	opSQLAccountMembers = `SELECT memberships.address, memberships.role, memberships.added_at, COALESCE(users.last_seen, 0)
FROM memberships LEFT JOIN users ON users.address = memberships.address WHERE memberships.account_id = ?1`
	opSQLAppsOf = `WITH live AS MATERIALIZED (SELECT accounts.sqid AS sqid, accounts.name AS name, apps.account_id AS account, apps.app AS app,
    apps.created_at AS created, apps.demo_id AS demo, apps.linked_link_id AS link, apps.expires_at AS expires
  FROM json_each(?1) AS asked CROSS JOIN accounts ON accounts.id = asked.value AND accounts.deleted_at = 0
  CROSS JOIN apps ON apps.account_id = accounts.id AND apps.deleted_at = 0),
last AS MATERIALIZED (SELECT live.account AS account, live.app AS app, MAX(audit.id) AS id
  FROM live CROSS JOIN audit INDEXED BY audit_by_deploy
    ON audit.` + opDeploysOnly + ` AND audit.account_id = live.account AND audit.app = live.app
  GROUP BY live.account, live.app)
SELECT live.account, live.sqid, live.name, live.app, live.created, live.demo, live.link, live.expires,
  COALESCE(audit.created_at, 0), COALESCE(audit.address, ''), COALESCE(audit.detail, '')
FROM live LEFT JOIN last ON last.account = live.account AND last.app = live.app
LEFT JOIN audit ON audit.id = last.id AND audit.created_at >= live.created`

	opSQLAccountBySqid = `SELECT id, sqid, name, deleted_at FROM accounts WHERE sqid = ?1`

	// One person (/fleet/people/{address}): their users row by its primary
	// key; the live apps they created (apps_by_creator); and their live
	// accounts, each with their role, its plan and its live apps. As for the
	// lists, the memberships are cut first (memberships_by_address) and the
	// apps counted for those accounts only. OperatorPerson puts the accounts
	// in membership order in Go.
	opSQLPerson     = `SELECT address, created_at, last_seen FROM users WHERE address = ?1`
	opSQLPersonMade = `SELECT COUNT(*) FROM apps WHERE created_by = ?1 AND deleted_at = 0`
	opSQLPersonHeld = `WITH held AS MATERIALIZED (SELECT account_id AS id, role, added_at FROM memberships WHERE address = ?1),
live AS (SELECT apps.account_id AS id, COUNT(*) AS n
  FROM held CROSS JOIN apps ON apps.account_id = held.id AND apps.deleted_at = 0
  GROUP BY apps.account_id)
SELECT accounts.id, accounts.sqid, accounts.name, held.role, held.added_at,
  COALESCE(account_plans.plan, ''), COALESCE(live.n, 0)
FROM held
CROSS JOIN accounts ON accounts.id = held.id AND accounts.deleted_at = 0
LEFT JOIN account_plans ON account_plans.account_id = held.id
LEFT JOIN live ON live.id = held.id`
	opSQLTouchLastSeen = `UPDATE users SET last_seen = ?1 WHERE address = ?2 AND last_seen < ?3`

	// The activity feed, newest first by audit.id, one statement per filter
	// shape. Each walks an index in id order and stops at the limit, so none
	// sorts. The account name and sqid come from a LEFT JOIN that keeps
	// deleted accounts and rows with no account.
	opSQLFeedColumns = `SELECT audit.id, audit.created_at, audit.address, COALESCE(accounts.name, ''),
  COALESCE(accounts.sqid, ''), audit.app, audit.action, audit.detail
FROM audit LEFT JOIN accounts ON accounts.id = audit.account_id
`
	// The lowest id of any row stored since ?1, from audit_by_time alone:
	// nothing older by id can be newer by time (ActivityFeedSince). The + stops
	// MIN walking the primary key from the oldest row.
	opSQLFeedFloor  = `SELECT COALESCE(MIN(+id), 0) FROM audit WHERE created_at >= ?1`
	opSQLFeedAll    = opSQLFeedColumns + `ORDER BY audit.id DESC LIMIT ?1`
	opSQLFeedBefore = opSQLFeedColumns + `WHERE audit.id < ?1 ORDER BY audit.id DESC LIMIT ?2`
	// One account: audit_by_account. The action tests (?3, a JSON array)
	// are made on each row, with + keeping them off audit_by_action.
	opSQLFeedAccount        = opSQLFeedColumns + `WHERE audit.account_id = ?1 AND audit.id < ?2 ORDER BY audit.id DESC LIMIT ?3`
	opSQLFeedAccountActions = opSQLFeedColumns + `WHERE audit.account_id = ?1 AND audit.id < ?2
  AND +audit.action IN (SELECT value FROM json_each(?3)) ORDER BY audit.id DESC LIMIT ?4`
	opSQLFeedAccountOther = opSQLFeedColumns + `WHERE audit.account_id = ?1 AND audit.id < ?2
  AND +audit.action NOT IN (SELECT value FROM json_each(?3)) ORDER BY audit.id DESC LIMIT ?4`
	// One action, every account: audit_by_action. ActivityFeed runs it once
	// per action and merges, so a rare kind never walks the whole table.
	opSQLFeedAction = opSQLFeedColumns + `WHERE audit.action = ?1 AND audit.id < ?2 ORDER BY audit.id DESC LIMIT ?3`
	// Everything but some actions (the "other" kind, most rows): the
	// primary key, with the exclusion made on each row.
	opSQLFeedOther       = opSQLFeedColumns + `WHERE audit.action NOT IN (SELECT value FROM json_each(?1)) ORDER BY audit.id DESC LIMIT ?2`
	opSQLFeedOtherBefore = opSQLFeedColumns + `WHERE audit.id < ?1
  AND audit.action NOT IN (SELECT value FROM json_each(?2)) ORDER BY audit.id DESC LIMIT ?3`
	// One person: audit_by_actor. The account (?3, 0 for every account)
	// and the action tests are made on each row, with + keeping them off
	// audit_by_account and audit_by_action.
	opSQLFeedActor = opSQLFeedColumns + `WHERE audit.address = ?1 AND audit.id < ?2
  AND (?3 = 0 OR +audit.account_id = ?3) ORDER BY audit.id DESC LIMIT ?4`
	opSQLFeedActorActions = opSQLFeedColumns + `WHERE audit.address = ?1 AND audit.id < ?2
  AND (?3 = 0 OR +audit.account_id = ?3)
  AND +audit.action IN (SELECT value FROM json_each(?4)) ORDER BY audit.id DESC LIMIT ?5`
	opSQLFeedActorOther = opSQLFeedColumns + `WHERE audit.address = ?1 AND audit.id < ?2
  AND (?3 = 0 OR +audit.account_id = ?3)
  AND +audit.action NOT IN (SELECT value FROM json_each(?4)) ORDER BY audit.id DESC LIMIT ?5`

	// The directory (/fleet/accounts and /fleet/apps, opdirectory.go): every
	// live account with its plan, every owner, every live app and each
	// app's newest deploy, read whole in one transaction and joined in Go.
	// No ORDER BY: Go sorts. Each is one pass over its table, so the page
	// costs one row per account, membership and app.
	opSQLDirAccounts = `SELECT accounts.id, accounts.sqid, accounts.name, accounts.created_at, COALESCE(account_plans.plan, '')
FROM accounts LEFT JOIN account_plans ON account_plans.account_id = accounts.id
WHERE accounts.deleted_at = 0`
	opSQLDirOwners = `SELECT account_id, address FROM memberships WHERE role = 'owner'`
	opSQLDirApps   = `SELECT account_id, app, created_at, created_by, demo_id, linked_link_id, expires_at, restoring
FROM apps WHERE deleted_at = 0`
	// The newest deploy of each app. The CTE reads
	// audit_by_deploy only (it is covering), one index entry per deploy
	// ever made and no table row; the outer join reads one audit row per
	// app by its primary key. A stored per-app "last deploy" would make it
	// constant, but that is new stored data, left for a later release.
	opSQLDirDeploys = `WITH last AS MATERIALIZED (SELECT MAX(id) AS id FROM audit INDEXED BY audit_by_deploy
  WHERE ` + opDeploysOnly + ` GROUP BY account_id, app)
SELECT audit.id, audit.account_id, audit.app, audit.address, audit.detail, audit.created_at
FROM last CROSS JOIN audit ON audit.id = last.id`
	// The same two facts for a few named apps (?1, a JSON array of
	// [sqid, app] pairs): what each is, and its newest
	// deploy when that is no older than the app. Each pair is looked up by
	// its keys; audit_by_deploy gives its deploys without a table row.
	opSQLDeployedApps = `WITH asked AS MATERIALIZED (SELECT json_extract(value, '$[0]') AS sqid, json_extract(value, '$[1]') AS app FROM json_each(?1)),
live AS MATERIALIZED (SELECT accounts.sqid AS sqid, apps.account_id AS account, apps.app AS app, apps.created_at AS created,
    apps.demo_id AS demo, apps.linked_link_id AS link
  FROM asked CROSS JOIN accounts ON accounts.sqid = asked.sqid AND accounts.deleted_at = 0
  CROSS JOIN apps ON apps.account_id = accounts.id AND apps.app = asked.app AND apps.deleted_at = 0),
last AS MATERIALIZED (SELECT live.sqid AS sqid, live.app AS app, live.created AS created, live.demo AS demo, live.link AS link, MAX(audit.id) AS id
  FROM live CROSS JOIN audit INDEXED BY audit_by_deploy
    ON audit.` + opDeploysOnly + ` AND audit.account_id = live.account AND audit.app = live.app
  GROUP BY live.account, live.app)
SELECT last.sqid, last.app, last.demo, last.link, audit.created_at
FROM last CROSS JOIN audit ON audit.id = last.id AND audit.created_at >= last.created`
)

// OperatorAccount is an account row as an operator page sees it, deleted
// or not.
type OperatorAccount struct {
	ID         int64
	Sqid, Name string
	Deleted    bool
}

// OperatorAccountBySqid returns the account row with that sqid whatever its
// deleted_at, or (nil, nil) when there is no row. It is for operator pages
// only (the activity feed's account filter, where a deleted account's
// history is still history) and must never back a member-facing lookup:
// those use AccountBySqid, which hides a tombstoned account.
func (s *Store) OperatorAccountBySqid(sqid string) (*OperatorAccount, error) {
	return s.OperatorAccountBySqidContext(context.Background(), sqid)
}

// OperatorAccountBySqidContext is OperatorAccountBySqid for a caller with a
// request to follow.
func (s *Store) OperatorAccountBySqidContext(ctx context.Context, sqid string) (*OperatorAccount, error) {
	var a OperatorAccount
	var deleted int64
	err := s.db.QueryRowContext(ctx, opSQLAccountBySqid, sqid).Scan(&a.ID, &a.Sqid, &a.Name, &deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	a.Deleted = deleted != 0
	return &a, nil
}

// Path is the account's row on /fleet/accounts.
func (a PersonAccount) Path() string { return opAccountHref(a.Sqid) }

// Path is the account's row on /fleet/accounts.
func (a AccountRow) Path() string { return opAccountHref(a.Sqid) }

// AccountPath is the account's row on /fleet/accounts; "" when the row
// names no account.
func (r FeedRow) AccountPath() string {
	if r.AccountSqid == "" {
		return ""
	}
	return opAccountHref(r.AccountSqid)
}

// PersonAccount is one live account a person is a member of, on the
// person page.
type PersonAccount struct {
	ID               int64
	Sqid, Name, Role string
	Plan             string // "" when the account has no plan row
	Apps             int    // the account's live apps
	Added            time.Time
}

// PersonDetail is one person as the person page sees them.
type PersonDetail struct {
	Address          string
	Joined, LastSeen time.Time // LastSeen zero when never seen
	Apps             int       // live apps they created
	Accounts         []PersonAccount
}

// OperatorPerson is the person whose users row has exactly that address, or
// (nil, nil) when there is none. It only reads. Their accounts are in the
// order they joined them (added_at, then account id).
func (s *Store) OperatorPerson(ctx context.Context, address string) (*PersonDetail, error) {
	var p PersonDetail
	var joined, seen int64
	err := s.db.QueryRowContext(ctx, opSQLPerson, address).Scan(&p.Address, &joined, &seen)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p.Joined, p.LastSeen = time.Unix(joined, 0).UTC(), timeOrZero(seen)
	if err := s.db.QueryRowContext(ctx, opSQLPersonMade, p.Address).Scan(&p.Apps); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, opSQLPersonHeld, p.Address)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var a PersonAccount
		var added int64
		if err := rows.Scan(&a.ID, &a.Sqid, &a.Name, &a.Role, &added, &a.Plan, &a.Apps); err != nil {
			return nil, err
		}
		a.Added = time.Unix(added, 0).UTC()
		p.Accounts = append(p.Accounts, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(p.Accounts, func(i, j int) bool {
		if !p.Accounts[i].Added.Equal(p.Accounts[j].Added) {
			return p.Accounts[i].Added.Before(p.Accounts[j].Added)
		}
		return p.Accounts[i].ID < p.Accounts[j].ID
	})
	return &p, nil
}

// TouchLastSeen records that address was seen at now. It never moves
// last_seen backwards and never creates a users row.
func (s *Store) TouchLastSeen(ctx context.Context, address string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, opSQLTouchLastSeen, now.Unix(), address, now.Unix())
	return err
}

// OperatorCounts is the dashboard's headline numbers.
type OperatorCounts struct {
	People, Active30, Active7, ActiveToday int
	NewPeople7, NewPeoplePrev7             int
	NewAccounts7, NewAccountsPrev7         int
	Apps, NewApps7                         int
	DeploysToday, DeployApps               int
}

// opMidnight is the UTC midnight that starts now's day.
func opMidnight(now time.Time) time.Time {
	y, m, d := now.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// OperatorCounts counts people, accounts, apps and deploys in the
// dashboard's windows, all UTC: "this week" is the 7 × 24 h up to now, "last
// week" the 7 × 24 h before it, "today" since UTC midnight. Active means
// seen in the window or signed in during it. New accounts count deleted ones
// too; apps count live rows only.
func (s *Store) OperatorCounts(now time.Time) (OperatorCounts, error) {
	var c OperatorCounts
	if len(deployActions) != 2 {
		return c, errors.New("console: opSQLDeploys takes two deploy actions")
	}
	n := now.Unix()
	end := n + 1 // up to and including now
	week, prev := n-7*opDay, n-14*opDay
	today := opMidnight(now).Unix()
	for _, q := range []struct {
		dst  []any
		sql  string
		args []any
	}{
		{[]any{&c.People}, opSQLPeopleTotal, nil},
		{[]any{&c.Active30}, opSQLActive, []any{n - 30*opDay}},
		{[]any{&c.Active7}, opSQLActive, []any{week}},
		{[]any{&c.ActiveToday}, opSQLActive, []any{today}},
		{[]any{&c.NewPeople7}, opSQLNewPeople, []any{week, end}},
		{[]any{&c.NewPeoplePrev7}, opSQLNewPeople, []any{prev, week}},
		{[]any{&c.NewAccounts7}, opSQLNewAccounts, []any{week, end}},
		{[]any{&c.NewAccountsPrev7}, opSQLNewAccounts, []any{prev, week}},
		{[]any{&c.Apps, &c.NewApps7}, opSQLApps, []any{week, end}},
		{[]any{&c.DeploysToday, &c.DeployApps}, opSQLDeploys, []any{today, deployActions[0], deployActions[1]}},
	} {
		if err := s.db.QueryRow(q.sql, q.args...).Scan(q.dst...); err != nil {
			return OperatorCounts{}, err
		}
	}
	return c, nil
}

// DayCount is one UTC day's count.
type DayCount struct {
	Day time.Time
	N   int
}

// NewPeoplePerDay is the number of people who joined on each of the last
// days UTC days, oldest first and today last, with days nobody joined
// filled as zero. A row created after now is not counted.
func (s *Store) NewPeoplePerDay(now time.Time, days int) ([]DayCount, error) {
	if days <= 0 {
		return nil, nil
	}
	first := opMidnight(now).AddDate(0, 0, -(days - 1))
	out := make([]DayCount, days)
	for i := range out {
		out[i].Day = first.AddDate(0, 0, i)
	}
	rows, err := s.db.Query(opSQLPerDay, first.Unix(), now.Unix()+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var day int64
		var n int
		if err := rows.Scan(&day, &n); err != nil {
			return nil, err
		}
		if day >= 0 && day < int64(days) {
			out[day].N = n
		}
	}
	return out, rows.Err()
}

// PersonRow is one person on the operator people lists.
type PersonRow struct {
	Address          string
	Joined, LastSeen time.Time // LastSeen zero when never seen
	Accounts         int       // live accounts they are a member of
	FirstAccount     string    // the earliest live membership's account name; "" for none
	Apps             int       // live apps they created
}

func scanPeople(rows *sql.Rows) ([]PersonRow, error) {
	defer rows.Close()
	var out []PersonRow
	for rows.Next() {
		var p PersonRow
		var joined, seen int64
		var key, first sql.NullString
		if err := rows.Scan(&p.Address, &joined, &seen, &p.Accounts, &key, &first, &p.Apps); err != nil {
			return nil, err
		}
		p.Joined = time.Unix(joined, 0).UTC()
		p.LastSeen = timeOrZero(seen)
		if key.Valid {
			p.FirstAccount = first.String
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Joined.Equal(out[j].Joined) {
			return out[i].Joined.After(out[j].Joined)
		}
		return out[i].Address < out[j].Address
	})
	return out, nil
}

// NewestPeople is the limit most recently joined people, newest first, ties
// by address.
func (s *Store) NewestPeople(limit int) ([]PersonRow, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := s.db.Query(opSQLNewestPeople, limit)
	if err != nil {
		return nil, err
	}
	return scanPeople(rows)
}

// opContains is a LIKE pattern matching q literally anywhere: '\' is the
// escape character, and q's own '\', '%' and '_' are escaped.
func opContains(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(q) + "%"
}

// PeoplePage is one page of people whose address contains q (literally;
// "" for everyone), newest first, with the number of people matching.
func (s *Store) PeoplePage(q string, offset, limit int) ([]PersonRow, int, error) {
	if offset < 0 {
		offset = 0
	}
	pattern := opContains(q)
	var total int
	var err error
	if q == "" {
		err = s.db.QueryRow(opSQLPeopleTotal).Scan(&total)
	} else {
		err = s.db.QueryRow(opSQLPeopleMatching, pattern).Scan(&total)
	}
	if err != nil {
		return nil, 0, err
	}
	if limit <= 0 {
		return nil, total, nil
	}
	rows, err := s.db.Query(opSQLPeoplePage, q, pattern, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	people, err := scanPeople(rows)
	return people, total, err
}

// AccountRow is one live account on the operator accounts list.
type AccountRow struct {
	ID               int64
	Sqid, Name, Plan string // Plan "" when the account has no plan row
	Created          time.Time
	Apps, Members    int
}

// AccountsPage is one page of live accounts whose name or sqid contains q
// (literally; "" for every account), newest first, with the number of
// accounts matching.
func (s *Store) AccountsPage(q string, offset, limit int) ([]AccountRow, int, error) {
	if offset < 0 {
		offset = 0
	}
	pattern := opContains(q)
	var total int
	if err := s.db.QueryRow(opSQLAccountsTotal, q, pattern).Scan(&total); err != nil {
		return nil, 0, err
	}
	if limit <= 0 {
		return nil, total, nil
	}
	rows, err := s.db.Query(opSQLAccountsPage, q, pattern, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []AccountRow
	for rows.Next() {
		var a AccountRow
		var created int64
		if err := rows.Scan(&a.ID, &a.Sqid, &a.Name, &created, &a.Plan, &a.Apps, &a.Members); err != nil {
			return nil, 0, err
		}
		a.Created = time.Unix(created, 0).UTC()
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, total, nil
}

// ActivityFilter narrows the activity feed. AccountID 0 is every account;
// -1 means the account filter matched nothing, so the feed is empty.
// Actor, when set, keeps only the rows that address made (audit.address,
// matched exactly). Actions keeps only those actions; Exclude drops those
// (the "other" kind).
type ActivityFilter struct {
	AccountID        int64
	Actor            string
	Actions, Exclude []string
}

// FeedRow is one audit row on the activity feed.
type FeedRow struct {
	ID                                                     int64
	At                                                     time.Time
	Address, AccountName, AccountSqid, App, Action, Detail string
}

// ActivityFeed is up to limit audit rows matching f, newest first by id,
// older than beforeID when beforeID > 0. Rows of deleted accounts carry the
// account's name; rows with no account carry "".
func (s *Store) ActivityFeed(f ActivityFilter, beforeID int64, limit int) ([]FeedRow, error) {
	return s.ActivityFeedContext(context.Background(), f, beforeID, limit)
}

// ActivityFeedContext is ActivityFeed, ended with ctx.
func (s *Store) ActivityFeedContext(ctx context.Context, f ActivityFilter, beforeID int64, limit int) ([]FeedRow, error) {
	if limit <= 0 || f.AccountID < 0 {
		return nil, nil
	}
	before := beforeID
	if before <= 0 {
		before = math.MaxInt64
	}
	actions := opUnique(f.Actions, f.Exclude)
	if len(f.Actions) > 0 && len(actions) == 0 {
		return nil, nil // every kind asked for is excluded
	}
	if f.Actor != "" {
		switch {
		case len(actions) > 0:
			return s.feed(ctx, opSQLFeedActorActions, f.Actor, before, f.AccountID, opJSON(actions), limit)
		case len(f.Exclude) > 0:
			return s.feed(ctx, opSQLFeedActorOther, f.Actor, before, f.AccountID, opJSON(f.Exclude), limit)
		default:
			return s.feed(ctx, opSQLFeedActor, f.Actor, before, f.AccountID, limit)
		}
	}
	if f.AccountID > 0 {
		switch {
		case len(actions) > 0:
			return s.feed(ctx, opSQLFeedAccountActions, f.AccountID, before, opJSON(actions), limit)
		case len(f.Exclude) > 0:
			return s.feed(ctx, opSQLFeedAccountOther, f.AccountID, before, opJSON(f.Exclude), limit)
		default:
			return s.feed(ctx, opSQLFeedAccount, f.AccountID, before, limit)
		}
	}
	if len(actions) > 0 {
		var all []FeedRow
		for _, a := range actions {
			rows, err := s.feed(ctx, opSQLFeedAction, a, before, limit)
			if err != nil {
				return nil, err
			}
			all = append(all, rows...)
		}
		sort.Slice(all, func(i, j int) bool { return all[i].ID > all[j].ID })
		if len(all) > limit {
			all = all[:limit]
		}
		return all, nil
	}
	switch {
	case len(f.Exclude) > 0 && beforeID > 0:
		return s.feed(ctx, opSQLFeedOtherBefore, before, opJSON(f.Exclude), limit)
	case len(f.Exclude) > 0:
		return s.feed(ctx, opSQLFeedOther, opJSON(f.Exclude), limit)
	case beforeID > 0:
		return s.feed(ctx, opSQLFeedBefore, before, limit)
	default:
		return s.feed(ctx, opSQLFeedAll, limit)
	}
}

// ActivityFeedSince is ActivityFeed keeping only the rows stored at or after
// since (zero keeps them all). Ids are not quite in time order, because a
// writer can store a time it read earlier, so each row is judged by its own
// time and the walk ends at the lowest id that can still match.
func (s *Store) ActivityFeedSince(ctx context.Context, f ActivityFilter, since time.Time, beforeID int64, limit int) ([]FeedRow, error) {
	if since.IsZero() {
		return s.ActivityFeedContext(ctx, f, beforeID, limit)
	}
	var floor int64
	if err := s.db.QueryRowContext(ctx, opSQLFeedFloor, since.Unix()).Scan(&floor); err != nil {
		return nil, err
	}
	if floor == 0 {
		return nil, nil // nothing was stored since
	}
	var out []FeedRow
	for {
		rows, err := s.ActivityFeedContext(ctx, f, beforeID, limit)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if r.At.Before(since) {
				continue
			}
			if out = append(out, r); len(out) == limit {
				return out, nil
			}
		}
		if len(rows) < limit || rows[len(rows)-1].ID <= floor {
			return out, nil
		}
		beforeID = rows[len(rows)-1].ID
	}
}

// opUnique is actions without duplicates and without any in exclude.
func opUnique(actions, exclude []string) []string {
	seen := map[string]bool{}
	for _, e := range exclude {
		seen[e] = true
	}
	var out []string
	for _, a := range actions {
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	return out
}

func opJSON(list []string) string {
	b, _ := json.Marshal(list) // a []string always marshals
	return string(b)
}

func (s *Store) feed(ctx context.Context, query string, args ...any) ([]FeedRow, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FeedRow
	for rows.Next() {
		var r FeedRow
		var at int64
		if err := rows.Scan(&r.ID, &at, &r.Address, &r.AccountName, &r.AccountSqid, &r.App, &r.Action, &r.Detail); err != nil {
			return nil, err
		}
		r.At = time.Unix(at, 0).UTC()
		out = append(out, r)
	}
	return out, rows.Err()
}

// OperatorPeopleFilter narrows OperatorPeople: addresses containing Search
// (literally), at exactly Domain, of people who joined at or after Since.
// A zero field is no filter.
type OperatorPeopleFilter struct {
	Search, Domain string
	Since          time.Time
}

// OperatorPeople is one page of the people f keeps, newest first, with the
// number f keeps in all and whether more follow the page. More is a row read
// past the page's end. Both are read in one transaction, so somebody joining
// meanwhile is in both or neither.
func (s *Store) OperatorPeople(ctx context.Context, f OperatorPeopleFilter, offset, limit int) (people []PersonRow, total int, more bool, err error) {
	var since int64
	if !f.Since.IsZero() {
		since = f.Since.Unix()
	}
	// opContains without its leading %: the address ends in @domain.
	domain := "%@" + strings.TrimPrefix(strings.TrimSuffix(opContains(f.Domain), "%"), "%")
	args := []any{since, f.Search, opContains(f.Search), f.Domain, domain}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, false, err
	}
	defer tx.Rollback() // read only: nothing to keep
	if err := tx.QueryRowContext(ctx, opSQLPeopleFilteredTotal, args...).Scan(&total); err != nil {
		return nil, 0, false, err
	}
	rows, err := tx.QueryContext(ctx, opSQLPeopleFiltered, append(args, limit+1, offset)...)
	if err != nil {
		return nil, 0, false, err
	}
	if people, err = scanPeople(rows); err != nil {
		return nil, 0, false, err
	}
	if more = len(people) > limit; more {
		people = people[:limit]
	}
	return people, total, more, nil
}

// OperatorAccountDetail is an account row, deleted or not, with its plan.
type OperatorAccountDetail struct {
	OperatorAccount
	Created time.Time
	Plan    string // "" when the account has no plan row
}

// OperatorAccountDetail is the account with that sqid, or (nil, nil). Like
// OperatorAccountBySqid it is for operators only.
func (s *Store) OperatorAccountDetail(ctx context.Context, sqid string) (*OperatorAccountDetail, error) {
	var a OperatorAccountDetail
	var created, deleted int64
	err := s.db.QueryRowContext(ctx, opSQLAccountDetail, sqid).Scan(&a.ID, &a.Sqid, &a.Name, &created, &deleted, &a.Plan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	a.Created, a.Deleted = time.Unix(created, 0).UTC(), deleted != 0
	return &a, nil
}

// OperatorMember is one member of an account as an operator sees them.
type OperatorMember struct {
	Address, Role   string
	Added, LastSeen time.Time // LastSeen zero when never seen
}

// OperatorMembers is the account's members in the order they joined it.
func (s *Store) OperatorMembers(ctx context.Context, accountID int64) ([]OperatorMember, error) {
	rows, err := s.db.QueryContext(ctx, opSQLAccountMembers, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OperatorMember
	for rows.Next() {
		var m OperatorMember
		var added, seen int64
		if err := rows.Scan(&m.Address, &m.Role, &added, &seen); err != nil {
			return nil, err
		}
		m.Added, m.LastSeen = time.Unix(added, 0).UTC(), timeOrZero(seen)
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Added.Equal(out[j].Added) {
			return out[i].Added.Before(out[j].Added)
		}
		return out[i].Address < out[j].Address
	})
	return out, rows.Err()
}

// OperatorAppsOf is every live app of those accounts that are live, by
// account and then name, each with its newest deploy.
func (s *Store) OperatorAppsOf(ctx context.Context, accountIDs []int64) ([]OperatorAppRow, error) {
	if len(accountIDs) == 0 {
		return nil, nil
	}
	ids, err := json.Marshal(accountIDs)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, opSQLAppsOf, string(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OperatorAppRow
	for rows.Next() {
		var r OperatorAppRow
		var created, expires, deployed int64
		var demo, link string
		if err := rows.Scan(&r.AccountID, &r.Sqid, &r.AccountName, &r.App, &created, &demo, &link, &expires,
			&deployed, &r.LastDeployBy, &r.LastDetail); err != nil {
			return nil, err
		}
		r.Created, r.ExpiresAt, r.LastDeploy = time.Unix(created, 0).UTC(), timeOrZero(expires), timeOrZero(deployed)
		r.Demo, r.Linked = demo != "", link != ""
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].AccountID != out[j].AccountID {
			return out[i].AccountID < out[j].AccountID
		}
		return out[i].App < out[j].App
	})
	return out, rows.Err()
}
