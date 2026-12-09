# Review brief: log chunks cut at hour turns, stored once (#1830 B1), round 2 of 3

Repo carlos/platform, branch `feat/logship-hour-cut`, commit
e068cee2eb26da64cfa23224e5d95804b5f0c7ba.
Under review: the diff `6efbcfc65..e068cee2e` (round 1 fixes `856f06adc..e068cee2e`). Spec:
`docs/superpowers/specs/2026-12-09-logship-hour-cut-design.md`.
Authorities: AGENTS.md; `docs/superpowers/specs/2026-09-07-errors-and-analytics-design.md`
(chunk key shape). Paul's ruling on #1830 ("B1"): land the hour cut on its
own, with the double-store fix after an upload conflict, before the
summaries.

You are an independent reviewer. Read the spec, then the diff
(`internal/host/logship.go` and its tests), then the code it relies on
(`internal/applog/chunk.go` EncodeChunks and ChunkKey, `internal/host`
logRetention and the prune ledger, `internal/release/store.go` S3 Put and
conditional writes, the store door's write path for fleet boxes).

## What to check

1. I1: every chunk this shipper writes holds records of one UTC hour, its
   directory's, including batches held across failed flushes and frozen
   chunks.
2. Store once: a chunk whose PUT may have landed is never re-encoded with
   other records under a new key; records are never dropped without
   evidence a copy was delivered; a frozen chunk cannot block the app's
   shipping forever; the pending cap and memory stay bounded.
3. Readers and retention: nothing that parses chunk keys or sizes breaks
   (ChunkKeySize, the prune ledger's byte cap, ReadChunks).
4. The record-write census re-pin of `shipChunk` and the root-read card.
5. Tests prove the claims and fail on the old code.

## Census (Astra only)

Card `docs/superpowers/notes/census-proposal-logship-hour-cut.md` (the
`internal/host` envelope re-pinned; record-write layer
`logshipHourCutWriteCensusInventory`). Give APPROVE or REJECT with the
lines read, per AGENTS.md "The census: the reviewer decides".

## Round 2

Round 1: `docs/superpowers/reviews/REVIEW-logship-hour-cut-R1-astra.md`
(Astra: 3 P1, 1 P2) and Fable (READY AFTER FIXES: P2-1 a full frozen head
dropped every fresh record; P2-2 a collision in a closed hour livelocked;
P3s on tests using frozen == nil and the freeze comment). First give one
line per round 1 P1 and P2: resolved, partly, or not. Astra: census
verdicts again (both entries moved).

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list.

## Output

Findings ranked P1, P2, P3 with evidence (file:line), failure scenario,
fix and fault family; Astra: the census verdicts. End with exactly one
verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
