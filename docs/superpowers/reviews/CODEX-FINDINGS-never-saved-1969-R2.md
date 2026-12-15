## P1

### 1. Design and mixed versions — A placeholder can outrank a newer, real database

**Invariant — A newly placed empty database must never displace a newer instance database.**

An unlabelled instance belongs to every box in its fleet. The lease serializes writers, but it does not establish that the next holder's local database is current.

**Evidence** — `internal/provision/reconcile.go:572–592`, `internal/activator/wakeidentity.go:332–354`, `internal/activator/startrule.go:189–196,350–357`, `internal/activator/backend_exec.go:1142–1155`, `third_party/litestream/db.go:1416–1453,1515–1536`.

**Failure scenario**

1. An unlabelled instance runs on box A without creating a database. The proposed change places and uploads an empty one.
2. A sleeps. Its placeholder remains on disk.
3. Box B acquires the lease, restores the placeholder, and runs a build that creates tables and saves real customer data. B replicates successfully and sleeps.
4. A acquires the lease again. The record is still unlabelled, so its placement check passes. Its local placeholder counts as a warm database. A never restores B's data.
5. A serves without the customer data. Litestream's behind-replica handling can fetch the newer transaction position and publish the stale local database as a subsequent full image.

Today A has no local database in step 4, so it restores B's database. The new placeholder creates the regression. A failed initial upload on A can leave the same dangerous local file.

**Fix** — Exclude unlabelled rows from placement and proactive opening until their writer is uniquely assigned, or establish that a cached database is current before reusing it. Cover growth from one box to two, mixed releases, failed placement uploads and an A→B→A wake with real writes on B. Removing the advice to label before growth makes this case more important.

### 2. Design and cases — The first real write can be hidden behind the synthetic replica

**Invariant — Introducing the placeholder must preserve today's refusal when the instance's first real database was never saved.**

The proposed change creates a successful backup before the application has written anything. That changes the outcome of an interrupted first real write, even on a fleet with one writer.

**Evidence** — `internal/activator/activator.go:452–469`, `internal/provision/fleetbox.go:142–170`, `internal/activator/startrule.go:210–237,350–389`, `internal/activator/startrule_test.go:632–655`, `internal/lease/lease.go:701–709`.

**Failure scenario**

1. An unlabelled binary instance starts without SQLite. The new release uploads its placeholder.
2. The application opens the database later and commits its first customer records.
3. The box crashes before those writes reach the replica. Its disk survives. The last successful upload contains only the placeholder.
4. The owner ties the instance to the same box. The next wake sets aside the unmarked local database, including those customer records.
5. Restore succeeds from the placeholder. The start rule accepts it and the application serves an empty database.

Today, if the application created its first database in step 2 and nothing reached the bucket, step 5 refuses and identifies the set-aside copy. The design converts that correct refusal into a successful empty start.

This is a new exposure for an instance that previously had no database. It is distinct from losing recent writes after an ordinary application database has already replicated.

**Fix** — Preserve the refusal when the only remote image is synthetic and there is contradictory local evidence. Address the corresponding lost-box case explicitly. If a synthetic image is going to count as an ordinary recovery point even before the first application write has replicated, that is a data-safety decision missing from the design.

### 3. Design, lines 38–54 — Placement races a live database writer

**Invariant — The agent must neither delete application data nor establish replication against a different file from the one the application uses.**

`RENAME_NOREPLACE` protects the destination at one instant. The existing helper assumes a pre-start placement. It does not provide the ownership guarantees the proposed running placement needs.

**Evidence** — `internal/activator/rootfsdb.go:30–40,116–172`, `internal/instancefs/dirs_linux.go:162–181`, `internal/host/units/carlos-instance@.service:37–38,64–75`, `internal/activator/backend_exec.go:4145–4157,4190–4209`, `internal/lease/continuity.go:476–488`, `third_party/litestream/db.go:977–1013`.

**Failure scenarios**

