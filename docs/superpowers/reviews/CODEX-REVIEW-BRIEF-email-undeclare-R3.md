# Review brief: branch email-prefix-move (email undeclare), round 3 of 3

Repo carlos/platform, branch `email-prefix-move`, commit de8cf49690e2a761e81722c9bdba5c0d0c6e82f4.
Under review: the diff `origin/main..de8cf49690e2a761e81722c9bdba5c0d0c6e82f4`. The branch's first four
commits are reverted by ba01c9dd7; review the net diff only.
Authorities: AGENTS.md; `docs/superpowers/plans/2026-09-15-tenant-email-*.md`.
Discussions #1895 (the problem) and #1897 (the choice).

You are an independent reviewer. Read the diff, then the code it names,
and check every claim against that code.

## Fixed: do not re-argue

- Paul's ruling on #1897 (2026-12-12), under stopping rule 2: the live
  prefix move of rounds 1 and 2 is cut. `enable` refuses a prefix that
  doesn't end in _SMTP; a delivered prefix stays locked; `carlos email
  undeclare` tears the app's email down so it can be enabled again. Mail
  stops in between, on purpose.

## What to check

1. The claim in internal/mail/undeclare.go's file comment: every walk that
   delivers an email credential runs under the console's account lock, so
   none can deliver between two steps of Undeclare. Look for a caller of
   Enable, EnableEnvironment, Rotate or SwitchOff that doesn't hold it.
2. An interruption at any step, then undeclare again or enable: can it
   leave a live credential nothing names, a bundle naming a dead key with
   no way to repair it, or an app that can do neither?
3. A pause (manual, cap, rate, plan, legacy Provisioned.Active form) must
   survive undeclare, declare, enable. Can a member use undeclare to get
   out from under an operator's pause or cap?
4. The refusals (submission, instance senders, per-instance,
   standalones): is any state left with no way out, and is anything left
   able to send that no pause can reach?
5. Deleting the computed user name only when the caller index says it is
   this app's: can it delete another app's user, or leave this app's live?
6. resumeStaleCapPause's new CanSend guard, and every other reader of a
   sender record whose Declared is nil while Grant or Pause remain.
7. The door's role (Admin), linked-app policy, audit, serial, and whether
   a refusal tells a non-member anything.
8. The census: `docs/superpowers/notes/census-proposal-email-undeclare.md`
   re-pins envelope `.`. Give its verdict separately, with the tip.

## Round 3

Earlier rounds (6 P1, then 5 P1) were against a mechanism that is no
longer on the branch: carrying or rotating a delivered credential to new
names. For each round 2 finding say resolved (removed with the mechanism),
partly or not:

- P1 A: an automatic pause could leave the newly delivered key active.
- P1 B: an environment whose record write failed lost its only transport.
- P1 C: an earlier declare with an unverified From was published by a move.
- P1 D: a retry removed the source on evidence from an obsolete bundle read.
- P1 E: an interrupted Rotate left two live keys, and a move could not
  finish. Rotate itself is unchanged from main; say only whether undeclare
  gets an app out of that state.
- P2 notification not replayable; switched apps bypassing the pending
  rotation refusal. P3 output wording.

Person-facing strings are in Paul's copy review now; don't review wording.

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
