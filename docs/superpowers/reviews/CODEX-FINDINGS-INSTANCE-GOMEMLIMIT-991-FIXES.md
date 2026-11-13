Reviewed only `3a28687a..e529ff4097366ca68d965973c000f669e4c32837`, within round 1’s existing budget. **No new P1 or P2 findings.**

| Changed census unit or envelope | Verdict |
|---|---|
| `Manager.Capped` — new `legacy / accepted-legacy` | **APPROVED.** [cgroup.go:459](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-gomemlimit-991/internal/cgroup/cgroup.go:459) reads the agent’s delegated `memory.max`, validates child names and compares the captured limit. It grants no authority. |
| `ExecBackend.spawnChildFrom` — re-claimed `legacy / accepted-legacy` | **APPROVED.** [backend_exec.go:2689](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-gomemlimit-991/internal/activator/backend_exec.go:2689) constructs each attempt’s environment after limit application. The helper copies the map, so a retry cannot retain an injected value from the previous attempt. |
| `internal/activator` envelope | **APPROVED.** The production change only conditions default injection; the remaining changes are regression tests. |
| `internal/cgroup` envelope | **APPROVED.** The new read-only helper and tests leave placement and termination primitives unchanged. |

`spawnUnitFrom` and `startRole` are unchanged within this diff; their round-one approvals stand.

Containment, start identity, refusal gates and termination handling remain unchanged. The added read runs as the agent (`carlos`), using its existing delegated cgroup path; it introduces **no new root read of tenant-writable state**.

**P3 — Failed PID-move fallback can retain the default.** At [cgroup.go:844](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-gomemlimit-991/internal/cgroup/cgroup.go:844), environment construction precedes process start and the subsequent PID move. If that move fails, the process keeps its default despite never entering the capped group. **Acceptable as P3:** this preserves the existing unfenced flat fallback, changes no security gate or cleanup behavior, and affects the provenance of a soft runtime limit. Generation starts and fenced flat starts refuse this fallback.

- **P2 1: Resolved**, except for that explicitly accepted P3; absent delegation, failed group creation and unapplied `memory.max` now omit the default.
- **P2 3: Resolved.** Changing-tier tests assert one read and matching environment/cap values; generation zero also tests a supplied tier with zero live reads.
- **P2 4: Resolved.** Documentation scopes the new default and lists excluded launch types; gVisor retains its separate root-supplied value.

`git diff --check` passed. Targeted regression and census tests could not start: the read-only sandbox denied Go’s build directory under `$TMPDIR`; `GOCACHE` was unset. These approvals therefore rest on source inspection. No files were edited, no full suites ran, and no subagents were spawned.

**READY**