1. An application keeps a file or directory named `.carlos-db-placeholder.tmp` in its writable working directory. Placement recursively deletes it at line 136. The deferred cleanup can also delete a replacement created by the running application.
2. An application answers the health request and initializes its database asynchronously. Placement completes. The application removes the placeholder before `startProtected` checks the path. That function returns success for an absent file, so the wake can succeed without any saved copy.
3. An application builds a database separately and renames it into place after Litestream has opened the placeholder. Litestream already holds the original database descriptor. The application's new file and the replicator's open database can diverge. Checking the main filename also establishes nothing about a WAL left during replacement.

The private SQLite construction and `0600` mode are appropriate. The binary and agent share the `carlos` uid. The problem is concurrent ownership of the directory and database names.

**Fix** — Do not reuse the existing helper unchanged with a running application. Eliminate recursive cleanup of an unowned temporary name. Establish an exclusive initialization boundary with the application, or place and replicate while writers are stopped. Require a positive first-upload result for this path, including file identity through replication startup. Test deletion, replacement, WAL presence, temporary-name collision and an app winning the destination race.

### 4. Design and decision 1(a) — A transient manifest failure can permanently suppress the seed

**Invariant — A missing seed declaration must be distinguished from an unreadable declaration before establishing a permanent database.**

The reconciler deliberately permits a new route to be minted with an empty seed command when its manifest could not be read. A later pass repairs the route. Placement changes whether that repair can take effect.

**Evidence** — `internal/provision/reconcile.go:1768–1781,2052–2056,2268–2275,2401–2409`, `internal/activator/activator.go:3237–3269`, `internal/activator/backend_exec.go:1148–1155`.

**Failure scenario**

1. An application's manifest declares a first-boot seed.
2. The manifest read fails temporarily. Reconcile mints the route with `Seed == ""`.
3. A proactive wake, or a real request, starts the app. It answers its health check without creating SQLite. The proposed change places and uploads an empty database.
4. The next reconcile reads the manifest successfully and installs the seed command.
5. Every subsequent wake finds a local database or replica. `fresh` is false, so the seed never runs.

Today an app that leaves no database remains eligible for the seed once the manifest is readable.

**Fix** — Require confirmed, current manifest and seed information before placeholder eligibility. An unknown seed must defer initialization. Exercise a failed manifest read followed by successful convergence. Keep the existing separate file-seed path, which already refuses to report fresh (`internal/activator/seedplace.go:145–150,191–203,356–364`).

### 5. Design, lines 36–45 — `fresh` can describe a damaged replica, and a successful upload need not repair it

**Invariant — A successful placement wake must leave a replica that a subsequent cold wake can restore.**

The ordinary restore result does not prove that the replica prefix is empty. The stronger check already exists in `lease.HasReplica`.

**Evidence** — `internal/lease/check.go:124–143,452–493`, `third_party/litestream/replica.go:1448–1482,1540–1553,1590–1593`, `third_party/litestream/db.go:1416–1458,1844–1853,1979–1986`, `internal/lease/continuity.go:483–518,529–557,596–630`.

**Failure scenario**

1. An otherwise eligible row has no local database. Its replica contains a disconnected level-zero transaction 2, with no transaction 1 or snapshot.
2. Restore cannot build a chain starting at 1. It returns `ErrTxNotAvailable`, which the lease wrapper translates to `restored=false, err=nil`.
3. The start rule permits a fresh wake. The application creates no database. Placement supplies one.
4. Litestream can adopt transaction 2 as its position and write the full local image as transaction 3. A full-image check and successful upload establish that the pages were uploaded. They do not establish a restore chain starting at 1.
5. The next cold restore can still fail to find an initial transaction. A moved row refuses again despite the successful placement wake.

The proposed change also risks publishing an empty image into a lineage that already contains recoverable evidence.

**Fix** — Before placing, require positively empty replica and staging listings under the lease. Refuse ambiguous history, including a generation head. Use the existing checks in `internal/lease/check.go:460–493` and `internal/activator/seedfleet.go:44–73`. Add a cold-restore test with disconnected history and verify that no synthetic database is published.

## P2

### 6. Decision 1(a) — Opening once cannot guarantee completion before movement

**Invariant — Proactive opening must respect normal admission, bound its resource use and accurately report incomplete initialization.**

A queued wake provides no barrier against a drain, relabel or machine loss. The relabel worker selects destinations without checking for a saved copy. An unlabelled row is independently eligible on every box, and a successful wake publishes a takeover binding.

