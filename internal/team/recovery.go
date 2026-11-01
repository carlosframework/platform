package team

import (
	"context"
	"database/sql"
	"errors"
)

// ResumeReport is what Resume did before (or instead of) lifting the
// admission pause.
type ResumeReport struct {
	Jobs        int        // non-terminal jobs found
	Revalidated []JobID    // grants confirmed online and snapshots refreshed
	Cancelled   []JobID    // grants observed revoked; cancelled through the ordinary path
	Reconciled  []ActionID // in-flight actions resolved through their adapters
	Unresolved  []ActionID // still uncertain; their jobs stay waiting
	Expired     []AttemptID
	Quarantine  bool   // still quarantined after this pass
	Why         string // quarantine reason when so
	Resumed     bool   // admission is open
}

// Resume is the startup reconciliation. Admission stays paused until it
// completes. For every non-terminal job it revalidates the grant online:
// a revocation cancels the job, an unavailable authority aborts the pass
// (ErrAuthorityUnavailable) with nothing resumed. Every action left
// dispatching by the previous incarnation becomes uncertain and is
// reconciled through its adapter; what stays uncertain keeps its job
// waiting. After an unclean shutdown, all uncertain actions need receipts
// or conservative audited charges before admission reopens. Missing or
// mismatched external history stays quarantined: this prototype has no
// operator recovery API for a restored snapshot.
func (s *Store) Resume(ctx context.Context) (ResumeReport, error) {
	s.recoveryMu.Lock()
	defer s.recoveryMu.Unlock()
	var rep ResumeReport
	type jobRef struct {
		scope Scope
		grant GrantSnapshot
		tgt   TargetBinding
	}
	var jobs []jobRef
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var paused, restore int
		if err := tx.QueryRowContext(ctx, `SELECT admission_paused, restore_uncertain FROM service WHERE id=1`).Scan(&paused, &restore); err != nil {
			return err
		}
		if paused == 0 {
			return fail(CodeState, "recovery requires paused admission")
		}
		// An old snapshot's intents may have executed after the backup.
		// Classify them before revocation can otherwise release their budgets.
		if restore != 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE actions SET state='uncertain', last_error='restored intent may have executed after snapshot' WHERE state='intent'`); err != nil {
				return err
			}
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE state NOT IN ('succeeded','failed','cancelled') ORDER BY id`)
		if err != nil {
			return fail(CodeInvalid, "jobs: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			j, err := scanJob(rows)
			if err != nil {
				return err
			}
			jobs = append(jobs, jobRef{Scope{j.Account, j.ID}, j.Grant, j.Target})
		}
		return rows.Err()
	})
	if err != nil {
		return rep, err
	}
	rep.Jobs = len(jobs)
	for _, jr := range jobs {
		adm, err := s.auth.Introspect(ctx, AdmissionRequest{Grant: jr.grant.Ref, Account: jr.scope.Account, Target: jr.tgt, Operation: OpJobContinue})
		switch {
		case errors.Is(err, ErrGrantRevoked):
			s.revoke(ctx, jr.scope, "resume: "+err.Error())
			rep.Cancelled = append(rep.Cancelled, jr.scope.Job)
			continue
		case err != nil:
			return rep, err
		}
		err = s.tx(ctx, func(tx *sql.Tx) error {
			j, err := loadJob(ctx, tx, jr.scope)
			if err != nil {
				return err
			}
			if j.State.Terminal() {
				return nil
			}
			now := s.clock.Now()
			if _, err := tx.ExecContext(ctx, `UPDATE jobs SET grant_version=?, grant_epoch=?, grant_observed_at=? WHERE id=?`, adm.Version, adm.Epoch, ts(now), int64(j.ID)); err != nil {
				return fail(CodeInvalid, "snapshot: %v", err)
			}
			if adm.Version != j.Grant.Version || adm.Epoch != j.Grant.Epoch {
				return appendEvent(ctx, tx, jr.scope, "grant.revalidated", "resume", map[string]any{"from": j.Grant.Version, "to": adm.Version, "epoch": adm.Epoch}, now)
			}
			return nil
		})
		if err != nil {
			return rep, err
		}
		rep.Revalidated = append(rep.Revalidated, jr.scope.Job)
	}
	// Actions the dead incarnation had admitted may have run: treat them as
	// uncertain and ask the adapters.
	type actRef struct {
		scope Scope
		id    ActionID
	}
	var acts []actRef
	err = s.tx(ctx, func(tx *sql.Tx) error {
		now := s.clock.Now()
		if _, err := tx.ExecContext(ctx, `UPDATE actions SET state='uncertain', last_error='incarnation ended while dispatching', updated_at=? WHERE state='dispatching' AND admitted_incarnation<>?`, ts(now), s.incarnation); err != nil {
			return fail(CodeInvalid, "actions: %v", err)
		}
		rows, err := tx.QueryContext(ctx, `SELECT a.id, j.id, j.account FROM actions a JOIN jobs j ON j.id=a.job_id JOIN reservations r ON r.id=a.reservation_id WHERE a.state='uncertain' AND r.state<>'settled_audited' ORDER BY a.id`)
		if err != nil {
			return fail(CodeInvalid, "actions: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var a, j int64
			var acct string
			if err := rows.Scan(&a, &j, &acct); err != nil {
				return fail(CodeInvalid, "actions: %v", err)
			}
			acts = append(acts, actRef{Scope{AccountID(acct), JobID(j)}, ActionID(a)})
		}
		return rows.Err()
	})
	if err != nil {
		return rep, err
	}
	for _, ar := range acts {
		if _, err := s.Reconcile(ctx, ar.scope, ar.id); err != nil {
			if errors.Is(err, ErrUncertain) {
				rep.Unresolved = append(rep.Unresolved, ar.id)
				continue
			}
			return rep, err
		}
		rep.Reconciled = append(rep.Reconciled, ar.id)
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		now := s.clock.Now()
		// RFC3339Nano omits trailing fractional zeros; text order is not
		// time order. Compare parsed deadlines, including old stored rows.
		rows, err := tx.QueryContext(ctx, `SELECT id, lease_deadline FROM attempts WHERE state='active'`)
		if err != nil {
			return fail(CodeInvalid, "attempts: %v", err)
		}
		for rows.Next() {
			var id int64
			var deadline string
			if err := rows.Scan(&id, &deadline); err != nil {
				rows.Close()
				return fail(CodeInvalid, "attempts: %v", err)
			}
			if !parseTS(deadline).After(now) {
				rep.Expired = append(rep.Expired, AttemptID(id))
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, id := range rep.Expired {
			if _, err := tx.ExecContext(ctx, `UPDATE attempts SET state='expired', updated_at=? WHERE id=? AND state='active'`, ts(now), int64(id)); err != nil {
				return fail(CodeInvalid, "expire: %v", err)
			}
		}
		var quarantine, restore int
		var why string
		if err := tx.QueryRowContext(ctx, `SELECT quarantine, quarantine_why, restore_uncertain FROM service WHERE id=1`).Scan(&quarantine, &why, &restore); err != nil {
			return fail(CodeInvalid, "service: %v", err)
		}
		if restore != 0 || (quarantine != 0 && len(rep.Unresolved) > 0) {
			rep.Quarantine, rep.Why = true, why+"; "+itoa(len(rep.Unresolved))+" actions unresolved"
			if restore != 0 {
				rep.Why = "restored history requires operator recovery; missing post-snapshot work cannot be inferred"
			}
			_, err := tx.ExecContext(ctx, `UPDATE service SET quarantine_why=? WHERE id=1`, rep.Why)
			if err != nil {
				return fail(CodeInvalid, "service: %v", err)
			}
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE service SET admission_paused=0, quarantine=0, quarantine_why='' WHERE id=1`); err != nil {
			return fail(CodeInvalid, "service: %v", err)
		}
		rep.Resumed = true
		return nil
	})
	return rep, err
}
