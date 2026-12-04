# Review brief: passkey gate Task 1 (server-side step-up attempts), round 1 of 3

Repo carlos/platform, branch `feat/interactive-approve`, commit 2888cbc50fdc.
Under review: the code commit 941db89fd (`git show 941db89fd`), i.e.
`internal/console/stepup.go`, `stepup_attempts.go`, `stepup_attempts_test.go`,
`server.go`, `keymail_test.go`, `store_gate.go`.
Authorities: the spec `docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md`
(rev 5, review complete) §7.4 item 3 and §7.4.1; the plan
`docs/superpowers/plans/2026-12-03-interactive-passkey-gate.md` Task 1;
AGENTS.md ("Console security gates are ordered", "Writing Go here").

You are an independent reviewer. Read the spec sections, then the diff,
and check every claim against the code.

## Fixed: do not re-argue

- Paul's ruling A3 (2026-12-03): the binding is enforced in one place, a
  server-side single-use step-up attempt bound to the parked action and
  (for approvals) an approval stage, plus spent-gesture tracking, with
  guard tests; it changes the shared step-up path for every gated action.
- The spec's design choices in §7.4.1 (per-attempt cookies, `__Host-` only
  on https, max 3 attempts retiring the oldest, mark used before the
  exchange, bound attempts write no `step_ups`, sign-in records its
  gesture). Report only code that fails to honour them.
- The implementer's stated deviations: ctx-first signatures;
  `StartStepUpAttempt` returns retired hashes; every refusal after redeem
  burns the parked action; `RecordGesture` does insert-or-ignore for both
  kinds and `strict` only stores the result on the attempt; sign-in
  recording lives in `signInGesture` in `stepup_attempts.go`.

## What to check

1. Can any callback replay an action other than its own attempt's, by any
   cookie, query or ordering trick (swapped state, two tabs, retired
   attempt, old cookie name, a cookie for another session)?
2. Is redemption single-use under concurrency (two simultaneous callbacks
   with the same state)?
3. Is `gesture_first` correct: can a bound attempt be marked first for an
   `auth_time` already recorded by sign-in or another callback, including
   under concurrent inserts?
4. Does every existing step-up-gated action still work (billing, member
   removal, token revoke, device approval, demo-claim resume, email
   step-up untouched)? Is the "already fresh" shortcut unchanged for
   ordinary actions?
5. Sign-in: does `signInGesture` fail closed without breaking sign-in for
   grants that carry no `auth_time`?
6. Cookies: names, attributes, clearing only the redeemed and retired
   attempts' cookies; http vs https.
7. Pruning and table registration; migration additive and idempotent.
8. Tests: do the guard tests actually exercise the properties (the fake
   Keymail enforces PKCE), or could any pass vacuously?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list; never a reason for another
  round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, each with the problem, evidence (file:line,
verified), failure scenario, a concrete fix and the invariant it breaks.
End with exactly one verdict: **READY**, **READY AFTER FIXES**, or
**NOT READY**.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites (targeted `go test -run` is
fine).
