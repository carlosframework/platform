# Review brief: edge image resize plan 2, the branch and its census, round 2 of 3

Repo carlos/platform, branch `edge-image-resize-2`. Under review: the whole branch, `git diff origin/main...<sha>` (the sha is in your prompt), and above all what changed since round 1's tip `b60de274b`: `git diff b60de274b <sha>`. That range also holds a merge of main (#1985, #2010); read past it.
Worktree: `/Users/paulcampbell/github.com/carlosframework/platform-edge-image-resize-2`.

Authorities: `docs/superpowers/specs/2026-11-10-edge-image-resize-design.md` revision 5, and `docs/superpowers/plans/2026-11-10-edge-image-resize-plan-2-engine.md`: its tasks, each task's "Built" or "Closed" note (which wins over the text it names), and its review log. The approved words are `docs/superpowers/plans/2026-11-10-edge-image-resize-copy.md`.

You are an independent reviewer. Read the diff, then the code it meets, and check every claim against the code. **Do not build or run tests** (shared machine; CI runs them). Read only; write no file.

## What this branch does

Round 1's brief, `REVIEW-BRIEF-image-resize-p2-branch-R1.md`, describes the branch, what was reviewed task by task, and the "fixed: do not re-argue" list. All of it still holds.

## Round 1

Findings: `REVIEW-FINDINGS-image-resize-p2-branch-astra-R1.md` and `REVIEW-FINDINGS-image-resize-p2-branch-fable-R1.md`. Their dispositions are in the plan's review log, "Task 9: the branch". One half of one finding is declined there with a reason (Astra P2-4, decoding WebP and AVIF output in tests). Judge the reason; do not raise it again unless it is wrong.

Check each fix against its finding:

1. **Arithmetic and lossless JPEGs** (Astra P1-1, Fable P2-1): `jpeg_complete` in `image-helper/src/decode.rs` takes only frames 0xc0 to 0xc2. The corpus gains `arithmetic.jpg`, `arithmetic-refinement-lost.jpg`, `dc-refined.jpg`, `dc-refinement-lost.jpg` and `dc-unrefined.jpg` (`internal/imagehelper/corpus/gen/`). Is there still a damaged JPEG libjpeg-turbo would decode whole and silently?
2. **The socket's directory** (Astra P1-2): `/run/carlos-image`, made by tmpfiles (`internal/host/bootstrap.go`), named in the socket unit and `imagearm.go`, and hidden from every unit that hides the pusher's directory. Can the agent or a tenant still influence the path root binds and chowns? Does every unit that must not see it hide it, and can the agent still reach it?
3. **The engine against the pin** (Astra P2-2): `internal/imagehelper/imagehelpertest/pin.go`, used by the contract test and the two-edge acceptance.
4. **The corpus whole** (Astra P2-3), **determinism** (P2-4), **stderr** (P2-5), **the stale `.next`** (P2-6, Fable P3-1), **the colour fallback** (Fable P3-3).
5. **Signing over the decoded path** (Astra P2-8): the new vector in `internal/imageurl/testdata/sign-vectors.json`, `TestImageSignedOverTheDecodedPath`, and the recipes on `docs/site/images.md`, which escape the path as Go's `url.URL.EscapedPath` does. Does the JavaScript recipe give the same bytes as Go for every path the edge accepts?
6. **The docs words** (Astra P2-7, P2-8, P2-9): IMG-29, IMG-30, IMG-34, IMG-38 and IMG-39 were rewritten and approved again. Is each statement true of the code?

Then the round-1 checklist again, for anything the fixes or the merge touched: an unasked box is as it was; root never runs the helper, writes outside its directory, installs unpinned bytes or follows a link; the worker's sandbox; the helper's output; tests that would pass with a broken implementation, or flake under load on a 2-core CI box.

## The census (Astra only)

The claims are rewritten (`docs/superpowers/notes/census-claims-edge-image-resize-2.tsv`), the overlay regenerated on main's #1985 and #2010 and sealed after #2010's entry, and the card is `census-proposal-edge-image-resize-2.md`. New units since round 1: `const tmpfilesConf`, `const claimBoundTemplate`, `demo.conf` and the eleven unit files that now hide `/run/carlos-image`. The record-write layer (`internal/provision/edge_image_resize_2_census_test.go`) sits on `hostRetireFenceWriteCensusInventory` and re-pins `tmpfilesConf` and `claimBoundTemplate`. Give a verdict, APPROVE or REJECT with a reason, for **every** unit and **every** re-pinned envelope on the card, as in round 1.

## Severity and stopping

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open. Say when a finding is in the same fault family as one from round 1: two rounds running in one family go to Paul.

## Output

Findings ranked P1, P2, P3. Each gives the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and its fault family. Then, for each round-1 finding, RESOLVED, PARTLY or NOT. Then the census verdicts, if you were asked for them. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: at least one P1.
