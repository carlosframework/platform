# Edge image resize plan 1 — branch review R2

Reviewer: Astra
Commit: `10a6b0ca6eb391b2cedf25c6ea0262f900eac427`
Diff: `b692ea02c880dc8f87cfae33a7cbf88ce7d3c982..10a6b0ca6eb391b2cedf25c6ea0262f900eac427`
Budget: round 2 of at most 3.

Read-only source review. No builds, tests, edits or external writes were performed. Reads outside the round’s diff were limited to checking findings and dispositions.

## P1

None.

**R1 P1-1 is withdrawn under the corrected brief.** The spec’s mixed-fleet promise concerns edge serving (`2026-11-10-edge-image-resize-design.md:295`, `:568`). Plan 2 now requires every console and direct bucket writer to be upgraded before minting keys and specifies recovery after rollback (`2026-11-10-edge-image-resize-plan-2-engine.md:261`, `:290`).

The original data-loss observation remains true, but losing record keys converges the route to no keys (`internal/provision/imagekeys.go:159`). It does not restore a retired key. The ensure operation retains the existing authoritative key and fans it out again (`internal/console/apiimages.go:431`, `:463`). I found no fail-open or irreparable case supporting the original P1.

## P2

### P2-1 — The replacement queue test still depends on short wall-clock windows

**Fault family:** reliable acceptance evidence for bounded worker admission; continuation of Astra R1 P2-3.

**Evidence:** `internal/edge/image_e2e_test.go:487` starts 64 real admission waits, then waits for all 64 to coexist at `:494`. Each admission starts a real two-second timer (`internal/edge/imageadmit.go:130`) and can leave independently. The test subsequently requires the visitor request to finish within one second (`internal/edge/image_e2e_test.go:497`) and all original waiters still to exist (`:500`).

That visitor request also acquires its initially uncached source before reaching admission (`internal/edge/imageserve.go:204`, `:224`).

**Failure scenario:** on a loaded CI worker, early waiters expire before the last goroutines enter, or while the source fill and visitor request run. The test fails despite correct admission behavior. Its ten-second polling allowance cannot restore waiters that already left.

The new test would detect removal of the queue cap, which fixes the original coverage gap, but introduces scheduler-dependent failure into that evidence.

**Fix:** control admission time and waiter expiration through a test seam, populate the source before filling the queue, and synchronize on refusal while the original waiters remain held. Assert queue membership and refusal without a one-second performance threshold; use a generous timeout only as a deadlock watchdog.

### P2-2 — The new CLI cases do not prove that the advisory check never prompts

**Fault family:** advisory URL checking must not read interactive input; remaining regression coverage for Fable R1 P2-1.

**Evidence:** the new several-account and several-app cases force terminal mode but assert only a nil command error and URL-only stdout (`images_cli_test.go:228`, `:237`). They neither replace `chooserIn` nor inspect prompting.

With `sess.noPrompt = true` removed from `images_cli.go:169`, the chooser would write its prompt to the redirected stderr and read stdin. On EOF, both choosers return an error (`account_choose.go:102`, `:144`); `runImagesURL` prints that advisory error and still returns nil (`images_cli.go:148`, `:153`). The new assertions therefore still pass in CI with EOF stdin.

**Failure scenario:** a regression restores prompting. These cases stay green, while an interactive user’s URL command waits for an answer after printing its URL.

**Fix:** install a test reader as `chooserIn` that records and fails any read, with cleanup restoring it. Exercise both ambiguous-account and ambiguous-app cases and assert zero reads. Retain the stdout assertion.

## P3

None added within this round’s scope. Existing follow-ups remain follow-ups.

## Disposition of the six fixes

