# Round 3 findings — #1969

Reviewed `bb9032360be51d07be949372074bdb7c9b78ba10`. References to the design below are to `docs/superpowers/specs/2026-12-14-no-saved-copy-ask-the-owner.md`.

This was a read-only design review. No files changed and no test suites ran.

## P1

### 1. [confirm] §4 — Retrying one confirmation can authorize two empty starts

**Invariant — One owner decision authorizes at most one empty start.**

The confirmation request identifies the host and assignment. The permit gets an ID, but the request has no stable identity and the design specifies no replay rule.

**Evidence** — Design lines 109–124, 137–142. `internal/provision/provision.go:1166–1245`, `internal/activator/activator.go:2352–2359`, `internal/lease/continuity.go:476–482`.

**Failure scenario**

1. The owner confirms. The console writes permit P and loses the reply.
2. A request wakes the instance. The box spends P. The binary creates no database.
3. The owner retries the original confirmation while the refusal heartbeat remains current. The record's assignment is unchanged.
4. The console writes permit Q. After the instance stops, the next wake spends Q.

Both conditional puts succeed. They use different keys. The same failure is possible when the first wake fails after spending P, before any successful wake clears the report.

**Fix** — Give the confirmation a stable request ID, bind it to a particular refusal and record lifetime, and make retries return the original decision. A second grant requires an explicit new confirmation against new evidence. Preserve the replay result beyond replacement of the record field.

**Simple fix** — No. Issuance and consumption need a shared retry contract.

### 2. [confirm] §4 — The assignment can change after the record check and before the spend

**Invariant — The assignment the owner accepted must still authorize the start when the permit is consumed.**

The record really is read under the lease. The lease does not serialize changes to the deployment record.

**Evidence** — `internal/activator/activator.go:3023–3028,3057–3095`, `internal/activator/wakeidentity.go:218–226,264–289,374–380`, `internal/console/fleetrelabel.go:295–316`, `internal/provision/fleetbox.go:52–77`, `internal/provision/provision.go:1087–1110`.

**Failure scenario**

1. A acquires the lease and reads its current permit.
2. Restore starts its bucket reads.
3. A drain changes the record to B and deletes the permit. A has yet to reconcile that change.
4. A spends the permit from its earlier read and starts empty.

The same window exists across maintenance, a region change, retirement and recreation. Comparing fields on the previously read record cannot detect any of them.

There is also a plumbing omission. `routeCurrentUnderLease` discards both values returned by `currentWakeRoute`. The backend receives only `ctx` and `rt` through `Restore` (`activator.go:200,3095`, `backend_unit.go:459–460`).

**Fix** — Carry attempt-local evidence from the checked record, including its lifetime and revision. Make consumption a conditional transition against the authoritative current record, serialized with assignment changes. Define how a move waits for or invalidates a consumption already in flight. Recheck ownership before execution.

**Simple fix** — Passing the record is simple. Establishing the ordering with moves is not.

### 3. [confirm] §4 — An intervening successful start leaves the permit usable

**Invariant — An authorization for this incident must not survive recovery and authorize a later loss of data.**

The permit is consulted only on the empty refusal. Neither a successful ordinary restore nor a stateless start consumes it.

**Evidence** — Design lines 126–147. `internal/activator/backend_exec.go:1148–1155,1195–1240`, `internal/activator/activator.go:2976–2997`, `internal/activator/startrule.go:350–373`.

**Failure scenario** — The owner confirms after a refusal. Before consumption, a replica becomes available or an operator recovers the local database. The instance starts normally and receives new data. Within the hour, its database and replica become unavailable again. The old permit still matches and the box starts it empty without a new decision.

A stateless deployment followed by a rollback also leaves the original permit available. Clearing the in-memory refusal does nothing to the durable permit.

**Fix** — Bind authorization to a single recovery attempt. Invalidate it on any intervening successful start or replacement of the incident, including a stateless start. Make that invalidation durable across agent restarts.

**Simple fix** — No. Successful paths currently bypass consumption entirely.

### 4. [confirm] §4 — `HasReplica == false` does not prove that the replica prefix is empty

**Invariant — Existing or ambiguous replica evidence must prevent an exceptional empty start.**

The repository already documents this exact distinction in its fleet file-seed rollback.

