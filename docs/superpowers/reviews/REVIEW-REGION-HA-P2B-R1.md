# Review: region HA P2b console plan, round 1 of 3

Reviewer: Opus, independent. Plan `docs/superpowers/plans/2026-11-04-region-ha-p2b-console.md` at 77b0d81d (branch tip 7124ba61). Citation base 016599d5. Read-only; no tests run.

## Summary

Citations hold. I checked every existing-code anchor in "Merged evidence", the create doors, the metric start, boxchoice, the status loader, the P2b-2 role seams and the P2b-3 inventory against 016599d5. Each exists and says what the plan says. The plan does not depend on P3b. The budget arithmetic is right: $0.53568, $0.58752, $0.432, $0.01728 per key, $0.05184 for P2b-2, and the role event total of 28G+4P+4L = $0.0000512. The plan's statement about the dev console agrees with #421. CONSOLE_HA_REGIONS=ie was set as G1 item 8 at 23:03Z, approved by Paul, and was never unset (d421.md:377, :383, :430). The plan is right to drop P2a's "unset" assumption. The copy deck has no em dashes, and C01-C03 and C09 match main's strings exactly.

I found no P1. The P2s are gaps in four places: how the observation classifies boxes and how long it stays valid, the status-key bound, how merging and releasing the slice line up with P3a, and the Q1/Q3 recommendations. Each has a local fix that needs no new round.

## P1

None.

## P2

### P2-1. Box classification precedence and regional aggregation are unspecified (Eligibility; T1)

- **Invariant / family:** I2 (complete or unknown) and I4 (eligibility agrees). Family: capacity evidence classification.
- **Problem.** Plan lines 111, 115 and 117 list the counted predicate, some known exclusions (booting, drain, platform, not admitted, drained, stale, insufficient totals) and some unknowns (missing admission additions, missing identity, missing status counterpart, unknown protocol). They never say:
  1. whether a box that is plainly out of scope is excluded before identity and admission evidence are demanded. Out of scope means another placement, another data bucket, no `region-ha-1` capability, no hibernation, or the wrong secrets fingerprint.
  2. how per-box unknowns combine into a regional answer. Does one unknown box make the whole region unknown, or can ≥1 verified-eligible box still allow a create while the metric omits the region?
  3. whether a box with a valid identity record but no fixed pin and no derivable g- binding (for example a recreated fixed box under a new reference, f18da98) is "conclusively failing verification" (excluded) or "missing identity" (unknown).
