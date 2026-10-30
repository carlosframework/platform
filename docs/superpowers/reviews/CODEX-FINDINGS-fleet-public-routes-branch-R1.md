Reviewed `e9d74dac8000dea85742e0acf7fd74e2ccfc8da7`, round 1 of 3. **One P1 and one P2.** No files changed. `GOCACHE` remained unset.

Focused Go tests could not start because the read-only sandbox prevented creation of Go’s work directory under the existing `TMPDIR`. The findings below are source-verified; the fingerprint collision was additionally reproduced in memory with SQLite.

**Findings**

1. **P1 — Forward-row changes can leave the edge serving its previous routing map indefinitely.**

   **Evidence:** [PutForward’s conflict update](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-public-routes/internal/registry/forward.go:247) changes `Account`, `App` and other declared fields without replacing the row. The [edge fingerprint SELECT](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-public-routes/internal/registry/registry.go:3813) omits `Host`, `Kind`, `Account` and `App`. [Watch skips Reload when that fingerprint is unchanged](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-public-routes/internal/edge/edge.go:2853).

   **Failure scenarios:** After a fleet-owner change, Reload can refuse the old account’s row, then miss PutForward’s account-only correction, leaving the new owner unreachable. Separately, deleting the highest-rowid forward row and inserting another hostname before the next poll can reuse its rowid. With matching placement, channel and limits, the fingerprint remains identical: the retired hostname stays in the edge map and the new hostname never appears. Forward rows have no hostname-bearing socket or database path to distinguish them.

   An in-memory SQLite reproduction using the exact production SELECT confirmed identical fingerprint inputs for both hostname replacement with reused rowid and account/app-only rewriting.

   **Concrete fix:** Include route identity and every input that can change fleet admission in the fingerprint. Add regressions using the production registry writers for account-only correction and delete/reinsert with rowid reuse; verify watcher-driven convergence without explicitly calling Reload.

   **Invariant / fault family:** Every routing or ownership change must invalidate the serving snapshot; retirement must remove the old name.

2. **P2 — C08 suppresses the held-host explanation for rows that do not serve the record’s fleet.**

   **Evidence:** [forwardHeldReason](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-public-routes/internal/console/apiinstances.go:284) treats every forward row as satisfactory at lines 289–291. Its legacy-row exception at lines 293–294 checks only app, region and raw account. It omits readiness, sidecar status, explicit `Tunnel` dispatch and the fleet-owner judgment used by [FleetArmVerdict](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-public-routes/internal/edge/fleetforward.go:133).

   **Failure scenarios:** A same-app legacy row with an explicit tunnel to another destination gets no C08 explanation. Neither does a failed legacy row, an owner-refused legacy row, or a forward row belonging to another fleet/app/account that remains during a collision.

   **Concrete fix:** Expose the actual positive fleet-dispatch result from the shared decision and use it here. Suppress C08 only for a matching row actually served toward the record’s fleet. Test the explicit-tunnel, owner-refusal and mismatched-forward cases.

   **Invariant / fault family:** All consumers use one fleet-dispatch decision. This is the Task 6 family already identified in the brief; another local eligibility patch would preserve the duplication.

No additional P3 findings beyond the deferred list.

**Deferred-minor triage**

