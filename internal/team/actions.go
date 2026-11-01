package team

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"time"
)

// canonical re-encodes a JSON object with sorted keys and no insignificant
// whitespace, so two spellings of one payload hash alike and two payloads
// that differ in any value never do.
func canonical(raw []byte) ([]byte, string, error) {
	if len(raw) > MaxPayloadBytes {
		return nil, "", fail(CodeSize, "payload %d bytes", len(raw))
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil, "", fail(CodeInvalid, "payload: %v", err)
	}
	if err := jsonEnd(dec); err != nil {
		return nil, "", fail(CodeInvalid, "payload: %v", err)
	}
	if _, ok := v.(map[string]any); !ok {
		return nil, "", fail(CodeInvalid, "payload must be a JSON object")
	}
	var buf bytes.Buffer
	if err := writeCanonical(&buf, v); err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:]), nil
}

func writeCanonical(buf *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			kb, _ := json.Marshal(k)
			buf.Write(kb)
			buf.WriteByte(':')
			if err := writeCanonical(buf, x[k]); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
	case []any:
		buf.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeCanonical(buf, e); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return fail(CodeInvalid, "payload: %v", err)
		}
		buf.Write(b)
	}
	return nil
}

// hashBytes is the artifact and content hash: hex SHA-256.
func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

const actionColumns = `id, job_id, step_id, attempt_id, fence, key, operation, class, payload_hash, payload, state, reservation_id, grant_ref, grant_version, grant_epoch, admitted_at, admission_ends, receipt, last_error, created_at, updated_at, admitted_incarnation`

func scanAction(r rowScanner) (Action, error) {
	var a Action
	var op, class, state, admitted, ends, receipt, created, updated string
	if err := r.Scan(&a.ID, &a.Job, &a.Step, &a.Attempt, &a.Fence, &a.Key, &op, &class, &a.PayloadHash, &a.Payload, &state, &a.Reservation,
		&a.Grant.Ref, &a.Grant.Version, &a.Grant.Epoch, &admitted, &ends, &receipt, &a.LastError, &created, &updated, &a.AdmittedIncarnation); err != nil {
		return a, err
	}
	a.Operation, a.Class, a.State = Operation(op), ReplayClass(class), ActionState(state)
	if !a.Operation.Valid() || !a.Class.Valid() || !a.State.Valid() {
		return a, fail(CodeUnknownKind, "action %d stored %q/%q/%q", a.ID, op, class, state)
	}
	a.AdmittedAt, a.AdmissionEnds, a.CreatedAt, a.UpdatedAt = parseTS(admitted), parseTS(ends), parseTS(created), parseTS(updated)
	if receipt != "" {
		var rc Receipt
		if err := strictJSON([]byte(receipt), &rc); err != nil {
			return a, fail(CodeUnknownKind, "action %d receipt: %v", a.ID, err)
		}
		a.Receipt = &rc
	}
	return a, nil
}

func loadAction(ctx context.Context, tx *sql.Tx, job JobID, id ActionID) (Action, error) {
	a, err := scanAction(tx.QueryRowContext(ctx, `SELECT `+actionColumns+` FROM actions WHERE job_id=? AND id=?`, int64(job), int64(id)))
	if errors.Is(err, sql.ErrNoRows) {
		return a, fail(CodeScope, "action %d", id)
	}
	return a, err
}

func (s *Store) adapterFor(op Operation) (Adapter, error) {
	if !op.Valid() || !op.external() {
		return nil, fail(CodeUnknownKind, "operation %q is not dispatchable", op)
	}
	ad, ok := s.adapters[op]
	if !ok {
		return nil, fail(CodeUnknownKind, "no adapter for %s", op)
	}
	return ad, nil
}

