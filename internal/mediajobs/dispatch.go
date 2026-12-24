package mediajobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// The two values of JobLimits.GrantedBy.
const (
	grantedByClass     = "class"
	grantedByAllowance = "allowance"
)

// candidatesSQL lists a class's dispatchable rows: queued, not retired,
// the account served least recently first (its latest dispatched_at, 0
// when never dispatched), then the oldest submission, then the primary
// key so the order is total.
const candidatesSQL = `SELECT ` + jobColumns + ` FROM media_jobs q
	WHERE q.state = 'queued' AND q.retired_at = 0 AND q.class = ?
	ORDER BY COALESCE((SELECT MAX(d.dispatched_at) FROM media_jobs d WHERE d.account = q.account), 0),
		q.submitted_at, q.account, q.app, q.incarnation, q.job_id`

// liveSQL counts the rows holding a place of a class: a dispatched
// execution whose task is not confirmed stopped, whatever their state or
// retirement (I6).
const liveSQL = `SELECT COUNT(*) FROM media_jobs WHERE class = ? AND execution_id != '' AND task_stopped = 0`

// caps are the class's deployment and per-account places.
func (j *Jobs) caps(class string) (deployment, account int, ok bool) {
	switch class {
	case media.ClassShort:
		return j.d.Limits.Short, j.d.Limits.AccountShort, true
	case media.ClassLong:
		return j.d.Limits.Long, j.d.Limits.AccountLong, true
	}
	return 0, 0, false
}

type allowance struct {
	minutes int64
	err     error
}

// DispatchNext moves the next eligible queued row of the class to
// running; nil, nil when nothing is eligible.
//
// Candidates come in candidatesSQL's order, from accounts under their
// per-class cap while the class is under its deployment cap. A class key
// whose revision CheckRevision refuses keeps all its rows queued for this
// call. A row whose store is gone or another incarnation fails
// store_changed, one whose store denies writes fails
// store_writes_denied; a row whose allowance leaves under MinDeadline
// waits while its account has another execution live, else fails
// allowance_exceeded. All of those are uncharged and settled, and the
// search goes on to the next candidate.
func (j *Jobs) DispatchNext(ctx context.Context, class string, now time.Time) (*Launch, error) {
	if j.d.Engine == nil {
		return nil, nil
	}
	if j.d.Stores == nil {
		return nil, errors.New("mediajobs: no store guard")
	}
	deployCap, accountCap, ok := j.caps(class)
	if !ok {
		return nil, fmt.Errorf("mediajobs: unknown class %q", class)
	}
	var live int
	if err := j.db.QueryRowContext(ctx, liveSQL, class).Scan(&live); err != nil {
		return nil, err
	}
	if live >= deployCap {
		return nil, nil
	}
	accountLive, err := j.accountLive(ctx, class)
	if err != nil {
		return nil, err
	}
	cands, err := queryJobs(ctx, j.db, candidatesSQL, class)
	if err != nil {
		return nil, err
	}
	checked := map[media.ClassKey]error{}
	allowances := map[string]allowance{}
	for _, c := range cands {
		if accountLive[c.Account] >= accountCap {
			continue
		}
		k := media.ClassKey{Preset: c.Preset, Class: c.Class}
		revErr, seen := checked[k]
		if !seen {
			// The revision Run will use is the one just checked.
			revErr = j.d.Engine.CheckRevision(ctx, k)
			checked[k] = revErr
			if revErr != nil {
				j.logf("dispatch %s: revision refused, its rows stay queued: %v", k, revErr)
			}
		}
		if revErr != nil {
			continue
		}
		a, seen := allowances[c.Account]
		if !seen {
			a = j.allowance(ctx, c.Account)
			allowances[c.Account] = a
			if a.err != nil {
				j.logf("dispatch: allowance of %s: %v; its rows stay queued", c.Account, a.err)
			}
		}
		if a.err != nil {
			continue
		}
		l, err := j.dispatchRow(ctx, c, a.minutes, deployCap, accountCap, now)
		if err != nil {
			return nil, err
		}
		if l != nil {
			return l, nil
		}
	}
	return nil, nil
}

