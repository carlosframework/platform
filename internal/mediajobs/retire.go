package mediajobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// scopeWhere selects a scope's rows: the account's, and with an app named
// only that app's.
const scopeWhere = `account = ? AND (? = '' OR app = ?)`

func (s Scope) args(extra ...any) []any {
	return append(extra, s.Account, s.App, s.App)
}

// Retire retires the scope's rows for a teardown and stops their tasks;
// pending is the scope's rows whose task is not yet confirmed stopped. The
// caller holds the store walk lock and tears down only when pending is 0.
//
// It runs in two phases, so a teardown refused while tasks stop hides as
// little as it can (plan 2 Task 7 fix round 1):
//
//  1. Every call: in one transaction each unsettled row of the scope gets
//     retired_at (queued, running, and done with its task yet to stop), and
//     a queued one becomes failed retired, settled and uncharged. A done
//     one stays done. It is retired here, not in phase 2, because its task
//     holds the teardown up, and because an account that is already gone is
//     found again only by a row that is retired (retireGone). Then, outside it, every retired row
//     of the scope with an ARN and a live task is stopped; it settles on a
//     later Track. With a nil engine nothing is stopped and the count is
//     still answered.
//  2. Only when pending is 0, counted in the same transaction that marks
//     them: the scope's settled rows (done or failed) get retired_at too,
//     immediately before the teardown. While pending is above 0 they are
//     left as they are, so a refused teardown keeps its done jobs visible
//     and repeatable. A teardown that then fails leaves them retired, the
//     store keeping its incarnation: pre-flight F3's case.
func (j *Jobs) Retire(ctx context.Context, s Scope, now time.Time) (pending int, err error) {
	if s.Account == "" {
		return 0, errors.New("mediajobs: retire needs an account")
	}
	ms := stamp(now)
	err = j.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE media_jobs SET retired_at = ?, state = 'failed', error = ?,
			settled = 1, charged_ms = 0, cleanup_due = 0, ended_at = ?
			WHERE `+scopeWhere+` AND retired_at = 0 AND state = 'queued'`, s.args(ms, media.CodeRetired, ms)...); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE media_jobs SET retired_at = ?
			WHERE `+scopeWhere+` AND retired_at = 0 AND settled = 0`, s.args(ms)...)
		return err
	})
	if err != nil {
		return 0, err
	}
	if j.d.Engine != nil {
		live, err := queryJobs(ctx, j.db, `SELECT `+jobColumns+` FROM media_jobs
			WHERE `+scopeWhere+` AND retired_at > 0 AND task_stopped = 0 AND task_arn != '' `+rowOrder, s.args()...)
		if err != nil {
			return 0, err
		}
		for _, r := range live {
			if err := j.d.Engine.Stop(ctx, r.TaskARN, "media job retired"); err != nil {
				j.logf("retire: stop %s of %s: %v", r.TaskARN, keyOf(r), err)
			}
		}
	}
	err = j.inTx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM media_jobs WHERE `+scopeWhere+` AND task_stopped = 0`, s.args()...).Scan(&pending); err != nil {
			return err
		}
		if pending > 0 {
			return nil
		}
		_, err := tx.ExecContext(ctx, `UPDATE media_jobs SET retired_at = ? WHERE `+scopeWhere+` AND retired_at = 0`, s.args(ms)...)
		return err
	})
	if err != nil {
		return 0, err
	}
	return pending, nil
}

// Cleanup deletes the result objects, and the outputs of rows that did not
// end done, of rows whose cleanup is due: cleanup_due in (0, now] and the
// task confirmed stopped, settled rows included. A row whose deletes fail
// keeps its cleanup_due for the next pass.
func (j *Jobs) Cleanup(ctx context.Context, now time.Time) error {
	if j.d.Grants == nil {
		return nil
	}
	ms := now.UnixMilli()
	rows, err := queryJobs(ctx, j.db, `SELECT `+jobColumns+` FROM media_jobs
		WHERE cleanup_due > 0 AND cleanup_due <= ? AND task_stopped = 1 `+rowOrder, ms)
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range rows {
		k := keyOf(r)
		if r.Execution != "" {
			if err := j.d.Grants.DeleteResult(ctx, r.Execution); err != nil {
				j.logf("cleanup %s: result: %v", k, err)
				continue
			}
			if r.State != stateDone {
				prefix := media.OutputPrefix(r.Key, r.ETag, r.Preset, r.Execution)
				var keys []string
				for _, n := range media.OutputNames(r.Preset) {
					keys = append(keys, prefix+n)
				}
				if err := j.d.Grants.DeleteOutputs(ctx, r.Bucket, keys); err != nil {
					j.logf("cleanup %s: outputs: %v", k, err)
					continue
				}
			}
		}
		errs = append(errs, j.inTx(ctx, func(tx *sql.Tx) error {
			ok, err := guarded(ctx, tx, `UPDATE media_jobs SET cleanup_due = 0
				WHERE `+keyWhere+` AND cleanup_due > 0 AND cleanup_due <= ? AND task_stopped = 1`, append(k.args(), ms)...)
			if err == nil && !ok {
				j.logf("cleanup %s: dropped", k)
			}
			return err
		}))
	}
	errs = append(errs, j.cleanupPrior(ctx, ms))
	return errors.Join(errs...)
}

// cleanupPrior carries out the due cleanup duties of executions rows gave
// up when they went back to queued (neverStarted): the result object and
// the three outputs, as for a row that did not end done. A duty whose
// deletes fail is kept for the next pass.
func (j *Jobs) cleanupPrior(ctx context.Context, ms int64) error {
	rs, err := j.db.QueryContext(ctx, `SELECT account, app, incarnation, job_id, bucket, key, etag, preset, prior_execution
		FROM media_jobs WHERE prior_cleanup_due > 0 AND prior_cleanup_due <= ? `+rowOrder, ms)
	if err != nil {
		return err
	}
	type duty struct{ account, app, incarnation, id, bucket, key, etag, preset, execution string }
	var duties []duty
	for rs.Next() {
		var d duty
		if err := rs.Scan(&d.account, &d.app, &d.incarnation, &d.id, &d.bucket, &d.key, &d.etag, &d.preset, &d.execution); err != nil {
			rs.Close()
			return err
		}
		duties = append(duties, d)
	}
	rs.Close()
	if err := rs.Err(); err != nil {
		return err
	}
	var errs []error
	for _, d := range duties {
		name := key{d.account, d.app, d.incarnation, d.id, d.execution}
		if d.execution == "" {
			errs = append(errs, fmt.Errorf("mediajobs: cleanup %s: a prior cleanup duty with no execution", name))
			continue
		}
		if err := j.d.Grants.DeleteResult(ctx, d.execution); err != nil {
			j.logf("cleanup %s (given up): result: %v", name, err)
			continue
		}
		prefix := media.OutputPrefix(d.key, d.etag, d.preset, d.execution)
		var keys []string
		for _, n := range media.OutputNames(d.preset) {
			keys = append(keys, prefix+n)
		}
		if err := j.d.Grants.DeleteOutputs(ctx, d.bucket, keys); err != nil {
			j.logf("cleanup %s (given up): outputs: %v", name, err)
			continue
		}
		errs = append(errs, j.inTx(ctx, func(tx *sql.Tx) error {
			ok, err := guarded(ctx, tx, `UPDATE media_jobs SET prior_execution = '', prior_cleanup_due = 0
				WHERE account = ? AND app = ? AND incarnation = ? AND job_id = ? AND prior_execution = ?
				AND prior_cleanup_due > 0 AND prior_cleanup_due <= ?`, d.account, d.app, d.incarnation, d.id, d.execution, ms)
			if err == nil && !ok {
				j.logf("cleanup %s (given up): dropped", name)
			}
			return err
		}))
	}
	return errors.Join(errs...)
}

// Prune deletes settled, stopped, cleaned rows that are retired or failed,
// FailedRetention after they ended; cleaned includes any duty for an
// execution the row gave up. done rows of a live store are kept.
func (j *Jobs) Prune(ctx context.Context, now time.Time) error {
	return j.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM media_jobs
			WHERE settled = 1 AND task_stopped = 1 AND cleanup_due = 0 AND prior_cleanup_due = 0 AND (retired_at > 0 OR state = 'failed')
			AND ended_at < ?`, now.Add(-media.FailedRetention).UnixMilli())
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			j.logf("pruned %d rows", n)
		}
		return nil
	})
}