**Evidence** — `internal/provision/seedfleet.go:154–172`, `internal/lease/check.go:452–493`, `internal/lease/resolve.go:80–94,149–155`, `third_party/litestream/s3/replica_client.go:1394–1413,1558–1564`, `internal/lease/check.go:124–143`.

`HasReplica` checks for a head and recognizable root-layout LTX files. It misses a generation whose head has disappeared. The iterator also skips unrecognized filenames. A legacy generation without a usable snapshot can return `ErrNoSnapshots`, which the restore wrapper translates to an empty result.

**Failure scenario** — The old generation's database objects remain, but its head is missing. Restore finds nothing in the root layout. `HasReplica` returns false, staging is empty, and the proposed exception permits a fresh database. The owner was told there was no saved copy despite recoverable evidence in storage.

**Fix** — Require exhaustive listings of the host and staging prefixes. Define the small set of non-database objects that may coexist with a genuinely empty replica, including the lease, build state, escrow and spend records. Any other object or incomplete listing refuses. Test orphan generations and legacy or malformed history.

**Simple fix** — Yes, provided the permitted metadata is enumerated and tested.

### 5. [confirm] §4 — One spend can run two builds against an empty database

**Invariant — A failed start spends the authorization, as promised to the owner.**

`restorePlainStaging` runs once per wake. A planned wake can execute more than one build.

**Evidence** — Design lines 140–142. `internal/rollout/wakeplan.go:77–115`, `internal/activator/activator.go:3385–3392`, `internal/activator/wakeplan.go:405–433,479–513`.

**Failure scenario** — A previously served binary has a good build A. A new overlap build B is installed. Restore spends the permit. B starts, performs initialization or external work, creates no SQLite database and fails its health check. The existing fallback proves B stopped and starts A immediately, still empty, with no second restore or permit check.

**Fix** — Carry the fact that the exception was used into the wake plan. Disable automatic fallback once an executable has run under that authorization. Require another owner decision for another empty execution.

**Simple fix** — Yes, with an explicit execution flag and a planned-fallback regression test.

### 6. [confirm] §4 — Spend evidence can disappear or be written into a different store

**Invariant — The spend must remain visible to every later consumer of the same authorization.**

The conditional put itself is sound on the S3 implementation when all contenders use the same persistent key and each attempt has a fresh nonce. The key's location and lifetime are the problem.

**Evidence** — `internal/release/store.go:1218–1228,1267–1295`, `internal/activator/backend_exec.go:4362–4385,4406–4419`, `internal/lease/mirror.go:175–185,334–350`, `internal/registry/fleets.go:445–451,493–500`, `internal/lease/endpoint.go:146–156`.

Staging promotion mirrors the host prefix exactly. The destination deletion loop protects `lock.json` alone. A spend absent from staging is deleted. A detached own box can also be reactivated with the same label, without changing the instance record's assignment, and the permit contains no storage identity.

**Failure scenario** — A database-free binary spends its permit and stops. A replacement box takes the same label with different hibernation storage while the record remains assigned to that label. It sees neither the original spend nor a database. The same permit passes again. A change of storage configuration on the original box has the same effect.

**Fix** — Keep consumption in an authoritative store independent of replica mirroring and replacement-box storage. Bind the grant to the fleet and its current box identity, and invalidate grants when that identity changes.

**Simple fix** — No.

### 7. [rest] §2 — A stateless channel can hide a stateful instance from the warning

**Invariant — Every affected instance that still depends on a database and lacks a known saved copy is named before movement.**

The channel head alone cannot establish what an instance runs.

**Evidence** — Design lines 50–51. `internal/provision/provision.go:318–331`, `internal/release/heldwake.go:64–113`, `internal/console/replicaplacement.go:738–754`, `internal/console/fleetbox.go:267–280`, `internal/console/managedremove.go:23–35,664–678`.

**Failure scenario** — An instance is pinned to stateful v12. Its channel is now stateless v13. Its only database is local. The proposed warning exempts it because the channel manifest is stateless. Managed removal moves its record and eventually terminates the original box. The pinned instance cannot restore on the destination. Its owner received no warning.

Manual updates and major holds can produce the same discrepancy. `movableVerified` also reads the selected manifest only for always-on binaries.

**Fix** — Exempt a single-copy instance only with positive evidence that its effective selection is stateless. Include pins, update holds and serving or recovery evidence. Name it when the selection is uncertain. Retain the assigned-copy exemption.

