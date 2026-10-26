Census review, round 1 of 3, for **`6251500334bcb626eb3d4242069ec8dd71bdf098`**. Compared against `origin/main` using merge base `f7644a9cfb3f84a07e29a7cbbcc4e143d1d40229`. Later checkout changes are excluded.

All 97 overlay declaration hashes and the chain seals match. All nine envelope hashes match the recorded base scope plus the branch’s source additions and removals. The targeted census tests could not start because the sandbox refused Go’s work-directory creation; this is static review approval, not a test-pass claim. No files were edited.

The root retirement helper uses compiled unit names and root-controlled directories. The approved participation change preserves root’s ledger and floor checks. Marker retries run as the agent with its existing credentials. Restored files remain confined to the instance tree; manifest object origins and wake-state host identity are checked. App storage credentials grant access to the app’s store bucket, while the hibernate bucket uses the host role; nested instances retain filesystem isolation and metadata-service denial.

Paths below are relative to `internal/`, except `system.go`. “Class” gives the card’s change class and recorded disposition. Removed-source line numbers refer to the merge base.

| Unit or envelope | Class | Verdict | Lines read |
|---|---|---|---|
| `activator/activator.go:Service.finishStop` | body / legacy | APPROVE | 4485–4510 |
| `activator/activator.go:Service.sweepOnce` | body / legacy | APPROVE | 4634–4643 |
| `activator/activator.go:type Service` | body / authority | APPROVE | 1229–1237 |
| `activator/backend_exec.go:ExecBackend.Acquire` | body / legacy | APPROVE | 745–763 |
| `activator/maintenance.go:Service.cleanupFailedWake` | body / legacy | APPROVE | 347–374 |
| `host/agent.go:runAgent` | body / authority | APPROVE | 415–480 |
| `host/bootstrap.go:bootstrapWith` | body / authority | APPROVE | 401–495, 524–535 |
| `host/systemapply.go:RunSystemApply` | body / authority | APPROVE | 113–140; 1558–1568 |
| `host/systemapply.go:systemApplier.install` | body / authority | APPROVE | 488–556 |
| `host/systemparticipation.go:systemApplier.beginExecutableChange` | body / authority | APPROVE | 39–90, 92–155 |
| `hostfiles/publisher.go:Open` | body / legacy | APPROVE | 47–67 |
| `hostfiles/restore.go:Restore` | body / legacy | APPROVE | 65–73 |
| `lease/lease.go:Held.Replicate` | body / legacy | APPROVE | 390–416 |
| `provision/reconcile.go:Reconcile` | body / legacy | APPROVE | 1210–1223 |
| `provision/reconcile.go:RouteFor` | body / authority | APPROVE | 510–552 |
| `registry/registry.go:Registry.SnapshotFingerprint` | body / legacy | APPROVE | 3761–3774 |
| `registry/registry.go:Registry.Upsert` | body / authority | APPROVE | 1336–1367 |
| `registry/registry.go:Registry.migrate` | body / legacy | APPROVE | 699–718 |
| `system.go:runSystem` | body / authority | APPROVE | 60–122 |
| `system.go:systemVerb` | body / authority | APPROVE | 41–58 |
| `activator/activator.go:Service.doWake` | sites / legacy | APPROVE | 2377–2396, 2638–2713 |
| `activator/activator.go:Service.serveWakeError` | sites / diagnostic | APPROVE | 5611–5635 |
| `activator/backend_exec.go:ExecBackend.Seed` | sites / legacy | APPROVE | 966–978 |
| `activator/backend_exec.go:ExecBackend.Start` | sites / legacy | APPROVE | 1917–1935 |
| `activator/backend_exec.go:ExecBackend.StartGen` | sites / legacy | APPROVE | 1953–1961 |
| `activator/backend_exec.go:ExecBackend.StartGenExe` | sites / legacy | APPROVE | 1977–1994 |
| `activator/backend_exec.go:ExecBackend.StartSidecar` | sites / legacy | APPROVE | 3052–3064 |
| `activator/backend_exec.go:ExecBackend.restorePlain` | sites / legacy | APPROVE | 838–850 |
| `activator/backend_exec.go:ExecBackend.seedChild` | sites / legacy | APPROVE | 1071–1091 |
| `activator/backend_exec.go:ExecBackend.spawnChildFrom` | sites / legacy | APPROVE | 2182–2205 |
| `activator/claim_snapshot.go:ExecBackend.EnsureClaimAdminToken` | sites / legacy | APPROVE | 104–116 |
| `activator/genbackend.go:ExecBackend.StartSidecarGen` | sites / legacy | APPROVE | 437–457 |
| `activator/genbackend.go:ExecBackend.StartStaged` | sites / legacy | APPROVE | 230–245 |
| `activator/instancekey.go:ExecBackend.BackfillInstanceKey` | sites / legacy | APPROVE | 266–273 |
| `activator/prepare.go:ExecBackend.prepareKeyedAt` | sites / legacy | APPROVE | 59–105 |
| `host/edgesfile.go:edgesFileWriteClaims` | sites / authority | APPROVE | 502–521, 580–595, 793–815 |
| `host/instancekeys.go:keyBackfillInSlot.BackfillInstanceKey` | sites / legacy | APPROVE | 75–103 |
| `registry/remote_dispatch.go:Registry.dispatchRemote` | sites / hint | APPROVE | 265–278; `remote.go` 278–284 |
| `activator/backend_unit.go:SplitBackend.haReleaseBase` | new / legacy | APPROVE | 363–368 |
| `activator/backend_unit.go:SplitBackend.hostSliceEmpty` | new / legacy | APPROVE | 357–362 |
| `activator/backend_unit.go:SplitBackend.openHostFiles` | new / legacy | APPROVE | 351–356 |
| `activator/backend_unit.go:SplitBackend.restoredReplication` | new / legacy | APPROVE | 341–346 |
| `activator/backend_unit.go:SplitBackend.writeHARecord` | new / legacy | APPROVE | 369–374 |
| `activator/hafiles.go:ExecBackend.newHostFiles` | new / legacy | APPROVE | 83–86 |
| `activator/hafiles.go:ExecBackend.openHostFiles` | new / legacy | APPROVE | 184–205 |
| `activator/hafiles.go:ExecBackend.stageKeptFiles` | new / legacy | APPROVE | 137–175 |
| `activator/hafiles.go:ExecBackend.stageWakeFiles` | new / legacy | APPROVE | 88–103 |
| `activator/hafiles.go:Service.openEntryFiles` | new / legacy | APPROVE | 412–434 |
| `activator/harecord.go:writeFileDurably` | new / legacy | APPROVE | 35–87 |
| `activator/harecord_linux.go:readCappedFile` | new / legacy | APPROVE | 116–144 |
| `activator/harecord_linux.go:statFileID` | new / legacy | APPROVE | 22–39 |
| `activator/harecord_linux.go:treeDigest` | new / legacy | APPROVE | 41–114 |
| `activator/harelease.go:ExecBackend.haReleaseBase` | new / legacy | APPROVE | 72–83 |
| `activator/harelease.go:ExecBackend.hostSliceEmpty` | new / legacy | APPROVE | 47–70 |
| `activator/harelease.go:ExecBackend.writeHARecord` | new / legacy | APPROVE | 85–113 |
| `activator/harelease.go:Service.releaseHAClean` | new / legacy | APPROVE | 121–199 |
| `activator/hasamebox.go:ExecBackend.sameBoxEmpty` | new / legacy | APPROVE | 16–76 |
| `activator/hasamebox.go:ExecBackend.sameBoxProven` | new / legacy | APPROVE | 78–117 |
| `activator/hasecrets.go:ExecBackend.haHostNow` | new / legacy | APPROVE | 48–57 |
| `activator/hasecrets.go:ExecBackend.haManifestFound` | new / legacy | APPROVE | 106–117 |
| `activator/hasecrets.go:ExecBackend.haMintGate` | new / legacy | APPROVE | 59–91 |
| `activator/hasecrets.go:ExecBackend.haScheduledToken` | new / legacy | APPROVE | 225–243 |
| `activator/hasecrets.go:ExecBackend.haSecretsReady` | new / legacy | APPROVE | 119–187 |
| `activator/hasecrets.go:Service.IsHA` | new / legacy | APPROVE | 282–292 |
| `activator/hasecrets.go:Service.fillScheduledToken` | new / legacy | APPROVE | 252–268 |
| `activator/hasecrets.go:SplitBackend.IsHA` | new / legacy | APPROVE | 275–280 |
| `activator/hasecrets.go:SplitBackend.haScheduledToken` | new / legacy | APPROVE | 245–250 |
| `activator/hasecrets.go:SplitBackend.useEntryFiles` | new / legacy | APPROVE | 190–206 |
| `activator/hawake.go:ExecBackend.IsHA` | new / legacy | APPROVE | 109–114 |
| `activator/hawake.go:ExecBackend.acquireClassified` | new / legacy | APPROVE | 267–324 |
| `activator/hawake.go:ExecBackend.haContained` | new / legacy | APPROVE | 116–136 |
| `activator/hawake.go:ExecBackend.haLifetime` | new / legacy | APPROVE | 459–470 |
| `activator/hawake.go:ExecBackend.haRestore` | new / legacy | APPROVE | 361–381 |
| `activator/hawake.go:ExecBackend.haSpawnGate` | new / legacy | APPROVE | 333–345 |
| `activator/hawake.go:ExecBackend.isHA` | new / legacy | APPROVE | 79–107 |
| `activator/hawake.go:ExecBackend.refuseHAUnit` | new / legacy | APPROVE | 347–359 |
| `activator/hawake.go:ExecBackend.restoreFilesClean` | new / legacy | APPROVE | 579–647; `hostfiles/wake.go` 80–146; `hostfiles/restore.go` 258–320 |
| `activator/hawake.go:ExecBackend.restoreHA` | new / legacy | APPROVE | 383–457, 476–555 |
| `activator/hawake.go:ExecBackend.restoredReplication` | new / legacy | APPROVE | 227–237 |
| `activator/hawake.go:haLegacyRoute` | new / legacy | APPROVE | 71–77 |
| `host/agent.go:haRecordFacts` | new / legacy | APPROVE | 3540–3569 |
| `host/haself.go:readInstanceID` | new / legacy | APPROVE | 52–99 |
| `host/instancekeys.go:haRoute` | new / legacy | APPROVE | 105–114 |
| `host/retiredunits.go:retireUnits` | new / legacy | APPROVE | 10–60; `host/bootstrap.go` 734–739 |
| `host/schedule_wiring.go:scheduleHostHA` | new / legacy | APPROVE | 187–241 |
| `lease/check.go:TruncateWAL` | new / legacy | APPROVE | 193–220 |
| `lease/legacytake.go:readView` | new / legacy | APPROVE | 110–137 |
| `lease/owed.go:SetObligationDir` | new / legacy | APPROVE | 87–144, 259–269 |
| `lease/owed.go:persistLocked` | new / legacy | APPROVE | 163–207 |
| `lease/owed.go:syncDir` | new / legacy | APPROVE | 283–293 |
| `registry/registry.go:Registry.SetHA` | new / legacy | APPROVE | 2359–2380 |
| `activator/activator.go:Service.ServeScheduled` | reads / legacy | APPROVE | 5498–5521 |
| `activator/backend_exec.go:ExecBackend.Restore` | reads / legacy | APPROVE | 819–833 |
| `activator/backend_unit.go:SplitBackend.Acquire` | reads / legacy | APPROVE | 303–317 |
| `provision/reconcile.go:convergeOwned` | reads / legacy | APPROVE | 910–926 |
| `registry/registry.go:routeArgs` | reads / authority | APPROVE | 1405–1419 |
| `registry/registry.go:scanRoute` | reads / legacy | APPROVE | 1013–1035 |
| Registry schema | other / closed schema | APPROVE | `registry.go` 205–220, 1000–1035, 1405–1419 |
| `host/edgesfile.go:edgesFileLoop` | quiet / retired | APPROVE | 992–1067, 1099–1105 |
| `host/edgesclaims.go:applyEdgesClaims` | removed / legacy | APPROVE | Base 217–244; removal of caller in `edgesfile.go` |
| `host/edgesclaims.go:edgesClaims.decideClaim` | removed / legacy | APPROVE | Base 95–111; claim-reader removal at `edgesfile.go` 1048–1054 |
| `host/edgesclaims.go:relocatableRow` | removed / legacy | APPROVE | Base 86–93; declaration and callers absent |
| `host/units/carlos-system-join.path:external` | removed / authority | APPROVE | Base 1–15; `retiredunits.go` 10–60 |
| `host/units/carlos-system-join.service:external` | removed / authority | APPROVE | Base 1–41; `system.go` 60–122; `retiredunits.go` 10–60 |
| `.` | envelope | APPROVE | `system.go` 41–122, 188–191 |
| `internal/activator` | envelope | APPROVE | Unit rows above; `activator.go` 106–119, 539–552, 1474–1482; `hafiles.go` 207–476; `harecord.go` 89–129; `harelease.go` 201–232; `hawake.go` 142–265, 476–577 |
| `internal/hafresh` | envelope | APPROVE | `acquire.go` 1–93; `keep.go` 1–105; `lock.go` 1–103; `owner.go` 1–90 |
| `internal/host` | envelope | APPROVE | Host rows above; `agent.go` 218–235, 3530–3569; `agententry.go` 17–70; `claimfiles.go` 200–209; `claimwiring.go` 83–100; `edgesschedule.go` 1–41; `haself.go` 20–99; approved joining-code deletions |
| `internal/host/units` | envelope | APPROVE | Both removed units above; remaining unit bytes unchanged |
| `internal/hostfiles` | envelope | APPROVE | `manifest.go` 129–151; `publisher.go` 37–67, 95–158, 305–340; `restore.go` 65–120; `sync.go` 39–54 |
| `internal/lease` | envelope | APPROVE | Lease rows above; `ha.go` 1–190; `legacytake.go` 20–165; `release.go` 19–236; `owed.go` 1–325; `self.go` 1–53; `endpoint.go` 173–197; changed acquire, release and finalization arms in `lease.go` |
| `internal/provision` | envelope | APPROVE | Provision rows above; `lifetimeindex.go` 1–114; `provision.go` 56–69 |
| `internal/registry` | envelope | APPROVE | Registry rows and schema above; `remote_dispatch.go` 269–276; read-only dispatch refusal remains |

**P1:** None found.

**P2:** None found.

**P3 — review-process wording.** The [card’s instructions](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-no-claims/docs/superpowers/notes/census-proposal-region-ha-p1a.md:58) still direct escalation to the census owner, contradicting its opening and the reviewer-decides rule. Follow-up: update the generated boilerplate to require reviewer rejection with findings. This does not change any unit approval or justify another round.

**READY**