| R1 finding | R2 disposition |
|---|---|
| Astra P2-1 — meter ownership | **Closed under the explicitly revised requirement.** `EdgeRow.SetOwner` clears both image counters (`internal/usage/edge.go:144`); in-memory recording and persisted aggregation both use it (`internal/edge/usagemeter.go:151`, `internal/usage/edge.go:195`). The new test at `internal/usage/edge_test.go:212` fails without the reset. Dropping the previous owner’s counters is accepted here; image meters remain unpriced. |
| Astra P2-2 — unsigned refusal notice | **Closed.** Unknown sizes and truncated listings no longer prove size-based refusal; independently forbidden options still do (`images_cli.go:320`). Regression cases cover mixed unknown/refused status and truncation (`images_cli_test.go:383`, `:386`). |
| Astra P2-3 — admission evidence | **Coverage corrected, with R2 P2-1 remaining.** The new test reaches the queue boundary. Existing `TestJobHandsExitProofToAdmission` and `TestNoEOFReportsUnproven` cover retained slots and a complete response whose worker does not exit (`internal/edge/imageadmit_test.go:613`, `internal/edge/imagehelper_test.go:576`). |
| Fable P2-1 — stdout and prompting | **Implementation corrected, with R2 P2-2 remaining.** Resolution output goes to stderr, and both choosers honor `noPrompt` (`images_cli.go:161`, `apimode.go:560`, `:655`). Invalid account IDs are rejected before printing the URL. |
| Fable P2-2 — helper dial mismatch | **Closed.** Arming now uses `unixdial.Checked` (`internal/host/imagearm.go:107`), matching jobs. The symlink regression at `internal/host/imagearm_test.go:246` would arm under the former plain dial and therefore fail. |
| Fable P2-3 — slow-exit test deadline | **Closed.** Reply and exit deadlines are separate (`internal/host/imagearm.go:112`, `:125`). The test gives the reply one minute and shortens only the deliberately exhausted exit wait (`internal/host/imagearm_test.go:320`). |

These are source-based assessments of the assertions, not claims that tests were run.

## Root-read census

**APPROVE the revised proposal.** R1 approvals and their source evidence carry forward for unchanged units. The overlay retains the same inventory and dispositions.

The two revised units remain sound:

- **`runAgent` — APPROVE, authority B,C,D,F.** It passes the existing agent context into cache arming (`internal/host/agent.go:1336`). Cache opens remain under the existing `OnServing` callback; image probing remains last (`internal/host/cachearm.go:60`, `:74`). No new root read or authority is introduced.
- **`armEdgeImageResize` — APPROVE, legacy / accepted-legacy.** The revised claim includes checked dialing. The fixed helper path remains unchanged; `unixdial.Checked` narrows eligible peers, and shutdown handoff remains in place (`internal/host/imagearm.go:21`, `:90`, `:107`). The `Open` site remains a callback field.

The following table explicitly carries forward every other ordinary unit’s R1 verdict. All listed units receive **APPROVE** individually, with their unchanged R1 bases.

| File | Units | Disposition |
|---|---|---|
| `cli.go` | `runShip` | legacy |
| `deploy.go` | `runDeploy` | legacy |
| `internal/edge/assetcatch.go` | `Edge.leadAssetFill`; `Edge.localAssetHost` | legacy |
| `internal/edge/assetserve.go` | `serveAssetEntry` | legacy |
| `internal/edge/edge.go` | `Edge.Reload`; `Edge.ServeHTTP` | legacy |
| `internal/edge/ratelimit.go` | `Edge.rateAdmit` | legacy |
| `internal/edge/cookiescope.go` | `Edge.boxResponseModifier` | legacy |
| `internal/edge/guard.go` | `guardServedPath` | legacy |
| `internal/edge/imagearm.go` | `Edge.EnableImageResize`; `Edge.retainImageKeys`; `type ImageResizeConfig` | legacy |
| `internal/edge/imagehelper.go` | `Edge.runImageJob`; `imageSourceReader.Read`; `requireImageEnd` | legacy |
| `internal/edge/imagekeys.go` | `imageKeyCache.keys`; `liveImageKeyIDs`; `routeImageKeys` | legacy |
| `internal/edge/imageserve.go` | `Edge.makeImage`; `Edge.serveImageLocal`; `imageResizable` | legacy |
| `internal/edge/imageworker.go` | `imageWorker.Read` | legacy |
| `internal/edge/usagemeter.go` | `UsageMeter.RecordImageTransform` | legacy |
| `internal/edge/demo_traffic.go` | `Edge.serveDemoTraffic` | legacy |
| `internal/host/assetpolicy.go` | `assetPolicy.decide` | authority F,J1 |
| `internal/host/imagearm_linux.go` | `imageWorkerUnits` | legacy |
| `internal/imageurl/sign.go` | `NewKey` | legacy |
| `internal/provision/reconcile.go` | `RouteFor` | authority C,E3 |
| `internal/provision/reconcile.go` | `convergeOwned` | legacy |
| `internal/provision/imagekeys.go` | `convergeImageKeys` | legacy |
| `internal/registry/imagekeys.go` | `Registry.SetImageKeys` | legacy |
| `internal/registry/forward.go` | `Route.InertForward` | legacy |
| `internal/registry/registry.go` | `Registry.Fingerprint`; `upsertRoute`; `scanRoute` | legacy |
| `internal/registry/registry.go` | `routeArgs` | authority E3 |
| `internal/registry/remote_dispatch.go` | `Registry.dispatchRemote` | hint E2 |

