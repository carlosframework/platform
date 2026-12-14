# Plain-backup slice 1 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

Rev 3 of the plan, and the last before the build. This revision applies
Astra's second plan review
(`docs/superpowers/reviews/CODEX-FINDINGS-plain-backup-plan-r2-gpt62-astra.md`,
`54f2d2bad`) and Paul's ruling on it: hold switch-on, build now, no third
plan round. Rev 3 changes are marked "(astra plan R2 ...)". Rev 2
(`49f44bf05`) applied the first review, marked "(astra plan R1 Pn)".
Citations were re-checked at `54f2d2bad`. No finding was declined.

**Goal:** after a passing restore, the nightly hibernate-verify drill
uploads the checked file as a plain SQLite copy. The copy can be restored
with `carlos db pull --plain --out` without reading the replica.

**Architecture:** a new leaf package, `internal/plaincopy`, holds the pure
rules: key, date cursor, eligibility, the plan-file reader, the bucket
verdict, and object metadata. The drill (`internal/ops`) calls it after a pass,
with the bracket it captured. The agent (`internal/host`) writes the plan
file the drill reads. The console gains one route behind an admission
step shared with `dbGate`. Infra adds an unconditional lifecycle rule and
denies.

**Tech Stack:** Go (aws-sdk-go-v2 S3, modernc.org/sqlite), OpenTofu,
`s3meter`, `dbverify`, and the `provision` lifetime judge.

**Spec:** `docs/superpowers/specs/2026-12-12-plain-backup-design.md`
(rev 5, with its §6 dates and §4.8 reasons amended for this revision).

## The gate (astra plan R2 P1.1, R1 P1.8)

Everything in Tasks 0-13 lands and rolls with uploads **off**. Uploads
stay off on every general box until that deployment's gate is recorded.

A deployment's gate is one recorded entry on #1663. It holds the evidence
that the full DPA deletion procedure was witnessed on a **dedicated canary
box** in that deployment. The box holds only the approved synthetic
instance. The procedure has four parts:

1. The DPA inventory action runs across that instance's `instances/<host>`,
   `moves/<host>/` and `plain/r7/hosts/<host>/` prefixes.
2. A partial failure is injected part-way through.
3. The action is retried.
4. Removal of every version under all three prefixes is verified within
   30 days of the request.

