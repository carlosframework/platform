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

// beforeSuccessCommit, when set, runs after a stopped row's result and
// outputs have validated and before its done transaction begins. Tests
// use it to retire the row in that window; nil in production.
var beforeSuccessCommit func()

// describeBatch is the most ARNs one Describe carries (ECS's limit).
const describeBatch = 100

// liveGuard is the guard of "stopped, failure" and "unknown": the row is
// running, its task not yet confirmed stopped, and it is unsettled.
const liveGuard = ` AND state = 'running' AND task_stopped = 0 AND settled = 0`

// Track reads every row with a live task from the engine and settles the
// stopped ones. A retired row whose task still runs is stopped (outside
// any transaction) and settles on a later pass, once the engine reports
// the task stopped.
func (j *Jobs) Track(ctx context.Context, now time.Time) error {
	if j.d.Engine == nil {
		return nil
	}
	if j.d.Grants == nil {
		return errors.New("mediajobs: no grants configured")
	}
	rows, err := queryJobs(ctx, j.db, `SELECT `+jobColumns+` FROM media_jobs
		WHERE task_stopped = 0 AND task_arn != '' `+rowOrder)
	if err != nil {
		return err
	}
	tasks := map[string]media.Task{}
	for i := 0; i < len(rows); i += describeBatch {
		var arns []string
		for _, r := range rows[i:min(i+describeBatch, len(rows))] {
			arns = append(arns, r.TaskARN)
		}
		found, _, err := j.d.Engine.Describe(ctx, arns)
		if err != nil {
			return fmt.Errorf("mediajobs: describe: %w", err)
		}
		for _, t := range found {
			tasks[t.ARN] = t
		}
	}
	var errs []error
	for _, r := range rows {
		t, ok := tasks[r.TaskARN]
		if !ok {
			errs = append(errs, j.lostAfterRetention(ctx, r, now))
			continue
		}
		errs = append(errs, j.trackOne(ctx, r, t, now))
	}
	return errors.Join(errs...)
}

// runtimeMS is what ECS reports the task ran, rounded up to the
// millisecond, or the row's full bound when ECS gives no usable stop time.
func runtimeMS(r Job, t media.Task) int64 {
	if t.StoppedAt.IsZero() || t.StoppedAt.Before(t.StartedAt) {
		return (r.DeadlineS + stopGraceS) * 1000
	}
	d := t.StoppedAt.Sub(t.StartedAt)
	ms := d.Milliseconds()
	if time.Duration(ms)*time.Millisecond < d {
		ms++
	}
	return ms
}

// endedAt is when a stopped task ended, in Unix milliseconds, and the one
// timestamp rule of settlement. It is ECS's stop time, so the charge lands
// in the month the task stopped, however late the pass observes it (a
// restart across midnight on the last day of the month). When ECS gives no
// usable stop time (none, or before the start), the fallback is the
// observation time now. A valid stop time after now (the task stopped
// while this pass, which began before it, was running) gives ok false: the
// row is not settled in this pass, keeps its place and its reservation,
// and the next pass settles it at that stop time.
func endedAt(t media.Task, now time.Time) (ms int64, ok bool) {
	if t.StoppedAt.IsZero() || t.StoppedAt.Before(t.StartedAt) {
		return stamp(now), true
	}
	if t.StoppedAt.After(now) {
		return 0, false
	}
	return stamp(t.StoppedAt), true
}

