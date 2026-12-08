package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"
)

// Grants, task tokens, usage and retention (§4.2, reading 11).
//
// A grant row is written once by CreateGrant, with its first token, and
// afterwards only its spent (Settle), its revoked_at (RevokeGrant, once)
// and, 90 days after its deadline, its labels and models (SweepGrants,
// nulled) change. Grant rows are never deleted: the totals survive the
// labels. Token rows are stored as hashes only, never a secret, and are
// deleted 15 minutes after they expire or when a renewal retires them.

var (
	// ErrOpenGrantLimit is CreateGrant on an app already at maxOpen open
	// grants. The count and the insert are one transaction, so it is the
	// only enforcement of the limit.
	ErrOpenGrantLimit = errors.New("inference store: app at its open-grant limit")
	// ErrUsageWindow is a usage query spanning more than 35 days.
	ErrUsageWindow = errors.New("inference store: usage window over 35 days")
	// ErrNoGrant is AddToken or RevokeGrant on a grant id with no row.
	ErrNoGrant = errors.New("inference store: no such grant")
)

const (
	// maxUsageWindow is the longest usage query (§4.2): To - From.
	maxUsageWindow = 35 * 24 * time.Hour
	// labelRetention is how long after a grant's deadline its labels and
	// models are kept (reading 11).
	labelRetention = 90 * 24 * time.Hour
	// tokenGrace is how long an expired token row is kept, so a late caller
	// still reads token_expired (reading 11).
	tokenGrace = 15 * time.Minute
	// maxGrantInflight is §4.2's ceiling on max_inflight.
	maxGrantInflight = 16
	// maxLiveTokens is §4.2's "at most two live tokens".
	maxLiveTokens = 2
)

