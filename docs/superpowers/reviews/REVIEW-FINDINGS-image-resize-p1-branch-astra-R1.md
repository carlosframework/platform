# Edge image resize plan 1 — branch review R1

Reviewer: Astra
Commit: `b692ea02c880dc8f87cfae33a7cbf88ce7d3c982`
Diff: `origin/main...b692ea02c880dc8f87cfae33a7cbf88ce7d3c982`
Budget: whole-branch round 1 of 3.

Read-only source review. No builds, tests, edits or external writes were performed. The task-level reviews and fixed decisions in the brief were respected.

## Findings

### P1-1 — The previous console drops image keys during ordinary record updates

**Fault family:** mixed-version preservation of authoritative image-key state.

The branch adds `Record.ImageKeys` at `internal/provision/provision.go:246`, but the previous release’s typed record writers do not preserve unknown fields.

Verified against `origin/main`:

- Its `Record` has no `ImageKeys` field.
- `DecodeRecord` unmarshals into that typed struct (`internal/provision/maintenance.go:72`).
- `updateRecordSeeding` marshals the struct and writes it back (`origin/main:internal/provision/provision.go:1208`; equivalent current code at `internal/provision/provision.go:1215`).
- `AdvanceRecordSequence` preserves fields from the replacement body, not fields omitted from the original record (`internal/provision/record_sequence.go:83`).

**Failure scenario:** the new console installs image keys, then the previous console handles an asset purge. The purge calls `SetRecordAssetGen` (`internal/console/apiassets.go:100`), which uses the typed update path (`internal/provision/assetgen.go:87`). That successful write silently removes `image_keys`. The new agent subsequently converges the absence onto the route (`internal/provision/imagekeys.go:159`), and signed URLs fail authorization. The app’s authoritative key-state object still contains its key.

This violates the brief’s explicit requirement that the previous box or console release does no harm to keyed records.

**Fix:** establish and enforce a compatibility release boundary before publishing image keys. The compatible record writers must preserve unknown fields through ordinary updates; the immediately preceding supported release must contain that behavior. Updating only this branch’s writer cannot repair an already-running old console. Add a compatibility fixture using the previous release’s actual record decode/update path, including an asset purge followed by new-agent convergence.

### P2-1 — Image counters move to another app when a host changes owners

**Fault family:** image-meter ownership attribution.

`UsageMeter.RecordImageTransform` stores counters by host and calls `SetOwner` before incrementing them (`internal/edge/usagemeter.go:148`). `SetOwner` resets the rate-limit counters when ownership changes, but retains image counters (`internal/usage/edge.go:139`). The persisted hourly merge repeats this behavior and adds image counters into the relabelled row (`internal/usage/edge.go:189`).

**Failure scenario:** app A performs transforms, then the same host is reassigned to app B during the flush interval or persisted hour. B’s traffic relabels the row while retaining A’s transforms and time. The economics sweep attributes those counters to B’s account (`internal/console/economicspass.go:548`). B can consequently receive image meters despite performing no image jobs.

The older request counters explicitly accept this modelling limitation. Task 12 and this review brief require image jobs to belong to the correct app.

**Fix:** retain image deltas under an owner-qualified key through both the in-memory flush and persisted aggregation. Preserve both owners’ counts; merely resetting the counters loses completed jobs. Cover ownership changes both before flushing and between two flushes in the same hour.

### P2-2 — The unsigned-URL warning treats unknown instances as confirmed refusals

**Fault family:** truthful CLI conclusions from incomplete status.

`unsignedRefused` skips instances whose sizes are unknown and returns true when any remaining known instance rejects the URL (`images_cli.go:309`). It also ignores status truncation. The resulting message says “servers will refuse it” (`images_cli.go:324`).

**Failure scenario:** one instance declares `[48]`, another has unknown sizes, and the user requests width 80. The function announces refusal even though the unknown instance may declare 80. A truncated listing can omit an instance that would answer for the same reason.

Task 14’s Built section permits the notice only when the console says **no instance would answer**. The mixed known/unknown expectation in `images_cli_test.go:362` currently encodes the wrong behavior.

