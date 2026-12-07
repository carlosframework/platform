# Managed fleets 2c-lite: many boxes, removal, lost boxes Implementation Plan

> **For agentic workers:** Follow the controller's execution contract task-by-task; implementers do not spawn subagents. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A managed fleet runs several boxes safely (later boxes adopt the fleet key, the hub never sends unlabelled traffic to a joining box, partial failure keeps ready boxes and says why), and a member can remove a box or a whole fleet through drain, identity-checked terminate and detach with the bucket kept; a box killed outside the console is confirmed gone on evidence, orphans are reported hourly, root maintenance ignores a stray group marker on managed boxes, and the console IAM grant fits the first target deployment.

**Architecture:** Two parallel tracks on one branch. Box track: the registry exposes which managed channels are held (joining or being removed) and the hub's unlabelled fallback skips them (routing hygiene); a console-signed hold travels the existing probe path to the box, whose root commits it as a second systemd condition on every workload unit, so no workload can start afterwards, and whose heartbeat then carries the hold id (Paul's rule 21); the one-box harness becomes an n-box world that proves three-box readiness, later-box key adoption and partial failure; launch rejections carry a fixed provider-neutral reason. Console track: a ready box leaves `ready` only through a durable `removal` stamp in the managed row's `launch` blob, which re-establishes the registry identity (`present`) so cleanup revokes and detaches as it does for failed boxes; the remove doors drain through 1b's `drainBox`, send the box its hold once no record names it, wait up to 15 minutes for a heartbeat that carries this removal's hold id, zero workload units in root's systemd view and zero registry counts (Paul's rule 21, superseding rule 17's hub acknowledgement), then reuse 2b-1's identity-checked terminate and rule-4 confirmation on a short schedule. A fleet removal first sets a durable gate on the managed fleet row that every placement write checks in its own SQL statement. A heartbeat-silent ready box is suspected by the relabel pass and confirmed only by the exact persisted cloud ID observed `terminated`, or by an operator after a fresh lookup; a confirmed box moves its labelled records itself before it is detached, so recovery works with one survivor. A report-only hourly sweep lists each configured region once. Root apply reads the root-owned managed identity once per process. The module moves the managed grant to customer-managed policies and gives the managed boundary its own name.

**Tech Stack:** Go, SQLite (JSON fields in the existing `managed_boxes.launch` blob; one additive column `managed_fleet_storage.removing` through the existing `ALTER TABLE ... ADD COLUMN` list in `migrateManaged`, 2b2 managedstore.go:118-122), OpenTofu (`infra/modules/region-host`), AWS SDK v2 only inside `internal/awsmanaged`, `compute.Fake`/`fleetstore.Fake`, the 2b-2 one-box harness.

**Spec:** `docs/superpowers/specs/2026-10-28-managed-fleets-design.md` §4 Phase 2 (member experience, Removal, "a box that is lost for good") and "Phase 2 addendum (Paul, 2026-11-01)" P2, §6 request budget, §7 switch-on, §8 acceptance 1, 3, 4, 6, 8. Rulings: `/home/paulca/.cache/managed-fleets-2b-notes/decisions.md` (all; rules 14-16 set this plan's scope and process; rules 17-19, Paul 2026-11-10, settle D1 and the first target; rule 21, Paul 2026-11-25, settles the removal proof and supersedes rule 17's hub acknowledgement; rule 20 schedules the IAM follow-up Task 10 checks for). Recon: `/home/paulca/.cache/managed-fleets-2c-notes/recon.md` (§0 headlines, §1 B1-B4, §2 C1-C5, §3 IAM, §5, §6, §7). The first target deployment's read-only preflight (kept outside the repo) supplies T10's two blockers. Predecessors: `docs/superpowers/plans/2026-11-08-managed-fleets-2b2-box-side.md` (on branch `managed-fleets-2b2`) "Deferred to 2c/2d"; 2a plan :929-931.

Source baseline: the 2b-2 tip `93880d22` (branch `managed-fleets-2b2`) for every file 2b-2 touches (`managedworker.go`, `managedstore.go`, `managedview.go`, `edge.go`, `group_maintenance.go`, `fleets_managed.go`, `awsmanaged/*`, `infra/modules/region-host/*`, the one-box harness); origin/main `173c7033` for files 2b-2 leaves alone (`fleetrelabel.go`, `fleetbox.go`, console `fleets.go`, `registry/fleets.go`, `tunnel.go`, `routedecls.go`; identical on both). Line numbers marked "2b2:" or "main:".
The 2b-2 tip has since moved to `a69f3e8f` (it merged about 183 main commits); lines cited "2b2@a69f3e8f:" were read there (Tasks 1 and 4, rule 21). After 2b-2 merges, the executor rechecks every older `93880d22` citation as well, since that merge moved files 2b-2 shares with main.
The build branch `managed-fleets-2c` is cut from main **after 2b-2 merges**. The executor rechecks every cited line on that main before Task 1 and reports drift to the controller; the plan is amended by the controller, not adapted silently.
Route declarations: 2b-2 added its routes in `authcli.go`; main's table is `internal/console/routedecls.go`. New routes go in whichever file holds `POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/drain` after the merge (expected: `routedecls.go`).
This draft writes only this file; it runs no tests, makes no commits and dispatches no agents. Declarations marked **new** are this plan's decisions.

## Global Constraints

Execution facts (controller brief 2026-11-10; Paul's rule 16 replaces the per-task pairing of 2b-2):

- One branch, `managed-fleets-2c`, cut from main after 2b-2 merges. Box track (Tasks 1-3) and console track (Tasks 4-10) may run in parallel worktrees but commit in task order on the one branch; Task 4 starts after Task 1 commits (it consumes Task 1's hold wire, hub hold door and heartbeat field); Task 11 needs both tracks; one reviewed squash merge at the end, on Paul's explicit go.
- Opus implements. Astra reviews every task, **one round per task**; findings from a would-be second round fold into the branch review. Fable reviews only the root, IAM and terminate tasks (Tasks 1, 4, 5, 7, 9, 10) and the branch. Branch review: stop at the first round with no P1, three rounds maximum, two rounds in one fault family go to Paul.
- Carry 2a's closed rounds 1-3, the C01-C14 pre-flight rulings, 2b-1's and 2b-2's closed reviews in every brief. Nothing here reopens the joining gate, C08 or rule 12.
- **One census proposal per branch** (rule 16), written in Task 11: `make census-card`; `make census-propose NAME=managed-fleets-2c CLAIMS=<owned-file>`; an independent reviewer's approval recorded on discussion #280 at the reviewed tip. Each task still names what it touches (root-binary units, refusal doors, record-write or authority inventories) so the claims file is complete.
- **Copy is approved in this plan before the build** (rule 16): every member-facing string is in "Proposed copy" below; implementers use the approved strings verbatim by id. A member-facing string the table lacks stops the implementer; the controller amends the table. Log lines, audit details and breadcrumb codes are operator text (listed once, reviewed once).
- Commit subjects under 80 characters (79 max) with a blank line before the body.
- No tenant names. Neutral examples only: shop, example.com, production; the drill fleet is `drill-2b`.
- Provider-neutral core: no AWS SDK import outside `internal/awsmanaged`; `TestManagedCoreImports` (`internal/compute/imports_test.go`) stays green. AWS error codes are mapped to provider-neutral reasons inside `internal/awsmanaged` only.
- Request budget (spec §6): numbers in "Request budget" below; every new read has a counting test. Settled ready boxes with no removal or loss stamp keep zero worker calls.
- Verification budget: targeted `-run` selections on touched packages, `-count=1`; never the whole `internal/console` package locally; at most ~10 mutation checks per Fable task; one `-race` run over touched packages in Task 11; CI owns full suites and darwin/windows/linux-arm64 cross-builds.
- Go: `GOFLAGS=-buildvcs=false`; leave GOCACHE at its default. Socket-path tests use an owned short directory under `$TMPDIR` or `~/.cache`, never `/tmp`.
- `CARLOS_HOST_CLAIM` stays an explicit refusal for every managed path (rule 7): every new door, worker step and the sweep refuses or stays off, each with a test. No gated-SQL escape hatch.
- Rule 4: AWS NotFound proves termination only for the exact persisted cloud ID after a recorded terminate attempt; throttling, 5xx and unknown errors are ambiguity. An observed `terminated` state on the exact persisted ID with matching identity tags is positive evidence. Rule 5: every terminate goes through `Compute.Terminate` with the persisted identity (all four tags).
- Preserve C08: console uncertainty never revokes, overwrites, deletes or terminates a published box. A `ready` box leaves `ready` only through an explicit member or fleet removal that drained it, or a confirmed loss; a `publishing` box is never removed.
- Never terminate a box while it may run instances (controller decision D2; Paul's rule 21 replaces rule 17's hub acknowledgement): the box closes admission itself. The console sends a signed hold through the existing probe path; the box's root verifies it against its own managed identity and commits it as a second systemd condition beside rule 12's admitted marker, so no workload unit can start afterwards on any routing path (hub fallback, a stale bound proxy, replica routing, another hub); the box's heartbeat carries the committed hold id and root's own count, read from systemd after the commit, of workload units still active, starting or stopping (`held_active`), with the registry counts computed after the commit too; the console terminates only on such a heartbeat with this removal's hold id, `held_active` 0 and zero registry counts. Without it by the 15-minute cap the removal stops without terminating and show says why (`hold_unconfirmed`, `no_report`, `instances_running`, `inventory_incomplete`). A late request on a held box gets an error instead of starting an instance. The hold is one-way: a stopped removal leaves the box held.
- Rule 1 holds (no instance profile, SSH, SSM). Rule 10 holds: the owner `carlos fleets secrets-key` door still refuses managed fleets. Rule 12 holds; rule 21 adds `ConditionPathExists=!` on the root-owned held marker to the same root-owned drop-in, and maintenance units still carry no condition.
- Admission authority is root's. No root decision reads a file the service UID (carlos) can create, replace or link (Task 1's hold commit and hold read go through 2b-2's root admission directory walk; Task 9 reads only through `managedboot.LoadIdentity`'s root-owned, no-follow walk).
- Root witnesses run on the dev root-runner (2b-2 ledger ruling R1: `//go:build linux && rootrunner`, FAIL not skip; the controller runs `root-runner.py` at the reviewed tip and records `--- PASS:` lines).
- No live AWS mutation before Paul approves the Task 12 drill card; read-only preflight only. Tests use mocked clients/transport with IMDS disabled.
- `enabled` stays false in every deployment until switch-on; the switch-on ceiling (about 5 boxes) is operator config (`ceiling: 5` in `system/managed-fleets.json`), no code. T10's module variables default off.
- Rule 15: the drill fleet stays standing; the card's cleanup is a later, separately approved step.
- Implementers stop at local checks, commit and report. The controller owns copy review, reviews, the census proposal's approval, #280, push, CI and landing.

## Review Focus

1. **`box-10` sorts before `box-2`.** Labels are `box-N`, numbered past the highest ever used (2b2 managedstore.go:333-343) and `ConnectedOfFleet` sorts lexically (main tunnel.go:451-463), so a joining `box-10` is the first connected channel while `box-2` is ready. Expected: unlabelled routes go to `box-2`; with only held channels connected, 503 "fleet unreachable: no connected box" as for a dark fleet. Owner: Task 1 `TestFleetChannelForSkipsHeld`.
2. **Console restart between the drain and the removal stamp.** `drainBoxHeld` committed `draining_since`, the stamp did not. Expected: the box stays ready and draining with no removal; re-running `boxes remove` adopts the existing drain start; no second drain, no terminate without a stamp. Restart at every later step resumes with at most one terminate per cloud ID. Owners: Task 5 `TestManagedBoxRemoveIdempotentAfterDrain`; Task 4 `TestManagedRemovalRestart`; Task 11 `TestManaged2CConsoleRestartMidRemove`.
3. **At the 15-minute cap: instances still running, the hold not committed, or no report carrying it; and a request that reaches the box late.** A hub whose reload fails, a request holding an old bound proxy, replica routing and a box that moved to another hub can all still send a request to the box (Astra r3 P1s 1-3); rule 21 makes the box refuse to start anything once root commits the hold. Expected: a late request after the commit gets the existing start-failure error and starts nothing; the removal terminates only on a heartbeat carrying this removal's hold id with root's systemd count of workload units (`held_active`: every instance of a gated template active, activating, deactivating or reloading, plus queued jobs) at 0 and zero registry counts, so a unit whose row was deleted before it stopped, a `carlos run` or demo build with no row, and a start admitted just before the commit all keep it waiting; otherwise it stops (`instances_running` / `hold_unconfirmed` / `no_report` / `inventory_incomplete`), zero Find/Terminate calls, token valid, quota held, box draining (and held, when the hold committed), show says why and names the re-run; a heartbeat without the hold id, or with another removal's, never counts. Owners: Task 1 `TestManagedHoldRootRunner`, `TestStatusTickManagedHold`; Task 4 `TestManagedRemovalStopsAtCap`, `TestManagedRemovalHoldUnconfirmed`, `TestManagedRemovalNeedsHoldReport`; Task 11 `TestManaged2CLateRequestRefused`, `TestManaged2CHoldUnconfirmed`.
4. **A box killed in AWS in a two-box fleet, seen first by the sweep.** The sweep can confirm box-2 before the relabel pass has moved its records; after detach the fleet has one active box, its view reads no inventory and `relabelFleet` returns at once (main fleetbox.go:309-318,380; fleetrelabel.go:153-154). Expected: the confirmed box moves its own labelled records to box-1 before the terminating CAS, a restart between the moves and the CAS resumes, a failed relabel write holds the detach; NotFound with no recorded attempt still holds and waits for an operator. Owner: Task 7 `TestManagedLostOneSurvivor`, `TestManagedLostEvidence`; Task 11 `TestManaged2CLostOneSurvivor`.
5. **An app placed on a fleet after its removal passed the last check** (`placeAppTarget`, main fleets.go:809, takes account and app locks, not the fleet lock). Expected: the fleet door sets `managed_fleet_storage.removing` before it reads placed apps; every placement write (place door, `apps create --place`, backfill, claim path, demo create) refuses in its own UPDATE while it is set, including after the worker's terminating CAS; cleanup re-checks placed apps before Terminate. Owner: Task 6 `TestManagedFleetRemoveGate`.

---

## File map

| Task | Track | Files / responsibility |
|---|---|---|
| 1 | box (root) | routing hygiene: `internal/registry/fleets.go` (+ `remote_dispatch.go`), `internal/edge/tunnel.go`, `internal/edge/edge.go`; the hold: new `internal/managedboot/hold.go`, `hold_linux.go`, `hold_other.go`, `managedboot/units.go`, `identity.go`, `internal/instancectl/managedadmit.go`, `server.go`, `internal/edge/fleetprobe.go` (hub hold door, box hold branch), `edge.go` (dispatch), `internal/host/managedprobe.go`, `managedjoin.go`, `agent.go` (`statusTick`), `internal/status/snapshot.go` (`Box.ManagedHold`); tests `registry/fleets_test.go`, `edge/fleet_route_test.go`, `edge/fleetprobe_test.go`, `managedboot/hold_test.go`, `hold_linux_test.go`, `instancectl/managedadmit_linux_test.go`, `host/managedprobe_test.go`, root witness in `host/managedjoin_root_linux_test.go` |
| 2 | box | `internal/host/managed2b2_onebox_linux_test.go` → n-box world; new `internal/host/managed2c_fleet_linux_test.go` |
| 3 | box | `internal/compute/provisioner.go`, `fake.go`; `internal/awsmanaged/compute.go`; console `managedstore.go` (field), `managedworker.go` (rejection branch), `managedview.go`; root `fleets_managed.go`, `apimode_managedfleets.go` (wire fields) |
| 4 | console | console `managedstore.go` (fields, guard, `ManagedWork`, `FinishManagedOp`), `managedworker.go` (step, present, confirm schedule), `managedprobe.go` (hold sender), `server.go` (holder field), new `managedremove.go` |
| 5 | console | `fleetrelabel.go` (`drainBoxHeld`), `managedremove.go` (door), `managedworker.go` (`failManagedBoxWith`), `routedecls.go`, `testdata/claim-routes.txt`, `managedview.go`; root `fleets.go`, `fleets_managed.go`, `apimode_managedfleets.go` (follow); `docs/site/cli.md`; `parity/parity.tsv` |
| 6 | console | `managedremove.go` (fleet door), `managedstore.go` (gate column, add refusal), `managedworker.go` (gate clear, cleanup re-check), `store.go`, `claim_app_identity.go`, `demo_store.go` (placement writes), as Task 5 for routes/CLI/docs/parity |
| 7 | console | `fleetrelabel.go`, `fleetbox.go` (view), `managedworker.go`, `managedstore.go`, new `managedlost.go`, `system_managedfleets.go`; root `system_managedfleets.go`, `system.go`; docs, parity |
| 8 | console | new `managedsweep.go`, `claim_workers.go`, `cmd/console/main.go`, `managedbudget_test.go` |
| 9 | console | `internal/host/group_maintenance.go`, new `internal/host/rootmanaged.go` |
| 10 | console | `infra/modules/region-host/{managed_fleets.tf,main.tf,variables.tf,outputs.tf}`, `tests/managed_fleets/*.tftest.hcl`, `internal/awsmanaged/testdata/*`, `infra_policy_test.go` |
| 11 | both | Task 2 world: removal, loss and restart acceptance; final local gate; branch census proposal |
| 12 | docs | new `docs/superpowers/notes/managed-fleets-2c-drill-card.md`, new `docs/managed-fleets-runbook.md` |

## Request budget (spec §6 numbers this plan commits to)

| Actor and phase | Calls | Bound / test |
|---|---|---|
| Worker, settled ready boxes (no `removal`, no `lost`) | 0 SQL beyond the work query, 0 store, 0 provider | 2b-2 `TestManaged2B2Budget` unchanged |
| Removing ready box, waiting | ≤1 fleet inventory read per minute; ≤1 hold send per minute, only while no record names the box and `HoldCommittedAt` is zero (≤15 per removal run; 0 once committed; `HoldSends` and `HoldSentAt` are persisted by CAS before each send, so a console restart, even one between the send and its reply, reads them and does not send before `HoldSentAt`+1m (Astra r4 P2)); ≤1 heartbeat GET per minute, only after the first hold send; at most 15 minutes; 0 provider calls | Task 4 `TestManagedRemovalBudget` |
| Hold send, per send | console: 1 POST to the hub, plus the shared edge-proof key cache (2b2@a69f3e8f `internal/console/edgeproof.go:126`, 30-second cache): ≤2 store GETs on a cold or expired cache, so ≤30 per removal run worst case, counted in `TestManagedRemovalBudget` with cold- and expired-cache cases (Astra r3 P2); hub: 0 registry reads, exactly 1 request down the box's own channel, 0 retries; box: 1 root door call (root's coverage read of the required drop-ins, 1 `systemctl daemon-reload`, then the commit; a refused hold stops before the reload); 0 steady-state (only removals send) | Task 1 `TestFleetHoldDoor`; Task 4 |
| Box heartbeat, managed box | 1 local root door GET (`ManagedHoldState`) per status tick (every 5 minutes), 0 store reads; on a held box only, that GET also makes one local systemd read for `held_active` (the `list-units` + `list-jobs` pair `handleSweep` uses, 2b2@a69f3e8f instancectl/server.go:1293,1312); unheld managed boxes and BYO boxes 0 systemd reads, BYO 0 door GETs | Task 1 `TestStatusTickManagedHold`, `TestManagedHoldDoor` |
| Removal stopped at the cap | 0 of anything until the member re-runs | Task 4 |
| Removal terminate and confirm | 1 Find + 1 Terminate; confirm passes at +1, +2, +5, +10 min then hourly until observed; no Terminate re-sent while `shutting-down` | Task 4 `TestManagedRemovalConfirmSchedule` |
| Relabel pass, managed fleet | no new store reads: multi-box fleets reuse the heartbeat listing they already pay; one-box fleets keep today's path (no listing; Paul's no-new-per-pass-polling rule). One `ManagedFleet` SQL read | Task 7 `TestManagedLostSuspicionBudget` |
| Removal cleanup, fleet removal | one placed-apps read (`fleetInventoryApps`: SQL column plus registry routes, 0 store) before Find/Terminate per cleanup pass | Task 6 `TestManagedFleetRemoveGate` |
| Suspected (lost) box | first exact `Lookup` on the next worker pass (≤1 min); `shutting-down` +2 min; running/stopped every 30 min, each with one heartbeat GET that clears a false suspicion; lookup failure +2, +5, +10 then hourly; `not_found` 0 further | Task 7 `TestManagedLostBudget` |
| Confirmed lost box, moving its records | one fleet view read whole (heartbeat listing, deployment listing, inventory) per attempt at +0, +1, +2, +5, +10 min then hourly, only until no record names the box; 0 provider | Task 7 `TestManagedLostMoveBudget` |
| Operator `confirm-gone` | 1 exact `Lookup` + 1 heartbeat GET per operator request; 0 otherwise | Task 7 `TestManagedLostOperatorConfirm` |
| Orphan sweep | 1 `ListDeployment` per configured region per hour (≤100 DescribeInstances pages each, 2b2 compute.go:42); 0 other provider calls | Task 8 `TestManagedOrphanSweepBudget`, `TestManaged2B1Budget` |
| Edge reload | one more registry read (`FleetChannelsHeld`) per reload the fingerprint already triggers; 0 per request | Task 1 |
| Placement writes | 0 new statements: the gate is a `NOT EXISTS` clause inside each existing placement UPDATE | Task 6 |

## Inherited items this plan closes or carries

