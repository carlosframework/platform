# Review brief: branch billing-usage, round 1 of 3

Repo carlos/platform, branch `billing-usage`, the commit that adds this brief (named in your prompt).
Under review: the diff `origin/main...HEAD`: the console billing page shows the account's current usage beside the pack rows and plan cards, read from the plan-limits pass's stored measurements (`plan_cap_state`), with a "Usage as of" line. Copy approved by Paul on 2026-10-30.

## Fixed: do not re-argue

- The design and the approved copy.
- Rule: no new S3, provider or bucket request on a page view (Paul's S3-cost rule).

## What to check

1. No new external request on a page view; the only addition is console-database reads. A failing or missing measurement never shows as zero; a stale period (email per UTC day, bandwidth and awake hours per UTC month) shows as unknown.
2. Used vs limit is compared against the right limit: the account's effective limit today (packs and team seats included) for pack rows, each plan's own limit on plan cards; near (>= 80%) and over thresholds are right, including limit zero/unlimited.
3. Members see usage read-only with no forms; nothing leaks another account's rows (the account id comes from the authorised page's account).
4. Existing invariants: currency/prices guard, action order, CSRF on POST forms, success-screen behaviour, billing lints.
5. Contrast of the near/over emphasis in both themes; 390 px layout.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

## Output

Findings ranked P1, P2, P3 with file:line, failure scenario and fix. End with exactly one verdict: **READY**, **READY AFTER FIXES**, or **NOT READY**.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