// labelRe is one label value: §4.2's at most 64 bytes of [A-Za-z0-9._:-].
// The empty string means no label and is stored as NULL.
var labelRe = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`)

// hashRe is a stored token hash: lower-case hex SHA-256 (creds.Hash).
var hashRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Labels are a grant's two optional labels; "" is none.
type Labels struct{ Person, Task string }

// Grant is one grants row. Models nil is every alias (and what a grant
// reads as once its models are nulled). RevokedAt zero: not revoked.
type Grant struct {
	ID, Account, App, Incarnation, Box string
	Labels                             Labels
	Models                             []string
	Cap, Spent                         Micro
	MaxInflight                        int
	Deadline, CreatedAt, RevokedAt     time.Time
}

// Token is one grant_tokens row: the hash of a task token's secret.
type Token struct {
	Grant, Hash          string
	ExpiresAt, CreatedAt time.Time
}

// GrantState is an open grant with every token row it has, newest last
// (expired rows awaiting the sweep included, so they answer
// token_expired).
type GrantState struct {
	Grant  Grant
	Tokens []Token
}

// UsageQuery asks for one app's settlements in [From, To), grouped by
// person, task or grant.
type UsageQuery struct {
	Account, App string
	From, To     time.Time
	GroupBy      string
}

// UsageRow is one group's totals. Key is "" for settlements without the
// label (app-key requests, unlabelled grants, labels nulled).
type UsageRow struct {
	Key                                  string
	Requests, Input, CachedInput, Output int64
	Charge                               Micro
}

// SweepCounts is what one SweepGrants changed.
type SweepCounts struct{ TokensDeleted, LabelsNulled int }

// checkTimes reports whether every t round-trips through Unix nanoseconds.
func checkTimes(ts ...time.Time) bool {
	for _, t := range ts {
		if _, ok := nanos(t); !ok {
			return false
		}
	}
	return true
}

// checkGrant refuses a malformed new grant before anything is written.
// The handler validates first and answers 400; this is the store's own
// floor, so no caller can store what §4.2 forbids.
func checkGrant(g Grant) error {
	switch {
	case g.ID == "" || g.Account == "" || g.App == "" || g.Incarnation == "" || g.Box == "":
		return errors.New("inference store: create grant: an identifying field is empty")
	case g.Cap <= 0 || g.Cap > MaxAmount:
		return errors.New("inference store: create grant: cap out of range")
	case g.Spent != 0 || !g.RevokedAt.IsZero():
		return errors.New("inference store: create grant: a new grant has no spend and is not revoked")
	case g.MaxInflight < 1 || g.MaxInflight > maxGrantInflight:
		return errors.New("inference store: create grant: max_inflight out of range")
	case !checkTimes(g.Deadline, g.CreatedAt) || !g.Deadline.After(g.CreatedAt):
		return errors.New("inference store: create grant: times out of range")
	}
	for _, l := range []string{g.Labels.Person, g.Labels.Task} {
		if l != "" && !labelRe.MatchString(l) {
			return errors.New("inference store: create grant: a label is not 1-64 bytes of [A-Za-z0-9._:-]")
		}
	}
	for _, m := range g.Models {
		if m == "" {
			return errors.New("inference store: create grant: an empty model")
		}
	}
	return nil
}

// checkToken refuses a malformed token before anything is written: a
// hash that is not a SHA-256 hex (never a secret), or times that do not
// round-trip or run backwards.
func checkToken(op string, t Token) error {
	switch {
	case t.Grant == "":
		return fmt.Errorf("inference store: %s: empty grant id", op)
	case !hashRe.MatchString(t.Hash):
		return fmt.Errorf("inference store: %s: token hash is not lower-case hex SHA-256", op)
	case !checkTimes(t.ExpiresAt, t.CreatedAt) || !t.ExpiresAt.After(t.CreatedAt):
		return fmt.Errorf("inference store: %s: token times out of range", op)
	}
	return nil
}

// nullable is s as a column value: NULL for "".
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func encodeModels(models []string) (any, error) {
	if len(models) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(models)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

func insertToken(ctx context.Context, tx *sql.Tx, t Token) error {
	exp, _ := nanos(t.ExpiresAt)
	created, _ := nanos(t.CreatedAt)
	_, err := tx.ExecContext(ctx, `INSERT INTO grant_tokens (grant_id, hash, expires_at, created_at) VALUES (?, ?, ?, ?)`,
		t.Grant, t.Hash, exp, created)
	return err
}

// CreateGrant records g and its first token in one transaction. Inside
// that transaction it counts the app's open grants (not revoked, deadline
// after g.CreatedAt) and refuses with ErrOpenGrantLimit when there are
// already maxOpen: the single writer makes this the only enforcement of
// the limit. The token must be g's, expire after it is created and no
// later than g's deadline. A malformed grant or token, a duplicate grant
// id or token hash, or maxOpen below 1 is an error. Nothing is written on
// any error. It is gated: ErrRestorePending while the flag is set.
func (s *Store) CreateGrant(ctx context.Context, g Grant, first Token, maxOpen int) error {
	if maxOpen < 1 {
		return errors.New("inference store: create grant: maxOpen below 1")
	}
	if err := checkGrant(g); err != nil {
		return err
	}
	if err := checkToken("create grant", first); err != nil {
		return err
	}
	if first.Grant != g.ID || first.ExpiresAt.After(g.Deadline) {
		return errors.New("inference store: create grant: the token is not the grant's or outlives it")
	}
	models, err := encodeModels(g.Models)
	if err != nil {
		return fmt.Errorf("inference store: create grant: %w", err)
	}
	deadline, _ := nanos(g.Deadline)
	created, _ := nanos(g.CreatedAt)
	return s.write(ctx, "create grant", func(tx *sql.Tx) error {
		var open int
		if err := tx.QueryRowContext(ctx, qOpenGrantsOfApp, g.Account, g.App, created).Scan(&open); err != nil {
			return fmt.Errorf("inference store: create grant: %w", err)
		}
		if open >= maxOpen {
			return ErrOpenGrantLimit
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO grants (id, account, app, incarnation, label_person,
			label_task, models, cap, spent, max_inflight, deadline, created_at, revoked_at, box)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, NULL, ?)`,
			g.ID, g.Account, g.App, g.Incarnation, nullable(g.Labels.Person), nullable(g.Labels.Task), models,
			int64(g.Cap), g.MaxInflight, deadline, created, g.Box); err != nil {
			return fmt.Errorf("inference store: create grant: %w", err)
		}
		if err := insertToken(ctx, tx, first); err != nil {
			return fmt.Errorf("inference store: create grant: token: %w", err)
		}
		return nil
	})
}