// accountLive is each account's places held in the class.
func (j *Jobs) accountLive(ctx context.Context, class string) (map[string]int, error) {
	rs, err := j.db.QueryContext(ctx, `SELECT account, COUNT(*) FROM media_jobs
		WHERE class = ? AND execution_id != '' AND task_stopped = 0 GROUP BY account`, class)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := map[string]int{}
	for rs.Next() {
		var a string
		var n int
		if err := rs.Scan(&a, &n); err != nil {
			return nil, err
		}
		out[a] = n
	}
	return out, rs.Err()
}

func (j *Jobs) allowance(ctx context.Context, account string) allowance {
	if j.d.Allowance == nil {
		return allowance{}
	}
	m, err := j.d.Allowance(ctx, account)
	if err == nil && m < 0 {
		err = fmt.Errorf("negative allowance %d", m)
	}
	return allowance{minutes: m, err: err}
}

// floorDiv is a/b rounded toward negative infinity, b > 0.
func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && a < 0 {
		q--
	}
	return q
}

// fit is the row's granted and deadline seconds and what limited the
// grant, given the account's usage and allowance in minutes (0: none).
func (j *Jobs) fit(k media.ClassKey, u Usage, limit int64) (grantedS, deadlineS int64, by string, err error) {
	spec, ok := media.Class(k)
	if !ok {
		return 0, 0, "", fmt.Errorf("mediajobs: unknown class %s", k)
	}
	grantedMS := j.d.Limits.Granted(k).Milliseconds()
	deadline := spec.Deadline
	if deadline > media.MaxDeadline {
		deadline = media.MaxDeadline
	}
	deadlineMS := deadline.Milliseconds()
	by = grantedByClass
	if limit > 0 && limit <= math.MaxInt64/(4*unitsPerMinute) {
		// The reservation's weight (spec §11 A7): the long video class's
		// source may be above 1080p, so its grant and deadline fit the
		// allowance at weight 2.
		w := media.ReserveWeightTenths(k)
		if w <= 0 {
			return 0, 0, "", fmt.Errorf("mediajobs: preset %s has no weight", k.Preset)
		}
		r := 2*limit*unitsPerMinute - (u.Charged + u.Reserved)
		perMS := floorDiv(r, w)
		if perMS < grantedMS {
			grantedMS, by = perMS, grantedByAllowance
		}
		if d := perMS - media.StopGrace.Milliseconds(); d < deadlineMS {
			deadlineMS = d
		}
	}
	return floorDiv(grantedMS, 1000), floorDiv(deadlineMS, 1000), by, nil
}

