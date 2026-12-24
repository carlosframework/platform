# Review brief: image rate settings, branch and census, round 1 of 3

Repo carlos/platform, branch `image-rate-setting`, commit 2d7232f36d43a642338e7f38069eb2113abd0c20.
Under review: the diff `70022bf0a..2d7232f36d43a642338e7f38069eb2113abd0c20`, and its census proposal `docs/superpowers/notes/census-proposal-image-rate-setting.md`.
Authorities: `docs/superpowers/specs/2026-11-10-edge-image-resize-design.md` (section 9 is amended by this branch), AGENTS.md "The census" and "Stopping rules".

You are an independent reviewer. Read the diff, then the code it names, and check every claim against that code.

What it does: two optional box settings, `CARLOS_IMAGE_RATE_UNSIGNED` and `CARLOS_IMAGE_RATE_SIGNED` ("<rate>/<burst>"), replace the fixed token buckets for new image copies per app (discussion #2139). One app may hold at most half of the box's 64 waiting places, so a raised rate can't keep other apps out.

## Fixed: do not re-argue

- The two docs lines in `docs/site/images.md` are approved copy (Paul, 2026-12-24).
- The rates stay per app, not per instance.
- The 32 places cover an app's signed and unsigned requests together.

## What to check

1. A box that sets neither value behaves as before, except the per-app cap on waiting, which can apply only when jobs are slow.
2. Parsing: strict, bounded, never stops image resizing from arming, and a bad value is logged once with what is used instead.
3. The bucket sweep and the bucket limits use the same numbers of the same admission. No bucket is dropped before it is full.
4. The waiting cap: no lost grant, no slot leaked, no waiter left in the list, correct under the lock, and a request granted at once never counts.
5. No tenant or visitor can reach either setting.
6. The census: a verdict for each unit and envelope in the proposal, by name (approve or not, and why). No root read is added.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review, except that the census still checks the fix.
- **P3**: clarity or polish. Goes on a follow-up list.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, each with the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant it breaks. Then the census verdicts. End with exactly one verdict: READY, READY AFTER FIXES or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
