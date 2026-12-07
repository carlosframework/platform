# Review brief: platform push submission spec and plan, round 1 of 3

Repo carlos/platform, branch `design/platform-push-submission`, the commit
named in your prompt.
Under review: `docs/superpowers/specs/2026-11-20-platform-push-submission-design.md`
and `docs/superpowers/plans/2026-11-20-platform-push-submission.md`, with the
planned census card `docs/superpowers/notes/census-plan-platform-push-submission.md`.
Authorities (merged on main): `docs/superpowers/specs/2026-11-12-platform-mail-submission-design.md`,
`docs/superpowers/plans/2026-11-13-platform-mail-submission.md`, the mail
submission code merged as `9eec02360` and `a23423b7c` (`internal/mailsubmit`,
`internal/mailer`, `internal/host/units/carlos-mailer.*`,
`internal/host/bootstrap.go`, `internal/activator/backend_exec.go`
`controlMount`), `docs/mailer-runbook.md`, and AGENTS.md (stopping rules,
census, "Writing Go here", the production-approval rule).

You are an independent reviewer. Read the documents, then the code they
name, and check every claim against that code. Where a claim is about
Apple's push service (headers, limits, status and reason codes, provider
token rules, Live Activity topics), check it against Apple's documentation
("Sending notification requests to APNs", "Handling notification responses
from APNs", "Establishing a token-based connection to APNs", "Starting and
updating Live Activities with ActivityKit push notifications").

## Fixed: do not re-argue

- Paul's D1 (2026-11-20, Equipo slice 2 plan): the platform holds the APNs
  key, an instance submits through its control socket and holds no Apple
  credential. Report only mechanisms that fail to honour it.
- Paul's 2026-11-12 ruling for mail: team instances hold no sending
  credentials; and mail's decision 7 (no layout precondition; the residual
  is stated).
- The key's facts: key ID `NS36T57NS4`, team `9U4A84C4WK`, production only,
  topic-specific to `works.oficina.equipo`.

## What to check

1. **Decision 4 and 5 (no bucket read, grants in an operator-armed file, no
   route-on-box check).** Is the stated residual (§6) accurate and complete?
   Is there a path by which a tenant, an app or uid `carlos` can write or
   name the grant file, the key, or anything the pusher believes? Is the
   comparison with mail's decision 4 fair?
2. **The peer rule and paths** (decision 3, Task 1): does reusing
   `instancectl.EdgeMainPIDPeer` and the mailer's `vettedListener` give the
   same guarantee for the pusher? Is the twelve-template `InaccessiblePaths`
   set right, and is `-`-prefixing enough for boxes that have not run
   tmpfiles?
3. **The unit's egress allow-list** (§5 "Its network"): will
   `IPAddressDeny=any` with `IPAddressAllow=localhost 17.0.0.0/8` resolve and
   reach `api.push.apple.com` on a box using systemd-resolved, and what
   breaks if the box's resolv.conf points elsewhere? Is §9 item 1's fallback
   adequate?
4. **The verb's contract** (§4): every validation rule against Apple's
   rules (token length, `background` priority, Live Activity topic suffix,
   collapse ID length, expiration semantics, 4096-byte payload, which push
   types need which topic); the pass-through of Apple's answers (decision 8)
   and the mapping of provider-token failures to `503`; whether a `200` can
   ever be returned without Apple's answer; whether retry advice is right.
5. **The provider token** (§5): the 40-minute re-mint and the 20-minute
   floor, the single `ExpiredProviderToken` retry, and whether any path can
   still earn `TooManyProviderTokenUpdates` (for example several pusher
   processes, or a restart loop).
6. **Never logged** (decision 11): every place a token or payload could
   reach a log line, an error string or a panic, in the agent and the
   pusher, including net/http's own error text that may include the URL path
   (`/3/device/<token>`).
7. **Pause** (decision 6, Task 4): the agent-side enforcement, the cache's
   behaviour on read errors (last known value kept; absent means not
   paused), and the serial-move refresh.
8. **The plan's buildability:** file and line citations, interfaces that
   collide with existing names, the code-health ratchet on `agent.go` and
   `backend_exec.go`, the census card's units and claims, the parity and
   docsite rules for `carlos push` and `carlos pusher serve`, and whether
   anything in the plan needs a production change or AWS approval it does
   not say.
9. **Operator steps:** are the key's path, owner, group and mode, and the
   arming order, correct and safe; does any step print the key or put it in
   a stored command?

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

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
