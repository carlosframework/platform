# Review brief: store versioning (spec and branch), round 3 of 3

Repo carlos/platform, branch `store-versioning`, code tip
`1ae9761bb1b721ede7235c9ae371075d6958350d` (this brief is committed after
it and changes no code). Under review: the round 3 fix `8a67586ff..1ae9761bb`,
and the whole branch `74aeb271c..1ae9761bb`, against
`docs/superpowers/specs/2026-11-22-store-versioning-design.md` (§6.6 is new).
Census card: `docs/superpowers/notes/census-proposal-store-versioning.md`,
re-proposed. Authorities as in round 1.

You are an independent reviewer. Read the document, then the code it names,
and check every claim against that code.

## Fixed: do not re-argue

- Paul, 2026-11-22 (#1372): build opt-in store versioning here, for Slopbox.
- Decision 3: there is no `off` (round 1).
- **Paul's ruling on round 2's P1 (2026-11-22, #1380): option 3.** Every
  store version listing goes through one helper that requests and decodes
  URL-encoded keys, with a test that fails on any other call site. Report
  only a mechanism that fails to honour it, not the choice.

## Round 3

Earlier rounds, both in `docs/superpowers/reviews/CODEX-FINDINGS-store-versioning.md`:
round 1 (NOT READY, 3 P1 3 P2, all fixed) and round 2 (NOT READY, 1 P1 held
for Paul, 4 P2 fixed and confirmed). First give one line per round 2 P1 and
P2: resolved, partly, or not. The verdict covers everything outstanding.

## What to check

1. `internal/objstore/versionlist.go` `ListObjectVersionsPage`: every key,
   marker and prefix decoded exactly once, and nothing else; the raw-answer
   fallback; the decode-error path. Does any caller compare or reuse an
   undecoded key? Are inputs (Prefix, KeyMarker) sent correctly?
2. The guard `TestEveryStoreVersionListingUsesTheHelper`: does it actually
   catch every other call shape in the store code, and is its scope right?
3. The fixture tests (`versionlist_test.go`): is the fake S3 faithful enough
   (raw vs encoded answers, paging markers, HEAD, copy, delete) that the
   tests prove the property for listing, restore with a planted key, and
   teardown? Do they pass for the wrong reason anywhere?
4. `EmptyVersions` deleting XML-unsafe keys by URL (`xmlSafeKey`,
   `deleteVersionByURL`): correct, and still inside the IAM grant?
5. Anything this diff breaks elsewhere in the branch.
6. Census verdicts for every unit and envelope the card lists.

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

Findings ranked P1, P2, P3, each with section, problem, evidence
(file:line, verified), failure scenario, fix and fault family. End with
exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

This is round 3, so a NOT READY also says whether the P1s share one cause,
and whether refusing the case up front or cutting the feature would remove
them. Then the census verdicts.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
