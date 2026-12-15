## P1

### 1. Link 2 — Fleet boxes cannot clear the record

**Invariant — A start must consume its birth evidence before any writer runs.**

The proposed record CAS is unavailable to a customer-fleet box. The deployment store rejects instance-record PUTs. Fleet seed placement already encounters this restriction and delegates its record transition to the console.

**Evidence:** `internal/edge/storedoor.go:298–302,839–841,864–874,897–918`, `internal/console/apifleetseeds.go:3–8,41–88`, `internal/activator/wakeidentity.go:374–380`.

**Failure scenario**

1. The console creates an eligible record with `unopened: true`.
2. The box acquires the lease and reads the record.
3. Its CAS receives a refusal from the store door.
4. Both the proactive opening and every real wake fail.

**Fix:** Add a narrowly scoped console operation like the fleet seed operation. Authenticate the box, check the current lifetime and placement, and conditionally consume the flag. Only the winning transition may establish a clean lease. A retry observing an already-cleared flag cannot establish that it won. Keep the existing store ACL.

### 2. Links 1–2 and mixed versions — An old writer can leave valid-looking birth evidence behind

**Invariant — No birth evidence may survive a start capable of writing data.**

The version check is a snapshot. There is no bound on the time between creation and successful consumption. The proposed proactive step cannot provide one.

**Evidence:** `internal/console/fleetbox.go:138–161,391–419`, `internal/console/lifetimes_create.go:168–175,495–520`, `internal/provision/record_sequence.go:83–99,167–190`, `internal/activator/startrule.go:355–357,386–389`.

**Failure scenario**

1. The console sees upgraded boxes and creates an unopened record. The selected box goes offline before consuming it.
2. That box returns on an older release. An unlabelled or never-moved record permits its first empty start.
3. The application writes a database. The box fails before uploading it.
4. An upgraded console relabels the record. An upgraded destination consumes `unopened`, finds its own disk empty and starts empty over the source's data.

An old console can also replay a pending allocation's original `a.Body`. Sequence advancement preserves unknown JSON fields. Ordinary typed updates drop them, but the document's claim about every old writer is false.

**Fix:** Make the birth transition precede publication of a runnable record, or enforce a durable minimum writer version across creation, recovery, admission and rollback. Refuse eligibility wherever that guarantee cannot be established. A shorter exposure window does not satisfy INV-E.

### 3. Link 3 — Stateless execution bypasses evidence consumption

**Invariant — Every execution capable of writing instance data must invalidate prior empty evidence.**

Stateless wake branches before serving-lease acquisition. It omits `--db`, but the binary still has a writable instance directory. Storage mode can change between builds.

**Evidence:** `internal/activator/activator.go:2976–2997,3023`, `internal/activator/backend_exec.go:3117–3123`, `internal/instancectl/gen.go:74–79`, `internal/activator/swap.go:422–445`, `internal/activator/cmd.go:708–718,901`.

**Failure scenario**

1. A stateful build runs without data and leaves an expired lock carrying `empty`.
2. A stateless build runs on the same instance and writes `./data/blobs`, directly or through `carlos run`.
3. No serving lock was taken, so the evidence survives.
4. The record moves and a stateful build is selected again. The destination consumes the old evidence and starts empty.

The same issue applies to an unopened record whose first execution is stateless.

**Fix:** Permanently disqualify the lifetime before permitting any stateless execution unless its writable storage is independently isolated from instance data. Cover release preparation, fallback, rollback, commands and workers as well as ordinary wake.

### 4. Link 3 — The disk check does not establish absence of data

**Invariant — Every location where an instance can leave data must be covered by the proof.**

Flat instances can write outside their host-specific files. Nested instances have two writable trees, and the tenant can write platform-named files in its data tree. A name alone cannot establish provenance.

**Evidence:** `docs/site/cli.md:1592–1597`, `internal/activator/paths.go:40–59`, `internal/host/units/carlos-instance@.service:64–75`, `internal/activator/generations.go:143–165`, `internal/lease/continuity.go:34–38`, `internal/activator/startrule.go:148–178`.

**Failure scenario**

