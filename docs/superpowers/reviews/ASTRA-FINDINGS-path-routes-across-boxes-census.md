Reviewed census round **1 of 3**, commit `96d20217fa1653c96636a4a1356042add22a6e27`, against merge base `40d86b44c2412c76348b106c680ed1e8fc5a6897`.

The card and overlay agree: **41 units, five envelopes and one schema change**. Existing dispositions remain appropriate, including `edgesFileWriteClaims`’s `authority/F,J1` and `dispatchRemote`’s `hint/E2`. The 23 new units’ `legacy/accepted-legacy` dispositions are appropriate.

| Unit | Decision | Lines read |
|---|---|---|
| `Edge.handleDemoRequest` | APPROVE | [demo.go][demo], 107–132; [pathselect.go][select], 82–91 |
| `Edge.redirectDemoRequest` | APPROVE | [demo.go][demo], 89–104; [pathselect.go][select], 82–91 |
| `Edge.holdsHost` | APPROVE | [edge.go][edge], 3167–3175 |
| `Edge.routeHAIngress` | APPROVE | [haingress.go][ha], 44–185 |
| `Edge.pageRouteEligible` | APPROVE | [pagecache.go][page], 230–263 |
| `pageServe.stillCurrent` | APPROVE | [pagecache.go][page], 532–547; [pathselect.go][select], 82–91 |
| `Edge.serveReplicaConsole` | APPROVE | [replicaconsole.go][replica], 96–125 |
| `Registry.DeletePath` | APPROVE | [registry.go][registry], 3955–3963; [pathsgen.go][gen], 47–55 |
| `Registry.UpsertPath` | APPROVE | [registry.go][registry], 3942–3950; [pathsgen.go][gen], 47–55 |
| `ReconcileAliasesReport` | APPROVE | [aliases.go][aliases], 437–510, 602–619, 829–850 |
| `Edge.Reload` | APPROVE | [edge.go][edge], 1436–1524, 1577–1582; [pathremote.go][remote], 65–195 |
| `Edge.ServeHTTP` | APPROVE | [edge.go][edge], 2303–2446, 2553–2578, 2975–2982; [pathhop.go][hop], 36–353 |
| `edgesFileWriteClaims` | APPROVE | [edgesfile.go][publish], 650–850 |
| `Registry.Fingerprint` | APPROVE | [registry.go][registry], 4078–4102, 4308–4317; [pathsgen.go][gen], 216–250 |
| `Registry.migrate` | APPROVE | [registry.go][registry], 882–901; [pathsgen.go][gen], 61–83 |
| `derivePaths` | APPROVE | [aliases.go][aliases], 1009–1133 |
| `newPathSet` | APPROVE | [pathwrite.go][write], 24–32 |
| `pathSet.add` | APPROVE | [pathwrite.go][write], 34–44 |
| `writePaths` | APPROVE | [pathwrite.go][write], 51–133; [pathsgen.go][gen], 131–175 |
| `Edge.nameOwnerVerdict` | APPROVE | [pathhop.go][hop], 108–243 |
| `Edge.heldNames` | APPROVE | [pathremote.go][remote], 135–160 |
| `attachPaths` | APPROVE | [pathremote.go][remote], 80–108 |
| `buildRemotePaths` | APPROVE | [pathremote.go][remote], 162–195 |
| `forwardHostsOf` | APPROVE | [pathremote.go][remote], 110–119 |
| `pathRowCache.load` | APPROVE | [pathremote.go][remote], 38–78; [pathsgen.go][gen], 102–118 |
| `Edge.pathMatch` | APPROVE | [pathselect.go][select], 231–242, 302–343 |
| `Edge.selectFromServedFront` | APPROVE | [pathselect.go][select], 400–423; [pathroute_home.go][home], 31–57 |
| `requestSelection.haRouteName` | APPROVE | [pathselect.go][select], 93–104 |
| `selectedEntry` | APPROVE | [pathselect.go][select], 345–364 |
| `unservedFrontTarget` | APPROVE | [pathselect.go][select], 465–483 |
| `PathFront` | APPROVE | [pathroute.go][predicate], 10–19 |
| `PathTarget` | APPROVE | [pathroute.go][predicate], 21–25 |
| `var PathEligibilityCases` | APPROVE | [pathroute.go][predicate], 27–51 |
| `Registry.ApplyPaths` | APPROVE | [pathsgen.go][gen], 120–175 |
| `Registry.PathsGeneration` | APPROVE | [pathsgen.go][gen], 93–118 |
| `Registry.dispatchRemotePaths` | APPROVE | [pathsgen.go][gen], 177–194 |
| `hashRoutePaths` | APPROVE | [pathsgen.go][gen], 205–250 |
| `migratePathsGen` | APPROVE | [pathsgen.go][gen], 35–83 |
| `Edge.forwardHAFollow` | APPROVE | [forwardha.go][forward], 296–310 |
| `Edge.forwardHAObserved` | APPROVE | [forwardha.go][forward], 353–452 |
| `Registry.dispatchRemote` | APPROVE | [remote_dispatch.go][dispatch], 95–110, 160–174, 488–500 |
| Changed registry schema | APPROVE | [pathsgen.go][gen], 35–91; [pathroute.go][predicate], 27–51; [remote_dispatch.go][dispatch], 102–104, 165–167 |