**Simple fix** — Yes, conservatively. Name every instance with unresolved selection or conflicting evidence.

### 8. [rest] §3 — The proposed swaps-off rescue can bypass the existing launch refusal

**Invariant — Recovery must preserve the admission checks on the actual executable selected for launch.**

The ordinary unplanned wake checks a captured live identity using `askLiveExecGate`. The proposed refusal branch discovers an identity and returns `wakeModeChange` before that check.

**Evidence** — `internal/activator/beforeexec.go:153–191`, `internal/activator/activator.go:2659–2666,2875–2882,2935–2950`, `internal/activator/wakeplan.go:73,108–111`, `internal/host/rolloutdeclined.go:114–120,213–236,366–385`. The existing regression case is `internal/host/rolloutdeclined_test.go:519–574`.

**Failure scenario** — A box with swaps declined has a failure record holding v2. Its planner sees v1 and returns an empty plan. During restore, root repoints the live link to stateless v2. The new rescue captures v2 and returns a mode change. The retry has a staged boot, so it is treated as planned. It skips the declined planner and the captured-identity branch that asks the live gate. The original empty plan supplies no `Check`.

**Fix** — Apply the existing live execution gate to the captured identity before returning a mode change. Carry the verified selection into the retry. Extend the existing repoint test with an empty-start refusal and a stateless destination.

**Simple fix** — Yes.

## P2

### 9. [rest] §2 — The warning can miss records created or changed after admission

**Invariant — The accepted set covers the records the operation actually affects.**

**Evidence** — `internal/console/managedapi.go:184–196`, `internal/console/managedhistory.go:130–136,198–205`, `internal/console/managedenrol.go:111–120,186–196`, `internal/console/apiinstances.go:2292–2303,2665–2672`, `internal/console/fleetcreate.go:58–73`, `internal/console/fleetmaintenance.go:526–532,597–621,697–711`.

A managed add reserves capacity before the new box enrols. An intervening one-box create can therefore mint an untied instance after the warning. Maintenance end can resume from a newly read fleet inventory. Its saved move keys contain account, app and hostname, without the lifetime (`replicaplacement.go:64–66`).

The hostname-only acceptance list also accepts a replacement instance created under the same name between the 409 and retry.

**Fix** — Bind acknowledgement to lifetime and relevant placement facts. Persist the admitted set for asynchronous operations. Prevent new unlabelled exposure during managed growth, and leave additional unaccepted maintenance moves pending.

**Simple fix** — No for the asynchronous cases.

### 10. [rest] §2 — The door inventory and storage comparison are incomplete

**Invariant — Unknown storage and newly exposed unassigned instances receive the warning.**

**Evidence** — `internal/console/appcopies.go:620–663`, `internal/provision/reconcile.go:572–592`, `internal/console/fleetrelabel.go:189–202,219–222,358–375`, `internal/console/managedlost.go:404–428,570–585,664–676`, `internal/lease/endpoint.go:35–39,146–156`.

An untied instance belongs to every box. Adding a third box exposes it to another writer too. The existing growth check considers every resulting fleet size greater than one, whereas the design specifies only growth from one.

Detach invokes the whole fleet relabel pass, potentially moving records from other draining or lost boxes. Managed `confirm-gone` is also an explicit operator door, although ordinary lost-box movement is automatic.

Finally, two S3-compatible endpoints can expose identically named buckets and prefixes containing different data. Their proposed storage hashes match.

**Fix** — Cover every addition or reactivation exposing untied records. Specify which automatic moves are intentionally exempt, including the operator-confirmed loss case. Include the effective storage endpoint and namespace in the storage identity. Treat a joining box whose storage cannot yet be verified as unknown.

**Simple fix** — Mostly.

### 11. [rest] §3 — The recovery commands promise more than promotion guarantees

**Invariant — The owner is given a recovery sequence that can actually select and start the declared build.**

**Evidence** — `internal/console/apicli.go:2460–2467,1280–1299`, `internal/console/appcopies.go:545–604`, `internal/release/ladder.go:69–101`, `internal/activator/wakecheck.go:116–139`, `internal/activator/statelessrelease.go:206–215`, `internal/activator/escrow.go:474–481,1394–1403`.

