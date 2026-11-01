- **R1 P1 — resolved.** Expired-token replay is refused at [apirunsbox.go:226](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/internal/console/apirunsbox.go:226). Late pickup checks both the record and grant deadlines inside [RunPickBefore:253](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/internal/provision/run.go:253), so a retried CAS checks time again. Fault family: **grant expiry at the write-authority boundary**.
- **R1 P2 — resolved.** The registered interactive route now journals service-credential refusals before returning the existing 403 at [authcli.go:497](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/internal/console/authcli.go:497). The journal remains limited per caller per minute at [apiinteractive.go:202](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/internal/console/apiinteractive.go:202). Fault family: **refusal observability across authentication layers**.

Reviewed `3e60617e..45736122`, round **2 of 3**. HEAD `8f656c94eb514d8581b728d28c52eec1c032a4d0` adds only the review documents.

**New findings:** no P1, P2 or P3.

`RunPickBefore` adds no store requests. The bucket path still invokes the unchanged `RunPick`. Other CLI routes retain their existing role-first checks and 403 responses: `cliGate` delegates with a nil journal hook. The updated refusal witness exercises repeated service requests through the registered HTTP route.

Targeted Go tests could not start: the read-only sandbox denied Go’s build-directory creation. No full suites ran. Read-only fingerprint checks matched all three re-pins; `git diff --check` passed. No files were edited or subagents spawned.

**Census verdicts**

| Scope | Verdict and evidence |
|---|---|
| `internal/provision` envelope | **APPROVE.** [run.go:253](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/internal/provision/run.go:253) adds an in-memory deadline refusal before the existing mutation. No root read or authority is added. The envelope hash matches all 41 production Go files. |
| `Server.relayPickup` record-write re-pin | **APPROVE.** [apirunsbox.go:409](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/internal/console/apirunsbox.go:409) retains the same admitted `SetRecordRun` and record coordinates, with stricter pickup eligibility. The fingerprint matches. |
| `Server.registerCLIRoutes` record-write re-pin | **APPROVE.** [authcli.go:826](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/internal/console/authcli.go:826) preserves the empty service-role set and adds the refusal journal hook. No record write is introduced. The fingerprint matches. |

**READY**