// Intend persists an action intent under the attempt's current fence and
// reserves its budget in the same transaction. The same key with the same
// canonical payload returns the existing action (no second reservation);
// the same key with another payload is ErrConflict. An existing action
// still in flight is ErrUncertain: reconcile before a replacement attempt
// touches it. A forge publication is checked against the job's target
// binding and the latest candidate before anything is written.
func (s *Store) Intend(ctx context.Context, scope Scope, h Handle, in IntentSpec) (ActionID, error) {
	if in.Key == "" {
		return 0, fail(CodeInvalid, "intent needs a logical key")
	}
	ad, err := s.adapterFor(in.Operation)
	if err != nil {
		return 0, err
	}
	class, err := ad.Classify(in.Operation)
	if err != nil {
		return 0, err
	}
	if !class.Valid() {
		return 0, fail(CodeUnknownKind, "replay class %q", class)
	}
	payload, hash, err := canonical(in.Payload)
	if err != nil {
		return 0, err
	}
	in.Reserve.Calls = 1
	var id ActionID
	err = s.tx(ctx, func(tx *sql.Tx) error {
		if err := admissionOpen(ctx, tx); err != nil {
			return err
		}
		now := s.clock.Now()
		hd, err := current(ctx, tx, scope, h, now)
		if err != nil {
			return err
		}
		if !operationAllowed(hd.step.Capability, in.Operation) {
			return fail(CodeScope, "capability %s cannot perform %s", hd.step.Capability, in.Operation)
		}
		if in.Operation == OpForgePublish {
			if err := checkPublication(ctx, tx, hd.job, payload); err != nil {
				return err
			}
		}
		existing, err := scanAction(tx.QueryRowContext(ctx, `SELECT `+actionColumns+` FROM actions WHERE job_id=? AND key=?`, int64(hd.job.ID), in.Key))
		switch {
		case err == nil:
			if existing.PayloadHash != hash || existing.Operation != in.Operation {
				return fail(CodeConflict, "key %q already bound to another payload", in.Key)
			}
			if existing.State.inFlight() {
				return fail(CodeUncertain, "action %d in flight; reconcile first", existing.ID)
			}
			if existing.State == ActionRevoked {
				return fail(CodeState, "action %d revoked", existing.ID)
			}
			if existing.State == ActionIntent && existing.Attempt != hd.attempt.ID {
				if _, err := tx.ExecContext(ctx, `UPDATE actions SET attempt_id=?, fence=?, step_id=?, updated_at=? WHERE id=?`, int64(hd.attempt.ID), hd.attempt.Fence, int64(hd.step.ID), ts(now), int64(existing.ID)); err != nil {
					return fail(CodeInvalid, "rebind action: %v", err)
				}
			}
			id = existing.ID
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return fail(CodeInvalid, "action lookup: %v", err)
		}
		resID, priced, err := reserve(ctx, tx, hd.job, hd.step.ID, hd.attempt.ID, in.Operation, in.Reserve, now)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO actions(job_id, step_id, attempt_id, fence, key, operation, class, payload_hash, payload, state, reservation_id,
			grant_ref, grant_version, grant_epoch, admitted_at, admission_ends, receipt, last_error, created_at, updated_at)
			VALUES (?,?,?,?,?,?,?,?,?,'intent',?,?,0,0,'','','','',?,?)`,
			int64(hd.job.ID), int64(hd.step.ID), int64(hd.attempt.ID), hd.attempt.Fence, in.Key, string(in.Operation), string(class), hash, payload, int64(resID), hd.job.Grant.Ref, ts(now), ts(now))
		if err != nil {
			return fail(CodeInvalid, "insert action: %v", err)
		}
		aid, _ := res.LastInsertId()
		if _, err := tx.ExecContext(ctx, `UPDATE reservations SET action_id=? WHERE id=?`, aid, int64(resID)); err != nil {
			return fail(CodeInvalid, "bind reservation: %v", err)
		}
		id = ActionID(aid)
		return appendEvent(ctx, tx, scope, "action.intent", h.Runner, map[string]any{"action": aid, "key": in.Key, "operation": in.Operation, "class": class, "hash": hash, "reserved": priced}, now)
	})
	return id, err
}

// publication is the forge.publish_branch payload.
type publication struct {
	Repository string `json:"repository"`
	Ref        string `json:"ref"`
	Head       string `json:"head"`
}

// checkPublication refuses a publication whose repository, ref or head is
// not the job's bound target and its latest candidate, and any ref equal
// to the protected default branch.
func checkPublication(ctx context.Context, tx *sql.Tx, j jobRow, payload []byte) error {
	var p publication
	if err := strictJSON(payload, &p); err != nil {
		return fail(CodeInvalid, "publication payload: %v", err)
	}
	if j.Target.Kind != TargetRepository {
		return fail(CodeState, "job %d has no repository target", j.ID)
	}
	if p.Repository != j.Target.Repository || p.Ref != j.Target.Ref {
		return fail(CodeScope, "publication to %s@%s, job bound to %s@%s", p.Repository, p.Ref, j.Target.Repository, j.Target.Ref)
	}
	if p.Ref == j.Target.DefaultRef {
		return fail(CodeScope, "publication to the default branch %q", p.Ref)
	}
	cand, err := latestArtifact(ctx, tx, j.ID, RoleCandidate)
	if err != nil {
		return err
	}
	if cand == nil || cand.Hash != p.Head {
		return fail(CodeEvidence, "publication head %q is not the latest candidate", p.Head)
	}
	return nil
}

// Admit moves an intent to dispatching. The authority is introspected
// outside the transaction; a revocation runs the cancel path and an
// unavailable authority admits nothing. The transaction then compares the
// stored step fence and holder, the job's revision since the pre-read, its
// state and policy version, the stored grant snapshot against the fresh
// admission, the admission window, and the open reservation against the
// current ledger, before writing dispatching. After that write the
// action's effect may exist: cancellation reports it as in flight.
func (s *Store) Admit(ctx context.Context, scope Scope, id ActionID) (Dispatch, error) {
	var pre Action
	var job jobRow
	err := s.tx(ctx, func(tx *sql.Tx) error {
		j, err := loadJob(ctx, tx, scope)
		if err != nil {
			return err
		}
		a, err := loadAction(ctx, tx, j.ID, id)
		if err != nil {
			return err
		}
		pre, job = a, j
		return nil
	})
	if err != nil {
		return Dispatch{}, err
	}
	if pre.State != ActionIntent {
		return Dispatch{}, fail(CodeState, "action %d is %s", id, pre.State)
	}
	adm, err := s.auth.Introspect(ctx, AdmissionRequest{Grant: job.Grant.Ref, Account: job.Account, Target: job.Target, Operation: pre.Operation})
	if err != nil {
		if errors.Is(err, ErrGrantRevoked) {
			s.revoke(ctx, scope, "admit: "+err.Error())
		}
		return Dispatch{}, err
	}
	var d Dispatch
	err = s.tx(ctx, func(tx *sql.Tx) error {
		if err := admissionOpen(ctx, tx); err != nil {
			return err
		}
		now := s.clock.Now()
		j, err := loadJob(ctx, tx, scope)
		if err != nil {
			return err
		}
		if j.Revision != job.Revision {
			return fail(CodeRevision, "job %d moved from revision %d to %d", j.ID, job.Revision, j.Revision)
		}
		if j.State != JobRunning {
			return fail(CodeState, "job %d is %s", j.ID, j.State)
		}
		if err := checkAdmission(j, adm, now); err != nil {
			return err
		}
		a, err := loadAction(ctx, tx, j.ID, id)
		if err != nil {
			return err
		}
		if a.State != ActionIntent {
			return fail(CodeState, "action %d is %s", id, a.State)
		}
		att, err := loadAttempt(ctx, tx, j.ID, a.Attempt)
		if err != nil {
			return err
		}
		hd, err := current(ctx, tx, scope, Handle{Attempt: att.ID, Fence: a.Fence, Runner: att.Runner}, now)
		if err != nil {
			return err
		}
		r, err := loadReservation(ctx, tx, a.Reservation)
		if err != nil {
			return err
		}
		if r.State != ReservationOpen {
			return fail(CodeState, "reservation %d is %s", r.ID, r.State)
		}
		// The reservation is already counted; re-check that the ledger still
		// fits the limits (a policy edit or an audited settlement may have
		// moved it).
		if err := checkBudget(ctx, tx, hd.job, Usage{}); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE actions SET state='dispatching', grant_version=?, grant_epoch=?, admitted_at=?, admission_ends=?, updated_at=?, admitted_incarnation=? WHERE id=? AND state='intent'`,
			adm.Version, adm.Epoch, ts(now), ts(adm.ExpiresAt), ts(now), s.incarnation, int64(a.ID))
		if err != nil {
			return fail(CodeInvalid, "admit: %v", err)
		}
		d = Dispatch{Action: a.ID, Key: a.Key, Operation: a.Operation, Payload: a.Payload, Hash: a.PayloadHash}
		return appendEvent(ctx, tx, scope, "action.dispatching", "broker", map[string]any{"action": a.ID, "key": a.Key, "grant_version": adm.Version, "epoch": adm.Epoch}, now)
	})
	return d, err
}

