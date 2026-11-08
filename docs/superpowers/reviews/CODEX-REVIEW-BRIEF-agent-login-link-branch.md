# Review brief: branch agent-login-link build, round 1 of 3

Repo carlos/platform, branch `design-agent-login-link`, commit: the commit
that adds this file. Under review: the diff `432135aefefdd871414ee24a823ae275491c73b0..HEAD` (main already merged
in; review only this branch's changes).
Authorities: `docs/superpowers/specs/2026-11-07-agent-login-link-design.md`
(rev 3.1, approved by Paul) and its plan
`docs/superpowers/plans/2026-11-07-agent-login-link.md`.

You are an independent reviewer. Read the spec, then the diff and the code it
reaches, and check the build against the spec.

## Fixed: do not re-argue

- Paul's rulings in the spec's "Why" (R1 approve by link after checking the
  code; R2 withdrawn: email sign-in unchanged; R3 later slice).
- Copy text was approved by Luna under Paul's delegation (rows in the
  commit "copy: agent login by link"); review meaning and safety only.
- Controller rulings and deferred minors so far:
  `docs/superpowers/reviews/agent-login-link-deferred.md`. Triage which
  deferred minors must be fixed before merge.

## What to check

1. The approval gate: GET /auth/cli?code=X resolves only behind the GET
   lookup budget, writes nothing else, never spends the decision budget;
   POST continue/approve/deny check the decision budget before resolving;
   CSRF and step-up on Approve intact; Deny ungated; same 429 whatever the
   code past a budget; no Approve button for stale codes; output escaped;
   no code or token logged.
2. The CLI: `--no-wait` prints verification_uri_complete and the code and
   exits; the pending file (0600, atomic, beside credentials, records the
   console); `--wait` uses the stored console, deletes only its own attempt,
   ends on approved/denied/unknown/expired (including its own expiry), keeps
   the file on transient failure; plain login untouched; token never printed;
   darwin/windows portability.
3. Anything the spec requires that the build misses, or the build adds that
   the spec doesn't ask for.
4. CENSUS: `docs/superpowers/notes/census-proposal-agent-login-link.md`
   (two new units authpending.go:loadPendingLogin and savePendingLogin; the
   module-root envelope re-pinned). Give the census verdict the card asks for
   (approve or reject per unit and for the envelope, with reasons).

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise
a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, each with evidence (file:line, verified), failure
scenario, fix, and the invariant it breaks. Then the census verdict. Then the
deferred-minors triage (must-fix before merge or not). End with exactly one
verdict: **READY**, **READY AFTER FIXES** (no P1; listed P2s fixed without
another round) or **NOT READY**.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your
own. Do not run the full test suites; targeted `go test -run` on touched
packages is fine (default GOCACHE).
