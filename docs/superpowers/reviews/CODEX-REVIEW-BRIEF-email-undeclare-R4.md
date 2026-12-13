# Review brief: branch email-prefix-move (email undeclare), round 4, the last

Repo carlos/platform, branch `email-prefix-move`, commit 3af4513292347a5f5c0aa2ff8804fdd2d7ed5444.
Under review: the diff `8cb556209..3af4513292347a5f5c0aa2ff8804fdd2d7ed5444`, round 3's fixes, and only what
that diff changes or makes reachable.

Paul gave the go for this round on 2026-12-12 ("Fix all 4, one last
round"), under stopping rule 1. There is no round 5: if a P1 remains, say
whether refusing a case up front or cutting something removes it.

You are an independent reviewer. Read the diff, then the code it names,
and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings on #1897: no live prefix move; `undeclare` stops mail on
  purpose; a prefix must end in _SMTP.
- Round 3's checks that passed (locks, door policy, pauses, grants).

## What to check

One line per round 3 finding first
(`docs/superpowers/reviews/CODEX-FINDINGS-email-undeclare-R3.md`):
resolved, partly or not. Then the fixes:

1. undeclare.go: undeclareUsers and the order users, record, names. A
   recorded user with no index entry is deleted, on the claim that Enable
   writes the entry before it mints, so nobody can hold the name without
   one. A failed name release after the record write is logged, not
   returned.
2. walk_environment.go: ReapEnvironment deletes the indexed user when the
   record has no entry. undeclareUsers asks about every environment that
   exists, not only owned ones.
3. sender.go: CanSend is true for a sender with a standalone credential.
   Check every caller, the limiter and the automatic resumes.
4. walk.go: PrefixDelivered, and its two users in declare and the one in
   Enable. Can it lock an app out, or miss a delivery?
5. removed_vars, and unsetSMTPEnvIn now serving the default bundle too.
6. The census: `docs/superpowers/notes/census-proposal-email-undeclare.md`
   re-pins envelope `.`. Give its verdict separately, with the tip.

Known and out of scope, to be filed as its own issue: mail.Teardown (app
purge, unchanged here) deletes only the environment users the record
names, so it has finding 2's gap on main.

Person-facing strings are in Paul's copy review; don't review wording.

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
