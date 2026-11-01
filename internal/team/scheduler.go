package team

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

const attemptColumns = `id, job_id, step_id, number, runner, workspace, fence, lease_deadline, state, containment, stop_requested, stop_acked, provider, model, effort, outcome, created_at, updated_at`

func scanAttempt(r rowScanner) (Attempt, error) {
	var a Attempt
	var lease, state, cont, stopReq, stopAck, created, updated string
	if err := r.Scan(&a.ID, &a.Job, &a.Step, &a.Number, &a.Runner, &a.Workspace, &a.Fence, &lease, &state, &cont, &stopReq, &stopAck,
		&a.Provider, &a.Model, &a.Effort, &a.Outcome, &created, &updated); err != nil {
		return a, err
	}
	a.State, a.Containment = AttemptState(state), Containment(cont)
	if !a.State.Valid() || (a.Containment != ContainmentPending && a.Containment != ContainmentContained) {
		return a, fail(CodeUnknownKind, "attempt %d stored %q/%q", a.ID, state, cont)
	}
	a.LeaseDeadline, a.StopRequested, a.StopAcked = parseTS(lease), parseTS(stopReq), parseTS(stopAck)
	a.CreatedAt, a.UpdatedAt = parseTS(created), parseTS(updated)
	return a, nil
}

func loadAttempt(ctx context.Context, tx *sql.Tx, job JobID, id AttemptID) (Attempt, error) {
	a, err := scanAttempt(tx.QueryRowContext(ctx, `SELECT `+attemptColumns+` FROM attempts WHERE job_id=? AND id=?`, int64(job), int64(id)))
	if errors.Is(err, sql.ErrNoRows) {
		return a, fail(CodeScope, "attempt %d", id)
	}
	return a, err
}

// holder is what a checked Handle resolves to inside a transaction.
type holder struct {
	job     jobRow
	step    Step
	attempt Attempt
}

// current resolves h against stored rows and fails closed on any
// difference: unknown attempt, other runner, fence behind the step's,
// attempt not active, lease expired. Nothing in h is trusted.
func current(ctx context.Context, tx *sql.Tx, scope Scope, h Handle, now time.Time) (holder, error) {
	j, err := loadJob(ctx, tx, scope)
	if err != nil {
		return holder{}, err
	}
	a, err := loadAttempt(ctx, tx, j.ID, h.Attempt)
	if err != nil {
		return holder{}, err
	}
	if a.Runner != h.Runner || a.Fence != h.Fence {
		return holder{}, fail(CodeFence, "handle does not match attempt %d", a.ID)
	}
	st, err := loadStep(ctx, tx, j.ID, a.Step)
	if err != nil {
		return holder{}, err
	}
	if st.Fence != a.Fence || st.Holder != a.ID {
		return holder{}, fail(CodeFence, "attempt %d fence %d, step at %d", a.ID, a.Fence, st.Fence)
	}
	if a.State != AttemptActive {
		return holder{}, fail(CodeFence, "attempt %d is %s", a.ID, a.State)
	}
	if !now.Before(a.LeaseDeadline) {
		return holder{}, fail(CodeLeaseExpired, "attempt %d lease ended %s", a.ID, a.LeaseDeadline.Format(time.RFC3339))
	}
	if j.State.Terminal() {
		return holder{}, fail(CodeState, "job %d is %s", j.ID, j.State)
	}
	return holder{job: j, step: st, attempt: a}, nil
}

