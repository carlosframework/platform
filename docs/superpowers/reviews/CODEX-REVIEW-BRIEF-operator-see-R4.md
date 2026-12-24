# Review brief: branch operator-see (slice 1 of #2120/#2121), round 4, fixes only

Repo carlos/platform, branch `operator-abuse-review-cli-2120-2121`, commit 23a23974e7729272d74015a0466724e114f1ff97.
Under review: the fix commit alone, `4f9639c862f3276b0f1f9094e96f34d4ca0825d1` (`git show 4f9639c862f3276b0f1f9094e96f34d4ca0825d1`). The tip after it
only merges main and refreshes the root-read overlay.
Authorities, as before: the design (sections 4 and 7) and AGENTS.md.

You are an independent reviewer of this change before it merges. The authors own
this code and ask for the review. It is source reading only: nothing needs to be
run against a live system, and no exploit is wanted.

## Fixed: do not re-argue

- Everything the briefs of rounds 1 to 3 list as fixed.
- Paul approved this fourth round, for round 3's fixes only, and chose round 3's
  second option for P1.3: an app's creation entry keeps its action, person, app
  and time, and loses its text. The allow-list stays for the other actions.
- P2.7's lower id bound stays declined.

## What to check

1. **P1.3.** `create` is out of `operatorDetailActions`. For every action still on
   the list, read each line that writes its detail and say whether it can carry
   an app's setting. Name each writer you read. The author found none.
2. **P2.7.** The person and account lookups in `GET /api/cli/operator/activity` and
   `/people/{address}` follow the request's context.
3. **P2.3.** `RotateServicePrincipal` returns the row its own statement wrote. Both
   rotate doors use it for the expiry, the role, the scope and the activity
   entry's app. A moderator's mint and rotate entries say when it expires; no
   other role's do. `ScopeKnown` and its note went, because the read that could
   fail went.
4. `retireServiceCredential` still ends a platform credential's mints, still
   answers ErrNoServicePrincipal when nothing matched, and reports a failed
   commit, for rotate, revoke and RevokeAccountToken.
5. The root-read census: APPROVE or REJECT for `.` and `internal/svcrole` at this
   tip. The fix commit changes neither.

A finding outside the fix commit is reported once, as a note, with no severity,
unless it is unsafe.

## Round 4

Earlier rounds: `CODEX-FINDINGS-operator-see-R1.md`, `-R2.md`, `-R3.md`.

First give one line each for round 3's P1.3, P2.7, P2.3 and P3.1: resolved,
partly, or not. Then new findings in the fix commit. The verdict covers both.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

A NOT READY also says whether the P1s share one cause, and
whether refusing the case up front or cutting the feature would remove
them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