**Evidence** — `internal/console/fleetrelabel.go:234–281,678–693`, `internal/host/fleetbind.go:360–372,390–405`, `internal/activator/activator.go:2182–2258,2352–2361,6095–6119`, `internal/activator/wakeslots.go:9–31`, `internal/host/configbeforewake.go:282–329`, `internal/release/materialize.go:95–99`.

**Failure scenario** — A newly created instance has no promoted build, missing config, a hold or a failed seed. The pass cannot complete its wake. Retrying every sweep can repeatedly run initialization and compete with visitors. Serializing launches alone also leaves many instances resident for the default 15-minute idle window (`activator.go:146`). A drain can move the record while it waits.

**Fix** — Specify the pass as best effort unless movement explicitly waits for completion. Use normal admission and wake slots, skip held, disabled and ineligible rows, defer missing prerequisites, bound retries with backoff, coalesce with visitor wakes, and bound concurrent residency as well as launches. Define completion by a confirmed replica. Exclude ambiguous multi-box ownership.

### 7. INV-S — The stated coverage exceeds the placement path

**Invariant — Each serving path included in INV-S must establish the saved-copy condition.**

Planned and pinned stateful starts converge on step 5. Hold replacements create pinned waking entries. Ordinary probes and `carlos run` also use the wake machinery. Binary release commands do nothing in `releaseInWake`. These paths do not independently require another placement hook.

**Evidence** — `internal/activator/activator.go:3385–3421,3486–3507`, `internal/activator/swaphold.go:358–372`, `internal/activator/probewake.go:185–221`, `internal/activator/cmd.go:756–778`, `internal/activator/rootfsrelease.go:770–780`.

The claims path branches before this code. Its initial-empty restore writes only a generation marker, and publication can return success with the first durable root still pending. Recovery probes have their own awake transition.

**Evidence** — `internal/activator/activator.go:2695–2705`, `internal/activator/claimwake.go:619–643`, `internal/hostbox/restore.go:166–169,210–216`, `internal/host/claimwakeassembly.go:719–745`, `internal/activator/recoveryprobe.go:97–105,228–239`.

**Failure scenario** — A claims-enabled initial-empty wake can reach its healthy state without ever executing the proposed placement. Unit-backed routes also have inert restore and replication (`internal/activator/backend_unit.go:128–142,252–257`).

**Fix** — Scope INV-S expressly to the supported, activator-managed, nested, stateful binary wake with claims disabled. State the other paths' existing guarantees separately. Require a coverage test before extending the promise to claims.

### 8. What the owner sees — `--stateless` recovery depends on how the build is selected

**Invariant — The advertised recovery must reach the stateless branch before the failing restore.**

A verified planned, pinned or otherwise known stateless identity reaches `doStatelessWake` before `Acquire` and `Restore`. That recovery path is real. An unplanned wake with a stateful route projection can discover its new storage mode only after restore, which may already have refused.

**Evidence** — `internal/activator/activator.go:2935–2950,2976–2997,3095–3108,3212–3228`, `internal/activator/stateless.go:120–131,167–181`, `internal/release/adopt.go:1921–1927`, `internal/registry/registry.go:3282–3290`, `internal/console/appcopies.go:530–553,580–604`.

**Failure scenario** — A previously served instance retains a stateful projection and serving evidence. Swaps are off, there is no held identity, and adoption cannot seed its stateless projection. Shipping the stateless build changes the live link, but the next wake refuses in `Restore` before inspecting that link's storage declaration. A separate untied instance of the same app on a multi-box fleet can prevent publication altogether.

**Fix** — Test recovery with swaps on and off, fresh and previously served rows, holds, and an untied sibling. Resolve the verified live identity before restore wherever recovery is promised. State the publication floor, assignment and coordinator conditions in the advice.

### 9. What the owner sees — The config-refusal model can hide or misattribute the reason

**Invariant — A displayed refusal belongs to the current instance and assignment and accurately describes what the refusing box knows.**

The existing config report retains 100 hosts for up to 24 hours. The console folds fresh reports by hostname and returns a listed refusal before considering whether the current box is awake. Pinned pre-exec failures can suppress the ordinary member event.