// Claim takes the step for runner under a fresh attempt and fence. In one
// transaction it checks admission, job state and deadline, step state,
// containment of any prior attempt, dependencies, the per-step attempt
// cap, the job and account concurrency caps and the workspace identity,
// then writes the attempt with a lease and the step's next fence.
func (s *Store) Claim(ctx context.Context, scope Scope, stepKey, runner, workspace string) (Handle, error) {
	if runner == "" || workspace == "" {
		return Handle{}, fail(CodeInvalid, "claim needs runner and workspace identities")
	}
	var h Handle
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if err := admissionOpen(ctx, tx); err != nil {
			return err
		}
		now := s.clock.Now()
		j, err := loadJob(ctx, tx, scope)
		if err != nil {
			return err
		}
		switch {
		case j.State.Terminal():
			return fail(CodeState, "job %d is %s", j.ID, j.State)
		case j.State == JobWaiting && !j.Wait.claimable():
			return fail(CodeState, "job %d waiting for %s", j.ID, j.Wait)
		case j.State == JobVerifying:
			return fail(CodeState, "job %d is verifying", j.ID)
		}
		if now.Sub(j.CreatedAt) > time.Duration(j.Policy.JobSeconds)*time.Second {
			return fail(CodeQuota, "job %d past its %ds budget", j.ID, j.Policy.JobSeconds)
		}
		st, err := loadStepByKey(ctx, tx, j.ID, stepKey)
		if err != nil {
			return err
		}
		if st.State != StepPending && st.State != StepRunning {
			return fail(CodeState, "step %q is %s", st.Key, st.State)
		}
		// A prior attempt still pending containment blocks a reclaim, whatever
		// its lease says: expiry is not proof the worker stopped.
		var prior int64
		var priorState string
		err = tx.QueryRowContext(ctx, `SELECT id, state FROM attempts WHERE step_id=? AND containment='pending'`, int64(st.ID)).Scan(&prior, &priorState)
		switch {
		case err == nil:
			if AttemptState(priorState) == AttemptActive {
				a, err := loadAttempt(ctx, tx, j.ID, AttemptID(prior))
				if err != nil {
					return err
				}
				if now.Before(a.LeaseDeadline) {
					return fail(CodeState, "step %q held by attempt %d", st.Key, prior)
				}
			}
			// Expired, released or stopping: the supervisor's Contain comes first.
			return fail(CodeContainment, "attempt %d of step %q not yet contained", prior, st.Key)
		case !errors.Is(err, sql.ErrNoRows):
			return fail(CodeInvalid, "prior attempt: %v", err)
		}
		if st.State == StepRunning {
			// Running with no attempt pending containment cannot happen; refuse
			// rather than guess.
			return fail(CodeState, "step %q running without a live attempt", st.Key)
		}
		for _, dep := range st.DependsOn {
			d, err := loadStepByKey(ctx, tx, j.ID, dep)
			if err != nil {
				return err
			}
			if d.State != StepSucceeded {
				return fail(CodeDependency, "step %q waits for %q (%s)", st.Key, dep, d.State)
			}
		}
		if st.Attempts >= j.Policy.MaxAttemptsPerStep {
			return fail(CodeQuota, "step %q used its %d attempts", st.Key, j.Policy.MaxAttemptsPerStep)
		}
		var jobLive, accountLive int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM attempts WHERE job_id=? AND containment='pending'`, int64(j.ID)).Scan(&jobLive); err != nil {
			return fail(CodeInvalid, "concurrency: %v", err)
		}
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM attempts a JOIN jobs j ON j.id=a.job_id WHERE j.account=? AND a.containment='pending'`, string(j.Account)).Scan(&accountLive); err != nil {
			return fail(CodeInvalid, "concurrency: %v", err)
		}
		account, err := accountPolicy(ctx, tx, j.Account)
		if err != nil {
			return err
		}
		if jobLive >= j.Policy.MaxConcurrentAttempts || accountLive >= account.MaxConcurrentAttempts {
			return fail(CodeQuota, "concurrent attempts: job %d, account %d, cap %d", jobLive, accountLive, j.Policy.MaxConcurrentAttempts)
		}
		fence := st.Fence + 1
		deadline := now.Add(j.Policy.lease())
		res, err := tx.ExecContext(ctx, `INSERT INTO attempts(job_id, step_id, number, runner, workspace, fence, lease_deadline, state, containment,
			stop_requested, stop_acked, provider, model, effort, outcome, created_at, updated_at)
			VALUES (?,?,?,?,?,?,?,'active','pending','','','','','','',?,?)`,
			int64(j.ID), int64(st.ID), st.Attempts+1, runner, workspace, fence, ts(deadline), ts(now), ts(now))
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				if strings.Contains(err.Error(), "workspace") {
					return fail(CodeWorkspace, "workspace %q already used in job %d", workspace, j.ID)
				}
				return fail(CodeContainment, "step %q already has a live attempt", st.Key)
			}
			return fail(CodeInvalid, "insert attempt: %v", err)
		}
		id, _ := res.LastInsertId()
		if _, err := tx.ExecContext(ctx, `UPDATE steps SET state='running', fence=?, holder=?, attempts=attempts+1 WHERE id=? AND fence=?`, fence, id, int64(st.ID), st.Fence); err != nil {
			return fail(CodeInvalid, "update step: %v", err)
		}
		if j.State == JobQueued || j.State == JobWaiting {
			if _, err := bumpJob(ctx, tx, j, JobRunning, WaitNone, j.Outcome, now); err != nil {
				return err
			}
		}
		h = Handle{Attempt: AttemptID(id), Fence: fence, Runner: runner}
		return appendEvent(ctx, tx, scope, "attempt.claimed", runner, map[string]any{"step": st.Key, "attempt": id, "fence": fence, "workspace": workspace}, now)
	})
	return h, err
}

