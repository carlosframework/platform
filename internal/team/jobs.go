package team

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

// JobSpec is a job creation request. GrantRef names the console grant the
// job runs under; Open-time Authority introspection records its current
// version and epoch as the job's snapshot. Parent, when set, must be a
// non-terminal job of the same account within the policy's depth.
type JobSpec struct {
	Account   AccountID
	Parent    JobID
	Requester string
	GrantRef  string
	Target    TargetBinding
	Evidence  EvidenceRequirement
	Policy    Policy
	Steps     []StepSpec
}

func (js JobSpec) validate() error {
	if js.Account == "" || js.Requester == "" || js.GrantRef == "" {
		return fail(CodeInvalid, "job needs account, requester and grant")
	}
	if err := js.Target.validate(); err != nil {
		return err
	}
	if err := js.Evidence.validate(js.Target.Kind); err != nil {
		return err
	}
	if err := js.Policy.Validate(); err != nil {
		return err
	}
	return validateGraph(js.Steps)
}

// validateGraph checks keys, capabilities, dependency references, the step
// cap and acyclicity (Kahn).
func validateGraph(steps []StepSpec) error {
	if len(steps) == 0 || len(steps) > MaxSteps {
		return fail(CodeInvalid, "job needs 1..%d steps", MaxSteps)
	}
	idx := map[string]int{}
	for i, st := range steps {
		if st.Key == "" {
			return fail(CodeInvalid, "step %d without key", i)
		}
		if _, dup := idx[st.Key]; dup {
			return fail(CodeConflict, "duplicate step key %q", st.Key)
		}
		if !st.Capability.Valid() {
			return fail(CodeUnknownKind, "capability %q", st.Capability)
		}
		if st.Version <= 0 {
			return fail(CodeInvalid, "step %q needs a positive version", st.Key)
		}
		idx[st.Key] = i
	}
	indeg := make([]int, len(steps))
	out := make([][]int, len(steps))
	for i, st := range steps {
		for _, d := range st.DependsOn {
			j, ok := idx[d]
			if !ok {
				return fail(CodeDependency, "step %q depends on unknown %q", st.Key, d)
			}
			if j == i {
				return fail(CodeDependency, "step %q depends on itself", st.Key)
			}
			indeg[i]++
			out[j] = append(out[j], i)
		}
	}
	var queue []int
	for i, d := range indeg {
		if d == 0 {
			queue = append(queue, i)
		}
	}
	seen := 0
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		seen++
		for _, m := range out[n] {
			indeg[m]--
			if indeg[m] == 0 {
				queue = append(queue, m)
			}
		}
	}
	if seen != len(steps) {
		return fail(CodeDependency, "step graph has a cycle")
	}
	return nil
}