- **Evidence.**
  - A box without CARLOS_REGION_HA publishes no `region-ha-1` (`internal/host/edgesfile.go:198-203`) and no identity record (`internal/host/boxrecord.go:163-165`).
  - A box without CARLOS_GROUP_ADMISSION=1 has no RoleSource, so it publishes no admission fields (`internal/host/boxroles.go:100-102`, `:115`).
  - An unset CARLOS_REGION is the home placement `""` (#421, c6304f2d).
  - Dev has non-HA boxes beside sophie and leo: dennis, box-1, and the retired noor-fossicking (d421.md:64, :190, :430).
  - Main's `boxchoice.Eligible` silently skips out-of-scope boxes (`internal/boxchoice/boxchoice.go:131-144`). Spec §4.3 defines view(r) by placement, bucket and fingerprint, so out-of-scope boxes are simply not in it.
- **Failure scenario.** Suppose dennis (no HA, no admission fields, no identity record) publishes home placement. Read literally ("missing identity / missing admission additions are unknown"), the IE region is unknown on every pass. Then every dev HA-region create returns 503 C04, and the EligibleBoxes datapoint is never published, so the alarm breaches permanently. Read the other way, the implementer picks a rule that review never saw.
- **Fix.** Add a precedence table to "Eligibility" and pin it in `TestHACapacityIdentityAndScope`:
  1. Validated per-file scope facts are known non-candidates and need no identity or admission evidence. A file can only remove itself this way. These facts are: placement ≠ region, data bucket or region ≠ configured, no `region-ha-1`, no hibernation, fingerprint ≠ expected, and its own edges generation stale.
  2. Only in-scope files go on to identity, status and admission checks.
  3. Regional rule: allow if ≥1 verified-eligible box serves the requested pool. Complete-zero only when every in-scope file is classified. Otherwise unknown. Metric: publish only when every in-scope file is classified.
  4. A signed record for the deployment account with no configured binding is "unbound" and excluded, with a diagnostic. It is not unknown.

  State in the card which dev boxes publish home placement.

### P2-2. The one-minute validity window lapses before every successor pass completes (Observation and freshness; T1 Step 3)

- **Invariant / family:** I3 (one bounded observation). Family: observation lifetime.
- **Problem.** The runner starts a pass immediately and then on the one-minute interval (plan line 103), and "At age >=60s from pass start, the observation is unavailable" (line 109). Pass n is valid until the instant pass n+1 starts. Pass n+1 publishes only when it completes: 2 LISTs plus E+H+B sequential GETs, bounded to 45 s. So once a minute there is a window as long as the pass during which every HA create gets 503 C04. A Go ticker that drops a tick widens the window to a full minute. Line 109's "canceled waiters" hints that requests might wait on the in-flight pass, but line 103 says requests never start or wait for a load.
- **Evidence.** Plan lines 103 and 109. The existing loop shape is `internal/console/regioncapacity.go:121-145` (ticker after the pass). The status loader is sequential (`internal/status/fleet.go:285-308`).
- **Failure scenario.** On the dev card (step 4), a "positive supported create" lands in the refresh window and gets C04 even though both boxes are eligible. In steady state, about 1-5% of HA creates are refused, and more when S3 is slow.
- **Fix.** Measure validity from completion, with a bound of at least interval + pass timeout (for example 120 s from pass start). That is safe because I2 already recomputes every producer-time predicate at use. Alternatively, define a bounded wait for an in-flight pass. Add the boundary to T1 Step 3: a request at t = 60 s + ε, while the next pass is in flight, must still allow.

### P2-3. Reading every historical status key against a 200-key cap turns normal accumulation into a permanent create outage (Observation and freshness; budget)

- **Invariant / family:** I2 and I3. Family: bounded census of unbounded history.
- **Problem.** The plan drops the 24 h horizon for capacity and reads "all accepted status keys, including old ones" (line 105). A 201st key under either prefix makes the observation incomplete for every region (lines 105, 111 and 231).
- **Evidence.**
  - Status keys are never deleted. Nothing in the repo deletes `status/boxes/` outside tests and dry-run.
  - The horizon exists precisely because "with automatic replacement such reports pile up, one per replaced box, and could fill the key cap" (`internal/status/fleet.go:240-251`).
  - Retired boxes' edges files also persist (`internal/edgesfile/snapshot.go:122-125`).
- **Failure scenario.** Once a deployment has seen more than 200 box labels (status keys) or more than 200 edges files, every HA create returns 503 and the metric stops, with no documented remedy. H, and so the per-minute GET cost, grows with history rather than with the live fleet.
- **Why the rationale does not hold.** The plan wants old status keys so that a retired box's lingering edges file counts as known stale rather than missing. But capacity never needs that status. An edges file whose own generation fails `HeadroomFresh` is already a known zero for capacity (it can never be Placeable). A box with fresh edges needs fresh status, which is always inside the 24 h horizon.
- **Fix.**
  - Classify per file. A self-stale edges file is excluded with no status counterpart, instead of reusing JoinLive's whole-request "edges without status" incompleteness for it. Keep the horizon, so old status keys never count against the cap or the budget.
  - If a bounded mod-time listing is not available, say how the horizon is applied within one LIST.
  - Either way, make the card record current key counts under `control/edges/` and `status/boxes/` on dev and flagship. Name the remedy at the cap (the runbook's edges-file removal, plus a status-key prune).

### P2-4. Merge and release order with P3a and the absent capacity config is not pinned; the dev gate turns on with the binary (Slices; dev card)

- **Invariant / family:** AGENTS.md rule 5 (switch-on date) and I6. Family: rollout gating.
- **Problem.** No new switch exists. CONSOLE_HA_REGIONS=ie is already live on the dev console (d421.md:383). With P2b-1, an HA console that lacks CONSOLE_HA_CAPACITY_CONFIG refuses affected creates (line 97). D3 also requires P3a admission fields, which boxes publish only with CARLOS_GROUP_ADMISSION=1 on a P3a build. P3a is merged but not released (d421.md:436). If P2b-1 merges before a P3a-only dev release and drill, the next dev release carries both. The console then refuses every HA-region create from the moment it rolls, which is before any box can opt in. That covers all dev home creates of every gated kind: instance, sidecar and first-domain static. Card item 1 says "confirm P3a is released ... before opt-in" (line 324). It does not require the merge to wait for a P3a-only release, or the config to be installed before the console binary.
- **Failure scenario.** Another workstream's routine dev release, which by memory always rolls dev first, ships P2b-1. Dev creates 503 for everyone until the card runs.
- **Fix.** In "Slices" and the card, state these in order:
  1. P2b-1 merges only after a P3a-only dev release has rolled and its fixed-pair admission drill has passed.
  2. CONSOLE_HA_CAPACITY_CONFIG is validated and installed on the dev console (drop-in, no restart) before the release that carries P2b-1.
  3. Name the window with other dev releases held.
  4. Note that flagship is unaffected while CONSOLE_HA_REGIONS is unset there.

### P2-5. Q1's recommendation conflicts with Q3's date on dev (Open questions)

- **Invariant / family:** rule 5 and no silent capability cut. Family: switch-on scheduling.
- **Problem.** Q1 (recommended) waits for an unplanned, undated box-side pool-evidence slice before switching P2b-1 on "for a deployment using those creates". Dev is such a deployment: sophie serves @shared,hapair and leo serves cohort1,hapair (d421.md:56), with dev pooled apps (cohort1/claimtrial, hapair). Q3 (recommended) targets 2026-11-06 "after ... the selected Q1 prerequisite". Taking both recommendations makes 11-06 unreachable and leaves the slice without a real date. And because of P2-4, merging without the producer cuts named-pool creates anyway.
- **Fix.** Either recommend Q1 option 2 for dev, with D04, an affected-user list and the 11-06 date, and keep option 1 for other deployments. Or keep option 1 and give the pool-evidence slice its own date, moving Q3's target behind it. Say plainly which one Paul is being asked to approve.

## P3 (follow-up list; never a reason for another round)

1. **Import ordering versus I5 (Create boundary, instance door).** "Run capacity before createFrom/createImport dispatch" puts a temporary 503 ahead of the import's permanent 409 (`refuseHAImport` runs inside `createImport`, `internal/console/apiinstanceimport.go:119`). That contradicts I5's "permanent-refusal checks precede capacity". Skip capacity for `req.Import` in an HA region, or call `refuseHAImport` before capacity.
2. **C04 for the Q1 named-pool cut.** If Q1 option 2 is chosen, C04 ("Try again in a minute", Retry-After 60) misdescribes a refusal that lasts until a release. Give named-pool refusals their own 503 string, consistent with D04.
3. **"Non-HA creates keep main's behavior" (line 97).** Static, address, rootfs, sidecar and first-domain records are never HA-stamped (`internal/console/seedmove.go:47-49`, `domainattach.go:256`) but are gated by region. Reword to "creates outside CONSOLE_HA_REGIONS".
4. **T1 Step 1 fixture.** `edgesFile` is unexported in `internal/host`. Name where the "actual serialized P3a edges bytes" come from, for example a golden file generated by an `internal/host` test and checked by both packages.
5. **T3 `TestHACapacityDoesNotGateExistingWake`.** The console helper cannot be reached from the box wake path, so this witness is vacuous. Point it at the console's own non-create doors listed in line 132 (enable, restart, deploy, retry, alias attach) with a zero/unknown observation.
6. **Worker registration.** `RunClaimWorker` panics for unregistered names (`internal/console/claim_workers.go:60-64`). T2 should name the new worker's registration and its job-list behaviour when there is nothing to do.
7. **Status `metrics.instance_id` absent** (`internal/status/snapshot.go:585`, omitempty). State whether an empty value is unknown or a mismatch.
8. **Two fixed-identity sources.** `fixed_boxes` duplicates the boxes' CARLOS_HA_FIXED_BOX_IDENTITIES. A recreated fixed box under a new reference that is missing from the console config counts nothing. The card and runbook should cross-check both lists.
9. **Card checks.** Card item 2 should verify Config.AWSAccount and the embedded identity certificates on the dev console (`internal/console/server.go:1854-1858`). Without them every identity is unverified.

## Verdict

READY AFTER FIXES
