// Package mediajobs owns the media_jobs table and every transition of a
// conversion job, each one SQL transaction, driven by a single-goroutine
// pass (spec §5.3, §7). Network calls (engine, grants, stores) are never
// made inside a transaction, and the store walk lock is always taken
// before a transaction begins, never inside one.
//
// Every transition's UPDATE carries its own guard, naming the row by
// (account, app, incarnation, job_id) and, once it has one, its
// execution_id. A guard that matches no row is a dropped result: logged,
// not an error.
package mediajobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// ErrRetired is Submit's answer when the job's row exists for this store
// incarnation but has been retired (a retire ran and the store teardown
// then failed, keeping the incarnation). The door answers 409
// store_changed (plan 2 pre-flight F3).
var ErrRetired = errors.New("mediajobs: the job's row is retired")

// ErrAccountBusy and ErrQueueFull are Submit's fair-use refusals (spec
// §7.2): the account already has Limits.AccountActive rows queued or
// running, or the deployment Limits.Queue rows queued. Submit counts them
// in its own transaction, so two doors that each saw one place left cannot
// both take it. The door answers 429 too_many_jobs and 503 queue_full.
var (
	ErrAccountBusy = errors.New("mediajobs: the account has as many jobs queued or running as it may")
	ErrQueueFull   = errors.New("mediajobs: the deployment's queue is full")
)

// ErrLaunchStale is Launch's answer for a launch more than
// media.GrantMintSlack after its row's dispatched_at, or whose grant would
// outlive the row's cleanup bound: no task was started, and the row was
// settled as never started.
var ErrLaunchStale = errors.New("mediajobs: the launch is stale: more than the grant mint slack after its dispatch")