1. A flat instance writes `/data/blobs/orders` without ever creating SQLite.
2. It stops. Its host-specific database paths and replica are empty.
3. The release certifies emptiness. The destination starts without the orders.

A nested instance can similarly leave a file in its writable run directory, which survives an ordinary stop. The current generation cleanup deliberately leaves nonempty directories.

**Fix:** Exclude flat and foreign execution, including a lifetime with an unaccounted flat past. For nested execution, define and inspect both writable trees. Specify exact permitted entries, their types and how platform ownership of their contents is established. Refuse unknown or unverifiable entries. Keep the evidence file outside every tenant-writable namespace.

### 5. Same-box recovery — A matching lock does not prove disk continuity

**Invariant — Crash recovery must inspect the disk containing every write made under the preceding lease.**

The lock owner identifies a process and boot. It carries no evidence that the disk being inspected contains the latest writes.

**Evidence:** `internal/hafresh/owner.go:11–20,40–53,113–125`, `internal/lease/createlease.go:30–45`, `internal/lease/legacytake.go:125–143`, `internal/lease/lease.go:343–365`.

**Failure scenario**

1. A clean start writes its local marker. A disk snapshot captures that marker before the application writes.
2. The application writes data and crashes before uploading it.
3. The same machine boots from the earlier snapshot. The bucket still holds precisely the preceding lock.
4. The marker matches and the restored disk passes every proposed check. The original disk contains the data.
5. The recovered lease permits an empty start or publishes fresh empty evidence.

There is a second identity problem. An absent lock starts at generation 1 again, and the owner can omit the instance ID or boot ID. Owner plus generation is not a unique acquisition identifier.

**Fix:** Remove this recovery path from the initial design. Reintroduce it only with independently established disk continuity and a unique acquisition identifier preserved through renewal. A nonce alone cannot distinguish the snapshot above.

### 6. Evidence identity — Changing storage location can resurrect an old proof

**Invariant — All writers of one lifetime must share the same evidence history.**

The proposed tuple omits the storage location and the record's actual incarnation. Bucket and prefix come from box configuration. Neither changing them nor returning to an earlier configuration necessarily changes any proposed identity field.

**Evidence:** `internal/activator/activator.go:137–146,159–171`, `internal/activator/hawake.go:341–349,403–405,442–446`, `internal/provision/provision.go:259–269,1087–1110,1942–1954,2278–2283`, `internal/lease/mirror.go:230–238`.

**Failure scenario**

1. An instance leaves empty evidence under storage location A.
2. A box configured for location B serves the still-unmoved record. It writes data under B. Nothing consumes A's evidence.
3. The instance is tied or relabelled onto a box using A.
4. The record identity still matches A's expired lock. The destination starts empty while B holds data.

**Fix:** Bind eligibility to the authoritative hostname incarnation and a durable storage epoch. Require every eligible writer to verify its actual bucket and canonical prefix against that epoch. Invalidate eligibility on any storage change, including a return to a previous location. Refuse a lifetime or storage history that cannot be established.

### 7. Link 3 — Today's release does not always prove all writers gone

**Invariant — No writer may remain capable of producing data after the emptiness observation.**

The design assumes this is already a condition of every release. The whole-host check after a failed start is specific to HA. Other paths accept the leader's exit when delegation is unavailable. The ordinary wake check skips nested rows.

**Evidence:** `internal/activator/maintenance.go:496–508,588–602`, `internal/activator/opset.go:373–390,412–438,457–475`, `internal/activator/harelease.go:49–69,115–135`, `internal/activator/hasamebox.go:33–70,108–132`.

**Failure scenario**

1. A clean wake starts a process that leaves a descendant running.
2. The leader exits. A release path accepts the available termination evidence.
3. The directory and bucket are empty when checked, so the release publishes `empty`.
4. The descendant writes data after the check. Another box consumes the proof and starts empty.

**Fix:** Give evidence publication its own mandatory whole-host proof, covering normal stop, failed wake, retained releases and crash recovery. Reuse the existing nested slice and startup-sweep machinery. Missing containment or incomplete proof must prevent publication.

## P2

### 8. Link 3 — Replica checks and release ordering need a precise contract

**Invariant — An empty marker must describe the final, settled storage state.**

