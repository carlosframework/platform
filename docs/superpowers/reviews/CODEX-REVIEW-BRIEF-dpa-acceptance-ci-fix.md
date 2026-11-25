# Review brief: DPA acceptance CI fixes (census and chrome), round 1 of 3

Repo carlos/platform, branch `dpa-and-retention`. Under review: the diff
`661e91c3..924f12bf` only (three commits fixing CI). The fixer's report:
`.superpowers/sdd/2026-11-25-dpa-acceptance/ci-fix-report.md` in the worktree.

You are an independent reviewer of census and pinned-bytes changes, which
AGENTS.md says need a reviewer other than the author.

## What to check

1. `internal/provision` record-write census (TestPlan9B8RecordWriteCensus):
   the new `dpaAcceptanceWriteCensusInventory` overlay re-pins `routeDecls`.
   Read the five new routes' handlers (internal/console/oplegal.go,
   dpapane.go, dparecord.go) and confirm they write only console.db legal
   tables (legal_documents, letterhead, dpa_acceptances, the audit table,
   pending_actions via step-up) and nothing the census exists to guard
   (bucket records, registry rows, root-read state). Confirm the overlay is
   additive and weakens no other pin.
2. Claim authority census: the recorded `legalFoldLogo|files[0].Open()` use
   and its reason.
3. Demo-claim page digests retaken in TestDemoClaimFooterAbsentKeepsOldBytes:
   confirm the only byte change is the console CSS this branch added
   (`.agreement`, `.dpa-form`, `.no-print`, `.dpa-record` print rule), not
   template markup.
4. The shared `<header>` is byte-identical to main's.
5. The perfTargets entry for GET /a/{sqid}/settings/dpa follows its
   neighbours.

## Severity and output

P1 blocks merge (unsafe, wrong, or would fail CI); P2 fixed without another
round; P3 follow-up. Cite file:line. End with READY, READY AFTER FIXES or
NOT READY. Do not edit files, spawn reviewers, or run full suites.
