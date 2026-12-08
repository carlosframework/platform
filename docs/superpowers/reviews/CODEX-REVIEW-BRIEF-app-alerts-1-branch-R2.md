# Review brief: app alerts slice 1 branch (Copy unhealthy), round 2 of 3

Repo carlos/platform, branch `app-alerts-1790`, the commit that adds this brief.
Under review: the diff `3161d9cbaea9e7c70f7f112641ebade074ff5493..HEAD` (BASE is main at branch start; the branch has origin/main merged in at 18131fd65; review our changes only).
Authorities: `docs/superpowers/specs/2026-12-07-app-alerts-addendum.md` rev 4 (slice 1: §3, §5, §7, §9, §10; rulings in §11),
`docs/superpowers/plans/2026-12-07-app-alerts-1-copy-unhealthy.md` rev 4, and the merged parent spec
`docs/superpowers/specs/2026-10-30-fleet-alerts-and-traffic-design.md`. The build ledger with every ruling and every
deferred or parked finding is `.superpowers/sdd/2026-12-07-app-alerts-1-copy-unhealthy/progress.md` (git-ignored; read it
from the checkout at /home/paulca/amadan.net/carlos/platform/.claude/worktrees/app-alerts-1790).

You are an independent reviewer. Read the spec's slice-1 sections, then the diff, and check every claim against the code.

## Fixed: do not re-argue

- Spec rulings R3-1 to R3-4 and P2-C (spec §11): a copy is judged only while exactly one fresh root heartbeat reports
  it; thresholds on a monotonic duration from the hub; one incident per box; an unsynced or stopping prober's table is
  incomplete; a switch-off takes effect from the next pass and queued messages go out as written.
- Plan rulings P2-A (one builder of reporter evidence) and P2-B (one admission check).
- The user-facing strings are DRAFTS from an open copy review, marked as such; they are replaced byte for byte before
  merge. Do not review the wording; do report a string that does not come from the review.
- Slice 1b (Errors) and later slices are out of scope.

## What to check

1. The §3.3 invariant end to end: hub (internal/edge replicaprober), heartbeat (internal/status, internal/host),
   console (copyReporters, copySignal, copyListingUpdate, copySignals/copyStep, the step's administrative gone,
   withGone/keepMissing). Any path where a copy fires before N minutes not running on one hub job, stops firing
   without a running reading, or leaves without its listing hub's later complete omission or departure, or an
   admission refusal.
2. §3.4: a heartbeat that is readable today stays byte-for-byte readable; WriteBox is the only place the bound is
   enforced.
3. Lock order and races in the prober and edge (`e.replicaMu` then `p.mu`), and in the console's copyDiag publication.
4. Request budget (§9): no new bucket object or store request; only root heartbeats are read; the request-count test.
5. Every engine change for other rules is behaviour-neutral (by-kind lookups, alertEmitRows, the drain, R-42,
   feedAlertsNow, cutover, boxAlertSignals).
6. Operator doors: gate order, CSRF, host-claim handling, parity row.
7. App lifetime: per-app settings removed on every name-freeing path; the admission check keeps a removed app out.
8. Census: the root-read card (`docs/superpowers/notes/census-proposal-app-alerts-1.md`) and the 9B8 WriteBox
   re-pin. For the census, give a verdict per unit and envelope as AGENTS.md "The census: the reviewer decides"
   requires, citing the lines you read.
9. The ledger's deferred minors and parked items: say which, if any, must be fixed before merge.

## Round 2

Round 1 on 27158c3dc: `docs/superpowers/reviews/CODEX-FINDINGS-app-alerts-1-branch-R1.md` (Astra: NOT READY, 1 P1,
5 P2, census approved) and `FABLE-FINDINGS-app-alerts-1-branch-R1.md` (Fable: READY, 5 P3, census approved). The
controller's rulings on each fix are the "Branch review R1" and following "Ruling:" lines in the ledger
(.superpowers/sdd/2026-12-07-app-alerts-1-copy-unhealthy/progress.md). The fix wave is `27158c3dc..HEAD`
(fix report: docs/superpowers/reviews/app-alerts-1-fixwave-report.md).

First give one line per round-1 P1, P2 and P3 from both files: resolved, partly, or not. Carry every unresolved
finding forward, then add new findings in the fix diff only, each with its fault family, saying when one repeats a
round-1 family (stopping rule 2). Census: the internal/edge envelope digest moved (ReplicaSnapshots and beginShutdown
changed); re-read those two functions and confirm or withdraw the internal/edge envelope approval.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the area, the problem, the evidence (file:line, verified), the failure
scenario, a concrete fix and its fault family. Then the census verdicts. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn reviewers or subagents of your own. Do not run the full test suites.
