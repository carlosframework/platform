# Review brief: edge image resize plan 1, Task 11 (`Carlos-Image` across edges), round 1 of 3

Repo carlos/platform, branch `edge-image-resize-1`. Under review: the commit "edge: only an edge says Carlos-Image (image resize Task 11)" (the sha is in your prompt; `git show <sha>`).
Worktree: `/Users/paulcampbell/.paseo/worktrees/08xifxyk/edge-image-resize`.

Authorities: `docs/superpowers/specs/2026-11-10-edge-image-resize-design.md` revision 5 (§6 "The home's response crosses the backhaul intact", §10, §11) and `docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md` (gap 14, Task 11 including its "Built" list, which wins over the text it names).

You are an independent reviewer. Read the diff, then the code it meets (`assetcatch.go`, `assetadmit.go`, `cookiescope.go`, `pagerecord.go`, `imageserve.go`, and the proxies in `edge.go`), and check every claim against the code. **Do not build or run tests** (shared machine; CI runs them). Read only; write no file.

## Fixed: do not re-argue

- A far edge has no image handler and sends the request to the home (R3).
- A home on a release from before this header passes its app's own value (spec §6).
- `Carlos-Cache` does not cross the backhaul.
- Whether a tunnelled route's response should keep its box's `Carlos-Image` is with Paul; today the hub strips it. Say so if you find the stripping does more harm than losing the header.
- **Not built yet, by plan:** the meters (Task 12), arming on the box (Task 13), the real worker (plan 2).
- `TestPlan14RootReadCensus` and `TestPlan9B8RecordWriteCensus` are red until Task 16.

## What to check

1. **No way for an app's `Carlos-Image` to reach a visitor** through a box on this release: every proxy, the activator, upgrades, 1xx, trailers, stored assets, stored pages, the response cache, demos, replicas, static sites.
2. **The home's own survives** every path from the image handler to a visitor on another edge, for every outcome.
3. **Nothing else changed**: every other vocabulary name is stripped exactly where it was, and what a far edge's fill keeps is unchanged.
4. **Metering:** one delivery is billed once, at the home, as a hop.
5. **Tests verify behaviour.** A test that would pass with a broken implementation, or be flaky under load on a 2-core CI box, is a finding.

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