// CreateJob records a job and its steps. The grant is introspected online
// before the transaction; a revoked or uncovered grant refuses creation
// and an unavailable authority decides nothing.
func (s *Store) CreateJob(ctx context.Context, spec JobSpec) (Job, error) {
	if err := spec.validate(); err != nil {
		return Job{}, err
	}
	adm, err := s.auth.Introspect(ctx, AdmissionRequest{Grant: spec.GrantRef, Account: spec.Account, Target: spec.Target, Operation: OpJobContinue})
	if err != nil {
		return Job{}, err
	}
	now := s.clock.Now()
	target, _ := json.Marshal(spec.Target)
	evidence, _ := json.Marshal(spec.Evidence)
	policy, _ := json.Marshal(spec.Policy)
	var job Job
	err = s.tx(ctx, func(tx *sql.Tx) error {
		if err := admissionOpen(ctx, tx); err != nil {
			return err
		}
		account, err := accountPolicy(ctx, tx, spec.Account)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && spec.Policy.Account != account.Account {
			return fail(CodeConflict, "job cannot change the account budget")
		}
		if err == nil && (spec.Policy.Rates != account.Rates || spec.Policy.PerCall != account.PerCall) {
			return fail(CodeConflict, "job cannot change account prices or per-call ceilings")
		}
		depth := 0
		if spec.Parent != 0 {
			parent, err := loadJob(ctx, tx, Scope{Account: spec.Account, Job: spec.Parent})
			if err != nil {
				return err
			}
			if parent.State.Terminal() {
				return fail(CodeState, "parent job is %s", parent.State)
			}
			depth = parent.depth + 1
			if depth > spec.Policy.MaxDepth || depth > parent.Policy.MaxDepth {
				return fail(CodeQuota, "job depth %d exceeds policy depth %d", depth, spec.Policy.MaxDepth)
			}
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO jobs(account, parent, depth, requester, target, evidence, policy_version, policy,
			grant_ref, grant_version, grant_epoch, grant_observed_at, state, wait, revision, outcome, created_at, updated_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,1,'',?,?)`,
			string(spec.Account), int64(spec.Parent), depth, spec.Requester, string(target), string(evidence), spec.Policy.Version, string(policy),
			spec.GrantRef, adm.Version, adm.Epoch, ts(now), string(JobQueued), "", ts(now), ts(now))
		if err != nil {
			return fail(CodeInvalid, "insert job: %v", err)
		}
		id, _ := res.LastInsertId()
		for _, st := range spec.Steps {
			deps, _ := json.Marshal(st.DependsOn)
			if st.DependsOn == nil {
				deps = []byte("[]")
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO steps(job_id, key, capability, version, depends_on, state, fence, holder, attempts)
				VALUES (?,?,?,?,?,?,0,0,0)`, id, st.Key, string(st.Capability), st.Version, string(deps), string(StepPending)); err != nil {
				return fail(CodeInvalid, "insert step: %v", err)
			}
		}
		scope := Scope{Account: spec.Account, Job: JobID(id)}
		if err := appendEvent(ctx, tx, scope, "job.created", spec.Requester, map[string]any{"grant": spec.GrantRef, "grant_version": adm.Version, "steps": len(spec.Steps)}, now); err != nil {
			return err
		}
		j, err := loadJob(ctx, tx, scope)
		if err != nil {
			return err
		}
		job = j.Job
		return nil
	})
	return job, err
}

