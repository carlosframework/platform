# Member backups, slice 2b: the console reads restore tests — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The console reads every box's `control/verify/<ref>.json`, shows an instance's last accepted restore test in the Backups section's third tile, in the door's `last_test` and in `carlos instances backups`, and gives operators `/fleet/backups` (and its JSON) with the fleet's restore-test evidence per region.

**Plan rev 4 (final, review complete)** (2026-11-12): round 3 (Fable standing in for rate-limited Astra, `FABLE-FINDINGS-plan-2b-R3.md`, READY AFTER FIXES, no P1) applied in place, marked **(R3-N)**; no further plan round. **Rev 3**: Astra plan round 2 (`CODEX-FINDINGS-plan-2b-R2.md`, NOT READY, 1 P1 + 2 P2 + R1-5 partly) applied, marked **(R2-N)**; R1-5's family hit two rounds, so the controller ruled a cut (B-4). Round 3 is the last under AGENTS.md "Stopping rules"; its P2s are fixed without reopening and a fourth round needs Paul. **Rev 2**: Astra plan round 1 (`docs/superpowers/notes/reviews/member-backups/CODEX-FINDINGS-plan-2b.md`, NOT READY, 1 P1 + 6 P2) applied; findings marked **(R1-N)**. Dispositions for both rounds at the end. Opus implements. Per-task review (rule 3, R1-7) only for Tasks 2 and 6 (caches over production storage), 4 (a cache beside a door) and 7 (a security gate); the rest is covered by the whole-branch review. Every review brief carries the round history and the stopping rules.

**Architecture:** One in-memory reader in the console (`verifyReader`) lists `control/verify/` at start, then re-reads a box's record only when its change-index scope `control/verify/<ref>` moves, through a `release.ReadGate` with a 6-hour maximum age, and relists every 6 hours. One acceptance rule decides whether a verdict may be shown for an instance: the verdict's identity equals the instance's current identity, its bracket opened after the instance's `copy_since`, and its box hasn't left the roster for 7 days. The door, the instance page, the CLI and the operator view all go through that rule. Nothing on boxes changes.

**Tech Stack:** Go; `internal/console` (reader, acceptance, door, page, operator view, templates, copy), `cmd/console` (wiring), `internal/backupswords` and the root CLI (`instances_backups.go`) for the shared test line.

**Spec:** `docs/superpowers/specs/2026-11-11-member-backups-design.md` rev 6.1: §1 (`last_test`), §2 (tile 3), §3 (the reader, `copy_since`, acceptance, roster), §4, §8, §9, §12 (verdict validity, dev check). Also the 2a plan's "Notes for slice 2b" (`2026-11-11-member-backups-slice2a.md`, Task 9) and the 2a ledgers in `docs/superpowers/notes/sdd-ledgers/`. Discussion #898.

## Decisions this plan takes (reviewer: challenge any)

