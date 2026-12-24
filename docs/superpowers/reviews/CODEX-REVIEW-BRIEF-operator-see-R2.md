# Review brief: branch operator-see (slice 1 of #2120/#2121), round 2 of 3

Repo carlos/platform, branch `operator-abuse-review-cli-2120-2121`, commit d616723333cf89b2d5500184b49efadbdacbe795.
Under review: the diff `d0fb1a829f6ffc80b0e43ac230563f061d767518..d616723333cf89b2d5500184b49efadbdacbe795`.
Authorities, as in round 1: the design (sections 4 and 7) and AGENTS.md.

You are an independent reviewer of this change before it merges. The authors own
this code and ask for the review. It is source reading only: nothing needs to be
run against a live system, and no exploit is wanted.

## Fixed: do not re-argue

- Paul's rulings and the author's rulings listed in the round 1 brief,
  `CODEX-REVIEW-BRIEF-operator-see-R1.md`, with one correction: an unknown
  `who` is refused only when the address has neither a users row nor any
  activity, so that history without a users row can still be read.
- P2.2 (a rename onto a purged name shows the older app's deploy) is declined
  here. The web operator pages on main use the same rule
  (`operatorDirectory`, `opSQLDeployedApps`), it needs an app lifetime id on
  audit rows, and the mix-up stays within one account. It is filed as its own
  discussion to fix in both places.
- P2.3 (the wording for a moderator's reach and expiry) is accepted. Its words
  are with Paul; it lands before the merge. Do not report it again.

## What to check

1. **Part A, not covered in round 1, and the main job of this round.** For each
   statement, say HOLDS or DOES NOT HOLD and cite the lines that settle it:
   - A1. The four routes under `/api/cli/operator/` answer only a fleet operator
     or a live moderator credential whose minter owns the ops account now. Every
     other caller gets the same answer as for a route that does not exist, or the
     common 401.
   - A2. The moderator role is accepted by no other route. Cover code that resolves
     a token outside the route table (`apilinks.go`, `app_source.go`,
     `apiinteractiveapproval.go`) and routes that admit any service credential.
   - A3. A moderator credential is only ever created in the ops account, by an owner
     of it, with no app and an expiry; a stored row that breaks one of those does
     not resolve; rotation renews only a moderator's expiry; no other role's
     expiry changes.
   - A4. No answer carries an IP address, token, setting or log line. Every value a
     customer can choose is under `untrusted`. Check `maskIPs`'s rule against
     how activity details are written.
   - A5. The CLI prints no customer-chosen text unescaped, errors and the
     next-page command included.
2. Round 1's fixes: `OperatorPeople`'s `more`, `ActivityFeedSince` (does it end,
   is it bounded, can it miss a row), the `after` cursor that carries the time
   (`opNext`, `opSinceAfter`), and `--since` from before 1970.
3. The root-read census: confirm your APPROVE for `.` and `internal/svcrole` at
   this tip. The root package changed since round 1 only in `operator.go`.

## Round 2

Earlier rounds: `CODEX-FINDINGS-operator-see-R1.md`.

First give one line per P1 and P2 from round 1: resolved, partly, or not. Carry
every unresolved or partly resolved finding forward at its current severity, then
add new findings. The verdict covers everything outstanding.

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

In round 3, a NOT READY also says whether the P1s share one cause, and
whether refusing the case up front or cutting the feature would remove
them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