An untied sibling on another channel can block the ship itself. A new version cannot enter the ordinary ladder directly at beta or stable. A pin or manual hold can retain the stateful version after promotion. Stateless execution also requires usable coordination and shared-secret preparation.

A particularly awkward case is a held stateless target already installed on the live link. `wakeCheck` returns a target and no staged identity. With a stateful projection and swaps off, the proposed **unheld-only** rescue still excludes it.

**Fix** — Generate advice from the effective update settings, app-wide assignment state and promotion rules. Cover held targets whose verified live identity is exactly the required build without weakening the hold. Expose the coordinator, runtime-floor and secrets prerequisites.

**Simple fix** — Yes for the advice. The held-target case needs a targeted wake test.

### 12. [rest] §1 — Reports can be missing, stale or misleading

**Invariant — The owner can identify the current refusal for their own instance.**

**Evidence** — `internal/host/configguard.go:47–54,342–367`, `internal/console/apiinstances.go:722–743,760–777,1290–1299`, `internal/status/fleet.go:138–140`, `internal/registry/registry.go:1715–1716`, `internal/activator/startrule.go:315–319`, `internal/activator/backend_exec.go:1201–1224`.

A capped list plus a total cannot tell an omitted owner why their instance refuses. A fresh heartbeat can keep repeating an old refusal indefinitely under the proposed retention rule. `BoxStale` also accepts future timestamps. The registry's creation time is local mint time, so it cannot supply the record lifetime for the join.

An interrupted set-aside can leave an empty `.partial` directory. A corrupt restore returns before `emptyStartRefusal`. Neither is accurately represented by the proposed three-way reporting hook alone.

**Fix** — Use the record's creation time and fleet-qualified box identity. Age the refusal itself, reject future timestamps, suppress resolved reports and provide an instance-specific lookup or refresh for capped entries. Report set-aside evidence without promising recoverability. Include corrupt and quarantined outcomes.

**Simple fix** — Yes for classification and joins. The capped lookup needs an additional read path.

### 13. [confirm] §4 — The owner is not told which work can run again

**Invariant — Consent covers the actual effects of the exceptional start.**

**Evidence** — `internal/activator/activator.go:3246–3268,6396–6415,6431–6451`, `internal/activator/rootfsrelease.go:57–75`, `internal/provision/reconcile.go:1768–1780,2052–2056,2401–2409`, `internal/registry/registry.go:1321–1334`.

A fresh wake can rerun the seed command, including external side effects. An eligible container may execute its release command. A scheduled wake can consume the authorization before the owner's next request. Local application files can survive independently of the database, and scheduled work stored in a lost database will not return.

The seed command can also be temporarily unknown when a route is minted. The design promises ordinary initialization without requiring the box to distinguish an absent seed from an unreadable declaration.

**Fix** — Explain these effects before confirmation and display the applicable initialization command. Require current, verified seed information before spending. Exclude every persisted seed source explicitly, including placed and committed seeds, whose restore wrapper rejects `fresh` (`internal/activator/seedplace.go:135–146,191–212`).

**Simple fix** — Yes for the wording and eligibility checks.

### 14. [confirm] §4 — Expiry and ownership checks need an explicit execution boundary

**Invariant — An exceptional start proceeds only while its permit and lease are valid.**

**Evidence** — `internal/lease/legacytake.go:64–87`, `internal/lease/tombstone.go:85`, `internal/lease/lease.go:289–305,450–457`, `internal/activator/backend_exec.go:1035–1055`, `internal/activator/activator.go:3231–3254,3397–3408`, `internal/release/store.go:1231–1256`.

The legacy lease accepts an expired lock using local wall time. It does not prove the former writer has stopped. The replica write fence is armed only for HA stream replication. An old writer's outstanding upload can therefore arrive after the new box's negative listing. The five-minute future check also leaves a slow clock able to accept an expired permit.

**Fix** — Require positive lease health and safety-deadline checks before spending and before any seed or launch. Use authoritative time for expiry, rejecting an unavailable clock. Document the permitted old-writer loss explicitly and refuse a takeover whose conflicting writes cannot be excluded.

**Simple fix** — No for the old-writer guarantee.

### 15. [confirm] §4 — The audit and storage interfaces need explicit failure semantics

**Invariant — Every effective authorization is durably attributable and consumed through the correct store.**