// trackOne settles one row from its task's record.
func (j *Jobs) trackOne(ctx context.Context, r Job, t media.Task, now time.Time) error {
	retired := !r.RetiredAt.IsZero()
	if !t.Stopped {
		if retired {
			if err := j.d.Engine.Stop(ctx, r.TaskARN, "media job retired"); err != nil {
				j.logf("stop %s of retired %s: %v", r.TaskARN, keyOf(r), err)
			}
		}
		return nil
	}
	k := keyOf(r)
	if t.StartedAt.IsZero() {
		// The task was created: its overrides held the transfers.
		return j.neverStarted(ctx, k, true, true, true, now)
	}
	ended, ok := endedAt(t, now)
	if !ok {
		j.logf("track %s: stopped at %s, after this pass began; settled next pass", k, t.StoppedAt.UTC().Format(time.RFC3339Nano))
		return nil
	}
	ran := runtimeMS(r, t)
	if retired {
		return j.failStop(ctx, k, media.CodeRetired, ran, "", chargeWeight(r, nil), ended, now)
	}
	// The result object is read on every stop with a start time: a failed
	// stop takes its error from it when there is one (pre-flight F17).
	raw, rerr := j.d.Grants.ReadResult(ctx, r.Execution)
	if rerr != nil && !errors.Is(rerr, media.ErrNotFound) && !errors.Is(rerr, media.ErrResultTooLarge) {
		j.logf("result of %s: %v; left for the next pass", k, rerr)
		return nil
	}
	var res media.Result
	parsed := false
	if rerr == nil {
		var perr error
		if res, perr = media.ParseResult(raw, r.Execution, r.Preset); perr != nil {
			j.logf("result of %s: %v", k, perr)
		} else {
			parsed = true
		}
	}
	// The charge weight comes from the probe's dimensions in a result
	// that parsed, whatever the outcome; with none it is the class's
	// weight at or below 1080p (spec §11 A7).
	var facts *media.SourceFacts
	if parsed {
		facts = res.Source
	}
	weight := chargeWeight(r, facts)
	exit0 := t.CodecExit != nil && *t.CodecExit == media.ExitDone
	if exit0 && !(parsed && res.Error != "") {
		code := ""
		switch {
		case rerr != nil:
			j.logf("result of %s after exit 0: %v", k, rerr)
			code = media.CodeEngineFailed
		case !parsed:
			code = media.CodeEngineFailed
		case res.Source.DurationMS < 0 || res.Source.DurationMS > r.GrantedS*1000:
			j.logf("result of %s: duration %d ms outside 0 to %d s", k, res.Source.DurationMS, r.GrantedS)
			code = media.CodeEngineFailed
		default:
			var transient bool
			if code, transient = j.checkOutputs(ctx, r, res); transient {
				return nil
			}
		}
		if code != "" {
			return j.failStop(ctx, k, code, ran, "", weight, ended, now)
		}
		// The stored result is the validated one, re-encoded, not the
		// bytes as read.
		validated, err := json.Marshal(res)
		if err != nil {
			return err
		}
		if beforeSuccessCommit != nil {
			beforeSuccessCommit()
		}
		return j.commitDone(ctx, k, ran, res.Source.DurationMS, string(validated), weight, ended, now)
	}
	resultErr, stored := "", ""
	if parsed && res.Error != "" {
		resultErr, stored = res.Error, string(raw)
	}
	return j.failStop(ctx, k, media.ClassifyStop(resultErr, t.CodecExit, t.DeadlineExit), ran, stored, weight, ended, now)
}

// chargeWeight is the weight a settled row is charged at
// (media.ChargeWeightTenths): above 1080p when the probe's facts say so,
// on a class that takes such a source; otherwise, facts or none, the
// weight at or below 1080p. It is never above the row's reservation
// weight.
func chargeWeight(r Job, s *media.SourceFacts) int64 {
	hi := r.Preset == media.PresetVideo720p && s != nil && media.Above1080p(s.Width, s.Height)
	return media.ChargeWeightTenths(media.ClassKey{Preset: r.Preset, Class: r.Class}, hi)
}

// checkOutputs HEADs each output the result reports: absent, a size other
// than the reported one, or an ETag other than the reported one is
// engine_failed. The reported ETag is the MD5 of the bytes the codec
// sent (ParseResult requires one), which S3 answers as the ETag of a
// single-part PUT under SSE-S3 (and MinIO likewise), so the comparison
// is exact and nothing is taken from HEAD: the app's own credentials can
// write under derived/, and an object it swapped in after a lost upload
// answer, even of the same length, fails here (plan 3 Task 6 fix 1,
// Astra P1). transient is a HEAD that failed otherwise, ErrDenied
// included (a console that lost its HEAD permission must not fail and
// clean every finishing job): the row is left for the next pass.
func (j *Jobs) checkOutputs(ctx context.Context, r Job, res media.Result) (code string, transient bool) {
	prefix := media.OutputPrefix(r.Key, r.ETag, r.Preset, r.Execution)
	for _, o := range res.Outputs {
		h, err := j.d.Grants.Head(ctx, r.Bucket, prefix+o.Name)
		switch {
		case errors.Is(err, media.ErrNotFound):
			j.logf("output %s of %s: %v", o.Name, keyOf(r), err)
			return media.CodeEngineFailed, false
		case err != nil:
			j.logf("output %s of %s: %v; left for the next pass", o.Name, keyOf(r), err)
			return "", true
		case h.Size != o.Bytes:
			j.logf("output %s of %s is %d bytes, the result says %d", o.Name, keyOf(r), h.Size, o.Bytes)
			return media.CodeEngineFailed, false
		case o.ETag != h.ETag:
			j.logf("output %s of %s has ETag %q, the result says %q", o.Name, keyOf(r), h.ETag, o.ETag)
			return media.CodeEngineFailed, false
		}
	}
	return "", false
}

// commitDone is "stopped, success". When its guard matches nothing
// because the row was retired meanwhile, "stopped, failure" runs in the
// same transaction with retired: a retired row never commits done.
// ended is endedAt's; cleanup is due at now, the observation, or at the
// row's grant bound if that is later (cleanupDueSQL). weight is
// chargeWeight's, written with the charge.
func (j *Jobs) commitDone(ctx context.Context, k key, chargedMS, sourceMS int64, result string, weight, ended int64, now time.Time) error {
	due := stamp(now)
	return j.inTx(ctx, func(tx *sql.Tx) error {
		ok, err := guarded(ctx, tx, `UPDATE media_jobs SET state = 'done', error = '', charged_ms = ?, source_ms = ?, result = ?,
			settled = 1, task_stopped = 1, cleanup_due = `+cleanupDueSQL+`, ended_at = ?, weight_tenths = ?
			WHERE `+keyWhere+liveGuard+` AND retired_at = 0`, k.args(chargedMS, sourceMS, result, due, grantBoundMS, ended, weight)...)
		if err != nil || ok {
			return err
		}
		ok, err = guarded(ctx, tx, `UPDATE media_jobs SET state = 'failed', error = ?, charged_ms = ?, source_ms = 0, result = '',
			settled = 1, task_stopped = 1, cleanup_due = `+cleanupDueSQL+`, ended_at = ?, weight_tenths = ?
			WHERE `+keyWhere+liveGuard+` AND retired_at > 0`, k.args(media.CodeRetired, chargedMS, due, grantBoundMS, ended, weight)...)
		if err != nil {
			return err
		}
		if ok {
			j.logf("done %s: retired meanwhile, failed retired", k)
		} else {
			j.logf("done %s: dropped, the row is no longer live", k)
		}
		return nil
	})
}