// AddToken records t on its grant and, when retireHash is not "", deletes
// that token of the same grant, in one transaction: a failure anywhere
// leaves the old tokens whole and t unrecorded. The grant must exist
// (else ErrNoGrant), be unrevoked and not past its deadline at
// t.CreatedAt, and t must expire no later than the deadline. After the
// change the grant may have at most two tokens live at t.CreatedAt (§4.2),
// so a third mint must name the oldest to retire. A retireHash that is
// not a token of t's grant is an error. It is gated: ErrRestorePending
// while the flag is set.
func (s *Store) AddToken(ctx context.Context, t Token, retireHash string) error {
	if err := checkToken("add token", t); err != nil {
		return err
	}
	if retireHash == t.Hash {
		return errors.New("inference store: add token: retiring the token being added")
	}
	created, _ := nanos(t.CreatedAt)
	exp, _ := nanos(t.ExpiresAt)
	return s.write(ctx, "add token", func(tx *sql.Tx) error {
		var deadline int64
		var revoked sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT deadline, revoked_at FROM grants WHERE id = ?`, t.Grant).Scan(&deadline, &revoked)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return ErrNoGrant
		case err != nil:
			return fmt.Errorf("inference store: add token: %w", err)
		case revoked.Valid:
			return errors.New("inference store: add token: the grant is revoked")
		case deadline <= created:
			return errors.New("inference store: add token: the grant is past its deadline")
		case exp > deadline:
			return errors.New("inference store: add token: the token outlives its grant")
		}
		if err := insertToken(ctx, tx, t); err != nil {
			return fmt.Errorf("inference store: add token: %w", err)
		}
		if s.afterTokenInsert != nil {
			if err := s.afterTokenInsert(); err != nil {
				return err
			}
		}
		if retireHash != "" {
			if err := execOne(ctx, tx, `DELETE FROM grant_tokens WHERE hash = ? AND grant_id = ?`,
				retireHash, t.Grant); err != nil {
				return fmt.Errorf("inference store: add token: retire: %w", err)
			}
		}
		var live int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM grant_tokens WHERE grant_id = ? AND expires_at > ?`,
			t.Grant, created).Scan(&live); err != nil {
			return fmt.Errorf("inference store: add token: %w", err)
		}
		if live > maxLiveTokens {
			return fmt.Errorf("inference store: add token: %d live tokens, at most %d", live, maxLiveTokens)
		}
		return nil
	})
}