**Evidence** — `internal/console/server.go:5111–5117`, `internal/console/instancelabel.go:289–294`, `internal/host/agent.go:603–608,5484–5501`, `internal/host/claimfiles.go:202–209`, `internal/edge/storedoor.go:298–328,864–875`.

The existing activity helper logs failures and returns no error. Writing an activity entry first through that helper cannot guarantee an audit record. Conversely, an activity write followed by a failed CAS can falsely describe a completed authorization.

The fleet deployment proxy preserves conditional writes for permitted keys, but its write scope does not include arbitrary hibernation keys. The production files store is the separate S3-backed store alongside the lease.

**Fix** — Record a durable, checked authorization intent with its request ID and distinguish it from the completed grant. Specify `ExecBackend.FilesStore` for any hibernation marker. Require a new nonce per independent spend attempt, retained only across retries of that attempt.

**Simple fix** — Yes.

## P3

### 16. [rest] §3 — Narrow the database-preservation claim

**Invariant — The description matches the actual order of filesystem operations.**

**Evidence** — `internal/activator/backend_exec.go:1130–1166`, `internal/activator/startrule.go:189–237`, `internal/activator/stateless.go:167–224`.

The verified stateless branch skips database restore. The proposed swaps-off rescue reaches that branch after an ordinary restore has already inspected the paths and may have moved an unmarked database into `.superseded`.

**Fix** — Say that the rescue preserves set-aside copies and that the subsequent stateless execution skips database restoration and replication.

**Simple fix** — Yes.

## Checks that passed

- **[rest] Stateless retry.** With successful lease give-back, a verified sibling hint and canonical declaration, an otherwise eligible unheld row with an older `GoodVersion` can reach `doStatelessWake`. The retry installs a staged boot, and the good-build shortcut requires the same version and digest. `internal/activator/activator.go:2643–2666,2923–2997`, `internal/activator/stateless.go:120–156`, `internal/release/adopt.go:1921–1929`.
- **[rest] Release reuse.** The binary and rootfs ship interfaces already accept the declaration and carry their supported runtime settings. I found no missing runtime setting requiring a new console interface. The CLI must change both the submitted manifest and the expected echo. `ship_from_release.go:220–246,313–330`, `internal/console/apicli.go:2452–2497,2655–2669`, `internal/console/apiship_rootfs.go:246–283`.
- **[confirm] Set-aside handling.** The existing listing counts complete and partial entries and returns read errors. Keeping that check ahead of the exception preserves its refusal. `internal/activator/startrule.go:114–134,374–389`.
- **[confirm] Rootfs marker.** The existing first-boot marker is lifetime-scoped and refuses interrupted initialization. Keep both that check and the good-build refusal. A crash after writing the marker can require operator recovery even after another confirmation. `internal/activator/rootfsmarker.go:22–43,66–75,117–145`.

## Round 2 disposition

| R2 | Disposition |
|---|---|
| P1-1 — Stale local placeholder outranks newer data | Gone with the cut. |
| P1-2 — Synthetic replica conceals the first real write | Gone with the cut. |
| P1-3 — Placement races a live writer | Gone with the cut. |
| P1-4 — Unreadable seed declaration | Still applies to exceptional initialization, finding 13. |
| P1-5 — Damaged replica mistaken for absence | Still applies in a different form, finding 4. |
| P2-6 — Proactive opening cannot guarantee completion | Gone with the cut. |
| P2-7 — Placement coverage exceeds the implementation | Gone with the cut. |
| P2-8 — Stateless recovery depends on selection | Still applies in findings 8 and 11. The ordinary unheld retry works. |
| P2-9 — Refusal visibility and attribution | Partly addressed. Remaining cases are in finding 12. |
| P2-10 — Removal can destroy the old machine | Partly addressed. Explicitly warn of permanent file loss before removal, including the case in finding 7. |

## Recommendation

The confirmation P1s share a central cause. The design treats an independently written storage marker as proof that a particular owner decision authorized exactly one execution under the current assignment. The record, marker and execution can all change independently.

Cut section 4. Keep the existing empty-start refusal. Correct the effective-build exemption and preserve the live execution gate before shipping sections 1–3. Those two P1s survive the cut and have straightforward conservative fixes.

This is the third and final round. No fourth review is proposed.

**Whole design — NOT READY**  
**Sections 1–3 alone — NOT READY**  
**Section 4 alone — cut it**