// Renew extends the lease. The grant is introspected online first; an
// observed revocation cancels the job through the ordinary cancel path and
// an unavailable authority extends nothing. The transaction then requires
// the handle to be current, the lease unexpired (the previous holder gets
// no grace), the attempt within its time cap and the stored grant snapshot
// to match the admission.
func (s *Store) Renew(ctx context.Context, scope Scope, h Handle) (time.Time, error) {
	job, err := s.GetJob(ctx, scope)
	if err != nil {
		return time.Time{}, err
	}
	adm, err := s.auth.Introspect(ctx, AdmissionRequest{Grant: job.Grant.Ref, Account: job.Account, Target: job.Target, Operation: OpAttemptContinue})
	if err != nil {
		if errors.Is(err, ErrGrantRevoked) {
			s.revoke(ctx, scope, "renew: "+err.Error())
		}
		return time.Time{}, err
	}
	var deadline time.Time
	err = s.tx(ctx, func(tx *sql.Tx) error {
		if err := admissionOpen(ctx, tx); err != nil {
			return err
		}
		now := s.clock.Now()
		hd, err := current(ctx, tx, scope, h, now)
		if err != nil {
			return err
		}
		if err := checkAdmission(hd.job, adm, now); err != nil {
			return err
		}
		if now.Sub(hd.attempt.CreatedAt) > time.Duration(hd.job.Policy.AttemptSeconds)*time.Second {
			return fail(CodeQuota, "attempt %d past its %ds budget", hd.attempt.ID, hd.job.Policy.AttemptSeconds)
		}
		deadline = now.Add(hd.job.Policy.lease())
		_, err = tx.ExecContext(ctx, `UPDATE attempts SET lease_deadline=?, updated_at=? WHERE id=? AND fence=?`, ts(deadline), ts(now), int64(hd.attempt.ID), h.Fence)
		if err != nil {
			return fail(CodeInvalid, "renew: %v", err)
		}
		return nil
	})
	return deadline, err
}