// Record stores an adapter receipt for a dispatching or uncertain action
// and settles its reservation in the same transaction. It is accepted
// whatever the job's state: a late receipt for a cancelled job still
// settles the ledger without changing the terminal outcome. A second
// delivery of the same receipt is a no-op; a different receipt for a
// finished action is ErrReceiptConflict.
func (s *Store) Record(ctx context.Context, scope Scope, id ActionID, rc Receipt) error {
	if err := rc.validate(); err != nil {
		return err
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		now := s.clock.Now()
		j, err := loadJob(ctx, tx, scope)
		if err != nil {
			return err
		}
		a, err := loadAction(ctx, tx, j.ID, id)
		if err != nil {
			return err
		}
		switch a.State {
		case ActionSucceeded, ActionFailed:
			if a.Receipt != nil && a.Receipt.ID == rc.ID && a.Receipt.Outcome == rc.Outcome {
				return settle(ctx, tx, a.Reservation, rc, now)
			}
			return fail(CodeReceiptConflict, "action %d already holds receipt %q", id, a.Receipt.ID)
		case ActionDispatching, ActionUncertain:
		default:
			return fail(CodeState, "action %d is %s; no dispatch to receipt", id, a.State)
		}
		if err := settle(ctx, tx, a.Reservation, rc, now); err != nil {
			return err
		}
		state := ActionSucceeded
		if rc.Outcome == OutcomeFailure {
			state = ActionFailed
		}
		raw, _ := json.Marshal(rc)
		if _, err := tx.ExecContext(ctx, `UPDATE actions SET state=?, receipt=?, last_error='', updated_at=? WHERE id=?`, string(state), string(raw), ts(now), int64(a.ID)); err != nil {
			return fail(CodeInvalid, "record: %v", err)
		}
		if rc.Provider != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE attempts SET provider=?, model=?, effort=? WHERE id=?`, rc.Provider, rc.Model, rc.Effort, int64(a.Attempt)); err != nil {
				return fail(CodeInvalid, "record provider: %v", err)
			}
		}
		if err := appendEvent(ctx, tx, scope, "action."+string(state), "adapter", map[string]any{"action": a.ID, "key": a.Key, "receipt": rc.ID, "usage": rc.Usage}, now); err != nil {
			return err
		}
		return resumeIfResolved(ctx, tx, j, now)
	})
}

// resumeIfResolved returns a job waiting on an uncertain outcome to
// running once no action of it is in flight.
func resumeIfResolved(ctx context.Context, tx *sql.Tx, j jobRow, now time.Time) error {
	if j.State != JobWaiting || j.Wait != WaitUncertainOutcome {
		return nil
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM actions WHERE job_id=? AND state IN ('dispatching','uncertain')`, int64(j.ID)).Scan(&n); err != nil {
		return fail(CodeInvalid, "in flight: %v", err)
	}
	if n > 0 {
		return nil
	}
	if _, err := bumpJob(ctx, tx, j, JobRunning, WaitNone, j.Outcome, now); err != nil {
		return err
	}
	return appendEvent(ctx, tx, Scope{Account: j.Account, Job: j.ID}, "job.running", "broker", map[string]any{"after": "uncertain outcomes resolved"}, now)
}

