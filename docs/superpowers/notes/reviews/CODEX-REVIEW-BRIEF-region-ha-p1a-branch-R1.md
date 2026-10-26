# Review brief: region HA P1a, whole branch, round 1 of 3

Repo carlos/platform, branch `design-region-ha-no-claims`, the commit named in the reviewer's prompt.
Under review: the diff `f7644a9c..<that commit>` (merge-base with origin/main to the tip): Go code, tests and the simulation. Docs under docs/superpowers are context, not under review.
Authorities: the approved spec `docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md` (rev 6.1) and the approved plan `docs/superpowers/plans/2026-10-26-region-ha-p1a-first-slice.md` (rev 4), both on this branch; main's code. Do not review against other unmerged branches.

You are an independent reviewer. Every task touching leases, markers, keep, files, wake, secrets or same-box recovery already had its own Astra task review (clean). Your job is the WHOLE-BRANCH view: cross-task integration, the invariants end to end, and what per-task reviews could not see.

## Fixed: do not re-argue

- Paul's rulings in spec §2.1 (H1 to N-HA7). N-HA7: P1a gives HA only to hosts born HA (record stamped `ha:true` at create for regions in CONSOLE_HA_REGIONS); no existing host is migrated.
- The controller's rulings in `docs/superpowers/notes/reviews/region-ha-p1a-build-ledger-excerpt.md` ("Ruling:" lines), including two scope cuts: platform-file publication may wait behind one in-flight app object PUT (Task 10); the reused-hostname legacy-wake gap is a known gap gated on #199 never-reuse before the first carloku.com region (Task 14). Raise one only with new evidence that it breaks I1 or I2.

## What to check

1. I1 single writer end to end: no path (acquire, classify, takeover, release, failed wake, reaper, agent crash and same-box recovery, staged starts, sidecars) lets two processes run or write one HA host, or writes after the marker.
2. I2 no stale serving end to end: local reuse only via the keep decision on a clean, complete marker naming this box and lifetime; restores land in a clean tree; secrets are never minted twice for an HA host.
3. Legacy (non-HA) hosts behave exactly as before: acquire, release, wake, restore, staging, sidecars, flat layout.
4. The P0 removals (join mode, enrolment pass, claim arm of beginExecutableChange) remove nothing a claims-off box still uses.
5. Cross-task contracts: the deferred-minor list in the ledger excerpt; triage which must be fixed before merge.
6. Budgets: requests per wake/sleep against spec §18 and the plan's Global Constraints; no new periodic S3 poll.
7. Build hygiene: linux-only syscalls behind build tags (including test files), no em dashes in user-facing strings, only the approved copy RHA-P1a-C1/C2.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the area, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks (its fault family). Then a triage line for each deferred minor (fix before merge / follow-up). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites. Leave GOCACHE unset.