// checkAdmission compares a fresh admission with the job's stored grant
// snapshot and the admission window. Version or epoch drift is ErrGrantStale:
// only Resume moves the snapshot, after its own online check.
func checkAdmission(j jobRow, adm Admission, now time.Time) error {
	if adm.Grant != j.Grant.Ref {
		return fail(CodeGrantStale, "admission for grant %q, job holds %q", adm.Grant, j.Grant.Ref)
	}
	if adm.Version != j.Grant.Version || adm.Epoch != j.Grant.Epoch {
		return fail(CodeGrantStale, "grant %q version %d/%d, stored %d/%d", adm.Grant, adm.Version, adm.Epoch, j.Grant.Version, j.Grant.Epoch)
	}
	if adm.ExpiresAt.Sub(adm.IssuedAt) > j.Policy.admission() || !now.Before(adm.ExpiresAt) || now.Before(adm.IssuedAt) {
		return fail(CodeAdmissionExpired, "admission issued %s expires %s, now %s", adm.IssuedAt.Format(time.RFC3339Nano), adm.ExpiresAt.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	}
	return nil
}

// revoke runs the cancel path for an observed revocation. Errors are
// swallowed on purpose: the caller already has ErrGrantRevoked to return,
// and a job that is already terminal needs nothing.
func (s *Store) revoke(ctx context.Context, scope Scope, why string) {
	_ = s.tx(ctx, func(tx *sql.Tx) error {
		j, err := loadJob(ctx, tx, scope)
		if err != nil || j.State.Terminal() {
			return err
		}
		_, err = terminate(ctx, tx, j, JobCancelled, "authority", "grant revoked: "+why, s.clock.Now())
		return err
	})
}

// Complete is the runner's terminal report. Success marks the step
// succeeded; failure returns the step to pending while attempts remain and
// otherwise fails the job. The attempt stays containment-pending until the
// supervisor confirms, so a replacement cannot run beside a worker whose
// resources are not yet contained.
func (s *Store) Complete(ctx context.Context, scope Scope, h Handle, r AttemptResult) error {
	if !r.Outcome.Valid() {
		return fail(CodeUnknownKind, "outcome %q", r.Outcome)
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		now := s.clock.Now()
		hd, err := current(ctx, tx, scope, h, now)
		if err != nil {
			return err
		}
		var open int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM actions WHERE attempt_id=? AND state IN ('intent','dispatching','uncertain')`, int64(hd.attempt.ID)).Scan(&open); err != nil {
			return fail(CodeInvalid, "open actions: %v", err)
		}
		if open > 0 && r.Outcome == OutcomeSuccess {
			return fail(CodeState, "attempt %d has %d unresolved actions", hd.attempt.ID, open)
		}
		aState, sState := AttemptSucceeded, StepSucceeded
		if r.Outcome == OutcomeFailure {
			aState, sState = AttemptFailed, StepPending
			if hd.step.Attempts >= hd.job.Policy.MaxAttemptsPerStep {
				sState = StepFailed
			}
			// Intents never dispatched hold budget for nothing; in-flight
			// actions keep theirs until a receipt or reconciliation.
			if err := revokeIntents(ctx, tx, hd.attempt.ID, now); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE attempts SET state=?, outcome=?, updated_at=? WHERE id=?`, string(aState), r.Detail, ts(now), int64(hd.attempt.ID)); err != nil {
			return fail(CodeInvalid, "complete attempt: %v", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE steps SET state=?, holder=0 WHERE id=? AND fence=?`, string(sState), int64(hd.step.ID), h.Fence); err != nil {
			return fail(CodeInvalid, "complete step: %v", err)
		}
		if err := appendEvent(ctx, tx, scope, "attempt."+string(aState), h.Runner, map[string]any{"step": hd.step.Key, "attempt": hd.attempt.ID, "detail": r.Detail}, now); err != nil {
			return err
		}
		if sState == StepFailed {
			_, err := terminate(ctx, tx, hd.job, JobFailed, h.Runner, "step "+hd.step.Key+" exhausted its attempts", now)
			return err
		}
		return nil
	})
}

// Release gives the step back without a result: the provider refused,
// the runner cannot continue. The attempt ends released (containment
// still pending), the step returns to pending once contained, and the
// job waits with the typed reason. The attempt number is consumed.
func (s *Store) Release(ctx context.Context, scope Scope, h Handle, reason WaitReason, detail string) error {
	if !reason.Valid() || reason == WaitNone {
		return fail(CodeUnknownKind, "wait reason %q", reason)
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		now := s.clock.Now()
		hd, err := current(ctx, tx, scope, h, now)
		if err != nil {
			return err
		}
		var open int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM actions WHERE attempt_id=? AND state IN ('dispatching','uncertain')`, int64(hd.attempt.ID)).Scan(&open); err != nil {
			return fail(CodeInvalid, "open actions: %v", err)
		}
		if open > 0 {
			return fail(CodeState, "attempt %d has %d actions in flight", hd.attempt.ID, open)
		}
		if err := revokeIntents(ctx, tx, hd.attempt.ID, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE attempts SET state='released', outcome=?, updated_at=? WHERE id=?`, detail, ts(now), int64(hd.attempt.ID)); err != nil {
			return fail(CodeInvalid, "release attempt: %v", err)
		}
		if _, err := bumpJob(ctx, tx, hd.job, JobWaiting, reason, hd.job.Outcome, now); err != nil {
			return err
		}
		return appendEvent(ctx, tx, scope, "attempt.released", h.Runner, map[string]any{"step": hd.step.Key, "attempt": hd.attempt.ID, "wait": reason, "detail": detail}, now)
	})
}

// revokeIntents revokes the attempt's actions still at intent and
// releases their reservations: nothing was dispatched under them.
func revokeIntents(ctx context.Context, tx *sql.Tx, attempt AttemptID, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `UPDATE reservations SET state='released', settled_at=? WHERE state='open' AND id IN (SELECT reservation_id FROM actions WHERE attempt_id=? AND state='intent')`, ts(now), int64(attempt)); err != nil {
		return fail(CodeInvalid, "release reservations: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE actions SET state='revoked', updated_at=? WHERE attempt_id=? AND state='intent'`, ts(now), int64(attempt)); err != nil {
		return fail(CodeInvalid, "revoke intents: %v", err)
	}
	return nil
}

// Contain is the supervisor's confirmation that the attempt's whole
// containment unit is gone. It acknowledges a pending stop, closes an
// expired or finished attempt and, for an expired or stopped attempt on a
// still-pending step, clears the holder so a fresh claim may follow.
func (s *Store) Contain(ctx context.Context, scope Scope, id AttemptID, supervisor string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		now := s.clock.Now()
		j, err := loadJob(ctx, tx, scope)
		if err != nil {
			return err
		}
		a, err := loadAttempt(ctx, tx, j.ID, id)
		if err != nil {
			return err
		}
		if a.Containment == ContainmentContained {
			return nil
		}
		state := a.State
		switch a.State {
		case AttemptActive:
			if now.Before(a.LeaseDeadline) {
				return fail(CodeState, "attempt %d still active under its lease", a.ID)
			}
			state = AttemptExpired
		case AttemptStopping:
			state = AttemptStopped
		}
		if _, err := tx.ExecContext(ctx, `UPDATE attempts SET state=?, containment='contained', stop_acked=?, updated_at=? WHERE id=?`, string(state), ts(now), ts(now), int64(a.ID)); err != nil {
			return fail(CodeInvalid, "contain: %v", err)
		}
		st, err := loadStep(ctx, tx, j.ID, a.Step)
		if err != nil {
			return err
		}
		if st.Holder == a.ID && st.State == StepRunning {
			if _, err := tx.ExecContext(ctx, `UPDATE steps SET holder=0, state='pending' WHERE id=?`, int64(st.ID)); err != nil {
				return fail(CodeInvalid, "release step: %v", err)
			}
		}
		return appendEvent(ctx, tx, scope, "attempt.contained", supervisor, map[string]any{"attempt": a.ID, "state": state}, now)
	})
}

// Attempts lists the job's attempts.
func (s *Store) Attempts(ctx context.Context, scope Scope) ([]Attempt, error) {
	var out []Attempt
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := loadJob(ctx, tx, scope); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+attemptColumns+` FROM attempts WHERE job_id=? ORDER BY id`, int64(scope.Job))
		if err != nil {
			return fail(CodeInvalid, "attempts: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			a, err := scanAttempt(rows)
			if err != nil {
				return err
			}
			out = append(out, a)
		}
		return rows.Err()
	})
	return out, err
}