- **B-1 `copy_since` is derived from the record, not stamped.** Spec §3 says the console stamps it at restore, move landing and region change. Move closes are written by box-side provision transitions (`MoveClose`, `MoveRolledBackClose`, `MoveRevertClose`, `MoveGuardedAbortComplete`, `OfflineFinish`), so a console-only stamp can't see them, and a stored field would change root-binary code. Every case is already in the record: a completed move changes `Region` (moves refuse the same region), which changes the identity; every move close, done, rolled back or aborted, writes `LastMove.At`; a restore (#658) or recreate is a new record with a new `CreatedAt`, so a new incarnation. So `copySince(rec) = rec.LastMove.At` (zero when nil), and an instance with `rec.Move != nil` shows no verdict. Verdicts exist only from 2a on, and every move since then writes `LastMove`, so no backfill is needed. The spec's "test that fails when a new path appears" is Task 3's inventory of record-field writes.
- **B-2 The JSON door is gated by `apiSystemRoller`** (ops-account owners and `CARLOS_SYSTEM_OPERATORS`), the gate of `GET /api/cli/system/status`. The spec names `apiSystemOperator`, which is the storage-scanning gate (`CARLOS_STORE_OPERATORS`) and refuses with a scanning message.
- **B-3 Owners see passed or failed only.** `last_test` is the newest *decided* verdict the acceptance rule admits, from any box record or from the reader's memory of earlier reads. An `unverified` verdict never appears to owners; it is operator evidence.
- **B-4 `last_test` gains `operators_alerted`** (true only for `failed` when the deployment would deliver `verify_failed`), so the CLI prints the page's "We've been alerted" line from the door alone. **Email connectors only (R2-2, controller ruling):** the assurance counts only a delivery path the console can prove configured without decrypting anything, which is a confirmed email connector (its target is stored in plain) with a sender configured. Slack and webhook connectors are sealed and never earn it, whatever the seal key's state; no shared eligibility check is added. A deployment whose only operator connectors are sealed shows no "We've been alerted".
- **B-5 The roster** (and gone boxes' records, R3-3) is `status/boxes/<ref>.json` (the same label as the verify ref, `metricsBoxLabel`), read by one `ListMod` per relist. A box's last-seen time is the later of that object's modified time and its record's `CheckedAt`; a record whose box was last seen over 7 days ago is dropped: its verdicts leave `For`, and the relist stops re-reading it (nothing deletes `control/verify/<ref>.json`, and group boxes get a new ref on each replacement, so without this N would only grow). A gone ref is read again only when its scope generation moves. Fleet boxes, whose status lives under `fleets/<name>/`, fall back to `CheckedAt` alone.
- **B-6 Seeding (2a note F2-7)** is the reader's in-memory `seen` map: per host, the newest decided verdict it has read and the box it came from. It covers a group host reassigned to another box between the old box dropping it and the new box drilling it. It is re-checked by the acceptance rule on every use and is lost on restart (the new box drills a never-verified host first, so the gap is one night at most). The box-side coverage clock restarting on reassignment is not fixable from the console and stays as 2a left it.
- **B-7 Not reached is not shown (R1-4).** 2a's record has no run identifier, no completion marker and no "not reached" count, and `Merge` keeps an unreached host's earlier verdict unchanged, so the console can't tell which hosts the last run skipped. The operator view shows that figure as not available (Task 0 decides how; the JSON has no field). An exact count needs the drill to publish it (a run id and a reached count in the record), a follow-up for the producer.
- **B-8 §4's "drill is inert"** has no box-side signal (the box status carries no timer state for `carlos-hibernate-verify`). The operator view lists **boxes with sleeping instances** (`status.Box.Routes.Hibernating > 0`) **whose record is missing or older than 36 hours**, which includes every inert box. Its box inventory is its own (R1-3): `status.LoadBoxesComplete` drops status objects older than 24 hours (`internal/status/fleet.go:258-277`), which would hide a box dark for 37 hours, so the view lists `status/boxes/` with `ListMod`, keeps every key modified within 7 days (the roster window of B-5), and reads those bodies. A box whose status is stale (`status.BoxStale`) is shown as such; one not seen for 7 days has left. A true inert flag would need a box status field and the root census; not in 2b.
- **B-9 §4's off-account row** shows "No record" for every region: `control/offsite.json` has no writer and no schema yet (durability §5.5). The exports row waits for 3b.

## Global Constraints

- The console only reads. No box, unit, provision transition or bucket record changes. No new per-box poll, no loop that lists replicas.
- Request budget (spec §9): at start one LIST of `control/verify/` and one GET per record; then one conditional GET per moved scope; every relist (at most every 6 hours) one LIST of `control/verify/`, one `ListMod` of `status/boxes/` and up to N conditional GETs (N = known records). With no change index (`CARLOS_CHANGE_INDEX` unset) or a watch that cannot vouch, only the start read and the relists run: never a per-minute read. **Failures back off to the maximum age (R1-2):** a failed start LIST is next tried at the next relist time; a failed record read is next tried 6 hours later (or at the relist, whichever is first), whatever the gate says; there is no fast retry. A ref found absent (a deleted record whose index scope stays, `changeindex.go:33-37`) is remembered with the generation it was absent at and read again only when that generation moves; the relist's LIST is its only other check.
- `ReadGate` maximum age: exactly 6 hours. Relist period: 6 hours minus up to 10% jitter (never more than 6 hours).
- Acceptance (one function, `acceptVerdict`, used by every surface): `Result` is `passed` or `failed`; `Identity` equals the instance's current identity on all five fields exactly, with `Account`, `App`, `Host` and `Incarnation` non-empty and `Region` allowed to be empty, because the home region is `""` in the console's config, in records and in the drill's identity (`server.go:675-678`, `drillidentity.go:68`) (R2-1); `BracketOpenedAt` is non-zero and strictly after `copySince(rec)`; `rec.Move == nil`; for an instance in the console's own region and only when `s.cfg.HibernateBucket != ""`, `Prefix == activator.HibernatePrefix(s.cfg.HibernatePrefix, host)`, and a verdict refused by this check alone is reported, never silent: logged once per box ref per process and counted per region in the operator view (R3-4); the box was last seen within 7 days; `VerifiedAt` no more than 5 minutes ahead of now. Among accepted verdicts the newest `VerifiedAt` wins; on a tie, `failed` wins.
- A record is ignored (logged once per etag) when it is over 4 MiB, does not parse, has `V != 2`, or its `Box` is not the ref in its key.
- Only instances whose intrinsic class is replicated (`replicaIntrinsic`) get `last_test`; pooled and fleet-placed stay "not shown", as in slice 1.
- Never "backed up", "up to date" or "current" in any shown string; ages and dates only, in UTC as the page's other times are. No ticks, no em dashes, no left-border accents.
- Copy: only strings approved in Task 1, verbatim. The UX pass (Task 0) comes before the copy review.
- Root census: Tasks 4 and 5 change root-binary sources (`internal/backupswords`, `instances_backups.go`). Everything else is console-only (`internal/console`, its templates, `cmd/console`). Overlay `member-backups-2b`, Task 8.
- Local verification: changed packages only, with `-run`. CI runs the full suite. Go cache at its default.
- Commit subjects under 80 characters, body after a blank line, ending `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. One amadan task per plan task on the build branch.

## Review Focus

1. **No records yet** (2a released but no night run, or a deployment with no sleeping hosts): every tile says the slice-1 "not shown yet", the door omits `last_test`, `/fleet/backups` counts every replicated instance as never tested and says the evidence is loaded, with no error. Tests in Tasks 4 and 6.
2. **One bad record among good ones** (oversize, v1, unparseable, `Box` naming another ref): it is skipped and logged, every other box's verdicts still show, and the operator view names the box as unreadable. Test in Task 2.
3. **Two boxes with verdicts for one host** (a double drill on group boxes, or a reassignment): the newest decided verdict shows; a later pass replaces an older fail; the operator view counts the host once. Test in Task 3.
4. **A move back to the original region** (A to B to A): the verdict from before the first move has the same identity again and must stay hidden; the first verdict after the second move's close shows. Test in Task 3.
5. **The change index unarmed or failing for a day**: the reader makes no per-minute requests and still sees a new verdict within 6 hours. Test in Task 2, counting store calls.

## Not in this slice

The exports row (3b); a box-side inert flag (B-8); a not-reached count, which needs the drill to publish a run id and a reached count (B-7); the off-account record's reader (B-9); the 2a follow-up "bare number on the metrics page; all-snoozed message" (Fable T8, its own small change).

---

### Task 0: UX pass in the mockup kit

**Files:** scratch only (`d=$(mktemp -d)` under `$TMPDIR`), nothing committed.

- [ ] **Step 1:** Copy `docs/console-mockup-kit/shell.html` (README there) and mock the instance page's Backups section with the third tile in each state: passed today; passed on an earlier date; failed with "We've been alerted"; failed without it; no accepted test (slice 1's "not shown yet"); and the sections where slice 1 hides the tiles (other region, too large, unavailable). Decide whether the test tile shows when the other two tiles don't; Task 4 implements what you decide. Draft wording from spec §8; the tile leads with the state (one or two words as the value), the date and time as the detail, the "using the copy up to" time only if it reads at a glance.
- [ ] **Step 2:** Mock the `carlos instances backups` output for the same states, as terminal text.
- [ ] **Step 3:** Mock `/fleet/backups` from the operator shell's components (`docs/console-styleguide.md`: `.pagehead`, stat tiles, tables, chips): per region, restore-test tiles (passed in the last 7 days, failed, never tested, oldest test's age, and "not reached last run" in its not-available state, B-7), a short instances-by-class table with "not shown" reasons, the boxes not publishing tests (B-8) with their last record's age, the off-account row (B-9), and a count of tests refused because the console's replica prefix differs from the boxes' (R3-4). States: a healthy region, a region with failures and a quiet box, a partial read (some records unreadable), evidence not loaded yet, no records at all. Failures and quiet boxes show as chips or tile tone, not sentences.
- [ ] **Step 4:** Shoot each at 390 px and 1280 px, light and dark (README step 3). Run the `impeccable` skill's critique and distill passes on them; fix what reads badly, wraps or overflows. The bar: the state is the first thing seen, about a dozen words to understand the screen.
- [ ] **Step 5:** Keep the final HTML for Task 1's preview. Record the layout decisions (which states, tile values, tones, what shows where) as a short list at the top of Task 1's copy JSON (`"layout"` field).

### Task 1: Copy review

**Files:** Create `docs/superpowers/plans/member-backups-slice2b-copy.json`; create `approved_member_backups_2b_copy_test.go` (repo root).

- [ ] **Step 1:** Extract every new string from Task 0's mockups with IDs: `backups.test.passed`, `backups.test.failed`, `backups.test.when` (the date/time detail's pattern), `backups.test.copyupto` (if kept), `backups.test.alerted`, the CLI's test-row forms (`backups.cli.test.*`), and `fleetbackups.*` (rail label, page heading, region heading, every tile label and detail, table headings, class and reason labels, chips, the quiet-box heading and "never", the off-account label and "No record", the prefix-refusal count's label, the partial-read banner, the not-loaded line, the empty-state line). Reused slice 1 strings (`backups.test.label`, `backups.test.none`, the chips) keep their IDs and are not re-reviewed.
- [ ] **Step 2:** Run the copy-review skill with Task 0's HTML as the preview; apply Paul's edits verbatim to the JSON. Delete the scratch directory afterwards.
- [ ] **Step 3:** `TestApprovedMemberBackups2bCopy` via `checkApprovedCopy` (`approved_copy_test.go:71`) with the IDs pinned as a literal (as `approved_member_backups_2a_copy_test.go` does), `t.Skip` until Task 7 lands the last string.
- [ ] **Step 4:** Commit.

### Task 2: The reader

**Files:** Create `internal/console/verifyreader.go`, `internal/console/verifyreader_test.go`; modify `internal/console/server.go` (a `verify *verifyReader` field), `cmd/console/main.go` (start it beside `RunRegionNames`, with `edgesWatch`).

**Interfaces:**
- Produces:
  - `const verifyScopePrefix = "control/verify/"`, `verifyReadMaxAge = 6 * time.Hour`, `verifyRecordMax = 4 << 20`, `verifyRosterGone = 7 * 24 * time.Hour`, `verifyTick = time.Minute`.
  - `type verifyBox struct { Ref string; Rec *dbverify.Record /*nil: unreadable*/; ETag string; ReadAt time.Time; LastSeen time.Time /*B-5*/; Err string }`
  - `type boxVerdict struct { Box string; LastSeen time.Time; V dbverify.Verdict }`
  - `func newVerifyReader(store release.Store, watch *release.ChangeWatch, now func() time.Time) *verifyReader`
  - `func (r *verifyReader) start(ctx context.Context) error`: LIST `control/verify/`, GET each `<ref>.json` whose ref passes `boxself.ValidRef`, `ListMod("status/boxes/")`; sets loaded only on a successful LIST.
  - Attempt scheduling is the reader's own, beside the gate (R1-2): `nextTry map[string]time.Time` per scope and `nextStart time.Time`; `absentAt map[string]uint64` for refs read as absent. A read is attempted only when `gate.Due` says so **and** `now >= nextTry[scope]`; a failed read sets `nextTry[scope] = min(now + verifyReadMaxAge, nextRelist)` and marks the gate `ok=false`; a successful read, a record skipped as bad (its ETag kept, so the next conditional GET is a 304) and an absent answer all mark `ok=true`. A scope in `absentAt` is attempted only when its observed generation differs from the stored one.
  - `func (r *verifyReader) tick(ctx context.Context, now time.Time)`: if not loaded and `now >= nextStart`, `start` (failure: `nextStart = nextRelist`); if the watch is non-nil and `Usable()`, for every known ref and every `control/verify/<ref>` scope in `watch.Observed()` not yet known, `gate.Due(scope, now)` and, when due, one conditional read (`GetIfChanged` with the held ETag; plain `Get` when the store isn't a `ConditionalGetter`), then `gate.Mark(scope, gen, now, ok)`; when the relist is due, `relist`.
  - `func (r *verifyReader) relist(ctx context.Context, now time.Time)`: LIST, drop refs no longer listed, conditional-read every listed ref except gone ones (B-5: last seen over 7 days ago; kept in a `gone map[string]uint64` with the scope generation at the time, and read again only when that generation moves) (R3-3), marking the gate, refresh the roster, prune `seen` entries whose `VerifiedAt` is over 30 days old, draw the next relist time.
  - `func (r *verifyReader) Loaded() bool`, `func (r *verifyReader) For(host string) []boxVerdict` (every box's verdict for host plus the `seen` entry, B-6), `func (r *verifyReader) Boxes() []verifyBox` (a copy, for the operator view).
  - `Server.verify` is an `atomic.Pointer[verifyReader]` (R2-3). `func (s *Server) StartVerifyReader(ctx context.Context, watch *release.ChangeWatch)`: no-op when `s.cfg.Releases == nil` or `s.cfg.HostClaim`; else builds the reader, stores it in `s.verify` **synchronously**, then starts the goroutine that runs `tick` every `verifyTick` under `instanceStoreTimeout` until ctx ends. The goroutine touches only the reader's own mutex-guarded state; every user loads the pointer with `s.verify.Load()`.
- The host index (`host -> []boxVerdict`) and `seen` are rebuilt under the reader's mutex on every record change; `For` takes a read lock and copies.

- [ ] **Step 1: Failing tests** (a `release.NewDirStore(t.TempDir())` wrapped in a counting store; records written with `dbverify.Publish`; a fake clock):
  - `TestVerifyReaderStartReadsEveryRecord`: three boxes' records; after `start`, `For(host)` returns each box's verdict; exactly one LIST of `control/verify/`, three GETs, one `ListMod`.
  - `TestVerifyReaderRereadsOnlyMovedScope`: bump one box's scope; the next tick reads that record once (conditional) and no other.
  - `TestVerifyReaderMaxAgeRereadsLostBump`: overwrite a record without its index bump; within 6 hours of fake time it is re-read and the new verdict is seen (spec §12).
  - `TestVerifyReaderNoWatchNoPerMinuteReads` (Review Focus 5): nil watch, then a watch whose index read fails; 6 hours of one-minute ticks make zero reads between relists; the relist sees a changed record.
  - `TestVerifyReaderFindsNewBoxFromIndex`: a new box's first publish appears in `watch.Observed()`; it is read on the next tick, before any relist.
  - `TestVerifyReaderDropsDeletedAndGoneBoxes`: a record deleted from the bucket leaves at the relist; a box whose status object and record are both over 7 days old has no verdicts in `For`; a fleet box with no status object but a fresh `CheckedAt` keeps them.
  - `TestVerifyReaderSkipsBadRecords` (Review Focus 2): oversize, v1, unparseable, and `Box` mismatching the key: each skipped with `Err` set in `Boxes()`, the good records still served.
  - `TestVerifyReaderPublishedSafely` (R2-3, R3-2, run with `-race`): `StartVerifyReader` while goroutines loop over `s.verify.Load()` and, when non-nil, `For` and `Loaded`; no race report, and every load after `StartVerifyReader` returns is non-nil. (The door-level race witness is in Task 4, which creates `last_test`.)
  - `TestVerifyReaderStopsReadingGoneBoxes` (R3-3): a box whose status object and record are both 8 days old; across four relists (24 hours) its record gets no GET while its scope generation is unchanged, and one GET after its scope moves.
  - `TestVerifyReaderSeedsReassignedHost` (B-6): box A's record has a pass for H; A's next record drops H; `For(H)` still returns A's pass from `seen`; after B publishes a newer verdict, `For(H)` returns both (which one wins is Task 3's `TestPickTestNewestWins`, R3-2).
  - `TestVerifyReaderRelistNeverLaterThanSixHours`: 1,000 drawn relist periods all in (5h24m, 6h].
  - `TestVerifyReaderFailedStartBacksOff` (R1-2): the first LIST fails; 5 hours of one-minute ticks make no further request; the next relist time retries and loads.
  - `TestVerifyReaderFailedGetBacksOff` (R1-2): one record's GET fails on every try while its scope keeps moving; over 12 hours of ticks it is tried at most three times (start, then 6-hour spacing), and other boxes' moved scopes are still read.
  - `TestVerifyReaderDeletedScopeNotPolled` (R1-2): a record deleted after its scope was bumped (the index keeps the entry); one GET finds it absent; 12 hours of ticks with an unchanged generation make no GET for it; a later bump of that scope reads it once.
- [ ] **Step 2:** `go test -race ./internal/console -run 'VerifyReader'` → FAIL.
- [ ] **Step 3:** Implement. Wire `srv.StartVerifyReader(context.Background(), edgesWatch)` (not in a `go` statement) in `cmd/console/main.go` after `RunRegionNames` and before the server starts listening.
- [ ] **Step 4:** `go test -race ./internal/console ./cmd/console -run 'VerifyReader'` → PASS.
- [ ] **Step 5:** Commit.

### Task 3: Acceptance, `copy_since` and the path inventory

**Files:** Create `internal/console/verifyaccept.go`, `internal/console/verifyaccept_test.go`, `internal/console/copysince_paths_test.go`.

**Interfaces:**
- Consumes: `boxVerdict`, `verifyReader.For` (Task 2).
- Produces:
  - `func verifyIdentityOf(rec provision.Record) (dbverify.Identity, bool)`: `{rec.Account, rec.App, rec.Host, rec.Region, provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)}`; false on an `Incarnation` error or an empty `Account`, `App` or `Host`; `Region` may be `""` (home, R2-1).
  - `func copySince(rec provision.Record) time.Time` (B-1).
  - `func acceptVerdict(rec provision.Record, ownRegion, ownPrefix string, bv boxVerdict, now time.Time) (ok, prefixOnly bool)` (the Global Constraints rule; `ownPrefix` is "" for another region's instance and when `s.cfg.HibernateBucket == ""`, which skips the prefix check; `prefixOnly` is true when the prefix check is the only rule that refused it, R3-4).
  - `func pickTest(rec provision.Record, ownRegion, ownPrefix string, cands []boxVerdict, now time.Time) (v dbverify.Verdict, box string, ok, prefixRefused bool)`: newest accepted, failed on a tie; `prefixRefused` when nothing was accepted and some candidate was refused by the prefix check alone.
  - `func (s *Server) acceptedTest(rec provision.Record, now time.Time) (v dbverify.Verdict, ok, prefixRefused bool)`: `pickTest` over `s.verify.Load().For(rec.Host)`; false when the reader is nil or not loaded; a prefix refusal is logged once per box ref per process. It is the **only** way any surface, the operator view included, picks an instance's test (R2-4).

- [ ] **Step 1: Failing tests:**
  - `TestVerifyIdentityMatchesBracket`: for a sleeping instance record in a `DirStore`, `verifyIdentityOf(rec)` equals `dbreads.CaptureIdentity(ctx, store, rec.Region, ...)`'s identity field for field, for a named region and for the home region (`Region: ""`, R2-1).
  - `TestAcceptVerdictTable`: one row each, accepted or not: passed and failed accepted; unverified refused; another incarnation (recreate, same and other account); another region; a home-region verdict (`Region: ""`) for a home-region record accepted (R2-1), and refused for a record in a named region and vice versa; an empty account, app, host or incarnation refused; bracket equal to `LastMove.At` refused, one second after accepted; `rec.Move != nil` refused; own-region prefix mismatch refused with `prefixOnly` true, other-region prefix ignored, and no prefix check when `HibernateBucket` is empty (R3-4); box last seen 7 days and one second ago refused; `VerifiedAt` 6 minutes ahead refused.
  - `TestCopySinceEveryMoveOutcome`: `LastMove` done, rolled_back and aborted each hide a verdict whose bracket opened before `At`.
  - `TestMoveThereAndBackHidesOldVerdict` (Review Focus 4).
  - `TestRestoreIsNewIdentity` (R3-5): drive the real restore through `handleAPIInstanceCreate` with the restore door's fixture (`newDoorFx`, `d.leaveReplica`, `d.restore`, as `TestRestoreRoundTrip` in `restore_door_test.go:189` does); bind a verdict to the original record's identity (read when the fixture creates it, before the delete); `acceptVerdict` refuses it against the restored record read back from the store, and accepts one bound to the restored record's identity.
  - `TestPickTestNewestWins` (Review Focus 3): fail at T1 and pass at T2 on two boxes shows the pass; a tie shows the fail; a seen-only verdict loses to a newer record verdict.
  - `TestCopySincePathInventory` (spec §3, "a test that fails when a new one appears"; R1-6): with `golang.org/x/tools/go/packages` (as `recordcreators_guard_test.go` does), load the module's non-test packages and run `scanCopyPaths(pkgs) map[string]map[string]int` (kind -> enclosing func -> count), which finds four kinds of site: (1) `field`: an assignment, tuple assignments included, whose left side is a field `LastMove`, `Region`, `CreatedAt`, `Account`, `App` or `Host` of a `provision.Record` value or pointer; (2) `literal`: every composite literal of type `provision.Record`, keyed or not, by value or `&` (the create path's `apiinstances.go:2165` is one); (3) `whole`: every assignment whose left side has type `provision.Record` (`*rec = x`, `rec = other`); (4) `write`: every call of `provision.WriteRecord`, `provision.UpdateRecord`, `provision.CreateRecord` and `provision.CreateRecordReplica`, the record-writing entry points. Pin the result, each entry with a comment saying why it needs no new `copy_since` source (a move close writing `LastMove`, a move flip of `Region`, a create that gives a new `CreatedAt`, or not a copy change). A new site fails with its position and asks the author to classify it and extend `copySince` if it starts a new copy.
  - `TestScanCopyPathsFindsEveryForm` (R1-6): a fixture package supplied through `packages.Config.Overlay` (never on disk) holds one site of each kind (a field write, a tuple write, a keyed and an unkeyed literal, `&provision.Record{}`, a whole-record assignment through a pointer, a `WriteRecord` call); `scanCopyPaths` reports each exactly once.
- [ ] **Step 2:** `go test ./internal/console -run 'VerifyIdentity|AcceptVerdict|CopySince|ScanCopyPaths|MoveThereAndBack|RestoreIsNewIdentity|PickTest'` → FAIL.
- [ ] **Step 3:** Implement. Build the inventory by running the test once and classifying every site it prints; none may be pinned unclassified.
- [ ] **Step 4:** Same command → PASS.
- [ ] **Step 5:** Commit.

### Task 4: `last_test` in the door, the shared words and the tile (root: `internal/backupswords`)

**Files:** Modify `internal/backupswords/words.go`, `display.go`, `display_test.go`; `internal/console/backups.go` (`backupsView.LastTest`), `apibackups_test.go`, `instancepage.go` (`backupsSection` test fields), `instancecopy.go`, `templates/app_instance.html`, `instancepage_test.go`.

**Interfaces:**
- Consumes: `acceptedTest` (Task 3); Task 1's strings.
- Produces:
  - `type backupsTest struct { Result string; At time.Time; CopyWrittenAt *time.Time; OperatorsAlerted bool }`, JSON keys `result`, `at`, `copy_written_at` (omitempty), `operators_alerted` (omitempty); `backupsView.LastTest *backupsTest`, key `last_test` (omitempty). `At` is `VerifiedAt`, `CopyWrittenAt` is `WrittenAt` when non-zero.
  - `backupsFor` fills `LastTest` after the memo load, never inside it (the memo keeps only the position), for every record `replicaIntrinsic` calls replicated, in any region.
  - `func (s *Server) verifyAlertsReach() bool` (R1-5, R2-2): true only when the alert engine runs here (`!s.cfg.HostClaim`, `s.cfg.Releases != nil`), the `verify_failed` rule's effective setting in `alertScopeFleet` is enabled, and `alertRuleConnectors` leaves at least one connector of kind `alertConnectorEmail` that is also not suspended, not needing re-entry and not unsubscribed, while a sender exists (`s.sendFederated != nil || s.consoleMail != nil`, the two paths `deliver` uses, `delivery.go:41-77`). Sealed kinds (Slack, webhook) never count (B-4). No probe and no `alertTarget` call (it marks connectors). Any store error, or anything unknown, is false. Cached for one minute. Local to this feature; not a shared eligibility check.
  - `backupswords.Input.Test *TestInput` with `type TestInput struct { Result string; At time.Time; CopyWrittenAt *time.Time; Alerted bool }`; `Display` gains `TestValue, TestDetail, TestNote string; TestGap bool` (TestGap: failed, warning tone). No test: `TestValue` is the unknown dash and `TestDetail` is `TestNone`, as today. Whether the tile shows without the other two is Task 0's decision, carried as a `Display` field Show sets.
  - Constants for Task 1's `backups.test.*` strings in `words.go`.

- [ ] **Step 1: Failing tests:**
  - `TestVerifyAlertsReach` (R1-5): false with a confirmed email connector but no sender; false with only a webhook or Slack connector, whether or not a seal key is loaded (R2-2); false with the rule disabled, with a suspended or unsubscribed connector, and on a store error; true with a confirmed email connector and `consoleMail` set.
  - `TestShowRestoreTest` (backupswords): passed today, passed on an earlier date and an earlier year, failed with and without `Alerted`, no test; values, details, note and tone per Task 1; the forbidden-words loop of `TestShowEveryClassAndReason` extended to every new field.
  - `TestBackupsDoorRacesReaderStart` (R3-2, run with `-race`): the backups door called in a loop from several goroutines while `StartVerifyReader` runs; no race report.
  - `TestAPIInstanceBackupsLastTest` (console, through the real router and gate, spec §12): a published passing record gives `last_test` with `result`, `at`, `copy_written_at`; a failing one adds `operators_alerted` only with a deliverable connector; no record or an unaccepted verdict omits the key; pooled and fleet records never carry it; a home-region instance (`Region: ""` on the record and in the console's config) with a home-region verdict gets `last_test` (R2-1).
  - `TestBackupsLastTestNotMemoised`: a door call, then a new record read by the reader, then a second call within 5 minutes: the second shows the new test.
  - `TestInstancePageBackupsRestoreTest`: the rendered section shows each state; Review Focus 1's no-records case shows the slice-1 "not shown yet"; the section contains no forbidden word.
- [ ] **Step 2:** `go test -race ./internal/backupswords ./internal/console -run 'ShowRestoreTest|ShowEvery|APIInstanceBackups|BackupsLastTest|BackupsDoorRaces|InstancePageBackups|VerifyAlertsReach'` → FAIL.
- [ ] **Step 3:** Implement. Styleguide classes only; the failed tone is the existing warning chip or tile class Task 0 chose.
- [ ] **Step 4:** Same command plus `TestConsoleStyleguideClassesExist` → PASS.
- [ ] **Step 5:** Commit.

### Task 5: The test row in `carlos instances backups` (root)

**Files:** Modify `instances_backups.go`, `instances_backups_test.go`; CLI goldens if `TestCLIGolden` covers this output.

**Interfaces:**
- Consumes: `backupsTest`'s JSON (Task 4), `backupswords.TestInput`/`Display` (Task 4).
- Produces: `backupsJSON.LastTest *struct{ Result string; At time.Time; CopyWrittenAt *time.Time; OperatorsAlerted bool }` (JSON tags as the door's); `printBackups` passes it as `Input.Test` and prints the test row from `TestValue`/`TestDetail`, and `TestNote` under the rows when set.

- [ ] **Step 1: Failing tests:** extend `TestInstancesBackupsPrintsLines` with passed, failed-and-alerted and absent `last_test`; `TestInstancesBackupsJSON` unchanged (body verbatim).
- [ ] **Step 2:** `go test . -run 'TestInstancesBackups|TestCLIGolden'` → FAIL.
- [ ] **Step 3:** Implement; re-record goldens only for this command's output.
- [ ] **Step 4:** Same command → PASS. Cross-compile: `GOOS=darwin go build .` and `GOOS=windows go build .`.
- [ ] **Step 5:** Commit.

### Task 6: The operator view's data

**Files:** Create `internal/console/fleetbackups.go`, `internal/console/fleetbackups_test.go`.

**Interfaces:**
- Consumes: `replicaIntrinsic` (slice 1), `s.acceptedTest` (Task 3) for every instance's test, so owner and operator views pick from the same candidates, `seen` included (R2-4); `verifyReader.Boxes`/`Loaded` (Task 2) for box diagnostics only (quiet and unreadable boxes, B-8), `s.recordWalkStore` + `provision.ListAllRecordsTolerant`, `release.ModLister` and `status.Box`/`status.BoxStale` (B-8), `regionlabel.ForCode`.
- Produces:
  - `type fleetBackupsView struct { GeneratedAt time.Time; Loaded, Complete bool; Regions []fleetBackupsRegion }`
  - `type fleetBackupsRegion struct { Region, Label string; Classes fleetBackupsClasses; Tests fleetBackupsTests; QuietBoxes []fleetBackupsBox; UnreadableBoxes []string; PrefixRefused int /*R3-4*/; Offsite string /*"no_record", B-9*/ }`
  - `type fleetBackupsClasses struct { Replicated int; NoCopy, NotShown map[string]int /*reason -> count*/ }`
  - `type fleetBackupsTests struct { PassedWeek, Failed, NeverTested int; OldestAt *time.Time }`, over replicated instances only; `Failed` and `PassedWeek` from each host's `acceptedTest`; `NeverTested` is none; `OldestAt` the oldest accepted test's `VerifiedAt`. No not-reached count (B-7).
  - `func loadBoxInventory(ctx context.Context, s release.Store, now time.Time) (boxes []status.Box, complete bool, err error)` (R1-3): `ListMod("status/boxes/")`, keep keys modified within 7 days, newest first, at most 200 (more: `complete` false), each body at most 1 MiB and parsed as `status.Box`; a failed or skipped read sets `complete` false. A store that isn't a `ModLister` falls back to `List` and keeps every key.
  - `type fleetBackupsBox struct { Box, Name string; LastRecord *time.Time; StatusStale bool }`: B-8; `StatusStale` is `status.BoxStale(b, now, status.SnapshotPeriod)`.
  - `func (s *Server) fleetBackups(ctx context.Context, now time.Time) (fleetBackupsView, error)`, memoised 5 minutes (one build in flight; the `backupsMemo` shape).
- JSON keys are the field names in snake case (`generated_at`, `passed_week`, `oldest_at` omitempty, `quiet_boxes`, `last_record`), since the system door serves this struct as is.
- Regions are keyed in the records' vocabulary, home = `""` (R3-1): an instance's `rec.Region` and a verdict's `Identity.Region` as they are; a box's `status.Box.Region` (operator-set `STATUS_BOX_REGION`, which may name the home) through `s.homeRegionIn(b.Region)`, as `teamfloor.go:99` does; a record ref with no status object (a fleet box) goes under its verdicts' `Identity.Region`. Labels through `regionlabel.ForCode(code, s.regionHome(), s.regionNames())`. `PrefixRefused` counts replicated instances whose `acceptedTest` reports `prefixRefused`.

- [ ] **Step 1: Failing tests:**
  - `TestFleetBackupsCountsPerRegion`: two regions; records of every class and reason; verdicts passed (3 days old), passed (9 days old), failed, unverified, and none; expect the counts and `OldestAt`; the JSON has no not-reached key. One of the two regions is the home region (`Region: ""` on records, verdicts and the console's config) and its tested instances are counted as tested, not never tested (R2-1).
  - `TestFleetBackupsAgreesWithOwnerOnReassignedHost` (R2-4): box A passes host H, then A's next record drops H before B tests it; after the memo is rebuilt, the door's `last_test` for H is A's retained pass and `/fleet/backups` counts H as passed, not never tested; after B publishes a newer fail, both show the fail.
  - `TestFleetBackupsQuietBoxes`: four boxes: sleeping instances and a 37-hour-old record; sleeping instances and no record; sleeping instances and a fresh record; no sleeping instances and no record. Only the first two are listed, with `LastRecord` set for the first and nil for the second. A fifth case (R3-1): a home box whose status names the home region by its name is listed under the home region entry (`""`), beside that region's instances, never under a second entry.
  - `TestFleetBackupsCountsPrefixRefusals` (R3-4): a console whose `HibernatePrefix` differs from the boxes' counts the own-region instances under `PrefixRefused`, and the page shows that count (Task 7).
  - `TestFleetBackupsDarkBoxStillListed` (R1-3): a box whose status object and verify record are both 37 hours old, with sleeping instances, is listed with `StatusStale` true; one whose status object is 8 days old is not.
  - `TestFleetBackupsNoRecordsYet` (Review Focus 1): reader loaded, no records: every replicated instance is never tested; `Loaded` true.
  - `TestFleetBackupsNotLoaded`: reader not loaded: `Loaded` false and no test counts.
  - `TestFleetBackupsPartial`: an unreadable record, a failed status read or an incomplete record walk sets `Complete` false and names the unreadable box.
  - `TestFleetBackupsMemoised`: two calls within 5 minutes walk records once.
- [ ] **Step 2:** `go test ./internal/console -run 'FleetBackups'` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** PASS.
- [ ] **Step 5:** Commit.

### Task 7: `/fleet/backups` and `GET /api/cli/system/backups`

**Files:** Create `internal/console/templates/fleet_backups.html`, `internal/console/fleetbackups_page.go`, `internal/console/fleetbackups_page_test.go`; modify `internal/console/routedecls.go`, `internal/console/opshell.go` (`opRail` gains `{Key: "backups", Href: "/fleet/backups", Label: <Task 1's rail label>}`), `parity/parity.tsv` (row `op-backups`, status `operator`, console `GET /fleet/backups`), then `make parity-doc`; remove Task 1's skip.

**Interfaces:**
- Consumes: `fleetBackups` (Task 6).
- Produces: `func (s *Server) handleFleetBackups(w, r)` behind `operatorOnly`, rendered with `s.opPage(addr, raw, "backups")`; `func (s *Server) handleAPISystemBackups(w, r)` behind `apiSystemRoller` (B-2), declared `{Pattern: "GET /api/cli/system/backups", Kind: kindCLI, Allow: svcrole.Set{}}`, writing `fleetBackupsView` as JSON.

- [ ] **Step 1: Failing tests:**
  - `TestFleetBackupsPageOperatorOnly`: a member gets what `operatorOnly` gives every non-operator; an operator gets 200.
  - `TestFleetBackupsPageStates`: healthy, failures with a quiet box, partial, not loaded, no records: each shows Task 0's layout and Task 1's strings; the page's `<main>` content contains no forbidden word (scan only inside `<main>`: the shell has `aria-current`).
  - `TestAPISystemBackupsGate` (R1-1, through the real router, so `cliGateRefused` runs first, `authcli.go:504-545`): anonymous 401; a service credential 403 (the closed-door refusal); a signed-in person who is neither an ops owner nor a system operator 404; a system operator and an ops owner 200 with the JSON.
  - `TestAPISystemBackupsMatchesPage`: the JSON is the view the page rendered.
- [ ] **Step 2:** `go test ./internal/console ./internal/parity . -run 'FleetBackupsPage|APISystemBackups|RouteDecls|EveryCLIDoor|ParityCLIPaths|CLIProjection|ApprovedMemberBackups2b'` → FAIL.
- [ ] **Step 3:** Implement. Add the door to any other route table those tests name.
- [ ] **Step 4:** Same command plus `TestConsoleStyleguideClassesExist` → PASS.
- [ ] **Step 5:** Commit.

### Task 8: Census, branch close, release and dev check

- [ ] **Step 1:** Root census: `make census-card`; write `docs/superpowers/notes/census-claims-member-backups-2b.txt` (the `backupswords` display and words units, the CLI's `printBackups`/`backupsJSON`; no new reads); `make census-propose NAME=member-backups-2b CLAIMS=<file>`; post on #280; wait for the other-family reviewer's approval; commit the overlay, chain line and card. The record-write census is untouched (the console writes no record); confirm `go test ./internal/provision -run TestPlan9B8RecordWriteCensus` still passes.
- [ ] **Step 2:** Changed packages only: `go test -race ./internal/backupswords ./internal/console ./internal/parity ./cmd/console . -run 'VerifyReader|VerifyIdentity|AcceptVerdict|CopySince|ScanCopyPaths|VerifyAlertsReach|MoveThereAndBack|RestoreIsNewIdentity|PickTest|ShowRestoreTest|ShowEvery|APIInstanceBackups|BackupsLastTest|BackupsDoorRaces|InstancePageBackups|InstancesBackups|CLIGolden|FleetBackups|APISystemBackups|RouteDecls|EveryCLIDoor|ParityCLIPaths|CLIProjection|ApprovedMemberBackups|StyleguideClasses|Plan14'`. Push; `amadan ci status -branch <name>` green.
- [ ] **Step 3:** Whole-branch Astra review under AGENTS.md "Stopping rules": it stops at the first round with no P1, whose P2s are fixed without reopening; a fourth round needs Paul. The brief carries the plan's round history (plan round 1 NOT READY, rev 2) and the per-task reviews' outcomes.
- [ ] **Step 4:** Release and roll, dev first, after 2a's release (2b reads what 2a writes). Dev check (spec §12): after one night, a dev instance on a box with sleeping hosts shows its restore test on the page, in the door and in the CLI, with the same time; `/fleet/backups` counts match the boxes' records; move a dev instance to another region and back: its tile shows "not shown yet" until the next night's test. Report on #898; ask Paul before the flagship roll.

## Astra plan round 1: dispositions

`docs/superpowers/notes/reviews/member-backups/CODEX-FINDINGS-plan-2b.md`, NOT READY. Every citation checked against the code before applying.

| # | Sev | Finding (fault family) | Disposition |
|---|---|---|---|
| R1-1 | P1 | The system door's gate test expects 404 where `cliGateRefused` answers 401 and 403 first (router and authorization-test contract) | Accepted: `authcli.go:504-545` confirmed. Task 7's test expects 401 anonymous, 403 service, 404 non-operator person, 200 operator. |
| R1-2 | P2 | Failed starts and failed reads retry every minute; deleted refs stay in the index forever (bounded background requests) | Accepted, with the controller's ruling: failures back off to the 6-hour maximum age, no fast retry. `changewatch.go:233` and `changeindex.go:33-37` confirmed. Reader keeps its own attempt schedule and absent-ref generations; three counting tests added (Task 2). |
| R1-3 | P2 | `LoadBoxesComplete` drops status older than 24 hours, hiding a 37-hour-dark box (missing evidence must stay visible) | Accepted: `fleet.go:258-277` confirmed. Own 7-day `ListMod` inventory with a stale-status flag (B-8, Task 6), and a 37-hour test. |
| R1-4 | P2 | The 12-hour not-reached inference is wrong when runs are close together (operator counts follow recorded evidence) | Accepted: `Merge` keeps unreached hosts' verdicts (`dbverify.go:213-228`) and the record has no run id. Count cut and shown as not available; producer follow-up listed (B-7). |
| R1-5 | P2 | `verifyAlertsReach` ignores sender and seal-key prerequisites (truthful alert-delivery assurance) | Accepted: `delivery.go:41-77` and `alertnotify.go:696-711` confirmed. Deliverability per connector kind, no probes, unknown is false; negative tests (Task 4). |
| R1-6 | P2 | The path inventory misses composite literals and whole-record writes (complete copy-change path coverage) | Accepted: `apiinstances.go:2165` confirmed. Inventory covers field writes, literals, whole-record assignments and the record-write entry points, with an overlay fixture proving each form is found (Task 3). |
| R1-7 | P2 | Per-task review of every task contradicts the stopping rules (bounded review process) | Accepted: AGENTS.md rules 1 and 3 applied. Per-task review only for Tasks 2, 4, 6 and 7; round history and stopping rules carried in every brief (header, Task 8). |

## Astra plan round 2: dispositions

`docs/superpowers/notes/reviews/member-backups/CODEX-FINDINGS-plan-2b-R2.md`, NOT READY. R1-1 to R1-4, R1-6 and R1-7 resolved.

| # | Sev | Finding (fault family) | Disposition |
|---|---|---|---|
| R2-1 | P1 | Acceptance refuses every home-region verdict because the home region is `""` (identity vocabulary compatibility) | Accepted: `server.go:675-678` and `drillidentity.go:68` confirmed. `Region` may be empty with exact equality; the other four fields stay non-empty. Home-region witnesses in identity capture and acceptance (Task 3), the real door (Task 4) and fleet counts (Task 6). |
| R2-2 (R1-5 partly) | P2 | A wrong-key sealed target can still earn "We've been alerted"; second round in truthful alert-delivery assurance | Accepted as a cut (AGENTS.md stopping rule 2; controller ruling, Astra's recommendation): `alertnotify.go:708` confirmed. Only confirmed email connectors with a sender configured earn the assurance; sealed connectors never do; no shared eligibility check (B-4, Task 4). `operators_alerted` stays, because the email path needs no decryption. |
| R2-3 | P2 | `s.verify` published from a goroutine without synchronization (safe publication of shared state) | Accepted: `atomic.Pointer`, set synchronously by `StartVerifyReader` before the goroutine starts and before the server listens; `-race` test (Task 2). |
| R2-4 | P2 | Fleet counts use different candidates from the owner view (consistent evidence across surfaces) | Accepted: the operator view picks each instance's test through `acceptedTest`; `Boxes` is for box diagnostics only; reassigned-host test compares both surfaces (Task 6). |

## Round 3 (Fable, standing in for Astra): dispositions

`docs/superpowers/notes/reviews/member-backups/FABLE-FINDINGS-plan-2b-R3.md`, READY AFTER FIXES, no P1; R2-1 to R2-4 resolved. Applied in place; review complete (AGENTS.md stopping rule 1).

| # | Sev | Finding (fault family) | Disposition |
|---|---|---|---|
| R3-1 | P2 | Task 6 joins boxes by `status.Box.Region`, which can name the home where records use `""` (identity vocabulary compatibility, second round) | Accepted with the controller's choice of Fable's second fix, not the cut: `agent.go:4821`, `teamfloor.go:99` and `apiinstancemove.go:323` confirmed. Regions keyed in the records' vocabulary; boxes through `s.homeRegionIn`; a home box naming the home is tested (Task 6). |
| R3-2 | P2 | Task 2's race test calls code Tasks 3 and 4 create (task order) | Accepted: Task 2 races only `s.verify.Load()`, `For` and `Loaded`; the door-level race test moved to Task 4. Whole order re-checked: Task 2's reassigned-host test no longer asserts Task 3's selection (moved to `TestPickTestNewestWins`); every other task consumes only earlier tasks. |
| R3-3 | P3 | Gone boxes' records are re-read every 6 hours forever (bounded background requests) | Accepted: `dbverify.go:325` and `movespass.go:577` confirmed (per-host removal only). Gone refs are skipped at relist and read only on generation movement; counting test (Task 2, B-5). |
| R3-4 | P3 | The plan's own-region prefix check fails closed silently | Accepted: applied only with `HibernateBucket` set; refusals logged once per box and counted per region on `/fleet/backups` (Global Constraints, Tasks 3, 6, 0, 1). |
| R3-5 | P3 | `TestRestoreIsNewIdentity` uses a hand-built record | Accepted: driven through the real restore door with `restore_door_test.go`'s fixture (Task 3). |