| Envelope | Decision | Evidence read |
|---|---|---|
| `.` | APPROVE | [domains_cli.go][cli], 463–520: explanation and output wording; no authority change. |
| `internal/domains` | APPROVE | Domain units above; [aliases.go][aliases], 1135–1150; [pathwrite.go][write], 1–133. Derivation preserves local tenancy checks and sidecar refusals. |
| `internal/edge` | APPROVE | Edge units above; [pathselect.go][select], 1–504; [pathhop.go][hop], 1–353; [pathroute_home.go][home], 1–57; [backhaul_holder.go][holder], 201–342; [homemap.go][homemap], 242–309, 1047–1087; [upgrades.go][upgrades], 114–280; [certsettle.go][cert], 86–153; [demo_api.go][demoapi], 150–163; [regional.go][regional], 1–10. |
| `internal/host` | APPROVE | [edgesfile.go][publish], 123–139, 650–850; [assetpolicy.go][asset], 214–224. Added publication fields use existing route reads; publication filters remain intact. |
| `internal/registry` | APPROVE | Registry units above; [pathsgen.go][gen], 1–250; [pathroute.go][predicate], 1–51. Queries use the existing database handle and bound values; no new filesystem destination or executable input. |

**Findings**

- **P1:** None found.
- **P2:** None found.
- **P3:** None raised.

The changed dispatch preserves exact-name ownership checks, account checks, door restrictions and the prohibition on onward forwarding from a verified hop. HA decisions use the selected route while the wire host remains unchanged. Case 3 responses remain excluded from both response and page caching.

**Validation limit:** The targeted census test command stopped before running tests because Go attempted to update `go.mod` on the read-only filesystem. This is a source-review approval, not a passing test result. No files were changed, no subagents were spawned, and no full suites were run.

[demo]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/demo.go:89
[select]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/pathselect.go:82
[edge]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/edge.go:1436
[ha]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/haingress.go:44
[page]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/pagecache.go:230
[replica]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/replicaconsole.go:96
[registry]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/registry/registry.go:882
[gen]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/registry/pathsgen.go:35
[aliases]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/domains/aliases.go:437
[remote]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/pathremote.go:38
[hop]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/pathhop.go:36
[publish]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/host/edgesfile.go:650
[write]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/domains/pathwrite.go:24
[home]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/pathroute_home.go:31
[predicate]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/registry/pathroute.go:10
[forward]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/forwardha.go:296
[dispatch]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/registry/remote_dispatch.go:95
[cli]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/domains_cli.go:463
[holder]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/backhaul_holder.go:201
[homemap]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/homemap.go:242
[upgrades]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/upgrades.go:114
[cert]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/certsettle.go:86
[demoapi]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/demo_api.go:150
[regional]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/regional.go:1
[asset]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/host/assetpolicy.go:214

READY