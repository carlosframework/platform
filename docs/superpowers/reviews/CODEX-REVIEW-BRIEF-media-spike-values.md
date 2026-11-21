# Review brief: branch `media-spike-values` (the media spike's values and above-1080p minutes), round 1 of 3

Repo carlos/platform, branch `media-spike-values`, commit named in the reviewer's prompt.
Under review: the diff `origin/main..media-spike-values` (base bddf7b1e).
Authorities: `docs/superpowers/specs/2026-11-16-video-conversion-design.md` (rev 8, merged; §5 to §7 and §11), and its new amendment A7 on this branch, which is the change under review. Plans `docs/superpowers/plans/2026-11-16-media-conversion-plan-2-console.md` and `-plan-3-engine.md` (merged). The measurements come from the spike report, `docs/superpowers/reviews/2026-11-16-media-conversion-spike.md` on branch `media-spike-report` (commit 8387e4be, being merged; a report of measurements, not a design): read it with `git show 8387e4be:docs/superpowers/reviews/2026-11-16-media-conversion-spike.md`, its "Values for plans 2 and 3" table and "Spec amendments". Do not review against any other unmerged branch.

You are an independent reviewer. Read A7, then the code, and check every claim against the code. This change touches billing: the allowance's charge, reservation and refusal.

## Fixed: do not re-argue

- Paul's ruling, 2026-11-20 (spec §11 A7): option A, a minute of video above 1080p counts twice. Weights: video up to 1080p 1, above 1080p 2, audio 0.1. Report only mechanisms that fail to honour it.
- The spike's values: x264 `medium`; HDR video up to 1080p at most 75 minutes; SDR up to 1080p 2 hours; above 1080p 30 minutes; the short video class takes nothing above 1080p.
- Reserving a long video at weight 2 before the probe (nothing is known of the picture yet). The consequence, half the grant near twice the limit, is accepted in A7.
- A row that settles with no source facts read (no result, retired before its result was read, `engine_lost`) is charged at weight 1. A tenant who compromises its own codec can under-report its picture, as A2 already accepts for duration.
- Out of scope, known and pre-existing: ECS's `stoppedAt` lands 23 to 35 s after the last container dies, so `charged_ms` can pass a row's full bound by that much (A7 "Still open"). Do not raise it against this branch unless the weight makes it worse.
- The fMP4 fixtures stay as the spike encoded them at `veryfast`; `TestMuxerArgsMatchTheFixtures` accepts that one recorded difference (`fixturePreset`). Check the exception is as narrow as it claims, not whether a re-encode would be nicer.

## What to check

1. **Charge never passes reservation (the money invariant).** `media.ReserveWeightTenths`, `media.ChargeWeightTenths` (`internal/media/media.go`), `chargeWeight` and every charged settlement in `internal/mediajobs/track.go` (`commitDone` and its retired fallback, `failStop`, `lostAfterRetention`), `usageSQL`, `chargeWeightSQL` and `reserveWeightSQL` (`internal/mediajobs/metering.go`), and `fit` (`internal/mediajobs/dispatch.go`). Can any path settle a row at a weight above the weight it was reserved at, or reserve less than the most the row can be charged? Is `weight_tenths` written in the same transaction as the charge (I2), and never on a row it should not touch?
2. **One weighted figure everywhere.** The door's 402 at twice the limit (`mediaFairUse`, `internal/console/apimedia.go`), the hourly cap measure (`internal/console/planmeasure.go`), the billing page and notices, and dispatch's `R` all read `usage`. Is there any other reader of `media_jobs` charges that still assumes one video weight (grep `charged_ms`, `source_ms`, `media_jobs`)?
3. **Schema migration.** `weight_tenths` in `mediajobs.Schema` and `mediajobs.Migrations`, applied in `internal/console/store.go`'s additive list. A console upgraded over an existing table: are rows settled before the column charged as they were? Is the fallback in `chargeWeightSQL` sound for a settled uncharged row (weight 0)?
4. **The short class refuses above 1080p.** `ClassSpec.TakesAbove1080p`, `JobLimits.Above1080pNeedsLong` set in `launch`, and `check` in `internal/mediahandler/probe.go` (order: after `source_too_long`, before the granted duration). Can a short video job convert a source above 1080p with an honest codec? Is the refusal the spec's existing mechanism (`needs_long_class`) rather than a new one?
5. **HDR maximum.** `Limits.VideoMaxHDR`/`MaxHDR`, `video_max_hdr` in `ParseLimits`, `JobLimits.MaxHDRMS` (0 from an older console means `MaxMS`), the probe's HDR test, `SourceFacts.HDR`, and `mediaJobMessage`'s choice of `source_too_long_hdr` and `needs_long_class_hi` (`internal/console/media_copy.go`). Does the refusal name the maximum the handler actually applied, in every case (HDR above 1080p, HDR with `video_max_hdr` above `video_max`, an older image's result without `hdr`)?
6. **Wire compatibility.** The payload (`hl`, `dr`) and the result (`hdr`) gain fields; both sides decode strictly (`DisallowUnknownFields`). The image and the console roll together at release (plan 3, image rebuilt every release). Say whether any order of rolling a console and an image breaks conversions in a way that is not stated, and whether that is acceptable while no deployment runs the engine yet.
7. **The simulation** (`internal/sim/mediajobs`). The weights are stated in the checker from the spec, not taken from the job table. Does I8 still check every money bound with the new weight, and does the new I3 (weight) check catch an undercharge? Are the new events' floors honest? Results: 200 seeds pass; 5,000 seeds pass (123 above-1080p charges, 148 capped short-class reports); two mutations (never charge weight 2; reserve a long video at 1) were caught by I3 and I8.
8. **Census.** `make census-card` shows only the `internal/plans` envelope re-pinned, by a comment in `internal/plans/catalog.go`. The card is `docs/superpowers/notes/census-proposal-media-spike-values.md`. Give a verdict on that envelope by the rules in the card.
9. **Docs and copy match the code.** `docs/site/media-conversion.md` (limits, error table, allowance), `docs/site/plans.md`, and the deck rows approved in Luna pass 6 (`docs/superpowers/notes/LUNA-COPY-RESULT-media-conversion-6.md`; one controller override recorded in the deck). Flag any sentence that says something the code does not do.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). Then a census verdict line for the `internal/plans` envelope:
approve or reject, citing the lines you read. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
