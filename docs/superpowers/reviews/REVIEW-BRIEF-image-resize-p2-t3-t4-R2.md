# Review brief: edge image resizing plan 2, Tasks 3 and 4 (the image helper), round 2 of 3

Repo carlos/platform, branch `edge-image-resize-2`. Under review: `image-helper/`
(the whole crate), `internal/imagehelper/*_test.go` and
`internal/imagehelper/corpus/gen`.

Authorities: `docs/superpowers/specs/2026-11-10-edge-image-resize-design.md`
§7, §8 and §12; plan 2's Global Constraints, Review Focus and Tasks 3 and 4
(`docs/superpowers/plans/2026-11-10-edge-image-resize-plan-2-engine.md`); and,
for the wire, the package `internal/imagewire` with its callers in
`internal/edge`, which are merged on main. The plan's text for Tasks 2 to 7 was
rewritten on this branch after the owner's ruling below.

You are an independent reviewer. Read the documents, then the code, and check
every claim against the code. The crates' sources are in
`/tmp/imgovl/crates`; say so where a finding
rests on a library's behaviour that you could not read.

## Fixed: do not re-argue

- The helper is a separate, optional Rust program, not part of `carlos`
  (Paul, 2026-12-14: "Let's do the rust helper. Not all CARLOS deployments
  will need or want this.").
- CI has no Rust and no Docker. The published file is pinned by sha256 and
  tested in CI once there is one (Task 5).
- AVIF stays offered until the timings of rollout step R4.
- Delivery, the units and arming are Task 6 and not here yet.

## What to check

1. **The wire.** The helper against `internal/imagewire` and the edge's use of
   it: framing, statuses, the engine string, a request refused with its body
   unread, nothing after the reply, the exit. Can the edge wait on a helper
   that has stopped, or take a half-written reply for a whole one?
2. **Leaving with the edge.** The reading thread: can it end a job that should
   finish, or fail to end one that should stop? Both ends are one Unix socket
   in production and two pipes in the tests; look for a difference that
   matters.
3. **Bombs.** Can any source make it decode before the size is judged, or hold
   much more than 512 MiB, or run far past 10 s, inside the limits of 32 MiB,
   40 megapixels and 16384 a side? Consider compressed metadata and colour
   profiles as well as pixels.
4. **Metadata and colour.** Anything of the source's metadata in an output; a
   profile applied wrongly, twice or not at all; the CMYK and YCCK paths.
5. **Geometry.** `target()` and the crop, for rotated sources and for one
   pixel sides; never upscaled; 4096.
6. **What is accepted.** A damaged source answered `resized` with a spoiled
   picture is cached for a long time: look for one the strict readers pass.
7. **The tests.** Does each prove what its name says, and would it fail
   without the behaviour?
8. **The build.** `build.sh`: what is not pinned, and whether that matters,
   as the result itself is pinned.

## Round 2

Round 1: `docs/superpowers/reviews/REVIEW-FINDINGS-image-resize-p2-t3-t4-astra-R1.md`,
with its dispositions in plan 2's review log ("Tasks 3 and 4"). First give one
line per P1 and P2 from it: resolved, partly, or not. Carry every one that is
not resolved forward at its current severity, then add new findings. The
change since round 1 is `git diff 5e84e190d..HEAD -- image-helper internal/imagehelper`.
Two decisions there deserve a look: JPEGs are now read by libjpeg-turbo, with
every warning a refusal (`decode.rs`), and colour handling moved to
`colour.rs`. The sources of the two new crates are
`/tmp/imgovl/crates/tj151` and `/tmp/imgovl/crates/dl-turbojpeg-sys`, and of
the `moxcms` in the lock file `/tmp/imgovl/crates/m92`.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a
P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the place, the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the invariant
or trust boundary it breaks (its fault family). End with exactly one verdict:
**READY** (no P1, no P2), **READY AFTER FIXES** (no P1) or **NOT READY**.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your
own. Do not build or run tests.
