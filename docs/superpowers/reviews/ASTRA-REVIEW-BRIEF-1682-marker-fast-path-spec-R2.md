# Review brief: spec docs/superpowers/specs/2026-12-04-marker-fast-path-design.md, round 2 of 3

Repo carlos/platform, branch `fix/1682-marker-fast-path`, base main 1f8c8874a.
Under review: the spec above at rev 2, and the code written so far against it: `internal/provision/markers_eligible.go` (+ the three reconcile.go lines), `internal/host/runs.go` and `internal/host/interactive.go` (passMu, considerNow, stale), with their tests. The fast path itself (markerfast.go) is not written yet.
Authorities on main: `internal/host/runs.go` (runsWorker: note, pass, bootPass, consider, pickup), `internal/host/interactive.go` (interactiveWorker: note, pass, consider, isSeen/markSeen), `internal/host/changeindex.go` (passLegs.run), `internal/host/instancesfloor.go`, `internal/host/agent.go` (fastTick, reconcileSerializedAuth, BoxProvisionConfig), `internal/provision/reconcile.go` (the instance loop where RunSeen/InteractiveSeen are called; Lifetimes Replace/Merge), `internal/provision/lifetime_judge.go` (ReadRecordJudged), AGENTS.md ("Stopping rules", "The census").

You are an independent reviewer. Read the spec, then the code it names, and check every claim against that code.

## Fixed: do not re-argue

- Paul (via Tito's coordinator, 2026-12-04): fix the slow `carlos run` / `carlos console` pickup with a fast path independent of the converge pass; use its own lock and the existing claim and checks; keep moves, fences and pool locking unchanged.
- Console, marker shape and `consider` stay unchanged.

## What to check

1. **No action reconcile would not take.** Does acting only on `EligibleHosts` ∩ (provisioned, activator-managed routes), with fresh import-journal and tombstone checks, ever lead `consider` to act on a record the instance loop would have skipped? Is anything else between the record scan and the `RunSeen`/`InteractiveSeen` calls (scope, region, pool, judge, protect, unread apps) that the spec misses?
2. **Double start and lost pickups.** With `passMu` and `considerNow`, can two goroutines start one run or one session? Can a fast-path pickup be lost or delayed past the pass set's?
3. **Moves, fences, pools, HA.** Does a fast-path `consider` bypass anything they rely on (per-record CAS, `WithDuty`, `holds`, `isUnfit`, the lifetime judge)?
4. **The eligibility set.** Is Replace/Merge on the same condition as `Lifetimes` correct for scoped passes, partial passes and dry runs? Is a stale set ever unsafe rather than just slow?
5. **Cost and failure.** Is per-serial-move cost acceptable on a large platform box? Does any failure mode (serial unreadable, a record GET hanging, the registry erroring) wedge the fast path or the workers?
6. Anything that would not work, or that the tests listed would not catch.

## Round 2

Earlier round: round 1 at 6632d2a8b, findings in `docs/superpowers/reviews/ASTRA-REVIEW-FINDINGS-1682-marker-fast-path-spec-R1.md` (Astra: 4 P1, 2 P2) and `docs/superpowers/reviews/FABLE-REVIEW-FINDINGS-1682-marker-fast-path-spec-R1.md` (Fable: 1 P1, 3 P2, P3s). The spec's "Round 1" table says how each was addressed.

First give one line per P1 and P2 from round 1 (both files): resolved, partly, or not. Carry every unresolved or partly resolved finding forward at its current severity, then add new findings. The verdict covers everything outstanding.

## Severity

- **P1**: unsafe, or it would not work. Blocks the design.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, each with evidence (file:line, verified), failure scenario, fix and fault family (the invariant or trust boundary). End with exactly one verdict: **READY**, **READY AFTER FIXES**, or **NOT READY**.

Do not edit files. Do not spawn reviewers or subagents of your own.