**Fix:** treat unknown sizes and truncated listings as inconclusive for size-based refusal. Emit the notice only from complete evidence that every instance refuses, or from an option combination independently forbidden for every unsigned request. Update the mixed-status test and add a truncated-status case.

### P2-3 — The mixed-load acceptance test cannot establish its admission bounds

**Fault family:** acceptance evidence for bounded worker admission.

`TestImageE2EAdmissionUnderMixedLoad` sends all resizable requests through one app’s signed bucket (`internal/edge/image_e2e_test.go:457`). That bucket has burst 20 and refill 5/s (`internal/edge/imageadmit.go:22`), and tokens are taken before requests enter the waiter queue (`internal/edge/imageadmit.go:115`). With a two-second queue lifetime, this workload does not exercise the 64-waiter boundary.

The test samples waiting only inside the helper callback and checks only that the observed maximum is below the limit (`internal/edge/image_e2e_test.go:441`, `:471`). Removing the waiter-cap check would still satisfy this test.

Its worker counter also ends when that callback returns (`internal/edge/image_e2e_test.go:438`), before the stub writes its response and closes the worker connection (`internal/imagewire/imagewiretest/stub.go:158`, `:164`, `:118`). It therefore measures callback overlap rather than complete worker lifetimes.

**Failure scenario:** a regression removes the queue cap, or releases admission before worker exit. This acceptance test can remain green while the behavior it claims to verify is broken.

**Fix:** use controlled barriers to hold every slot, enqueue enough independently admitted requests to reach 64 waiters, and prove that the next request is refused while the existing waiters remain queued. Use enough app buckets to avoid token throttling masking the queue limit. Count worker lifetime through connection closure, including a worker whose response is complete but whose exit is deliberately delayed.

## Root-read census

Reviewed against the proposal card, claims file and overlay. The following decisions cover all **40 ordinary units, the quiet unit, the schema change and 11 envelopes**.

These approvals concern the recorded read classifications and root-authority boundary. They do not waive the functional findings above. No newly introduced root decision consumes the image key material, and no reviewed change introduces a tenant-selected root filesystem path or command.

Unless stated otherwise, `legacy` below means the proposed frozen `legacy / accepted-legacy` disposition.

### Existing units with changed bodies

| Unit and source evidence | Verdict | Reason |
|---|---|---|
| `cli.go:2565` — `runShip` | **APPROVE — legacy** | Adds validated image sizes to the existing manifest construction. Existing caller-side reads remain; no new root input. |
| `deploy.go:273` — `runDeploy` | **APPROVE — legacy** | Asset flag handling moves into the helper and carries saved sizes through the existing configuration path. No new read in this unit. |
| `internal/edge/assetcatch.go:570` — `Edge.leadAssetFill` | **APPROVE — legacy** | Fill execution is extracted for reuse; source acquisition and serving remain through the existing cache/proxy boundary. |
| `internal/edge/assetserve.go:41` — `serveAssetEntry` | **APPROVE — legacy** | Existing cache-entry read remains. New header filtering narrows what stored app responses may publish. |
| `internal/edge/edge.go:1130` — `Edge.Reload` | **APPROVE — legacy** | Changes response modifiers on existing forward, fleet, replica and link arms; does not change their destination selection. |
| `internal/edge/ratelimit.go:126` — `Edge.rateAdmit` | **APPROVE — legacy** | Uses the canonical source path for image requests; existing route-policy reads retain their purpose. |
| `internal/host/agent.go:1336` — `runAgent` | **APPROVE — authority B,C,D,F** | Passes fixed helper configuration into post-serving cache arming. Existing root-related obligations are unchanged. |
| `internal/host/assetpolicy.go:314` — `assetPolicy.decide` | **APPROVE — authority F,J1** | Sizes come from the same verified manifest reads as asset paths; existing owner, freshness and serving checks remain. |
| `internal/provision/reconcile.go:638` — `RouteFor` | **APPROVE — authority C,E3** | Adds canonical sealed-key text to the route at line 648. Root callers carry it as data without opening it or deriving authority from it. |
| `internal/registry/registry.go:4172` — `Registry.Fingerprint` | **APPROVE — legacy** | Includes nonempty key-column data in reload detection. Empty values preserve the previous digest behavior. |
| `internal/registry/registry.go:1638` — `upsertRoute` | **APPROVE — legacy** | The conflict expression at line 1695 preserves keys only for unchanged tenancy; another owner takes the incoming value. No new read category. |

