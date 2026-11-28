# Review brief: census for branch s3-polling-3, round 1 of 3

Repo carlos/platform, branch `s3-polling-3`, commit aa72352a0f9807ea6b79c7df4befc605d31ab5bd.
Under review: the census card `docs/superpowers/notes/census-proposal-s3-polling-3.md`, its overlay `testdata/plan14-root-reads-s3-polling-3.tsv`, the record-write census re-pins, and the diff `36e9007a54b5a69e9f27ce22ee35634f8b1d4eea..aa72352a0f9807ea6b79c7df4befc605d31ab5bd` (package: /home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/.superpowers/sdd/2026-11-27-s3-polling-3/review-36e9007a..aa72352a.diff).
Authorities: AGENTS.md "The census: the reviewer decides" and "Stopping rules" (on main).

You are the independent census reviewer (AGENTS.md: a model from the other family than the author; the author is Claude). Give a verdict for every unit and envelope on the card, citing the lines you read. Reject, as a finding, if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment root relies on; if a new disposition is wrong for the unit's reads; if a removed or left unit moved rather than went; or if the diff cannot settle any of these. Otherwise approve.

## What to check

1. The S3 request meter (internal/s3meter, wired into internal/s3compat Options, internal/lease, third_party/litestream ClientOptions and every NewFromConfig client): it must only count, never change a request, and add no read.
2. release changes (RequestCounter on DirStore, RetryBackoff, BumpChangeIndexScope) and internal/host changes (startLogLoops): no new read or write reachable by root from tenant-controlled input.
3. The record-write census re-pins for the relay units (relayAcquire, relayPublishOnce/If, placeAppTarget, relayRotate, registerFleetSecretsKey, claimAppWith): each write's condition and key unchanged or correctly re-described.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review (the census still checks the fix).
- **P3**: clarity or polish.

## Output

A verdict line per unit and envelope (approve / reject with reason and file:line), then findings ranked P1-P3, then exactly one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