- 2b-2 Deferred "many real boxes and boxes add with key consumption", "three-box §8.1 acceptance", "partial-capacity": Tasks 2, 3, 11, 12.
- 2b-2 Deferred and Self-review: hub fallback must skip joining boxes: Task 1.
- 2b-2 Deferred (2d) member box and fleet removal; 2a :929-930 (15-minute wait; fleet removal refused while apps placed): Tasks 4-6. Drill-era rows are removed through that path in a later approved cleanup (rule 15).
- 2b-2 Deferred (2d) hourly regional orphan sweep: Task 8, report-only (24-hour grace and auto-terminate stay deferred).
- Spec §4 "a box that is lost for good" (in no plan's deferred list): Task 7.
- 2b-2 ledger parked P2-1 (root-apply group marker): Task 9.
- Preflight blockers 1 and 2 (inline policy size, boundary name collision): Task 10.
- Addendum P2 "adding a box works with no box running": Task 11 `TestManaged2CRemoveAndReAdd`.
- B1 known safe dead end (object missing while the registry has a fingerprint ⇒ `registration_refused`, never ready): pinned by Task 2 `TestManaged2CKeyObjectMissing`; recovery is key replacement (deferred, rule 10).
- 2b-1 carry C5 `s3:DeleteObjectVersion` stays out: removal drains by relabel, no snapshot or version delete; Task 11 asserts the fleet-data policy fixture is unchanged.

## Proposed copy

**Approved by Paul 2026-11-10: C01-C62, 56 of 56 strings with no edits** (copy review of the 56 human-read strings; C11, C12, C14, C15, C58 and C61 are existing strings or internal wrappers and were not in the deck). Implementers use the approved text verbatim. **C63 (text replaced for rule 21's `hold_unconfirmed`) and C64 (new, rule 21) are not yet approved** and go to Paul as a two-string review before the build. House style: lowercase, short sentences joined by ". ", no trailing period, the next command named in full, "nothing changed" where nothing did, no em dashes. `%s`/`%d` arguments are named in the "where" column. Existing strings reused verbatim are marked (existing).

| ID | Where | Exact string |
|---|---|---|
| C01 | `fleetsUsage` first line (root fleets.go:35) | `usage: carlos fleets <create\|boxes\|remove\|add-box\|rotate-token\|tag-box\|drain\|detach-box\|secrets-key\|show\|ls> [flags]` |
| C02 | `fleetsUsage`, after `boxes add` | `  boxes remove [--account <sqid\|name>] <fleet> <label>` / `                  move the box's instances to the fleet's other boxes, wait up` / `                  to 15 minutes for them to stop, then terminate its machine` / `                  and detach it. the fleet's bucket is kept.` |
| C03 | `fleetsUsage`, after C02 | `  remove [--account <sqid\|name>] <fleet>` / `                  remove every box of a managed fleet. refused while any app` / `                  is placed on it. the fleet and its bucket are kept, so` / `                  carlos fleets boxes add brings it back.` |
| C04 | `RunFleets` "boxes" usage error | `usage: carlos fleets boxes add --boxes <count> <fleet>` + newline + `       carlos fleets boxes remove <fleet> <label>` |
| C05 | box remove refusal, apps stranded (fleet, label, app list joined ", ") | `cannot remove %s/%s. no other box can take the instances of %s yet. nothing changed` |
| C06 | box and fleet remove refusal, publishing box (fleet, label) | `%s/%s is publishing its ready record. try again in a minute. nothing changed` |
| C07 | box remove 200, already removing (fleet, label, fleet) | `%s/%s is already being removed. follow it with carlos fleets show %s` |
| C08 | box remove 200, already removed (fleet, label) | `%s/%s is already removed` |
| C09 | box remove refusal, BYO fleet | `carlos fleets boxes remove works on managed fleets only. for your own boxes use carlos fleets drain, then carlos fleets detach-box --terminated` |
| C10 | box remove refusal, host-claim console | `carlos fleets boxes remove is not available on this console` |
| C11 | remove doors, rate limit (existing, fleets.go:650) | `too many requests. wait a minute and try again` |
| C12 | box remove, unknown label (existing, fleets.go drain door) | `no such box` |
| C13 | box remove, detached box (fleet, label) | `%s/%s is detached. there is nothing to remove` |
| C14 | box remove, labels paused (existing `msgLabelsPaused`) | `box placement on %s is paused. %s runs %s, older than %s. update it, then try again` |
| C15 | remove doors, fleet not read whole (existing, drain door) | `could not read the whole fleet. nothing changed. try again` |
| C16 | remove doors, other failure | `could not start the removal. try again` |
| C17 | CLI after box remove 200 "started" (fleet, label, fleet) | `removing %s/%s. its instances move to the fleet's other boxes first. follow it with carlos fleets show %s` |
| C18 | show STATE column for a box being removed | `removing` |
| C19 | show note, removal draining (no fresh report yet) | `moving its instances to the fleet's other boxes` |
| C20 | show note, removal waiting (UTC time HH:MM) | `waiting for its instances to stop, until %s UTC` |
| C21 | show note, terminate sent or confirming | `terminating its machine` |
| C22 | show note, removed (state terminated with a removal) | `removed. its machine is terminated and the box is detached` |
| C23 | show note, stopped `instances_running` (fleet, label) | `removal stopped. instances still ran on it after 15 minutes, so its machine was not terminated. the box takes no new instances. try again with carlos fleets boxes remove %s %s` |
| C24 | show note, stopped `no_report` (fleet, label) | `removal stopped. the box did not report for 15 minutes, so its machine was not terminated. the box takes no new instances. try again with carlos fleets boxes remove %s %s` |
| C25 | show note, stopped `inventory_incomplete` (fleet, label) | `removal stopped. the console could not read the fleet's instances, so the machine was not terminated. try again with carlos fleets boxes remove %s %s` |
| C26 | show note, stopped `apps_placed` (fleet, fleet) | `removal stopped. an app was placed on %s while it was being removed, so no machine was terminated. move the app with carlos apps place, then run carlos fleets remove %s again` |
| C27 | fleet remove refusal, apps placed (fleet, app list) | `cannot remove fleet %s while apps are placed on it: %s. move them with carlos apps place, then try again. nothing changed` |
| C28 | fleet remove refusal, operation open (fleet, fleet) | `fleet %s has an operation in progress. wait for it to finish with carlos fleets show %s, then try again. nothing changed` |
| C29 | fleet remove refusal, BYO fleet | `carlos fleets remove works on managed fleets only. for your own boxes use carlos fleets drain, then carlos fleets detach-box --terminated` |
| C30 | fleet remove refusal, host-claim console | `carlos fleets remove is not available on this console` |
| C31 | CLI after fleet remove 200 (fleet, fleet) | `removing every box of %s. the fleet and its bucket are kept. add a box later with carlos fleets boxes add --boxes 1 %s` |
| C32 | CLI after fleet remove 200, no live boxes (fleet) | `fleet %s has no boxes to remove` |
| C33 | show, managed fleet with zero live boxes (fleet) | `no boxes. add one with carlos fleets boxes add --boxes 1 %s` |
| C34 | show note, lost suspected, no evidence yet (time) | `not reporting since %s UTC. the console is checking its machine` |
| C35 | show note, lost, machine running (time) | `not reporting since %s UTC. its machine is still running. its instances move to the fleet's other boxes. the box is kept` |
| C36 | show note, lost, machine stopped (time) | `not reporting since %s UTC. its machine is stopped. its instances move to the fleet's other boxes. the box is kept` |
| C37 | show note, lost confirmed by evidence (fleet) | `its machine was terminated outside the console. its instances move to the fleet's other boxes. add a box to restore capacity with carlos fleets boxes add --boxes 1 %s` |
| C38 | show note, lost and not found (time) | `not reporting since %s UTC and its machine cannot be found. it still counts toward your box limit until an operator confirms it is gone` |
| C39 | show note, lost confirmed by an operator (fleet) | `an operator confirmed its machine is gone. add a box to restore capacity with carlos fleets boxes add --boxes 1 %s` |
| C40 | show operation summary, partial (ready, total, failed labels, missing, fleet) | `%d of %d boxes are ready. failed: %s. add the missing boxes with carlos fleets boxes add --boxes %d %s` |
| C41 | show operation summary, none ready (failed labels) | `no box became ready. failed: %s. each box's reason is below` |
| C42 | show note, launch reason capacity (region) | `AWS has no capacity for this size in %s right now. try again later or choose another size` |
| C43 | show note, launch reason instance limit (region) | `the AWS account reached its instance limit in %s. ask your operator to raise it` |
| C44 | show note, launch reason settings (region) | `AWS refused the operator's settings for %s. ask your operator to check the managed fleet settings` |
| C45 | show note, launch reason other (region) | `AWS refused the launch in %s. ask your operator to check it` |
| C46 | `systemManagedUsage` (root system_managedfleets.go:18) | adds line `       carlos system managed-fleets confirm-gone <fleet> <label>` and sentence `confirm-gone records that a lost managed box's machine is gone, after you checked the cloud account. the box is then removed and stops counting toward the limit.` |
| C47 | confirm-gone refusal, box not waiting (fleet, label) | `%s/%s is not waiting for an operator. nothing changed` |
| C48 | confirm-gone 200 (fleet, label) | `confirmed. %s/%s is being removed` |
| C49 | `docs/site/cli.md` new `### carlos fleets boxes remove` | `Remove one box from a managed fleet. Its instances move to the fleet's other boxes, the console waits up to 15 minutes for them to stop, then terminates the machine and detaches the box. The fleet's bucket is kept. If an instance has nowhere to go, nothing changes and the apps are named. If instances still run after 15 minutes, the removal stops without terminating anything and carlos fleets show says why; run the command again to wait another 15 minutes.` + example `carlos fleets boxes remove production box-3` |
| C50 | `docs/site/cli.md` new `### carlos fleets remove` | `Remove every box of a managed fleet. The command is refused while any app is placed on the fleet. The fleet and its bucket are kept: carlos fleets boxes add brings it back on the same bucket.` + example `carlos fleets remove production` |
| C51 | `docs/site/cli.md` `### carlos fleets show`, appended | `When a box stops reporting, carlos fleets show says why: its machine is still running, stopped, terminated, or cannot be found. On a fleet with two or more boxes the console notices after about 20 minutes. On a one-box fleet it notices within about an hour, once the machine is terminated or gone. The box's instances move to the fleet's other boxes. A box whose machine cannot be found counts toward your box limit until an operator confirms it is gone. carlos fleets show keeps following while a box is being removed.` |
| C52 | `docs/site/cli.md` new `#### carlos system managed-fleets confirm-gone` | `Confirm that a lost managed box's machine is gone, after checking the cloud account. Only for a box whose show line says its machine cannot be found. Requires a configured system operator.` + example `carlos system managed-fleets confirm-gone production box-2` |
| C53 | `apps place` and `boxes add` refusal (409) while a fleet removal runs (fleet, fleet) | `fleet %s is being removed. wait until carlos fleets show %s lists no boxes, then try again. nothing changed` |
| C54 | confirm-gone refusal, fresh lookup failed (fleet, label) | `could not check the machine of %s/%s. nothing changed. try again` |
| C55 | show note, lost confirmed, no box to take its instances (fleet) | `its machine is gone. its instances wait for another box. add one with carlos fleets boxes add --boxes 1 %s` |
| C56 | `boxes remove` flag `--console` | `console to remove the box through (default: the only logged-in one)` |
| C57 | `fleets remove` flag `--console` | `console to remove the fleet through (default: the only logged-in one)` |
| C58 | `boxes remove` and `fleets remove` flags `--account`, `--account-id` (existing, root fleets.go:397-398, drain) | `account (sqid or name) the fleet belongs to (default: your only account, or the configured/chosen one)` / `account sqid, matched as a sqid only. supersedes --account` |
| C59 | `boxes remove` wrong arguments | `usage: carlos fleets boxes remove [--account <sqid\|name>] [--account-id <sqid>] [--console <origin>] <fleet> <label>` |
| C60 | `fleets remove` wrong arguments | `usage: carlos fleets remove [--account <sqid\|name>] [--account-id <sqid>] [--console <origin>] <fleet>` |
| C61 | invalid fleet or label argument (the existing `validFleetName` / label error, as drain's `fleets drain: %v`) | `fleets boxes remove: %v` / `fleets remove: %v` |
| C62 | `carlos fleets show` interrupted while only a removal is followed (fleet) | `following stopped. the removal continues. run carlos fleets show %s to follow it again` |
| C63 | show note, stopped `hold_unconfirmed` (fleet, label) (rule 21; not yet approved) | `removal stopped. the box did not confirm within 15 minutes that it takes no new instances, so its machine was not terminated. try again with carlos fleets boxes remove %s %s` |
| C64 | root door 409 body for a workload start on a held box (`managedHeldText`, beside the existing `managedJoiningText` "box is joining its fleet"; reaches whoever reads that 409 today) (rule 21; not yet approved) | `box is leaving its fleet` |
| (existing) | `confirm-gone` flag `--console` and argument error | `console origin (default: the only logged-in one)` (root system_managedfleets.go:37); argument errors print `systemManagedUsage` with C46, as `show`/`set` do |

Operator text (reviewed once; not member copy):

| ID | Where | Exact string |
|---|---|---|
| O01 | log, removal began | `console: managed remove %s/%s: %s removal, draining since %s, %d records to move` |
| O02 | log, removal stopped | `console: managed remove %s/%s: stopped after 15 minutes: %s` |
| O03 | log, removal drained | `console: managed remove %s/%s: drained, terminating %s` |
| O04 | log, suspicion raised / cleared | `console: managed lost %s/%s: no heartbeat since %s` / `console: managed lost %s/%s: reporting again` |
| O05 | log, evidence | `console: managed lost %s/%s: machine %s is %s` |
| O06 | log, confirmed | `console: managed lost %s/%s: confirmed gone by %s` |
| O07 | log, sweep untracked | `console: ERROR managed orphan sweep: %s in %s carries this deployment's tags and no box record (fleet %s, label %s, op %s)` |
| O08 | log, sweep cloud ID differs | `console: ERROR managed orphan sweep: %s/%s records machine %s but %s in %s carries its tags` |
| O09 | log, sweep terminated row, live machine | `console: ERROR managed orphan sweep: %s/%s is terminated here but machine %s is %s in %s` |
| O10 | log, sweep live row, terminated machine | `console: managed orphan sweep: %s/%s is %s here but machine %s is terminated in %s` |
| O11 | log + `jobFailed`, sweep list failure | `console: managed orphan sweep: could not list %s: %v` |
| O12 | job note | `managed orphan sweep: %d regions, %d machines, %d findings` |
| O13 | audit details | `began removing %s/%s (cli)`; `began removing fleet %s (cli)`; `confirmed %s/%s gone (operator)` |
| O15 | log, confirmed-lost record moves | `console: managed lost %s/%s: moved %d of %d records, %d have no box to move to` |
| O16 | log + LastError `managed_apps_placed`, fleet-removal cleanup hold | `console: managed remove %s/%s: an app is placed on fleet %s; holding before terminate` |
| O18 | log, hold committed, first seen from the reply or a heartbeat (fleet, label, hold id, drain start) | `console: managed remove %s/%s: the box committed hold %s (drain %d)` |
| O19 | log, the box reports another hold id (fleet, label, box's id, this removal's id) | `console: managed remove %s/%s: the box reports hold %s, not this removal's %s` |
| O20 | root door log, hold committed (hold id) | `instance-control: managed box held by root (hold %s)` |
| O21 | root door log, hold refused on its merits (identity, signature, a required drop-in missing or not current, the named-unit declaration unreadable, root's `daemon-reload` failed, untrusted marker) | `instance-control: managed hold refused: %v` |
| O22 | root door log, hold could not be committed (I/O) | `instance-control: managed hold could not be committed: %v` |
| O14 | `docs/managed-fleets-runbook.md` (Task 12) | the stub's prose, reviewed with the card |

---

### Task 1: Hub fallback skips held channels; root closes admission on a signed hold (box track, Astra + Fable: root)

**Files:**
- Modify (routing hygiene, B2): `internal/registry/fleets.go` (beside `FleetChannelAuth`, 2b2@a69f3e8f:757), `internal/registry/remote_dispatch.go` (beside case `"FleetChannelAuth"`, 2b2@a69f3e8f:254); `internal/edge/tunnel.go` (beside `SetDynamicAuth` 2b2@a69f3e8f:391, `ConnectedOfFleet` :451, `transportFor` :487); `internal/edge/edge.go` (reload block 2b2@a69f3e8f:974-984, apply :1440, `fleetChannelFor` :4049).
- Modify (the hold, rule 21): new `internal/managedboot/hold.go`, `hold_linux.go`, `hold_other.go` beside `ready.go` (2b2@a69f3e8f:13-107) and `admission_linux.go` (`openAdmissionDir` :32-63, `openOwnedFile` :67-82, `writeAdmission` :146-186, `createMarker` :190-212); `internal/managedboot/units.go` (`AdmissionDropIn` 2b2@a69f3e8f:17, `WorkloadUnits` :33-52, `GatedUnits` :162-181), `identity.go` (constants :10-22); `internal/instancectl/managedadmit.go` (`managedJoiningText` 2b2@a69f3e8f:26, `managedGatedStarts` :37-40, `managedGate` :53-67, `handleManagedAdmit` :71-98, client :116-134), `server.go` (hook fields :83-91, `Systemctl` :100, production hooks :326-339, `handleSweep`'s list-units/list-jobs reads :1290-1325, mux :589-590); `internal/host/managedunits.go` (`managedDeclaredUnits` 2b2@a69f3e8f:137-146) and `claimstop_run.go` (the `instancectl` entry points :63, :83, :139, which carry the required-set hook); `internal/edge/fleetprobe.go` (constants 2b2@a69f3e8f:41-56, `ManagedProbeResponder` :83-96, MAC helpers :98-153, `serveFleetProbe` :175-238, `serveManagedProbe` :244), `edge.go` (box branch and header scrub 2b2@a69f3e8f:1990-1999, hub dispatch :2089-2091); `internal/host/managedprobe.go` (`managedProber` 2b2@a69f3e8f:56-63, `Respond` :101-115), `managedjoin.go` (`managedAdmissionDoor` :31-34), `agent.go` (`statusTick` 2b2@a69f3e8f:5133-5166: `reg.List` :5134, `ManagedKey` :5160); `internal/status/snapshot.go` (`Box.ManagedKey` 2b2@a69f3e8f:930-936).
- Test: `internal/registry/fleets_test.go`, `internal/edge/fleet_route_test.go` (table test beside `TestFleetChannelForAuthoritative`), an edge reload test beside the existing fleet-auth reload tests, `internal/edge/fleetprobe_test.go`, new `internal/managedboot/hold_test.go`, `hold_linux_test.go`, `internal/instancectl/managedadmit_linux_test.go`, `internal/host/managedprobe_test.go`, a `statusTick` test, and the root witness in `internal/host/managedjoin_root_linux_test.go` (beside `TestManagedControlCommitStrict`, 2b2@a69f3e8f:217-379, and `TestManagedRootAdmissionForgery` :77).

**Interfaces:**
- Consumes: `registry.FleetBox.DrainingSince`; `fleets.managed` column; existing reload ordering (a failed registry read aborts the reload, hook at 2b2@a69f3e8f edge.go:1427); 2b-2's root admission (`CommitAdmission`/`RootAdmission`, root:root 0700 `RootAdmissionDir`, `RootOwner`, `ErrAdmissionRefused`, 2b2@a69f3e8f admission.go:10-112); the ready wire convention (`{payload, sig}` signed with the console release key `Config.Key`, verified with the identity's `ReleasePubkey`, 2b2@a69f3e8f ready.go:33-95, console managedworker.go:913-915); 2b-2's probe path (hub door: mesh-key HMAC in its own domain over channel, timestamp and body, either key, ±`hopSkew`; `fleetProbeSeen` replay set; exact-channel `transportFor`; the `ManagedProbeHeader` marker the hub alone sends and every other path scrubs; `X-Carlos-Probe-Channel` attestation); `managedGateUnits`, which rewrites every admission drop-in whose bytes differ and reloads (2b2@a69f3e8f managedunits.go:100-131).
- Produces (**new**, routing hygiene; not a safety proof since rule 21): `func (r *Registry) FleetChannelsHeld() (map[string]int64, error)`: keys `<fleet>/<label>` of rows with `status='active' AND draining_since IS NOT NULL` whose fleet has `managed=1` (joining and being removed), values that row's `draining_since`, over a fresh connection like `FleetChannelAuth`; remote form uses method `"FleetChannelsHeld"` and the existing `StringMap` reply field (values the decimal drain start). `func (h *TunnelHub) SetFleetAuth(auth map[string]string, held map[string]int64)`: installs `dynamicAuth` and the held set in one `h.mu` critical section, then closes de-authorised channels after unlocking exactly as `SetDynamicAuth` does (2b2@a69f3e8f tunnel.go:391-401); `SetDynamicAuth(auth)` stays as a wrapper that keeps the current held set, for its other callers. Unexported `func (h *TunnelHub) firstUnheldOfFleet(fleet string) string`: the sorted connected names of the fleet and the held set read under one lock (so no reload lands between the two reads); `func (h *TunnelHub) isHeld(name string) bool` for tests. `fleetChannelFor` keeps its signature; step 1 (bound label) and the authoritative rule are unchanged; step 2 returns `firstUnheldOfFleet`, `""` when none.
- Produces (**new**, the hold wire, package `managedboot`, `hold.go`; Paul's rule 21; Task 4 consumes it):
  - `const HoldKind = "managed-hold"`, `MaxHoldBytes = 1 << 10`; in `identity.go` beside `AdmittedMarker`: `HoldPath = RootAdmissionDir + "/hold.json"`, `HeldMarker = RootAdmissionDir + "/held"`.
  - `type HoldRecord struct { Schema int; Kind string; Fleet, Label, Op string; HoldID string; DrainStart int64; IssuedAt time.Time }` (JSON `schema`, `kind`, `fleet`, `label`, `op`, `hold_id`, `drain_start`, `issued_at`); `func (h HoldRecord) Channel() string`. The root-owned `Identity` holds fleet, label, op and the release key and nothing else (2b2@a69f3e8f identity.go:26-31): the signing key is this deployment's console key and `Op` is this launch (a relaunched label gets a new op), so the record names every identity field root can check and no deployment name or cloud ID it cannot.
  - `func SignHold(priv ed25519.PrivateKey, r HoldRecord) ([]byte, error)`: the `{payload, sig}` wrapper `SignReady` uses, under the same console release key. `func VerifyHold(pub ed25519.PublicKey, wire []byte, want Identity) (HoldRecord, error)`: `VerifyReady`'s strictness (no `grant` member, no other member, nothing trailing, at most `MaxHoldBytes`), then kind `HoldKind`, schema 1, fleet, label and op equal to `want`, a 64-hex `HoldID`, `DrainStart > 0`, a nonzero UTC `IssuedAt`. There is no freshness bound: a replayed hold can only hold the one launch it names, and holding is one-way anyway. The two kinds keep a ready object from verifying as a hold and the reverse. `func PeekHold(wire []byte) (HoldRecord, error)`: the same strict decode with no signature check, used only for routing (the hub's channel, the box's pre-check), never for a decision. `func NewHoldID() (string, error)` (`NewProbeNonce`'s format).
  - `type HoldReply struct { Fleet, Label, Op, HoldID string }` (JSON `fleet`, `label`, `op`, `hold_id`), `EncodeHoldReply`, `ParseHoldReply` (strict like `ParseProbeReply`, at most `MaxProbeReply`), `func (r HoldReply) Answers(h HoldRecord) bool` (fleet, label and op equal and a well-formed `HoldID`, which may be an earlier hold's: see the one-way decision). A sibling of the readiness probe, not a `ProbeRequest` field: `ParseProbeRequest` refuses unknown fields (2b2@a69f3e8f probe.go:141), so 2b-2's probe and its responder are unchanged.
- Produces (**new**, root's hold commit, package `managedboot`, `hold_linux.go`; `hold_other.go` refuses):
  - `func CommitHold(root string, wire []byte) (holdID string, err error)`: euid 0 only, then `CommitHoldAs(root, wire, RootOwner{})`. `CommitHoldAs` (tests only besides `CommitHold`, pinned by the existing grep witness pattern): the identity through `loadIdentity`'s no-follow root-owned walk; `VerifyHold` with the identity's release key; then inside `openAdmissionDir`, holding an exclusive `flock` on that directory descriptor (the one root hold lock: every commit and every `RootHoldAs` read take it, so a read never sees a commit half done, across processes too): an existing `hold.json` that verifies is kept and its id returned (a second hold for the same box with another id is accepted, nothing is rewritten, and the box goes on reporting the first id); otherwise `hold.json` is written exactly as `writeAdmission` writes `admission.json` (temp, fsync, rename without replacing, directory fsync); then `held` is created exactly as `createMarker` creates `admitted` (exclusive, no-follow, 0600, fsync, directory fsync): the commit point. An existing `held` must pass `openOwnedFile` (a symlink, another owner, a second link or another mode refuses). Durability (Astra r4 P1-3): `createMarker`'s existing-marker branch (2b2@a69f3e8f admission_linux.go:192-197) and `writeAdmission`'s `EEXIST` branch (:175-177) return without any fsync, so the hold does not reuse them as they are: whenever either file already exists (a commit cut short, a concurrent commit), root fsyncs the existing `hold.json`, the existing `held` and the directory before it returns an id, and any fsync error is I/O with no id. A hold id therefore leaves root only after `hold.json` and `held` are written, fsynced and the directory fsynced. Refusals on the merits (not managed, identity, signature, names, ownership, modes, links) wrap `ErrAdmissionRefused` and write nothing; anything else is I/O. Nothing ever removes `held` or `hold.json`.
  - `func RootHold(root string) (holdID string, held bool, err error)` is `RootHoldAs(root, RootOwner{})`; `func RootHoldAs(root string, owner RootOwner) (holdID string, held bool, err error)` (tests only besides `RootHold`, like `RootAdmissionAs`): not managed (`loadIdentity` reports no identity, a BYO box) ⇒ `("", false, nil)`, never an error, so a BYO box's starts are never refused (Fable r4 P2-2); a managed identity that fails its checks ⇒ `("", true, err)`; under the hold lock, no `held` ⇒ `("", false, nil)`; `held` a root-owned 0600 single-link regular file and `hold.json` verifying again ⇒ root fsyncs both and the directory, then `(first id, true, nil)` (an fsync error ⇒ `("", true, err)`: no id from a record not yet durable); anything else (marker without record, a symlink or a non-root file at either name, a record that no longer verifies) ⇒ `("", true, err)`. Root's own record is authoritative: anything at `held` that resolves still makes systemd refuse starts (the safe direction; a dangling symlink there does not, because `ConditionPathExists` follows links, which is harmless: only root can write the 0700 directory, and no hold id is ever reported from such a marker), so the console never terminates on it.
  - `AdmissionDropIn` becomes `"[Unit]\nConditionPathExists=" + AdmittedMarker + "\nConditionPathExists=!" + HeldMarker + "\n"` (systemd ANDs the two; the `zz-` name still sorts last after any reset). Managed boot installs it from first boot (`managedGateUnitsKnown`); a box adopted onto this release gets it at its next unit publication, because `managedGateUnits` rewrites every drop-in whose bytes differ and reloads; that reload can fail with the new bytes already on disk (2b2@a69f3e8f managedunits.go:109-128), so the hold door does not trust it and reloads itself before committing (below). Committing a hold writes no unit file. Maintenance units still carry no drop-in (`MaintenanceUnits`, `GatedUnits` unchanged).
  - `func AdmissionDropInsCurrent(root string, owner RootOwner, required []string) error` (Astra r4 P1-2, Fable r4 P1-2): coverage from an independent list, not from the drop-ins that happen to exist: for every name in `required`, `etc/systemd/system/<name>.d/zz-carlos-managed-admission.conf` must exist through the no-follow root-owned walk (root-owned chain, regular, single link, 0644, as `managedDropInExact` checks, managedunits.go:186-189) and byte-equal `AdmissionDropIn`; a missing or differing one is an error naming the unit; any other existing admission drop-in that differs is an error too. An empty `required` is an error.
  - The required set (**new**, host, `managedunits.go`): `func managedHoldRequired(root string) ([]string, error)`: `managedboot.WorkloadUnits` (units.go:33-52: `carlos-app@.service`, `carlos-app@.socket`, `carlos-instance@`, `-gen@`, `-sidecar@`, `-cmd@`, `-tty@`, `-seed@`, `-rootfs@`, `-rootfs-gen@`, `-rootfs-cmd@`, `-rootfs-tty@`, `-rootfs-worker@`, `-gvisor@`, `carlos-demo-build@`, `-demo-snapshot@`, `-demo-build-gvisor@`, `carlos-dbread@`, the list `TestManagedUnitClassification` pins to `GatedUnits`' answer over the embedded units) plus every named unit the live declaration names (read as `managedDeclaredUnits` reads it, :137-146; unreadable ⇒ error, never an empty set). It reaches the root door as Server hook `ManagedRequired func() ([]string, error)`, set by host at each `instancectl` entry point (claimstop_run.go:63, :83, :139; the implementer picks the carrier, one per entry point); nil ⇒ every hold is refused.
- Produces (**new**, root door, package `instancectl`):
  - `ManagedHoldPath = "/managed-hold"`; Server hooks `ManagedHold func(wire []byte) (holdID string, err error)` and `ManagedHeld func() (holdID string, held bool, err error)`. Production `ManagedHold`, in order: `required := ManagedRequired()`; `managedboot.AdmissionDropInsCurrent("/", RootOwner{}, required)`; one `systemctl daemon-reload` through the server's `Systemctl` (so every loaded instance, including one loaded before its drop-in was rewritten, carries both conditions); then `managedboot.CommitHold("/", wire)`. A coverage error or a failed reload refuses on its merits (`ErrAdmissionRefused`, O21) and writes nothing, so a box whose drop-ins predate rule 21, lack a template, or are not loaded never reports a hold its systemd does not enforce. No per-unit `NeedDaemonReload` read (a bare template name has none to show). `ManagedHeld` is `managedboot.RootHold("/")`.
  - `func (s *Server) managedHeldActive(ctx context.Context, required []string) (int, error)` (**new**; Astra r4 P1-1, Fable r4 P1-1): root's systemd view, independent of registry rows. One `list-units --all --plain --no-legend --no-pager <patterns>` and one `list-jobs --plain --no-legend --no-pager` through `s.Systemctl`, as `handleSweep` reads them (server.go:1293, :1312); patterns are `x@*.type` for each template `x@.type` in `required` and the name itself for a named unit. It counts each listed unit matching `required` whose ACTIVE column is anything but `inactive` or `failed` (active, activating, deactivating, reloading, and any later state), except a `.socket` that is plainly `active` (listening runs no tenant code; the service it would trigger is counted when it runs and is condition-refused after the hold), plus each job on a matching unit not already counted (a queued start). Any read or parse error is an error, never 0. Maintenance units never match.
  - `func (s *Server) handleManagedHold(w, r)`: POST, body at most `MaxHoldBytes` (413 above); nil hook 404; refusal 403 with O21; I/O 500 with O22; 200 with the state and O20. `ManagedAdmissionState` gains `Held bool "held"`, `HoldID string "hold_id,omitempty"` and `HeldActive *int "held_active,omitempty"`. `Held`/`HoldID` are filled on every answer. GET `/managed-admission` alone fills `HeldActive`, and only when `RootHold` reported an id: after that read, it calls `managedHeldActive(ctx, ManagedRequired())`, so the count postdates the commit; an error leaves `HeldActive` nil. Unheld and BYO answers make zero `Systemctl` calls.
  - `managedGate`: while `ManagedHeld` reports held, or errs, every `managedGatedStarts` route answers 409 `managedHeldText` (C64) before any handler; stop, sweep, reset, size, ready and egress keep working. This is the second layer; the drop-in is the guarantee (rule 12's split).
  - Client: `func (c *Client) ManagedHold(ctx context.Context, wire []byte) (string, error)` (nil error only when root answers held with a hold id); `func (c *Client) ManagedHoldState(ctx context.Context) (holdID string, heldActive int, err error)` (GET `/managed-admission`'s `hold_id` and `held_active`; `("", 0, nil)` when not held; a `hold_id` without `held_active` is an error).
- Produces (**new**, the probe path, package `edge`):
  - `fleetHoldPath = "/__carlos/fleet-hold"` (exported `FleetHoldPath`), `managedHoldPath = "/__carlos/managed-hold"`, `fleetHoldDomain = "carlos-fleet-hold\x00"`. The MAC helper gains a domain argument (`fleetMAC(domain, key, channel, ts, body)`; `fleetProbeMAC` keeps its bytes); the hold uses the same `X-Carlos-Fleet-Probe-Auth` header in its own domain, so a probe signature never verifies as a hold or the reverse. `func SignFleetHold(current, next []byte, channel string, body []byte, now time.Time) string` (`SignFleetProbe`'s key choice).
  - `ManagedProbeResponder` gains `Hold(ctx context.Context, wire []byte) (managedboot.HoldReply, error)`.
  - `func (e *Edge) serveFleetHold(w, r)`: the hub's door, dispatched beside `serveFleetProbe`. Body at most `MaxHoldBytes`; `PeekHold` gives the channel; the MAC must verify under either mesh key, else 401 before any channel lookup; a verified header seen before (`fleetProbeSeen`) ⇒ 401; channel not on this hub ⇒ 503; then one POST of the unchanged body to `managedHoldPath` down `transportFor(channel)` with `ManagedProbeHeader: 1` (the exact channel, held or not, never `fleetChannelFor`, never retried); a non-200, unreadable or oversized answer, or a reply that does not parse strictly or does not `Answers` the peeked hold ⇒ 502; else 200 with the box's raw reply bytes and `X-Carlos-Probe-Channel`. The hub keeps no hold state and never composes a reply: it only forwards.
  - `func (e *Edge) serveManagedHold(w, r)`: the box's branch beside `serveManagedProbe` (ahead of the header scrub, 2b2@a69f3e8f edge.go:1990), with the same guards (a tunnelled POST carrying the marker, else 404); `ErrManagedProbeNotMine` ⇒ 404; any other error ⇒ 503 with no body text; 200 with `EncodeHoldReply`.
- Produces (**new**, the box, package `host`):
  - `managedHoldDoor` beside `managedAdmissionDoor` (`ManagedHold`, `ManagedHoldState`; `*instancectl.Client` in production). `func (p *managedProber) Hold(ctx context.Context, wire []byte) (managedboot.HoldReply, error)`: `PeekHold` must name `p.id`'s fleet, label and op, else `ErrManagedProbeNotMine` and root is not called; it relays the unchanged wire to root and replies with the identity and root's committed id. The agent never writes hold state.
  - `status.Box.ManagedHold string "managed_hold,omitempty"` and `status.Box.ManagedHeldActive *int "managed_held_active,omitempty"` (set exactly when `ManagedHold` is): bucket-private like `ManagedKey`, never copied into `FleetBox`; absent omits both keys, so BYO snapshots keep their bytes.
  - `var managedHoldHeartbeat = func(ctx context.Context) (holdID string, heldActive *int)`: root's hold id and `held_active` through `ManagedHoldState` on a managed box; `("", nil)` on a BYO box or any error. `statusTick` calls it **before** `reg.List()` (2b2@a69f3e8f agent.go:5134), so root's systemd count and every route count in a snapshot that carries a hold id were taken after root committed that hold.

Decision (Paul's rule 21): admission closes on the box itself, so it covers every routing path at once: the hub fallback, a request holding an old bound proxy or already in transport, replica routing, and a box that reconnected to another hub (Astra r3 P1s 1-3). The hub only forwards; nothing it says is a proof.

Decision (one-way): the marker and the record are never removed, and the first hold id is kept. The box reports the first id in hold replies and heartbeats. A console asking with another id (possible only after a console database restore) never sees its own and stops `hold_unconfirmed` (Task 4); the box stays held either way.

Decision (late request): a wake or start on a held box fails through the existing start-failure path. The activator's start reaches `managedGate` (409 C64) and the edge answers its existing "instance failed to wake" 503 (2b2@a69f3e8f activator.go:6627-6634); a start that bypasses the gate is condition-skipped by systemd and fails the same way. Members see the existing error; C64 appears only where `managedJoiningText` appears today. A `carlos-app@.socket` already listening at the commit keeps accepting; each late connection's service start is condition-skipped, and the socket may hit its trigger limit and go failed. Nothing starts: that is log noise only. Units already running keep running, which is why Task 4 still waits for a zero report.

Decision (zero report from systemd; Astra r4 P1-1, Fable r4 P1-1): registry rows do not prove quiescence. Reconcile deletes a retired row before its unit has stopped (`claimRetire` is `reg.Delete`, 2b2@a69f3e8f provision/claimassembly.go:40-42, reconcile.go:2656), a start admitted just before the commit can still be activating, and `carlos-instance-cmd@`, `-tty@`, `-rootfs-worker@`, `-seed@`, `carlos-demo-build@`, `-demo-snapshot@` and `carlos-dbread@` have no route row at all. So root reports `held_active` from systemd itself, after reading its committed hold, over the same required set the coverage gate uses, and Task 4 needs it at 0 as well as zero registry counts.

Decision (coverage and reload; Astra r4 P1-2, Fable r4 P1-2): root commits a hold only when every unit of the required set (`WorkloadUnits` plus declared named units) has its exact two-condition drop-in on disk, and only after its own `daemon-reload` succeeded, so loaded instances carry the new condition. A box that adopted this binary but has not yet republished its units, or whose reload fails, refuses (O21) and the console retries at most once a minute; such a box stops `hold_unconfirmed` rather than reporting a hold its systemd would not enforce.

Decision (durability; Astra r4 P1-3): one lock serializes commit and read, and no hold id leaves root before both files and the directory are fsynced, including when root finds a marker or record left by an interrupted commit.

Decision (Astra r1 #4): auth and held state are published together. A joining box's new credential and its held mark become visible in the same instant, so no request can pick it between the two (today `SetDynamicAuth` returns only after closing removed channels, which widened that window).

Decision (controller): never fall back to a held managed channel. A managed fleet whose only connected boxes are held answers like a dark fleet (503, Retry-After 2, existing body "fleet unreachable: no connected box"). BYO fleets are never held, so 1b's drain behaviour is unchanged. Since rule 21 this is routing hygiene (fewer failed late requests), not part of the removal proof.

**Census/review:** root task (Fable). Root-binary units: one new registry read unit (`Registry.FleetChannelsHeld`), changed `fleetChannelFor`, reload and hub units; one new hub door (`serveFleetHold`, mesh-key authenticated, forwards only) and box branch (`serveManagedHold`); one new root door (`POST /managed-hold`, refusal-door census) with its root write unit (`CommitHold` in the root admission directory, after root's coverage check and `daemon-reload`) and read units (`RootHold`; `managedHeldActive`, root's `list-units`/`list-jobs` read on GET `/managed-admission` of a held box); changed `AdmissionDropIn` (every workload unit) and `managedGate`; the heartbeat field (record-write inventory: the box status snapshot). Copy C64. Operator text O20-O22. Root-runner: the new witness plus the R1 witnesses at the reviewed tip.

- [ ] **Step 1: Write the failing tests.**

```text
TestRegistryFleetChannelsHeld: managed fleet with box-1 active (no drain), box-2 joining
  (AddManagedFleetBox drain), box-3 member-drained (SetFleetBoxDraining), box-4 detached
  => {shop/box-2: its draining_since, shop/box-3: its draining_since}; BYO fleet with a
  draining box => absent; remote child answers the same map; empty registry => empty map,
  nil error.
TestFleetChannelForSkipsHeld (table, real TunnelHub with fake conns):
  connected box-10 (held), box-2 (not held), unlabelled route => "shop/box-2";
  connected box-1 (held) only => "" (503 errFleetDark through fleetProxy, body unchanged);
  no held set ever set => today's result (first connected);
  bound label box-1 connected and held, authoritative or not => "shop/box-1" (step 1 unchanged);
  authoritative bound label dark => "" (unchanged);
  BYO fleet with a member-drained box connected alone => that box (never held).
TestEdgeReloadHeldChannels: reload with a joining managed row => hub.isHeld true; after
  ClearFleetBoxDraining + reload => false; FleetChannelsHeld error => Reload returns
  the error and the previous auth map and held set both keep serving.
TestTunnelHubAuthHeldAtomic (-race): hub with box-1 connected and no auth for box-2; one
  goroutine loops "authorise box-2's conn with its new token, then fleetChannelFor
  (unlabelled)" while another calls SetFleetAuth({box-1, box-2}, {box-2}) => box-2 is
  either refused at connect or connected and never chosen; no iteration returns
  "shop/box-2". A slow CloseChannel of a removed name (fake conn whose Close blocks) does
  not delay the held set.
TestHoldRecord (managedboot): SignHold/VerifyHold round trip; PeekHold returns the same
  record without a key; refused by VerifyHold: another key, a garbled or missing sig, a
  grant member, an unknown or trailing member, another fleet, label or op, a bad hold id,
  DrainStart 0, a zero or non-UTC IssuedAt, over MaxHoldBytes; a signed ready object does
  not verify as a hold and a hold does not verify as ready; HoldReply strict parse
  (unknown, missing, trailing refused); Answers false for another fleet, label or op.
TestCommitHold (fake root through CommitHoldAs/RootHoldAs with the test UID): valid hold
  => hold.json and held written, RootHold = (id, true, nil); a second hold with another
  id => nil error, returns and keeps the first id, hold.json bytes unchanged; wrong key,
  unsigned, another label or op, BYO (no identity) => ErrAdmissionRefused and the
  directory listing and every byte in it unchanged; cut between record and marker (hook)
  => RootHold ("", false, nil), a replay completes the marker; held without hold.json, a
  symlink at held or hold.json, held owned by another UID or mode 0644 => RootHold
  ("", true, err) and CommitHold refuses; CommitHold as non-root => refused. BYO (no
  identity) => RootHoldAs ("", false, nil). Durability (fsync hook failing before each
  of the four fsyncs: record file, directory after the rename, marker, directory after
  the marker) => CommitHoldAs is I/O and neither it nor RootHoldAs returns an id; hook
  cleared => RootHoldAs (and a replay) fsyncs the existing files and directory, then
  reports the id; a pre-existing held and hold.json left by a cut commit => no id until
  those fsyncs succeed. TestCommitHoldLocked (-race): concurrent CommitHoldAs and
  RootHoldAs loops => no RootHoldAs id before a CommitHoldAs has returned it.
TestAdmissionDropInHeld (managedboot, host): AdmissionDropIn is exactly the two-condition
  body; managed boot writes it for every GatedUnits unit and none for a MaintenanceUnits
  unit (TestManagedUnitClassification unchanged, still pinning WorkloadUnits); a fake root
  carrying the old one-line drop-in => the next managedGateUnits rewrites it and reloads;
  AdmissionDropInsCurrent(required) errs while any old body remains, when one required
  template's drop-in is missing (and no other drop-in exists for it), when a named unit's
  is missing, and for an empty required set; managedHoldRequired = WorkloadUnits plus the
  declared named units, and errs on an unreadable declaration.
TestManagedHoldDoor (instancectl): POST /managed-hold relays the body to ManagedHold;
  refusal => 403 and O21; I/O => 500 and O22; nil hook => 404; oversize => 413; 200
  carries held true and the hook's id; GET /managed-admission carries held and hold_id;
  while held, or while ManagedHeld errs, every managedGatedStarts route => 409 C64 before
  its handler, and stop, sweep, reset, size, ready, egress still answer; BYO (RootHold
  ("", false, nil)) => starts proceed, held false, zero Systemctl calls. Production
  ManagedHold (fake Systemctl): a required drop-in missing or stale => refused (O21),
  zero Systemctl calls, commit hook never called; current => exactly one daemon-reload
  before the commit hook; reload fails => refused (O21), commit hook never called.
  held_active (fake list-units/list-jobs output): a gated instance active, activating,
  deactivating or reloading => counted; inactive or failed => not; a listening
  carlos-app@ socket => not, a deactivating one => counted; a queued start job on an
  inactive gated instance => counted; a maintenance unit in any state => not; a named
  unit counted by its own name; Systemctl error => held_active absent; GET on an unheld
  box => zero Systemctl calls.
TestManagedHoldResponder (host): a hold naming this box => the door gets the unchanged
  wire, the reply names the identity and root's id; another fleet, label or op =>
  ErrManagedProbeNotMine and zero door calls; door refusal => error, no reply.
TestStatusTickManagedHold (host): root reports id h with held_active 2 => the written
  snapshot's managed_hold is h and managed_held_active 2 (and 0 is written as 0); a
  call-order witness (fake registry and door) shows managedHoldHeartbeat runs before
  reg.List in the same tick; door error, or h without held_active => both fields absent;
  BYO box => zero door calls and snapshot bytes identical to today's.
TestFleetHoldDoor (edge, real hub, fake conns): bad MAC, a probe-domain signature over
  the same body, a stale timestamp, a replayed header => 401 before any channel lookup;
  channel not connected => 503; exactly one request reaches the named channel's conn
  (held channel included), none any other; the box answers 404, 503, a malformed reply,
  or a reply naming another label or op => 502 and the hub writes no reply of its own;
  a good reply => 200 with the box's exact bytes and X-Carlos-Probe-Channel; zero
  registry reads per hold.
TestManagedHoldBranch (edge, box): GET, no tunnel context, or no marker => 404 and the
  responder not called; a client-sent ManagedProbeHeader on any other path is scrubbed
  (existing test extended to managedHoldPath); BYO edge (no responder) => the path is an
  ordinary unknown path.
TestManagedHoldRootRunner (//go:build linux && rootrunner, FAIL not skip; throwaway runner,
  systemd PID 1, beside TestManagedControlCommitStrict): gated template with the new
  drop-in, a maintenance-style unit with none; admission committed, gated instance A
  running; commit a hold under the control unit's sandbox (helper unit with the
  60-carlos-managed-root.conf drop-in) through the production ManagedHold path =>
  systemctl start of gated instance B leaves it inactive with ConditionResult=no, A stays
  active, the maintenance unit starts; root's own daemon-reload ran before the commit and
  none after. Reload gate: instance B loaded under the old one-line drop-in, the drop-in
  rewritten on disk with no reload, then a hold => root reloads, commits, and a later
  start of B is refused (ConditionResult=no); a second template with its drop-in removed
  => hold refused (O21), the admission directory byte-identical. Zero report (GET
  /managed-admission while held): A running with no registry row => held_active >= 1; a
  gated instance C started just before the commit and still activating (ExecStartPre
  sleep) => held_active >= 1; a gated instance queued behind a slow After= unit (start
  --no-block) => counted through list-jobs; once A is stopped and C has exited =>
  held_active 0. A wrong-identity hold => refused, the admission directory byte-identical;
  the service
  UID cannot create, replace, link or remove held or hold.json (asService attempts, as
  TestManagedRootAdmissionForgery); a root-planted symlink at held, or a held file
  chowned to the service UID => RootHold reports no id (the heartbeat would carry none)
  and CommitHold refuses.
```

- [ ] **Step 2: Run them; expect FAIL.**

`GOFLAGS=-buildvcs=false go test ./internal/registry ./internal/edge ./internal/managedboot ./internal/instancectl -run 'TestRegistryFleetChannelsHeld|TestFleetChannelForSkipsHeld|TestEdgeReloadHeldChannels|TestTunnelHubAuthHeldAtomic|TestFleetRoute|TestFleetChannelFor|TestHoldRecord|TestCommitHold|TestAdmissionDropInHeld|TestManagedHoldDoor|TestFleetHoldDoor|TestManagedHoldBranch|TestFleetProbe|TestProbe|TestManagedRootAdmit|TestManagedAdmit' -count=1` (add `-race` for `TestTunnelHubAuthHeldAtomic` and `TestCommitHoldLocked`); `TMPDIR=<owned-short-dir> GOFLAGS=-buildvcs=false go test ./internal/host -run 'TestAdmissionDropInHeld|TestManagedHoldResponder|TestStatusTickManagedHold|TestManagedUnitClassification|TestManagedProbe' -count=1`. The root witness runs at the reviewed tip on the dev root-runner with the R1 witnesses.

- [ ] **Step 3: Add `FleetChannelsHeld` and its remote case; read it in the reload block right after `FleetChannelAuth` (same `e.tunnels != nil` guard, same error return); replace the reload's `SetDynamicAuth(fleetAuth)` (2b2@a69f3e8f edge.go:1440) with one `SetFleetAuth(fleetAuth, held)`.**

- [ ] **Step 4: Add `SetFleetAuth`, `firstUnheldOfFleet`; change step 2 of `fleetChannelFor` to use it. Update its doc comment (the joining box, the `box-10` ordering, held-only ⇒ dark, one-lock read, routing hygiene only).**

- [ ] **Step 5: Add the hold record, `CommitHold`/`RootHold` (hold lock, fsync-before-id), the two-condition drop-in, `AdmissionDropInsCurrent` and `managedHoldRequired`; the root door with its coverage check, `daemon-reload` and `managedHeldActive`, its hooks and the `managedGate` refusal; the domain-separated MAC, `SignFleetHold`, `serveFleetHold` (dispatched beside `serveFleetProbe`, 2b2@a69f3e8f edge.go:2089) and `serveManagedHold`; the prober's `Hold`; the heartbeat field read before `reg.List`. Extend the fleetprobe.go and admission.go doc comments (what the hold closes, one-way, the hub only forwards).**

- [ ] **Step 6: Repeat Step 2 to PASS; commit.**

Mutation checks (≤10): drop the held filter; install auth and held in two critical sections; root accepts an unsigned or wrong-identity hold (skip `VerifyHold`, or compare fleet and label but not op); the drop-in without the negative condition; RootHold reports an id from a marker that fails `openOwnedFile`, or before the existing files and directory are fsynced; read the heartbeat hold id after `reg.List` (counts from before the commit); the hub answers 200 from its own state when the box's answer is not 200; overwrite `hold.json` with a later hold's id; `managedHeldActive` counts only `active` units or skips `list-jobs`; commit without the coverage check or without root's `daemon-reload`.
Commit subject: `managed: hub skips held boxes; root closes admission on a hold`.

### Task 2: n-box harness, three boxes, later boxes and the key (box track, Astra)

**Files:**
- Modify: `internal/host/managed2b2_onebox_linux_test.go` (world 2b2:132-249; `createAndLaunch` :307-320; `heartbeat` :431-438; `hub` :449-476; `reconcile` :497-499).
- Create: `internal/host/managed2c_fleet_linux_test.go` (`//go:build linux`).

**Interfaces:**
- Consumes: 2b-2's world pieces (`obCloud`, `obStorage`, `obRootDoor`, `bootBox`, the real console over TLS); Task 1 `FleetChannelsHeld`, `edge.FleetHoldPath`, `managedboot.CommitHoldAs`, `RootHoldAs`, the prober's `Hold`.
- Produces (test-only, **new**): `type obBox struct { label string; f *mbFixture; join *managedJoin; door obRootDoor; edge ...; svc ...; eb ... }`; `newFleetWorld(t *testing.T, n int) *oneBoxWorld` (n=1 keeps `newOneBoxWorld`'s behaviour; `newOneBoxWorld` becomes a wrapper); `(w *oneBoxWorld) launchAll() []string` (every pending spec, any count); `(w *oneBoxWorld) bootLabel(label, userData string)`; `(w *oneBoxWorld) heartbeatFor(label string, at time.Time) string`; `(w *oneBoxWorld) reconcileFor(label string)`; the hub routes each probe/request by `req.Channel()` to that box's edge, and forwards each `edge.FleetHoldPath` post, by its peeked channel only, to that box's hold branch (the real door's forwarding rule; the hub answers nothing itself); each box's `obRootDoor` commits holds with `managedboot.CommitHoldAs` on its fake root, its start path refuses while `RootHoldAs` reports held (standing in for the drop-in, whose systemd behaviour Task 1's root witness proves), and `heartbeatFor` carries that root's hold id and a `held_active` count read before the registry counts, as `statusTick` does (the count is the box's fake units started and not yet exited, standing in for root's systemd read, which Task 1's root witness proves; `w.unitStuck[label]` keeps one running after its record has moved and its row is gone, as a slow stop does); the hub's applied held set and published routes change only in `(w *oneBoxWorld) hubReload() error` (reads `FleetChannelsHeld` and the records; `w.hubReloadErr` makes it fail and keep the previous state), so Task 11 can send late requests through a stale hub; `w.noHoldBranch[label]` makes a box answer the hold path 404, as a box on an older release does. One shared `w.bucket` (DirStore) so the key race is real across boxes. Tasks 3 and 11 use these.

No production code: B1 is already built (recon §0.1; 2b2 managedkey.go:78 `ensureFleetKey`, console `registerFleetSecretsKey(..., initialOnly=true)` answers `changed=false`). This task proves it.

**Census/review:** tests only.

- [ ] **Step 1: Refactor the world to n boxes with no behaviour change; `TestManaged2B2OneBox` and `TestManaged2B2KeyFailureStatus` pass unchanged on `newFleetWorld(t, 1)`.**

Run `TMPDIR=<owned-short-dir> GOFLAGS=-buildvcs=false go test ./internal/host -run 'TestManaged2B2OneBox|TestManaged2B2KeyFailureStatus' -count=1`; expect PASS before and after.

- [ ] **Step 2: Write the new tests.**

```text
TestManaged2CThreeBoxes: create --boxes 3 => three launches, three boots in the order
  box-2, box-3, box-1 => exactly one key object in w.bucket (one create-only PUT wins,
  the others GET and adopt), three heartbeats managed_key=ok, one registry fingerprint
  equal to the object's, six checks pass on all three, op done with no error; shop placed
  after ready reconciles only on the box its record names.
TestManaged2CLaterBox: one box ready; boxes add --boxes 1 => box-2 launches, boots:
  key step makes 1 GET, 0 mints, 0 PUTs; key door answers changed=false; box-2 ready;
  registry fingerprint unchanged.
TestManaged2CJoiningHeld: box-1 ready, box-2 joining => FleetChannelsHeld = {shop/box-2};
  after box-2 is ready => {}; box-1 is never held.
TestManaged2CBoxSideFailure: --boxes 3 with box-3's key object read failing (fake bucket
  GET error for box-3 only) => box-3 storage check fails, deadline cleanup terminates only
  box-3 (Terminate calls name box-3's cloud ID only); box-1, box-2 ready and serving;
  op done with error managed_partial_failure.
TestManaged2CKeyObjectMissing: fleet ready, key object deleted from w.bucket, boxes add
  --boxes 1 => box mints, PUT succeeds, door 409 => heartbeat managed_key=
  registration_refused, never ready, registry fingerprint unchanged, nothing overwritten.
```

- [ ] **Step 3: Run them; fix the harness until they PASS. A failure that needs production code stops the task and goes to the controller.**

`TMPDIR=<owned-short-dir> GOFLAGS=-buildvcs=false go test ./internal/host -run 'TestManaged2B2|TestManaged2C' -count=1`

- [ ] **Step 4: Commit.**

Commit subject: `test: managed fleet world with many boxes and later-box key proof`.

### Task 3: Partial failure says why (box track, Astra)

**Files:**
- Modify: `internal/compute/provisioner.go`, `fake.go`; `internal/awsmanaged/compute.go` (`launchRejections` 2b2:46-50, `rejected` :179-181); console `managedstore.go` (field), `managedworker.go` (first-dispatch rejection 2b2:588-592), `managedview.go` (`fleetShowBox`, `fleetShowOperation`, `managedFleetView`); root `fleets_managed.go` (`printFleetShow` 2b2:56-90), `apimode_managedfleets.go` (`apiFleetShowBox` 2b2:19-28, `apiFleetShowOperation` :36-44).
- Test: `internal/compute/fake_test.go`, `internal/awsmanaged` (mocked transport), console `managedworker_test.go`, `managedview_test.go`, `managed_e2e_test.go` (`TestManaged2B1SecretSurfaces` :761), root `fleets_managed_test.go`.

**Interfaces:**
- Produces (**new**, package `compute`): `type LaunchReason string`; `const LaunchReasonCapacity LaunchReason = "capacity"`, `LaunchReasonInstanceLimit = "instance_limit"`, `LaunchReasonSettings = "settings"`, `LaunchReasonOther = "other"`; `type LaunchRejection struct{ Reason LaunchReason }` with `func (r LaunchRejection) Error() string` (`"launch rejected: " + reason`) and `func (r LaunchRejection) Unwrap() error` returning `ErrLaunchRejected`; `func LaunchRejectionReason(err error) LaunchReason` (`LaunchReasonOther` unless `errors.As` finds a `LaunchRejection`).
- awsmanaged (**new**): `func launchReasonFor(code string) compute.LaunchReason`: `InsufficientInstanceCapacity` → capacity; `InstanceLimitExceeded` → instance_limit; `InvalidAMIID.Malformed`, `InvalidSubnetID.NotFound`, `InvalidGroup.NotFound`, `InvalidParameterValue`, `Unsupported`, `UnauthorizedOperation` and the adapter's own pre-dispatch validation refusals → settings; anything else → other. `rejected` wraps a `LaunchRejection`; the provider message never leaves the adapter. Do not widen `launchRejections`.
- Console (**new**): managedBox field `LaunchReason compute.LaunchReason` JSON `launch_reason,omitempty`, set only in the first-dispatch `ErrLaunchRejected` branch; `fleetShowBox.Note string` JSON `note,omitempty`; `fleetShowOperation.Summary string` JSON `summary,omitempty`; `func managedBoxNote(b managedBox) string` (this task: C42-C45 for a box with a `LaunchReason`; Tasks 5 and 7 extend it); `func managedOperationSummary(op managedOp, boxes []managedBox) string` (C40 when the op closed with `managed_partial_failure`, C41 with `managed_provisioning_failed`, else "").
- CLI wire types (Astra r1 #6): `apiFleetShowBox.Note string` JSON `note,omitempty`; `apiFleetShowOperation.Summary string` JSON `summary,omitempty` (same tags as the console types, so the decode keeps them).
- CLI: `printFleetShow` prints `Summary` in place of the raw `Operation ...` error text when non-empty, and one `  <label>: <note>` line per box with a note; the LAST ERROR column keeps the code.

**Census/review:** no root unit; console record field (record-write inventory: the managed blob gains a field). Copy C40-C45.

- [ ] **Step 1: Write the failing tests.**

```text
TestLaunchRejectionReason: LaunchRejection{capacity} wrapped twice => errors.Is
  ErrLaunchRejected and reason capacity; plain ErrLaunchRejected => other; nil => other.
TestAWSManagedLaunchReason (mocked transport): each code above => that reason; error text
  holds no AWS message, request ID or ARN; pre-dispatch validation refusal => settings.
TestManagedLaunchReasonPersisted: first dispatch rejected with each reason => box
  terminated, LastError managed_launch_rejected, LaunchReason set, quota released;
  rejection after an earlier dispatch => existing uncertain path, LaunchReason empty.
TestManagedPartialSummary: 3 requested, 2 ready, box-3 capacity => Summary
  "2 of 3 boxes are ready. failed: box-3. add the missing boxes with carlos fleets boxes add --boxes 1 shop";
  box-3 Note = C42 with the region; 0 of 3 ready (every launch rejected, no machine) =>
  C41 listing box-1, box-2, box-3, with no claim that machines are terminating.
TestFleetShowPartialCLI: the console's real show handler (httptest, partial-failure
  fixture) answers; the CLI decodes the body into apiFleetShowReply and printFleetShow
  prints the summary and the box-3 note, not "managed_partial_failure" on the operation
  line; exit status still failure. A field dropped from the CLI type fails this test.
TestManaged2B1SecretSurfaces (extended): launch reasons and notes carry no provider text.
```

- [ ] **Step 2: Run them; expect FAIL.**

`GOFLAGS=-buildvcs=false go test ./internal/compute ./internal/awsmanaged -run 'TestLaunchRejectionReason|TestAWSManagedLaunchReason|TestManagedCoreImports' -count=1`; `GOFLAGS=-buildvcs=false go test ./internal/console -run 'TestManagedLaunchReasonPersisted|TestManagedPartialSummary|TestManaged2B1SecretSurfaces|TestManagedPartialFailure|TestManagedFailureMatrix' -count=1`; `GOFLAGS=-buildvcs=false go test . -run TestFleetShowPartialCLI -count=1`.

- [ ] **Step 3: Implement the reason type, the adapter mapping, the persisted field, the summary and notes, and the CLI lines.**

- [ ] **Step 4: Repeat Step 2 to PASS; commit.**

Commit subject: `managed: launch rejection reasons and a partial-failure summary`.

### Task 4: Removal core: present stamp, the box's hold, ready to cleanup, confirm schedule (console track, Astra + Fable: terminate)

**Files:**
- Modify: console `managedstore.go` (`managedBox` 2b2@a69f3e8f:30-66; `ManagedWork` :383-385; `AdvanceManagedBox` :416-466; `FinishManagedOp` :467-511, all unmoved since `93880d22`), `managedworker.go` (`stepManagedBoxHeld` 2b2@a69f3e8f:413-440; `failManagedBoxHeld` :654; `cleanupManagedBox` :667-821; `managedReadyWire` :913-915; `finishManagedCleanup` :1056-1082; worker scheduling :236-268), `managedprobe.go` (hold sender beside `managedProbeChecks.probe`, 2b2@a69f3e8f:97-146), `server.go` (field beside `managedExtra`, 2b2@a69f3e8f:1028, and its constructor beside `managedExtraFor` :2014).
- Create: `internal/console/managedremove.go`, `managedremove_test.go`; extend `managedworker_test.go`, `managedrecovery_test.go`, `managedbudget_test.go`, `managedprobe_test.go`.

**Interfaces:**
- Consumes: `managedHeartbeat(ctx, fleet, label) (*status.Box, error)` (2b2@a69f3e8f managedready.go:38-55); `fleetInventoryFor(ctx, fleet) (records []provision.Record, sidecars int, complete bool, err error)` (main fleetbox.go:425); `fleetInventoryApps(ctx, placement string) ([]AppRef, error)` (:467); registry `ListFleetBoxes`, `SetFleetBoxToken`, `SetFleetBoxStatus`; `wakeManagedFleets()`; `s.cfg.Key` as `managedReadyWire` signs with it; `s.edgeProofKeys(ctx)` (2b2@a69f3e8f edgeproof.go:126) and `s.cfg.TunnelHost` as the readiness probe uses them (managedprobe.go:97-146); Task 1 `managedboot.HoldRecord`, `HoldKind`, `SignHold`, `NewHoldID`, `HoldReply`, `ParseHoldReply`, `edge.FleetHoldPath`, `edge.SignFleetHold`, `edge.FleetProbeAuthHeader`, `edge.FleetProbeChannelHeader`, `status.Box.ManagedHold`, `status.Box.ManagedHeldActive`; `provision.Record.ReplicaAssignment` (`replicas.Assignment.Boxes`, `.Retiring`, 2b2@a69f3e8f replicas/assignment.go:6-10), the assignment behind a route's `FleetBoxes` (reconcile.go:2639); `status.Box.Routes.Resident`, `.Routes.Hibernating` (`RouteCounts`, 2b2@a69f3e8f status/snapshot.go:839-845; `Box.Routes` :876) and `status.Box.Sidecars` (:929).
- Produces (**new**):
  - `type managedRemoval struct { Reason string "reason"; RequestedAt time.Time "requested_at"; By string "by"; DrainStart int64 "drain_start"; WaitUntil time.Time "wait_until,omitzero"; HoldID string "hold_id,omitempty"; HoldSentAt time.Time "hold_sent_at,omitzero"; HoldSends int "hold_sends,omitempty"; HoldCommittedAt time.Time "hold_committed_at,omitzero"; DrainedAt time.Time "drained_at,omitzero"; StoppedAt time.Time "stopped_at,omitzero"; Stopped string "stopped,omitempty"; ConfirmChecks int "confirm_checks,omitempty"; MoveChecks int "move_checks,omitempty" }` (JSON tags as quoted; `MoveChecks` is Task 7's). `Reason` ∈ `managedRemovalMember = "member"`, `managedRemovalFleet = "fleet"`, `managedRemovalLost = "lost"`. `Stopped` ∈ `instances_running`, `hold_unconfirmed`, `no_report`, `inventory_incomplete`, `apps_placed`. `HoldID` is `NewHoldID()`, generated once, in the write that creates a member or fleet Removal with `DrainStart > 0`, and reused by every send, re-run and console restart; a `DrainStart` 0 Removal (pre-enrolment, never admitted, so rule 12 already gates it) and Task 7's `lost` Removal (machine proven gone) have none. `HoldSentAt` is the last send attempt and `HoldSends` counts attempts (budget); both are written by CAS before the POST, so the next eligible send is `HoldSentAt`+1m whatever happens to the reply; `HoldCommittedAt` is the console's clock when a hold reply or a heartbeat first showed `HoldID`.
  - managedBox field `Removal *managedRemoval` JSON `removal,omitempty` (a pointer, so existing rows keep their exact bytes and SQL can test `json_extract(launch,'$.removal') IS NOT NULL`; a zero `time.Time` field would never read NULL).
  - `const managedRemovalWait = 15 * time.Minute`.
  - (Paul's rule 21; replaces rule 17's hub acknowledgement, which Astra r3 showed was a snapshot) `type managedHolder interface { SendHold(ctx context.Context, b managedBox, now time.Time) (committed string, ok bool) }`; Server field `managedHold managedHolder` (production `newManagedHoldSender(s)`, tests inject a counting wrapper). Production `(*managedHoldSender).SendHold`: `SignHold(s.cfg.Key, HoldRecord{Schema: 1, Kind: HoldKind, Fleet, Label, Op: b.OpID, HoldID, DrainStart, IssuedAt: now})`, mesh-signed with `SignFleetHold` over `<fleet>/<label>` and the wire, POSTed to `https://<TunnelHost>` + `FleetHoldPath` (the readiness probe's client rules: 10 s timeout, no redirects); `ok` only for a 200 whose single `X-Carlos-Probe-Channel` is exactly `<fleet>/<label>` and whose body parses strictly as a `HoldReply` naming the box's fleet, label and op; `committed` is that reply's `HoldID`. Anything else (unreachable hub, 401, 404 or 502 from a box without the branch, 503, mismatch) is not ok; no reason is kept. The reply only tells the console to stop sending; it never decides a terminate.
  - `func managedHoldReport(r *managedRemoval, beat *status.Box) (counts int, ok bool)`: ok only when `beat.ManagedHold == r.HoldID` (non-empty) and `beat.ManagedHeldActive != nil`; counts `*beat.ManagedHeldActive + beat.Routes.Resident + beat.Routes.Hibernating + beat.Sidecars` from that same snapshot. `ManagedHeldActive` is root's systemd count (Task 1): it covers a unit whose row reconcile deleted before it stopped, units with no row (`carlos run`, demo builds, db reads) and a start admitted just before the commit, none of which the registry counts see (Astra r4 P1-1, Fable r4 P1-1). Task 1 makes every count in such a snapshot postdate root's commit, so no clock comparison is needed.
  - `func (s *Server) beginManagedRemovalHeld(ctx context.Context, b managedBox, reason, by string, drainStart int64, now time.Time) error`: caller holds `lockFleet`; b is `ready`; writes a new Removal (`WaitUntil = now+15m`, a fresh `HoldID`) or, for a stopped one, clears `Stopped`/`StoppedAt` and sets a fresh `RequestedAt`/`WaitUntil`, keeping `DrainStart`, `Reason`, `HoldID`, `HoldSentAt` and `HoldCommittedAt` (the box stays held, so a re-run resumes with the same id and, once committed, only reads heartbeats); in both cases sets `NextCleanupAt` to zero (Astra r1 #7: a lost-box lookup's +30 min schedule must not postpone the removal past its 15 minutes); logs O01; wakes the worker.
  - `func (s *Server) stepManagedRemoval(ctx context.Context, b managedBox, now time.Time) error`: the ready-box step when `Removal != nil && Stopped == ""` (below).
  - Ready-box precedence in `stepManagedBoxHeld` (Astra r1 #7): a confirmed loss (Task 7 `stepManagedLostMove`) first; then an active removal (`stepManagedRemoval`); then an unconfirmed `Lost` (Task 7 `stepManagedLost`, which also runs for a stopped removal); then today's `finishManagedDrain`.
  - `func managedPresent(b managedBox, row registry.FleetBox) bool`: `row.Status == "active"` and (`b.EnrolDrainStart > 0 && row.DrainingSince == b.EnrolDrainStart` or `b.Removal != nil && b.Removal.DrainStart > 0 && row.DrainingSince == b.Removal.DrainStart`). Replaces the inline loop at 2b2 managedworker.go:678-684.
  - `func managedConfirmDelay(b managedBox) time.Duration`: for a box with Removal, 1, 2, 5, 10 minutes by `ConfirmChecks`, then 1 hour; otherwise 1 hour (today).

Step behaviour for a removing ready box (`stepManagedRemoval`), at most once per minute (`NextCleanupAt = now+1m`):
1. Reason `fleet`: `fleetInventoryApps("fleet/"+fleet)` non-empty ⇒ `Stopped = apps_placed`.
2. Records clear: the fleet inventory is complete, no non-replica record names this box (`FleetBox == label`), and no record's `ReplicaAssignment` lists the label in `Boxes` or `Retiring` (Fable r4 P2-1: `drainBox` skips replica records and a failed replica reconcile only logs, 2b2@a69f3e8f fleetrelabel.go:479-480, :520-523), all from this pass's one inventory read, no new calls. Not clear ⇒ not drained this pass; no hold send, no heartbeat GET (the hold waits until the records and replica assignments have moved, so wakes of a record still labelled here and replica traffic do not fail).
3. Hold: records clear, `HoldCommittedAt` zero and `HoldSentAt` zero or at least a minute old ⇒ first one CAS recording the attempt (`HoldSentAt = now`, `HoldSends++`; a lost CAS sends nothing), then one `s.managedHold.SendHold(ctx, b, now)` outside the lock, then a separate CAS for the reply: `HoldCommittedAt = now` with O18 when the reply's id is `HoldID` (another id: O19, nothing else; no reply: no write). A crash between the two CASes leaves the attempt counted and the next send at `HoldSentAt`+1m (Astra r4 P2). Once `HoldCommittedAt` is set no further hold is sent, across re-runs and console restarts (it is in the row).
4. Heartbeat: once `HoldSentAt` is set, one `managedHeartbeat` per pass. A snapshot carrying `HoldID` with `HoldCommittedAt` still zero sets it in the same CAS as below (O18); one carrying another id logs O19 and counts for nothing.
5. Drained when all hold: records clear this pass and `managedHoldReport` is ok with counts 0 on this pass's heartbeat (`held_active` 0 and zero registry counts). A hold reply alone, a heartbeat without the hold id or without `held_active`, or one with another removal's id never drains. Drained ⇒ one CAS: `HoldCommittedAt` set if zero, `DrainedAt = now`, `State = "terminating"`, `NextCleanupAt` zero; log O03; the existing `cleanupManagedBox` runs on the next pass.
6. Not drained and `now >= WaitUntil` ⇒ `Stopped`, first match: `inventory_incomplete` (this pass's inventory was not read whole); `instances_running` (a record or a replica assignment still names the box, or a heartbeat carrying `HoldID` with counts > 0, `held_active` included; a replica assignment maps here as the closest existing reason, since C23 already says instances still ran on it); `hold_unconfirmed` (`HoldCommittedAt` zero: the hub unreachable or the box's channel not on it, a box without the hold branch, root refused the hold, or the box holds an earlier id); `no_report` (committed, but no heartbeat carrying `HoldID` was read); `StoppedAt = now`; log O02. Nothing else changes: box ready and draining (and held, if the hold committed: it takes no new instances, as C23/C24 say), token valid, quota held. Never terminate here (D2, rule 21).

Host-claim: the step refuses like every managed step and sends no hold; Task 5's door refuses first (C10, rule 7).

Store rules in `AdvanceManagedBox` (**new**): a `ready` row may change state only to `terminating`, and only when `after.Removal != nil` and `after.Removal.DrainedAt` is set, whatever the Reason (Task 7's confirmed loss sets `DrainedAt` once its records have moved; Astra r1 #5, Fable F1); `DrainedAt` may be set only with `HoldCommittedAt` set and no later than `DrainedAt`, or with `Lost.ConfirmedAt` set (the machine is proven gone, so no hold proof is needed); a member or fleet Removal with `DrainStart > 0` carries a 64-hex `HoldID` from its first write (a `lost` Removal has none: its machine is proven gone), and `HoldID` never changes; `HoldCommittedAt` is set only from zero and never cleared; `publishing` rows never gain a Removal; a Removal with `DrainStart` 0 may be added to a pre-ready row only in the same write that moves it to `failed` or `terminated` (Task 5 `failManagedBoxWith`; Fable F9); once set, `Removal.DrainStart`, `Reason`, `By` are immutable and `Removal` is never cleared. `ManagedWork` box predicate gains `OR (state='ready' AND json_extract(launch,'$.removal') IS NOT NULL AND json_extract(launch,'$.removal.stopped') IS NULL)`. `FinishManagedOp` skips boxes with a Removal (neither ready nor failed); an op whose every box was removed closes `done` with no error (Astra r1 #8: a member's removal is not a provisioning failure).

Cleanup changes: `present` comes from `managedPresent`. A box with a Removal whose `DrainStart > 0`, whose token is not yet revoked and that is not present holds with `managedRetry(..., "managed_registry_mismatch", ...)` before any Find or Terminate. A Removal with `DrainStart` 0 (cancelled before enrolment: no registry row may exist yet, 2b2 managedenrol.go:166-190) keeps today's cleanup unchanged (Astra r1 #2, Fable F2). Every `NextCleanupAt` set in `cleanupManagedBox` for a box with a Removal uses `managedConfirmDelay` and increments `ConfirmChecks`. When Find returns the exact persisted ID in `shutting-down` after a recorded attempt on that ID, the pass only reschedules (no second Terminate). The comment "No publishing/ready row can reach this method" becomes "a ready row reaches it only through the removal CAS".

**Census/review:** termination path and its hold proof (Fable). Console record-write inventory (managed blob fields, store guard). No root unit, no door (Task 5); the root half is Task 1's. Copy C63 is shown by Task 5's notes; operator text O18, O19.

- [ ] **Step 1: Write the failing tests.**

```text
TestManagedPresentPredicate (table): enrol drain match => true; removal drain match =>
  true; ready box with enrol drain cleared and no removal => false; detached row => false;
  removal drain start differs from the row => false.
TestManagedReadyLeavesOnlyByRemoval (store): ready->terminating without Removal refused;
  with Removal not drained refused (each Reason); with DrainedAt accepted (each Reason);
  ready->failed always refused; publishing with a Removal refused; DrainStart/Reason/By
  change refused; Removal cleared refused; a DrainStart-0 Removal on launching accepted
  only in the write to failed, on reserved only in the write to terminated; DrainedAt
  without HoldCommittedAt (member, fleet) refused, with Lost.ConfirmedAt accepted; a
  DrainStart>0 member or fleet Removal without a 64-hex HoldID refused (a lost one
  without accepted); HoldID changed refused;
  HoldCommittedAt changed or cleared once set refused.
TestManagedRemovalWaitsForZero: removal stamped at t0 with HoldID h, records clear, hold
  sent at t0+1m (reply committed h), heartbeat managed_hold h with managed_held_active 0,
  Resident 0, Hibernating 0, Sidecars 0 => that pass moves to terminating; next pass
  revokes the token (registry hash changed), Find, records the attempt, Terminate once
  with the persisted identity. Resident 1 or Sidecars 1 with managed_hold h => stays
  ready; managed_held_active 1 with every registry count 0 (a unit whose row is gone) =>
  stays ready; managed_hold h without managed_held_active => stays ready. A record still
  labelled box-2, or a record whose ReplicaAssignment lists box-2 in Boxes or Retiring
  => stays ready, zero hold sends, zero heartbeat GETs, and at the cap instances_running.
TestManagedRemovalNeedsHoldReport: zero counts with no managed_hold (a snapshot from
  before the commit) => stays ready even after the reply said committed; zero counts
  with managed_hold of another removal's id => stays ready, O19; managed_hold h with
  counts 1, then the next pass h with 0 => drained only on the second; the reply's
  committed id alone never drains; a heartbeat carrying h before any reply => sets
  HoldCommittedAt (O18) and, with zero counts, drains.
TestManagedRemovalHoldSender (real managedHoldSender against an httptest hub that
  forwards to a fake box): the wire verifies with VerifyHold under ReleasePub for the
  box's identity and carries HoldID, DrainStart, IssuedAt; the mesh signature verifies in
  the hold domain only; a reply naming box-3 when box-2 was sent, another op, a malformed
  body, X-Carlos-Probe-Channel absent, doubled or naming another channel, a 302 to
  another host, 401, 404, 502, 503 => not ok, HoldCommittedAt zero.
TestManagedRemovalHoldUnconfirmed: the box never commits (its branch answers 404, as an
  older release; or root refuses, drop-ins not current) while its heartbeats show
  Resident 0 without managed_hold => hold sends one a minute, Stopped hold_unconfirmed;
  zero Find/Lookup/Terminate; show C63; registry row active and draining; token
  unchanged; quota counted.
TestManagedRemovalHoldPersisted: a fresh Server on the same DB after each cut: the
  attempt CAS committed and the POST not sent; the POST sent and the reply CAS not
  written => HoldSends and HoldSentAt already in the row, the same HoldID re-sent no
  sooner than HoldSentAt+1m; a cut every pass for 15 minutes => sends <= 15 and
  HoldSends equals the sends; the attempt CAS fails (injected) => no POST. After
  HoldCommittedAt is recorded a restart sends nothing more and drains on the next zero
  heartbeat carrying h.
TestManagedRemovalRerunSameHold: stopped hold_unconfirmed, then stopped no_report after
  a commit; each re-run keeps HoldID (no NewHoldID call) and HoldCommittedAt, clears
  Stopped, a fresh WaitUntil; after a commit the re-run sends no hold, only heartbeat GETs.
TestManagedRemovalResetsSchedule: ready box with NextCleanupAt = now+30m (as Task 7's
  running lookup leaves it); beginManagedRemovalHeld => NextCleanupAt zero, the next
  worker pass runs the removal step; same for a re-run after a stop. (Task 7 adds the
  case with a Lost stamp: removal step only, no Lookup.)
TestManagedRemovalStopsAtCap: at WaitUntil, committed and a heartbeat with managed_hold h
  and Resident 2, or with managed_held_active 1 and zero routes => Stopped
  instances_running; a record still naming the box =>
  instances_running; committed by the reply but no heartbeat carrying h => no_report;
  never committed => hold_unconfirmed; inventory incomplete => inventory_incomplete. In
  each case: zero Find/Lookup/Terminate, registry row active and draining, token
  unchanged, quota counted, then 100 passes => zero further calls of any kind.
TestManagedRemovalRegistryMismatch: removal drain start differs from the row => held with
  managed_registry_mismatch, zero Terminate. Removal with DrainStart 0 on a failed box with
  no registry row => no hold, today's Find and Terminate.
TestManagedRemovalConfirmSchedule: after Terminate at T, confirm passes at T+1m, +3m, +8m,
  +18m, then hourly; instance shutting-down at T+1m => no second Terminate; terminated at
  T+3m => ready.json deleted, registry row detached, state terminated, a new reserve at the
  ceiling succeeds (quota released).
TestManagedRemovalRestart: a fresh Server on the same DB after each of: stamped; mid-wait;
  terminating committed before Find; attempt recorded before Terminate sent; Terminate
  sent => resumes; Terminate calls <= 2 and all name the same cloud ID; zero Launch.
TestManagedRemovalHostClaim: HostClaim on => the step refuses like every managed step;
  zero hold sends.
TestManagedFinishOpWithRemoval: 3-box op, box-3 removed while siblings still joining =>
  op closes done with no error once box-1 and box-2 are ready; every box removed => done,
  no error.
TestManagedRemovalBudget: one removing box over 15 minutes of passes => inventory reads
  <= 15; hold sends <= 15 while uncommitted, 0 while a record names the box, 0 after the
  commit; heartbeat GETs <= 15 and 0 before the first send; edge-proof key store GETs
  <= 2 per send on a cold and on an expired cache; provider calls 0 until drained;
  stopped => 0 of anything; settled ready boxes => 0 hold sends.
```

- [ ] **Step 2: Run them; expect FAIL.**

`GOFLAGS=-buildvcs=false go test ./internal/console -run 'TestManagedPresentPredicate|TestManagedReadyLeavesOnlyByRemoval|TestManagedRemoval|TestManagedFinishOpWithRemoval|TestManagedCleanup|TestManagedProbe|TestManaged2B2Budget|TestManagedIdleBudget' -count=1` (`TestManagedRemoval` covers `...NeedsHoldReport`, `...HoldSender`, `...HoldUnconfirmed`, `...HoldPersisted`, `...RerunSameHold` and `...ResetsSchedule`).

- [ ] **Step 3: Add the Removal field, store rules, `ManagedWork` predicate and `FinishManagedOp` change.**

- [ ] **Step 4: Add `managedHoldSender` and the `managedHold` field, `managedHoldReport`, `beginManagedRemovalHeld`, `stepManagedRemoval` (wired in `stepManagedBoxHeld` before `finishManagedDrain` for ready boxes), `managedPresent`, `managedConfirmDelay` and the cleanup changes.**

- [ ] **Step 5: Repeat Step 2 to PASS; commit.**

Mutation checks (≤12; two over the ~10 guide, for the r4 fixes): accept a heartbeat without the hold id (drain on zero counts once the reply said committed); accept a hold id from another removal (compare non-empty instead of equal); accept a report generated before the commit (keep counts from an earlier heartbeat and the id from a later one); terminate on `hold_unconfirmed` at the cap; generate a new `HoldID` on a re-run; ignore Hibernating, Sidecars or `ManagedHeldActive` (or treat it absent as 0); skip the replica-assignment check; record `HoldSentAt`/`HoldSends` after the send instead of before; apply the registry-mismatch hold to a DrainStart-0 removal (and skip it for DrainStart > 0); drop the `shutting-down` no-resend rule; let `ManagedWork` load stopped removals; keep `NextCleanupAt` when a removal begins.
Commit subject: `managed: removal core: box hold, zero report, terminate, confirm`.

### Task 5: `carlos fleets boxes remove` (console track, Astra + Fable: terminate trigger)

**Files:**
- Modify: `internal/console/fleetrelabel.go` (`drainBox` main:412-529), `managedremove.go`, `managedview.go`, `routedecls.go` (beside the drain route, main:874), `testdata/claim-routes.txt` (beside :338); root `fleets.go` (`fleetsUsage` :35-53, `RunFleets` "boxes" :139-143), `fleets_managed.go`; `docs/site/cli.md` (after `### carlos fleets boxes add`); `parity/parity.tsv` (row `fleets-boxes-remove`), `make parity-doc` output.
- Test: `managedremove_test.go`, `fleetrelabel_test.go`, `managedview_test.go`, root `fleets_managed_test.go`; parity and docsite tests.

**Interfaces:**
- Consumes: Task 4 `beginManagedRemovalHeld`, `managedRemoval`; `failManagedBoxHeld(ctx, b, reason, now)` (2b2:654); `apiFleet`, `allowWrite`, `s.audit`; `msgDrainStrandsApps` shape; `fleetPausedError`.
- Produces (**new**):
  - `func (s *Server) drainBoxHeld(ctx context.Context, fleet, label string, now time.Time) (stuck []string, since int64, err error)`: today's `drainBox` body after the lock, returning `SetFleetBoxDraining`'s answer (an existing drain keeps its first start). `drainBox(ctx, fleet, label) (stuck []string, err error)` keeps its signature: it takes `lockFleet` and calls `drainBoxHeld`. (Recon's "run drainBox under lockFleet" would deadlock: `drainBox` takes the lock itself, main:419-420.)
  - `type managedRemoveOutcome string` with `"started"`, `"already_removing"`, `"already_removed"`.
  - `func (s *Server) failManagedBoxWith(ctx context.Context, b managedBox, reason string, removal *managedRemoval, now time.Time) error`: today's `failManagedBoxHeld` body (2b2 managedworker.go:654-665) plus `next.Removal = removal`, in its one `saveManagedBox` (Fable F9: a `reserved` box goes straight to `terminated` in that same write). `failManagedBoxHeld(ctx, b, reason, now)` becomes `failManagedBoxWith(ctx, b, reason, nil, now)`.
  - `func (s *Server) removeManagedBoxHeld(ctx context.Context, f *registry.Fleet, label, by, reason string, now time.Time) (managedRemoveOutcome, []string, error)`: caller holds `lockFleet`; per state: `ready` (Removal nil or stopped) ⇒ `drainBoxHeld` (stuck apps ⇒ return them, nothing changed), then reload the box with `loadManagedBox` (Fable F7: the drain's `finishManagedDrain` may have saved the row), then `beginManagedRemovalHeld(..., since, ...)`; `ready` with an active Removal, `failed`, `terminating` ⇒ already_removing; `reserved`/`launching`/`booting`/`enrolled` ⇒ `failManagedBoxWith(..., "managed_removed", &managedRemoval{Reason, RequestedAt, By, DrainStart: 0}, now)` ⇒ started (an enrolled box's cleanup is present through its enrol drain; earlier ones keep today's not-present cleanup); `publishing` ⇒ `errManagedRemovePublishing`; `terminated` ⇒ already_removed. Host-claim ⇒ `errManagedRemoveHostClaim`.
  - Door `POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/remove`, handler `(*Server).handleAPIManagedBoxRemove`, `kindCLI`, `svcrole.Set{}` (human act, like drain); strict empty JSON body; reply `{"outcome": "<managedRemoveOutcome>"}`; audit O13.
  - CLI: `runFleetsManagedRemove(args []string)` (flags `--account`, `--account-id` with C58, `--console` with C56; exactly `<fleet> <label>`, else C59; name errors C61); `func (s *apiSession) removeManagedBox(ctx context.Context, a apiAcct, fleet, label string) (string, error)`; prints C17, C07 or C08 by outcome and exits 0; it does not follow (C17 names `carlos fleets show`).
  - Show: `managedFleetView` maps a box with a Removal to STATE `removing` (C18) unless terminated; `managedBoxNote` adds C19-C26 and C63 (`hold_unconfirmed`) by removal phase and `Stopped`, C22 for terminated with a removal. New `fleetShowBox.Removal string` JSON `removal,omitempty` ∈ `active` (Removal set, not stopped, not terminated), `stopped`, `done` (terminated); the CLI's `apiFleetShowBox` gains the same field.
  - Show outcome (Astra r1 #8): `managedOperationView` (2b2 managedview.go:131-149) ignores boxes with a Removal when it infers failure; when every box of the op carries a Removal the outcome is `removed`. A create that succeeded stays `success` after a box is removed.
  - Show follows removals (Astra r1 #8, decision): `followManagedFleetFrom` (2b2 apimode_managedfleets.go:125-152) keeps polling while the operation is open or any box's `removal` is `active`, and stops when the operation is closed and no removal is active (each removal settled or stopped). A removal never changes the exit status: a stopped removal prints its note (C23-C26, C63) and exits 0. An interrupt while only removals are followed prints C62 in place of the operation sentence.

Error mapping (copy ids): BYO fleet C09 (409); host-claim C10 (409); rate C11 (429); unknown label C12 (404); detached C13 (409); paused C14 (409); stuck apps C05 (409); publishing C06 (409); incomplete read C15 (503); other C16 (503). Another account's fleet answers as `apiFleet` does today (404).

**Census/review:** new member refusal door (refusal-door and authority census, claim-routes line); terminate trigger (Fable). Copy C02, C04-C26, C49, C56, C58, C59, C61, C62, C63.

- [ ] **Step 1: Write the failing tests.**

```text
TestDrainBoxHeldUnchanged: drainBox through the wrapper keeps every existing drain test
  green (run TestFleetDrain*); drainBoxHeld returns the first drain start on a re-drain.
TestManagedBoxRemoveDoor (table over box states): ready => 200 started, registry
  draining_since set, Removal{member, DrainStart = draining_since, WaitUntil = +15m}, audit;
  enrolled => 200 started, failed managed_removed, then cleanup revokes (enrol drain
  present) and terminates; launching and booting (no registry row) => 200 started, one
  write (failed + Removal DrainStart 0), cleanup Finds by identity and Terminates once,
  no managed_registry_mismatch; launching with an ambiguous launch reply (attempt
  recorded, no CloudID) => cleanup Finds by the client token and tags, Terminates what it
  finds, or follows today's absence rules; reserved with no launch => terminated in the
  same write, Removal present; publishing => 409 C06, nothing changed; failed/terminating/
  removing => 200 already_removing; terminated => 200 already_removed; unknown label 404;
  detached 409 C13; BYO 409 C09; host-claim 409 C10 (no SQL or registry write);
  rate-limited 429; other account 404; stuck apps 409 C05 with registry not draining and
  no Removal.
TestManagedBoxRemoveLastBox: one-box fleet with a placed native app => 409 C05, nothing
  changed; one-box fleet with no apps => 200 started.
TestManagedBoxRemoveIdempotentAfterDrain: drainBoxHeld committed, stamp write fails
  (injected) => 503 C16; re-run => 200 started with the original drain start.
TestManagedBoxRemoveRerunAfterStop: Stopped instances_running or hold_unconfirmed => re-run
  clears Stopped, fresh WaitUntil, same DrainStart, same HoldID, HoldCommittedAt kept,
  worker woken.
TestManagedBoxRemoveFreshlyReady: box whose enrol drain is still set (finishManagedDrain
  not yet run) => drainBoxHeld saves the row, the stamp lands on the reloaded row, 200
  started (no spurious 503).
TestFleetShowRemoving: show STATE removing, removal active/stopped/done, and notes C19,
  C20, C21, C22, C23-C26, C63 per phase; a create op that succeeded keeps outcome success after
  box-3 is removed; an op whose every box was removed shows outcome removed.
TestFleetShowFollowsRemoval (root, HTTP to CLI): the console's real handlers on httptest,
  a closed successful create and box-3 removing; carlos fleets show follows, prints C19,
  C21, C22 as the worker advances, returns nil once box-3 is done; with the removal
  stopped instances_running it prints C23 and returns nil; interrupted mid-removal it
  prints C62.
TestFleetsBoxesRemoveCLI (root): posts to .../boxes/box-3/remove; prints C17/C07/C08 by
  outcome; wrong arg count prints C59; usage text contains C02 verbatim; flag help holds
  C56 and C58.
Parity/docs: TestParityTableCoversConsoleRoutes, TestParityCLIPaths, TestParityPageIsCurrent,
  the docsite heading check for "carlos fleets boxes remove".
```

- [ ] **Step 2: Run them; expect FAIL.**

`GOFLAGS=-buildvcs=false go test ./internal/console -run 'TestDrainBoxHeldUnchanged|TestFleetDrain|TestManagedBoxRemove|TestFleetShowRemoving|TestManagedFailure|TestParity' -count=1`; `GOFLAGS=-buildvcs=false go test . ./parity/... ./internal/docsite -run 'TestFleetsBoxesRemoveCLI|TestFleetShowFollowsRemoval|TestParity|TestDocsite' -count=1`.

- [ ] **Step 3: Split `drainBox`; add `failManagedBoxWith`, `removeManagedBoxHeld`, the door, route, claim-routes line, CLI, show mapping, outcome and follow changes, cli.md section C49, parity row; run `make parity-doc`.**

- [ ] **Step 4: Repeat Step 2 to PASS; commit.**

Mutation checks (≤6): stamp without the drain; take the drain start from `now` instead of `SetFleetBoxDraining`'s answer; fail a publishing box; accept a BYO fleet; count a removed box as a provisioning failure; stop following while a removal is active.
Commit subject: `fleets: boxes remove drains, terminates and detaches a managed box`.

### Task 6: `carlos fleets remove` (console track, Astra)

**Files:**
- Modify: `managedremove.go`, `managedstore.go` (`migrateManaged` ALTER list 2b2:118-122; `managedAllocate` :313-320), `managedworker.go` (`cleanupManagedBox` before Find, `finishManagedCleanup` :1056-1082), `store.go` (`claimRawSetAppPlacement` main:2019-2021), `claim_app_identity.go` (:84), `demo_store.go` (:274), `fleets.go` (`placeAppTarget` error mapping after `SetAppPlacementContext`, main:971-974), `routedecls.go`, `testdata/claim-routes.txt`; root `fleets.go`, `fleets_managed.go`; `docs/site/cli.md`; `parity/parity.tsv` (row `fleets-remove`); `managedview.go` (C33).
- Test: `managedremove_test.go`, the existing placement tests (below), root `fleets_managed_test.go`.

**Interfaces:**
- Consumes: Task 5 `removeManagedBoxHeld`; `fleetInventoryApps(ctx, "fleet/"+name)` (store placement plus legacy route fallback); `s.store.ManagedFleet`; Task 4's `apps_placed` stop.
- Produces (**new**): `func (s *Server) removeManagedFleetHeld(ctx context.Context, f *registry.Fleet, by string, now time.Time) (started int, err error)`; door `POST /api/cli/fleets/{account}/{fleet}/remove`, handler `(*Server).handleAPIManagedFleetRemove`, `kindCLI`, `svcrole.Set{}`; reply `{"started": n}`; CLI `runFleetsRemove(args []string)` (flags as Task 5 with C57 for `--console`; exactly `<fleet>`, else C60; name errors C61) and `func (s *apiSession) removeManagedFleet(ctx context.Context, a apiAcct, fleet string) (int, error)`; prints C31, or C32 when n is 0.
- Fleet-removal gate (**new**, Astra r1 #3): column `managed_fleet_storage.removing INTEGER NOT NULL DEFAULT 0` (every managed fleet has this row from preparation, 2b2 managedhistory.go:290); `func (s *Store) SetManagedFleetRemoving(ctx context.Context, fleet string, on bool) (changed bool, err error)` (one CAS on the column); `var errManagedFleetRemoving = errors.New("managed fleet is being removed")`.
- The gate in every placement write, inside the same UPDATE statement (so no check-then-write gap and no new lock): when the target is `fleet/<name>`, each of these gains `AND NOT EXISTS (SELECT 1 FROM managed_fleet_storage WHERE removing=1 AND 'fleet/'||fleet=?)`, and zero rows changed with the gate set answers `errManagedFleetRemoving`:
  - `claimRawSetAppPlacement` (main store.go:2019), behind `SetAppPlacement`/`SetAppPlacementContext`; its callers are `placeAppTarget` (fleets.go:971, reached from the three place handlers :1087, :1151, :1200) ⇒ 409 C53 before any record is stamped; `carlos apps create --place` (server.go:5434) ⇒ the existing best-effort path logs and leaves the app unplaced; the placement backfill (sealkey.go:288) ⇒ skips the app (its target comes from routes that `fleetInventoryApps` already counts).
  - the host-claim placement write (claim_app_identity.go:84) and the demo create (demo_store.go:274): same clause; each answers its existing failure. (Managed removal is refused on host-claim, so the first never meets a set gate; the clause keeps the rule uniform.)
  - `boxes add`: `managedAllocate` (2b2 managedstore.go:313) refuses with C53 (409) while the fleet's gate is set, in its existing transaction.
  - A grep test (`TestPlacementWritesCarryGate`) fails if any console `UPDATE apps SET ... placement` statement lacks the clause, so a new entry point cannot skip it.

Order under `lockFleet`: refuse BYO (C29, decision D3), host-claim (C30), open operation (C28), any publishing box (C06); no live box ⇒ C32 with the gate untouched; then set the gate; then read placed apps (C27, names them): if any, clear the gate when this request set it and refuse, nothing else changed; then `removeManagedBoxHeld(..., "fleet", ...)` for every live box. A placement that committed before the gate is seen by that read; one after it is refused by its own UPDATE. The gate is cleared only by the worker, in the same SQL transaction that saves the fleet's last non-terminated box as `terminated` (a conditional `UPDATE managed_fleet_storage SET removing=0` when no other box of the fleet is live; Astra r2 P2: a crash between two writes would leave placement refused forever; test `TestManagedFleetRemoveGateClearAtomic`: interrupt at that boundary, restart, `boxes add` and placement succeed); a stopped fleet removal keeps it, and re-running `carlos fleets remove` resumes (gate already set ⇒ continue). Cleanup re-check: for a box whose `Removal.Reason` is `fleet` and whose termination is not confirmed, `cleanupManagedBox` reads `fleetInventoryApps("fleet/"+fleet)` before Find; non-empty ⇒ `managedRetry(..., "managed_apps_placed", ...)` hourly with O16, zero Find/Terminate (a legacy route-only placement is outside the column gate). The fleet record, registry fleet row, `managed_fleet_storage` row, bucket and IAM user are kept (no delete calls; their deletion is the deferred retention work). Show on a managed fleet with no live boxes prints C33.

**Census/review:** new member refusal door; changed `Store.claimRawSetAppPlacement` (a census-listed unit, plan14 root-reads row) and the two other placement writes (record-write inventory); new store column. Copy C03, C27-C33, C50, C53, C57, C60, C61.

- [ ] **Step 1: Write the failing tests.**

```text
TestManagedFleetRemoveDoor (table): app placed by store column => 409 C27 naming it;
  legacy route-only placement => 409 C27; open op => 409 C28; publishing box => 409 C06;
  BYO => 409 C29; host-claim => 409 C30; other account => 404; rate => 429; in every
  refusal nothing changed. No apps, 3 ready boxes => 200 started 3, each Removal{fleet};
  a joining box => failed managed_removed; zero boxes => 200 started 0.
TestManagedFleetRemoveKeepsRecords: after every box terminated: registry fleet row, fleet
  owner record, managed_fleet_storage row present; fleetstore.Fake and compute.Fake saw no
  delete or user call beyond Terminate; show prints C33.
TestManagedFleetRemoveAppPlacedMidway: removal stamped, then a legacy route-only placement
  appears (outside the column gate) => next step Stopped apps_placed on every waiting
  box, zero Terminate; show C26.
TestManagedFleetRemoveGate: 2-box fleet removal; hook after the worker's terminating CAS
  for box-1 and before its cleanup pass: place door => 409 C53, placement column
  unchanged, no record stamped; apps create --place => app created unplaced; backfill
  => skipped; demo create on the fleet => refused; boxes add => 409 C53; then cleanup
  terminates box-1 once. A legacy route placement at the same hook => cleanup holds
  managed_apps_placed, zero Find/Terminate. After the last box is terminated the gate is
  clear and the place door succeeds.
TestManagedFleetRemovePlacedBeforeGate: placement committed after the door's first checks
  and before the gate (hook) => the post-gate read sees it => 409 C27, gate cleared, no
  box drained or stamped.
TestManagedFleetRemoveRerun: restart after the gate is set and before any stamp => fleet
  still refuses placement; carlos fleets remove again => stamps every live box.
TestPlacementWritesCarryGate: source scan of internal/console for UPDATE apps ...
  placement statements; each carries the gate clause.
TestFleetsRemoveCLI (root): posts .../production/remove; prints C31 or C32; usage has C03;
  wrong arg count prints C60; flag help holds C57 and C58.
```

- [ ] **Step 2: Run them; expect FAIL.** `GOFLAGS=-buildvcs=false go test ./internal/console -run 'TestManagedFleetRemove|TestPlacementWritesCarryGate|TestPlace|TestAppPlace|TestAPICreateAppWithPlace|TestBackfillAppPlacements|TestClaimAppPlacement|TestDemoPublishPlacement|TestParity' -count=1`; `GOFLAGS=-buildvcs=false go test . -run TestFleetsRemoveCLI -count=1`.

- [ ] **Step 3: Implement the gate column and its clause in each placement write, the add refusal, the door, the worker's gate clear and cleanup re-check, CLI, docs section C50, parity row; `make parity-doc`.**

- [ ] **Step 4: Repeat Step 2 to PASS; commit.**

Mutation checks (≤4): drop the clause from one placement UPDATE; set the gate after the placed-apps read; clear the gate when a removal stops; skip the cleanup re-check.
Commit subject: `fleets: remove a managed fleet's boxes, keeping fleet and bucket`.

### Task 7: Lost-box confirmation (console track, Astra + Fable: evidence)

**Files:**
- Modify: `internal/console/fleetrelabel.go` (`fleetRelabelPass` main:105-137), `fleetbox.go` (`loadFleetViewRequiredAt` main:286-330), `managedworker.go` (`stepManagedBoxHeld`), `managedstore.go` (`ManagedWork`, `AdvanceManagedBox`), `managedview.go`, `system_managedfleets.go`, `routedecls.go`, `testdata/claim-routes.txt`; root `system_managedfleets.go` (usage :18-22, dispatch :24-35), `system.go` help (:160); `docs/site/cli.md`; `parity/parity.tsv`.
- Create: `internal/console/managedlost.go`, `managedlost_test.go`; extend `fleetrelabel_test.go`, `managedbudget_test.go`.

**Interfaces:**
- Consumes: Task 4 `managedRemoval`, store rules, `managedPresent`; `Compute.Lookup(ctx, region, cloudID)` (exact ID; `os.ErrNotExist` only for definitive absence, 2b2 compute.go:513); `managedInstanceMatches`; `fleetBoxLostAfter` (main fleetrelabel.go:65, 20 minutes); registry `SetFleetBoxDraining`; `managedOperator(w, r)` (2b2 system_managedfleets.go:13: `CARLOS_SYSTEM_OPERATORS` only, 404 otherwise, the gate every `carlos system managed-fleets` verb uses); `auditSystem(addr, action, detail)`.
- Produces (**new**):
  - `type managedLost struct { Since time.Time "since"; LastSeen time.Time "last_seen,omitzero"; Evidence string "evidence,omitempty"; Lookups int "lookups,omitempty"; ConfirmedBy string "confirmed_by,omitempty"; ConfirmedAt time.Time "confirmed_at,omitzero"; NoBox int "no_box,omitempty" }` (`NoBox`: records the last move pass had no destination for); `Evidence` ∈ `running`, `stopped`, `shutting_down`, `terminated`, `not_found`, `lookup_failed`, `identity_mismatch`, `operator`. managedBox field `Lost *managedLost` JSON `lost,omitempty`.
  - `fleetView.HeartbeatsWhole bool`: set when the fleet's heartbeat listing was read and complete. `loadFleetViewRequiredAt` is unchanged: a one-box fleet (managed or BYO) still reads no listing, so `HeartbeatsWhole` is false for it and heartbeats never suspect it. One-box managed fleets are suspected only by the Task 8 sweep (below).
  - `func (s *Server) noteManagedLost(ctx context.Context, fleet string, v fleetView, now time.Time)`: called by `fleetRelabelPass` under the fleet's lock for fleets whose registry row is managed, after the view loads; for each `ready` box with no Removal or a stopped one: `HeartbeatsWhole`, the view box's `LastSeen` zero or older than `fleetBoxLostAfter` (heartbeat age read directly, not `boxGone`, which answers "draining" first for a box whose removal stopped; Astra r1 #5, Fable F1), and no `Lost` ⇒ stamp `Lost{Since: now, LastSeen}`, `NextCleanupAt` zero, log O04, wake the worker; a fresh heartbeat and an unconfirmed `Lost` ⇒ clear it (log O04). Never stamps from an incomplete listing.
  - `func (s *Server) noteManagedLostFromSweep(ctx context.Context, b managedBox, now time.Time)`: called by Task 8 for a `live_but_terminated` or `live_but_missing` finding on a `ready` box with no `Lost` and no Removal or a stopped one; stamps `Lost{Since: now}` (no evidence) and wakes the worker. This is the only SQL the sweep causes; the exact-ID `Lookup` below still decides. Works for every fleet size; it is the only suspicion path for one-box fleets.
  - `func (s *Server) stepManagedLost(ctx context.Context, b managedBox, now time.Time) error` (ready box with `Lost` and no `ConfirmedAt`), one exact `Lookup(b.Region, b.CloudID)` outside the lock:
    - same ID, identity tags match, `terminated` ⇒ `confirmManagedGoneHeld(..., "console")`;
    - `shutting-down` ⇒ evidence `shutting_down`, next +2 min;
    - `running`/`pending`/`stopping` ⇒ `running`; `stopped` ⇒ `stopped`; next +30 min; no action, except one `managedHeartbeat` GET: a heartbeat newer than `Lost.Since` clears the unconfirmed `Lost` (O04 "reporting again"). This is the only clearing path on a one-box fleet, whose relabel pass reads no listing (Fable F8); it runs only while the box is suspected;
    - `os.ErrNotExist` ⇒ `not_found`; no further lookups; holds quota (rule 4: no terminate was attempted);
    - tags differ ⇒ `identity_mismatch`, hourly; any other error ⇒ `lookup_failed`, +2, +5, +10 min then hourly (`func managedLostDelay(evidence string, lookups int) time.Duration`).
  - `func (s *Server) confirmManagedGoneHeld(ctx context.Context, b managedBox, by string, now time.Time) error`: `SetFleetBoxDraining(fleet, label, now)` (keeps an existing start, so a stopped removal's start survives), then one CAS: if `b.Removal` is nil, a new `Removal{Reason: lost, By: by, DrainStart: since}`; otherwise the existing Removal is kept (Reason, By, DrainStart unchanged) with `Stopped`/`StoppedAt` cleared (Astra r1 #5, Fable F1); `TerminationConfirmed = true`, `Lost.ConfirmedBy/ConfirmedAt`, `NextCleanupAt` zero; the state stays `ready`; log O06. The box then moves its records (next bullet) before anything is revoked or detached.
  - `func (s *Server) stepManagedLostMove(ctx context.Context, b managedBox, now time.Time) error` (**new**, Astra r1 #1), the ready-box step when `Lost.ConfirmedAt` is set. Under `lockFleet`: `loadFleetViewRequiredAt(ctx, fleet, now, true)` (reads the heartbeat listing, deployment listing and inventory even for one active box; the dead box is still active and draining in the registry, so the view lists it and `chooseDestination` excludes it); labels paused (`labelsPausedBy`) counts as no destination. For each non-replica record labelled to the box: movable and `chooseDestination(rootfs, label)` non-empty ⇒ planned with reason "lost"; `writeRelabels` writes them (each is a CAS on the record's label, so the 1b relabel pass moving the same record is harmless). When the view was read whole and every record naming the box was written ⇒ one CAS: `Removal.DrainedAt = now`, `State = "terminating"`; the existing cleanup then revokes (present), deletes ready.json and detaches with zero Terminate calls (`TerminationConfirmed`). Otherwise `MoveChecks++`, `Lost.NoBox` = records with no destination, `NextCleanupAt` by `managedConfirmDelay`'s 1, 2, 5, 10 minutes then hourly (counted by `MoveChecks`), log O15. Restart at any point repeats the step: moved records no longer name the box, so the step only finishes the rest. Choice (one line): moving the records in the confirm path makes recovery independent of the relabel pass's two-box gate and adds no steady-state read; the view is read only while a confirmed box still exists.
  - Quota at confirmation (**new**): `managedAllocate`'s count (2b2 managedstore.go:315) also excludes rows with `json_extract(launch,'$.lost.confirmed_at') IS NOT NULL`. The machine is proven gone, so a fleet with no surviving box can add one at its limit; the held records move to the new box once it reports fresh (the move step's backoff finds it). C38's promise (counts until confirmed) holds.
  - Store rules: `Lost.Since` immutable while set; `Lost` cleared only while `ConfirmedAt` is zero; `ConfirmedAt` set once; `Evidence = operator` only with `ConfirmedBy` set; `TerminationConfirmed` may be set on a `ready` row only together with `Lost.ConfirmedAt`; ready→terminating keeps Task 4's rule (`Removal.DrainedAt` set, whatever the Reason). `ManagedWork` loads `state='ready' AND json_extract(launch,'$.lost') IS NOT NULL AND (json_extract(launch,'$.lost.evidence') IS NOT 'not_found' OR json_extract(launch,'$.lost.confirmed_at') IS NOT NULL)`, whatever the Removal.
  - Operator door (decision D1, settled by Paul's rule 18): `POST /api/cli/system/managed-fleets/confirm-gone`, strict body `{"fleet","label"}`, handler `(*Server).handleAPISystemManagedConfirmGone`, gated by `managedOperator`; refuses on host-claim (409, existing managed host-claim body); a box not `ready` with `Lost.Evidence == not_found` and no `ConfirmedAt` ⇒ 409 C47. Fresh evidence (Fable F6), before taking `lockFleet` (provider calls stay outside the lock): one exact `Lookup(b.Region, b.CloudID)` and one `managedHeartbeat` GET. Refuse 409 C47 unless the Lookup is `os.ErrNotExist`, or `terminated` with matching identity tags, and no heartbeat is newer than `Lost.Since`; a Lookup error ⇒ 503 C54. Then under the lock reload the row and require the same `Lost.Since`, evidence `not_found` and no `ConfirmedAt` (else C47), then `confirmManagedGoneHeld(..., operatorAddress)`, `auditSystem(addr, "managed-confirm-gone", ...)` (O13), 200 C48. CLI `carlos system managed-fleets confirm-gone <fleet> <label>` in root `system_managedfleets.go`; usage C46; flag and argument errors reuse the existing `--console` text and `systemManagedUsage`; cli.md C52; parity row `system-managed-fleets-confirm-gone`.
  - Show: `managedBoxNote` adds C34 (no evidence yet), C35 running, C36 stopped, C38 not_found, C37 confirmed by `console`, C39 confirmed by an operator (members never see the operator's address), C55 for a confirmed box with `Lost.NoBox > 0`; `shutting_down`, `lookup_failed`, `identity_mismatch` show C34. A confirmed box with a member or fleet Removal shows the lost note, not C23-C26 or C63.

**Census/review:** termination evidence (Fable); new operator door (refusal-door census, claim-routes line); record writes from the move step (record-write inventory); quota count change. Copy C34-C39, C46-C48, C51, C52, C54, C55.

- [ ] **Step 1: Write the failing tests.**

```text
TestManagedLostSuspicion: managed 3-box fleet, box-2 last heartbeat 21 min ago, listing
  complete => Lost stamped, worker woken; 19 min => nothing; listing incomplete =>
  nothing; one-box managed fleet silent 21 min => nothing (no listing read); BYO fleet =>
  nothing; box with an active Removal => nothing; box whose member removal stopped
  no_report (registry draining) silent 21 min => Lost stamped; fresh heartbeat after the
  stamp => Lost cleared; confirmed Lost never cleared; HostClaim => relabel off
  (unchanged).
TestManagedLostRemovalPrecedence: Lost evidence running, NextCleanupAt now+30m; boxes
  remove => the next worker pass runs the removal step, no Lookup.
TestManagedLostFirstLookupPrompt: suspicion at T => exactly one Lookup at the first worker
  pass after T (<= T+1m), well inside the hour AWS keeps terminated instances visible.
TestManagedLostEvidence (table on the exact Lookup): terminated with matching tags =>
  confirmed by console, quota no longer counted, records moved, then token revoked,
  ready.json deleted, registry row detached, state terminated, Terminate calls 0;
  shutting-down then terminated 2 min later => confirmed; running and stopped => evidence
  set, zero Terminate, next lookup +30m, box stays ready, one heartbeat GET each, a
  heartbeat newer than Lost.Since clears Lost (one-box fleet too); NotFound (no attempt
  recorded) => not_found, quota still counted, 0 further Lookups over 24 h of passes, show
  C38; throttle error => lookup_failed with +2, +5, +10, then hourly; tags differ =>
  identity_mismatch, held. Stopped member removal (Stopped no_report, DrainStart d):
  observed terminated => confirmed with Removal{member, By, DrainStart d} kept and
  Stopped cleared, then detached; NotFound then operator confirm => the same.
TestManagedLostOneSurvivor (two-box fleet, sweep first): box-2 killed at T with records
  labelled box-2; sweep at T+5m stamps Lost, Lookup at T+6m confirms (before any 20-minute
  relabel); the move step relabels every box-2 record to box-1 (reason lost) before the
  terminating CAS; then detach; relabel pass afterwards writes nothing. Restart after the
  record writes and before the CAS => the fresh server's step writes nothing, CASes,
  detaches. One SetRecordFleetBox injected to fail => box stays ready and confirmed, not
  detached, MoveChecks 1, retry at +1m moves it and detaches. One-box fleet whose last
  box dies with a labelled record => no destination: NoBox 1, show C55, quota not
  counted, not detached; boxes add --boxes 1 at the account limit succeeds; once box-3
  reports fresh the record moves to box-3 and box-2 detaches.
TestManagedLostOperatorConfirm: non-operator (member, ops-account member) => 404; host-claim
  => 409; box not in not_found => 409 C47, nothing changed; fresh Lookup now running =>
  409 C47; fresh Lookup terminated with other tags => 409 C47; heartbeat newer than
  Lost.Since => 409 C47; Lookup throttled => 503 C54; in each refusal nothing changed;
  fresh Lookup NotFound or terminated with matching tags and no newer heartbeat => 200
  C48, audit names the operator, Lost.ConfirmedBy = operator address, records move, then
  cleanup runs with zero Terminate; show to a member says C39 without the address.
  Unknown body field => 400.
TestManagedLostSuspicionBudget: one-box managed fleet, 12 relabel passes in an hour => 0
  heartbeat listings, 0 provider calls; three-box fleet => the same listing count as main
  today; healthy ready boxes => 0 Lookups.
TestManagedLostFromSweep: one-box fleet, sweep sees box-1's exact cloud ID terminated =>
  Lost stamped, next worker pass Lookup sees terminated => confirmed by console; sweep
  finding on a box with an active Removal or an existing Lost => no change; on a box
  whose removal stopped => Lost stamped.
TestManagedLostBudget: running silent box over 24 h => <= 49 Lookups and <= 49 heartbeat
  GETs; not_found => 1 Lookup.
TestManagedLostMoveBudget: confirmed box with one record that has no destination over 24 h
  => view reads at +0, +1, +2, +5, +10 min then hourly (<= 29), 0 provider calls; after
  the record moves => 0.
CLI/parity/docs: TestSystemManagedFleetsConfirmGoneCLI (root), TestParity*, docsite heading.
```

- [ ] **Step 2: Run them; expect FAIL.**

`GOFLAGS=-buildvcs=false go test ./internal/console -run 'TestManagedLost|TestFleetRelabel|TestParity' -count=1`; `GOFLAGS=-buildvcs=false go test . -run TestSystemManagedFleetsConfirmGoneCLI -count=1`.

- [ ] **Step 3: Implement the view flag, suspicion, the evidence step, confirmation, the move step, the quota count, the operator door with its fresh evidence, CLI, show notes, docs C51/C52 and parity; `make parity-doc`.**

- [ ] **Step 4: Repeat Step 2 to PASS; commit.**

Mutation checks (≤8): treat NotFound as gone; stamp from an incomplete listing; confirm on `running`; confirm on a different cloud ID; detach before the records move; confirm-gone on the stored `not_found` without the fresh Lookup; replace a stopped member Removal with a lost one; skip the drain stamp (present false).
Commit subject: `managed: confirm lost boxes on exact-ID evidence or by an operator`.

### Task 8: Report-only orphan sweep (console track, Astra)

**Files:**
- Create: `internal/console/managedsweep.go`, `managedsweep_test.go`.
- Modify: `internal/console/claim_workers.go` (map at :7-36), `cmd/console/main.go` (one `go srv.RunClaimWorker(context.Background(), "ManagedOrphanSweep")` beside `"ManagedFleets"`), `managedbudget_test.go` (`TestManaged2B1Budget` source scan 2b2:335-372, `managedNoInventoryPolling` :322).

**Interfaces:**
- Consumes: `compute.Provisioner.ListDeployment(ctx, region, deployment)` (adapter: one tag-filtered paged describe, skips instances missing any identity tag); `s.cfg.ManagedCompute`, `s.cfg.ManagedDeployment`; the managed config snapshot's `Regions`; `lifetimesWorker(ctx, every, fn)` (lifetimes_cutover.go:452); `jobFailed`, `jobNoteOn`.
- Produces (**new**): `type managedSweepFinding struct { Kind, Region, CloudID, State, Fleet, Label, Op string }` with Kind ∈ `untracked`, `cloud_id_differs`, `terminated_but_live`, `live_but_terminated`, `live_but_missing`; `type managedSweepReport struct { Regions, Machines int; Findings []managedSweepFinding }`; `func (s *Server) RunManagedOrphanSweep(ctx context.Context, now time.Time) (managedSweepReport, error)`; `func (s *Server) StartManagedOrphanSweep(ctx context.Context)` (hourly; off with a log line on host-claim or when `ManagedCompute` is nil); claim worker `"ManagedOrphanSweep"`.

Regions = the configured regions ∪ regions of non-terminated `managed_boxes` rows, one `ListDeployment` each. Compare with every `managed_boxes` row: identity with no row ⇒ `untracked` (O07); row with a different `CloudID` ⇒ `cloud_id_differs` (O08); row `terminated`, machine not `terminated` ⇒ `terminated_but_live` (O09); live row, machine `terminated` ⇒ `live_but_terminated` (O10), and for a `ready` row with no Lost and no Removal or a stopped one (Fable F1) the sweep calls Task 7's `noteManagedLostFromSweep` (suspicion only; Task 7's exact-ID Lookup confirms). A live row whose cloud ID is absent from a complete listing ⇒ `live_but_missing` (O10, same wording with state `missing`) and the same suspicion call: AWS keeps terminated instances listed only about an hour, so a box killed between sweeps reaches Task 7 as `not_found` and waits for the operator (D1) instead of staying ready forever. A region whose listing fails ⇒ O11, `jobFailed`, and that region reports no findings. Job note O12. Never calls Launch, Terminate, Lookup or Find; its only SQL effect is the Task 7 suspicion stamp.

**Census/review:** new claim worker (claim entry list). No door, no member copy. Operator text O07-O12.

- [ ] **Step 1: Write the failing tests.**

```text
TestManagedOrphanSweep (compute.Fake with planted instances): one finding per kind with
  the exact log line; clean deployment => zero findings and note "managed orphan sweep:
  1 regions, 3 machines, 0 findings"; listing error in one of two regions => jobFailed,
  other region still reported; Calls() has only ListDeployment; SQL rows unchanged except Lost stamps on
  live_but_terminated / live_but_missing ready rows; a ready row missing from the listing =>
  live_but_missing + Lost stamped; a failed region stamps nothing.
TestManagedOrphanSweepOff: HostClaim => no call, log line; ManagedCompute nil => no call.
TestManagedOrphanSweepBudget: driven by a fake clock over 3 hours with 2 regions => exactly
  6 ListDeployment calls.
TestManaged2B1Budget (amended): ListDeployment allowed only in managedsweep.go inside
  RunManagedOrphanSweep; any other console call site still fails; ConsoleOutput rule unchanged.
```

- [ ] **Step 2: Run them; expect FAIL.** `GOFLAGS=-buildvcs=false go test ./internal/console -run 'TestManagedOrphanSweep|TestManaged2B1Budget|TestManagedIdleBudget' -count=1`

- [ ] **Step 3: Implement the sweep, register the worker, add the `main.go` line, amend the budget scan.**

- [ ] **Step 4: Repeat Step 2 to PASS; commit.**

Commit subject: `managed: hourly report-only orphan sweep per region`.

### Task 9: Root apply ignores a stray group marker on managed boxes (console track, Astra + Fable: root)

**Files:**
- Create: `internal/host/rootmanaged.go`, `rootmanaged_test.go`, `rootmanaged_rootrunner_linux_test.go`.
- Modify: `internal/host/group_maintenance.go` (`groupMarkerPresent` 2b2:73-79).

**Interfaces:**
- Consumes: `managedboot.LoadIdentity(root string) (Identity, bool, error)` (2b2 identity.go:87-91: no-follow, root-owned, not group/other-writable from `/` down to `/etc/carlos/managed-box.json`); `agentManaged()` and `armedAgentStartup` (2b2 managedstartup.go:30-36); `liveEtc`.
- Produces (**new**): `var loadRootManagedIdentity = func() (managedboot.Identity, bool, error) { return managedboot.LoadIdentity("/") }` (production expects UID 0, fixed; Astra r1 #9); `func rootManagedBox() bool`: once per process (`sync.Once`), true only when `loadRootManagedIdentity()` returns present with a nil error; `func resetRootManagedBoxForTest()`. Unit tests replace the loader with `managedboot.LoadIdentityAs(fakeRoot, managedboot.RootOwner{UID: os.Getuid()})` (2b2 identity.go:93-96, test-only) so a fake root the test user owns passes the walk; the root-runner witness keeps `managedboot.LoadIdentity(fakeRoot)` with UID 0. `groupMarkerPresent(etc)` returns false for the live `/etc` when `agentManaged()`, or when no agent decision exists (`armedAgentStartup.Load() == nil`, a root process) and `rootManagedBox()`.
- Callers (Fable F10): the one condition changes all 17 `groupMarkerPresent` call sites at once: `bootstrap.go:397`, `group_maintenance.go:81,195,237,358,371`, `systemapply.go:320,358,847,1445,1502,1687,1851,2067,2144`, `systemleg.go:81` (live `/etc`), `systemunits.go:84` (2b2 lines). The census claim lists each.

Decision: an identity file that is present but fails the ownership or decode checks does **not** relax the check (the marker keeps requiring an operator permit). Ignoring the marker is a relaxation, so it needs positive evidence; the agent already refuses workloads on such a box. (Recon §C5 recommended treating it as managed; this plan chooses the stricter side. Fable confirms or reverses.)

**Census/review:** root-binary unit changed (`groupMarkerPresent`), new root read of `/etc/carlos/managed-box.json` through `LoadIdentity`'s ownership walk (the service UID cannot create, replace or link it: `/etc/carlos` is root-owned and the walk refuses anything else). Root-runner: re-run the three R1 witnesses at the reviewed tip because `internal/host` changes.

- [ ] **Step 1: Write the failing tests.**

```text
TestRootManagedBoxDecision (fake root through LoadIdentityAs with the test UID): valid
  identity => true; absent => false; group-writable /etc/carlos => false; symlinked
  managed-box.json => false; malformed JSON => false; computed once (second call after
  deleting the file still true).
TestRootApplyManagedIgnoresGroupMarker: through systemApplier.runLocked on a fake root:
  valid identity + stray live marker => requireGroupMaintenance("check") passes, no permit
  read, and group-automatic unit handling is off (the systemapply.go:1502 path installs
  no group unit); BYO (no identity) + marker => group_maintenance_required exactly as
  today; invalid identity + marker => group_maintenance_required; a staging tree (etc !=
  liveEtc) with identity => marker still honoured; inside an agent process the agent's
  decision governs.
TestRootManagedBoxOwnershipRootRunner (//go:build linux && rootrunner, FAIL not skip):
  production LoadIdentity on a root-owned fake root => true; one component chowned to a
  non-root UID => false; the identity file hard-linked => false.
```

- [ ] **Step 2: Run them; expect FAIL.** `TMPDIR=<owned-short-dir> GOFLAGS=-buildvcs=false go test ./internal/host -run 'TestRootManagedBoxDecision|TestRootApplyManagedIgnoresGroupMarker|TestGroupMaintenance|TestManagedStartup' -count=1` (the root-runner witness runs at the reviewed tip with the R1 witnesses).

- [ ] **Step 3: Implement `rootmanaged.go` and the one-line condition in `groupMarkerPresent`.**

- [ ] **Step 4: Repeat Step 2 to PASS; commit.**

Mutation checks (≤4): skip the ownership check (use a plain stat); relax on a present-but-bad identity; apply to staging trees; production loader uses `LoadIdentityAs` with the caller's UID.
Commit subject: `host: root apply ignores the group marker on managed boxes`.

### Task 10: IAM for the first target: managed policies and a separate boundary (console track, Astra + Fable: IAM)

**Files:**
- Modify: `infra/modules/region-host/managed_fleets.tf` (`managed_console_statements` :63-231, `host_inline_policies` and the inline grant :282-312), `main.tf` (`aws_iam_policy.store_user_boundary` 2b2:722-738), `variables.tf`, `outputs.tf` (`managed_fleet_user_boundary_arn` :81); `tests/managed_fleets/managed_fleets.tftest.hcl`, `group_refusal.tftest.hcl`; `tests/fixed_state_unchanged.tftest.hcl` if it names the boundary; `internal/awsmanaged/testdata/managed-console-policy.json` (boundary ARN only), `internal/awsmanaged/infra_policy_test.go`.

**Interfaces:**
- Consumes: 2b-1 module variables `managed_fleets_enabled`, `managed_fleets_deployment`, `managed_fleets_regions`, `managed_fleet_bucket_prefix`, `managed_fleet_user_path`; the console's `CARLOS_MANAGED_FLEET_BOUNDARY` and the drift check in `awsmanaged/credentials.go:115-117` (a fleet user's boundary must equal the configured ARN).
- Produces (**new**):
  - (a) `aws_iam_policy.host_managed_fleets_compute` (name `${var.iam_name}-managed-fleets-compute`: Sids `ReadManagedRegions` through `ManagedBoxesOnly`) and `aws_iam_policy.host_managed_fleets_storage` (name `${var.iam_name}-managed-fleets-storage`: `FleetBuckets`, `NeverConfigureDeploymentBuckets`, `CreateBoundedFleetUsers`, `ManageFleetUsers`), each with an `aws_iam_role_policy_attachment` to `aws_iam_role.host`, count on `managed_fleets_enabled`; a precondition on each that `length(policy) <= 6144` with an error naming the regions/subnets/security groups to trim. Every ARN the two documents name is built from names, not from resource attributes (Fable F5): `local.managed_fleet_boundary_arn = "arn:${data.aws_partition.current.partition}:iam::${data.aws_caller_identity.current.account_id}:policy/${var.iam_name}-managed-fleet-boundary"` (both data sources exist: group.tf:1, main.tf:683), likewise the legacy store boundary ARN, so both lengths are known and the precondition fails the plan, never the middle of an apply.
  - (a') Inline grant transition (Fable F5): `aws_iam_role_policy.host_managed_fleets` keeps its address and its inline-total precondition, with `count = var.managed_fleets_enabled && var.managed_fleets_inline_grant ? 1 : 0`. Variable `managed_fleets_inline_grant` (bool, default false). A deployment that already holds the inline grant (dev) applies first with it true: the attached policies are created beside the inline one, so the role is never without a grant; a second apply with it false then destroys only the inline policy, after both attachments exist. A fresh enable (the first target, whose inline total cannot hold the grant at all) leaves it false, so the inline policy is never created. The next release deletes the variable and the resource.
  - (b) `aws_iam_policy.managed_fleet_user_boundary`, name `${var.iam_name}-managed-fleet-boundary`, count on `managed_fleets_enabled`, statements `managed_boundary_statements`; `store_user_boundary` returns to `count = var.store_bucket_prefix != "" || var.managed_fleets_legacy_boundary ? 1 : 0` and carries the managed statements only while `managed_fleets_legacy_boundary` is true. `CreateBoundedFleetUsers` (`iam:CreateUser`, `iam:PutUserPolicy`) conditions on the new ARN only when the legacy variable is false, and on `StringEquals` `[new ARN, legacy ARN]` while it is true (Fable F4: `EnsureUser` calls `CreateUser` with the configured boundary every time and repairs with `PutUserPolicy`, 2b2 awsmanaged/credentials.go:63-68, so the existing users must stay reachable under the old ARN during the transition). Output `managed_fleet_user_boundary_arn` names the new policy.
  - Variable `managed_fleets_legacy_boundary` (bool, default false): transition only, for a deployment whose existing fleet users were created under `-store-boundary` (dev's standing `drill-2b` after the 2b-2 drill). While true the old boundary keeps the managed statements so those users keep working until an operator moves each user's boundary (Task 12 card step) and switches `CARLOS_MANAGED_FLEET_BOUNDARY`. A fresh deployment never sets it.

Rule 20 (Paul, 2026-11-25): the inline-to-managed grant ships as a small follow-up branch right after 2b-2 merges. The executor checks main before starting Task 10: if that follow-up has landed, (a) and (a') shrink to verifying it (the attached policies, their names and length preconditions, and the inline transition, against the tests below) and only (b), the separate boundary name with its legacy transition, is built here; the controller amends this task to match rather than the executor adapting it silently.

**Census/review:** IAM (Fable). No Go production code; fixtures only. Shipping is a release tag plus a deployment repo bump; applying is a live change for Paul (dev on the Task 12 card; the target with its owner).

- [ ] **Step 1: Write the failing tofu and Go assertions.**

```text
off_by_default / off_with_module_defaults: no managed policies, attachments or managed
  boundary; store boundary absent.
store_only_unchanged: store boundary name, description and document byte-identical to today.
managed_only: two managed policies named ...-managed-fleets-compute / -storage, attached to
  the host role; their Statement lists concatenated equal managed-console-policy.json;
  each length <= 6144; aws_iam_policy.managed_fleet_user_boundary named
  "carlos-test-host-managed-fleet-boundary" with managed-boundary-policy.json; store
  boundary absent; CreateBoundedFleetUsers condition names the managed boundary ARN;
  output managed_fleet_user_boundary_arn is that ARN and equals local.managed_fleet_boundary_arn;
  no aws_iam_role_policy for the grant (inline_grant false).
managed_and_store: two boundaries with distinct names; the store boundary has store
  statements only.
legacy_transition: managed_fleets_legacy_boundary = true, store prefix empty => store
  boundary exists under its old name with the managed statements; managed boundary exists
  too; CreateBoundedFleetUsers' iam:PermissionsBoundary condition is exactly [new ARN,
  legacy ARN]; with the variable false it is the new ARN alone.
inline_transition: managed_fleets_inline_grant = true => the inline policy (same address
  and name as today) and both attached policies with their attachments are all planned;
  false => no inline policy.
oversize: enough regions/subnets/groups to push one rendered policy past 6144 => plan fails
  with the precondition's message (expect_failures), in a command = plan run (the lengths
  are known at plan).
TestManagedFleetRenderedPolicyIsolation (Go): unchanged meaning over the updated fixture;
  and neither half grants iam:CreatePolicyVersion, iam:SetDefaultPolicyVersion,
  iam:Attach*, iam:Put*PermissionsBoundary, iam:PutRolePolicy or iam:PassRole (Fable F11).
```

- [ ] **Step 2: Run them; expect FAIL.**

`cd infra/modules/region-host && tofu init -backend=false -test-directory=tests/managed_fleets && tofu test -test-directory=tests/managed_fleets`; `GOFLAGS=-buildvcs=false go test ./internal/awsmanaged -run 'TestManagedFleetRenderedPolicyIsolation|TestManagedFleet' -count=1`. Remove the local `.terraform` afterwards.

- [ ] **Step 3: Split the grant into the two managed policies with attachments; build the ARNs from names; gate the inline policy on the inline-grant variable; add the managed boundary, the legacy variable with its two-ARN condition and the output change; update fixtures.**

- [ ] **Step 4: Repeat Step 2 to PASS; also run `tofu test` in `tests/` for the fixed-mode and group suites that name the role or boundary; commit.**

Commit subject: `infra: managed fleet grant as attached policies, own user boundary`.

### Task 11: Integrated acceptance and the branch gate (both tracks, Astra)

**Files:**
- Modify: `internal/host/managed2c_fleet_linux_test.go` (Task 2 world).
- Create (scratch only, owned): the census CLAIMS file; `docs/superpowers/notes/census-proposal-managed-fleets-2c.md` and the overlay written by `make census-propose`.

**Interfaces:**
- Consumes: Tasks 1-10.
- Produces: integrated tests; the branch's one census proposal; the copy inventory check.

**Census/review:** the consolidated proposal covers registry/edge units, the hub's hold door and the box's hold branch, the root hold door with its write and read units (including root's coverage check, `daemon-reload` and `held_active` systemd read), the two-condition drop-in, `managedGate` and the heartbeat field (Task 1), the two member doors and the operator door (Tasks 5-7), the placement writes and the gate column (Task 6), the move step's record writes (Task 7), the claim worker (Task 8), the root unit and its 17 call sites (Task 9), the managed-blob record fields (Tasks 3, 4, 7).

- [ ] **Step 1: Write the integrated tests.**

```text
TestManaged2CRemoveAndReAdd: --boxes 3 ready; shop placed with its instance on box-3;
  boxes remove shop box-3 => record relabelled to box-1/box-2, one hold sent and
  committed by box-3's root; with w.unitStuck[box-3] its unit still runs after its row
  is gone => heartbeats carry the hold id with held_active 1 and zero routes, box-3
  stays removing; the unit exits => the next heartbeat carries the hold id with
  held_active 0 and zero routes, terminating, Terminate once with box-3's identity, confirmed, ready.json gone,
  registry detached, quota back; shop serves throughout from a surviving box. fleets remove
  with shop placed => C27; shop deleted; fleets remove => box-1, box-2 terminated; fleet,
  bucket, key object kept; boxes add --boxes 1 => box-4 boots on the same bucket, 0 key
  PUTs, registry fingerprint unchanged, ready (addendum P2, no box running).
TestManaged2CLostBox: 3 ready; box-2's instance set terminated in compute.Fake and its
  heartbeats stop; relabel pass at +21 min stamps Lost; next worker pass Lookup =>
  confirmed; the move step moves box-2's records before detach; show prints C37; quota back.
TestManaged2CLostOneSurvivor: 2 ready, shop's instance labelled box-2; box-2 terminated in
  compute.Fake; the sweep runs first (+5 min) => Lost, Lookup confirms, shop's record
  moves to box-1 and box-1 serves it; box-2 detached; a console restart between the move
  and the terminating CAS changes nothing but the order of log lines.
TestManaged2CConsoleRestartMidRemove: a fresh console on the same DB during the wait (before
  and after the hold commits), after the terminating CAS and after Terminate => removal
  completes; one HoldID throughout, hold sends 1 in total once committed (the commit
  survives the restart); Terminate calls <= 2, same ID.
TestManaged2CLateRequestRefused (rule 21; Astra r3 P1s 1-3): --boxes 2 ready, shop on
  box-2; the world hub's reload fails from the moment box-2 drains, so it keeps its old
  held set and routes; boxes remove shop box-2 => the record moves to box-1, the hold
  commits on box-2; then an unlabelled request through the stale hub, a request held on
  an old bound proxy and released after the commit, and a replica-routed request all
  land on box-2 => each gets the existing start-failure answer and box-2 starts nothing
  (its start path's call count unchanged); box-2's next heartbeat carries the hold id
  with held_active 0 and zero routes => Terminate once with box-2's identity.
TestManaged2CHoldUnconfirmed (rule 21): --boxes 2 ready; box-2 answers the hold path 404
  (w.noHoldBranch, an older release) => hold sends once a minute, at the cap Stopped
  hold_unconfirmed, show C63, zero Find/Terminate, box-2 still active and draining. The
  branch restored, re-run => the same HoldID commits, next zero heartbeat carrying it =>
  Terminate once.
TestManaged2CFleetDataPolicyUnchanged: fleet-data-policy.json still has no
  s3:DeleteObjectVersion (2b-1 carry C5).
```

- [ ] **Step 2: Run them to PASS.** `TMPDIR=<owned-short-dir> GOFLAGS=-buildvcs=false go test ./internal/host -run 'TestManaged2B2|TestManaged2C' -count=1`; `GOFLAGS=-buildvcs=false go test ./internal/awsmanaged -run TestManaged2CFleetDataPolicyUnchanged -count=1`.

- [ ] **Step 3: Final local gate, once.**

`TMPDIR=<owned-short-dir> GOFLAGS=-buildvcs=false go test -race ./internal/registry ./internal/edge ./internal/managedboot ./internal/instancectl ./internal/host ./internal/compute ./internal/awsmanaged ./internal/console ./cmd/console . -run 'TestRegistryFleetChannelsHeld|TestFleetChannelFor|TestEdgeReloadHeldChannels|TestTunnelHubAuthHeldAtomic|TestFleetRoute|TestHoldRecord|TestCommitHold|TestAdmissionDropInHeld|TestFleetHoldDoor|TestStatusTickManagedHold|TestFleetProbe|TestManaged|TestLaunchRejectionReason|TestAWSManaged|TestDrainBoxHeldUnchanged|TestFleetDrain|TestFleetShow|TestFleetsBoxesRemoveCLI|TestFleetsRemoveCLI|TestPlacementWritesCarryGate|TestPlace|TestBackfillAppPlacements|TestSystemManagedFleetsConfirmGoneCLI|TestRootManagedBox|TestRootApplyManagedIgnoresGroupMarker|TestFleetSecretsKey|TestParity' -count=1`.
`GOFLAGS=-buildvcs=false go build -o <owned-disk-scratch>/carlos .` and `./cmd/console`; targeted `go vet`; gofmt on touched files; the Task 10 `tofu test` once more. Full suites and cross-builds run on amadan CI. Known noise (2b-2 ledger): `TestPlan14ActivationNamedUnitPreflight`, `TestClaimReviewControlEntryKeepsServiceLifetime` fail on main locally; GOOS=darwin vet fails on `internal/host/haingress_alias_test.go:134`.

- [ ] **Step 4: Copy check.** List every member-facing string the branch adds (grep for the C-ids' text in code, CLI help and docs) and confirm each matches its table entry byte for byte; report any mismatch to the controller instead of editing the table.

- [ ] **Step 5: Census proposal (one per branch).** `make census-card`; write the CLAIMS file in owned scratch; `make census-propose NAME=managed-fleets-2c CLAIMS=<file>`; commit the overlay and card.

- [ ] **Step 6: Commit.** Commit subject: `test: managed fleet removal, loss and restart acceptance`.

### Task 12: Second dev drill card and the operator runbook stub (docs; card approved by Paul)

**Files:**
- Create: `docs/superpowers/notes/managed-fleets-2c-drill-card.md`; `docs/managed-fleets-runbook.md` (beside `docs/region-ha-runbook.md`).
- After approval only: `docs/superpowers/notes/managed-fleets-2c-drill-log.md`.

**Interfaces:**
- Consumes: a release containing 2b-1, 2b-2 and this branch; the standing `drill-2b` fleet on the dev console (rule 15); Task 10's module variables.
- Produces: an approval card with every value filled from read-only preflight; the runbook stub; after approval, one executed drill and its log.

**Census/review:** no code. One Astra read of the card for completeness before it goes to Paul; the runbook's prose is operator text O14.

- [ ] **Step 1: Read-only preflight (allowed before approval, profile `kass`, nothing that creates, modifies or deletes):** the standing `drill-2b` fleet's box rows and instance (`carlos fleets show drill-2b`; `aws ec2 describe-instances` by tag), the AMI/subnet/SG describes the card names, `tofu plan` in platform-infrastructure dev with the release ref and Task 10's variables (attach the inspected output), the dev console's `CARLOS_HOST_CLAIM` setting and its current `system/managed-fleets.json` (`carlos system managed-fleets show`).

- [ ] **Step 2: Write the card.**

| Item | Value on the card |
|---|---|
| Account / profile | dev deployment account, profile `kass` named on every command |
| Fleet | standing `drill-2b` (one ready box from the 2b-2 drill), ops-owned dev account |
| Config | `ceiling: 3`, `account_limit: 3` for the drill window; back to `1` after |
| IAM step (Task 10) | before the first apply set `managed_fleets_legacy_boundary = true` and `managed_fleets_inline_grant = true` in the dev deployment; check `carlos fleets show drill-2b` shows no open operation, then apply (inline and attached grants coexist); apply again with `managed_fleets_inline_grant = false` (inline removed only now); with no op open, move the drill fleet user's boundary to the new ARN (`aws iam put-user-permissions-boundary`, operator credentials), switch `CARLOS_MANAGED_FLEET_BOUNDARY`, restart the console, apply with the legacy variable false; inspected plan attached for each apply. The first target is a fresh enable: both variables stay false there |
| Release / roll | dev boxes then dev console onto the release; stable pointer names it |
| Cost cap / TTL | ≤ US$5 above the standing fleet's ~US$0.40/day; window ≤ 4 h attended |
| Isolation | every other fleet untouched; no shared SG, role or bucket |

- [ ] **Step 3: Write the verification list.**

```text
V1  carlos fleets boxes add --boxes 2 drill-2b => box-2, box-3 ready; key step on each:
    1 GET, 0 PUT; registry fingerprint unchanged; six checks pass on all three.
V2  While box-3 joins, an unlabelled static route of the sample app is served by a ready
    box only (edge log channel names), never box-3.
V3  carlos fleets boxes remove drill-2b box-3 with a sample instance on it => instance moves,
    show walks C19 -> C20 -> C21 -> C22; box-3's instance-control log has O20 and the
    console log has O18 (hold committed) before O03; the heartbeat the console drained on
    carries the hold id with managed_held_active 0; terminated observed within 15 min of
    the drain.
V4  Console restart (systemctl restart console.service on the dev console) during V3's wait
    => removal resumes and completes; one TerminateInstances call for box-3's ID in
    CloudTrail.
V5  AWS-side terminate of box-2 (identity-tag check, then aws ec2 terminate-instances
    --profile kass) => within 25 min show C37, its instances moved, quota back.
V6  Orphan sweep pass => log line O12 with 0 findings (box-2 and box-3 rows terminated,
    their machines terminated); no Terminate from the sweep.
V7  Request counts for the window match the Request budget table.
V8  Second remove of box-3 => C08; show on drill-2b prints box-1 ready.
```

- [ ] **Step 4: Write the after-drill state and later cleanup.** After the drill the fleet stands with box-1 only; config back to `ceiling: 1`. Full cleanup (fleet removal through `carlos fleets remove drill-2b`, then bucket, IAM user and SG by hand) stays a later, separately approved card (rule 15).

- [ ] **Step 5: Write the runbook stub** `docs/managed-fleets-runbook.md` with four short sections (O14): a machine terminated in the cloud account (what show says, when the console notices, nothing to do if it saw `terminated`); a lost box whose machine cannot be found (check the account for the exact ID, then `carlos system managed-fleets confirm-gone <fleet> <label>`; never confirm a running machine); a removal that stopped at 15 minutes (read the reason; `instances_running`: an instance, a replica assignment, or a workload unit with no route (a `carlos run`, a demo build) still ran on the box: root counts systemd's units, not just routes; `hold_unconfirmed`: check that the box runs a release with the hold door, that its channel is on the hub at the console's tunnel host, and the box's instance-control log for O21 (a refused hold, for example a drop-in missing or not yet current, or a failed `daemon-reload`); the box may already be held, which is safe; then re-run); orphan sweep findings (each kind, what to check, the sweep never acts).

- [ ] **Step 6: Hand the card to the controller for Paul; stop.** No mutating step runs before Paul's explicit approval. After approval, run the IAM step, V1-V8, log every command and result in the drill log, remove local scratch.
Commit subject (card and runbook only): `docs: managed fleets 2c drill card and operator runbook stub`.

## Landing (controller)

Push `managed-fleets-2c` to amadan.net; describe with `amadan branch describe carlos/platform managed-fleets-2c -body -`; require green `amadan ci status carlos/platform -branch managed-fleets-2c` at the full tip, the per-task Astra rounds and Fable reviews closed, the branch review closed, #280 census approval, copy matching the approved table, and the root-runner `--- PASS:` lines recorded.
Merge only on Paul's go with `amadan branch merge carlos/platform managed-fleets-2c -squash -expect <full-tip> -message <subject-and-body>`; check the subject length and blank-line body first. The drill follows the release and Paul's card approval, not the merge.

## Deferred until after switch-on (rule 14)

- 30-day last-box bucket retention timer, `carlos fleets show` naming the deletion date, revival by add within the window, version and delete-marker reaping; deletion of the fleet record, bucket and IAM user (Task 6 keeps all three).
- Auto-terminating orphan sweep with a 24-hour grace (Task 8 only reports).
- Fleet secrets-key replacement and recovery for managed fleets (rule 10 stays), including the B1 dead end pinned by `TestManaged2CKeyObjectMissing`; re-credentialing boxes stranded by needs-operator.
- Richer diagnostics beyond the breadcrumb, key-status and launch-reason codes.
- Baked managed AMI instead of boot-time apt.
- `CARLOS_HOST_CLAIM` seam for managed paths (rule 7), sooner only if the target needs it.
- Multiple hubs behind one tunnel hostname and hub-to-hub probe forwarding. The first target needs a reserved tunnel name served by exactly one hub (its read-only preflight found that names under its wildcard edge domain resolve to every regional box); that is operator DNS and console config, not code. Until then a hold sent while the box is connected to another hub gets 503 and the removal may stop `hold_unconfirmed` (Task 4), never terminating; once a hold has committed, which hub the box uses no longer matters (rule 21).
- Phase 3 (carloku billing, paid-month removal), VPC peering.
- Accepted minors carried as follow-ups (recon §7 list: 2a N2; 2b-1 T1-T6 P3s, F-4..F-7; 2b-2 T2/T3/T5/T6 P3s, card P3).

## Self-review

| Spec / decision / inherited requirement | Coverage |
|---|---|
| Rule 14 box side: later boxes read the key | Task 2 `TestManaged2CLaterBox`, Task 11 re-add; no new code (recon §0.1) |
| Rule 14 box side: hub skips joining boxes | Task 1 (Review Focus 1) |
| Rule 14 box side: three-box acceptance (§8.1) | Task 2 `TestManaged2CThreeBoxes`; Task 12 V1 |
| Rule 14 box side: partial failure (§8.3) | Task 3 reasons + summary; Task 2 `TestManaged2CBoxSideFailure` |
| Rule 14 console: box removal, drain, terminate, detach, bucket kept | Tasks 4-5; Task 11; Task 12 V3 |
| Rule 14 console: fleet removal refused while apps placed (§4 Removal) | Task 6 gate in every placement write (Review Focus 5) |
| Rule 14 console: lost-box confirmation (§4 "lost for good") | Task 7 incl. one-survivor moves (Review Focus 4); Task 11; Task 12 V5 |
| Rule 14 console: report-only orphan sweep (§6 one list per region per hour) | Task 8 |
| Rule 14 console: root-apply group-marker P2 | Task 9 |
| Preflight blockers 1-2 | Task 10 |
| Rule 4 NotFound only after an attempt; rule 5 identity | Task 4 cleanup reuse; Task 7 `not_found` holds; Global Constraints |
| D1 operator confirms ambiguity (rule 18) | Task 7 operator door `confirm-gone` with fresh Lookup and heartbeat |
| D2 stop and report at the cap; never terminate while it may run instances (rule 21, superseding rule 17's hub acknowledgement) | Task 1 hold wire, root `CommitHold` and the second drop-in condition, `managedGate`, coverage over `WorkloadUnits` plus named units and root's own `daemon-reload` before the commit, durable hold id, heartbeat hold id and root's systemd `held_active` read before the counts, root witness `TestManagedHoldRootRunner`; Task 4 hold sends, terminate only on a heartbeat with this removal's `HoldID`, `held_active` 0 and zero registry counts, with no record or replica assignment naming the box, `hold_unconfirmed` / `no_report` stops (Review Focus 3); Task 11 `TestManaged2CLateRequestRefused`, `TestManaged2CHoldUnconfirmed` |
| Rule 21 late request gets an error | Task 1 decision (existing start-failure path, C64 only at the root door's 409); Task 11 `TestManaged2CLateRequestRefused` |
| Rule 12 workload gating by systemd | unchanged; Task 1 adds the second condition to the same root-owned drop-in, maintenance units still ungated (`TestAdmissionDropInHeld`, root witness) |
| Rule 19 first target | no plan text changes: the repo carries no deployment names; the target is named on the switch-on card kept outside the repo, and Task 10's "first target" stays generic |
| D3 BYO fleet remove refused | Task 6 C29 |
| Rule 7 host-claim refusal on every new path | Tasks 4, 5, 6, 7, 8 tests |
| Rule 10 owner key door still refuses | untouched; 2b-2 `TestFleetSecretsKeyOwnerDoorManaged` runs in the Task 11 gate |
| Rule 15 standing drill fleet | Task 12 |
| Rule 16 process | Global Constraints; reviewer per task in headings |
| C08 | Global Constraints; Task 4 store rule (publishing never gains a Removal), Task 5 C06 |
| §8.4 another account cannot remove | Tasks 5-6 door tables |
| §8.6 removal with active workloads; fleet keeps serving | Tasks 4, 5, 11 |
| §8.8 docs and copy | C49-C52, parity rows, Task 11 copy check |
| Switch-on ceiling about 5 | operator config, no code |

Type check: `managedRemoval` (Task 4, including Task 7's `MoveChecks`) is consumed by Tasks 5, 6, 7 with the same fields; `managedLost` is Task 7's alone; `compute.LaunchReason`/`LaunchRejection` (Task 3) are produced and consumed in Task 3 only; `drainBoxHeld` and `failManagedBoxWith` (Task 5) have one signature each; `managedBoxNote` is created in Task 3 and extended in Tasks 5 and 7; `fleetShowBox.Note`/`Removal` and `fleetShowOperation.Summary` have matching CLI fields (Tasks 3, 5); `FleetChannelsHeld`/`SetFleetAuth` (Task 1, held values are drain starts) are consumed by Task 2; `HoldRecord`, `SignHold`, `NewHoldID`, `HoldReply`/`ParseHoldReply`, `FleetHoldPath`, `SignFleetHold` and `status.Box.ManagedHold`/`ManagedHeldActive` (Task 1) are consumed by Task 4's `managedHoldSender` and `managedHoldReport`, and `CommitHoldAs`/`RootHoldAs` and the prober's `Hold` by Task 2's world; `managedRemoval.HoldID`/`HoldSentAt`/`HoldSends`/`HoldCommittedAt` and `hold_unconfirmed` are Task 4's, shown by Task 5 (C63) and kept by Task 7's `confirmManagedGoneHeld`; no `managedDrainMargin`, `managedAckSettle`, `HubAckAt` or hub held door remains; `errManagedFleetRemoving` and `SetManagedFleetRemoving` are Task 6's.
Every Review Focus line names a test in its owning task. No function bodies are prescribed beyond the step rules the tests do not settle.
Dependency order: Task 1 before Task 4 (hold wire, hub hold door, heartbeat field) and Task 2 (held test, hold forwarding in the world); Task 4 before 5, 6, 7; Task 5 before 6; Tasks 1-10 before 11; a release before 12.

## Open questions for Paul

1. (Settled by Paul's rule 18, 2026-11-10.) D1 as planned: a box gone from AWS without a console terminate keeps counting until a system operator runs `carlos system managed-fleets confirm-gone`, which re-checks AWS and the heartbeat first (Task 7). Options (b) and (c) are dropped.
2. (Settled by the controller, 2026-11-10.) One-box managed fleets get no new heartbeat listing (no new per-pass S3 polling). The hourly sweep suspects them instead: `live_but_terminated` confirms on the next exact lookup; a box killed between sweeps shows as `live_but_missing`, reads `not_found` and waits for the operator (D1).
3. Task 9 keeps the operator permit when the managed identity file exists but fails its checks (recon recommended relaxing it).
4. (New, round 1.) A confirmed-lost box stops counting toward the ceiling and account limit at confirmation, before it detaches (Task 7). Its machine is proven gone; without this, a fleet whose only box died with labelled records could not add the box its records need when the account is at its limit.
6. (Settled by Paul's rule 21, 2026-11-25: option (a), the box closes admission; it supersedes rule 17's hub acknowledgement, which Astra r3 showed was a snapshot that replica routing bypassed and a hub move voided.) Built now: the console sends a signed hold through the probe path; the box's root commits it as `ConditionPathExists=!/var/lib/carlos-managed-root/held` beside rule 12's admitted condition, so no workload unit starts afterwards (Task 1); the heartbeat carries the committed hold id with root's systemd count of workload units still active or starting and the registry counts, all taken after the commit; the console terminates only on such a heartbeat with this removal's id and both at zero, and stops `hold_unconfirmed` (C63) without terminating when the hold never commits (Task 4). At most one send a minute, ≤15 per removal run, none steady-state.
5. (New, round 1; revised for rule 21.) A removal completes at the first heartbeat after the hold commits that counts zero, usually within one report period (5 minutes plus up to 1 minute of jitter) of the records moving. The 15-minute cap covers the move, the hold and one report; a box whose instances take longer to stop stops with `instances_running`, stays held, and the member re-runs.

## Review history

Round 1 (plan commit `10c471bf`): Astra, "needs round 2", 6 P1 (#1-#6) and 4 P2; Fable on Tasks 4, 5, 7, 9, 10, no P1, F1-F6 P2 and F7-F11 P3. Every finding is folded in:

| Finding | Fixed in |
|---|---|
| Astra #1 one survivor never relabels | Task 7 `stepManagedLostMove` (moves before the terminating CAS), quota at confirmation; tests `TestManagedLostOneSurvivor`, Task 11 `TestManaged2CLostOneSurvivor`; Review Focus 4 |
| Astra #2 / Fable F2 pre-enrolment removal held forever | Task 4 cleanup (hold only when `DrainStart > 0`); Task 5 door tests for launching, booting, ambiguous launch reply |
| Fable F9 two writes for a pre-enrolment removal | Task 5 `failManagedBoxWith` (one CAS); Task 4 store rule |
| Astra #3 placement races fleet removal | Task 6 gate column, clause in every placement UPDATE, `boxes add` refusal, cleanup re-check, C53; Review Focus 5 |
| Astra #4 auth and held published separately | Task 1 `SetFleetAuth`, `firstUnheldOfFleet`, `TestTunnelHubAuthHeldAtomic` |
| Astra #5 / Fable F1 stopped removal has no loss path | Task 7 suspicion on heartbeat age, sweep and relabel stamp stopped removals, `confirmManagedGoneHeld` keeps the Removal; Task 4 store rule (DrainedAt, any Reason); Task 8 |
| Astra #6 CLI wire types | Task 3 `apimode_managedfleets.go` fields, decode-then-print test |
| Astra #7 removal inherits the lost-box delay | Task 4 `beginManagedRemovalHeld` resets `NextCleanupAt`, step precedence; Task 7 precedence test |
| Astra #8 removed boxes read as failure; show does not follow | Task 4 `FinishManagedOp`; Task 5 outcome rule, follow while a removal is active, `TestFleetShowFollowsRemoval`, C62 |
| Astra #9 Task 9 seam | Task 9 loader var, `LoadIdentityAs` in tests, root-runner witness |
| Astra #10 copy contract | C41, C51 corrected; C53-C62 added; existing strings named |
| Fable F3 drained one nanosecond after the drain | first fixed with a 7-minute `managedDrainMargin`; replaced by the hub acknowledgement (Paul rulings 17-19), then by the box's hold (Paul ruling 21, below) |
| Fable F4 legacy users break | Task 10 two-ARN condition while legacy is true; `legacy_transition` asserts it |
| Fable F5 apply can leave no grant | Task 10 ARNs built from names, `managed_fleets_inline_grant` two-apply transition; Task 12 card IAM step |
| Fable F6 confirm-gone on stale `not_found` | Task 7 door: fresh Lookup and heartbeat GET, C47/C54 |
| Fable F7 stale snapshot after the drain | Task 5 reload after `drainBoxHeld`, `TestManagedBoxRemoveFreshlyReady` |
| Fable F8 one-box Lost never cleared | Task 7 heartbeat GET on running/stopped lookups |
| Fable F10 17 call sites | Task 9 caller list, group-unit assertion |
| Fable F11 role cannot edit its policies | Task 10 `TestManagedFleetRenderedPolicyIsolation` |

Round 2 (plan commit `3c2ad288`, Astra only, scoped to the fixes): every round-1 finding closed except Fable F3. P1: the drain margin is a timer, not proof of the hub's applied held set: second round in the drain-safety family, so it goes to Paul (Open question 6); no third round. P2: the fleet-removal gate could stay set after a crash: fixed in Task 6 (gate clear in the last box's terminating transaction, `TestManagedFleetRemoveGateClearAtomic`).

Paul rulings 17-19 (2026-11-10, on plan commit `8a454149`): rule 17 settles Open question 6 as option (a). The 7-minute `managedDrainMargin` is gone; Task 1 adds the hub's held door beside the existing probe door (`HeldRequest`/`HeldAck`, `AnswerFleetHeld`, `serveFleetHeld`: answered only from the applied held set with the same drain start, no published route bound to the box, the channel connected to this hub; query and ack MACs in their own domains); Task 4 records `HubAckAt`, counts only a zero report generated at least `managedAckSettle` (30 s) after it, stops `hub_unconfirmed` (C63) at the cap without terminating, and budgets ≤1 query a minute, ≤15 per run; Task 11 adds `TestManaged2CHubReloadFailsNoTerminate`; Global Constraints, Review Focus 3, Request budget, Open question 5 and the Task 12 card follow. Rule 18 settles D1 as planned (Open question 1, Task 7). Rule 19 names the first target; the plan keeps no deployment names (repo rule), so only "pending Paul" wording changed.

Round 3 (scoped Astra check of `dd22a241`, rulings 17-18): P2 fixed (edge-proof key reads in the budget). **Three P1s remain, all in the drain-safety family, now its third round, so they go to Paul and no further round runs** (stopping rule): (1) the hub ack is a snapshot, not an admission barrier: a request holding an old bound proxy, or already in transport, can reach the box after the ack and the 30-second settle; (2) replica routing (`internal/edge/replicaproxy.go`) picks boxes without the held set, so the ack does not cover replica traffic; (3) a box that reconnects through the same hostname to another hub after the ack is no longer covered by it. Task 4's terminate rule is therefore BLOCKED pending Paul's choice (report of 2026-11-10).

Paul ruling 21 (2026-11-25): box-side admission closure replaces the hub ack; answers round-3 P1s 1-3. Task 1 becomes a root task (Astra + Fable: root): the hold wire (`SignHold`/`VerifyHold`, the ready object's `{payload, sig}` convention and console key), root's `CommitHold`/`RootHold` in the root admission directory, `ConditionPathExists=!` on the held marker in the rule-12 drop-in, the root door and `managedGate` refusal (C64), the hub's forward-only hold door and the box's hold branch on the probe path, the heartbeat's `managed_hold` read before the counts, and the root witness `TestManagedHoldRootRunner`. Task 4 sends the hold (persisted `HoldID`, `HoldSentAt`, `HoldCommittedAt`) and terminates only on a heartbeat carrying it with zero instances; `hub_unconfirmed` becomes `hold_unconfirmed` (C63 text replaced, not yet approved). Removed: the hub held door (`/__carlos/fleet-held`, `HeldRequest`/`HeldAck`, `AnswerFleetHeld`, `fleetBound`, `heldSince`), `HubAckAt`, `HubQueries`, `managedAckSettle`, O17 and their tests and budget rows; the B2 fallback skip and atomic `SetFleetAuth` stay as routing hygiene. Tasks 2, 5, 11, 12, the budget, Global Constraints, Review Focus 3, Self-review and Open questions 5-6 follow; Task 10 notes rule 20's IAM follow-up. New copy C64, operator text O18-O22. The 2b-2 tip moved to `a69f3e8f`; Tasks 1 and 4 cite it.

Scoped check after ruling 21 (5f5e3bf1): Astra 3 P1 + 1 P2, Fable 2 P1 + 2 P2 + P3s, all in how the hold proves quiescence; fixed with the reviewers' own smallest fixes; no further round run, the build's Task 1 and Task 4 reviews (Astra + Fable) re-check them. Where:

| Finding | Fixed in |
|---|---|
| Astra P1-1 / Fable P1-1 zero report counts registry rows, not systemd | Task 1 `managedHeldActive` (root's `list-units` + `list-jobs` over the required set, after reading the hold), `held_active` on GET `/managed-admission`, `Box.ManagedHeldActive`, decision "zero report from systemd", root witness (row-less running unit, activating start, queued job, then 0); Task 4 `managedHoldReport` needs it at 0; Task 2 world count, Task 11 `TestManaged2CRemoveAndReAdd`; budget row (held boxes only); Review Focus 3 |
| Astra P1-2 / Fable P1-2 drop-in gate cannot see a missing drop-in; per-unit `NeedDaemonReload` on templates | Task 1 `AdmissionDropInsCurrent(required)`, `managedHoldRequired` (`WorkloadUnits` plus named units), root's own `daemon-reload` before the commit, `NeedDaemonReload` read dropped; root witness (rewritten-not-reloaded instance refused after the hold; missing drop-in refuses the hold) |
| Astra P1-3 hold id exposed before durable | Task 1 hold lock over commit and read, fsync of existing files and directory before any id, `TestCommitHold` fsync cuts, `TestCommitHoldLocked` |
| Astra P2 send accounting persisted after the send | Task 4 step 3 (attempt CAS before the POST, reply CAS separate), `TestManagedRemovalHoldPersisted` cuts; budget row |
| Fable P2-1 replica assignments outside "records clear" | Task 4 step 2 (`ReplicaAssignment.Boxes`/`Retiring` from the same inventory read), stop maps to `instances_running`; Task 4 tests |
| Fable P2-2 BYO `RootHold` | Task 1 `RootHoldAs` not managed ⇒ `("", false, nil)`; BYO cases in `TestManagedHoldDoor`, `TestCommitHold` |
| Fable P3s | Task 1 dangling-symlink wording, `RootHoldAs` signature, socket trigger-limit note in the late-request decision; `beat.Routes.Resident` confirmed (snapshot.go:839-845, :876) in Task 4 Consumes |

No new member copy; O21's "where" widened. One choice the reviews did not state: a plainly listening gated `.socket` is not counted in `held_active` (it runs no tenant code, and the service it triggers is counted and condition-refused); a socket in any other non-inactive state is.