### New units

| Unit and source evidence | Verdict | Reason |
|---|---|---|
| `internal/edge/assetcatch.go:285` — `Edge.localAssetHost` | **APPROVE — legacy** | Accounts for the route reads extracted from `localAssetCatch`; existing forward, kind, password and import exclusions remain. |
| `internal/edge/cookiescope.go:115` — `Edge.boxResponseModifier` | **APPROVE — legacy** | Passes the existing route to the response modifier and restores the trusted box’s image header only on the specified response path. |
| `internal/edge/guard.go:263` — `guardServedPath` | **APPROVE — legacy** | Uses the resolved route and existing guard policy; adds source-path enforcement without a new state source. |
| `internal/edge/imagearm.go:40` — `Edge.EnableImageResize` | **APPROVE — legacy** | Installs one in-memory admission and key cache. Scanner `Open` sites refer to the key-opening callback, not filesystem opens. |
| `internal/edge/imagearm.go:62` — `Edge.retainImageKeys` | **APPROVE — legacy** | Reads the existing registry list and evicts unused in-memory envelopes. A failed list preserves the cache. |
| `internal/edge/imagearm.go:13` — `type ImageResizeConfig` | **APPROVE — legacy** | `Open` declares a callback field; it performs no file access. |
| `internal/edge/imagehelper.go:69` — `Edge.runImageJob` | **APPROVE — legacy** | Opens a store-selected cache entry and exchanges bounded data with the configured fixed helper socket as the service user. No request-selected filesystem path. |
| `internal/edge/imagehelper.go:249` — `imageSourceReader.Read` | **APPROVE — legacy** | Reads only the already-open source and records its error. |
| `internal/edge/imagehelper.go:196` — `requireImageEnd` | **APPROVE — legacy** | Performs the bounded socket-end check through the worker’s exit judge; opens no path. |
| `internal/edge/imagekeys.go:77` — `imageKeyCache.keys` | **APPROVE — legacy** | Uses only envelopes currently carried by the resolved route; cache identity includes owner and envelope identity. |
| `internal/edge/imagekeys.go:121` — `liveImageKeyIDs` | **APPROVE — legacy** | Traverses supplied route values in memory to identify retained envelopes. |
| `internal/edge/imagekeys.go:61` — `routeImageKeys` | **APPROVE — legacy** | Strictly decodes the route’s key column and derives binding from that route’s account and app. Bad data supplies no keys. |
| `internal/edge/imageserve.go:197` — `Edge.makeImage` | **APPROVE — legacy** | Uses existing cache acquisition, admission and helper boundaries; passes the resolved route to the meter. No root-owned source is introduced. |
| `internal/edge/imageserve.go:67` — `Edge.serveImageLocal` | **APPROVE — legacy** | Uses the selected route, asset-policy identity, bound keys and plan gate. Source-fill rate admission remains in `imagesource.go`; no additional root read. |
| `internal/edge/imageserve.go:324` — `imageResizable` | **APPROVE — legacy** | Reads at most the format prefix from a store-selected cache entry; performs no image decode in the edge. |
| `internal/edge/imageworker.go:58` — `imageWorker.Read` | **APPROVE — legacy** | Reads the existing helper connection and records exit evidence. No path selection or separate exit judge. |
| `internal/edge/usagemeter.go:148` — `UsageMeter.RecordImageTransform` | **APPROVE — legacy** | Reads supplied route ownership and host fields into in-memory counters. P2-1 concerns attribution, not an omitted root read. |
| `internal/host/imagearm.go:60` — `armEdgeImageResize` | **APPROVE — legacy** | Loads the agent’s existing secret-key configuration, probes the fixed socket off the bind path and hands off only while not stopping. |
| `internal/host/imagearm_linux.go:13` — `imageWorkerUnits` | **APPROVE — legacy** | Executes the fixed `systemctl list-units` query with a bounded context; output only restricts admission. |
| `internal/imageurl/sign.go:34` — `NewKey` | **APPROVE — legacy** | The two reads are `crypto/rand.Read`; no caller-selected file or root authority. |
| `internal/provision/imagekeys.go:159` — `convergeImageKeys` | **APPROVE — legacy** | Compares the existing key column and converges validated record data through the narrow setter, including clearing it. P1-1 remains a compatibility defect. |
| `internal/registry/imagekeys.go:11` — `Registry.SetImageKeys` | **APPROVE — legacy** | Uses the established remote transport or a parameter-bound update of one column; excludes forward rows and checks for a match. |