| Item | Triage |
|---|---|
| Task 1: isolate the membership subquery’s fleet condition | **follow-up** — current SQL is correctly fleet-scoped; add the same-label foreign-active/home-detached witness. |
| Task 2: check PutForward’s kept-column update list | **follow-up** |
| Task 2: test `dns_checked_at` preservation | **follow-up** |
| Task 2: reject empty Host/non-fleet Region in PutForward | **follow-up** — serving already refuses these shapes. |
| Task 2: sentinel for non-forward input | **follow-up** |
| Task 2: 51-versus-50 forbidden-field count | **follow-up** |
| Task 5: assert upgrade-context cancellation | **follow-up** |
| Task 5: weak upgrade assertions and box-side upgrade exemption | **follow-up** — retain #471’s stated scope. |
| Task 5: plain HTTP plan-throttle integration test | **follow-up** |
| Task 5: mutation-test box-side throttle/tracking exemptions | **follow-up** |
| Task 5: overlong rate-limit comment | **follow-up** |
| Task 11: partial eligibility copy in C08 | **must fix before merge** — finding 2. |
| Task 11: every forward row treated as satisfactory | **must fix before merge** — finding 2. |
| Task 11: stale comment, duplicate placement loop, long comment | **follow-up** |
| Task 11: buildvcs/timeout report noise | **follow-up** |
| Task 12: comments claim independently read owner maps cannot disagree | **follow-up** — describe convergence between separate reads. |
| Task 12: edges-file removal PUT absent from budget test | **follow-up** |
| Task 12: counting wrapper hides optional store interfaces | **follow-up** — document the measured fallback/index-off path. |
| Task 12: ambiguous budget-test baseline paragraph | **follow-up** |
| Task 12: old `boxProvisionConfig` census-basis spelling | **follow-up** |
| Task 13: existing certificates can survive name retirement | **follow-up** — keep HTTP refusal as live acceptance; the custom test TLS callback does not establish production certificate revocation. |
| Task 13: catch-all retirement, reconstructed alias inputs, rate upper bound, noise and gate-origin assertions | **follow-up** |
| Task 13: foreign-account edges-file exclusion carry | **follow-up** — covered by `fpWorld`’s foreign forward row and `TestEdgesFilePublishesOnlyEligibleForwardRows`; the end-to-end test separately reaches the ownership refusal. |
| Brief carry: Reload constructs owners inline instead of using `hubFleetOwners` | **follow-up** — both perform the same `Name → Account` projection; this is separate from finding 1’s missed invalidation. |

**Census verdicts**

These approvals assess the card’s root-input dispositions at the reviewed commit. They do not clear the branch’s routing P1. The fingerprint fix will require an updated card and review of its changed security behavior.

Root-specific conclusions: `boxWhollyNested` skips only the inert forward row itself and retains the other refusals. `RootUpdateInputs.routes` removes only that selector before resolution; it introduces no root path or command and preserves resident reconstruction checks. Registry guards restrict writes, including transactional journal/archive paths.

Each entry below is an individual **APPROVE**, with source lines read.