// failStop is "stopped, failure": failed with code, charged ECS's
// runtime at weight (chargeWeight's), settled, stopped, ended at ended
// (endedAt's), cleanup due now or at the row's grant bound if that is
// later (cleanupDueSQL). result is the result object when the code came
// from it, else "".
func (j *Jobs) failStop(ctx context.Context, k key, code string, chargedMS int64, result string, weight, ended int64, now time.Time) error {
	due := stamp(now)
	return j.inTx(ctx, func(tx *sql.Tx) error {
		ok, err := guarded(ctx, tx, `UPDATE media_jobs SET state = 'failed', error = ?, charged_ms = ?, source_ms = 0, result = ?,
			settled = 1, task_stopped = 1, cleanup_due = `+cleanupDueSQL+`, ended_at = ?, weight_tenths = ?
			WHERE `+keyWhere+liveGuard, k.args(code, chargedMS, result, due, grantBoundMS, ended, weight)...)
		if err == nil && !ok {
			j.logf("failed %s %s: dropped, the row is no longer live", k, code)
		}
		return err
	})
}

// lostAfterRetention is "unknown": a live row the engine has no record
// of, past dispatched_at + deadline_s + stop grace + EngineRecordRetention,
// fails engine_lost, cleaned once the grant can no longer be used. Before
// that it is left alone, holding its execution, its place and its cleanup
// duty: an empty answer from ECS is never taken as proof that no task ran,
// as ECS's lists are eventually consistent and an ambiguous RunTask can
// create its task after the call returned (whole-branch review round 2,
// amendment A5).
//
// The charge rests on whether a task of the execution was ever observed,
// that is, whether the row holds a task ARN when it settles: with one it
// is charged its full bound, as ECS can no longer say how long the task
// ran; with none it is charged nothing. The test is in the UPDATE itself,
// so it reads the row as it settles. ECS has no stop time to give, so
// ended_at is endedAt's fallback, the observation time now. No result is
// read, so the weight is the class's at or below 1080p (chargeWeight).
func (j *Jobs) lostAfterRetention(ctx context.Context, r Job, now time.Time) error {
	bound := r.DispatchedAt.Add(time.Duration(r.DeadlineS)*time.Second + media.StopGrace + media.EngineRecordRetention)
	if !now.After(bound) {
		return nil
	}
	k := keyOf(r)
	cleanup := grantBound(r.DispatchedAt).UnixMilli()
	return j.inTx(ctx, func(tx *sql.Tx) error {
		ok, err := guarded(ctx, tx, `UPDATE media_jobs SET state = 'failed', error = ?,
			charged_ms = CASE WHEN task_arn = '' THEN 0 ELSE ? END, source_ms = 0, result = '',
			settled = 1, task_stopped = 1, cleanup_due = ?, ended_at = ?, weight_tenths = ?
			WHERE `+keyWhere+liveGuard, k.args(media.CodeEngineLost, (r.DeadlineS+stopGraceS)*1000, cleanup, stamp(now), chargeWeight(r, nil))...)
		if err == nil && !ok {
			j.logf("lost %s: dropped, the row is no longer live", k)
		}
		return err
	})
}

// Recover finds the task of every running row with no ARN by its
// execution id. Found: the ARN is saved in its own transaction and
// nothing else is done to the row here. Not found: the row keeps its
// execution and its place until lostAfterRetention's bound, however often
// the lists come back empty. It never calls Run.
func (j *Jobs) Recover(ctx context.Context, now time.Time) error {
	if j.d.Engine == nil {
		return nil
	}
	rows, err := queryJobs(ctx, j.db, `SELECT `+jobColumns+` FROM media_jobs
		WHERE state = 'running' AND task_arn = '' AND task_stopped = 0 AND execution_id != '' `+rowOrder)
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range rows {
		t, found, err := j.d.Engine.ListByStartedBy(ctx, r.Execution)
		switch {
		case err != nil:
			j.logf("recover %s: %v", keyOf(r), err)
		case found:
			errs = append(errs, j.recordARN(ctx, keyOf(r), t.ARN))
		default:
			errs = append(errs, j.lostAfterRetention(ctx, r, now))
		}
	}
	return errors.Join(errs...)
}