**Evidence** — `internal/host/configguard.go:47–54,330–367`, `internal/console/apiinstances.go:722–743,760–777,1290–1299`, `internal/activator/swaphold.go:473–487`, `internal/activator/startrule.go:70–77,374–388`.

**Failure scenario** — A box reports `set_aside_copy`. The instance moves again, starts elsewhere or changes to stateless copies. The old box's still-fresh report can lead the healthy instance's reason column. A busy box can omit the refusal altogether. A `.partial` entry can also be empty, so its presence does not establish a recoverable database.

**Fix** — Bind the report to account, app, lifetime, fleet, box and assignment. Reject obsolete reports, suppress resolved refusals, expose truncation and stale/unknown status, and provide a per-instance lookup for omitted reasons. Map the typed refusal before ordinary wake-event suppression. Describe set-aside evidence without promising that a recoverable copy exists.

### 10. Decision 2 — Keeping the old box is not always possible

**Invariant — Recovery advice must distinguish preserving files during placement from retaining the machine that stores them.**

Managed removal terminates the machine after admission closes and workload counts reach zero. Confirmed box loss can also mean the machine is already gone.

**Evidence** — `internal/console/managedremove.go:21–35`, `internal/console/managedlost.go:26–29,63`, `internal/console/managedview.go:330–336`.

**Failure scenario** — The owner accepts a removal expecting to retrieve `./data/blobs` from the old box later. The removal completes and the machine is terminated.

**Fix** — State that placement itself leaves unrelated files alone, that they do not move, and that managed removal or loss can make them permanently unavailable. Give the warning before removal where recovery remains possible.

## P3

### 11. Problem and cases — Qualify the rootfs and upload guarantees

**Invariant — The case table describes the actual recovery conditions.**

A rootfs lifetime can still refuse after interrupted initialization. Its separately requested placeholder sync is best effort. Conversely, an ordinarily replicated placeholder does pass `CheckDB` because Litestream creates its own tables.

**Evidence** — `internal/activator/rootfsmarker.go:22–30,125–131`, `internal/activator/activator.go:3539–3544`, `third_party/litestream/db.go:1035–1045`, `internal/activator/rootfsdb_test.go:324–340`.

**Failure scenario** — An operator reads “ran on this release” as sufficient evidence of a restorable copy, including interrupted initialization or a failed wake.

**Fix** — Say “completed a covered wake with a confirmed first upload.” Keep the rootfs marker refusal explicit.

The ordinary new-file replication path otherwise checks out. An absent database cannot establish continuity, so replication forces a full image and waits for upload. A failed upload now fails a database-free wake that previously succeeded. That availability cost follows from INV-S and should be stated explicitly (`internal/lease/continuity.go:261–272,308–313,476–501`, `internal/lease/lease.go:460–486`, `internal/activator/activator.go:3502–3506`).

## Round 1 disposition

| R1 | Disposition |
|---|---|
| 1. Fleet record CAS | Gone with the cut. |
| 2. Old writer preserves birth evidence | Replaced by the stale local placeholder in P1-1. |
| 3. Stateless execution bypasses consumption | Gone with the cut. Stateless recovery has a separate selection issue in P2-8. |
| 4. Incomplete disk coverage | Replaced by live-directory placement in P1-3 and the acknowledged sibling-file consequence in P2-10. |
| 5. Same-box disk continuity | Gone with the cut. |
| 6. Storage-location reuse | The evidence tuple is gone. An older synthetic replica can still mask later unsaved writes as in P1-2. |
| 7. Incomplete writer termination proof | Gone with the cut. Live placement introduces a different writer race in P1-3. |
| 8. Replica checks and release ordering | Replica ambiguity still applies in P1-5. Evidence release ordering is gone. |
| 9. Failed acquisition destroys proof | Gone with the cut. |
| 10. Owner-visible reasons | Still applies in P2-8 and P2-9. |
| 11. Rootfs and never-opened promises | Still applies in P2-6 and P3-11. |

**NOT READY** — P1s 1–5. Stale placeholders can outrank real data, synthetic replicas can conceal the first unsaved writes, live placement races application files, unreadable manifests can permanently suppress initialization, and disconnected replica history can survive a successful upload.