// RevokeGrant sets id's revoked_at to at and returns it. A grant already
// revoked keeps its first revoked_at, which is returned, and commits
// nothing. An unknown id is ErrNoGrant. It is gated: ErrRestorePending
// while the flag is set, replays included.
func (s *Store) RevokeGrant(ctx context.Context, id string, at time.Time) (time.Time, error) {
	n, ok := nanos(at)
	if !ok {
		return time.Time{}, errors.New("inference store: revoke grant: time out of range")
	}
	var out time.Time
	err := s.writeUnlessUnchanged(ctx, "revoke grant", func(tx *sql.Tx) error {
		var revoked sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT revoked_at FROM grants WHERE id = ?`, id).Scan(&revoked)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return ErrNoGrant
		case err != nil:
			return fmt.Errorf("inference store: revoke grant: %w", err)
		case revoked.Valid:
			out = fromNanos(revoked.Int64)
			return errUnchanged
		}
		if err := execOne(ctx, tx, `UPDATE grants SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`, n, id); err != nil {
			return fmt.Errorf("inference store: revoke grant: %w", err)
		}
		out = fromNanos(n)
		return nil
	})
	if err != nil {
		return time.Time{}, err
	}
	return out, nil
}

// The queries a planner test (TestHotQueriesUseIndexes) holds to an
// index: each runs per mint, per recovery or per heartbeat tick, on the
// single connection, over tables that are never pruned.
const (
	// qOpenGrantsOfApp is CreateGrant's open-grant count (grants_open).
	qOpenGrantsOfApp = `SELECT count(*) FROM grants
		WHERE account = ? AND app = ? AND revoked_at IS NULL AND deadline > ?`
	// qLiveGrants is LiveGrants (grants_deadline).
	qLiveGrants = `SELECT ` + grantCols + `, t.hash, t.expires_at, t.created_at
		FROM grants g LEFT JOIN grant_tokens t ON t.grant_id = g.id
		WHERE g.revoked_at IS NULL AND g.deadline > ?
		ORDER BY g.id, t.created_at, t.hash`
	// qDeleteExpiredTokens is SweepGrants' token delete (grant_tokens_expires).
	qDeleteExpiredTokens = `DELETE FROM grant_tokens WHERE expires_at < ?`
	// qNullOldLabels is SweepGrants' label nulling (grants_labelled; its
	// WHERE must keep the index's condition verbatim for SQLite to use it).
	qNullOldLabels = `UPDATE grants SET label_person = NULL, label_task = NULL, models = NULL
		WHERE deadline < ? AND (label_person IS NOT NULL OR label_task IS NOT NULL OR models IS NOT NULL)`
)

// grantCols is every grants column, in scanGrant's order.
const grantCols = `g.id, g.account, g.app, g.incarnation, g.box, g.label_person, g.label_task, g.models,
	g.cap, g.spent, g.max_inflight, g.deadline, g.created_at, g.revoked_at`

// grantScan holds one grants row as scanned; grant converts it.
type grantScan struct {
	g                          Grant
	person, task, models       sql.NullString
	cap, spent, deadline, made int64
	revoked                    sql.NullInt64
}

func (r *grantScan) dest() []any {
	return []any{&r.g.ID, &r.g.Account, &r.g.App, &r.g.Incarnation, &r.g.Box, &r.person, &r.task, &r.models,
		&r.cap, &r.spent, &r.g.MaxInflight, &r.deadline, &r.made, &r.revoked}
}

func (r *grantScan) grant() (Grant, error) {
	g := r.g
	g.Labels = Labels{Person: r.person.String, Task: r.task.String}
	g.Models = nil
	if r.models.Valid {
		if err := json.Unmarshal([]byte(r.models.String), &g.Models); err != nil {
			return Grant{}, fmt.Errorf("grant %s models: %w", g.ID, err)
		}
	}
	g.Cap, g.Spent = Micro(r.cap), Micro(r.spent)
	g.Deadline, g.CreatedAt = fromNanos(r.deadline), fromNanos(r.made)
	if r.revoked.Valid {
		g.RevokedAt = fromNanos(r.revoked.Int64)
	}
	return g, nil
}

// OpenHolds is a grant's open holds: their sum and how many there are.
type OpenHolds struct {
	Sum   Micro
	Count int
}

// Grant is grant id with its token rows, oldest first, and its open
// holds, all read in one statement, so from one snapshot. Settle deletes a
// hold and adds its charge to spent in one transaction, and RevokeGrant
// commits revoked_at before any cut, so a snapshot with Count 0 has the
// final Spent for every hold the grant has had. false when there is no
// such grant.
func (s *Store) Grant(ctx context.Context, id string) (GrantState, OpenHolds, bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+grantCols+`,
		(SELECT COALESCE(SUM(amount), 0) FROM holds WHERE grant_id = g.id),
		(SELECT COUNT(*) FROM holds WHERE grant_id = g.id),
		t.hash, t.expires_at, t.created_at
		FROM grants g LEFT JOIN grant_tokens t ON t.grant_id = g.id
		WHERE g.id = ? ORDER BY t.created_at, t.hash`, id)
	if err != nil {
		return GrantState{}, OpenHolds{}, false, fmt.Errorf("inference store: grant: %w", err)
	}
	defer rows.Close()
	var gs GrantState
	var open OpenHolds
	found := false
	for rows.Next() {
		var r grantScan
		var held, count int64
		var hash sql.NullString
		var exp, created sql.NullInt64
		if err := rows.Scan(append(r.dest(), &held, &count, &hash, &exp, &created)...); err != nil {
			return GrantState{}, OpenHolds{}, false, fmt.Errorf("inference store: grant: %w", err)
		}
		if !found {
			g, err := r.grant()
			if err != nil {
				return GrantState{}, OpenHolds{}, false, fmt.Errorf("inference store: grant: %w", err)
			}
			gs.Grant, open, found = g, OpenHolds{Sum: Micro(held), Count: int(count)}, true
		}
		if hash.Valid {
			gs.Tokens = append(gs.Tokens, Token{Grant: id, Hash: hash.String,
				ExpiresAt: fromNanos(exp.Int64), CreatedAt: fromNanos(created.Int64)})
		}
	}
	if err := rows.Err(); err != nil {
		return GrantState{}, OpenHolds{}, false, fmt.Errorf("inference store: grant: %w", err)
	}
	return gs, open, found, nil
}

// LiveGrants is every grant not revoked whose deadline is after now, by
// id, each with all its token rows, oldest first, in one statement.
// Recovery loads these into gates.
func (s *Store) LiveGrants(ctx context.Context, now time.Time) ([]GrantState, error) {
	n, ok := nanos(now)
	if !ok {
		return nil, errors.New("inference store: live grants: time out of range")
	}
	rows, err := s.db.QueryContext(ctx, qLiveGrants, n)
	if err != nil {
		return nil, fmt.Errorf("inference store: live grants: %w", err)
	}
	defer rows.Close()
	var out []GrantState
	for rows.Next() {
		var r grantScan
		var hash sql.NullString
		var exp, created sql.NullInt64
		if err := rows.Scan(append(r.dest(), &hash, &exp, &created)...); err != nil {
			return nil, fmt.Errorf("inference store: live grants: %w", err)
		}
		if len(out) == 0 || out[len(out)-1].Grant.ID != r.g.ID {
			g, err := r.grant()
			if err != nil {
				return nil, fmt.Errorf("inference store: live grants: %w", err)
			}
			out = append(out, GrantState{Grant: g})
		}
		if hash.Valid {
			last := &out[len(out)-1]
			last.Tokens = append(last.Tokens, Token{Grant: r.g.ID, Hash: hash.String,
				ExpiresAt: fromNanos(exp.Int64), CreatedAt: fromNanos(created.Int64)})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("inference store: live grants: %w", err)
	}
	return out, nil
}

// usageKeys maps a GroupBy to its key expression. Only these fixed
// strings ever reach the SQL.
var usageKeys = map[string]string{
	"person": `COALESCE(g.label_person, '')`,
	"task":   `COALESCE(g.label_task, '')`,
	"grant":  `COALESCE(s.grant_id, '')`,
}

// Usage sums q.App's settlements in q.Account with settled_at in
// [q.From, q.To), grouped by q.GroupBy (person, task or grant), keys
// sorted. Only the calling app's rows are read (§4.2). Every settlement is
// a request, whatever its reason. Settlements with no grant, or whose
// grant has no such label (never set, or nulled after 90 days), group
// under "". A window over 35 days is ErrUsageWindow; an empty account or
// app, an unknown GroupBy or From not before To is an error.
func (s *Store) Usage(ctx context.Context, q UsageQuery) ([]UsageRow, error) {
	key, ok := usageKeys[q.GroupBy]
	switch {
	case q.Account == "" || q.App == "":
		return nil, errors.New("inference store: usage: empty account or app")
	case !ok:
		return nil, errors.New("inference store: usage: group_by is not person, task or grant")
	case !checkTimes(q.From, q.To) || !q.From.Before(q.To):
		return nil, errors.New("inference store: usage: from must be before to")
	case q.To.Sub(q.From) > maxUsageWindow:
		return nil, ErrUsageWindow
	}
	from, _ := nanos(q.From)
	to, _ := nanos(q.To)
	rows, err := s.db.QueryContext(ctx, `SELECT `+key+` AS k, count(*), SUM(s.input_tokens),
		SUM(s.cached_input_tokens), SUM(s.output_tokens), SUM(s.charge)
		FROM settlements s LEFT JOIN grants g ON g.id = s.grant_id
		WHERE s.account = ? AND s.app = ? AND s.settled_at >= ? AND s.settled_at < ?
		GROUP BY k ORDER BY k`, q.Account, q.App, from, to)
	if err != nil {
		return nil, fmt.Errorf("inference store: usage: %w", err)
	}
	defer rows.Close()
	var out []UsageRow
	for rows.Next() {
		var r UsageRow
		var charge int64
		if err := rows.Scan(&r.Key, &r.Requests, &r.Input, &r.CachedInput, &r.Output, &charge); err != nil {
			return nil, fmt.Errorf("inference store: usage: %w", err)
		}
		r.Charge = Micro(charge)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("inference store: usage: %w", err)
	}
	return out, nil
}

// SweepGrants applies reading 11's retention at now, in one transaction:
// a token row more than 15 minutes past its expiry is deleted, and a
// grant more than 90 days past its deadline has its labels and models
// nulled. The grant row, its spent and its settlements stay. A sweep
// that finds nothing commits nothing. It is gated: ErrRestorePending
// while the flag is set.
func (s *Store) SweepGrants(ctx context.Context, now time.Time) (SweepCounts, error) {
	tokenCut, ok1 := nanos(now.Add(-tokenGrace))
	labelCut, ok2 := nanos(now.Add(-labelRetention))
	if _, ok := nanos(now); !ok || !ok1 || !ok2 {
		return SweepCounts{}, errors.New("inference store: sweep grants: time out of range")
	}
	var out SweepCounts
	err := s.writeUnlessUnchanged(ctx, "sweep grants", func(tx *sql.Tx) error {
		out = SweepCounts{}
		res, err := tx.ExecContext(ctx, qDeleteExpiredTokens, tokenCut)
		if err != nil {
			return fmt.Errorf("inference store: sweep grants: %w", err)
		}
		deleted, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("inference store: sweep grants: %w", err)
		}
		res, err = tx.ExecContext(ctx, qNullOldLabels, labelCut)
		if err != nil {
			return fmt.Errorf("inference store: sweep grants: %w", err)
		}
		nulled, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("inference store: sweep grants: %w", err)
		}
		out = SweepCounts{TokensDeleted: int(deleted), LabelsNulled: int(nulled)}
		if deleted == 0 && nulled == 0 {
			return errUnchanged
		}
		return nil
	})
	if err != nil {
		return SweepCounts{}, err
	}
	return out, nil
}