Task 14 runs it. Task 13 builds the check and writes the runbook. The
DPA inventory row and its operator action (DPA spec §6.6, #1396) do not
exist in code at `54f2d2bad`. They must be on dev before the canary
starts. If they aren't, the gate waits and the targets slip.

**Targets:**
- The canary starts on dev at the **2026-12-21** roll.
- Dev switches on about **2027-01-06**.
- Flagship switches on about **2027-01-20**.

The gate wins over the dates.

## Global Constraints

- **Key:**
  `plain/r7/hosts/<host>/<incarnation>/<since-unix-nanos>/<inv-day>.sqlite3`.
  `inv-day` is 99999999 minus `YYYYMMDD` (UTC), zero-padded to 8 digits.
- **Rung:** 7 days. A copy needs `history_days >= 7`, compared as
  integers. 106751 and `math.MaxInt` qualify.
- **PUT:** a single PUT with `If-None-Match: *`. No COPY, no multipart.
  Only an HTTP 412 means `exists`. A 409 is `put_failed` (astra plan R1
  P1.6).
- **Size cap:** 4 GiB (`4 << 30`) inclusive.
- **Plan observations:** fresh for 1 hour, and a future timestamp is
  refused.
- **The bucket verdict:** checked only against its bucket name and its
  `expires_at` (`verified_at` + 35 days) (astra plan R1 P1.3). The drill
  reads it from the deployment bucket, at most once a run. No box keeps a
  copy (Paul, 2026-12-13).
- **A local grant exists only while its producer runs.** If the plans pass
  is switched off, the plan file is removed (astra plan R2 P1.5).
- **PUT deadline:** the earlier of 10 minutes and the run's remaining
  budget.
- **Host switch:** `CARLOS_PLAIN_COPIES=on` in host.env, and nothing else,
  turns uploads on. Storage protections have no switch (astra plan R1
  P1.4).
- **Refused up front:**
  - an HA route, refused locally before any request, and an HA record
    after `Observe`;
  - a claims-on box, a sidecar, a non-hibernating route;
  - a missing, absent or retired record, or a kind other than `instance`;
  - pool, demo, fleet placement, another region;
  - a trashed app.
- **Counting:** at the wire, with metered SDK clients against an HTTP
  double that logs bucket, key, operation and attempt. The meter's totals
  reconcile with that log (astra plan R1 P1.6). In production, the drill
  prints its own plain-copy totals before it exits (astra plan R2 P2).
- **No task ends red (astra plan R2 P1.2).**
  - Each task's red step runs inside that task.
  - Each task finishes with its own selector and every check it touches
    green, including minio-contract.
- **Tests:** targeted runs only (`go test ./pkg/... -run TestX`), with
  `GOCACHE` left at its default. The full suite and the MinIO checks run
  on amadan CI, not docs-t1.
- **Commits:** subject under 80 characters, a blank line, a body, then
  `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- **Human text:** only text approved in Task 0 (astra plan R1 P2.2).
- **Census:**
  - Each task names its expected card units.
  - A changed read unit is listed apart from an envelope-only change,
    such as a new pure helper (astra plan R2 P2).
  - Write the card with `make census-card`, CLAIMS and
    `make census-propose` (AGENTS.md "The census").
  - The implemented diff decides the final units.
  - An independent reviewer's verdict on the diff is recorded with
    reviewer and tip on #280.

## Review Focus (astra plan R2 P3)

1. **A recreate, or a move out and back, between the bracket and the
   PUT.** Task 9, `TestPlainDrillMoveAfterBracket`.
2. **Captures either side of UTC midnight.** Task 2,
   `TestStartAfterMidnightEdges`.
3. **A corrupt or generation-aware `head.json`.** Task 12,
   `TestPlainPullCorruptHead`, and the witness
   `TestPlainCopyWitnessMinio`.
4. **A partial plans pass, and a producer switched off over an existing
   grant.** Task 4, `TestPlanFilePartialPass` and
   `TestPlanFileRemovedWhenLimitsOff`.
5. **A switched-on box against an unverified, other or expired bucket
   verdict, and against an unchanged two-day-old verdict.**
   - Task 6: `TestPlainVerdictAllows` and `TestPlainVerdictWithdrawn`.
   - Task 9: `TestPlainDrillUnverifiedBucketZeroPuts` and
     `TestPlainDrillTwoDayOldVerdictUploads`.

---

### Task 0: UX pass and copy review, before any user-facing line (astra plan R1 P2.2)

**Files:**
- Create: a mockup drawn from `docs/console-mockup-kit/`, following the
  kit's README. Mockups never go in the repo: it lives outside it, at
  `~/amadan.net/carlos/copy-plain-backup/` (`mockups/`), beside the
  copy review. It covers:
  - the `/fleet/backups` row;
  - the Backups-section "Daily copy" row, in each state: copied, copied
    with time unknown, first refusal, refusal after a move.
- Copy review: a `strings.json` outside the repo, at
  `~/amadan.net/carlos/copy-plain-backup/`. It holds every string below
  plus the `db` help text and flag usage lines.
- No code.

- [ ] **Step 1:** UX pass in the mockup kit (AGENTS.md, UX rule), in the
  layout these ship in.
- [ ] **Step 2:** Run the copy-review skill over every string. Approved
  text goes, as the later tasks write it, into:
  - `internal/backupswords/words.go` (tab and CLI);
  - the fleet template;
  - the drill output;
  - the alert descriptions;
  - the `db` help text.

  The draft strings are in the `strings.json`. The plan does not repeat
  them, so the approved file is the only source.
- [ ] **Step 3:** Nothing of the mockup or the strings is committed.
  Record both paths outside the repo (the mockup and the approved
  strings file) in the commit body of the first task that applies the
  copy. Census: none.

### Task 1: The plain outcome end to end: published, reloaded, counted on `/fleet/backups` (astra plan R1 P1.1)

**The first merge Paul can see.** With the switch off, every slice-1 host
reads `off` in the published record and in the fleet row.

**Files:**
- Create: `internal/plaincopy/reason.go`
- Modify: `internal/dbverify/dbverify.go`: `Verdict`; `mergeOne` and
  `MergeLeftOut` at `:249-290`.
- Modify: `internal/ops/hibernate_verify.go`:
  - `HibernatingRoute` (`:60-67`) gains `Hibernate bool`, set in
    `HibernatingHosts` from `r.Hibernate`;
  - `printVerdict` (`:407`);
  - the pass path (`:575-582`).
- Modify: `internal/console/fleetbackups.go` and
  `fleetbackups_page.go`, with its template.
- Test: `internal/dbverify/dbverify_test.go`,
  `internal/ops/hibernate_verify_test.go`,
  `internal/console/fleetbackups_page_test.go`.

**Interfaces:**
- Produces: `plaincopy.Reason` with these constants: `OK="ok"`,
  `Exists="exists"`, `Off="off"`, `Scope="scope"`, `HA="ha"`,
  `Claims="claims"`, `Trashed="trashed"`, `Plan="plan"`,
  `BucketUnverified="bucket_unverified"`, `TooLarge="too_large"`,
  `RecordChanged="record_changed"`, `PutFailed="put_failed"`,
  `NotSafe="not_safe"`.
  - `NotSafe` is set by Task 9 when the restored file still has a
    non-empty WAL.
  - Spec §4.8's list gains it, with this meaning: the restored file
    wasn't in a state safe to upload (astra plan R2 P2).
  - It doesn't count as a failed day and doesn't raise `plain_behind`.
- Produces: `dbverify.PlainOutcome`, carried as `Verdict.Plain
  *PlainOutcome` (`json:"plain,omitempty"`), with these fields:
  - `LastOKAt time.Time`, `LastOKKey string`;
  - `LastOKTimeKnown bool` (astra plan R2 P2);
  - `LastAttemptAt time.Time`, `LastAttempt string`;
  - `FailedDays int`.
- Produces: `dbverify.MergePlain(prev, cur *PlainOutcome) *PlainOutcome`,
  with these rules:
  - A nil `cur` (not reached) keeps `prev`.
  - Any non-nil `cur` sets `LastAttempt` and `LastAttemptAt`.
  - `OK` sets `LastOKKey`, `LastOKAt` (the capture time) and
    `LastOKTimeKnown = true`.
  - `Exists` with `LastOKKey == prev.LastOKKey` keeps `prev.LastOKAt` and
    `prev.LastOKTimeKnown`.
  - `Exists` with any other key takes `cur`'s `LastOKKey` and `LastOKAt`
    with `LastOKTimeKnown = false`. Task 9's `plainCopy` fills `LastOKAt`
    with the key's UTC day start (`DayOfKey`, Task 2), so `dbverify`
    parses no keys. This covers a lost publication. No GET is added to
    find the time (astra plan R2 P2).
  - Every other reason keeps `prev.LastOK*`.
  - `PutFailed` increments `FailedDays` only when `prev` was not
    `put_failed` on the same UTC day.
  - Every other `cur`, `Off` included, sets `FailedDays = 0`.

- [ ] **Step 1: Write the failing tests.**
  - `TestMergePlainFirstOff`.
  - `TestMergePlainOffKeepsSuccessResetsStreak`.
  - `TestMergePlainFailedOncePerUTCDay`.
  - `TestMergePlainNotReachedKeeps`, and
    `TestMergePlainNewIdentityResets` (through `mergeOne`).
  - `TestMergePlainExistsSameKeyKeepsTime`: a run at 03:00 gives OK, then
    a run at 18:00 gets 412. Expect `LastOKAt` still 03:00, with the time
    known.
  - `TestMergePlainExistsLostPublication`: the 03:00 verdict was never
    published, and 18:00 gets 412. Expect `LastOKKey` set, the time
    unknown, and `LastOKAt` at the day start, not 18:00.
  - `TestPlainOffPublishedAndCounted`:
    - run `VerifyHibernating` with a publisher over a `DirStore`, and a
      slice-1 host passing with the switch off;
    - read the record back and build `fleetBackupsView`;
    - the rendered HTML has the approved "not copied: off" line with
      count 1.
- [ ] **Step 2:** Run `go test ./internal/dbverify/ ./internal/ops/ ./internal/console/ -run 'MergePlain|PlainOffPublished'`. Expect FAIL.
- [ ] **Step 3:** Implement. `drillOne` sets
  `Plain{LastAttempt: Off, LastAttemptAt: now}` on passes of slice-1
  routes, until Task 9 replaces the call.
- [ ] **Step 4:** Run the command again. Expect PASS.
- [ ] **Step 5:** Census:
  - read units changed: `HibernatingHosts`, `Drill.drillOne`,
    `printVerdict`, `mergeOne`, `MergeLeftOut`;
  - envelope only: `plaincopy.Reason`, `MergePlain`.

  Commit:
  `plain-backup: plain outcome published and counted on the fleet row`.

### Task 2: Key, date cursor and the day parser

**Files:**
- Create: `internal/plaincopy/key.go`
- Test: `internal/plaincopy/key_test.go`

**Interfaces:**
- Produces:
  - `LifetimePrefix(host, incarnation string, since time.Time) string`;
  - `Key(host, incarnation string, since, captured time.Time) string`;
  - `DayOfKey(key string) (time.Time, bool)`, used by Task 9 to fill an
    `Exists` outcome's day;
  - `StartAfterFor(prefix string, day time.Time) string`, which is the
    key of `day+1`;
  - `ParseDay(raw string, now time.Time) (time.Time, error)`, which takes
    `YYYY-MM-DD` UTC only, and refuses RFC 3339 and future days.

- [ ] **Step 1: Write the failing tests.**
  - `TestKeyShape`:
    `Key("a.example.com","inc1",time.Unix(0,5),2026-12-12T03:00Z)`
    equals `"plain/r7/hosts/a.example.com/inc1/5/79738787.sqlite3"`, and a
    zero `since` gives `/0/`.
  - `TestKeysSortNewestFirst`.
  - `TestDayOfKeyRoundTrip`.
  - `TestStartAfterMidnightEdges`.
  - `TestParseDay`.
- [ ] **Step 2:** Run `go test ./internal/plaincopy/ -run 'Key|StartAfter|ParseDay'`. Expect FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the command again. Expect PASS.
- [ ] **Step 5:** Census: envelope only (`plaincopy` key and parser).
  Commit: `plaincopy: key, date cursor and day parser`.

### Task 3: `CopySince` in provision; eligibility from one judged observation (astra plan R1 P1.2, P3)

**Files:**
- Create: `internal/provision/copysince.go`, which holds
  `CopySince(rec Record) time.Time` with today's rules.
- Modify: `internal/console/verifyaccept.go:39-53`, which calls it.
  `TestCopySincePathInventory` stays in
  `internal/console/copysince_paths_test.go:334`.
- Create: `internal/plaincopy/eligible.go`
- Test: `internal/provision/copysince_test.go`,
  `internal/plaincopy/eligible_test.go`,
  `internal/ops/plaincopy_identity_test.go`

**Interfaces:**
- Produces: `plaincopy.Route{Host string; Hibernate, Sidecar, HA bool}`.
- Produces: `plaincopy.LocalScope(rt Route, claimsOff bool) Reason`. It
  needs no request. The order is `Claims`, then `Scope` (sidecar or not
  hibernating), then `HA`, otherwise `OK`.
- Produces: `plaincopy.Identity{Account, App, Host, Region, Incarnation
  string}`, the fields of `dbreads.Identity` in the same order.
  `plaincopy` can't import `dbreads`, which reaches `dbverify`, which
  imports `plaincopy`. Callers convert with `dbreads.Identity(id)`, so a
  drift between the two fails to compile. A test in `internal/ops` pins
  the conversion.
- Produces: `plaincopy.Eligible(obs provision.Observation, boxRegion
  string) (plaincopy.Identity, time.Time, Reason)`. It requires:
  - `obs.Present`, `obs.Rec != nil`, `obs.Verdict == LifetimeValid`,
    `!obs.Rec.Retired`;
  - `obs.Rec.KindOrDefault() == "instance"` (`provision.go:508`);
  - `!obs.Rec.HA`, `Pool == ""`, `Demo == nil`, no fleet placement,
    `Region == boxRegion`.

  Any failure returns `RecordChanged`, except HA (`HA`) and placement
  (`Scope`). On `OK` it returns the identity and `CopySince(*obs.Rec)`.

- [ ] **Step 1: Write the failing tests.**
  - `TestLocalScopeTable`.
  - `TestEligibleTable`. It includes:
    - an absent record and absent slot, which the judge answers
      `LifetimeValid` with `Present == false`
      (`lifetime_judge.go:90-91`), giving `RecordChanged`;
    - a `kind: "service"` record, giving `RecordChanged`;
    - HA, pool, demo, fleet and another region;
    - a valid record, giving `OK` with `since == CopySince(rec)`.
  - `TestEligibleLegacyMoveRoundTrip`: `RegionChangedAt` set means a new
    `since`.
- [ ] **Step 2:** Run `go test ./internal/provision/ ./internal/plaincopy/ ./internal/console/ -run 'CopySince|LocalScope|Eligible'`. Expect FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the command again. Expect PASS.
- [ ] **Step 5:** Census:
  - read unit changed: `verifyaccept` is console, out of scope;
  - envelope only: `provision.CopySince`, `plaincopy.Eligible`,
    `LocalScope`.

  Commit:
  `plain-backup: CopySince in provision; eligibility from one observation`.

### Task 4: The plan decision file (astra plan R1 P1.3, R2 P1.5)

**Files:**
- Create: `internal/plaincopy/planfile.go`
- Modify: `internal/host/plans_pass.go:68-130`
- Modify: `internal/host/claimcensus.go:104-126`
- Test: `internal/plaincopy/planfile_linux_test.go`,
  `internal/host/plans_copies_linux_test.go` (`boxself` writes only on
  Linux), `internal/plans/marker_test.go`

**Interfaces:**
- Produces:
  - `plaincopy.PlanFile{V int; State string; StateAt time.Time;
    Accounts map[string]PlanAccount}`;
  - `PlanAccount{HistoryDays int; ReadAt time.Time}`;
  - `PlanPath(dataDir) string`, which is
    `<data>/monitor/plan-copies.json`;
  - `WritePlanFile(dataDir string, f PlanFile) error`, through
    `boxself.WriteFile`;
  - `RemovePlanFile(dataDir) error`;
  - `PlanAllows(limitsOn bool, dataDir, sqid string, now time.Time)
    Reason`, which returns `OK` or `Plan`. With `limitsOn` false it
    returns `Plan` without opening the file (astra code R1 P1.3);
  - `plans.LimitsSwitchOn(getenv func(string) string) bool`, the one
    parse of `CARLOS_PLAN_LIMITS`, moved from the host package so the
    drill calls it too.

**Rules:**
- The file is written only after a successful marker read. With no
  catalog marker, the read succeeds and says off, so self-hosters who
  want copies leave `CARLOS_PLAN_LIMITS` alone.
- `plansPass` keeps a per-account last-success map beside the snapshot.
- `StateAt` is stamped only on a successful marker read. `ReadAt` is
  stamped only on a successful `GetLimits`.
- **The producer switched off (astra plan R2 P1.5).** When
  `CARLOS_PLAN_LIMITS=off`, the pass stores nil and returns
  (`plans_pass.go:76-79`). Before returning, it now calls
  `RemovePlanFile`. The agent also calls it at startup when the switch is
  off. A root-run agent leaves `<data>/monitor` alone, and a group agent
  may still be waiting for its reference, so the drill passes the switch
  to `PlanAllows` as well. A stale grant can't outlive its producer.
- **A failed replacement (astra code R1 P1.2).** When the file can't be
  written, the earlier one is removed.
- **An incomplete file** (no `accounts`, or `null`) gives `Plan`.

- [ ] **Step 1: Write the failing tests.**
  - `TestPlanFilePartialPass`. At t0 the marker and accounts A and B
    succeed. A is downgraded. At t0+30m the marker and B succeed and A's
    read fails. At t0+61m:
    - A gives `Plan`, because its `ReadAt` is still t0;
    - B gives `OK`;
    - the marker's `StateAt` is t0+30m, so it is still fresh.
  - `TestPlanFileMarkerFailureKeepsStateAt`.
  - `TestPlanFileColdStartNoOff`: a first pass with the marker read
    failing writes no file and gives `Plan`.
  - `TestPlanFileRemovedWhenLimitsOff`:
    1. a pass writes a fresh, permissive file;
    2. switch `CARLOS_PLAN_LIMITS=off`, then run the next pass;
    3. the file is gone, and `PlanAllows` gives `Plan`.
  - `TestPlanFileRemovedAtStartupWhenLimitsOff`: a permissive file exists
    before agent start with the switch off. After startup it is gone.
  - `TestPlanFileSwitchOff`: a fresh, permissive file with the switch off
    gives `Plan`.
  - `TestPlanFileFailedReplacement`: a permissive file is there and the
    next write fails; the file is gone and `PlanAllows` gives `Plan`.
  - `TestPlanFileFuture`.
  - `TestPlanFileHistoryDays`: 0 and 6 give `Plan`; 7, 106751 and
    `math.MaxInt` give `OK`.
  - `TestClaimCensusPlanFile`.
- [ ] **Step 2:** Run `go test ./internal/plaincopy/ ./internal/host/ -run 'PlanFile|ClaimCensusPlanFile'`. Expect FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the command again. Expect PASS.
- [ ] **Step 5:** Census:
  - read units changed: `plansPass`, agent startup, `claimBoxDataCensus`;
  - local-file writes: the plan-file writer and remover;
  - envelope only: `PlanAllows`.

  Commit:
  `plain-backup: plan decision file, removed with its producer`.

### Task 5: Infra: an unconditional rule, denies and verdict prefix (astra plan R1 P1.4, R2 P1.3)

**Files:**
- Modify: `infra/modules/deployment-buckets/main.tf`:
  - rule `expire-plain-r7` (prefix `plain/r7/`, current expiry 7 days);
  - `aws_s3_bucket_policy.data_plain` with `PlainCopiesAreCreateOnly`
    and `PlainCopiesAreNeverDeleted`;
  - `OnlyOperatorsWritePlainVerdicts` in `deployment_box_records`.
- Modify: `infra/modules/deployment-buckets/variables.tf`: the
  `data_noncurrent_days` validation becomes `>= 1 && <= 7`. No new
  variable.
- Modify: `infra/modules/deployment-buckets/tests/data_lifecycle.tftest.hcl`
  (astra plan R2 P1.3):
  - its header comment says "current objects outside `plain/r7/` never
    expire";
  - `data_noncurrent_days_is_configurable` sets **3** (a legal
    non-default value) instead of 30;
  - it selects the rule by id, replacing `one(...rule)`, which now fails
    with two rules:
    `[for r in ...rule : r if r.id == "expire-noncurrent"][0]`;
  - a new run asserts that the `expire-plain-r7` filter prefix is exactly
    `plain/r7/`;
  - a separate assertion checks that its current expiry is exactly 7
    days;
  - a new run sets `data_noncurrent_days = 8` and expects a failure.
- Create: `infra/modules/deployment-buckets/tests/plain_copies.tftest.hcl`

- [ ] **Step 1: Write the failing tofu tests.**
  - Whole-statement asserts for each of the three statements.
  - `run "no_input_removes_plain_protections"`.
  - The `data_lifecycle` changes above.
- [ ] **Step 2:** Run `cd infra/modules/deployment-buckets && tofu test`. Expect FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the same command. Expect PASS, every file
  included.
- [ ] **Step 5:** Census: the module files, `data_lifecycle.tftest.hcl`,
  and the new `plain_copies.tftest.hcl`. Commit:
  `infra: plain/r7 rule, plain denies, verdict prefix, unconditional`.

### Task 6: The bucket verdict, read by the drill (astra plan R1 P1.3)

**Redesigned (Paul, 2026-12-13).** The first build had the agent keep a
local copy of the verdict, renewed through the change index. Two astra
code rounds found ways a verdict taken back could still be trusted through
that copy, so under AGENTS.md's stopping rule 2 the copy is cut. The drill
runs once a day with the deployment bucket already open, and reads the
verdict itself. There is no local file, no agent reader and no change
scope.

**Cost:** one GET per box per day, and only on a box whose switch is on
and that has a host which passed every local check.

**Files:**
- Create: `internal/plaincopy/verdict.go`
- Test: `internal/plaincopy/verdict_test.go`

**Interfaces:**
- Produces:
  - `plaincopy.Verdict{V int; Bucket, Region, Verifier, OffsiteEvidence,
    ProbeKey string; Checks []string; VerifiedAt, ExpiresAt time.Time}`;
  - `VerdictKey(bucket) string`;
  - `OpenFunc`, which opens one key of the deployment bucket, so
    `plaincopy` does not import `release` (the code-health ratchet caps
    its importers);
  - `NewRunVerdict(open OpenFunc, bucket string) *RunVerdict`;
  - `(*RunVerdict).Allows(ctx, clock func() time.Time) (Reason, error)`.
    The first call does the one GET, and a failure is kept for the run too.
    The clock is asked after the read. It gives `OK` when the verdict is
    whole, names `bucket`, hasn't reached `ExpiresAt`, and was read no more
    than 45 minutes ago, whatever the run's `--budget` (astra code R3
    P1.2, P1.3). Anything else is `BucketUnverified`, with the error that
    says why when the verdict could not be had. There is no other
    freshness rule.

- [ ] **Step 1: Write the failing tests.**
  - `TestPlainVerdictAllows`: the right, wrong and expired bucket and the
    two-day-old verdict.
  - `TestPlainVerdictOneGetPerRun`: 20 hosts give one GET, for a verdict,
    none, a malformed one and S3 down; none before the first host asks;
    expiry is still checked for each host.
  - `TestPlainVerdictWithdrawn`: a deleted verdict grants nothing in the
    next run.
  - `TestPlainVerdictMalformed`, `TestPlainVerdictExpiresDuringRead` and
    `TestPlainVerdictBodyCutShort`.
- [ ] **Step 2:** Run `go test ./internal/plaincopy/ -run PlainVerdict`. Expect FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the command again. Expect PASS.
- [ ] **Step 5:** Census: the new read unit `readVerdict`, and the
  `plaincopy` envelope.

  Commit: `plain-backup: the drill reads the bucket verdict itself`.

### Task 7: `carlos ops plain-probe` and `carlos ops plain-verify` (astra plan R1 P1.4, P1.7, P2.3, R2 P1.4)

**Files:**
- Create: `internal/ops/plainprobe.go`, `internal/ops/plainverify.go`
- Modify: `internal/ops/ops.go:55`
- Modify: `parity/cli.tsv` (`go test . -run TestCLIProjection -update`),
  `parity/parity.tsv:268`, `docs/parity.md`, `docs/site/cli.md`.
- Modify: `testdata/clireg-golden.jsonl` (astra plan R2 P1.4):
  - re-record with
    `go test . -run '^TestCLIGolden$' -record -base <this task's commit>`;
  - the diff may only **add** the help and unknown-flag cases for
    `ops plain-probe` and `ops plain-verify`;
  - no existing line changes.
- Test: `internal/ops/plainprobe_test.go`,
  `internal/ops/plainverify_test.go`; `TestCLIProjection`,
  `TestCLIGolden`, and the parity tests.

**Interfaces:**
- Consumes: Task 5's statements and Task 6's `Verdict` and `VerdictKey`.
- Produces: `ProbeResult{Box, Bucket string; At time.Time; Steps
  map[string]string; OK bool}`, written create-only to
  `plain/r7/_probes/<ref>-<unix>.json`.
- Produces: `VerifyBucket(ctx, cfg aws.Config, deploy release.Store,
  bucket, offsite string, now time.Time) (Verdict, error)`.
- There is no role-name heuristic. Writing to the operator-only prefix is
  the identity proof, because the bucket policy (Task 5) refuses anyone
  else.

- [ ] **Step 1: Write the failing tests**, against an HTTP double in the
  style of `internal/lease/endpoint_test.go:58`.
  - `TestPlainProbeSteps`: the double enforces create-only and denies.
    The steps and the GET match. Against a permissive double, `OK` is
    false.
  - `TestPlainVerifyRefuses`, one case each:
    - noncurrent 30;
    - an overlapping 3-day rule;
    - the plain rule missing, disabled, or set to 6 days;
    - versioning off;
    - Object Lock default retention;
    - each of the three statements with the right Sid but a wrong
      action, principal, condition or resource (whole-statement
      compare);
    - no probe under 24 h;
    - a recent passing probe for another bucket;
    - a recent failed probe;
    - an empty `--offsite-excluded`.

    Each gives an error naming the check, and no write.
  - `TestPlainVerifyWrites`: one write of `VerdictKey(bucket)` with
    `ExpiresAt = now+35d`, and `RunVerdict.Allows` accepts what was
    written. The command prints the written object's key and version id,
    which Task 14's verdict gate compares.
  - `TestPlainVerifyWriteRefusedIsError`: the double answers 403 on the
    verdict PUT. The command fails, saying the identity isn't an
    operator.
- [ ] **Step 2:** Run `go test ./internal/ops/ . -run 'PlainProbe|PlainVerify|CLIProjection|CLIGolden|Parity'`. Expect FAIL.
- [ ] **Step 3:** Implement, regenerate the projection, re-record the
  golden corpus, and edit `parity.tsv` and the docs.
- [ ] **Step 4:** Run the command again. Expect PASS.
- [ ] **Step 5:** Census:
  - read units changed: ops registration, the probe's writes and reads,
    the verifier's reads and verdict write.

  Commit: `plain-backup: ops plain-probe and plain-verify, registered`.

### Task 8: (moved, astra plan R2 P1.2)

Rev 2's red-first witness, which left Tasks 8 to 11 red, is gone. Its
upload half is Task 9's own red/green tests. Its recovery half opens Task
12. The number is kept so references to later tasks stay valid.

### Task 9: The drill uploads (astra plan R1 P1.2, P1.5, P1.6, P2.3, R2 P2)

**Files:**
- Modify: `internal/lease/check.go:279-384`: `VerifyReaderAtKeep(ctx, rd
  ReplicaReader, prefix, dir string, txid uint64) (counter uint32, file
  string, walBytes int64, err error)`. It stats the WAL before the sweep.
- Modify: `internal/ops/drillidentity.go`:
  - `readDrillRecord` (`:132-145`) keeps the fields `CopySince` needs,
    so the bracket can carry `since`;
  - `captureDrillIdentity` (`:82`) sets `drillIdentity.since`.
- Modify: `internal/ops/hibernate_verify.go`:
  - `restoreResult` (`:430-435`) gains `file` and `plainRefuse`;
  - `Drill.restore` (`:676`) fills them;
  - `Drill.drillOne` (`:454`) passes the bracket (`:463`).
- Modify: `internal/ops/ops.go`:
  - the production `Drill` (`:566`) gains `ClaimsOff`, `Judge`,
    `DataDir`, `PlainOn`, `PlanLimitsOn`, `BoxRegion`
    and `Data`;
  - **`hibernateRun.run` (`:455`)**, before it returns, prints one line
    with the run's plain-copy totals (astra plan R2 P2):
    - deployment GETs and data PUTs, as SDK attempts, summed from
      per-call `s3meter` snapshot deltas taken around each `plainCopy`
      only, so bracket, staging and publication traffic is excluded;
    - the eligible input bytes, summed over every host that reached the
      PUT step, whatever its outcome;
    - the stored bytes, for `ok` only.
- Create: `internal/ops/plaincopy.go`, `internal/plaincopy/meta.go`
- Modify: `internal/release/store.go`:
  `(*S3Store).PutFileCreateOnly(...) (status int, err error)`.
- Test: `internal/ops/plaincopy_test.go`,
  `internal/ops/hibernate_verify_test.go`,
  `internal/lease/check_test.go`, `internal/plaincopy/meta_test.go`

**Interfaces:**
- Produces: `plaincopy.Meta{Account, App, Host, Region, Incarnation
  string; Since, CapturedAt time.Time; TXID uint64; SHA256, Version
  string}`, with `Headers()` and `MetaFromHeaders()`.
- Produces: `(d Drill) plainCopy(ctx, rt HibernatingRoute, bracket
  drillIdentity, res restoreResult, now func() time.Time)
  *dbverify.PlainOutcome`.
- `VerifyReaderAtKeep` sweeps only the `-wal`, `-shm` and `.tmp` files. A
  non-empty WAL sets `res.plainRefuse = NotSafe`, and the verdict is
  unaffected.
- The production `Drill` fields come from:
  - `ClaimsOff`: `!hostwrite.Enabled(os.Getenv)`;
  - `Judge`: `provision.NewLifetimeJudge()` when claims are off;
  - `PlanLimitsOn`: `plans.LimitsSwitchOn(os.Getenv)`. The drill's unit
    loads the same `host.env` as the agent;
  - `Verdict`: `plaincopy.NewRunVerdict`, one per run, opening through
    `release.OpenObject` on the run's already open deployment store. Only
    a store on the S3 deployment bucket counts: with
    `CARLOS_DEPLOYMENT_DIR` the verdict would be a local file outside the
    bucket policy, so every host gets `BucketUnverified` without a read
    (astra code R3 P1.1);
  - `Data`: a metered S3Store on `CARLOS_HIBERNATE_BUCKET`.
- `PutFileCreateOnly` returns the HTTP status, so the caller can tell 412
  from 409.

**The order inside `plainCopy` is fixed:**

1. **Local, no request.** `PlainOn` (else `Off`), then
   `LocalScope(rt, d.ClaimsOff)`, then `res.plainRefuse`, then
   `PlanAllows(d.PlanLimitsOn, d.DataDir, sqid, now())`, then size (at
   most 4 GiB).
2. **The bucket verdict.** `d.Verdict.Allows(ctx, now)`: one GET for
   the whole run, made by the first host to get here. Its error is logged
   once a run.
3. **Final check.** `d.Judge.Observe`, then the trash-marker GET. A
   marker GET error is `RecordChanged` (fail closed). Then
   `Eligible(obs, d.BoxRegion)`. Its identity, converted with
   `dbreads.Identity(id)`, must equal `bracket.Identity`, and its `since`
   must equal `bracket.since`.
4. **PUT.** `PutFileCreateOnly` to `Key(host, inc, since, now)`, under
   `min(10m, run deadline)`. 412 is `Exists`; any other failure is
   `PutFailed`.

- [ ] **Step 1: Write the failing tests.** The drill gets metered clients
  against the double. Each test isolates the plain-copy increment: a
  snapshot just before `plainCopy` and one after, reconciled with the
  double's attempt log.
  - `TestPlainDrillDayCounts`: 20 hosts, made up of 12 eligible, 3
    failed, 2 not reached, 1 `plan`, 1 HA (refused locally) and 1
    trashed. The plain increments:
    - deployment bucket: 13 final checks x (record GET + slot GET +
      marker GET) = 39 GETs, assuming a settled slot, plus one verdict
      GET for the run;
    - data bucket: 12 PUTs;
    - zero LIST, COPY, DELETE and multipart.
  - `TestPlainDrillJudgeRetryCounted`: a slot changing under the first
    read adds exactly one more record GET and slot GET.
  - `TestPlainDrillDirStoreZeroPuts`: a directory-backed deployment store
    holding a valid verdict gives `bucket_unverified` and zero PUTs.
  - `TestPlainDrillFailureDayNoRetry`: the double returns 500 to every
    data PUT, and every GET works.
    Expect SDK attempts = 1 + the configured retries, all logged, and the
    outcome `put_failed`.
  - `TestPlainDrillLostResponseRetry412`: the double stores the first PUT
    and drops the response. The SDK's retry gets 412, so the outcome is
    `exists`, with one object stored. On that PUT, assert
    `If-None-Match: *`, the SHA-256 checksum header, and every metadata
    header.
  - `TestPlainDrill409IsFailed`, `TestPlainDrillRepeatRunSameDay` and
    `TestPlainDrillRecreateBeforePut`.
  - `TestPlainDrillMoveAfterBracket`: a move out and back after the
    bracket changes `CopySince`. Expect `record_changed`, 0 PUT, and no
    key under the new `since`.
  - `TestPlainDrillAbsentRecordAndSlot` and
    `TestPlainDrillNonInstanceRecord`: `record_changed`.
  - `TestPlainDrillDeletionBeforeFinalCheck`: a tombstone, and separately
    a retired slot beside an unchanged body.
  - `TestPlainDrillDeletionAfterFinalCheck`.
  - `TestPlainDrillTrashMarkerReadFails`: `record_changed`, 0 PUT.
  - `TestPlainDrillNonEmptyWAL`: the verdict is `passed`, the plain
    outcome is `not_safe`, there is 0 PUT, and scratch is empty.
  - `TestPlainDrillSizeBoundary`: 4 GiB is allowed and 4 GiB + 1 is
    `too_large` (sparse file, stub putter).
  - `TestPlainDrillPutDeadlineIsRunBudget`: with 2 minutes of budget
    left, the PUT context ends at 2 minutes.
  - `TestPlainDrillUnverifiedBucketZeroPuts`,
    `TestPlainDrillTwoDayOldVerdictUploads`,
    `TestPlainDrillClaimsOnZeroPuts` and `TestPlainDrillHibernatingDemo`.
  - `TestVerifyReaderAtKeepSameBytes` and `TestMetaRoundTrip`.

  New in this revision:
  - `TestPlainDrillPutDeadlineTenMinuteCap` (astra plan R2 P2): with an
    hour of budget left, the double stalls the PUT. The PUT context's
    deadline is `now+10m`, read from the stub, and the outcome is
    `put_failed`.
  - `TestPlainDrillRepeatRunKeepsCaptureTime`: run 1 at 03:00 gives
    `ok`; run 2 at 18:00 gets 412. The published `last_ok_at` is 03:00.
  - `TestHibernateVerifyEmitsPlainTotals`: run `hibernateRun.run`
    against the double with 2 eligible hosts, one `ok` and one 412.
    - The printed line's GET and PUT counts equal the double's log for
      the plain-copy keys only.
    - The eligible bytes cover both hosts; the stored bytes cover one.
  - Upload red/green inside the task (astra plan R2 P1.2):
    `TestPlainDrillUploadThenSQLiteOpens`. After an upload to the
    double, the stored object's bytes open in SQLite with the seeded row.
- [ ] **Step 2:** Run `go test ./internal/ops/ ./internal/lease/ ./internal/plaincopy/ ./internal/release/ -run 'PlainDrill|HibernateVerifyEmitsPlain|VerifyReaderAtKeep|MetaRoundTrip|PutFileCreateOnly'`. Expect FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the command again. Expect PASS.
- [ ] **Step 5:** Census (astra plan R2 P2):
  - read units changed: `readDrillRecord`, `captureDrillIdentity`,
    `hibernateRun.run`, `Drill.restore`, `Drill.drillOne`, the production
    `Drill` construction, `VerifyReaderAtKeep` and its sweep, the judged
    observation and trash read, the plan file read, the verdict read;
  - writes: `PutFileCreateOnly`;
  - envelope only: `plaincopy.Meta`.

  Commit: `plain-backup: the drill uploads its checked file`.

### Task 10: Alerts, the Backups section row, and `carlos instances backups` (astra plan R1 P2.2, R2 P2)

**Files:**
- Modify: `internal/metrics/verify.go` (`ReadVerify`, `evalVerify`):
  `plain_put_failed`, `plain_behind`, `plain_bucket_unverified`.
- Modify: `internal/backupswords/words.go`, with Task 0's approved
  strings.
- Modify: `internal/console/backups.go` and `apibackups.go`;
  `instancepage.go:385-400`; and
  `templates/app_instance.html:70-76`.
- Modify: `instances_backups.go`.
- Test: `internal/metrics/verify_test.go`,
  `internal/console/instancepage_test.go`, `instances_backups_test.go`.

**Display rule (astra plan R2 P2):**
- The row shows when the verdict's identity matches the current record
  and `LastAttemptAt` is after `provision.CopySince(rec)`.
- That covers a first refusal with no `LastOKAt`.
- A `LastOKAt` before `CopySince` (an earlier lifetime) is never shown.
  The latest reason shows instead.
- A copy whose time is unknown shows its day, with the approved "time not
  recorded" wording.

- [ ] **Step 1: Write the failing tests.**
  - `TestPlainPutFailedFiresAtTwoDays`, `TestPlainBehindIgnoresRefusals`
    (`not_safe` included), `TestPlainBucketUnverifiedOncePerBox`.
  - `TestInstancePageBackupsDailyCopyRow`.
  - `TestInstancePageDailyCopyFirstRefusal`: no copy ever, last attempt
    `plan`. The HTML shows the plan reason.
  - `TestInstancePageDailyCopyRefusalAfterMove`: a copy in the earlier
    lifetime, then a move and an `off` attempt. The HTML shows `off`,
    never the earlier copy.
  - `TestInstancePageDailyCopyTimeUnknown`.
  - `TestInstancePageDailyCopyAddsNoRequest`.
  - `TestInstancesBackupsCLIDailyCopy`, covering the same four states in
    CLI output, and the approved-copy test.
- [ ] **Step 2:** Run `go test ./internal/metrics/ ./internal/console/ . -run 'PlainPutFailed|PlainBehind|PlainBucketUnverified|DailyCopy|ApprovedPlainBackup'`. Expect FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the command again. Expect PASS.
- [ ] **Step 5:** Census:
  - read units changed: `metrics.ReadVerify`, `evalVerify`,
    `instances_backups` rendering;
  - envelope only: `backupswords`.

  Commit: `plain-backup: alerts and the Daily copy row`.

### Task 11: Shared admission for the db doors (no behaviour change)

**Files:**
- Modify: `internal/console/apidb.go:172-246`
- Test: `internal/console/apidb_test.go`

**Interfaces:**
- Produces: `(s *Server) dbAdmit(w http.ResponseWriter, r *http.Request)
  (dbAdmitted, bool)`.
- `dbAdmitted{acct *Account; actor, app, host, prefix string; rec
  provision.Record; claim ...}` covers everything `dbGate` checks before
  `s.dbReplica`.
- `dbGate` becomes `dbAdmit` plus the replica resolution.

- [ ] **Step 1:** Write `TestDBAdmitReturnsRecord`. The judged record
  comes back, and `head.json` is not read.
- [ ] **Step 2:** Run `go test ./internal/console/ -run 'DBAdmit|APIDB'`. The new test fails.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the command again. All pass.
- [ ] **Step 5:** Census: none (console). Commit:
  `console: shared admission step for the db doors`.

### Task 12: The plain restore route and `carlos db pull --plain` (astra plan R1 P1.7, R2 P1.2, P1.4, P2)

**Files:**
- Create: `internal/console/plaincopy_minio_test.go`
  (`TestPlainCopyWitnessMinio`, skipped unless `CARLOS_MINIO_TEST=1`).
  `.amadan/checks/minio-contract` gains a block in the
  `TestDBForwardMinio` pattern (`:612-630`): the selector, and a grep for
  `^--- PASS: TestPlainCopyWitnessMinio (`.
- Create: `internal/console/apidbplain.go`
- Modify: `internal/release/store.go`. It adds
  `(*S3Store).OpenObject(ctx, key) (io.ReadCloser, ObjectInfo, error)`,
  where `ObjectInfo{Size int64; Metadata map[string]string;
  ChecksumSHA256 string}`.
  - It makes one `GetObject` with `ChecksumMode: ENABLED`. It returns the
    metadata, the checksum and the streaming body together.
  - It is needed because `Open` (`:1163`) drops the metadata and `Get`
    (`:1147`) reads the whole body (astra plan R2 P2).
- Modify: `internal/console/routedecls.go:868-878`, which adds
  `GET /api/cli/apps/{account}/{app}/db/{host}/plain` with
  `Allow: svcrole.Set{}`. "No copy" is a 404 with JSON.
- Modify: `linkedpolicy.go:243` (`linkedRefuse`),
  `claim_invariant_fixtures_test.go:1137` (fixture and probe), and
  `svcroutes_test.go:345`.
- Modify: `internal/console/testdata/claim-routes.txt` (astra plan R2,
  R1 P1.7). It adds the new route's `Kind Pattern` line, which
  `TestClaimConsoleRouteCensus` (`claim_routes_test.go:24`) compares with
  every registered route.
- Modify: the record-write census. The edited declaration tables are
  already fingerprinted (`process_formation_1743_census_test.go:66`).
  This update is definite: add a successor inventory in the newest
  census file's chain.
- Modify: `db.go:111-125`.
  - Inside the `dbFlags` resolver, `--at` is parsed with
    `plaincopy.ParseDay` when `--plain` is set, and with `parseDBAt`
    otherwise.
  - `--plain` is registered in `runDBPull`, and its value reaches the
    resolver.
- Create: `db_plain.go`.
- Modify: `testdata/clireg-golden.jsonl` (astra plan R2 P1.4).
  - Re-record from this task's commit.
  - The `db pull | -h` and `db pull | --zz-unknown-flag` cases (lines
    199-200 today), and any other `db` help case, change to the approved
    help text with `--plain`.
  - Review the diff: only those cases change.
- Modify: `docs/site/cli.md`, and its parity row.
- Test: `internal/console/apidbplain_test.go`, `db_plain_test.go`.

**The handler, in order** (astra plan R2 P2):
1. `dbAdmit`;
2. `dbStreams.acquire`;
3. **arm the idle watchdog**, as `apidb.go:517-522` does before opening;
4. one `ListPage(prefix, startAfter, 1)`;
5. one `OpenObject`;
6. compare the metadata with the admitted identity and `CopySince`; a
   mismatch is 409 with zero body bytes;
7. the `db-read` audit row;
8. set `Content-Length`, `X-Carlos-Plain-Key`,
   `X-Carlos-Plain-Captured-At`, `X-Carlos-Plain-TXID` and
   `X-Carlos-Plain-SHA256`, which the CLI reads;
9. stream, renewing the watchdog for each chunk.

**Steps:**
- [ ] **Step 1 (red, astra plan R2 P1.2):** write
  `TestPlainCopyWitnessMinio`:
  1. install a verdict and a fresh plan file;
  2. replicate an instance's database that holds a row;
  3. run `VerifyHibernating`, which passes and uploads;
  4. overwrite `head.json` with garbage;
  5. pull through `GET .../db/{host}/plain`;
  6. open the saved file in SQLite and find the row;
  7. seed an instance from it through `--seed-file`, and read the row
     back.

  Add its minio-contract block. Run it locally with
  `CARLOS_MINIO_TEST=1` against the check's pinned MinIO binary,
  started on `127.0.0.1` and stopped afterwards. It **fails on the missing route** (404). Record
  the output in the task notes. Nothing is pushed red.
- [ ] **Step 2: Write the failing unit tests.**
  - `TestPlainPullCorruptHead`: garbage, and separately a valid
    generation-aware head with no generation. Both return 200 with the
    bytes.
  - `TestPlainPullRefusals`:
    - every service principal gets the closed-door **403**
      (`apidb_test.go:355`);
    - another account gets 404;
    - a foreign-region record gets the residency answer.
  - `TestPlainPullCounts`, with lifetimes on and claims off: record GET +
    slot GET + 1 LIST + 1 GET. "No copy" makes no object GET.
  - `TestPlainPullWrongMetadataRightKey`: correct key, wrong incarnation
    in the metadata. Expect 409 and zero body bytes.
  - `TestPlainPullAuditBeforeStream`.
  - `TestPlainPullStreamLimit`: the fixture sets the per-person limit to
    1 (production is 4, `apidb.go:744`). A second concurrent pull gets
    429.
  - `TestPlainPullIdle`, `TestPlainPullAtDay`, `TestPlainPullRecreate`.
  - `TestDBPullPlainSHA`: a tampered body is refused and no file is
    named.
  - `TestDBPullPlainCheckFails`: a body with a matching SHA-256 that
    fails `CheckDBContext`. No output file is published.
  - `TestDBPullPlainAtDayInvocation`: run
    `carlos db pull --plain --at 2026-12-10 --out x.db` against a test
    console. The request carries `?at=2026-12-10`.
  - `TestDBPullPlainAtRFC3339Refused`, and
    `TestDBPullAtUnchangedWithoutPlain`.

  New in this revision:
  - `TestPlainPullStalledGetReleasesSlot`: the double never sends
    headers for the `GetObject`. After the idle timeout, the handler
    returns and the slot is free: a second pull with a one-slot fixture
    gets past `acquire`.
  - `TestOpenObjectOneGet`: metadata, checksum and body come from exactly
    one request in the double's log.
  - `TestPlainPullHeaders`.
- [ ] **Step 3:** Run `go test ./internal/console/ ./internal/release/ . -run 'PlainPull|OpenObject|DBPullPlain|DBPullAt|LinkedPolicy|ClaimConsoleMutation|ClaimConsoleRouteCensus|SvcRoutes|RecordWriteCensus|CLIGolden'`. Expect FAIL.
- [ ] **Step 4:** Implement.
- [ ] **Step 5:** Run Step 3's command, and the witness locally. Both
  PASS. Push. Amadan's minio-contract check is green on the task's
  commit.
- [ ] **Step 6:** Census:
  - read units changed: the root CLI's `dbFlags` resolver, the pull, and
    file publication (`db.go`, `db_plain.go`);
  - writes: none in the root binary;
  - the console route declarations, outside the root census, feed the
    record-write inventory above;
  - envelope only: `OpenObject`, used only by the console.

  Commit: `plain-backup: db pull --plain through its own route`.

### Task 13: The deletion check across the inventory's prefixes, and the runbook (astra plan R1 P1.8, R2 P1.1, P1.4, P2)

**Files:**
- Create: `internal/ops/plaindeletecheck.go`, which registers
  `carlos ops plain-delete-check` with projection, parity, docs, and
  `testdata/clireg-golden.jsonl` (additive re-record, as in Task 7).
- Create: `docs/plain-copies-deletion-runbook.md`
- Modify: `docs/superpowers/specs/2026-11-25-dpa-and-retention-design.md`
  §6.6 (`:695-726`):
  - the inventory row and its action gain `plain/r7/hosts/<host>/`;
  - the action can't delete there; it verifies the prefix is empty;
  - the on-request measurement covers all three prefixes.
- Test: `internal/ops/plaindeletecheck_test.go`

**Interfaces:** `carlos ops plain-delete-check --bucket B --host H
--request-at T [--expect-some]`.
- It lists every version and delete marker under all three of
  `instances/H`, `moves/H/` and `plain/r7/hosts/H/`, across every page,
  and reports per prefix (astra plan R2 P1.1).
- Exit codes: 0 means none remain under any prefix. 2 means some remain,
  under 25 days. 3 means some remain at or past 25 days, and prints
  `ALERT`. 1 is any error, including one part-way through paging. 4 is
  `--expect-some` finding an empty prefix.
- This command is evidence, not the action. The DPA inventory action
  does the deleting and verifying.

- [ ] **Step 1: Write the failing tests.**
  - `TestPlainDeleteCheckThreePrefixes`: versions remaining only under
    `moves/H/` exit 2. Zero exits only when all three are empty.
  - `TestPlainDeleteCheckPages`, `TestPlainDeleteCheckErrorMidPage`,
    `TestPlainDeleteCheckDay25`, `TestPlainDeleteCheckExpectSome`.
  - `TestCLIGolden` with the new cases.
- [ ] **Step 2:** Run `go test ./internal/ops/ . -run 'PlainDeleteCheck|CLIProjection|CLIGolden'`. Expect FAIL.
- [ ] **Step 3:** Implement, register, and re-record.
- [ ] **Step 4:** Write the runbook. It holds:
  - **The canary procedure** (Task 14, Step 4).
  - **The day-25 escalation, the break-glass (astra plan R2 P2, spec
    §4.5).**
    1. Exit 3 posts to the deployment's operator alert channel.
    2. The operator opens a reviewed tofu change that exempts one
       temporary role from `PlainCopiesAreNeverDeleted`. The role's own
       policy allows listing the bucket's versions, and deleting them
       under `plain/r7/hosts/<host>/` only. (A deny on `plain/*` can't
       leave out one host's prefix.)
    3. After review and apply, the operator takes that role, deletes every
       version under that prefix and reruns the check to exit 0.
    4. The operator reverts the change, and records each step on the
       request.
  - **While deletions are handled by hand:** each request gets a daily
    `systemd-run --user` timer, started at the request, running the check
    until it exits 0.
- [ ] **Step 5:** Run Step 2's command again. Expect PASS. Census:
  - read units changed: ops registration, the version listing.

  Commit:
  `plain-backup: plain-delete-check over three prefixes, runbook`.

### Task 14: The gate and switch-on, per deployment (astra plan R2 P1.1, R1 P2.5)

Each deployment's evidence is recorded at that deployment's gate entry
on #1663.

**The verdict gate (Paul, 2026-12-13, after astra Task 5 R1 and R2).**
Only an operator may establish a verdict. A policy change takes time to
reach every S3 front end, so a listing straight after the apply proves
nothing on its own. Run this gate right before **every**
`CARLOS_PLAIN_COPIES=on` (Step 4.3 and Step 7), and record it:

1. At least 24 hours after Step 1's apply, on one box for **each** box
   role of the deployment, as `carlos`, a PUT to
   `control/plain-verdicts/_gate-<unix>.json` gets AccessDenied. If any
   succeeds, stop, delete every version of the object as an operator, and
   start again a day later.
2. **After** that refusal, run `plain-verify` for each bucket being
   switched on, and keep the key and version id it prints.
3. List every version and delete marker under `control/plain-verdicts/`.
   Each one's key and version id must be a pair that a recorded
   `plain-verify` run printed, for a bucket on Step 1's list. Anything else
   blocks switch-on until an operator knows who wrote it and has deleted
   every version of it. Then run this gate again from 1.

Any miss leaves the switch off. The monthly renewal (Step 10) repeats 3.

**To stop copies, switch `CARLOS_PLAIN_COPIES` off.** Deleting a bucket's
verdict as an operator stops them for every box on that bucket from each
box's next run. A run that has already read it carries on for 45
minutes after that read at most.

**What this does not prove (astra Task 5 R3 P1).** AWS gives no time by
which a bucket policy is in force everywhere, so no check can show that
the last write allowed under the old policy has landed. The day's wait
makes that remote, and it is accepted: it takes a box credential already
stolen before the apply, and what it gains is copies going to a bucket
that operators had not verified.

- [ ] **Step 1: The bucket policy, before any box reads a verdict.** A
  box role can write the whole deployment bucket until the policy is
  applied, so a verdict from before then proves nothing. Check every
  caller of `deployment-buckets` for `data_noncurrent_days > 7`,
  including carloku's pin. Before each first apply:
  - `aws s3api get-bucket-policy` on the data bucket answers
    `NoSuchBucketPolicy`, and the calling root has no
    `aws_s3_bucket_policy` for it: the module's policy replaces whatever
    is there;
  - the caller sets `operator_role_arns`, without which nobody can write
    a verdict.

  On dev only, before the apply, plant a verdict from a box role for a
  data bucket that is not on the bucket list below. The listing after the
  apply must find it. Record that, and delete it as an operator.

  Then apply, and after it:
  - list `control/plain-verdicts/`, versions included. It must be empty.
    Stop on anything there: find out who wrote it, and delete it as an
    operator before going on. This catches old records early; the
    verdict gate above is what switch-on relies on;
  - write the **bucket list**: the data buckets this module makes. Any
    other data bucket of the deployment gets no verdict and no copies in
    slice 1 (spec §4.7), and is neither probed nor verified below.
- [ ] **Step 2:** Release and roll Tasks 0-13, dev first. Every slice-1
  host shows `off`.
- [ ] **Step 3:** Exclude `plain/` from every offsite copy, and keep the
  evidence string.
- [ ] **Step 4: The canary (the gate).** Dev starts at the 2026-12-21
  roll.
  1. Bring up a **dedicated canary box** in the deployment. Its only
     instance is the approved synthetic one, and no other host is
     assigned to it.
  2. Run `carlos ops plain-probe` on it, then `carlos ops plain-verify`
     for its bucket.
  3. Pass the verdict gate, then set `CARLOS_PLAIN_COPIES=on` on **that
     box only**, and let one drill upload.
  4. Run `plain-delete-check --expect-some`, and record the version ids
     under all three prefixes.
  5. **Turn the canary's switch off right away.**
  6. Record the request time `T`, and delete the synthetic instance
     through the normal path, so the purge writes its inventory row.
  7. Run the DPA inventory action over the row. Inject a failure
     part-way, for example by revoking the action's list permission for
     one call, or cutting the console's bucket access mid-page. Confirm
     the row isn't marked `done`, then retry the action.
  8. The daily timer runs `plain-delete-check` until it exits 0. Record
     the days since `T`.
  9. More than 30 days means the deployment stays off, and the DPA
     number is revisited.
- [ ] **Step 5:** Record the gate entry: the dedicated box id, the
  version ids, the injected failure, the retry, the exit-0 run, and the
  days since `T`.
- [ ] **Step 6:** Run `carlos ops plain-probe` on one general box per
  bucket on Step 1's list, then `carlos ops plain-verify --bucket <name>
  --offsite-excluded "<evidence>"`.
- [ ] **Step 7:** Pass the verdict gate, then set `CARLOS_PLAIN_COPIES=on`
  on the general boxes.
- [ ] **Step 8: Witness.** A test box set to `on` and pointed at a
  second bucket with no verdict makes zero PUTs. On dev that is
  the bucket Step 1 planted a verdict for.
- [ ] **Step 9:** After the next drill:
  - eligible hosts show `ok`;
  - pull one copy with `--plain` and seed an instance from it;
  - record the drill's printed plain totals (Task 9): requests, eligible
    input bytes for every host that reached the PUT step whatever its
    outcome, and stored bytes;
  - record the `plain/` storage metric, for dev and flagship.
- [ ] **Step 10 (astra plan R2 P2):** add the monthly renewal to the
  release recipe. It runs `plain-probe` on a box for each bucket on Step 1's
  list, **then**
  `plain-verify`, because verify refuses a probe older than 24 hours.

**Targets:** the dev canary starts 2026-12-21. Dev switches on about
2027-01-06 and flagship about 2027-01-20. Each deployment stays off until
its gate is recorded.

## Declined

None, in either plan round. Every finding was checked against the code
at its review's pinned commit.
