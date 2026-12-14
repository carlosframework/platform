# Review brief: edge image resize plan 1, the branch, round 2 of 3

Repo carlos/platform, branch `edge-image-resize-1`. Under review: what changed since round 1, `git diff b692ea02c...<sha>` (the sha is in your prompt). Read outside it only to check a finding or a disposition.
Worktree: `/Users/paulcampbell/.paseo/worktrees/08xifxyk/edge-image-resize`.

Round 1's brief (`REVIEW-BRIEF-image-resize-p1-branch-R1.md`) still holds for the authorities, the fixed decisions, the severities and the output, with one correction below. Read only: do not build, test or edit.

## Round 1

Findings: `REVIEW-FINDINGS-image-resize-p1-branch-astra-R1.md` (yours) and `REVIEW-FINDINGS-image-resize-p1-branch-fable-R1.md`. Dispositions: "Branch review" at the end of `docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md`.

**Correction.** Round 1's check 2 said a console of the release before this one, in either direction, does no harm to a record with keys. The spec does not say that: its mixed-fleet promise (§6, and the rollout section) is about edges. The authority is the spec and the plan, not that sentence.

## What to check

1. **P1-1, declined as a code change.** Your facts are accepted. Is the reason sound: it is how every `Record` field behaves, no edit here reaches a console already running, it fails closed and is repaired by a ship or `carlos images key`, and the rollout (plan 2, R2 and R6) mints no key until every console runs the release? If you still hold it a P1, name the spec or plan sentence it breaks, or a case where it fails open or cannot be repaired.
2. **The fixes** for your P2-1 to P2-3 and Fable's P2-1 to P2-3: each closes its finding, adds no new fault, and has a test that fails without it. P2-1 drops the last owner's jobs of that hour instead of keeping them per owner; the meter is charged nowhere.
3. **The census.** The units are the ones you approved. Their text hashes moved with these edits, and two claims were reworded: `runAgent` (it passes the agent's context too) and `armEdgeImageResize` (it dials through `unixdial.Checked`). `TestGroupNameClassCensus`'s hash for `Edge.Reload` was renewed for round 1's tunnel rule, which names no host. Confirm, or reject with a reason, the census as it now stands: `docs/superpowers/notes/census-proposal-edge-image-resize-1.md`.

Findings outside these three belong here only if they are a P1.
