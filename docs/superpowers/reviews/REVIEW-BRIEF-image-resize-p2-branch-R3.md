# Review brief: edge image resize plan 2, the branch and its census, round 3 of 3 (the last)

Repo carlos/platform, branch `edge-image-resize-2`. Under review: the whole branch, `git diff origin/main...<sha>` (the sha is in your prompt), and above all what changed since round 2's tip `c871451e8`: `git diff c871451e8 <sha>`. That range holds a merge of main; read past it.
Worktree: `/Users/paulcampbell/github.com/carlosframework/platform-edge-image-resize-2`.

Authorities: the spec (`docs/superpowers/specs/2026-11-10-edge-image-resize-design.md` revision 5), the plan (`docs/superpowers/plans/2026-11-10-edge-image-resize-plan-2-engine.md`) with its review log, and the approved words (`docs/superpowers/plans/2026-11-10-edge-image-resize-copy.md`).

You are an independent reviewer. Read the diff and the code it meets, and check every claim against the code. **Do not build or run tests** (shared machine). Read only; write no file.

Round 1's brief (`REVIEW-BRIEF-image-resize-p2-branch-R1.md`) describes the branch and the "fixed: do not re-argue" list; it still holds. Round 2's findings are `REVIEW-FINDINGS-image-resize-p2-branch-astra-R2.md` and `REVIEW-FINDINGS-image-resize-p2-branch-fable-R2.md`; their dispositions are in the plan's review log, "Task 9: the branch", round 2.

## Paul's rulings for this round (2026-12-19)

- **The JPEG progression is checked** (Astra R2 P1-1). `jpeg_complete` in `image-helper/src/decode.rs` keeps the bit each coefficient is at: a first scan (Ah 0) may send only what was never sent; a refinement must move a coefficient from Ah to Ah-1, Al = Ah-1. New fixtures: `dc-sent-twice.jpg`, `ac-sent-twice.jpg` (invalid) and `ac-refined.jpg` (resized). Is the check what libjpeg-turbo 3.1 enforces or stricter, never looser? Does any valid progression a real encoder writes (libjpeg's default progressive script, mozjpeg's) now fail? Is there still a sequence libjpeg decodes silently to a picture other than the file's?
- **The arithmetic fixtures are proven** (Fable R2 P2-1). Run once with the frame check removed: `arithmetic.jpg` answered resized; `arithmetic-refinement-lost.jpg` did not and is replaced by `arithmetic-cut-short.jpg`, from a real arithmetic-coded file embedded in the generator (`internal/imagehelper/corpus/gen/arithmetic-source.jpg`). The review log records the runs.

## The rest of round 2's fixes

The pin check where a platform has a published helper (`imagehelpertest/pin.go`, `CARLOS_IMAGE_HELPER_DEV`); the census naming the three stores a fetch may read; image-ensure reaping abandoned `safefile` stages (`imageensure.go`, `TestImageEnsureReapsAnAbandonedFetch`); the corpus integrity checks (`corpus/gen/main_test.go`: `ownEncoded`, `jpegShape`, `TestCommittedCutsAreHalfAScan`); `DirectoryMode=0750` on the socket; the new signing vector; copy round 3 (IMG-30, IMG-38, IMG-39). Check each against its finding.

## The census (Astra only)

Claims rewritten (`docs/superpowers/notes/census-claims-edge-image-resize-2.tsv`), the overlay regenerated and sealed after main's `import-config-env` entry, card `census-proposal-edge-image-resize-2.md`, the record-write layer on `importConfigEnvWriteCensusInventory`. A verdict, APPROVE or REJECT with a reason, for **every** unit and **every** re-pinned envelope on the card, as before. The installer now also lists a directory (`safefile.ReapStages`).

## Severity and stopping

This is the last round. P1 blocks merge and goes to Paul; P2s are fixed without another review; P3s go on the follow-up list. A P1 states its failure scenario and evidence (file:line). Say when a finding is in the same fault family as round 1 or 2.

## Output

Findings ranked P1, P2, P3, each with the problem, the evidence (file:line, verified), the failure scenario, a fix and its fault family. Then RESOLVED, PARTLY or NOT for each round-2 finding. Then the census verdicts, if asked. End with exactly one verdict: **READY**, **READY AFTER FIXES** or **NOT READY**.
