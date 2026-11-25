# Review brief: branch `media-three-hour-sdr` (three hours of SDR video, spec §11 A9), round 1 of 3

Repo carlos/platform, branch `media-three-hour-sdr`, commit named in the reviewer's prompt.
Under review: the diff `65951fbb..media-three-hour-sdr` (65951fbb is `origin/main` when the branch was cut).
Authorities: `docs/superpowers/specs/2026-11-16-video-conversion-design.md` (merged; §5 to §7 and §11 A1 to A8), and its new amendment A9 on this branch, which is the change under review. Plans `docs/superpowers/plans/2026-11-16-media-conversion-plan-1-spike.md` (Task 5 Step 4's rule for the maximums), `-plan-2-console.md` and `-plan-3-engine.md` (merged). The measurements are the merged spike report, `docs/superpowers/reviews/2026-11-16-media-conversion-spike.md` (Task 5's table and "Step 4: maximums", Task 6).

The diff also carries `docs/site/live-streams-bring-your-own-livekit.md`, merged in from the unmerged branch `docs-live-byo-livekit` (commit 5e15caf8), because that page states the old 2-hour limit. Review only A9's edit to that page (its "Converting and playing the recording" paragraph and its "Not yet supported" list); the rest of the page is that branch's own work and is not an authority for anything here. Do not review against any other unmerged branch.

You are an independent reviewer. Read A9, then the code, and check every claim against the code and the spike report. This change touches billing and limits: the per-file maximum, the grant, the reservation and the charge.

## Fixed: do not re-argue

- Paul's ruling, 2026-11-25: `video_max` (SDR video at or below 1080p) becomes 3 hours so LiveKit Cloud recordings (up to 3 hours a file) convert. HDR up to 1080p stays 75 minutes, above 1080p 30 minutes.
- Paul's instruction for the fit: if 3 hours did not fit inside the 50-minute deadline and the one-hour grant, the change stops; the deadline and the grant are not to be raised. Plan 1's 40-minute rule is the stricter test with a 10-minute margin; A9 states that 3 hours pass it at the 5.85 run and miss it by one 15-minute step at the 5.42 run, and pass the deadline and grant at both. Report it if that arithmetic or its inputs are wrong, or if a term is missing; do not re-argue whether the 40-minute rule or the deadline is the stop criterion.
- A7's rulings: weights 1, 2 and 0.1; a long video reserved at weight 2 before its probe; a row settled with no source facts read charged at weight 1; A2's residual (a compromised codec can under-report its own duration within its grant).
- Known and pre-existing, out of scope unless the larger bound makes them worse: ECS's `stoppedAt` lag (A7 "Still open", up to 35 s past a row's full bound); A8's "What remains".
- The LiveKit page deliberately does not promise that a recording stopped at LiveKit's own 3-hour limit converts (A9 "Open"); Luna pass 7 agreed. Say whether that open point should block this change, with your reasoning; do not propose verifying it against LiveKit (no AWS or LiveKit calls are possible here).

## What to check

