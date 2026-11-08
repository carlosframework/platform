# Instance restore #658 — round 1 findings

Reviewed rev 2 at `8547372bca42c8abeda410501bb1239c9e31c00b`, including the two named authority specs and the implementation in this checkout. The brief's older commit identifies the same design revision. This is round 1 of the three-round budget. No subagents or test suites were run.

## P1

### 1. A committed allocation does not prove that all earlier data belongs to its owner

**Section:** §4 items 3, 5 and 7, and the sufficiency argument at design lines 54–61.

**Problem and evidence:** Activation does not replace an existing create/recovery mark with an inventory mark. It calls `MarkHostUsed` for inventoried hosts (`internal/console/hostsused_activate.go:423`, `:443`), whose create-only conflict leaves the old body unchanged (`internal/provision/hostsused.go:69`, `:82`). Before activation, a conflicting mark also permits a create (`internal/console/hostsused.go:621`). The allocation table records individual allocations, not proof that nothing preceded its first row (`internal/console/lifetimes_store.go:98`). Requiring at least one committed allocation therefore does not exclude hosts with an unrecorded earlier owner. Checking only the last allocation's app lifetime also does not exclude earlier lifetimes under the same account/app names.

**Failure scenario:** Before lifetime/history tracking, app Q uses H and is deleted, leaving a local database but no replica objects. Deletion intentionally preserves the database (`internal/console/apiinstances.go:3180`). After lifetimes turn on, but before history activation, app P creates H without waking it. The leftover rail checks replica objects, not the box's file (`internal/console/createleftovers.go:71`), so P obtains the first mark and a committed allocation. Activation inventories Q's file but preserves P's create mark. P deletes its record after restore ships. All eight checks now pass: the mark, slot and all recorded rows name P, its current app lifetime matches, and its newly captured retirement body is plain. Restore wakes Q's database through the warm-file path (`internal/activator/backend_exec.go:991`). This sequence needs neither a second box nor a foreign-region read.

A related case remains entirely within the allocation era: before activation, app P can be purged and recreated under a new app lifetime, then allocate H again. Both lifetimes have identical account/app names, and item 7 checks only the last one. App row recreation mints a new lifetime (`internal/console/lifetimes_store.go:387`); the checks do not establish that remaining hostname data belongs to that lifetime.

**Fix:** Require durable evidence that the host's original data allocation was admitted against a completed, valid inventory, with no earlier ambiguous use. Refuse existing hosts for which that provenance cannot be established; an existing create/recovery mark plus a later allocation is insufficient. Define how invalidation/re-activation affects this evidence. Bind the entire accepted data lineage to the current app lifetime, rather than checking only its latest allocation. Add witnesses for the unrecorded-predecessor and same-name/new-app-lifetime cases.

**Fault family:** Hostname data provenance across owners and app lifetimes.

### 2. R6's proposed listing can miss staging that deletes the current replica

**Section:** §3 item 2, §5.1 and §8's reuse of `hostHoldsReplicaData` (design lines 37, 69 and 110).

**Problem and evidence:** The proposed helper checks only LTX files at the replica levels (`internal/console/createleftovers.go:55`, `:79`, `:98`). Wake instead tests whether *any* object exists under `moves/<host>/`, then mirrors that whole prefix over the ordinary replica (`internal/activator/backend_exec.go:3849`, `:3862`). The mirror deletes destination objects absent from staging (`internal/lease/mirror.go:332`). Staging includes `build-state.json`, as the existing witness confirms (`internal/activator/promote_buildstate_test.go:13`). Its cleanup ignores each deletion error (`internal/activator/backend_exec.go:3872`, `:3895`).

**Failure scenario:** A move lands and wakes successfully. Cleanup removes the staged LTX files but fails to remove `build-state.json`. The instance continues writing newer data to its ordinary replica, then is deleted. A restore in the console's own region passes the proposed R6 listing because staging contains no LTX. On a cold wake, promotion sees `build-state.json`, mirrors it, and deletes the current replica's LTX files because staging has none. Restore can then boot fresh despite recoverable data having existed immediately before promotion. A retained staged LTX instead permits rollback to the move-time copy outside the home region if the proposed remote exception is used.