| File | Unit | Lines | Verdict |
|---|---|---:|---|
| `cli.go` | `forwardRouteRefusal` | 106–109 | APPROVE |
| `cli.go` | `refuseForwardRoute` | 112–117 | APPROVE |
| `cli.go` | `refuseForwardWrite` | 122–130 | APPROVE |
| `cli.go` | `refuseForwardTargets` | 136–161 | APPROVE |
| `cli.go` | `runAdd` | 287–305, 536–541 | APPROVE |
| `cli.go` | `runRemove` | 548–572 | APPROVE |
| `cli.go` | `runRoute` | 867–892, 1064–1149, 1431–1460 | APPROVE |
| `cli.go` | `runRouteGrant` | 1593–1598 | APPROVE |
| `cli.go` | `runRouteHibernate` | 1822–1827 | APPROVE |
| `cli.go` | `runRouteBacking` | 1884–1889 | APPROVE |
| `cli.go` | `runRouteUnit` | 1975–1980 | APPROVE |
| `cli.go` | `runRouteReplication` | 2081–2086 | APPROVE |
| `internal/domains/aliases.go` | `ReconcileAliasesReport` | 406–416, 657–735 | APPROVE |
| `internal/domains/reconcile.go` | `Reconcile` | 217–245 | APPROVE |
| `internal/edge/assetcatch.go` | `Edge.localAssetCatch` | 256–278 | APPROVE |
| `internal/edge/edge.go` | `Edge.Reload` | 740–909, 1114–1214 | APPROVE |
| `internal/edge/edge.go` | `Edge.ServeHTTP` | 1917–1930, 2211–2221 | APPROVE |
| `internal/edge/fleetforward.go` | `FleetServeEligible` | 57–97 | APPROVE |
| `internal/edge/fleetforward.go` | `FleetArmVerdict` | 133–165 | APPROVE |
| `internal/edge/planthrottle.go` | `Edge.planThrottleOf` | 55–64 | APPROVE |
| `internal/edge/planthrottle.go` | `Edge.trackUpgrade` | 102–128 | APPROVE |
| `internal/edge/ratelimit.go` | `Edge.rateAdmit` | 126–155 | APPROVE |
| `internal/host/agent.go` | `countExpiredCanaries` | 3366–3394 | APPROVE |
| `internal/host/agent.go` | `fastConvergeLoop` | 3268–3274 | APPROVE |
| `internal/host/edgesfile.go` | `edgesFileWriteClaims` | 549–667, 693–756, 786–898 | APPROVE |
| `internal/host/egress_source.go` | `boxWhollyNested` | 62–118 | APPROVE |
| `internal/host/fleetbind.go` | `ReconcileFleetBindings` | 232–304 | APPROVE |
| `internal/host/hub.go` | `hubFleetOwners` | 45–57 | APPROVE |
| `internal/host/hub.go` | `fleetRefusedFor` | 63–71 | APPROVE |
| `internal/host/plans_pass.go` | `planThrottleFor` | 209–222 | APPROVE |
| `internal/host/retention.go` | `retentionPass` | 36–115 | APPROVE |
| `internal/provision/forward.go` | `forwardCurrent` | 43–53 | APPROVE |
| `internal/provision/forward.go` | `forwardPhase.mint` | 271–296 | APPROVE |
| `internal/provision/forward.go` | `forwardPhase.run` | 178–264 | APPROVE |
| `internal/provision/forward.go` | `forwardView.retirements` | 137–161 | APPROVE |
| `internal/provision/reconcile.go` | `Reconcile` | 1051–1067, 1102–1284, 1360–1383, 1573–1681, 2176–2208, 2293–2310, 2361–2366 | APPROVE |
| `internal/provision/seedreconcile.go` | `retireAbortedSeedRow` | 176–195 | APPROVE |
| `internal/provision/seedreconcile.go` | `journalPass` | 352–374 | APPROVE |
| `internal/registry/aliassocket.go` | `Registry.RepointPlatformSocket` | 136–170 | APPROVE |
| `internal/registry/aliassocket.go` | `carryAliasesTx` | 81–103 | APPROVE |
| `internal/registry/claimhold.go` | `Registry.SetClaimHold` | 8–38 | APPROVE |
| `internal/registry/claimrows.go` | `Registry.AdoptClaimRoute` | 62–103 | APPROVE |
| `internal/registry/claimrows.go` | `Registry.RetireClaimRows` | 112–234 | APPROVE |
| `internal/registry/coldhandover.go` | `Registry.RestoreClaimRows` | 58–182 | APPROVE |
| `internal/registry/forward.go` | `Registry.SetFleetBoxIf` | 29–48 | APPROVE |
| `internal/registry/forward.go` | `Route.IsForward` | 59 | APPROVE |
| `internal/registry/forward.go` | `Route.InertForward` | 185–237 | APPROVE |
| `internal/registry/forward.go` | `var putForwardSQL` | 247–269 | APPROVE |
| `internal/registry/forward.go` | `Registry.PutForward` | 281–326 | APPROVE |
| `internal/registry/forward.go` | `Registry.DeleteForward` | 331–343 | APPROVE |
| `internal/registry/forward.go` | `forwardAt` | 352–364 | APPROVE |
| `internal/registry/importjournal.go` | `insertRouteTx` | 249–255 | APPROVE |
| `internal/registry/importjournal.go` | `Registry.SwapForImport` | 300–349 | APPROVE |
| `internal/registry/importjournal.go` | `importRowTx` | 372–384 | APPROVE |
| `internal/registry/importjournal.go` | `Registry.CloseImportGate` | 396–413 | APPROVE |
| `internal/registry/importjournal.go` | `Registry.RestoreImportRoute` | 425–451 | APPROVE |
| `internal/registry/importjournal.go` | `Registry.CommitImport` | 456–470 | APPROVE |
| `internal/registry/recoveryhandover.go` | `Registry.RebindClaimRows` | 19–145 | APPROVE |
| `internal/registry/registry.go` | `Registry.Delete` | 1211–1225 | APPROVE |
| `internal/registry/registry.go` | `Registry.Upsert` | 1433–1442 | APPROVE |
| `internal/registry/registry.go` | `Registry.UpsertUnlessRootfs` | 1451–1473 | APPROVE |
| `internal/registry/registry.go` | `upsertRoute` | 1513–1585 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetSeedSource` | 1645–1661 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetHold` | 1677–1698 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetHoldIf` | 1712–1730 | APPROVE |
| `internal/registry/registry.go` | `Registry.HandHold` | 1744–1759 | APPROVE |
| `internal/registry/registry.go` | `Registry.ReleaseHold` | 1764–1779 | APPROVE |
| `internal/registry/registry.go` | `Registry.DeleteIfHold` | 1784–1799 | APPROVE |
| `internal/registry/registry.go` | `Registry.DeleteIfHoldWithTimers` | 1806–1834 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetHoldIfSeq` | 1855–1874 | APPROVE |
| `internal/registry/registry.go` | `Registry.ReleaseHoldSeq` | 1883–1899 | APPROVE |
| `internal/registry/registry.go` | `Registry.InstallLifetimeIf` | 1907–1920 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetAccount` | 2005–2013 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetChannel` | 2021–2039 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetStatus` | 2047–2065 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetCaps` | 2088–2117 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetDBPath` | 2147–2176 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetInstancePaths` | 2193–2228 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetBacking` | 2248–2266 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetUnit` | 2293–2314 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetReplication` | 2331–2352 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetUpstreams` | 2387–2406 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetSteering` | 2425–2443 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetAssets` | 2451–2469 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetUpdateSettings` | 2475–2493 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetPolicy` | 2500–2519 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetBuildState` | 2524–2542 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetReplicas` | 2554–2572 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetReplica` | 2582–2600 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetHA` | 2605–2622 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetGate` | 2637–2655 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetRateLimit` | 2662–2680 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetChannels` | 2692–2739 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetEnvironment` | 2748–2766 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetTunnel` | 2775–2793 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetPlacement` | 2808–2844 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetEnvironments` | 2852–2899 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetChannelsAndEnvironments` | 2909–2956 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetVersions` | 2985–2993 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetGoodBuild` | 3011–3043 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetServingVersion` | 3047–3055 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetHibernate` | 3088–3119 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetNextDue` | 3123–3131 | APPROVE |
| `internal/registry/registry.go` | `Registry.ClearNextDueIf` | 3152–3160 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetSeed` | 3229–3247 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetArgs` | 3251–3259 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetWorkerLimits` | 3265–3275 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetProvisioned` | 3288–3310 | APPROVE |
| `internal/registry/registry.go` | `Registry.SetStatusNamed` | 3318–3340 | APPROVE |
| `internal/registry/remote_dispatch.go` | `Registry.dispatchRemote` | 290–308 | APPROVE |
| `internal/registry/routecas.go` | `Registry.DeleteIfUnchanged` | 20–36 | APPROVE |
| `internal/release/rootupdates.go` | `RootUpdateInputs.routes` | 35–67 | APPROVE |

Additional card classes:

| Card entry | Verdict and evidence |
|---|---|
| Removed `Registry.SetFleetBox` | **APPROVE** — old hostname-only statement at base `registry.go:2755–2772` is gone. Its replacement is the separately inventoried conditional `SetFleetBoxIf`, `forward.go:29–48`; old remote dispatch is removed. |
| Registry schema / `@fields` | **APPROVE** — `ForwardColumn` adds classification metadata (`forward.go:121`); persisted Route fields are unchanged. |
| Envelope `.` | **APPROVE** — CLI refusals, additive API field, terminal sanitization and override plumbing; reviewed changed sources above. |
| Envelope `internal/domains` | **APPROVE** — forward trash exclusion and shared wildcard refusal input, `reconcile.go:223–238`, `aliases.go:406–416,693–719`. |
| Envelope `internal/edge` | **APPROVE** — dispatch refusal, path exclusion and gate/cache exclusions; no new root input authority. Routing freshness remains finding 1. |
| Envelope `internal/host` | **APPROVE** — root egress restriction, hub configuration, binding checks, publication and reader exclusions; references above and `agent.go:3554–3584`. |
| Envelope `internal/provision` | **APPROVE** — forward-only writes/removals, uncertainty protection and collision exclusions; references above. |
| Envelope `internal/registry` | **APPROVE** — exhaustive shape, guarded writers and transactional refusal ordering; references above. |
| Envelope `internal/release` | **APPROVE** — selector-only root-adoption exclusion and additive signed override field, `rootupdates.go:35–67`, `systempointer.go:44–60,330–334,390–399`. |

The seven record-write census re-pins also retain their dispositions: **APPROVE** `SwapForImport`, `runRoute`, `runRouteHibernate`, `Reconcile`, `journalPass`, `Server.placeAppTarget` (`fleets.go:798–883`) and `Server.handleAPIInstanceList` (`apiinstances.go:1282–1315`). They add no bucket writer or record-key authority.

NOT READY