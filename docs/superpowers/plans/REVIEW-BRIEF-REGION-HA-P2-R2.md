# Review brief: region HA P2a plan (console), round 2 of 3

Repo carlos/platform, branch `region-ha-p2-console`. Read the commit named
in your prompt.

**Under review:** `docs/superpowers/plans/2026-11-01-region-ha-p2-console.md`,
the P2a executable tasks (Tasks 1-5). P2b is an outline and is NOT under
review; flag only what in it would force P2a to change.

**Authorities**, all merged on main:
- `docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md`
  (rev 6.1, plus §19's finish line note);
- discussion #421, rulings N-HA1 to N-HA12;
- the code at the plan's pinned base and current origin/main.

The P1b-3a plan on `region-ha-p1b3-placement` is final but UNMERGED. P2a
must not depend on it (stopping rule 4). If it does, that is a P1.

You are an independent reviewer. Read the plan, then the code it cites,
and check every claim and file:line against that code.

## Fixed: do not re-argue

- The spec's rulings and #421's N-HA1 to N-HA12.
- The G3 finish line and G5 end goal.
- The controller accepted the plan's defaults for its three open
  questions:
  - P2a ships in the next dev release;
  - P3 produces the role and admission signals before P2b;
  - non-home and pool HA creates stay refused for G3.
- AGENTS.md stopping rules. No new per-box polling.

## What to check

1. **Honest display (C1).** Can the console ever show a box as holding or
   serving a host when the evidence doesn't prove it? Cover a stale or
   foreign snapshot, a report from before the record was created, and
   contradictory evidence. Is a snapshot ever treated as lease authority?
2. **Ingress (C2).** Is the DNS guidance correct in both configured and
   unconfigured modes? Can it widen proxy trust?
3. **Refusals (C3).** Does every refusal happen before any write: record,
   env, domain claim, storage, staging or stop intent? Name every create,
   move and import door on main and check each is covered. A door that is
   missed is a P1.
4. **Budget (C6).** Is the console's S3 and request budget exact (reads,
   pagination, failed CAS, index bumps, amplification across tabs and
   users), with no new box polling?
5. **Witnesses.** Are they production-wired, does each named mutation fail
   without its fix, and is the Task 5 dev drill runnable on dev?
6. **Copy and census.** Is every user-facing string in the deck? Are the
   census notes complete?

- The controller's rev 2 rulings, in the plan's Rulings table:
  - F4 is dropped, so sidecars keep main's behaviour until P2b.
  - Static records are exempt from the HA move refusal.
  - Non-home and pool HA creates get 409 with new copy.

## Round 2

Earlier round: round 1, `REVIEW-REGION-HA-P2-R1.md` (Opus): NOT READY, 1
P1, 9 P2 and 11 P3. Rev 2 is 0acfe905, with a dispositions table and
citations against origin/main 65420a4d.

First give one line per round-1 P1 and P2: resolved, partly, or not.
Carry every unresolved or partly resolved finding forward at its current
severity, then add new findings. The verdict covers everything
outstanding.

Look hardest at the single HA observation that rev 2 introduces:
- Do all readers go through it: list, detail, single-instance API, CLI
  JSON and retry door?
- Is it honest about age, conflict and an unknown state?
- Is its budget exact?

Name the invariant (C1 to C6) beside each finding; the stopping rules
count families across rounds.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list.

A P1 states its failure scenario and evidence (file:line). Name the
invariant (C1 to C6, I1, I2) beside each finding.

## Output

Findings ranked P1, P2, P3. Each gives:
- the task;
- the problem;
- the evidence;
- the failure scenario;
- the fix;
- the invariant.

End with exactly one verdict: **READY**, **READY AFTER FIXES**, or
**NOT READY**.

Do not edit files. Do not spawn reviewers or subagents. Do not run the
full test suites.
