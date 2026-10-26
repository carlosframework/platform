# Review brief: nearest-region never-reuse, Task 10 (accounts migrate resurrection cut, and the CLI floor), round 1 of 3

Repo carlos/platform, branch `nearest-region-b`, at the commit named in your prompt (the brief's own commit; review the code there).
Authorities, on main: the spec `docs/superpowers/specs/2026-10-26-nearest-region-without-claims-design.md`
(rev 5), the plan `docs/superpowers/plans/2026-10-26-nearest-region-never-reuse.md`, the approved copy
`docs/superpowers/notes/copy/nearest-region-never-reuse.md`; on this branch, the approved
`docs/superpowers/notes/copy/nearest-region-never-reuse-b.md`.

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code.

Under review: Task 10 in commit `e457d865`: `accounts_hostsused.go` (`readMigrationHistory`, `buildMeetsFloor`,
`migrationRecordHost`, `beforeRecord`), the two call sites in `accounts.go` (`runAccountsMigrate`), and the new
tests in `accounts_record_sequence_test.go`. Spec §2 (the migrate row) and §4 (the floor), plan Task 10.

## Fixed: do not re-argue

- Paul's rulings in the spec: after activation `carlos accounts migrate` refuses to create a data-kind record
  at an absent destination (S6); an identical present destination and unrelated objects still migrate; the
  verb keeps its sources, so a re-run would otherwise resurrect a record; the floor covers the console and
  this verb, and from this release the CLI reads `@floor` and refuses below it (B10).
- Design choices, with reasons: the S6 check applies in every mode but `incomplete` (activating and
  invalidated included: the verb is not admitted into the window's drain). A different present destination
  is left to the verb's existing "different content" refusal. A build meets the floor when both are release
  tags and it is not older, or when it is the floor's own commit; a dev build or bare commit refuses.
- The roll-script floor (Task 12) lives in another repo.
- Census: approved once for the branch; do not report it.

## What to check

1. The floor is checked before any write, including in `--dry-run` paths that could write, and its version
   comparison is right for release tags (`release.ParseSemVer` via `newerVersion`).
2. Before the window, a data-kind record's copy marks its hostname first (create-only; an existing mark
   passes); exempt kinds and other objects do not mark; a sidecar uses the host in its body.
3. From the window on, no data-kind record (instance or sidecar) is created at an absent destination; the
   copy of a present one is unchanged. Is there any other path in the verb that writes a record (the pointer
   converge branch, the legacy-source path, the registry rewrite) that could create a data-kind record?
4. The tests would fail without the implementation, and exercise the verb's record step as `runAccountsMigrate`
   does.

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