// Lost marks a dispatching action's reply as lost. The action becomes
// uncertain, its reservation stays open and the job waits on the outcome.
func (s *Store) Lost(ctx context.Context, scope Scope, id ActionID, detail string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		now := s.clock.Now()
		j, err := loadJob(ctx, tx, scope)
		if err != nil {
			return err
		}
		a, err := loadAction(ctx, tx, j.ID, id)
		if err != nil {
			return err
		}
		if a.State != ActionDispatching && a.State != ActionUncertain {
			return fail(CodeState, "action %d is %s", id, a.State)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE actions SET state='uncertain', last_error=?, updated_at=? WHERE id=?`, detail, ts(now), int64(a.ID)); err != nil {
			return fail(CodeInvalid, "lost: %v", err)
		}
		if err := appendEvent(ctx, tx, scope, "action.uncertain", "broker", map[string]any{"action": a.ID, "key": a.Key, "detail": detail}, now); err != nil {
			return err
		}
		if !j.State.Terminal() && !(j.State == JobWaiting && j.Wait == WaitUncertainOutcome) {
			if _, err := bumpJob(ctx, tx, j, JobWaiting, WaitUncertainOutcome, j.Outcome, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// Dispatch is Admit, the adapter's Execute and Record or Lost in sequence.
// It returns the receipt on a definitive answer and ErrUncertain when the
// reply was lost.
func (s *Store) Dispatch(ctx context.Context, scope Scope, id ActionID) (Receipt, error) {
	d, err := s.Admit(ctx, scope, id)
	if err != nil {
		return Receipt{}, err
	}
	ad, err := s.adapterFor(d.Operation)
	if err != nil {
		return Receipt{}, err
	}
	rc, execErr := ad.Execute(ctx, d)
	if execErr != nil {
		if err := s.Lost(context.WithoutCancel(ctx), scope, id, execErr.Error()); err != nil {
			return Receipt{}, err
		}
		return Receipt{}, fail(CodeUncertain, "action %d: %v", id, execErr)
	}
	if err := s.Record(context.WithoutCancel(ctx), scope, id, rc); err != nil {
		return Receipt{}, err
	}
	return rc, nil
}

// Reconcile recovers a receipt for an uncertain action. This prototype never
// automatically redispatches an admitted operation: even a missing effect
// does not prove that no request is still running or that no usage was billed.
// Unknown outcomes retain their reservation until a receipt or audited charge.
func (s *Store) Reconcile(ctx context.Context, scope Scope, id ActionID) (Action, error) {
	var a Action
	err := s.tx(ctx, func(tx *sql.Tx) error {
		j, err := loadJob(ctx, tx, scope)
		if err != nil {
			return err
		}
		a, err = loadAction(ctx, tx, j.ID, id)
		if err != nil {
			return err
		}
		if a.State == ActionDispatching && a.AdmittedIncarnation == s.incarnation {
			return fail(CodeState, "action %d may still be executing in this incarnation", id)
		}
		return nil
	})
	if err != nil {
		return a, err
	}
	if !a.State.inFlight() {
		return a, fail(CodeState, "action %d is %s", id, a.State)
	}
	ad, err := s.adapterFor(a.Operation)
	if err != nil {
		return a, err
	}
	d := Dispatch{Action: a.ID, Key: a.Key, Operation: a.Operation, Payload: a.Payload, Hash: a.PayloadHash}
	res, rerr := ad.Reconcile(ctx, d)
	if rerr == nil && res.Receipt != nil {
		if err := s.Record(ctx, scope, id, *res.Receipt); err != nil {
			return a, err
		}
		return s.GetAction(ctx, scope, id)
	}
	detail := "no receipt; automatic redispatch is not supported"
	if rerr != nil {
		detail = rerr.Error()
	}
	err = s.Lost(ctx, scope, id, detail)
	if err != nil {
		return a, err
	}
	a, err = s.GetAction(ctx, scope, id)
	if err != nil {
		return a, err
	}
	return a, fail(CodeUncertain, "action %d: %s", id, detail)
}

// GetAction reads one action.
func (s *Store) GetAction(ctx context.Context, scope Scope, id ActionID) (Action, error) {
	var a Action
	err := s.tx(ctx, func(tx *sql.Tx) error {
		j, err := loadJob(ctx, tx, scope)
		if err != nil {
			return err
		}
		a, err = loadAction(ctx, tx, j.ID, id)
		return err
	})
	return a, err
}

// Actions lists the job's actions.
func (s *Store) Actions(ctx context.Context, scope Scope) ([]Action, error) {
	var out []Action
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := loadJob(ctx, tx, scope); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+actionColumns+` FROM actions WHERE job_id=? ORDER BY id`, int64(scope.Job))
		if err != nil {
			return fail(CodeInvalid, "actions: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			a, err := scanAction(rows)
			if err != nil {
				return err
			}
			out = append(out, a)
		}
		return rows.Err()
	})
	return out, err
}
