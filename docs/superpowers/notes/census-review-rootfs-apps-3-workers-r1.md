| Unit | Class / disposition | Verdict | Lines read |
|---|---|---|---|
| `Service.doWake` | body / legacy | APPROVE | `activator.go:3035–3046` |
| `Service.finishStop` | body / legacy | APPROVE | `activator.go:4809–4851` |
| `Service.stop` | body / legacy | APPROVE | `activator.go:4377–4393` |
| `type Service` | body / authority | APPROVE | `activator.go:1243–1251` |
| `Service.releasable` | body / legacy | APPROVE | `opset.go:690–713` |
| `Service.rootfsTick` | body / legacy | APPROVE | `rootfs_service.go:658–704` |
| `ExecBackend.observe` | body / legacy | APPROVE | `unitproc.go:354–503` |
| `Service.residentLeaseLost` | sites / legacy | APPROVE | `rootfs_service.go:923–946` |
| `Service.swapOverlap` | sites / legacy | APPROVE | `swap.go:749–760` |
| `ExecBackend.LaunchRootfsWorker` | new / accepted-legacy | APPROVE | `backend_rootfs.go:348–429` |
| `ExecBackend.RootfsWorkerGone` | new / accepted-legacy | APPROVE | `backend_rootfs.go:440–466` |
| `ExecBackend.removeRootfsWorkerFiles` | new / accepted-legacy | APPROVE | `backend_rootfs.go:473–488` |
| `SplitBackend.LaunchRootfsWorker` | new / accepted-legacy | APPROVE | `backend_unit.go:401–408` |
| `SplitBackend.RootfsWorkerGone` | new / accepted-legacy | APPROVE | `backend_unit.go:412–419` |
| `ExecBackend.prepareWorker` | new / accepted-legacy | APPROVE | `prepare.go:203–230` |
| `ExecBackend.rootfsWorkerVars` | new / accepted-legacy | APPROVE | `rootfsenv.go:33–42` |
| `Service.RootfsWorkers` | new / accepted-legacy | APPROVE | `rootfsworkers.go:1112–1139` |
| `Service.declareRootfsWorkers` | new / accepted-legacy | APPROVE | `rootfsworkers.go:208–216` |
| `Service.handOverRootfsWorkers` | new / accepted-legacy | APPROVE | `rootfsworkers.go:273–306` |
| `Service.installRootfsWorkerLocked` | new / accepted-legacy | APPROVE | `rootfsworkers.go:360–392` |
| `Service.noteWorkerExitLocked` | new / accepted-legacy | APPROVE | `rootfsworkers.go:613–681` |
| `Service.proveWorkerGone` | new / accepted-legacy | APPROVE | `rootfsworkers.go:475–503` |
| `Service.proveWorkerNames` | new / accepted-legacy | APPROVE | `rootfsworkers.go:780–895` |
| `Service.registerRootfsWorkers` | new / accepted-legacy | APPROVE | `rootfsworkers.go:192–271` |
| `Service.restartRootfsWorkerLocked` | new / accepted-legacy | APPROVE | `rootfsworkers.go:683–778` |
| `Service.runWorkerStart` | new / accepted-legacy | APPROVE | `rootfsworkers.go:394–473` |
| `SplitBackend.removeRootfsWorkerFiles` | new / accepted-legacy | APPROVE | `rootfsworkers.go:164–184` |
| `ExecBackend.newRootfsWorkerProc` | new / accepted-legacy | APPROVE | `unitproc.go:206–224` |
| `rootfsUnitFor` | new / accepted-legacy | APPROVE | `unitproc.go:191–204` |
| `unitProc.stopUnit` | reads / legacy | APPROVE | `unitproc.go:287–305` |
| `Service.rootfsProcessesHook` | removed / formerly legacy | APPROVE | Base `backend_rootfs.go:86–119`; replacement `rootfsworkers.go:208–306` |
| `internal/activator` envelope | re-pinned | APPROVE | Above; `prepare.go:232–244,346–370`; `unitproc.go:53–108,323–347,546–589`; `generations_file.go:176–230`; `rootfsworkers.go:1–1157`; `activator.go:833–846,5854–5880` |
| `internal/rollout` envelope | re-pinned | APPROVE | `manager.go:30–40`; `status.go:1–178` |
| `internal/rolloutwords` envelope | re-pinned | APPROVE | `words.go:103–112` |
| `internal/status` envelope | re-pinned | APPROVE | `snapshot.go:390–413`; unchanged `WriteBox` declaration |

**P1:** None.  
**P2:** None.  
**P3:** None.

Reviewed `origin/main...b7953789ad94140dea4c07ed3642d416e4a0e72a`, with merge base `cca7c9c33714b1b633fb2be7302605d4670b3fd9`.

Worker launches preserve the existing root boundary: root resolves commands from the validated staged manifest; the agent supplies composed environment only, no argv. Names are validated before worker path/unit construction, memory comes from `g.Tier.MemoryMax`, and uncertain starts require termination proof. Unproven workers retain their lease and build pins. `internal/instancectl` is unchanged.

All 30 overlay declaration hashes and four envelope hashes match the source. The removed hook’s manifest read is accounted for by registration; no validation was removed.

Record-write inventories are unchanged. Their only entry in a changed file, `WriteBox`, retains its reviewed digest. **I could not confirm `TestPlan9B8RecordWriteCensus` passes:** the targeted census command failed before execution because the read-only sandbox prevented Go from creating its build directory. No full suites ran and no files changed.

READY