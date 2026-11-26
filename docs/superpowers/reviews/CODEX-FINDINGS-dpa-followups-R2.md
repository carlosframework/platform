**P2-1: partly resolved.** Reviewed `b905638b..1a54f5d1`. The shared encoding matches the stash, and account deletion now checks size before retirement mutations.

**P2 — The early check still follows caller-side mutations.** The check at [stepup.go:302](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-followups/internal/console/stepup.go:302) remains too late for these callers:

- **Fast-track updates:** `updatesFormGate` consumes a write-limit token at [browserupdates.go:260](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-followups/internal/console/browserupdates.go:260), before `requireFreshAuth`. An owner without fresh proof can submit valid fields plus padding exceeding 1 MiB, receive the oversized-form refusal, and still lose write capacity. Repeated refusals exhaust the shared budget.
- **Pipeline settings:** `handlePipelineSettingsSave` calls `appPage` before reaching the gate. That calls `ensureAccountManifest`, which can write a missing account manifest at [server.go:5223](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-followups/internal/console/server.go:5223). An oversized settings submission can therefore change storage before refusal.

**Required correction:** Ensure the encoded-size refusal precedes these mutations while preserving authorization and CSRF ordering. Cover unchanged write-budget capacity and absent-manifest storage with targeted regression tests.

**Fault family:** Oversize refusal must precede side effects—the same invariant as round 1.

`git diff --check` passed. Targeted tests could not start because the sandbox refused Go’s build-directory creation. No files changed; no full suites run.

**NOT READY**
---

**Paul's ruling, 2026-11-26 (stopping rule 2: same fault family twice):** accept as is. The
invariant is "an oversized form is never stashed and no action is applied". The rate-limit
token spent by fast-track updates and the idempotent account-manifest write in pipeline
settings are not actions. The billing checkout case (round 1) is fixed.