// dispatchRow re-checks one candidate's store under its walk lock and, in
// one transaction, recounts capacity, fits the reservation and commits
// the dispatch or the row's failure. nil when the row did not dispatch.
func (j *Jobs) dispatchRow(ctx context.Context, c Job, limit int64, deployCap, accountCap int, now time.Time) (*Launch, error) {
	execution, err := media.NewExecutionID()
	if err != nil {
		return nil, err
	}
	unlock := j.d.Stores.Lock(c.Account, c.App)
	defer unlock()
	facts, err := j.d.Stores.Current(ctx, c.Account, c.App)
	if err != nil {
		j.logf("dispatch %s: store record: %v; the row stays queued", keyOf(c), err)
		return nil, nil
	}
	code := ""
	switch {
	case !facts.Exists || facts.Incarnation != c.Incarnation:
		code = media.CodeStoreChanged
	case facts.WritesDenied:
		code = media.CodeStoreWritesDenied
	}
	k := keyOf(c) // execution "": a queued row has none
	ck := media.ClassKey{Preset: c.Preset, Class: c.Class}
	var launch *Launch
	err = j.inTx(ctx, func(tx *sql.Tx) error {
		if code != "" {
			return j.failQueued(ctx, tx, k, code, now)
		}
		var live, mine, others int
		if err := tx.QueryRowContext(ctx, liveSQL, c.Class).Scan(&live); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, liveSQL+` AND account = ?`, c.Class, c.Account).Scan(&mine); err != nil {
			return err
		}
		if live >= deployCap || mine >= accountCap {
			return nil
		}
		u, err := usage(ctx, tx, c.Account, now)
		if err != nil {
			return err
		}
		grantedS, deadlineS, by, err := j.fit(ck, u, limit)
		if err != nil {
			return err
		}
		if deadlineS*1000 < media.MinDeadline.Milliseconds() {
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM media_jobs
				WHERE account = ? AND execution_id != '' AND task_stopped = 0`, c.Account).Scan(&others); err != nil {
				return err
			}
			if others > 0 {
				return nil // waits for the account's live execution to settle
			}
			return j.failQueued(ctx, tx, k, media.CodeAllowanceExceeded, now)
		}
		ok, err := guarded(ctx, tx, `UPDATE media_jobs SET state = 'running', execution_id = ?, task_arn = '',
			dispatched_at = ?, granted_s = ?, deadline_s = ?, task_stopped = 0, error = ''
			WHERE `+keyWhere+` AND state = 'queued' AND retired_at = 0`,
			k.args(execution, ceilStamp(now), grantedS, deadlineS)...)
		if err != nil {
			return err
		}
		if !ok {
			j.logf("dispatch %s: dropped, the row is no longer queued", k)
			return nil
		}
		rows, err := queryJobs(ctx, tx, `SELECT `+jobColumns+` FROM media_jobs WHERE `+keyWhere, key{c.Account, c.App, c.Incarnation, c.ID, execution}.args()...)
		if err != nil {
			return err
		}
		if len(rows) != 1 {
			return errors.New("mediajobs: the dispatched row is not there")
		}
		launch = &Launch{job: rows[0], grantedBy: by}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return launch, nil
}

// failQueued fails a queued row at dispatch: settled, uncharged, nothing
// to clean. The dispatch guard: queued and not retired.
func (j *Jobs) failQueued(ctx context.Context, tx *sql.Tx, k key, code string, now time.Time) error {
	ok, err := guarded(ctx, tx, `UPDATE media_jobs SET state = 'failed', error = ?, settled = 1, charged_ms = 0,
		cleanup_due = 0, ended_at = ?
		WHERE `+keyWhere+` AND state = 'queued' AND retired_at = 0`, k.args(code, stamp(now))...)
	if err != nil {
		return err
	}
	if !ok {
		j.logf("dispatch %s: %s dropped, the row is no longer queued", k, code)
	} else {
		j.logf("dispatch %s: failed %s", k, code)
	}
	return nil
}

// grantBound is the moment every transfer of an execution dispatched at
// dispatched has expired: Launch mints the grant at most
// media.GrantMintSlack after dispatch and refuses one that expires more
// than media.GrantLifetime after that. From then on S3 refuses every new
// request through a transfer of the execution, the result's included, so
// a cleanup at or after it cannot be undone by a request that begins
// later (spec §11 A8, drills F1). Before it, a create-only PUT from a
// leaked transfer succeeds over a deleted result, as over a delete
// marker. S3 checks a presigned request's expiry when the request begins,
// so a PUT begun before the bound can still complete after the cleanup:
// A8's stated residual, which the lifecycle rules catch for a result.
func grantBound(dispatched time.Time) time.Time {
	return dispatched.Add(media.GrantLifetime + media.GrantMintSlack)
}

// grantBoundMS is grantBound's offset from dispatched_at, in the
// column's milliseconds.
const grantBoundMS = int64((media.GrantLifetime + media.GrantMintSlack) / time.Millisecond)

// cleanupDueSQL is the cleanup_due of a row whose task stopped: the
// observation (its first parameter) or the row's grant bound (dispatched_at
// plus its second, grantBoundMS), whichever is later. Cleanup runs after
// the task stopped so that the task writes nothing more (spec §5.3), and
// after the grant bound so that nothing holding its transfers can begin a
// write afterwards (one begun before may still complete; grantBound):
// a task's transfers are readable from ECS by any principal that may
// describe it (spec §5.5), and the deployment bucket is versioned.
const cleanupDueSQL = `MAX(?, dispatched_at + ?)`

// Launch mints the grant and starts the task of a dispatched row. It
// refuses a launch more than media.GrantMintSlack after the row's
// dispatched_at (a console that stalled between DispatchNext and Launch):
// no Grant and no Run, and the row settles through the ordinary paths.
// The cleanup bound (dispatched_at + GrantLifetime + GrantMintSlack)
// relies on it.
//
// A grant error or a *media.Rejected from Run is a definitive rejection:
// the row is "never started" (retryable for a grant error, as the
// rejection says otherwise) and Launch answers nil. So is ctx ending
// before Run is called. Any other Run error is ambiguous: the row is left
// for recovery and the error returned.
//
// A release caused by ctx ending (a shutdown during the grant, or between
// the grant and Run) is no strike against the row: it goes back to queued
// with start_failures as it was (whole-branch review round 2, P3-4).
func (j *Jobs) Launch(ctx context.Context, l *Launch, now time.Time) error {
	_, err := j.launch(ctx, l, now)
	return err
}

// launch is Launch; started is true only when Run created the task and
// its ARN was recorded, so the row is running with a task.
func (j *Jobs) launch(ctx context.Context, l *Launch, now time.Time) (started bool, err error) {
	if l == nil {
		return false, errors.New("mediajobs: nil launch")
	}
	if j.d.Engine == nil || j.d.Grants == nil {
		return false, errors.New("mediajobs: no engine configured")
	}
	job := l.job
	k := keyOf(job)
	bound := grantBound(job.DispatchedAt)
	if now.Sub(job.DispatchedAt) > media.GrantMintSlack {
		j.logf("launch %s: stale, dispatched %s ago", k, now.Sub(job.DispatchedAt))
		if err := j.release(ctx, k, true, true, false, now); err != nil {
			return false, err
		}
		return false, ErrLaunchStale
	}
	prefix := media.OutputPrefix(job.Key, job.ETag, job.Preset, job.Execution)
	gr := media.GrantRequest{Bucket: job.Bucket, SourceKey: job.Key, SourceETag: job.ETag, OutputPrefix: prefix, Execution: job.Execution}
	for _, n := range media.OutputNames(job.Preset) {
		gr.Outputs = append(gr.Outputs, media.OutputFile{Name: n, ContentType: media.ContentType(n)})
	}
	transfers, expiry, err := j.d.Grants.Grant(ctx, gr)
	if err != nil {
		if ctx.Err() != nil {
			j.logf("launch %s: grant: %v; the launch was cancelled, back to queued", k, err)
			return false, j.release(ctx, k, true, false, false, now)
		}
		j.logf("launch %s: grant: %v; rejected, retryable", k, err)
		return false, j.release(ctx, k, true, true, false, now)
	}
	if expiry.After(bound) {
		// Run would let a PUT land after the row's cleanup.
		j.logf("launch %s: the grant expires at %s, after the cleanup bound %s", k, expiry.UTC().Format(time.RFC3339), bound.UTC().Format(time.RFC3339))
		if err := j.release(ctx, k, true, true, false, now); err != nil {
			return false, err
		}
		return false, ErrLaunchStale
	}
	maxMS, maxHDRMS, maxHiMS, hiNeedsLong := j.d.Limits.AudioMax.Milliseconds(), int64(0), int64(0), false
	if job.Preset == media.PresetVideo720p {
		maxMS, maxHDRMS, maxHiMS = j.d.Limits.VideoMax.Milliseconds(), j.d.Limits.MaxHDR().Milliseconds(), j.d.Limits.VideoMaxHi.Milliseconds()
		spec, _ := media.Class(media.ClassKey{Preset: job.Preset, Class: job.Class})
		hiNeedsLong = !spec.TakesAbove1080p
	}
	p := media.Payload{
		V: media.PayloadVersion, Execution: job.Execution, Preset: job.Preset,
		Limits: media.JobLimits{
			SourceBytes: j.d.Limits.MaxBytes(job.Preset),
			GrantedMS:   job.GrantedS * 1000,
			GrantedBy:   l.grantedBy,
			MaxMS:       maxMS,
			MaxHDRMS:    maxHDRMS,
			MaxHiMS:     maxHiMS,
			OutputBytes: media.MaxPutBytes,
			// The short video class takes nothing above 1080p (A7).
			Above1080pNeedsLong: hiNeedsLong,
		},
		Expiry:    expiry.Unix(),
		Transfers: transfers,
	}
	body, err := json.Marshal(p)
	if err == nil {
		err = p.Validate()
	}
	if err != nil {
		j.logf("launch %s: payload: %v; rejected", k, err)
		return false, j.release(ctx, k, false, true, false, now)
	}
	if err := ctx.Err(); err != nil {
		// Run is never called, so no task exists.
		j.logf("launch %s: %v before RunTask; the launch was cancelled, back to queued", k, err)
		return false, j.release(ctx, k, true, false, false, now)
	}
	arn, err := j.d.Engine.Run(ctx, media.RunRequest{
		Execution:    job.Execution,
		Class:        media.ClassKey{Preset: job.Preset, Class: job.Class},
		Payload:      body,
		Progress:     transfers.Progress,
		DeadlineS:    job.DeadlineS,
		GrantExpiry:  expiry,
		EphemeralGiB: media.EphemeralGiB(job.Bytes),
	})
	var rej *media.Rejected
	switch {
	case errors.As(err, &rej):
		j.logf("launch %s: %v", k, rej)
		// RunTask was called: its request, the transfers among its
		// overrides, is in the account's audit trail (spec §5.5).
		return false, j.release(ctx, k, rej.Retryable, true, true, now)
	case err != nil:
		return false, fmt.Errorf("mediajobs: launch %s: run, left for recovery: %w", k, err)
	}
	if err := j.recordARN(ctx, k, arn); err != nil {
		return false, err
	}
	return true, nil
}

// recordARN is "task recorded" (from Launch) and "recovered ARN saved"
// (from Recover), each its own transaction.
func (j *Jobs) recordARN(ctx context.Context, k key, arn string) error {
	return j.inTx(ctx, func(tx *sql.Tx) error {
		ok, err := guarded(ctx, tx, `UPDATE media_jobs SET task_arn = ?
			WHERE `+keyWhere+` AND state = 'running' AND task_arn = '' AND task_stopped = 0`, k.args(arn)...)
		if err == nil && !ok {
			j.logf("task %s of %s: dropped, the row is no longer waiting for its ARN", arn, k)
		}
		return err
	})
}

// release is neverStarted for a launch that made no task: its grant
// failed, or Run was never called, or Run definitively refused it. These
// are the only definite non-launches; an ambiguous Run is never released
// here, and recovery never infers one from ECS's empty lists (A5). The
// write runs on a context detached from ctx, bounded by ReleaseTimeout: a
// shutdown that cancels the pass mid-launch would otherwise leave the row
// running with no task, holding its place and blocking its store's
// teardown until its engine_lost bound (branch review round 1, P2-1).
// strike is false when the cause was ctx ending, not the row or the
// engine. sent is true when RunTask was called, so the execution's
// transfers left the console (neverStarted).
func (j *Jobs) release(ctx context.Context, k key, retryable, strike, sent bool, now time.Time) error {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ReleaseTimeout)
	defer cancel()
	return j.neverStarted(rctx, k, retryable, strike, sent, now)
}

// neverStarted is "launch rejected" and "never started" in one
// transaction: task_stopped, start_failures + 1 when strike, then a
// retired row fails retired; with no strike, or a retryable cause on the
// first failure, the row goes back to queued; anything else fails
// engine_unavailable. All uncharged.
//
// sent is true when RunTask was called for the execution: a task was
// created and never started, or RunTask refused the request. Either way
// the transfers left the console, in the task's overrides, which any
// principal that may describe it can read, and in the account's audit
// trail (spec §5.5), and a create-only PUT through one succeeds until the
// grant expires. So the execution keeps a cleanup duty at its grant bound
// (spec §11 A8): a row that fails keeps its execution with cleanup_due at
// the bound; a row that goes back to queued, and so gives its execution
// up, keeps the duty in prior_execution and prior_cleanup_due, which
// Cleanup reads. A row goes back to queued after a strike once at most
// (its first failure), so it never holds two such duties; a requeue with
// no strike is never sent. Not sent, nothing was written and nothing is
// cleaned.
func (j *Jobs) neverStarted(ctx context.Context, k key, retryable, strike, sent bool, now time.Time) error {
	return j.inTx(ctx, func(tx *sql.Tx) error {
		const guard = ` AND state = 'running' AND task_stopped = 0 AND settled = 0`
		var failures int
		var retired, prior int64
		err := tx.QueryRowContext(ctx, `SELECT start_failures, retired_at, prior_cleanup_due FROM media_jobs WHERE `+keyWhere+guard, k.args()...).Scan(&failures, &retired, &prior)
		if errors.Is(err, sql.ErrNoRows) {
			j.logf("never started %s: dropped, the row is no longer live", k)
			return nil
		}
		if err != nil {
			return err
		}
		if strike {
			failures++
		}
		// cleanup is the failed row's cleanup_due: its grant bound when
		// sent, else none.
		cleanup, bound := `0`, int64(0)
		if sent {
			cleanup, bound = `dispatched_at + ?`, grantBoundMS
		}
		failArgs := func(code string) []any {
			if sent {
				return k.args(code, failures, bound, stamp(now))
			}
			return k.args(code, failures, stamp(now))
		}
		var ok bool
		switch {
		case retired > 0:
			ok, err = guarded(ctx, tx, `UPDATE media_jobs SET state = 'failed', error = ?, task_stopped = 1, start_failures = ?,
				settled = 1, charged_ms = 0, cleanup_due = `+cleanup+`, ended_at = ?
				WHERE `+keyWhere+guard, failArgs(media.CodeRetired)...)
		case !strike || (retryable && failures == 1):
			if sent && prior > 0 {
				// By the counting above this cannot happen; refuse rather
				// than lose the first duty.
				return fmt.Errorf("mediajobs: never started %s: a second execution to give up with a cleanup duty", k)
			}
			// SQLite evaluates every SET expression against the row as it
			// was, so prior_execution takes the execution being cleared.
			ok, err = guarded(ctx, tx, `UPDATE media_jobs SET state = 'queued', task_stopped = 1, start_failures = ?,
				prior_execution = CASE WHEN ? THEN execution_id ELSE prior_execution END,
				prior_cleanup_due = CASE WHEN ? THEN dispatched_at + ? ELSE prior_cleanup_due END,
				execution_id = '', task_arn = '', granted_s = 0, deadline_s = 0, error = ''
				WHERE `+keyWhere+guard, k.args(failures, sent, sent, grantBoundMS)...)
		default:
			ok, err = guarded(ctx, tx, `UPDATE media_jobs SET state = 'failed', error = ?, task_stopped = 1, start_failures = ?,
				settled = 1, charged_ms = 0, cleanup_due = `+cleanup+`, ended_at = ?
				WHERE `+keyWhere+guard, failArgs(media.CodeEngineUnavailable)...)
		}
		if err == nil && !ok {
			j.logf("never started %s: dropped", k)
		}
		return err
	})
}
