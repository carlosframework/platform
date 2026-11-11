**Verdict: SOUND WITH CHANGES.** Static read of ee211a5f; no files changed, nothing run.

The core holds. A box always counts itself when its own file is usable and not denied; only peers must advertise the host and be dialable (`internal/edge/wakeplacement.go:177-193`). So the highest-scoring box always picks itself, and disagreement leans towards a double drill, which is harmless (own key per box, read-only restore). "Drilled by none" needs the top scorer to be dead with a file still under 15 minutes old, draining but not yet seen, or unusable. All three are transient or recorded.

1. **Close the silent hole: a host in nobody's record.** `computeAssignment` walks `rt.HA` routes, but the drill walks `ActivatorLeased() && DBPath != ""` (`internal/ops/hibernate_verify.go:59`). A drill host in neither `Hosts` nor `Unknown` of a fresh file is unspecified in Task 5. Record it `not_reached`/`no_assignment`, never skip it. Alerts are per box, so a host no box records can never raise `verify_coverage`.

2. **Fix the Task 2 test; as written it cannot be built and asserts something false.**
   - The fixture helpers (`wakeFile`, `wakeMap`) are unexported test code in `internal/edge` over an unexported `homeMap` (`wakeplacement_test.go:20,40`), so `internal/host` cannot use them.
   - "Each box gives the same `Hosts` map" contradicts `TestWakeSnapshotSelfAdoptsBeforePublication` (`wakeplacement_test.go:219`): an unpublished box counts itself while peers do not.
   - Put the three-box test in `internal/edge` and assert the property the drill uses: for every host, at least one usable box names itself, and exactly one in steady state.
   - Add cases: self not yet published (double allowed, none forbidden), a draining box, a peer file older than 15 minutes, a box with no signing key, a sidecar.
   - Keep `computeAssignment` in `internal/host` with a stub view, plus one witness that the agent passes the very closure at `agent.go:1267`, extracted and named once.

3. **Say plainly that group boxes will almost never prove `stale`.** A sleeping HA host's lock is a release marker: expired in 1970, with an owner `ParseOwner` refuses (`internal/hafresh/lock.go:45-53,73`). An awake host is held by its server, which is the HRW winner only about one time in n. Freshness is therefore `unknown` nearly everywhere. Acceptable for 2a (restore and integrity are still proved), but put it in Global Constraints. A later refinement is "the holder drills what it holds awake".

4. **Correct the plan's "same choice the HA duties use".** `DecideDuty` picks the release marker's box first (`haduties.go:68-70`) and HRW only when the lock is absent (`:63-66`). Reusing the evidence and HRW is still right. A marker or lease rule would be single-valued, but costs a lock GET per host per box per night, orphans hosts whose releasing box has gone, and piles drills onto the last server. I found no better roster.

5. **The quiet-region worry (R1-9) does not apply here.** HA boxes rewrite their file every 5 minutes whenever headroom is present (`internal/host/edgesfile.go:1083`; `boxchoice/policy.go:23-27`), unlike the general "generation is arbitrarily old" case (`edgesfile/fold.go:25-28`). The fold is in memory (`wakeplacement.go:105`), so the 5-minute timer adds no S3 requests. Keep the quiet-box test case to pin this.

6. **Read the assignment once at run start and use that snapshot for the whole run.** The timer fires at 03:00 with a 30-minute random delay (`carlos-hibernate-verify.timer:10-11`) and runs up to 45 minutes. A re-read mid-run would let hosts migrate between boxes during the drill.

7. **Joins and leaves reset history.**
   - A reassigned host leaves the old box's record and arrives on the new one as never-seen with `FirstSeen = now`. Never-seen sorts first, so it is normally drilled that night, but the 7-day clock restarts and a `failed` alert clears on the old box unresolved. Seed the newcomer from the previous owner's verdict in 2b, or note the limit.
   - A departed box's `control/verify/<ref>.json` stays forever; 2b's reader must ignore records whose box is gone.

8. **Minor, no change needed.**
   - A box with no signing key assigns every non-sidecar host to itself (`wakeplacement.go:185`): wasteful, bounded by the budget.
   - Sidecars are symmetric (`:180-183`); a failed lifetime lookup lands in `Unknown`.
   - Clock skew only matters in the 15-minute tail of a dead box; the assignment's own age check uses one box's clock.
   - Refs are box references, so a replacement box inherits both the assignment and the record.
