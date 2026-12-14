# Review brief: edge image resize plan 1, Task 10 (serving `/.carlos/img/` on a box with the route), round 1 of 3

Repo carlos/platform, branch `edge-image-resize-1`. Under review: the commit "edge: resize images on the box that holds the route (image resize Task 10)" (the sha is in your prompt; `git show <sha>`).
Worktree: `/Users/paulcampbell/.paseo/worktrees/08xifxyk/edge-image-resize`.

Authorities: `docs/superpowers/specs/2026-11-10-edge-image-resize-design.md` revision 5 (§3 to §9, §11) and `docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md` (Global Constraints, spec gaps 1, 8, 9, 11, 12, 13 and 15, the notes for Task 10 under Task 7, Task 9's "Built", Task 10 including its "Built" list, which wins over the text below it).

You are an independent reviewer. Read the diff, then the code it meets (`internal/edge/assetcatch.go`, `assetserve.go`, `assetadmit.go`, `ServeHTTP` in `edge.go`, `guard.go`, `edgerules.go`, `ratelimit.go`, `internal/assetcache`), and check every claim against the code. **Do not build or run tests** (shared machine; CI runs them). Read only; write no file.

## Fixed: do not re-argue

- The order of refusals, the status codes, the plain status text as body, and that a busy edge never serves the source of a resizable image (spec §6).
- The worker protocol and exit proof (Task 8) and the admission (Task 9), reviewed and closed; one arming per process (Paul, 2026-12-14).
- **Not built yet, by plan:** the far edge's side and stripping an app's `Carlos-Image` from proxied answers (Task 11), the meters (Task 12), arming on the box (Task 13), the real worker (plan 2).
- `TestPlan14RootReadCensus` and `TestPlan9B8RecordWriteCensus` are red until Task 16.

## What to check

1. **No gate is bypassed through the source path.** Everything `ServeHTTP` and the asset catch judge by route, host, path, query or header, for a direct request of the source: does the resize of it meet the same? Private paths, reserved headers, the guard, path-routed hosts, gated, imported, disabled and tunnelled routes, held streams, pinned (linked) requests.
2. **Nothing reaches the app but the source fill**, and that fill is the allow-listed one. Nothing is stored or served under another owner or generation than the route's.
3. **The change to `assetcatch.go` is behaviour-preserving for assets**: the generic flight, `runFlightFill` split out of `leadAssetFill`, the joined errors, the prefix exclusion on both catches.
4. **`errAssetUnstorable` is right on every path**, so 422 is never a passing failure and 503 is never a permanent one.
5. **Nothing leaks or hangs:** the slot, the rate-limit slot, the reservation, both flights (a panic included), a reader; the longest a request can take.
6. **The stored variant:** key, headers, lifetime and expiry from the source, `Vary`, the gzip copy never sent to the worker, conditional and range requests, `HEAD`.
7. **Keys:** taken only from the route's row, only for a host the policy answers for, only when a signature is present; what `retainImageKeys` does when the routes cannot be read.
8. **Tests verify behaviour.** A test that would pass with a broken implementation, or be flaky under load on a 2-core CI box, is a finding.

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
