package team

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
)

const artifactColumns = `id, job_id, step_id, attempt_id, fence, role, hash, media_type, size, provenance, payload, created_at`

func scanArtifact(r rowScanner) (Artifact, error) {
	var a Artifact
	var role, prov, created string
	if err := r.Scan(&a.ID, &a.Job, &a.Step, &a.Attempt, &a.Fence, &role, &a.Hash, &a.MediaType, &a.Size, &prov, &a.Payload, &created); err != nil {
		return a, err
	}
	a.Role = Role(role)
	if !a.Role.Valid() {
		return a, fail(CodeUnknownKind, "artifact %d role %q", a.ID, role)
	}
	if err := strictJSON([]byte(prov), &a.Provenance); err != nil {
		return a, fail(CodeUnknownKind, "artifact %d provenance: %v", a.ID, err)
	}
	a.CreatedAt = parseTS(created)
	return a, nil
}

// latestArtifact returns the newest artifact of the role produced by an
// attempt that succeeded, or nil. Artifacts of attempts that expired, were
// stopped or failed never count as evidence.
func latestArtifact(ctx context.Context, tx *sql.Tx, job JobID, role Role) (*Artifact, error) {
	a, err := scanArtifact(tx.QueryRowContext(ctx, `SELECT `+artifactColumns+` FROM artifacts WHERE job_id=? AND role=?
		AND attempt_id IN (SELECT id FROM attempts WHERE job_id=? AND state='succeeded') ORDER BY id DESC LIMIT 1`, int64(job), string(role), int64(job)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fail(CodeInvalid, "artifact: %v", err)
	}
	return &a, nil
}

// latestAny is latestArtifact without the succeeded-attempt filter, for
// registration-time checks against work still in progress.
func latestAny(ctx context.Context, tx *sql.Tx, job JobID, role Role) (*Artifact, error) {
	a, err := scanArtifact(tx.QueryRowContext(ctx, `SELECT `+artifactColumns+` FROM artifacts WHERE job_id=? AND role=? ORDER BY id DESC LIMIT 1`, int64(job), string(role)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fail(CodeInvalid, "artifact: %v", err)
	}
	return &a, nil
}

// Register stores an immutable artifact under the attempt's current fence.
// The role must be one the step's capability may produce; typed payloads
// are decoded strictly; check results must name the frozen reproduction,
// the job's check definition and the right subject; a review must name
// the current candidate or reconciliation. A reproduction cannot be
// registered once any candidate exists: it is frozen by then.
func (s *Store) Register(ctx context.Context, scope Scope, h Handle, spec ArtifactSpec) (Artifact, error) {
	if !spec.Role.Valid() {
		return Artifact{}, fail(CodeUnknownKind, "role %q", spec.Role)
	}
	if len(spec.Payload) == 0 || len(spec.Payload) > MaxArtifactBytes {
		return Artifact{}, fail(CodeSize, "artifact %d bytes", len(spec.Payload))
	}
	if spec.MediaType == "" {
		return Artifact{}, fail(CodeInvalid, "artifact needs a media type")
	}
	if err := spec.Provenance.validate(); err != nil {
		return Artifact{}, err
	}
	hash := hashBytes(spec.Payload)
	var out Artifact
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if err := admissionOpen(ctx, tx); err != nil {
			return err
		}
		now := s.clock.Now()
		hd, err := current(ctx, tx, scope, h, now)
		if err != nil {
			return err
		}
		if !roleAllowed(hd.step.Capability, spec.Role) {
			return fail(CodeScope, "capability %s may not register %s", hd.step.Capability, spec.Role)
		}
		if err := validateArtifact(ctx, tx, hd.job, spec, hash); err != nil {
			return err
		}
		prov, _ := json.Marshal(spec.Provenance)
		res, err := tx.ExecContext(ctx, `INSERT INTO artifacts(job_id, step_id, attempt_id, fence, role, hash, media_type, size, provenance, payload, created_at) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
			int64(hd.job.ID), int64(hd.step.ID), int64(hd.attempt.ID), hd.attempt.Fence, string(spec.Role), hash, spec.MediaType, len(spec.Payload), string(prov), spec.Payload, ts(now))
		if err != nil {
			return fail(CodeInvalid, "insert artifact: %v", err)
		}
		id, _ := res.LastInsertId()
		out = Artifact{ID: ArtifactID(id), Job: hd.job.ID, Step: hd.step.ID, Attempt: hd.attempt.ID, Fence: hd.attempt.Fence, Role: spec.Role, Hash: hash,
			MediaType: spec.MediaType, Size: int64(len(spec.Payload)), Provenance: spec.Provenance, Payload: spec.Payload, CreatedAt: now}
		return appendEvent(ctx, tx, scope, "artifact.registered", h.Runner, map[string]any{"artifact": id, "role": spec.Role, "hash": hash, "fence": hd.attempt.Fence, "producer": spec.Provenance.Producer, "provider": spec.Provenance.Provider}, now)
	})
	return out, err
}

func validateArtifact(ctx context.Context, tx *sql.Tx, j jobRow, spec ArtifactSpec, hash string) error {
	switch spec.Role {
	case RoleReproduction:
		cand, err := latestAny(ctx, tx, j.ID, RoleCandidate)
		if err != nil {
			return err
		}
		if cand != nil {
			return fail(CodeState, "reproduction is frozen: a candidate exists")
		}
	case RoleBaseResult, RoleCandidateResult:
		var cr CheckResult
		if err := strictJSON(spec.Payload, &cr); err != nil {
			return fail(CodeInvalid, "check result: %v", err)
		}
		if !cr.Outcome.Valid() {
			return fail(CodeUnknownKind, "check outcome %q", cr.Outcome)
		}
		repro, err := latestAny(ctx, tx, j.ID, RoleReproduction)
		if err != nil {
			return err
		}
		if repro == nil || cr.ReproductionHash != repro.Hash {
			return fail(CodeEvidence, "check result ran reproduction %q, frozen is %q", short(cr.ReproductionHash), short(hashOf(repro)))
		}
		if cr.CheckDefinitionHash != j.Evidence.CheckDefinitionHash {
			return fail(CodeEvidence, "check result under definition %q, trusted is %q", short(cr.CheckDefinitionHash), short(j.Evidence.CheckDefinitionHash))
		}
		if spec.Role == RoleBaseResult && cr.SubjectHash != j.Target.BaseRevision {
			return fail(CodeEvidence, "base result ran on %q, base is %q", short(cr.SubjectHash), short(j.Target.BaseRevision))
		}
		if spec.Role == RoleCandidateResult {
			cand, err := latestAny(ctx, tx, j.ID, RoleCandidate)
			if err != nil {
				return err
			}
			if cand == nil || cr.SubjectHash != cand.Hash {
				return fail(CodeEvidence, "candidate result ran on %q, latest candidate is %q", short(cr.SubjectHash), short(hashOf(cand)))
			}
		}
	case RoleReview:
		var rv Review
		if err := strictJSON(spec.Payload, &rv); err != nil {
			return fail(CodeInvalid, "review: %v", err)
		}
		if !rv.Verdict.Valid() {
			return fail(CodeUnknownKind, "verdict %q", rv.Verdict)
		}
		subjectRole := RoleCandidate
		if j.Evidence.Predicate == PredicateAttestedReconciliation {
			subjectRole = RoleReconciliation
		}
		subj, err := latestAny(ctx, tx, j.ID, subjectRole)
		if err != nil {
			return err
		}
		if subj == nil || subj.Hash != rv.SubjectHash {
			return fail(CodeEvidence, "review of %q, latest %s is %q", short(rv.SubjectHash), subjectRole, short(hashOf(subj)))
		}
		if !independent(subj.Provenance, spec.Provenance, j.Policy.RequireDistinctReviewProvider) {
			return fail(CodeEvidence, "review is not independent of the %s it reviews", subjectRole)
		}
	case RoleReconciliation:
		var rc reconciliationWire
		if err := strictJSON(spec.Payload, &rc); err != nil {
			return fail(CodeInvalid, "reconciliation: %v", err)
		}
		if rc.Discrepancies == nil {
			return fail(CodeEvidence, "reconciliation without an explicit discrepancies list")
		}
	case RoleCandidate, RoleSourceRecord:
	}
	return nil
}

// reconciliationWire detects an absent discrepancies key, which the
// value type cannot.
type reconciliationWire struct {
	SourceHashes  []string       `json:"source_hashes"`
	Matched       int            `json:"matched"`
	Discrepancies *[]Discrepancy `json:"discrepancies"`
}

func independent(subject, review Provenance, distinctProvider bool) bool {
	if review.Producer == subject.Producer || review.Context == subject.Context {
		return false
	}
	if distinctProvider && review.Provider == subject.Provider {
		return false
	}
	return true
}

func hashOf(a *Artifact) string {
	if a == nil {
		return ""
	}
	return a.Hash
}

func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// EvidenceReport is Conclude's finding: which artifacts and publication
// satisfied the predicate, or the first reason it is not satisfied.
type EvidenceReport struct {
	Predicate       Predicate
	Satisfied       bool
	Reason          string
	Reproduction    string // hash
	BaseResult      string
	Candidate       string
	CandidateResult string
	Review          string
	Reviewer        Provenance
	Publication     ActionID
	PublishReceipt  string
	Sources         []string
	Reconciliation  string
}

// Conclude evaluates the job's success predicate against stored evidence
// and ends the job: succeeded when satisfied, failed otherwise. Only
// artifacts of succeeded attempts count, each reviewed or verified hash
// must be the current one, reviews must be independent, and a software
// fix must have been published under a receipt for that exact candidate.
func (s *Store) Conclude(ctx context.Context, scope Scope, actor string) (EvidenceReport, error) {
	var rep EvidenceReport
	err := s.tx(ctx, func(tx *sql.Tx) error {
		now := s.clock.Now()
		j, err := loadJob(ctx, tx, scope)
		if err != nil {
			return err
		}
		if j.State.Terminal() {
			return fail(CodeState, "job %d is %s", j.ID, j.State)
		}
		var live int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM attempts WHERE job_id=? AND containment='pending'`, int64(j.ID)).Scan(&live); err != nil {
			return fail(CodeInvalid, "attempts: %v", err)
		}
		if live > 0 {
			return fail(CodeState, "job %d has %d live attempts", j.ID, live)
		}
		var children int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE parent=? AND state NOT IN ('succeeded','failed','cancelled')`, int64(j.ID)).Scan(&children); err != nil {
			return fail(CodeInvalid, "children: %v", err)
		}
		if children != 0 {
			return fail(CodeState, "job %d has %d unfinished children", j.ID, children)
		}
		switch j.Evidence.Predicate {
		case PredicateSoftwareFix:
			rep, err = evaluateSoftwareFix(ctx, tx, j)
		case PredicateAttestedReconciliation:
			rep, err = evaluateReconciliation(ctx, tx, j)
		default:
			return fail(CodeUnknownKind, "predicate %q", j.Evidence.Predicate)
		}
		if err != nil {
			return err
		}
		state, outcome := JobSucceeded, "evidence satisfied"
		if !rep.Satisfied {
			state, outcome = JobFailed, "evidence: "+rep.Reason
		}
		if state == JobFailed {
			if _, err := terminate(ctx, tx, j, JobFailed, actor, outcome, now); err != nil {
				return err
			}
		} else {
			if _, err := terminate(ctx, tx, j, JobSucceeded, actor, outcome, now); err != nil {
				return err
			}
		}
		return appendEvent(ctx, tx, scope, "job.concluded", actor, rep, now)
	})
	if err != nil {
		return rep, err
	}
	if !rep.Satisfied {
		return rep, fail(CodeEvidence, "%s", rep.Reason)
	}
	return rep, nil
}

func evaluateSoftwareFix(ctx context.Context, tx *sql.Tx, j jobRow) (EvidenceReport, error) {
	rep := EvidenceReport{Predicate: PredicateSoftwareFix}
	miss := func(why string) (EvidenceReport, error) {
		rep.Reason = why
		return rep, nil
	}
	repro, err := latestArtifact(ctx, tx, j.ID, RoleReproduction)
	if err != nil {
		return rep, err
	}
	if repro == nil {
		return miss("no frozen reproduction from a completed attempt")
	}
	rep.Reproduction = repro.Hash
	base, err := latestArtifact(ctx, tx, j.ID, RoleBaseResult)
	if err != nil {
		return rep, err
	}
	if base == nil {
		return miss("no base result")
	}
	var br CheckResult
	if err := strictJSON(base.Payload, &br); err != nil {
		return rep, fail(CodeUnknownKind, "base result: %v", err)
	}
	if br.ReproductionHash != repro.Hash || br.CheckDefinitionHash != j.Evidence.CheckDefinitionHash || br.SubjectHash != j.Target.BaseRevision {
		return miss("base result does not name the frozen reproduction, trusted check definition and base revision")
	}
	if br.Outcome != CheckFail || br.TestsRun == 0 || br.TestsFailed == 0 {
		return miss("base result is " + string(br.Outcome) + " with " + itoa(br.TestsRun) + " run and " + itoa(br.TestsFailed) + " failed; expected a failing test")
	}
	if !strings.Contains(br.FailureMessage, j.Evidence.ExpectedSymptom) {
		return miss("base failure does not show the expected symptom")
	}
	rep.BaseResult = base.Hash
	cand, err := latestArtifact(ctx, tx, j.ID, RoleCandidate)
	if err != nil {
		return rep, err
	}
	if cand == nil {
		return miss("no candidate")
	}
	rep.Candidate = cand.Hash
	review, err := latestArtifact(ctx, tx, j.ID, RoleReview)
	if err != nil {
		return rep, err
	}
	if review == nil {
		return miss("no review")
	}
	var rv Review
	if err := strictJSON(review.Payload, &rv); err != nil {
		return rep, fail(CodeUnknownKind, "review: %v", err)
	}
	if rv.SubjectHash != cand.Hash || review.ID < cand.ID {
		return miss("review is for another candidate; the candidate changed")
	}
	if !independent(cand.Provenance, review.Provenance, j.Policy.RequireDistinctReviewProvider) {
		return miss("review is not independent of the candidate")
	}
	if rv.Verdict != VerdictApprove {
		return miss("review verdict " + string(rv.Verdict))
	}
	rep.Review, rep.Reviewer = review.Hash, review.Provenance
	cr, err := latestArtifact(ctx, tx, j.ID, RoleCandidateResult)
	if err != nil {
		return rep, err
	}
	if cr == nil {
		return miss("no candidate result")
	}
	var vr CheckResult
	if err := strictJSON(cr.Payload, &vr); err != nil {
		return rep, fail(CodeUnknownKind, "candidate result: %v", err)
	}
	if vr.ReproductionHash != repro.Hash || vr.CheckDefinitionHash != j.Evidence.CheckDefinitionHash {
		return miss("candidate result does not name the frozen reproduction and trusted check definition")
	}
	if vr.SubjectHash != cand.Hash || cr.ID < cand.ID {
		return miss("candidate result is for another candidate; the candidate changed")
	}
	if vr.Outcome != CheckPass || vr.TestsRun == 0 || vr.TestsFailed != 0 {
		return miss("candidate result is " + string(vr.Outcome) + " with " + itoa(vr.TestsRun) + " run and " + itoa(vr.TestsFailed) + " failed; expected a pass")
	}
	rep.CandidateResult = cr.Hash
	rows, err := tx.QueryContext(ctx, `SELECT `+actionColumns+` FROM actions WHERE job_id=? AND operation=? AND state='succeeded' AND step_id IN (SELECT id FROM steps WHERE job_id=? AND capability=?) ORDER BY id DESC`, int64(j.ID), string(OpForgePublish), int64(j.ID), string(CapPublish))
	if err != nil {
		return rep, fail(CodeInvalid, "publications: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		a, err := scanAction(rows)
		if err != nil {
			return rep, err
		}
		var p publication
		if err := strictJSON(a.Payload, &p); err != nil {
			continue
		}
		if p.Head == cand.Hash && p.Repository == j.Target.Repository && p.Ref == j.Target.Ref && a.Receipt != nil {
			rep.Publication, rep.PublishReceipt = a.ID, a.Receipt.ID
			break
		}
	}
	if rep.Publication == 0 {
		return miss("candidate not published with a receipt")
	}
	rep.Satisfied = true
	return rep, nil
}

func evaluateReconciliation(ctx context.Context, tx *sql.Tx, j jobRow) (EvidenceReport, error) {
	rep := EvidenceReport{Predicate: PredicateAttestedReconciliation}
	miss := func(why string) (EvidenceReport, error) {
		rep.Reason = why
		return rep, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT hash FROM artifacts WHERE job_id=? AND role=? AND attempt_id IN (SELECT id FROM attempts WHERE job_id=? AND state='succeeded') ORDER BY hash`,
		int64(j.ID), string(RoleSourceRecord), int64(j.ID))
	if err != nil {
		return rep, fail(CodeInvalid, "sources: %v", err)
	}
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			rows.Close()
			return rep, fail(CodeInvalid, "sources: %v", err)
		}
		rep.Sources = append(rep.Sources, h)
	}
	rows.Close()
	if len(rep.Sources) < j.Evidence.RequiredSources {
		return miss("only " + itoa(len(rep.Sources)) + " source records of " + itoa(j.Evidence.RequiredSources) + " required")
	}
	rec, err := latestArtifact(ctx, tx, j.ID, RoleReconciliation)
	if err != nil {
		return rep, err
	}
	if rec == nil {
		return miss("no reconciliation")
	}
	var rw reconciliationWire
	if err := strictJSON(rec.Payload, &rw); err != nil {
		return rep, fail(CodeUnknownKind, "reconciliation: %v", err)
	}
	got := append([]string(nil), rw.SourceHashes...)
	sort.Strings(got)
	if strings.Join(got, ",") != strings.Join(rep.Sources, ",") {
		return miss("reconciliation does not cover exactly the collected source records")
	}
	if rw.Discrepancies == nil {
		return miss("reconciliation has no explicit discrepancies list")
	}
	rep.Reconciliation = rec.Hash
	review, err := latestArtifact(ctx, tx, j.ID, RoleReview)
	if err != nil {
		return rep, err
	}
	if review == nil {
		return miss("no review")
	}
	var rv Review
	if err := strictJSON(review.Payload, &rv); err != nil {
		return rep, fail(CodeUnknownKind, "review: %v", err)
	}
	if rv.SubjectHash != rec.Hash || review.ID < rec.ID {
		return miss("review is for another reconciliation")
	}
	if !independent(rec.Provenance, review.Provenance, j.Policy.RequireDistinctReviewProvider) {
		return miss("review is not independent of the reconciliation")
	}
	if rv.Verdict != VerdictApprove {
		return miss("review verdict " + string(rv.Verdict))
	}
	rep.Review, rep.Reviewer = review.Hash, review.Provenance
	rep.Satisfied = true
	return rep, nil
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// Artifacts lists the job's artifacts without payloads.
func (s *Store) Artifacts(ctx context.Context, scope Scope) ([]Artifact, error) {
	var out []Artifact
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := loadJob(ctx, tx, scope); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+artifactColumns+` FROM artifacts WHERE job_id=? ORDER BY id`, int64(scope.Job))
		if err != nil {
			return fail(CodeInvalid, "artifacts: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			a, err := scanArtifact(rows)
			if err != nil {
				return err
			}
			a.Payload = nil
			out = append(out, a)
		}
		return rows.Err()
	})
	return out, err
}

// Artifact reads one artifact with its payload.
func (s *Store) Artifact(ctx context.Context, scope Scope, id ArtifactID) (Artifact, error) {
	var out Artifact
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := loadJob(ctx, tx, scope); err != nil {
			return err
		}
		a, err := scanArtifact(tx.QueryRowContext(ctx, `SELECT `+artifactColumns+` FROM artifacts WHERE job_id=? AND id=?`, int64(scope.Job), int64(id)))
		if errors.Is(err, sql.ErrNoRows) {
			return fail(CodeScope, "artifact %d", id)
		}
		out = a
		return err
	})
	return out, err
}