1. **The fit (A9).** Recompute every figure from the spike report: `t_start` 31.7 s, `B` 95.3 MB/s, `S` 40 GiB, the two long-class 1080p SDR runs at `medium` (5.85 for the 1-hour source, 5.42 for the 30 GiB one), the rule `D = (40 min - t_start - S/B) x v` rounded down to 15 minutes, and the deadline and grant sums with the upload at the output ceiling (2,500 kbit/s plus 128 kbit/s of audio). Is anything the spec defines missing from the sum: `GrantMintSlack`, the `deadline` container's earlier stop at the grant's expiry less the stop grace (`media.DeadlineSleep`), when the deadline clock starts relative to `t_start` and the image pull, the poster, the playlist and result writes? Are the slow-host break-even speeds (4.30 with a 40 GiB source, 3.70 with a few gigabytes) right? Is "the binding term is the 40 GiB size limit" true, and is the 33.3 GiB figure right? `TestDefaultMaximumsFitTheLongClass` (`internal/media/media_test.go`) encodes this arithmetic: is it faithful to the rule, and does it fail for a default the engine cannot convert?
2. **Every reader of `VideoMax`.** `media.Limits` (`internal/media/limits.go`: `DefaultLimits`, `MaxHDR`, `MaxDuration`, `Granted`), `fit` and `launch` in `internal/mediajobs/dispatch.go` (the payload's `MaxMS`, `MaxHDRMS`, `MaxHiMS`, `GrantedMS`), `check` in `internal/mediahandler/probe.go`, the `-t` and duration clamps in `internal/mediahandler/run.go` and `ffmpeg.go`, `mediaJobMessage` in `internal/console/media_copy.go`, and `validMediaLimits` in `internal/console/mediawire.go`. Grep for anything else that assumes a 2-hour video maximum, or that a long row's grant is at most some figure (`7200`, `2 * time.Hour`, `2h`). Check the output and scratch bounds a 3-hour job meets: `media.MaxPutBytes`, `playlistBound` and `maxFragments` (`internal/mediahandler/collect.go`, `fmp4.go`), `media.EphemeralGiB`, `output_too_large`.
3. **Money: the reservation, the fit and the door.** A long video row reserves `2 x max(granted_s, deadline_s + 30) x 1000` units (`usageSQL`, `reserveWeightSQL` in `internal/mediajobs/metering.go`); with a 3-hour grant that is 360 allowance minutes. Check `fit`'s arithmetic and its overflow guard with the larger figure, the 3-minute minimum deadline path, the door's 402 at twice the limit (`mediaFairUse`, `internal/console/apimedia.go`), the hourly cap measure and billing page if they read `media_jobs`, and `engine_lost`'s full-bound charge. Can any path reserve less than a 3-hour row can be charged, or charge a done row more than `w x granted_s`? A9 says none of this needs a code change: is that true?
4. **The simulation's new I8 (grant) checks** (`internal/sim/mediajobs/invariants_test.go`, `checkPayload`; witnesses in `witness_test.go`: five new cases in `TestCheckerCatchesEachInvariant`, `payloadFor`, and `TestWitnessThreeHourSDR`). Are they stated from the spec rather than copied from the job table? Could any of them pass a broken implementation, or fire on a legitimate sweep row (a requeued row, a retired row, an ambiguous Run, a Run of a prior execution)? The sweep's 200 seeds pass; it reaches no done long video over 2 hours (69 done finishes in 200 seeds), so the counter for that was dropped and `TestWitnessThreeHourSDR` covers the path instead. Is that acceptable, or should the sweep reach it?
5. **The tests.** `TestThreeHourSDRConverts` and `TestThreeHourGrantFitsTwiceTheAllowance` (`internal/mediajobs/jobs_test.go`), the SDR refusal in `TestGetFailedMessageComesFromTheDeck` and the `mediaDuration` row (`internal/console/apimedia_test.go`), and the updated `TestClassTable`, `TestParseLimits`, `TestMaxDuration`. Do they pin the values (3 hours, 75 minutes, 30 minutes, 360 reserved, 180 charged) and the 1 ms boundaries, so that each would fail against a wrong default or a wrong maximum in the payload? Is the refusal message's maximum checked for SDR, HDR and above 1080p?
6. **Wire compatibility.** A9 says no payload or result field changes, so an older image converts 3 hours from a newer console and an older console keeps sending 2 hours. Verify against `media.Payload` and the codec's strict decode.
7. **Docs and copy.** `docs/site/media-conversion.md` (the limits table), A9's edits to the LiveKit page, the copy deck rows (`docs/superpowers/notes/media-conversion-copy-deck.md`, "LiveKit live streams page" and `docs.media.limits.8`), and Luna pass 7 (`docs/superpowers/notes/LUNA-COPY-BRIEF-media-conversion-7.md`, `LUNA-COPY-RESULT-media-conversion-7.md`, applied verbatim). Flag any sentence that says something the code does not do, and anything left in the docs or the spec body that still says 2 hours for SDR video where it should not. The spec's A7 text and decision 5 are history and keep their figures.
8. **Census.** `make census-card` reports the census clean on this branch (no file of the root binary's scope changed). Confirm from the diff, or say which file it missed.

Results so far: `go build ./...` clean; targeted tests pass for `internal/media`, `internal/mediajobs`, `internal/mediahandler`, `internal/sim/mediajobs` (the 200-seed sweep included), `internal/docsite`, and `internal/console` with `-run 'Guard|Media|media|Copy|Styleguide|Plan'`. Mutation: a 3 h 15 min default fails `TestDefaultMaximumsFitTheLongClass`; each new sim witness reports exactly one I8 violation.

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
family). Then a census line: confirm the census is clean, or name the file. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
