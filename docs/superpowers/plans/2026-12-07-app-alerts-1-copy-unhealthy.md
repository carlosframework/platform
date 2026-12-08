# App alerts slice 1: Copy unhealthy, implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Operators can switch on a `copy_unhealthy` fleet rule that tells
their connectors when copies of replicated instances have not been running
for N minutes, one incident per box, with per-app thresholds, and never in
the normal minute after a restart or swap.

**Architecture:** The hub's prober keeps, per job, when the copy stopped
running, and reports a monotonic `not_running_for` taken under its lock;
the agent puts it, a sample time and a completeness marker (synced and not
stopping) in the existing 5-minute heartbeat, which drops every new field
rather than grow past 768 KiB. The console engine reads them from root
heartbeats it already reads, records which hub listed each copy, and turns
readings into signals in one function, `copySignal`, with one incident per
box (`copy_unhealthy@<box>`) whose members are app copies.

**Tech Stack:** Go, SQLite (console.db), the existing alert engine.

**Status:** rev 4, ready to build (plan review ended at round 3; 8a3d302 ruled the two round-3 P1s fixed in this text, with no fourth round).

**Spec:** `docs/superpowers/specs/2026-12-07-app-alerts-addendum.md` rev 4
(§3, §5, §7 slice 1, §9, §10; rulings R3-1 to R3-4 and P2-C in §11), amending
`docs/superpowers/specs/2026-10-30-fleet-alerts-and-traffic-design.md`.

## Global Constraints

- No new bucket objects and no new store requests: everything rides
  `status/boxes/<box>.json`, read by the engine every fifth pass (spec §9).
- Only root heartbeats (`status/boxes/`) are read for this rule; never
  `fleets/<name>/status/boxes/` (spec §3).
- Wire changes are additive and `omitempty`; an old console must parse a
  new heartbeat and a new console an old one (AGENTS.md).
- Heartbeat bound: write the first of (every new field; the copy fields
  only; none) that serializes under 768 KiB (786432 bytes); the last is
  today's heartbeat byte for byte (spec §3.4). Slice 1 has only the copy
  fields, so its tiers are two; the middle tier's hook is there for 1b.
- A copy is judged only while exactly one fresh root heartbeat reports it
  (ruling R3-1). Thresholds use `not_running_for` only; wall times are
  display (ruling R3-2).
- Threshold N: minutes, whole numbers, default 5, allowed 3 to 60 (spec §5).
- The rule starts **off** in the fleet scope: no `alert_rules` row means
  off for `copy_unhealthy` (spec §5.1).
- Every user-facing string comes from the approved copy review
  (`~/amadan.net/carlos/copy-app-alerts-1/copy-review/`, recorded in
  `docs/superpowers/notes/copy-app-alerts-1.md` by Task 0), keyed by the
  review's string ids (`rules.when.copy_unhealthy`, `rule.copy_unhealthy.what`,
  ...), which are the `alertPageCopy` and `alertCopy` keys. None is written
  before the review is approved.
- Heartbeat size: the largest live dev hub heartbeat today is 33,887
  bytes (`status/boxes/sophie-knitting.json`, dev bucket, read-only
  listing on 2026-12-07; the Tito hub was not measured, as this session
  has no read grant there). Slice 1 adds at most about 100 bytes per copy
  (`not_running_for` up to 10 digits, `not_running_since` RFC 3339 with
  nanoseconds, indented two levels deep) plus about 160 bytes per box
  (sample time, completeness, drop marker): `growth ≤ 112 × copies + 160`
  bytes (a ten-digit duration and a nanosecond timestamp with a numeric
  offset, at the writer's indentation), so 500 copies is at most about
  55 KiB. Task 2's tests check the bound against the writer's layout. The tiers (Task 2) make any size safe.
- Switching an app off, or removing it, takes effect from the next pass;
  queued messages go out as written (ruling P2-C, spec §5.1).
- New store functions take the caller's `ctx` and use `BeginTx`,
  `QueryContext`, `ExecContext`; run `make code-health` before every push.
- No tenant names in repo text; examples use `shop`, `example.com`.
- Commit subjects under 80 characters, ending with the
  `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>` line.
- Never run `git worktree prune`; never create or remove worktrees;
  scratch goes under `$TMPDIR/app-alerts-1790/`.
- Leave `GOCACHE` unset. Targeted runs while iterating
  (`go test ./internal/console/ -run TestCopy -count=1`); the touched
  packages in full before each commit.

## Review Focus

1. A hub restarting for a release writes heartbeats while it starts and
   while it stops; neither may close an open member (Task 1,
   `TestReplicaCompleteOnlyWhenSyncedAndRunning`; Task 5 simulation).
2. A copy that crash-loops (failed, down, unknown, back) faster than N
   must still fire: the run start must survive every non-running change,
   including `Eject` (Task 1, `TestReplicaNotRunningSurvivesEject`).
3. A heartbeat near 1 MiB today must be written byte-for-byte as today
   (Task 2, `TestWriteBoxKeepsLegacyHeartbeatNearCap`).
4. A second root box armed as a hub reads every copy `down`; that must
   never fire (Task 4, `TestCopySignalTwoHubsNotJudged`).
5. Switching an app off one minute after a heartbeat pass, while its box
   incident is open and flapping, must remove its member at the next
   pass, and a purged app's copy must never rejoin on a later heartbeat
   (Task 5, `TestCopyUnhealthyAppOffRemovesMember`,
   `TestCopyUnhealthyRemovedAppNeverRejoins`).
6. A hub whose heartbeat GET fails once must not close anything (Task 5,
   `TestCopyUnhealthyUnreadHubKeeps`).

---

### Task 0: Copy and layout (done before the build starts)

The UX pass was done in the console's own render of `/fleet/alerts` (390
px and desktop, light and dark) and is the copy review's preview. The
copy review (25 strings) is with Paul through 8a3d302.