### Changed reads, sites, quiet unit and schema

| Unit and source evidence | Verdict | Reason |
|---|---|---|
| `internal/registry/forward.go:209` — `Route.InertForward` | **APPROVE — legacy** | The added `ImageKeys` read at line 222 strengthens inert-forward validation. |
| `internal/registry/registry.go:1772` — `routeArgs` | **APPROVE — authority E3** | Adds one bound SQL value at line 1785. Existing transport and authority obligations remain. |
| `internal/registry/registry.go:1185` — `scanRoute` | **APPROVE — legacy** | Scans the additive column into the route at line 1198; it is not acted on here. |
| `internal/registry/remote_dispatch.go:395` — `Registry.dispatchRemote` | **APPROVE — hint E2** | Dispatches the new host/key arguments to the narrow setter through the existing registry-child boundary. |
| `internal/edge/demo_traffic.go:127` — `Edge.serveDemoTraffic` | **APPROVE — legacy** | The whole-route guard use moves to the shared helper; serving-check order is retained. |
| `internal/edge/edge.go:2430` — `Edge.ServeHTTP` | **APPROVE — legacy** | Guard reads move to the helper; the image hook respects linked-request exclusion and existing admission. No new direct root-state read. |
| `internal/provision/reconcile.go:972` — `convergeOwned` | **APPROVE — legacy** | Passes the already-read row to `convergeImageKeys` at line 1095. Ownership selection is unchanged. |
| `internal/edge/assetcatch.go:271` — `Edge.localAssetCatch` | **APPROVE — quiet retirement** | Its direct route reads moved to `localAssetHost`. The function remains declared; the quiet disposition correctly does not assert absence. |
| `internal/registry/registry.go:799` — registry schema | **APPROVE — schema repin** | Adds `image_keys TEXT DEFAULT ''`; no migration rewrites existing rows. Forward-column classification is also updated. |

### Re-pinned envelopes

| Envelope | Verdict | Changed behavior and source evidence |
|---|---|---|
| `.` | **APPROVE** | Reviewed image CLI/API calls, status rendering, flag/config persistence and ship/deploy manifest propagation. Signing uses the caller’s environment in memory; no new privileged read. Anchors: `images_cli.go:288`, `cli.go:2565`, `deploy.go:273`. P2-2 remains. |
| `internal/appconfig` | **APPROVE** | Adds only fingerprint-shape validation, explicitly not identity verification: `fingerprint.go:33`. |
| `internal/economics` | **APPROVE** | Excludes both image meters from priced/free-tier usage decisions: `compute.go:153`. |
| `internal/edge` | **APPROVE** | Reviewed the image path, helper protocol, admission, key cache, shared flights, gate integration and header boundaries. Cache reads remain store-selected; helper access remains service-side. Anchors: `imageserve.go:67`, `imagehelper.go:69`, `imagearm.go:40`, `cookiescope.go:115`. P2-1 and P2-3 remain. |
| `internal/host` | **APPROVE** | Reviewed manifest declaration propagation, cache arming, bound key opener and unit-count extraction. Arming starts after serving; systemd arguments and socket are fixed. Anchors: `agent.go:1336`, `assetpolicy.go:314`, `imagearm.go:60`, `imagekeyopener.go:12`, `imagearm_linux.go:13`. |
| `internal/imageurl` | **APPROVE** | Accept negotiation adds pure parsing; existing signing and grammar introduce no root authority. `sign.go:34` accounts for random reads newly entering scope. |
| `internal/imagewire` | **APPROVE** | Wire parsing, bounded framing and slot configuration do not select files, launch processes or dial sockets. The socket-serving stub is test support. Anchors: `wire.go`, `slots.go`, `imagewiretest/stub.go:96`. |
| `internal/provision` | **APPROVE** | Reviewed key validation/encoding, typed record setter and both route-convergence paths. Root carries sealed data without opening it. Anchors: `imagekeys.go:120`, `imagekeys.go:159`, `reconcile.go:648`. P1-1 blocks functional readiness. |
| `internal/registry` | **APPROVE** | Reviewed schema, scanning, inserts/conflicts, remote dispatch, fingerprints and forward restrictions. Values remain bound SQL data and tenancy changes do not inherit old keys. Anchors: `registry.go:799`, `registry.go:1695`, `imagekeys.go:11`, `remote_dispatch.go:395`. |
| `internal/release` | **APPROVE** | Adds optional manifest sizes and bounded validation alongside asset paths; no new storage access. Anchor: `assets.go:42`. |
| `internal/usage` | **APPROVE** | Adds optional counters, meter names and aggregation. No new root read or priced meter. Anchors: `edge.go:54`, `edge.go:199`, `usage.go:46`. P2-1 remains. |

