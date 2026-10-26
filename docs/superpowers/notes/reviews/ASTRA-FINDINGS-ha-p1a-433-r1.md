Reviewed `fc30b421..a3650c4c2eca917c2c2cce2c2ffc217114d37f32`, round 1.

**P1: none found.**

**P2 — Registry: fallback omits four migration-added columns.**  
`readCols` gets defaults only from `routeAddedColumns` ([registry.go:1135](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-p1a-dev-pair-433/internal/registry/registry.go:1135)). That list excludes `claim_incarnation`, `claim_stamp`, `claim_owner`, and `claim_row_id`, added separately by [claimrows.go:39](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-p1a-dev-pair-433/internal/registry/claimrows.go:39). All four remain in `routeCols`.

A registry predating that migration still makes both `List` and `Get` fail with `no such column`, contrary to check 3’s requirement to tolerate every migration-added column. An in-memory SQLite probe using the source’s SQL reproduced this for each omitted column. The specific missing-`ha` case succeeds.

Fix: include all four defaults through a shared migration definition and extend the compatibility test to remove each migration-added column independently. The current test checks the fallback list against itself, so it misses these omissions.

**Fault family:** read-only registry compatibility before migration.

**P3: none found.**

Census decisions below approve the trust boundaries and dispositions at this commit; the P2 concerns compatibility completeness.

| Unit or envelope | Class | Verdict | Lines read and basis |
|---|---|---|---|
| `provisionTickConfig` | body | APPROVE | `internal/host/agent.go:3490–3519`; same environment inputs, shared parser. |
| `Registry.List` | body | APPROVE | `internal/registry/registry.go:1065–1102`; read-only connection retained; fixed select identifiers. |
| `Registry.migrate` | body | APPROVE | `internal/registry/registry.go:646–830`; all 52 extracted statements retain their text and order. |
| `Registry.Get` | sites | APPROVE | `internal/registry/registry.go:1153–1171`; same connection and parameterized host predicate. |
| `systemdEdgeMainPID` | new, accepted-legacy | APPROVE | `internal/instancectl/peer_linux.go:74–85`; fixed command and arguments, three-second timeout; invalid answers refused by `readLocked`. |
| `Registry.readCols` | new, accepted-legacy | APPROVE | `internal/registry/registry.go:703–715,1112–1150`; schema names only control membership checks; SQL comes from binary literals. |
| `productionPeerOK` | quiet | APPROVE | `internal/instancectl/peer_linux.go:47–70`; scanned command read moved to the separately recorded unit; UID and PID checks remain. |
| `internal/host` | envelope | APPROVE | `agent.go:635–725,3490–3519`; `layoutleg.go:355–469`; `rootfsplacement.go:149–169,309–321`. Retries precede recovery and startup; unswept fallback and ownership refusal remain. |
| `internal/instancectl` | envelope | APPROVE | `peer_edge.go:27–115`; `peer_linux.go:22–85`; `server.go:315–365`. Fresh acceptance requires exact PID equality; forced reads are limited; production acceptance is serial. |
| `internal/provision` | envelope | APPROVE | `reconcile.go:2894–2955`; `provision.go:875`. Only exact `@shared` maps to the shared pool; invalid nonempty tokens remain literal. |
| `internal/registry` | envelope | APPROVE | `registry.go:607–624,646–830,1017–1171`; `readonly.go:11–25`; `claimrows.go:39–51`. Read-write migration behavior is unchanged; no database-supplied identifier enters generated SQL. |

All four envelope hashes and six recorded function-body hashes match the proposal. `git diff --check` passed. Go tests could not start because the read-only sandbox denied build-directory creation; the SQLite probe is not a Go test result. Network restrictions prevented retrieving #433 or recording decisions on #280. No files changed.

Apply the P2 without reopening the review, retaining the required census and changed-root-behavior checks within this round.

**READY AFTER FIXES**