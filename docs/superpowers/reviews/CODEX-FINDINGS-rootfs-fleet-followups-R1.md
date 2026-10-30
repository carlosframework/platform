No P1 findings.

**P2 — Fleet HEALTH can describe an earlier instance lifetime.** At [apiinstances.go:498](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-fleet-followups/internal/console/apiinstances.go:498), `fleetHealth` accepts the rollout view without checking when its box report was generated. The platform-remote path explicitly rejects reports generated before `rec.CreatedAt` at [remoteinstances.go:344](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-fleet-followups/internal/console/remoteinstances.go:344).

If an instance is deleted and recreated with the same host, account and app while its previous snapshot remains fresh, the new row inherits the old instance’s `Running`, `Asleep` or `Failed` word. It should remain unknown until a report covers the new record.

**Fix:** retain the snapshot’s `GeneratedAt` in the rollout join and require it to be after `rec.CreatedAt` before deriving fleet health. Add an API witness with a report predating the record and a newer-report control.

**Invariant / fault family:** health observations must belong to the current instance lifetime.

No P3 findings.

Census verdicts for `ff0605208c91c02b86beae5fdb12136e0d10ca88`:

| Unit or envelope | Verdict and evidence |
|---|---|
| `ExecBackend.prepareKeyedAt` | **APPROVE**, existing legacy disposition. [prepare.go:179](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-fleet-followups/internal/activator/prepare.go:179): adds process selection; launch gates and filesystem operations remain intact. |
| `ExecBackend.prepareWorker` | **APPROVE**, existing legacy disposition. [prepare.go:209](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-fleet-followups/internal/activator/prepare.go:209): validated worker name reaches the existing listener; no additional reads. |
| `ExecBackend.logEmitter` | **APPROVE**, existing legacy disposition. [prepare.go:325](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-fleet-followups/internal/activator/prepare.go:325): delegates route attribution to `appLineEmitter`. |
| `Service.releaseAppLog` | **APPROVE**, existing legacy disposition. [rootfsrelease.go:353](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-fleet-followups/internal/activator/rootfsrelease.go:353): same output destination, with the release process name. |
| `appLineEmitter` | **APPROVE**, new `legacy / accepted-legacy` disposition. [logsink.go:47](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-fleet-followups/internal/activator/logsink.go:47): reads route identity and invokes an in-memory sink; grants no filesystem or execution authority. |
| `internal/activator` envelope | **APPROVE**. Changed functions preserve existing capture destinations, validation and launch boundaries. |
| `internal/applog` envelope | **APPROVE**. [sink.go:131](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-fleet-followups/internal/applog/sink.go:131): process attribution overrides parsed JSON; stream and binary-instance behavior remain intact. |
| Record-write re-pin: `Server.handleAPIInstanceList` | **APPROVE**, unchanged `key-site / lit:instances` classification. [apiinstances.go:1230](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-fleet-followups/internal/console/apiinstances.go:1230): annotates health without changing record writes. |

The five unit digests, legacy fingerprints, both envelope hashes and record-write re-pin match the source. Tenant checks remain enforced; neither change adds S3 calls per list or pass. Web generations, worker restarts and release retries reach the updated capture paths.

Targeted tests and census tests could not start because the read-only sandbox prevented Go from creating its work directory. `GOCACHE` was unset. `git diff --check` passed; runtime and mutation results remain unverified.

READY AFTER FIXES