`CloseProven` checks `provenEmpty` before `teardownAndRelease`, whose store close can perform another replica sync. `provenEmpty` does not check `head.json`. A normal restore also maps an unavailable initial transaction to a fresh boot, including a listing containing only a disconnected later transaction.

**Evidence:** `internal/lease/lease.go:807–835,874–893,927–948`, `third_party/litestream/db.go:784–799`, `internal/lease/check.go:131–134,452–493`, `third_party/litestream/replica.go:1540–1553,1590–1593`.

**Failure scenario:** A checkpoint check reports empty before the final sync, or the destination encounters partial replica history after evidence was published. Reusing the existing empty result would authorize a start with contradictory storage evidence.

**Fix:** Complete teardown before the final evidence check. Reject uncertain uploads, failed closes and lost leases. Check `HasReplica` and staging at both publication and consumption, independently of restore's fresh result. Specify how ambiguous or late uploads disqualify the lease.

### 9. Taking the lock — A failed wake can destroy the only usable proof

**Invariant — A confirmed clean stop should remain usable through a wake that starts nothing.**

Acquisition precedes the authoritative route check. Cancellation and stale-route refusals give the lease back before the proposed record match necessarily occurs.

**Evidence:** `internal/activator/activator.go:3023–3070`, `internal/lease/legacytake.go:116–143`, `internal/lease/lease.go:397–415,493–499`.

**Failure scenario:** A stale source wake takes the clean lock after relabelling, fails the record check and performs an ordinary release. The destination now permanently refuses a previously proven-empty instance.

**Fix:** Specify preservation of the winning lock view through no-execution failures, transfer to the replicator and release retries. Retry the identical conditional marker write when appropriate. Never carry evidence from a losing acquisition attempt. Document which interrupted transitions necessarily lose availability.

### 10. What the owner sees — The proposed reasons cannot always be recovered

**Invariant — The owner receives an accurate refusal and actionable recovery advice.**

An ordinary DELETE after detecting unsaved files discards that fact. A new box sees the same absence following a failed upload, an old writer or unsaved files. Config refusals are temporary, capped and joined by hostname.

**Evidence:** `internal/lease/lease.go:343–365`, `internal/host/configguard.go:330–367`, `internal/console/apiinstances.go:264–275,722–743`, `internal/console/appcopies.go:530–553,580–604`.

**Failure scenario:** The source finds unsaved files, releases without empty evidence and disappears. The destination cannot truthfully report `unsaved_files`. Shipping `--stateless` can also be refused because another instance of the same app is untied on a multi-box fleet.

**Fix:** Preserve a lifetime-bound negative reason when known, or use `no_saved_copy` when the cause is unknown. Clear stale reports on successful recovery and assignment changes. Qualify the stateless advice and test its publication prerequisites. An app with files beside its database is not eligible for that advice merely because it lacks SQLite.

## P3

### 11. Problem and cases — Qualify the rootfs and never-opened promises

**Invariant — Documented outcomes distinguish confirmed evidence from expected operation.**

A rootfs placeholder's first upload can fail while the instance serves. An unlabelled instance also needs serving-box evidence before the label operation succeeds.

**Evidence:** `internal/activator/activator.go:3539–3544`, `internal/activator/rootfsmarker.go:22–30,125–132`, `internal/console/instancelabel.go:339–375,421–431`.

**Failure scenario:** An owner follows the case table expecting an unconditional recovery or tie, but encounters an existing refusal.

**Fix:** Qualify both statements and retain the independent rootfs first-boot refusal.

## Recommended cut

Keep the conditional expired-lock representation. Older ordinary takers discard its unknown field, and the existing conditional takeover prevents two competing takes from both winning. Publish birth evidence before the record becomes runnable, restrict continued eligibility to fully contained execution with a verified storage history, and remove local crash recovery until disk continuity can be proved.

The running lost-box refusal is correct. A write immediately before loss and a run that wrote nothing can leave identical remote observations. No additional read of those observations can distinguish them.

**NOT READY** — P1s 1–7: unavailable record CAS, surviving birth evidence, stateless bypass, incomplete disk coverage, unproven disk continuity, storage-location reuse and incomplete writer termination proof.