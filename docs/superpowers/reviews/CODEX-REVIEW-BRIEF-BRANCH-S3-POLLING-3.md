# Review brief: branch s3-polling-3 (S3 polling part 3), round 1 of 3

Repo carlos/platform, branch `s3-polling-3`, commit aa72352a0f9807ea6b79c7df4befc605d31ab5bd.
Under review: the diff `36e9007a54b5a69e9f27ce22ee35634f8b1d4eea..aa72352a0f9807ea6b79c7df4befc605d31ab5bd` (one-file package with commit list, stat and full diff: /home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/.superpowers/sdd/2026-11-27-s3-polling-3/review-36e9007a..aa72352a.diff).
Authorities: `docs/superpowers/specs/2026-11-27-s3-polling-3-design.md` rev 5 and `docs/superpowers/plans/2026-11-27-s3-polling-3.md` rev 3, both on this branch and approved by Paul 2026-11-27 (they merge with it). The SDD ledger with per-task rulings and deferred minors: `.superpowers/sdd/2026-11-27-s3-polling-3/progress.md` (lines starting "Ruling:" and "minor (deferred)"); per-task reviews are task-N-review*.md beside it.

You are an independent reviewer of the whole branch. Every task passed its own review; look for what only the whole shows.

## Fixed: do not re-argue

- Paul's rulings: S1 (slot cache) cut to part 4; S2 ports only part 2's relay change. Spec §7.
- Ledger rulings, unless you find a concrete failure they cause.

## What to check

1. Spec anti-goals across the branch: A1 (no change to how a lifetime is judged or when a slot is read), A3 (metrics freshness equal to today), A4 (a relay change a box needs publishes no later than today, including changes outside apps/ scopes, across console processes, and under partial failures).
2. The relay gate end to end: pre-pass generation acknowledgement, lease regain, disarmed/unreadable/backstop paths, the relay-inputs signal and the control/relay-inputs scope bump; interactions with the record view and ChangeWatch built once in cmd/console.
3. The meter: per-attempt counting, no behaviour change to any client (Hetzner quirk, Litestream), the hourly line in agent and console, and that the witness counts match what production would send (bucket-shaped path).
4. The metrics ETag cache: concurrency with the existing sweep coordination, memory held between sweeps, fallback without ETagLister.
5. Triage the ledger's deferred minors: which must be fixed before merge.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish; follow-up list.

A P1 states its failure scenario and evidence (file:line).

## Output

Findings ranked P1, P2, P3 (task, problem, evidence, failure scenario, fix, fault family), the deferred-minor triage, then exactly one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