// The first job fixes an account's budget and concurrency ceiling for this
// local store. Later jobs cannot enlarge it. Account-policy administration
// belongs to the future owner-gated service API, not to job proposals.
func accountPolicy(ctx context.Context, tx *sql.Tx, account AccountID) (Policy, error) {
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT policy FROM jobs WHERE account=? ORDER BY id LIMIT 1`, string(account)).Scan(&raw); err != nil {
		return Policy{}, err
	}
	return ParsePolicy(raw)
}

// jobRow is a Job plus the depth column used for nesting checks.
type jobRow struct {
	Job
	depth int
}

const jobColumns = `id, account, parent, depth, requester, target, evidence, policy_version, policy, grant_ref, grant_version, grant_epoch, grant_observed_at, state, wait, revision, outcome, created_at, updated_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanJob(r rowScanner) (jobRow, error) {
	var j jobRow
	var target, evidence, policy, state, wait, observed, created, updated string
	var parent int64
	err := r.Scan(&j.ID, &j.Account, &parent, &j.depth, &j.Requester, &target, &evidence, &j.PolicyVersion, &policy,
		&j.Grant.Ref, &j.Grant.Version, &j.Grant.Epoch, &observed, &state, &wait, &j.Revision, &j.Outcome, &created, &updated)
	if err != nil {
		return j, err
	}
	j.Parent = JobID(parent)
	j.State, j.Wait = JobState(state), WaitReason(wait)
	if !j.State.Valid() || !j.Wait.Valid() {
		return j, fail(CodeUnknownKind, "job %d stored state %q/%q", j.ID, state, wait)
	}
	if j.PolicyVersion != PolicyVersion {
		return j, fail(CodeUnknownKind, "job %d policy version %d", j.ID, j.PolicyVersion)
	}
	if err := strictJSON([]byte(target), &j.Target); err != nil {
		return j, fail(CodeUnknownKind, "job %d target: %v", j.ID, err)
	}
	if err := j.Target.validate(); err != nil {
		return j, err
	}
	if err := strictJSON([]byte(evidence), &j.Evidence); err != nil {
		return j, fail(CodeUnknownKind, "job %d evidence: %v", j.ID, err)
	}
	if err := j.Evidence.validate(j.Target.Kind); err != nil {
		return j, err
	}
	p, err := ParsePolicy([]byte(policy))
	if err != nil {
		return j, err
	}
	j.Policy = p
	j.Grant.ObservedAt = parseTS(observed)
	j.CreatedAt, j.UpdatedAt = parseTS(created), parseTS(updated)
	return j, nil
}

// loadJob reads the job in scope. A job in another account answers ErrScope
// exactly like a job that does not exist.
func loadJob(ctx context.Context, tx *sql.Tx, scope Scope) (jobRow, error) {
	if err := scope.validate(); err != nil {
		return jobRow{}, err
	}
	j, err := scanJob(tx.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE id=? AND account=?`, int64(scope.Job), string(scope.Account)))
	if errors.Is(err, sql.ErrNoRows) {
		return jobRow{}, fail(CodeScope, "job %d", scope.Job)
	}
	return j, err
}

// GetJob reads a job.
func (s *Store) GetJob(ctx context.Context, scope Scope) (Job, error) {
	var job Job
	err := s.tx(ctx, func(tx *sql.Tx) error {
		j, err := loadJob(ctx, tx, scope)
		job = j.Job
		return err
	})
	return job, err
}

// bumpJob advances the revision and writes the state. expected must match
// the stored revision (ErrRevision) so two concurrent transitions cannot
// both believe they moved the job.
func bumpJob(ctx context.Context, tx *sql.Tx, j jobRow, state JobState, wait WaitReason, outcome string, now time.Time) (jobRow, error) {
	if !state.Valid() || !wait.Valid() {
		return j, fail(CodeUnknownKind, "state %q/%q", state, wait)
	}
	if j.State.Terminal() {
		return j, fail(CodeState, "job %d is %s", j.ID, j.State)
	}
	res, err := tx.ExecContext(ctx, `UPDATE jobs SET state=?, wait=?, outcome=?, revision=revision+1, updated_at=? WHERE id=? AND revision=?`,
		string(state), string(wait), outcome, ts(now), int64(j.ID), j.Revision)
	if err != nil {
		return j, fail(CodeInvalid, "update job: %v", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return j, fail(CodeRevision, "job %d moved from revision %d", j.ID, j.Revision)
	}
	j.State, j.Wait, j.Outcome, j.Revision, j.UpdatedAt = state, wait, outcome, j.Revision+1, now
	return j, nil
}

// appendEvent writes the next event of the job's log inside tx.
func appendEvent(ctx context.Context, tx *sql.Tx, scope Scope, typ, actor string, payload any, now time.Time) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return fail(CodeInvalid, "event payload: %v", err)
	}
	if len(raw) > MaxEventBytes {
		return fail(CodeSize, "event payload %d bytes", len(raw))
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO events(job_id, seq, type, actor, payload, source_at)
		SELECT ?, COALESCE(MAX(seq),0)+1, ?, ?, ?, ? FROM events WHERE job_id=?`, int64(scope.Job), typ, actor, raw, ts(now), int64(scope.Job))
	if err != nil {
		return fail(CodeInvalid, "append event: %v", err)
	}
	return nil
}

// Events returns the job's log after seq, in order.
func (s *Store) Events(ctx context.Context, scope Scope, after int64) ([]Event, error) {
	var out []Event
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := loadJob(ctx, tx, scope); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT seq, type, actor, payload, source_at FROM events WHERE job_id=? AND seq>? ORDER BY seq`, int64(scope.Job), after)
		if err != nil {
			return fail(CodeInvalid, "events: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var e Event
			var at string
			if err := rows.Scan(&e.Seq, &e.Type, &e.Actor, &e.Payload, &at); err != nil {
				return fail(CodeInvalid, "events: %v", err)
			}
			e.Job, e.SourceAt = scope.Job, parseTS(at)
			out = append(out, e)
		}
		return rows.Err()
	})
	return out, err
}

const stepColumns = `id, job_id, key, capability, version, depends_on, state, fence, holder, attempts`

func scanStep(r rowScanner) (Step, error) {
	var st Step
	var cap, deps, state string
	var holder int64
	if err := r.Scan(&st.ID, &st.Job, &st.Key, &cap, &st.Version, &deps, &state, &st.Fence, &holder, &st.Attempts); err != nil {
		return st, err
	}
	st.Capability, st.State, st.Holder = Capability(cap), StepState(state), AttemptID(holder)
	if !st.Capability.Valid() || !st.State.Valid() {
		return st, fail(CodeUnknownKind, "step %d stored %q/%q", st.ID, cap, state)
	}
	if err := json.Unmarshal([]byte(deps), &st.DependsOn); err != nil {
		return st, fail(CodeUnknownKind, "step %d depends_on: %v", st.ID, err)
	}
	return st, nil
}

func loadSteps(ctx context.Context, tx *sql.Tx, job JobID) ([]Step, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+stepColumns+` FROM steps WHERE job_id=? ORDER BY id`, int64(job))
	if err != nil {
		return nil, fail(CodeInvalid, "steps: %v", err)
	}
	defer rows.Close()
	var out []Step
	for rows.Next() {
		st, err := scanStep(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

func loadStepByKey(ctx context.Context, tx *sql.Tx, job JobID, key string) (Step, error) {
	st, err := scanStep(tx.QueryRowContext(ctx, `SELECT `+stepColumns+` FROM steps WHERE job_id=? AND key=?`, int64(job), key))
	if errors.Is(err, sql.ErrNoRows) {
		return st, fail(CodeScope, "step %q", key)
	}
	return st, err
}

func loadStep(ctx context.Context, tx *sql.Tx, job JobID, id StepID) (Step, error) {
	st, err := scanStep(tx.QueryRowContext(ctx, `SELECT `+stepColumns+` FROM steps WHERE job_id=? AND id=?`, int64(job), int64(id)))
	if errors.Is(err, sql.ErrNoRows) {
		return st, fail(CodeScope, "step %d", id)
	}
	return st, err
}

// Steps lists the job's steps.
func (s *Store) Steps(ctx context.Context, scope Scope) ([]Step, error) {
	var out []Step
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := loadJob(ctx, tx, scope); err != nil {
			return err
		}
		var err error
		out, err = loadSteps(ctx, tx, scope.Job)
		return err
	})
	return out, err
}

// Cancel ends the job. In one transaction it moves the job to cancelled,
// bumps every step's fence (so no live handle is current any more),
// records a pending stop on every live attempt, revokes actions still at
// intent and releases their reservations. Actions already dispatching or
// uncertain are reported as in flight; their reservations stay open and
// their receipts are still accepted later. Stops are pending until the
// supervisor calls Contain.
func (s *Store) Cancel(ctx context.Context, scope Scope, actor, reason string) (CancelReport, error) {
	var rep CancelReport
	err := s.tx(ctx, func(tx *sql.Tx) error {
		j, err := loadJob(ctx, tx, scope)
		if err != nil {
			return err
		}
		r, err := terminate(ctx, tx, j, JobCancelled, actor, reason, s.clock.Now())
		rep = r
		return err
	})
	return rep, err
}

// terminate is the shared end path for cancel, observed revocation and
// failure: the job becomes terminal and every live piece is fenced out.
func terminate(ctx context.Context, tx *sql.Tx, j jobRow, state JobState, actor, reason string, now time.Time) (CancelReport, error) {
	if !state.Terminal() {
		return CancelReport{}, fail(CodeInvalid, "terminate to %s", state)
	}
	j, err := bumpJob(ctx, tx, j, state, WaitNone, reason, now)
	if err != nil {
		return CancelReport{}, err
	}
	rep := CancelReport{Job: j.ID, Revision: j.Revision}
	stepState := StepCancelled
	if state == JobFailed {
		stepState = StepFailed
	}
	if _, err := tx.ExecContext(ctx, `UPDATE steps SET fence=fence+1, holder=0, state=? WHERE job_id=? AND state IN ('pending','running')`, string(stepState), int64(j.ID)); err != nil {
		return rep, fail(CodeInvalid, "fence steps: %v", err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM attempts WHERE job_id=? AND state IN ('active','stopping','expired') AND containment='pending'`, int64(j.ID))
	if err != nil {
		return rep, fail(CodeInvalid, "attempts: %v", err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return rep, fail(CodeInvalid, "attempts: %v", err)
		}
		rep.StopsPending = append(rep.StopsPending, AttemptID(id))
	}
	rows.Close()
	if _, err := tx.ExecContext(ctx, `UPDATE attempts SET state='stopping', stop_requested=?, updated_at=? WHERE job_id=? AND state='active'`, ts(now), ts(now), int64(j.ID)); err != nil {
		return rep, fail(CodeInvalid, "stop attempts: %v", err)
	}
	// Intents never dispatched: revoke and release.
	arows, err := tx.QueryContext(ctx, `SELECT id, state, reservation_id FROM actions WHERE job_id=? AND state IN ('intent','dispatching','uncertain')`, int64(j.ID))
	if err != nil {
		return rep, fail(CodeInvalid, "actions: %v", err)
	}
	type pending struct {
		id, res int64
		state   string
	}
	var ps []pending
	for arows.Next() {
		var p pending
		if err := arows.Scan(&p.id, &p.state, &p.res); err != nil {
			arows.Close()
			return rep, fail(CodeInvalid, "actions: %v", err)
		}
		ps = append(ps, p)
	}
	arows.Close()
	for _, p := range ps {
		if ActionState(p.state) == ActionIntent {
			if _, err := tx.ExecContext(ctx, `UPDATE actions SET state='revoked', updated_at=? WHERE id=?`, ts(now), p.id); err != nil {
				return rep, fail(CodeInvalid, "revoke action: %v", err)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE reservations SET state='released', settled_at=? WHERE id=? AND state='open'`, ts(now), p.res); err != nil {
				return rep, fail(CodeInvalid, "release reservation: %v", err)
			}
			rep.Revoked = append(rep.Revoked, ActionID(p.id))
		} else {
			rep.InFlight = append(rep.InFlight, ActionID(p.id))
		}
	}
	sum, err := ledgerSum(ctx, tx, `job_id=?`, int64(j.ID))
	if err != nil {
		return rep, err
	}
	rep.OpenReserved = sum.Reserved
	if err := appendEvent(ctx, tx, Scope{Account: j.Account, Job: j.ID}, "job."+string(state), actor,
		map[string]any{"reason": reason, "stops_pending": len(rep.StopsPending), "in_flight": len(rep.InFlight), "revoked": len(rep.Revoked)}, now); err != nil {
		return rep, err
	}
	// Parent cancellation/failure revokes its delegated work in this same
	// transaction. Keep each child's scope in the report for stop acknowledgements.
	childRows, err := tx.QueryContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE account=? AND parent=? AND state NOT IN ('succeeded','failed','cancelled') ORDER BY id`, string(j.Account), int64(j.ID))
	if err != nil {
		return rep, err
	}
	var children []jobRow
	for childRows.Next() {
		child, err := scanJob(childRows)
		if err != nil {
			childRows.Close()
			return rep, err
		}
		children = append(children, child)
	}
	err = childRows.Err()
	childRows.Close()
	if err != nil {
		return rep, err
	}
	for _, child := range children {
		stopped, err := terminate(ctx, tx, child, JobCancelled, actor, fmt.Sprintf("parent %d terminated: %s", j.ID, reason), now)
		if err != nil {
			return rep, err
		}
		rep.Children = append(rep.Children, stopped)
	}
	return rep, nil
}

// strictJSON decodes one JSON value refusing unknown fields and trailing
// data, so a stored or supplied record with a field this binary does not
// know fails closed.
func strictJSON(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	return jsonEnd(dec)
}

func jsonEnd(dec *json.Decoder) error {
	var extra any
	err := dec.Decode(&extra)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err == nil {
		return fmt.Errorf("trailing JSON value")
	}
	return fmt.Errorf("trailing data: %w", err)
}
