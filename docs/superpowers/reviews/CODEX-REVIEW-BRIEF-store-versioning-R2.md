# Review brief: store versioning (spec and branch), round 2 of 3

Repo carlos/platform, branch `store-versioning`, code tip
`1858cf22464c715751762cc784ccec20bf00b9c4` (this brief is committed after it
and changes no code). Under review: the fix diff `c953103e4..1858cf224`, and
the whole branch again, `74aeb271c..1858cf224`, against
`docs/superpowers/specs/2026-11-22-store-versioning-design.md`. The census
card is `docs/superpowers/notes/census-proposal-store-versioning.md`,
re-proposed over the fixes. Authorities as in round 1
(`docs/superpowers/reviews/CODEX-REVIEW-BRIEF-store-versioning.md`).

You are an independent reviewer. Read the document, then the code it names,
and check every claim against that code.

## Fixed: do not re-argue

- Paul, 2026-11-22 (#1372): the platform builds opt-in store versioning
  itself, for Slopbox.
- Round 1's fault family "existing history survives suspension and
  restore" is answered by cutting `off` (spec decision 3, stopping rule 2's
  second option). Report only a mechanism that still suspends a bucket or
  still writes a null version over retained history, not the choice to cut.

## Round 2

Earlier rounds: round 1, `docs/superpowers/reviews/CODEX-FINDINGS-store-versioning.md`
(Astra, NOT READY: 3 P1, 3 P2; every census unit approved).

First give one line per P1 and P2 from round 1: resolved, partly, or not.
Carry every unresolved or partly resolved finding forward at its current
severity, then add new findings. The verdict covers everything
outstanding, earlier rounds included.

## What to check

1. Each round 1 fix, against its finding: no off anywhere (doors, walks,
   CLI, docs); restore's Enabled check and `StatVersion` (HEAD status
   mapping, the current lookup, IAM: no action outside the
   `host_store_versioning` grant); the listing's `after`/`next` paging; the
   older-console refusals before provisioning; `--keep-days` validated
   before any request; `nextKeepDays` shared by setter and create; the
   create door's person-only check.
2. Anything the fixes broke elsewhere in the branch (the nine checks of
   round 1's brief still apply to the whole diff).
3. The census: the re-proposed overlay and the record-write layer
   (`internal/provision/store_versioning_census_test.go`, its re-pinned
   `routeDecls` digest). Give a verdict for every unit and envelope on the
   card.
4. Copy, as a second pass over the strings the fixes added or changed
   (house rules: plain short sentences, tell the reader what to do, no em
   or en dashes, refusals lowercase-first with no final period, facts
   unchanged): `versioning.permanent`, `versioning.person_only`,
   `versioning.lifecycle_in_use`, `restore.not_enabled`, `restore.no_version`,
   `restore.failed`, `cli.versioning.bad_keep_days`,
   `cli.versioning.old_console`, `cli.instances.old_console`,
   `cli.versioning.flag_after`, `cli.versions.more`, and the rewritten
   `docs/site/cli.md` sections `#### carlos store versioning`, `versions`
   and `restore`. The first copy pass and what was applied:
   `docs/superpowers/notes/copy-luna-store-versioning.md`. Give a copy
   table (key, keep/change, new text, why) after the code verdict.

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

Then the census verdicts, then the copy table.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