- [ ] **Step 1:** when the review is approved, record every approved
  string verbatim, with its id, in
  `docs/superpowers/notes/copy-app-alerts-1.md`; commit
  `docs: approved copy for app alerts slice 1`.

### Task 1: The hub measures how long each copy has not been running

**Files:**
- Modify: `internal/replicas/health.go` (Copy)
- Modify: `internal/edge/replicaprober.go` (job, reset, connection, record, Eject, EjectConn, snapshotLocked, Sync, Stop, `replicaProberForRouting`, `syncReplicaProbes`, ReplicaSnapshots), `internal/edge/shutdown.go` (`beginShutdown`), `internal/edge/edge.go` (the `Edge` fields `replicaStopping`, `replicaSyncSeen`)
- Test: `internal/edge/replicaprober_test.go`

**Interfaces:**
- Produces on `replicas.Copy`: `NotRunningFor int64` (`json:"not_running_for,omitempty"`, whole seconds) and `NotRunningSince *time.Time` (`json:"not_running_since,omitempty"`, display only). `snapshotLocked` overwrites both on every copy (a sample can carry a remote box's JSON, `replicaprober.go:286`).
- Produces: `type ReplicaSample struct{ Snapshots map[string]replicas.Snapshot; SampledAt time.Time; Complete bool }` and `func (e *Edge) ReplicaSampled() ReplicaSample`.
- **Stopping is sticky on the edge** (ruling P2-A): `beginShutdown` sets `e.replicaStopping` under `e.replicaMu` first, then calls `markStopping` on a prober if one exists. `replicaProberForRouting` creates a prober with `stopping` already set when `e.replicaStopping` is. Lock order is always `e.replicaMu`, then `p.mu`. `ReplicaSampled` holds `e.replicaMu` while it reads the prober pointer and the flag, then takes snapshots, `SampledAt` and `p.synced`/`p.stopping`/`p.stopped` in one `p.mu` section: `Complete = !e.replicaStopping && p.synced && !p.stopping && !p.stopped`. With no prober: empty snapshots, `Complete = e.replicaSyncSeen && !e.replicaStopping` (`syncReplicaProbes` sets the first). `p.synced` is set at the end of `Sync`.
- `replicaProbeClock` gains `Since(time.Time) time.Duration`; `replicaRealClock.Since` is `time.Since`. The test fake keeps a monotonic offset apart from its wall reading.
- `ReplicaSnapshots()` keeps its signature (the socket uses it).

- [ ] **Step 1: Write the failing tests** with the fake clock:
  - `TestReplicaNotRunningSetAtJobStart`: a new job's copy has `NotRunningFor` equal to the fake's monotonic elapsed since the job's start, and `NotRunningSince` the start.
  - `TestReplicaNotRunningClearsOnRunning`: after the copy rises, both are zero/nil.
  - `TestReplicaNotRunningSurvivesNonRunningChanges`: rise, fail twice (`failed`) at t1, channel drops (`down`), reconnects (waiting), fails again: the run starts at t1 throughout.
  - `TestReplicaNotRunningSurvivesStaleEvidence`: a running copy answers stale evidence (the early `unknown` return): the run starts then and survives the next good probe that is not yet `running`.
  - `TestReplicaNotRunningSurvivesEject`: a `failed` copy ejected keeps its run start.
  - `TestReplicaNotRunningIsMonotonic`: the fake's wall reading jumps 10 minutes while its monotonic reading moves 5 s: `NotRunningFor` is 5.
  - `TestReplicaCompleteOnlyWhenSyncedAndRunning`: before any sync → false; after a sync with no routes → true and empty; after `markStopping` → false, with the jobs still present; a `Stop` interleaved with `ReplicaSampled` (run under `-race`) never yields an empty table with `Complete` true; `beginShutdown` with no prober, then the first replica reload creates and syncs one, then a sample → false.
- [ ] **Step 2:** run `go test ./internal/edge/ -run 'TestReplicaNotRunning|TestReplicaComplete' -count=1 -race`; expect FAIL.
- [ ] **Step 3: Implement.** `replicaJob.notRunningSince time.Time` (guarded by `p.mu`), set to the job's start. One helper, `func (p *replicaProber) noteRunning(j *replicaJob)`, called once per final state: at the end of `reset`, `connection`, `Eject`, `EjectConn`, and at every return of the probe record, including the stale-evidence early return (never between the temporary `current.sample = c` and the final state). Running and healthy clears it; otherwise a zero value becomes `p.clock.Now()`, a non-zero one stays.
- [ ] **Step 4:** the Step 2 command passes; then `go test ./internal/edge/ ./internal/replicas/ -count=1`.
- [ ] **Step 5:** commit `edge: hub measures how long each copy has not been running`.

### Task 2: The heartbeat carries the sample and stays readable

**Files:**
- Modify: `internal/status/snapshot.go` (Probes, BoxMetrics, CollectBox copy-through, WriteBox)
- Modify: `internal/host/agent.go` (`setReplicaSource`, `replicaCopies`, the statusTick probes), `internal/host/consolefleet.go:444`
- Modify: `internal/host/replica_request_budget_test.go` (its `setReplicaSource` and `replicaCopies` uses; its absence check becomes the exact JSON key `"replica_copies":`)
- Test: `internal/status/snapshot_test.go`, `internal/host/agent_test.go` (or the file holding today's `replicaCopies` tests)

**Interfaces:**
- Consumes: `ReplicaSampled` (Task 1).
- Produces on `BoxMetrics` (and `Probes`): `ReplicaCopiesSampledAt *time.Time` (`json:"replica_copies_sampled_at,omitempty"`, written whenever a source answered, complete or not), `ReplicaCopiesComplete bool` (`json:"replica_copies_complete,omitempty"`), `CopyFieldsDropped bool` (`json:"copy_fields_dropped,omitempty"`).
- Produces: `const status.AdditiveHeartbeatLimit = 768 << 10`; `func (b Box) withoutCopyFields() Box` — a deep copy (new `BoxMetrics`, new copies map and slices) with the sample time, completeness, drop marker and every copy's two new fields cleared, so building it never alters `b`; `func heartbeatTiers(b Box) []Box`: the full box; `withoutCopyFields` with `CopyFieldsDropped` set; `withoutCopyFields` alone (today's heartbeat). Slice 1b inserts its tier first.
- Changes: `setReplicaSource(fn func() edge.ReplicaSample)` (or a host-local mirror type if `internal/host` must not import the edge type here); `replicaCopies() (copies map[string][]replicas.Copy, sampledAt *time.Time, complete bool)` — nil time and false with no source.

- [ ] **Step 1: Write the failing tests:**
  - `TestReplicaCopiesCompleteMarker`: no source → none of the three fields in JSON; a complete, empty source → `replica_copies_complete` and `replica_copies_sampled_at` present, `replica_copies` absent; an incomplete source → sampled time present, completeness absent.
  - `TestWriteBoxKeepsLegacyHeartbeatNearCap`: build a legacy fixture of 800 KiB with populated legacy copy fields (state, reason, observed time, workers), marshal it with `json.MarshalIndent(b, "", "  ")` **before** adding any new field and keep those bytes; then add the new fields and write: the bytes written equal the captured ones; no marker. The expected bytes never come from `withoutCopyFields`.
  - `TestWriteBoxKeepsLegacyHeartbeatJustUnderReadCap`: the same capture-first method with a 1 MiB − 1 KiB legacy body and 500 copies.
  - `TestCollectBoxAttachesSampleAlone`: a probe set with only the copy sample (complete, empty) still produces a `Metrics` block carrying it; a probe set with no source produces today's shape (no block where today has none).
  - `TestWriteBoxSampleOnlyLastTierHasNoEmptyMetrics`: a box whose only reason for a `Metrics` block is the sample, forced to the last tier by a large legacy body elsewhere, is written byte-equal to the same box captured with no source: `withoutCopyFields` sets `Metrics` back to nil when the legacy attachment rule (`CollectBox`'s predicate) would not have made one.
  - `TestHeartbeatGrowthBound`: 500 non-running copies with ten-digit durations and offset timestamps add at most `112 × 500 + 160` bytes.
  - `TestWriteBoxMarksDroppedCopyFields`: a Box over the bound with the fields, under it with the marker: written without the fields and with `copy_fields_dropped`.
  - `TestWriteBoxKeepsNewFieldsUnderLimit`: a small Box keeps every new field, and `b` is unchanged after the call.
- [ ] **Step 2:** run `go test ./internal/status/ ./internal/host/ -run 'TestReplicaCopiesCompleteMarker|TestWriteBox|TestReplicaRequestBudget' -count=1`; expect FAIL.
- [ ] **Step 3: Implement.** Plumb the sample through `Probes` to `BoxMetrics`. `WriteBox` marshals each of `heartbeatTiers(b)` in order and writes the first under `AdditiveHeartbeatLimit`; the last tier is written whatever its size (one place, spec §3.4).
- [ ] **Step 4:** Step 2's command passes; then the two packages in full.
- [ ] **Step 5:** commit `status: heartbeat carries the copy sample, never past 768 KiB`.

### Task 3: Console storage

**Files:**
- Create: `internal/console/alertappstore.go`
- Modify: `internal/console/alertstore.go` (`migrateAlerts`), `internal/console/store.go` (`forgetAppTx`, used by purge and unlink)
- Test: `internal/console/alertappstore_test.go`

**Interfaces:**
- Tables (in `migrateAlerts`):
  - `alert_copy_listings (account, app, host, fleet, box, incarnation, hub, sampled_at INTEGER, PRIMARY KEY (account, app, host, fleet, box))`
  - `alert_app_rules (scope, account, app, rule, enabled INTEGER NOT NULL, threshold REAL, PRIMARY KEY (scope, account, app, rule))`
- Produces:
  - `type copyID struct{ Account, App, Host, Fleet, Box string }`
  - `type copyListing struct{ ID copyID; Incarnation, Hub string; SampledAt time.Time }`
  - `func (s *Store) CopyListings(ctx context.Context) (map[copyID]copyListing, error)`
  - `func upsertCopyListings(ctx context.Context, tx *sql.Tx, ls []copyListing) error`, `func deleteCopyListings(ctx context.Context, tx *sql.Tx, ids []copyID) error` (used inside the step commit, Task 5)
  - `type appRuleSetting struct{ Enabled bool; Threshold *float64 }`
  - `func (s *Store) AppRuleSettings(ctx context.Context, scope, rule string) (map[[2]string]appRuleSetting, error)` keyed by {account sqid, app}
  - `func (s *Store) SetAppRuleForLiveApp(ctx context.Context, scope, accountSqid, app, rule string, st appRuleSetting) error` — one transaction: resolves the account, checks the app exists in it (`errAlertAppUnknown` otherwise) and writes, so a purge or unlink cannot interleave (ruling P2-B); `func (s *Store) DeleteAppRule(ctx context.Context, scope, accountSqid, app, rule string) error`
  - `func (s *Store) LiveApps(ctx context.Context) (map[[2]string]bool, error)`: every (account sqid, app) not purged, unlinked or trashed; one query per pass.
- `forgetAppTx` deletes the app's `alert_app_rules` rows; so do `RenameAppIn` (the old name), the demo purge (`demo_expiry.go`, beside its `DELETE FROM apps`) and the claim purge (`claim_app_identity.go`, likewise), each in its own transaction. An account move (`MoveApp`) is noted in spec §4.4 for slice 1b. Listings are **not** deleted with the app: `copySignal` removes them (rule 3), and the admission check (Task 5) keeps a removed app out.

- [ ] **Step 1: Write the failing tests:** listings round-trip and replace on the same key; `AppRuleSettings` round-trip with and without a threshold; `TestForgetAppDeletesAlertAppRules` (purge, unlink, rename, demo purge and claim purge remove that app's rows and no other app's; a re-made app of the same name starts with none; listings stay); `TestSetAppRuleRacesPurge` (a purge committed before the write → `errAlertAppUnknown` and no row; a write committed first → the purge deletes it); `TestLiveAppsExcludesTrashed`.
- [ ] **Step 2:** run `go test ./internal/console/ -run 'TestCopyListings|TestAppRuleSettings|TestForgetAppDeletesAlertAppRules|TestSetAppRuleRacesPurge|TestLiveApps' -count=1`; expect FAIL.
- [ ] **Step 3: Implement** in `alertappstore.go`, `forgetAppTx` and `RenameAppIn`.
- [ ] **Step 4:** Step 2 passes; then `go test ./internal/console/ -run 'Alert|Purge|Link|Forget' -count=1`.
- [ ] **Step 5:** commit `console: store copy listings and per-app alert settings`.

### Task 4: `copySignal`, one function

**Files:**
- Create: `internal/console/copyhealth_signal.go`
- Test: `internal/console/copyhealth_signal_test.go`

**Interfaces:**
- Consumes: `copyID`, `copyListing` (Task 3); `replicas.Copy` (Task 1).
- Produces:
  - `type copyReading struct{ Hub string; SampledAt time.Time; Copy replicas.Copy }`
  - `type hubReport struct{ Fresh, Complete bool; SampledAt time.Time; Listed map[copyID]bool }` — one per label in the root LIST; a listed box whose object was unread, oversize or corrupt has `Fresh` false. Freshness is `status.BoxStale` on the decoded heartbeat, never whether a later filter (`activeStatusRows`) keeps the row.
  - `type copyListers struct{ Count int; Hub, Incarnation string }` — how many fresh root heartbeats list the copy, complete or not; with a count of 1, which hub and incarnation.
  - `func copyReporters(listed map[string]bool, decoded []status.Box, now time.Time)` (the heartbeat reader's own types: `r.listedBoxes` and the decoded boxes, labelled from their object keys) (hubs map[string]hubReport, listers map[copyID]copyListers, readings map[copyID]copyReading)` — **the one builder of reporter evidence** (ruling P2-A): from every label of the root LIST and every decoded root heartbeat, before any row filter; a reading only for a copy with `Count == 1` from a complete heartbeat.
  - `type copyVerdict int` with `copyFiring`, `copyNotFiring`, `copyGone`, `copyKeep`
  - `func copySignal(listing *copyListing, firingMember bool, listers int, reading *copyReading, hubs map[string]hubReport, n time.Duration) copyVerdict`, with `listers` and `reading` from `copyReporters`. Spec §3.3, in order:
    0. `listers > 1` → `copyKeep` (the caller names the copy on the page);
    1. `reading` is `running` and healthy → `copyNotFiring`;
    2. `reading` is `down`, `failed` or `unknown` and `NotRunningFor` ≥ n seconds → `copyFiring`;
    3. `listers == 0`, `listing != nil`, and either `hubs[listing.Hub]` is fresh, complete, sampled after `listing.SampledAt` and does not list the copy, or `listing.Hub` has no entry in `hubs` → `copyGone`;
    4. `listers == 1` and (`firingMember` or `reading == nil`) → `copyKeep`;
    5. `reading != nil` → `copyNotFiring`;
    6. otherwise `copyKeep`.
  - `func copyRule(id copyID) string`: `copy_unhealthy@<fleet>/<box>`, or `copy_unhealthy@<box>` without a fleet (copies run on fleet boxes, so the first is the usual form).
  - `func copyMember(id copyID) string`: the member key `<account>/<app>/<host>` (also the snooze subject); `func copyMemberLabel(key string) string`: `<account>/<app> (<host>)` for messages, History and pages; a string that is not a key is returned as it is.
  - Listings record the last hub that listed the copy, from any fresh sighting: a complete reading writes hub, incarnation and its sample time; an incomplete sighting with a sample time writes the same; an undated legacy sighting writes the hub and incarnation with an unknown time (`SampledAt` zero). Rule 3's omission test then needs an omitting report from that hub sampled after a known listing time; with an unknown time, only the hub leaving the listing, or a later dated sighting followed by an omission, can remove it.
- [ ] **Step 1: Write the failing table tests**: for `copyReporters`, `TestCopyReportersCountsFilteredFreshHeartbeat` (a fresh heartbeat that `activeStatusRows` would drop, listing a copy beside a complete `down` report → count 2, no reading) and `TestCopyReportersUnreadListed` (a listed, unread label → `Fresh` false); for `copySignal`, one per rule plus `TestCopySignalRestartInsideN`, `TestCopySignalHubRestartKeepsOpenMember` (firing member, new job `down` 60 s → keep), `TestCopySignalStartingKeeps`, `TestCopySignalIncompleteHubKeeps` (listers 1, reading nil), `TestCopySignalTwoHubsNotJudged` (a complete `down` 20 min plus a fresh legacy listing of the same copy → keep), `TestCopySignalIgnoresOtherHubOmission`, `TestCopySignalOmissionBeforeListingKeeps`, `TestCopySignalUnreadListingHubKeeps` (listing hub in `hubs` with `Fresh` false → keep), `TestCopySignalHubChangeUnreadThenOmission` (listed by A, then by B; B unread → keep; B's fresh complete omission → gone), `TestCopySignalIncompleteSightingMovesListing` (A complete opens; B alone lists it incomplete; B unread and A's complete omission → keep, also across a console restart), `TestCopySignalUndatedListingNeedsDatedOmission`.
- [ ] **Step 2:** run `go test ./internal/console/ -run 'TestCopySignal|TestCopyReporters' -count=1`; expect FAIL.
- [ ] **Step 3: Implement.** No other code decides a copy's verdict.
- [ ] **Step 4:** Step 2 passes; commit `console: copySignal, one rule for copy health`.

### Task 5: The engine judges copies

**Files:**
- Create: `internal/console/copyhealth_pass.go`
- Modify: `internal/console/alertsignals.go` (`heartbeatSignals`, `boxAlertSignals`, `withGone`, `alertConsoleRules`, `alertRuleLevels`, `alertThresholdDefaults`), `internal/console/alertengine.go` (`alertSignal`, `advance`), `internal/console/alertengine_pass.go` (`alertEngineStep`, `alertEmitRows`, `alertEmitNote`, `feedAlertsNow`, the cutover), `internal/console/alertstore.go` (`CommitAlertStep`), `internal/console/alertnotify.go` (the senders' display copy, `alertCopy`), `internal/console/alertpages.go` (`alertRuleOrder`, `alertPageCopy`, the History rows, the snooze page heading)
- Test: `internal/console/copyhealth_pass_test.go`, `internal/console/alertengine_pass_test.go`

**Interfaces:**
- Consumes: Tasks 3 and 4; Task 0's approved strings for `rule.copy_unhealthy.*`, `rules.when.copy_unhealthy`.
- Registration, all here so the package gate holds: `copy_unhealthy` joins `alertRuleLevels` (warning), `alertConsoleRules`, `alertRuleOrder`, `alertThresholdDefaults` (5) and `alertThresholdBounds` (3, 60), with its title and "when" copy. Every lookup of these maps, `withGone`'s console-rule test and the rule save door use `alertRuleKind(rule)`.
- `heartbeatSignals` calls `copyReporters` with the root LIST's labels (`r.listedBoxes`) and the decoded root heartbeats **before** `activeStatusRows`, and stores its three maps on `alertSignals`, with `copyRead` true only when the root LIST succeeded. Each heartbeat's body length comes from the read cache (`r.cache[key].body`).
- `boxAlertSignals` and the cutover ignore any rule of kind `copy_unhealthy` in a box alert object: copy signals come only from `copySignals`.
- `func copyAdmitted(kind, account, app string, scope map[string]alertRuleSetting, perApp map[[2]string]appRuleSetting, live map[[2]string]bool) (on bool, n float64)` — **the one admission check** (ruling P2-B): `on` is false when the app is not in `live`; otherwise the per-app row's `Enabled`, else the scope row's, else false for `copy_unhealthy`; `n` is the per-app threshold, else the scope's (`alertThreshold`), else the default.
- `func (s *Server) copySignals(sig *alertSignals, open []alertIncident, listings map[copyID]copyListing, scope map[string]alertRuleSetting, perApp map[[2]string]appRuleSetting, live map[[2]string]bool, now time.Time) alertStepExtras`, run after `AlertStepInputs` on **every** pass, with `live` from `LiveApps` (if that read fails, the pass makes no copy signal at all and fails the job, so an error can never remove members):
  - each member of an open `copy_unhealthy@` incident that `copyAdmitted` refuses gets an `Admin` `Gone`;
  - only when `sig.copyRead`: every copy listed, read or a member goes through `copySignal` with `firingMember` from `in.firingMembers()`. A `copyGone` verdict always drops the listing, admitted or not, and is a `Gone` signal for a member. Firing and not firing become signals only for an admitted copy: a copy not admitted gets no health signal, ever;
  - the page's multi-hub list comes straight from `copyReporters` (`Count > 1`), whatever admission says;
  - `sig.keepMissing[rule] = true` for every `copy_unhealthy@` rule;
  - returns `alertStepExtras{Listings, DropListings}`: a listing for each copy with a complete reading whose hub, incarnation or a newer sample changed it (whatever the app's setting); a drop for each gone.
- `alertSignal` gains `Admin bool`. In `advance`, if a pass has an `Admin` gone and leaves no firing or kept member, the incident closes now with `alertCloseGone`, flap hold or not.
- `CommitAlertStepWith(ctx context.Context, changed, fires, outbox, extras alertStepExtras)` writes the extras in the step's transaction (`BeginTx`, `ExecContext`; the moved body's code-health allowances move with it in `.amadan/code-health.tsv`); `CommitAlertStep(changed, fires, outbox)` stays as a wrapper with empty extras, so its other callers are unchanged.
- Queue and send (ruling P2-C): every member is admitted when its signal is made, so for a `copy_unhealthy@` emit `alertEmitRows` skips today's scope-off test and uses the fleet row only to choose connectors. A fire for an app switched on under a fleet row that is off is queued, and the clear owed when the whole rule is switched off is queued. The drain sends what was queued.
- Display: a `copy_unhealthy@` note keeps member keys in `Members` and `Subject`; `alertEmitNote` takes the box for "what" from the rule's suffix, and passes members and joined names through `copyMemberLabel` wherever it builds a sentence (fire, update, reminder, clear). Every sender (Slack, webhook, email) renders from a display copy of the note whose `Subject` and `Members` are labels, made after the snooze token is minted from the canonical key; the snooze page heading, History and the dashboard (`feedAlertsNow`, which must look console rules up by kind) show labels too.
- The engine publishes `copyDiag{OldHubs, DroppedHubs []string; MultiHub []string; At time.Time}` atomically from each heartbeat pass whose root LIST succeeded (a failed LIST keeps the last one): a dropped hub has `copy_fields_dropped`; an old hub lists `replica_copies`, has neither `replica_copies_sampled_at` nor the marker, and reports a `Release` below the release that carries this slice (`copyFieldsSince`, set in Task 7 to the release being cut); a hub with neither field whose release is that or later, or unknown, is left unclassified. Multi-hub copies come from `copyReporters`, by label, at most 10 named. Empty until the first heartbeat pass after a start.
- [ ] **Step 1: Write the failing tests** (engine-level, the fake store and clock of `alertengine_pass_test.go`; boxes `r10r/b1`, apps `shop`, `blog`):
  - `TestCopyUnhealthyOffByDefault`: a copy down 10 min, no rule row → no incident.
  - `TestCopyUnhealthyOneIncidentPerBox`: rule on, N 5; `shop` and `blog` copies on `r10r/b1` down 10 min → one incident `copy_unhealthy@r10r/b1`, two members; one fire after the grouping, naming both by label and the box in "what".
  - `TestCopyUnhealthyBetweenHeartbeatPassesKeeps`.
  - `TestCopyUnhealthyUnreadHubKeeps`: the hub's GET fails one heartbeat pass → no change; the hub really leaves the listing → gone.
  - `TestCopyUnhealthyAppOffRemovesMember`: switched off one minute after a heartbeat pass, incident flapping → member leaves at the next pass; the last leaving closes it with "no further reports".
  - `TestCopyUnhealthyQueuedMessagesGoAsWritten`: a fire naming `shop` queued and held; `shop` switched off; the drain sends it as written (ruling P2-C).
  - `TestCopyUnhealthyFilteredHubCounts`: a fresh heartbeat that `activeStatusRows` drops lists a copy that a second, complete hub reads `down` past N → no fire, and the page names the copy.
  - `TestCopyUnhealthyPerAppOnUnderFleetOff` (round 3 P1-1): fleet row saved off, app row on → fires, and the outbox holds a delivered fire.
  - `TestCopyUnhealthyOneOfTwoRecovers` (round 3 P1-2, as an engine test): `shop` and `blog` firing on one box; `shop` reads running → `shop` leaves the firing members, `blog` stays, the incident stays open.
  - `TestCopyUnhealthyRuleOffSendsClear` (round 3 P1-1): the whole rule switched off with a notified incident open → members leave next pass, and the outbox holds a delivered clear.
  - `TestCopyUnhealthyOffAppListingDropped`: app off, copy unassigned → its listing is dropped after the listing hub's next complete omission.
  - `TestCopyUnhealthyBoxAlertSourceIgnored`: a box alert object carrying a `copy_unhealthy` rule, fleet rule off → no incident.
  - `TestCopyUnhealthyInheritsFleetThreshold`: fleet N 20, app row on with no threshold, copy down 10 min → no fire.
  - `TestCopyUnhealthyRemovedAppNeverRejoins`: `shop` purged (and, separately, unlinked) while `blog` keeps the box incident open → `shop`'s member leaves; over the next two heartbeat passes, with the hub still reading its copy `down` past N, it does not rejoin; `blog` stays.
  - `TestCopyUnhealthyLiveAppsReadFails`: `LiveApps` fails → no member leaves and no new signal; the job fails.
  - `TestCopyUnhealthyMessagesShowLabels`: one-member and two-member fire, update, reminder and clear through the Slack, webhook and email renderers show `<account>/<app> (<host>)` and the box, never a key; the snooze link redeems against the canonical key; the snooze page heading shows the label.
  - `TestCopyUnhealthyListingsSurviveRestart`: a new `Server` on the same db keeps the listing hub; a restarted hub's pre-sync heartbeat and its post-restart `down` under N leave the incident open.
  - `TestEnginePassFiveCycleRequests` extended with a hub reporting copies and a managed fleet with no mail-switched app (the existing fixture pattern in `alertmailer_test.go`): it asserts a copy was judged, and the exact request counts are unchanged.
- [ ] **Step 2: Write the simulation** `TestCopyUnhealthyInvariantSimulation`: 500 seeds × 400 five-minute passes, in memory: the production `heartbeatSignals`-to-`copySignals` builder over generated root heartbeats, then `stepIncidents`, then the listings, with console restarts (state rebuilt from the fake store). 1–2 hubs, the second armed without tunnels (its own per-job ground truth: every copy `down`); 1–6 copies on 1–3 boxes, including one box name in two fleets; hub restarts, pre-sync and stopping heartbeats, swaps inside N, reconnects, unread, stale and oversize heartbeats, wall-clock steps, copies unassigned, a hub leaving the listing. An independent model computes the expected membership each pass from ground truth and spec §3.3; actual firing members (`firingMembers()`) and retained members must each equal it every pass. Safety, from ground truth directly, judged on **entry** and **exit** separately: a copy enters `firingMembers()` only at a reading with `not_running_for` ≥ N from exactly one fresh complete hub for an admitted app; it leaves `firingMembers()` only at a running reading (healthy recovery), a gone (its listing hub's later complete omission, or the hub leaving the listing) or an admission refusal; a member retained during a flap hold is checked against the hold, not as firing. A hub restart never re-applies the threshold to a copy already firing. Deterministic witness: `shop` and `blog` firing on one box, `shop` reads running → `shop` leaves `firingMembers()`, `blog` stays. Liveness: at the first pass whose reading for an admitted copy, listed by exactly one fresh complete hub, is `down`, `failed` or `unknown` with a reported `not_running_for` of at least N, the copy is a firing member. Deterministic witnesses: a copy `starting` at 14 minutes (no fire); the first heartbeat after the 15-minute cap (fire); a repeated cached reading under N (no fire). Under `-short`, 50 seeds.
- [ ] **Step 3:** run `go test ./internal/console/ -run 'TestCopyUnhealthy|TestEnginePassFiveCycleRequests|TestAlertEmitNoteHasNoFormatErrors' -count=1`; expect FAIL. (`TestAlertEmitNoteHasNoFormatErrors` gains `copy_unhealthy@r10r/b1` with keyed members.)
- [ ] **Step 4: Implement** as the Interfaces block says.
- [ ] **Step 5:** Step 3 passes; then `go test ./internal/console/ -count=1`.
- [ ] **Step 6:** commit `console: the alert engine judges copy health per box`.

### Task 6: The Rules page

**Files:**
- Modify: `internal/console/alertpages.go` (`alertRuleRow`, the view, two handlers), `internal/console/templates/ops_alerts.html`, `internal/console/routedecls.go`, `parity/parity.tsv` (row `op-alerts`), `docs/parity.md` (regenerated with `make parity-doc`)
- Test: `internal/console/alertpages_test.go`

**Interfaces:**
- Consumes: Task 0's approved strings (`rules.th.copy_unhealthy`, `rules.off_default.copy_unhealthy`, `rules.apps.*`, `rules.copy.note.*`); Task 3's store; Task 5's `copyDiag`.
- Produces: methodless routes `/fleet/alerts/rules/copy_unhealthy/apps` (fields `account`, `app`, `state` = `on` or `off`, optional `threshold`) and `/fleet/alerts/rules/copy_unhealthy/apps/delete` (`account`, `app`), both through `alertOperatorForm` (POST, operator, CSRF, in that order); the account and app must exist or the form answers `rules.apps.err.unknown`; a threshold outside 3–60 answers `rules.th.err`. Both patterns join the `op-alerts` parity row.
- The card follows the reviewed preview: the rule row (off with no settings row, `rules.off_default.copy_unhealthy` under it), the three notes from `copyDiag` (each only when non-empty), the per-app list (`rules.apps.row.minutes`, `.off`, `.on`) with remove buttons, and the per-app form.
- [ ] **Step 1: Write the failing tests:** the rule shows off with no settings row and the off-by-default note; N outside 3–60 shows `rules.th.err`; an unknown app shows `rules.apps.err.unknown`; on with a threshold, on without one, and off each round-trip and render their row; remove restores the rule's setting; each note renders only with its `copyDiag` list; the signed-out, non-operator, wrong-method and CSRF tests cover both new forms; the parity test passes.
- [ ] **Step 2:** run `go test ./internal/console/ -run 'TestFleetAlerts|TestAlertPages|TestParity' -count=1`; expect FAIL.
- [ ] **Step 3: Implement** with the approved words only.
- [ ] **Step 4:** Step 2 passes; `make parity-doc`; `go test ./internal/console/ ./internal/parity/ -count=1`; screenshot the page at 390 px and desktop against the reviewed preview.
- [ ] **Step 5:** commit `console: copy unhealthy rule card and per-app settings`.

### Task 7: Census, roll notes, branch review

**Files:**
- Create (by the generator): `internal/provision/testdata/plan14-root-reads-app-alerts-1.tsv`, its line in the chain manifest, `docs/superpowers/notes/census-proposal-app-alerts-1.md`
- Create: `docs/superpowers/notes/roll-app-alerts-1.md`

- [ ] **Step 1:** `make census-card`; claims for every changed unit in `internal/edge`, `internal/replicas`, `internal/status`, `internal/host` (none adds a root read) in `$TMPDIR/app-alerts-1790/claims.txt`; `make census-propose NAME=app-alerts-1 CLAIMS=$TMPDIR/app-alerts-1790/claims.txt`; stage all three generated files; `go test ./internal/provision/ -run 'Census|RootRead|Plan14' -count=1` passes.
- [ ] **Step 2:** roll notes: the rule is inert until an operator switches it on; hubs need this release before copies are judged (the page names them); the largest dev hub heartbeat's object size after the dev roll (read-only `aws s3 ls --profile kass s3://carlos-dev-640012953448/status/boxes/`), against the 33,887-byte baseline.
- [ ] **Step 3:** the touched packages in full, `go vet ./...`, `gofmt -l .`, `make code-health`; push; `amadan ci status carlos/platform -branch app-alerts-1790`.
- [ ] **Step 4:** whole-branch review, Astra and Fable on one brief from `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`, three rounds at most; census approved by Astra on #280, recording the unit and envelope verdicts against the reviewed tip.
- [ ] **Step 5:** merge on green with `amadan branch merge carlos/platform app-alerts-1790 -squash -expect <tip>`; report the merge commit to 8a3d302.