The asserted move invariant is already false, not an unanswered implementation question. The legacy move clears `Move` before the destination wakes (`internal/host/movespass.go:1639`), and successful wake does not require staging deletion to succeed. Also, `refuseDeleteDuringMove` returns immediately when `MovesEnabled` is false (`internal/console/apiinstancemove.go:1746`); hostname-history activation requires that switch off (`internal/console/hostsused_activate.go:324`). It cannot supply the stated claims-off deletion guarantee. Abort cleanup does have an explicit delete-before-clear sequence (`internal/host/movespass.go:1535`), but that does not establish the same property for finished moves.

**Fix:** Make R6 prove the entire current staging prefix empty, using the same prefix boundary and object scope as promotion; refuse on any object or listing failure. Apply §5.1's stated cut now: refuse restore where the console cannot make that check, unless a separate durable box-side proof is designed. Do not weaken the existing rail for ordinary creates. Test a staging prefix containing only `build-state.json`, partial cleanup failure, and completed moves with leftover staging.

**Fault family:** Staging completeness and precedence over the latest replica.

### 3. A previously seeded plain instance loses its warm data on restore

**Section:** §3's new-record/no-copy mechanism and §4 item 8 (design lines 42 and 59).

**Problem and evidence:** The permitted old-record shape does not exclude seeds or committed imports. A placed seed remains on its record for life, and its database carries a seed marker (`internal/activator/seedplace.go:129`, `:147`). The proposed full create body does not retain that old identity. Before testing for a warm database, `restorePlain` runs `reconcileSeedMarker` (`internal/activator/backend_exec.go:988`). When the new row has no seed, an existing seed marker is foreign and the database and its artifacts are purged (`internal/activator/seedplace.go:273`, `:290`). `TestPlainRestoreNeverServesAnotherSeedsDatabase` explicitly covers the no-seed successor (`internal/activator/seedplace_linux_test.go:812`).

**Failure scenario:** A plain instance created from a seed or committed import accumulates new writes. Its final replication checkpoint fails during stop; the failure is logged and the activator entry is removed (`internal/activator/activator.go:5273`, `:5289`), leaving the newest data locally. Delete and restore pass the eight checks on a single box. The new unseeded record purges that latest local copy and restores the older replica. This violates the promise even with no moves and no other box.

**Fix:** For the first release, explicitly refuse old records carrying `Seed`, and refuse requests combining restore with `from` or `import`. Alternatively, design a narrowly bound transfer of the old seed's data identity that preserves the latest local file without rerunning the seed or weakening foreign-marker protection. That alternative changes the wake path and needs the corresponding census/review scope; it is not a console-only implementation detail.

**Fault family:** Local data identity across a new record incarnation.

## P2

### 4. A committed retirement is not necessarily evidence that N1 tombstoned the captured body

**Section:** §4 item 6 and §5.1 (design lines 57 and 67).

**Problem and evidence:** The ETag argument is correct for N1 itself (`internal/console/lifetimes_retire.go:317`), but the dispatcher also commits after finding the slot already retired (`:266`), retires a normal row whose record is absent (`:288`), and converts a normal retirement into cleanup when it observes corrupt bytes (`:294`). Conversion replaces the captured ETag (`internal/console/lifetimes_store.go:265`). Cleanup and orphan retirements also commit without N1. The existing absent-record witness confirms this is intentional behavior (`internal/console/lifetimes_retire_test.go:511`).

**Failure scenario:** A valid body is captured at `BeginRetirement`, but recovery takes one of those other paths. With only the proposed non-null body and `state=committed` checks, restore treats a pre-retirement observation as proof of the exact last record. In particular, preserving the original body through conversion would divorce it from the retirement's updated ETag. The spec supplies no eligibility rule for these cases.

