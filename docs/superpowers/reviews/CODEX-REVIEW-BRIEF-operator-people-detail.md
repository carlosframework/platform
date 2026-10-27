# Review brief: branch operator-people-detail, round 1 of 3

Repo carlos/platform, branch `operator-people-detail`, code at a0545441416d247b04b05cb4df83e5655f58e592.
Under review: the diff `origin/main...a0545441416d247b04b05cb4df83e5655f58e592`.
Authorities: Paul's request in chat (2026-10-27): operators can click a person to see more about them; JSON details in activity rows are summarised rather than dumped into a table cell. The operator-pages plan `docs/superpowers/plans/2026-10-25-operator-pages.md` (Global Constraints, Decisions) still binds. The copy record `docs/superpowers/plans/2026-10-27-operator-people-detail-copy.md` is Luna-approved; review wording only for factual errors.

You are an independent reviewer. Read the code and check every claim against it.

## Fixed: do not re-argue

- Operator pages use the Rastrillo shell; customer pages keep their design (wording-only changes on app_activity.html and app_overview.html are in scope).
- Operator pages read only SQLite (0 S3) for People, Activity and the new person page.

## What to check

1. The gate: GET /fleet/people/{address} and /fleet/activity?who= answer a non-operator exactly as other operator routes do, with operatorOnly first and no read before it; an unknown address is 404 with no writes.
2. Addresses: case handling matches how users rows are stored; links URL-escape the address; a hostile address (quotes, angle brackets, %, /, very long) cannot break the page, the SQL or a link.
3. The new audit index and queries: additive migration, each query uses its index (TestOperatorQueryPlans), paging and filters combine correctly (who + account + kind).
4. The run and JSON formatter: every run-start and run-end shape (exit, signal, timed out, cancelled, interrupted, refused, truncated, service requester, missing or malformed fields) renders a correct sentence; non-JSON and non-object details are untouched; the <details> JSON is escaped; customer pages show the same facts as before, worded as sentences, and nothing an account member could not already see.
5. Census: `make census-card` names nothing. The record-write census (9B8) re-pins `NewServer` in a branch layer because a route was added; answer APPROVE or ESCALATE for that re-pin (does any record write change, move into a new function, or gain a new caller?).

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, each with evidence (file:line), failure scenario and fix. Then the census verdict line. End with exactly one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