// DB is what the job table needs of a database: *sql.DB in the
// simulation and the console's gated handle (sqlHandle) in production
// (plan 2 pre-flight F1). Every query inside a transaction goes through
// its *sql.Tx.
type DB interface {
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// StoreGuard is the console's view of an app's store: its walk lock and
// its current record.
type StoreGuard interface {
	Lock(account, app string) (unlock func())
	Current(ctx context.Context, account, app string) (StoreFacts, error)
}

// StoreFacts are what dispatch re-checks of the store record.
type StoreFacts struct {
	Exists       bool
	Incarnation  string
	Bucket       string
	Region       string
	WritesDenied bool
}

// Deps are the job table's collaborators. A nil Engine is a console with
// no media engine configured.
type Deps struct {
	Engine media.Engine
	Grants media.Grants
	Stores StoreGuard
	// Allowance answers the account's media_minutes_month; 0 is no limit.
	Allowance func(ctx context.Context, account string) (minutes int64, err error)
	Limits    media.Limits
	Logf      func(string, ...any)
	// AccountGone answers whether an account no longer exists (deleted or
	// reaped). The pass asks it only of accounts retireGone's query picks;
	// nil asks nothing.
	AccountGone func(ctx context.Context, account string) (bool, error)
	// CallTimeout, when positive, bounds every engine, grants and store
	// call in place of EngineCallTimeout, EngineListTimeout,
	// GrantsCallTimeout and StoreCheckTimeout (bounds.go). Tests shorten
	// it; production leaves it 0.
	CallTimeout time.Duration
}

// Jobs is the job table and its pass.
type Jobs struct {
	db DB
	d  Deps
}

// New is the job table over db, whose schema includes Schema. Every call
// it makes to d's engine, grants and store guard carries its own deadline
// (bounds.go).
func New(db DB, d Deps) *Jobs {
	return &Jobs{db: db, d: bound(d)}
}

// SubmitRequest is one admitted job, as the door resolved it under the
// store walk lock.
type SubmitRequest struct {
	Account, App, Incarnation, Bucket, Key, ETag, Preset, Class string
	Bytes                                                       int64
	Now                                                         time.Time
}

// Job is one row of media_jobs.
type Job struct {
	Account, App, Incarnation, ID, Key, ETag, Preset, Class, Bucket, State, Execution, TaskARN, ErrorCode string
	Bytes, GrantedS, DeadlineS, ChargedMS, SourceMS, WeightTenths                                         int64
	StartFailures                                                                                         int
	TaskStopped, Settled                                                                                  bool
	Result                                                                                                *media.Result
	SubmittedAt, DispatchedAt, CleanupDue, RetiredAt, EndedAt                                             time.Time
}

// Launch is a dispatched row waiting for its grant and RunTask. A console
// restart drops it, and the row goes to recovery.
type Launch struct {
	job       Job
	grantedBy string
}

// Scope names the rows a teardown retires: one app, or with App "" every
// app of the account (plan 2 pre-flight F2).
type Scope struct{ Account, App string }

// Usage is an account's allowance use this UTC month, in units
// (milliseconds × weight-tenths).
type Usage struct{ Charged, Reserved int64 }

// Summary is the deployment's job counts for system media status.
type Summary struct {
	Queued, Running    map[string]int
	Done24h, Failed24h int
	FailedByCode       map[string]int
}

// The row states.
const (
	stateQueued  = "queued"
	stateRunning = "running"
	stateDone    = "done"
	stateFailed  = "failed"
)

// jobColumns is every column, in scanJob's order.
const jobColumns = `account, app, incarnation, job_id, key, etag, bytes, preset, class, bucket, state, submitted_at,
	execution_id, task_arn, dispatched_at, granted_s, deadline_s, task_stopped, start_failures, charged_ms,
	settled, source_ms, result, error, cleanup_due, retired_at, ended_at, weight_tenths`

// rowOrder is the stable order of every scan: the primary key. Never the
// execution id (random) and never a map's iteration.
const rowOrder = `ORDER BY account, app, incarnation, job_id`

type scanner interface{ Scan(dest ...any) error }

// queryer is what reads need: a *sql.Tx inside a transaction, the DB
// outside one.
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func scanJob(s scanner) (Job, error) {
	var j Job
	var submitted, dispatched, cleanup, retired, ended int64
	var stopped, settled int64
	var result string
	if err := s.Scan(&j.Account, &j.App, &j.Incarnation, &j.ID, &j.Key, &j.ETag, &j.Bytes, &j.Preset, &j.Class, &j.Bucket, &j.State, &submitted,
		&j.Execution, &j.TaskARN, &dispatched, &j.GrantedS, &j.DeadlineS, &stopped, &j.StartFailures, &j.ChargedMS,
		&settled, &j.SourceMS, &result, &j.ErrorCode, &cleanup, &retired, &ended, &j.WeightTenths); err != nil {
		return Job{}, err
	}
	j.TaskStopped, j.Settled = stopped != 0, settled != 0
	j.SubmittedAt, j.DispatchedAt, j.CleanupDue, j.RetiredAt, j.EndedAt = msTime(submitted), msTime(dispatched), msTime(cleanup), msTime(retired), msTime(ended)
	if result != "" {
		var r media.Result
		if err := json.Unmarshal([]byte(result), &r); err == nil {
			j.Result = &r
		}
	}
	return j, nil
}

// queryJobs runs a SELECT of jobColumns and scans every row.
func queryJobs(ctx context.Context, q queryer, query string, args ...any) ([]Job, error) {
	rs, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []Job
	for rs.Next() {
		j, err := scanJob(rs)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rs.Err()
}

// msTime is a stored Unix-millisecond time; 0 is the zero time.
func msTime(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// stamp is now in Unix milliseconds, at least 1, so a stamped column is
// never mistaken for an unset one.
func stamp(now time.Time) int64 {
	if ms := now.UnixMilli(); ms > 0 {
		return ms
	}
	return 1
}

// ceilStamp is now in Unix milliseconds rounded up: dispatched_at, so
// every bound measured from it (the launch slack, recovery, cleanup) is
// measured from no earlier than the real dispatch.
func ceilStamp(now time.Time) int64 {
	ms := stamp(now)
	if time.UnixMilli(ms).Before(now) {
		ms++
	}
	return ms
}

// key names one row and, once dispatched, its execution.
type key struct{ account, app, incarnation, id, execution string }

func keyOf(j Job) key { return key{j.Account, j.App, j.Incarnation, j.ID, j.Execution} }

// keyWhere is the guard's naming part; args gives its values.
const keyWhere = `account = ? AND app = ? AND incarnation = ? AND job_id = ? AND execution_id = ?`

// args is extra (the statement's SET values, which come before the WHERE)
// followed by the key's values. A placeholder after keyWhere is appended
// by the caller.
func (k key) args(extra ...any) []any {
	return append(extra, k.account, k.app, k.incarnation, k.id, k.execution)
}

func (k key) String() string {
	return k.account + "/" + k.app + "/" + k.id
}

func (j *Jobs) logf(format string, args ...any) {
	if j.d.Logf != nil {
		j.d.Logf("media jobs: "+format, args...)
	}
}

// inTx runs fn in one transaction; fn's queries go through tx only.
func (j *Jobs) inTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := j.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// guarded runs one guarded UPDATE in tx and reports whether it matched.
func guarded(ctx context.Context, tx *sql.Tx, query string, args ...any) (bool, error) {
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// Submit inserts a queued row, or answers the existing one with created
// false; ErrRetired when that row is retired. A new row is refused
// ErrAccountBusy or ErrQueueFull when the fair-use counts, read in the
// same transaction as the insert, are at their limits (a limit of 0 is
// none); an existing row is answered whatever the counts.
func (j *Jobs) Submit(ctx context.Context, r SubmitRequest) (Job, bool, error) {
	if r.Account == "" || r.App == "" || r.Incarnation == "" || r.Bucket == "" || r.Key == "" || r.ETag == "" {
		return Job{}, false, errors.New("mediajobs: incomplete submit request")
	}
	if _, ok := media.Class(media.ClassKey{Preset: r.Preset, Class: r.Class}); !ok {
		return Job{}, false, fmt.Errorf("mediajobs: unknown class %s/%s", r.Preset, r.Class)
	}
	id := media.JobID(r.Key, r.ETag, r.Preset, r.Class)
	var job Job
	var created bool
	err := j.inTx(ctx, func(tx *sql.Tx) error {
		existing, err := queryJobs(ctx, tx, `SELECT `+jobColumns+` FROM media_jobs
			WHERE account = ? AND app = ? AND incarnation = ? AND job_id = ?`, r.Account, r.App, r.Incarnation, id)
		if err != nil {
			return err
		}
		if len(existing) > 0 {
			if !existing[0].RetiredAt.IsZero() {
				return ErrRetired
			}
			job = existing[0]
			return nil
		}
		if err := j.admit(ctx, tx, r.Account); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO media_jobs
			(account, app, incarnation, job_id, key, etag, bytes, preset, class, bucket, state, submitted_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.Account, r.App, r.Incarnation, id, r.Key, r.ETag, r.Bytes, r.Preset, r.Class, r.Bucket, stateQueued, stamp(r.Now)); err != nil {
			return err
		}
		rows, err := queryJobs(ctx, tx, `SELECT `+jobColumns+` FROM media_jobs
			WHERE account = ? AND app = ? AND incarnation = ? AND job_id = ?`, r.Account, r.App, r.Incarnation, id)
		if err != nil {
			return err
		}
		if len(rows) != 1 {
			return errors.New("mediajobs: the inserted row is not there")
		}
		job, created = rows[0], true
		return nil
	})
	if err != nil {
		return Job{}, false, err
	}
	return job, created, nil
}

// admit is Submit's fair-use check, inside its transaction: the account's
// queued or running rows, then the deployment's queued rows, as Counts
// reads them.
func (j *Jobs) admit(ctx context.Context, tx *sql.Tx, account string) error {
	l := j.d.Limits
	if l.AccountActive > 0 {
		var active int
		if err := tx.QueryRowContext(ctx, countActiveSQL, account).Scan(&active); err != nil {
			return err
		}
		if active >= l.AccountActive {
			return ErrAccountBusy
		}
	}
	if l.Queue > 0 {
		var queued int
		if err := tx.QueryRowContext(ctx, countQueuedSQL).Scan(&queued); err != nil {
			return err
		}
		if queued >= l.Queue {
			return ErrQueueFull
		}
	}
	return nil
}

// The fair-use counts: an account's queued or running rows, and the
// deployment's queued rows.
const (
	countActiveSQL = `SELECT COUNT(*) FROM media_jobs WHERE account = ? AND state IN ('queued', 'running')`
	countQueuedSQL = `SELECT COUNT(*) FROM media_jobs WHERE state = 'queued'`
)

// Submitted reports whether the store incarnation has a live row for key
// in preset: the door's repeat candidate, read before it HEADs anything.
// class "long" asks for a long row only; "" or "short" may have become
// either (media.PickClass), so they ask for any.
func (j *Jobs) Submitted(ctx context.Context, account, app, incarnation, key, preset, class string) (bool, error) {
	if class != media.ClassLong {
		class = ""
	}
	var n int
	err := j.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM media_jobs
		WHERE account = ? AND app = ? AND incarnation = ? AND key = ? AND preset = ? AND (? = '' OR class = ?) AND retired_at = 0`,
		account, app, incarnation, key, preset, class, class).Scan(&n)
	return n > 0, err
}

// Lookup answers the row by its key; never a retired row.
func (j *Jobs) Lookup(ctx context.Context, account, app, incarnation, id string) (Job, bool, error) {
	rows, err := queryJobs(ctx, j.db, `SELECT `+jobColumns+` FROM media_jobs
		WHERE account = ? AND app = ? AND incarnation = ? AND job_id = ? AND retired_at = 0`, account, app, incarnation, id)
	if err != nil || len(rows) == 0 {
		return Job{}, false, err
	}
	return rows[0], true, nil
}

// Counts answers the account's queued or running rows and the
// deployment's queued rows.
func (j *Jobs) Counts(ctx context.Context, account string) (accountActive, deploymentQueued int, err error) {
	if err := j.db.QueryRowContext(ctx, countActiveSQL, account).Scan(&accountActive); err != nil {
		return 0, 0, err
	}
	if err := j.db.QueryRowContext(ctx, countQueuedSQL).Scan(&deploymentQueued); err != nil {
		return 0, 0, err
	}
	return accountActive, deploymentQueued, nil
}

// Pass runs one round of the pass: recover, track, dispatch and launch,
// clean up and prune. Each step runs even when an earlier one failed; the
// errors are joined.
func (j *Jobs) Pass(ctx context.Context, now time.Time) error {
	var errs []error
	if j.d.Engine != nil {
		errs = append(errs, j.Recover(ctx, now), j.Track(ctx, now))
		for _, class := range []string{media.ClassShort, media.ClassLong} {
			errs = append(errs, j.dispatchAll(ctx, class, now))
		}
	}
	errs = append(errs, j.retireGone(ctx, now), j.Cleanup(ctx, now), j.Prune(ctx, now))
	return errors.Join(errs...)
}

// retireGone finishes Retire for every account that no longer exists
// (Task 7 fix round 2). A reaped account is retired once, best effort,
// right after its reap; when a task was still stopping then, Retire's
// second phase (the done and failed rows) waited, and nothing retires a
// deleted account again. Here, once such an account has no row whose task
// is unconfirmed, Retire runs again and completes, so its rows prune.
//
// The query is cheap and narrow: an account with an unretired row, a
// retired one (a retire began) and no row whose task may still run. Only
// those are asked about through AccountGone, outside any transaction (the
// console reads its own table on the one connection), and no lock is
// taken: a gone account has no app for a submission or a dispatch to use,
// as for account deletion.
func (j *Jobs) retireGone(ctx context.Context, now time.Time) error {
	if j.d.AccountGone == nil {
		return nil
	}
	rs, err := j.db.QueryContext(ctx, `SELECT DISTINCT m.account FROM media_jobs m
		WHERE m.retired_at = 0
		AND EXISTS (SELECT 1 FROM media_jobs r WHERE r.account = m.account AND r.retired_at > 0)
		AND NOT EXISTS (SELECT 1 FROM media_jobs p WHERE p.account = m.account AND p.task_stopped = 0)
		ORDER BY m.account`)
	if err != nil {
		return err
	}
	var accounts []string
	for rs.Next() {
		var a string
		if err := rs.Scan(&a); err != nil {
			rs.Close()
			return err
		}
		accounts = append(accounts, a)
	}
	if err := rs.Close(); err != nil {
		return err
	}
	if err := rs.Err(); err != nil {
		return err
	}
	var errs []error
	for _, a := range accounts {
		gone, err := j.d.AccountGone(ctx, a)
		if err != nil {
			errs = append(errs, fmt.Errorf("mediajobs: is account %s gone: %w", a, err))
			continue
		}
		if !gone {
			continue
		}
		if pending, err := j.Retire(ctx, Scope{Account: a}, now); err != nil {
			errs = append(errs, err)
		} else if pending == 0 {
			j.logf("retired the remaining rows of gone account %s", a)
		}
	}
	return errors.Join(errs...)
}

// dispatchAll dispatches and launches the class's eligible rows until none
// is left, or until a launch does not leave its row running with a task
// (a rejection, a grant error, a stale or ambiguous launch). Then the
// class waits for the next pass: a requeued row is not dispatched again
// in the pass that requeued it, so a brief engine or grant outage costs
// each row at most one of its two strikes per pass, and one row per pass
// in all. The bound is a backstop.
func (j *Jobs) dispatchAll(ctx context.Context, class string, now time.Time) error {
	for i := 0; i < 1000; i++ {
		l, err := j.DispatchNext(ctx, class, now)
		if err != nil {
			return err
		}
		if l == nil {
			return nil
		}
		started, err := j.launch(ctx, l, now)
		if err != nil {
			j.logf("launch %s: %v", keyOf(l.job), err)
		}
		if !started {
			j.logf("dispatch %s: the launch did not start a task; the class waits for the next pass", class)
			return nil
		}
	}
	return nil
}

// Summary counts the deployment's jobs for system media status: queued
// and running rows by class (a done row counts as running until its task
// has stopped, as it still holds its place), and the rows that ended done or failed in the
// last 24 hours, the failures by code.
func (j *Jobs) Summary(ctx context.Context, now time.Time) (Summary, error) {
	s := Summary{
		Queued:       map[string]int{media.ClassShort: 0, media.ClassLong: 0},
		Running:      map[string]int{media.ClassShort: 0, media.ClassLong: 0},
		FailedByCode: map[string]int{},
	}
	rs, err := j.db.QueryContext(ctx, `SELECT state, class, COUNT(*) FROM media_jobs
		WHERE state IN ('queued', 'running') OR (state = 'done' AND settled = 0) GROUP BY state, class`)
	if err != nil {
		return Summary{}, err
	}
	for rs.Next() {
		var state, class string
		var n int
		if err := rs.Scan(&state, &class, &n); err != nil {
			rs.Close()
			return Summary{}, err
		}
		if state == stateQueued {
			s.Queued[class] += n
		} else {
			s.Running[class] += n
		}
	}
	if err := rs.Close(); err != nil {
		return Summary{}, err
	}
	if err := rs.Err(); err != nil {
		return Summary{}, err
	}
	since := now.Add(-24 * time.Hour).UnixMilli()
	rs, err = j.db.QueryContext(ctx, `SELECT state, error, COUNT(*) FROM media_jobs
		WHERE state IN ('done', 'failed') AND settled = 1 AND ended_at >= ? GROUP BY state, error`, since)
	if err != nil {
		return Summary{}, err
	}
	defer rs.Close()
	for rs.Next() {
		var state, code string
		var n int
		if err := rs.Scan(&state, &code, &n); err != nil {
			return Summary{}, err
		}
		if state == stateDone {
			s.Done24h += n
		} else {
			s.Failed24h += n
			s.FailedByCode[code] += n
		}
	}
	return s, rs.Err()
}
