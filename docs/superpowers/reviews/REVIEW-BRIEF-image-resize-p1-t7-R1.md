# Review brief: edge image resize plan 1, Task 7 (the box's own sizes and keys, and authorisation), round 1 of 3

Repo carlos/platform, branch `edge-image-resize-1`, commit 8d5d84693.
Under review: `git diff 8d8670fc9..8d5d84693`. Tasks 1, 2 and 5 are the base it builds on (`internal/imageurl`, `internal/provision/imagekeys.go`, `internal/registry/imagekeys.go`); read them where Task 7 relies on them.
Worktree: `/Users/paulcampbell/.paseo/worktrees/08xifxyk/edge-image-resize`.

Authorities: `docs/superpowers/specs/2026-11-10-edge-image-resize-design.md` revision 5 (§4, §5, §6) and `docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md` (Global Constraints; Task 7 including its "Main since" and "Built" paragraphs, which win over the text below them).

You are an independent reviewer. Read the diff, then the code it names, and check every claim against the code. **Do not build or run tests** (shared machine; CI runs them). Read only; write no file.

## Fixed: do not re-argue

- Paul's rulings R1 to R3: only a box holding the route row resizes; nothing is published in the edges file; every box opens envelopes with its own `CARLOS_SECRETS_KEY`.
- At most two keys per app; signatures are not bound to a hostname and do not expire; spec gap 2 (`h` without `w`).
- **Not built yet, by plan:** the request handler (Task 10), the sweep's call to `retain` (Task 10) and the arming that builds the opener (Task 13). "Nothing calls it" is not a finding; a shape those tasks cannot use safely is.

## What to check

1. **A key is used only for a row that holds its exact envelope (spec §5).** `imageKeyCache.keys` and `imageKeyID`: can any interleaving, owner change, recreated app, retain race or identity collision give a request a key its current row does not hold, or one bound to another app? Is `release.RouteAccount` the owner the console sealed to (`mintImageKey` in `internal/console/apiimages.go`), for every route kind that can carry keys?
2. **Fail closed.** Undecodable column, failed open, mismatched kid, no secrets key, empty app. Caching a failed open for the life of the process: is any real failure transient, so that a good key stays refused until a restart?
3. **`authoriseImage`.** Signature judged alone when present; declared sizes otherwise. Any option set, source or query that passes wrongly.
4. **Secrets in logs.** Nothing logged can hold an opened value or key.
5. **The sizes.** The union over the same builds as the paths, by the same rules (alias, unread build, pooled, opt-outs); no slice shared between the cache, the snapshot and a caller; the manifest cache's other users (`paths`, `cached`, `all`, `prune`) unchanged in behaviour; nothing new in the edges file.
6. **The freshness bound.** A deleted key on a box that cannot read records stops within the hour, through `For`.
7. **Tests verify behaviour.** A test that would pass with a broken implementation is a finding.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks (its fault family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: at least one P1.
