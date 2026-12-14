# Review brief: edge image resize plan 1, the branch and its census, round 1 of 3

Repo carlos/platform, branch `edge-image-resize-1`. Under review: the whole branch, `git diff origin/main...<sha>` (the sha is in your prompt).
Worktree: `/Users/paulcampbell/.paseo/worktrees/08xifxyk/edge-image-resize`.

Authorities: `docs/superpowers/specs/2026-11-10-edge-image-resize-design.md` revision 5, and `docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md`: its spec gaps, its tasks and each task's "Built" list, which wins over the text it names. The approved words are `docs/superpowers/plans/2026-11-10-edge-image-resize-copy.md`.

You are an independent reviewer. Read the diff, then the code it meets, and check every claim against the code. **Do not build or run tests** (shared machine; CI runs them). Read only; write no file.

## What this branch does

On a box that asks (`CARLOS_IMAGE_RESIZE=1`, with the asset cache), the edge answers `/.carlos/img/<options>/<path>` itself: it takes the source from its asset cache or fills it once, has a helper process on a unix socket resize it, and stores the result. A page may ask for the sizes a release declares, or for any size with a URL signed by the app's image key. The console mints, rotates and deletes the keys and puts them, sealed, on the instance records. The helper itself and its units are plan 2, so nothing arms until plan 2 lands.

## Reviewed already, task by task

Tasks 2, 6, 7, 8, 9, 10 and 11 each had their own rounds (`REVIEW-FINDINGS-image-resize-p1-t*`). Look at them again only where they meet something built later. Not reviewed before: Task 12 (meters), Task 13 (arming on the box), Task 14 (console status, the `carlos images` commands, docs), Task 15 (acceptance tests) the `Carlos-Image` rule at the hub's tunnels (`boxResponseModifier`), and the merges of main.

## Fixed: do not re-argue

- A far edge has no image handler and sends the request to the home (R3).
- One image admission per edge process, never stopped or replaced. A changed setting takes a restart (Paul, 2026-12-14).
- One judge of a worker's exit; "not sure" drains (Paul, 2026-12-14).
- Consoles with host claims on are left out of v1, and refuse with IMG-41 (Paul, 2026-12-14).
- The hub passes on a fleet's or a link's box's `Carlos-Image` for an image path, and strips a `-tunnel` client's (Paul, 2026-12-14). A linked home does not resize in v1.
- The spec's 10% p99 bound is measured on a real box in plan 2.
- The items in `FOLLOWUPS-image-resize-p1.md`.

## What to check

1. **An unarmed box is as it was.** With `CARLOS_IMAGE_RESIZE` unset, no request, route row, record, manifest, meter or reload behaves differently, except as the plan says.
2. **Keys.** No key value or opened secret reaches a log, an error, a reply, the edges file or another app. A record only ever holds its app's current key state; a retired key stops working at the next converge. A box or console of the release before this one, in either direction, does no harm to a record or row with keys.
3. **The gates.** A resize URL meets every gate the same request for its source would meet: private paths, guard, rate limit, password, plan, import, hold, request protection.
4. **Arming (Task 13).** It never delays or fails the bind or a handoff between agents, and a missing, slow or wrong helper leaves the box serving as an unarmed one.
5. **Meters (Task 12).** A job is counted once, to the right app, and priced nowhere.
6. **The CLI (Task 14).** Each command says only what is true of what it did, including a partial change and an older console. Secrets are never printed. The words are the approved ones.
7. **The merge of main.** Nothing main gained since the branch began needed an image rule and lacks one (routes, record writers, deletions, replicas, demos, moves, imports).
8. **Tests verify behaviour.** A test that would pass with a broken implementation, or be flaky under load on a 2-core CI box, is a finding.

## The census (Astra only)

`docs/superpowers/notes/census-proposal-edge-image-resize-1.md` is the card, from the claims in `census-claims-edge-image-resize-1.tsv`. Give a verdict, APPROVE or REJECT with a reason, for **every** unit and **every** re-pinned envelope on it: compare the claim and the recorded disposition with the diff, and for an envelope read every changed function in the package and what it reaches. Reject a claim that leaves out a read. Check the record-write layer, `internal/provision/edge_image_resize_1_census_test.go`, the same way.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks (its fault family). Then the census verdicts, if you were asked for them. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: at least one P1.