## Record-write census

Reviewed `internal/provision/edge_image_resize_1_census_test.go`, including all seven repins and five new entries.

| Entry and source evidence | Verdict | Reason |
|---|---|---|
| `internal/console/apiassets.go:187` — `Server.handleAPIAssetsStatus` | **APPROVE — repin** | Adds sizes and key IDs to the response from existing records/reports/manifests; does not write instance records. |
| `internal/console/domainattach.go:131` — `Server.attachDomainAs` | **APPROVE — repin** | Creates the record without keys, then applies current state under the app lock at line 339. |
| `internal/console/hostsused.go:820` — `Server.createRecordMarkedLocked` | **APPROVE — repin** | Applies current image state after record creation at line 867; no prepared keyed create is introduced. |
| `internal/console/lifetimes_create.go:502` — `Server.allocRecordLocked` | **APPROVE — repin** | Fresh publication applies current state; an already-landed allocation selects the convergence path at line 541, including clearing retired keys. |
| `internal/console/linkedpolicy.go:212` — `linkedPolicies` | **APPROVE — repin** | Explicitly refuses all three image-key doors for linked access; writes no record. |
| `internal/console/routedecls.go:805` — `routeDecls` | **APPROVE — repin** | Registers the three CLI doors with Operate permission; no direct record write is added here. |
| `internal/edge/demo_traffic.go:127` — `Edge.serveDemoTraffic` | **APPROVE — repin** | Shared guard extraction only; no record write. |
| `internal/provision/imagekeys.go:120` — `SetRecordImageKeys` | **APPROVE — record-writer** | Correctly inventories the typed setter and `updateRecord` path. Validates keys, changes only that typed field, skips unchanged values and never creates missing records. |
| `internal/console/apiimages.go:204` — `Server.setRecordImageKeys` | **APPROVE — record-writer** | Correctly inventories its call to the provision setter. Fresh keyless records avoid an unnecessary clearing write. |
| `internal/console/apiimages.go:193` — `Server.applyImageKeysLocked` | **APPROVE — record-writer** | Reads current app state while the caller holds the app lock and passes it to the sole setter. |
| `internal/console/apiimages.go:224` — `Server.publishedImageKeysLocked` | **APPROVE — record-writer** | Reads current state after keyless publication and invokes the setter; failure leaves the published record standing as specified. |
| `internal/console/apiimages.go:165` — `writeImageKeyState` | **APPROVE — nonrecord** | Its Put and conditional delete target the app key-state object, not an instance record; classification is correct. |

The current source’s writer inventory is complete for these changes. It does not establish mixed-version preservation by the previous release; that is P1-1.

One P1 blocks the branch. The three P2 fixes do not independently justify another review round. Any revised census or changed security, termination or production-storage behavior remains within this branch’s existing round budget.

**NOT READY**