“Legacy” retains the recorded `accepted-legacy` basis.

- **`Edge.localAssetCatch` quiet retirement — APPROVE.** Unchanged since R1.
- **Registry schema repin — APPROVE.** Unchanged since R1.

### Envelopes

| Envelope | Verdict and basis |
|---|---|
| `.` | **APPROVE.** Reviewed advisory output, account validation, refusal calculation and chooser gating. No new privileged read or write. |
| `internal/appconfig` | **APPROVE.** Unchanged; R1 basis retained. |
| `internal/economics` | **APPROVE.** Unchanged; image meters remain unpriced. |
| `internal/edge` | **APPROVE.** Production source unchanged in R2; test changes introduce no authority. |
| `internal/host` | **APPROVE.** Context propagation, checked dialing and split deadlines preserve the fixed socket and post-serving handoff boundaries. |
| `internal/imageurl` | **APPROVE.** Unchanged; R1 basis retained. |
| `internal/imagewire` | **APPROVE.** Unchanged; R1 basis retained. |
| `internal/provision` | **APPROVE.** Inventory and dispositions retained; revised claims match the two changed units. |
| `internal/registry` | **APPROVE.** Unchanged; R1 basis retained. |
| `internal/release` | **APPROVE.** Unchanged; R1 basis retained. |
| `internal/usage` | **APPROVE.** Owner changes discard image counters before adding the incoming owner’s delta; no new storage access or root input. |

**Group-name census repin — APPROVE.** `internal/host/group_names_test.go:642` renews `Edge.Reload`’s fingerprint for the reviewed response-modifier changes. The tunnel arm retains `responseModifier` (`internal/edge/edge.go:1395`); the changes derive no host or group name.

The proposal and chain reference seal `9ae82f357cb9a1436d0299c502eaac4a0555fbf9f3a4f07f6b30e279408cafb1`. Census validation was not executed.

## Record-write census

All twelve entries in `internal/provision/edge_image_resize_1_census_test.go` and their source units are unchanged in this round. Each R1 verdict remains **APPROVE**:

| Entries | Verdict |
|---|---|
| `Server.handleAPIAssetsStatus`; `Server.attachDomainAs`; `Server.createRecordMarkedLocked`; `Server.allocRecordLocked`; `linkedPolicies`; `routeDecls`; `Edge.serveDemoTraffic` | **APPROVE — seven repins**, unchanged classifications and bases. |
| `SetRecordImageKeys`; `Server.setRecordImageKeys`; `Server.applyImageKeysLocked`; `Server.publishedImageKeysLocked` | **APPROVE — four record-writers**, unchanged call paths and lock requirements. |
| `writeImageKeyState` | **APPROVE — nonrecord**, unchanged app-state object target. |

No P1 remains. Apply the two P2 test fixes without reopening the branch review; this round ends the review under the stopping rule.

**READY AFTER FIXES**