**Fix:** Define explicit restore evidence for a successfully tombstoned normal retirement, including recovery after a lost N1 response. Make orphan, cleanup, converted, and otherwise unproven outcomes ineligible; never search backward for an older usable body. Capture and persist the evidence in the shared retirement protocol, so delete, seed/import cleanup, purge and recovery have the same rule. Missing SQLite rows must fail the slot/incarnation match rather than permit fallback.

**Fault family:** Binding restore-region authority to the record actually retired.

### 5. Counting currently eligible boxes is not a proof of local-file freshness

**Section:** §5.3's deferred decision and fallback (design line 81).

**Problem and evidence:** Plain platform records are scoped by region and pool, not pinned to their last serving box (`internal/provision/reconcile.go:524`, `:549`). The assignment reconciliation leaves an unlabelled row untouched (`internal/activator/startrule.go:175`), and an existing warm file wins without comparison to the replica (`internal/activator/backend_exec.go:991`). The offline landing park cited by the spec is a particular move participant's action (`internal/host/movesoffline_land.go:550`, `:573`), not a general check of every disk in a region.

**Failure scenario:** A region has two eligible plain-instance boxes. A holds an older local copy; B subsequently serves and replicates newer data. B is removed from service before restore. There is now only one eligible box, A, so the suggested “refuse when more than one box could serve” fallback does not reject it. A's old file still wins over the newer regional replica.

**Fix:** Decide the required freshness evidence in the spec. A safe gate must establish which local copies the restored record can read and why each is current, including prior roster changes; current box count alone is insufficient. Refuse when that cannot be established, or define a durable, fenced park/restore protocol before admitting the record. The builder may work out mechanics after that decision, but the current fallback cannot serve as its safety rule.

**Fault family:** Local-file freshness across serving-box changes.

### 6. Ownership must precede detailed region and staging refusals

**Section:** §3's check order and §6 R3–R8 (design lines 34–38 and 89–95).

**Problem and evidence:** The spec puts ownership proof at the mark step while region selection and the leftover rail occur earlier. The current rail returns its response before entering lifetime creation (`internal/console/apiinstances.go:2295`, `:2313`); `markForCreate` runs later inside the locked lifetime protocol (`internal/console/lifetimes_create.go:142`). R5 exposes the saved region, and R6 confirms a move copy and its region. The promise that another owner gets S1 does not specify how those earlier answers are suppressed.

**Failure scenario:** A caller tries a syntactically valid host formerly belonging to another app, supplying a different region. Following the stated order returns R5 from that app's retirement body before the late ownership proof can return S1. The analogous home-region case can return R6 from the staging check.

**Fix:** Specify that ownership/lineage authorization dominates every history-dependent detailed refusal. Compute region privately until that check passes; revalidate the evidence under the app and hostname locks used for creation. Unknown/foreign ownership must retain S1. Keep C2 dependent on the complete proof, as already stated. Add wrong-owner cases with conflicting region, staging, missing body and earlier app lifetime, asserting the same generic response.

**Fault family:** Concealment of another app's hostname history.

### 7. The synchronous `restored` boolean has no defined source of truth

**Section:** §3's response contract (design line 44).

**Problem and evidence:** Create returns after writing the record and bumping the serial; it does not wait for a wake (`internal/console/apiinstances.go:2590`, `:2603`). A warm file is observable only on the box (`internal/activator/backend_exec.go:991`), and the console cannot inspect a foreign region's data bucket (`internal/console/apidb.go:40`). No proposed field or protocol reports whether wake used data or booted fresh.

**Failure scenario:** An empty home replica listing can mean either “no data exists” or “the box still holds the only warm copy.” The create response cannot distinguish them. Returning false on the listing misreports the second case; returning true merely because retirement evidence exists misreports the first. A later failed wake also cannot substantiate a claim that data was restored.

**Fix:** Define the create response as acceptance of a restore request, and expose the eventual restored/fresh result through existing instance status with evidence bound to the new incarnation. Alternatively, explicitly add and bound a box-side check/wake before answering. Preserve the accepted policy that proven absence may boot fresh; do not equate an unavailable observation with absence.

**Fault family:** Truthful reporting of data restoration.

**NOT READY**
