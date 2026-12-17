# Branch review brief, round 2: ha-pool-apps-domain (#1091)

Read-only: change nothing, write nothing. Round 1 was at cdfd8e73b; its
brief is `REVIEW-BRIEF-CODE-R1.md` (read it for what the branch is for) and
its findings are `ASTRA-CODE-R1.md` and `FABLE-CODE-R1.md` in this folder.
The plan's review history (`docs/superpowers/plans/2026-12-11-ha-pool-apps-domain-1091.md`,
"Branch review round 1") says what was taken and what was not.

Review the fixes:

    git diff cdfd8e73b..HEAD -- internal/

and the whole branch where a fix touches it (`git diff origin/main...HEAD`).

## What to look for

1. Does each round 1 finding now hold fixed, and does its test fail without
   the fix? In particular the Seed change (`internal/hostenv/hostenv.go`,
   `TestSeedEmptyAppsDomainWritesNoParameter`), and the member-unmarked
   route rows (`internal/host/edgesfile.go`, `TestMemberEdgesFileLeavesCustomNamesUnmarked`).
2. Anything the fixes broke or newly expose. The edges-file change is new
   behaviour, not only a test: check every reader of `dns_pointing` for a
   member's file (home map served set, cert warm, console election) and that
   fixed boxes and the hub are unchanged.
3. Census (Astra only): the card at
   `docs/superpowers/notes/census-proposal-ha-pool-apps-domain.md` now has two
   units (`RunWithActivatorReady`, `edgesFileWriteClaims`) and three envelopes.
   Give a verdict for each per the card's Review paragraph.

## Output

Findings as P1 / P2 / P3 with file:line and a concrete failure scenario, then
READY, READY AFTER FIXES or NOT READY. Astra adds a census line per unit and
envelope: APPROVE or REJECT with one sentence.
