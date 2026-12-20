# Review brief: edge image resize plan 2, the branch and its census, round 1 of 3

Repo carlos/platform, branch `edge-image-resize-2`. Under review: the whole branch, `git diff origin/main...<sha>` (the sha is in your prompt).
Worktree: `/Users/paulcampbell/.paseo/worktrees/08xifxyk/edge-image-resize`.

Authorities: `docs/superpowers/specs/2026-11-10-edge-image-resize-design.md` revision 5, and `docs/superpowers/plans/2026-11-10-edge-image-resize-plan-2-engine.md`: its tasks, each task's "Built" or "Closed" note (which wins over the text it names), and its review log. The approved words are `docs/superpowers/plans/2026-11-10-edge-image-resize-copy.md`.

You are an independent reviewer. Read the diff, then the code it meets, and check every claim against the code. **Do not build or run tests** (shared machine; CI runs them). Read only; write no file.

## What this branch does

Plan 1 (on main) built the edge's side of image resizing against a stub helper. This branch builds the helper and puts it on boxes:

- `image-helper/`: a Rust program, `carlos-image`, that reads one job from stdin (canonical options, a format class, the source bytes) and writes one reply (`resized` with the output and the engine's name, `passthrough`, `too-large` or `invalid`). It decodes JPEG, PNG and WebP, converts to sRGB, resizes, applies orientation, and encodes AVIF, WebP, JPEG or PNG with no metadata. `image-helper/build.sh` builds it, static, in a container pinned by digest, for linux arm64 and amd64; `cmd/runsc-assets` puts the two files and their sums in a release.
- `internal/imagehelper`: the pin (sha256 a platform, empty until rollout step R0), the asset names and bucket keys, and Go tests that run the real program over a corpus (`internal/imagehelper/corpus`) when `CARLOS_IMAGE_HELPER` names a build.
- `carlos system image-ensure` and `carlos-image-ensure.service`: a root oneshot, wanted by the edge, that on a box whose host.env asks fetches the pinned file from the deployment bucket, checks its sha256, installs it and starts `carlos-image.socket`; on every other box it stops the socket and removes the file. `carlos-image@.service` is one sandboxed worker per connection.
- The agent arms the edge only when the helper answers with the pinned engine, and keeps asking. The edge stores a picture only from the engine it armed on.
- The console mirrors a release's helper into the bucket (`internal/console/imagehelpermirror.go`).
- A docs page, "Resizing images" (`docs/site/images.md`), with signing recipes in Go and JavaScript that a test runs against the signer's vectors.

## Reviewed already, task by task

Tasks 3 and 4 (the helper's process, wire and transform) had three rounds; Task 6 (delivery, units, arming) had three. Their findings and dispositions are in the plan's review log. Look at them again only where they meet something built later, and for the one focus item below. Not reviewed before: Task 2 (the corpus), Task 5 (the pin, the release cut, the console mirror), Task 7 (the end-to-end tests with the real helper), Task 8 (the docs page and its recipe tests), Task 9 (the census) and the merge of main.

## Focus item (Paul, 2026-12-18)

Tasks 3 and 4 closed without a fourth round on this condition: **a damaged JPEG must be `invalid`, never resized whole.** Check `jpeg_complete`'s scan walk in `image-helper/src/` (every component is scanned; in a progressive file every coefficient, the DC ones to full precision) and the corpus rows `truncated-scan.jpg`, `early-end.jpg`, `early-second-scan.jpg`, `no-colour-scans.jpg`, `progressive-no-colour-detail.jpg` and `scans-apart.jpg`, and whether a damaged file the corpus does not have would get past it.

## Fixed: do not re-argue

- The Rust helper, fetched by digest as an optional part of a deployment (Paul, 2026-12-14).
- A stored picture was made by the engine its key names, enforced at the store: every resized reply names its engine, and any other engine's is `busy` (Paul, 2026-12-18).
- Flat tenants can reach the helper's socket as they can reach every co-resident tenant's files; that is #370, not this branch.
- Whether AVIF is on, and the spec's latency and p99 bars, are measured on the first armed dev box (rollout R4).
- The pin is empty until R0, so nothing arms until a helper is published.

## What to check

1. **An unasked box is as it was.** With `CARLOS_IMAGE_RESIZE` unset, nothing is fetched, nothing listens, no file is left, and the edge, agent and units behave as on main. A group box changes nothing outside a maintenance permit.
2. **Root.** image-ensure never runs the helper, never writes outside `/var/lib/carlos-image`, never installs bytes that fail the pin, and never follows a link or reuses a file it does not own alone. An update, rollback or host.env change during a run cannot leave the box serving a helper its agent did not arm on.
3. **The worker's sandbox.** No network, no writable path, its limits as the spec says, killed whole at its run limit.
4. **The helper's output.** Every `resized` reply is metadata-free, upright, the right size, the right colour, and deterministic; a hostile file ends at the memory cap or as `invalid`, never as a resized picture of the wrong thing.
5. **The release cut and the mirror (Task 5).** What a box fetches is what the release signed, under the key the pin names; the console never mirrors bytes that do not match the release's signed sums.
6. **The docs page (Task 8).** Each statement is true of the code. The recipes are what the test runs, and the words are the approved rows.
7. **The merge of main.** Nothing main gained since plan 1 merged needs an image rule and lacks one.
8. **Tests verify behaviour.** A test that would pass with a broken implementation, or be flaky under load on a 2-core CI box, is a finding.

## The census (Astra only)

`docs/superpowers/notes/census-proposal-edge-image-resize-2.md` is the card, from the claims in `census-claims-edge-image-resize-2.tsv`. Give a verdict, APPROVE or REJECT with a reason, for **every** unit and **every** re-pinned envelope on it: compare the claim and the recorded disposition with the diff, and for an envelope read every changed function in the package and what it reaches. Reject a claim that leaves out a read. Check the record-write layer, `internal/provision/edge_image_resize_2_census_test.go`, the same way.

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
