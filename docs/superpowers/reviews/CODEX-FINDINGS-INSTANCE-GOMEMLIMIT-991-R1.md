Reviewed `7e0c953..75e0c87fe2768781df78d1f6e495c8c5155d0ad6`, round 1 of 3. No P1 found. Four P2 findings follow.

1. **P2 — Uncapped flat fallbacks still receive the default.**  
   [backend_exec.go:2608](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-gomemlimit-991/internal/activator/backend_exec.go:2608) treats a non-nil cgroup manager as proof that the requested limit applies. However, [cgroup.go:599](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-gomemlimit-991/internal/cgroup/cgroup.go:599) falls back to a plain start when group creation fails, and line 607 ignores limit-write errors for ordinary flat starts. Those children receive a default derived from a cap they never acquired.  
   **Fix:** carry the actual containment outcome into environment construction and omit the injected default on uncapped fallbacks. Add a regression covering failed group creation or `memory.max` application.  
   **Invariant:** the default derives from the cap applied to this start, not merely the requested tier.

2. **P2 — Claim-backed binary launches miss the default.**  
   [claim_snapshot.go:224](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-gomemlimit-991/internal/activator/claim_snapshot.go:224) constructs the environment without `withGoMemLimit`, then independently records the limit at line 231. [claimproduction.go:590](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-gomemlimit-991/internal/host/claimproduction.go:590) forwards both. The root launcher preserves that environment at [claimlaunch_authority.go:64](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-gomemlimit-991/internal/host/claimlaunch_authority.go:64) and starts the capped unit. With claims enabled and no app override, this binary instance receives no default.  
   **Fix:** compose the default from the captured launch limit for claim-backed serving launches too, keeping move pins independent of platform defaults and preserving launch identity/adoption checks.  
   **Invariant:** every in-scope capped binary instance launch receives the default.

3. **P2 — Tests do not protect against rereading the live tier.**  
   Every nested test case sets a fixed `rt.Size` at [gomemlimit_test.go:189](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-gomemlimit-991/internal/activator/gomemlimit_test.go:189). Reverting [containment.go:374](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-gomemlimit-991/internal/activator/containment.go:374) to `b.tier(rt).MemoryMax` would therefore leave these tests passing. The flat cases likewise use fixed sizes. A second live-tier read could return a different value without these tests detecting the regression.  
   **Fix:** inject a tier provider that returns different limits on successive calls, assert one read, and compare the launch environment with the applied/requested cap. Include an explicit supplied-tier case for generation zero.  
   **Invariant:** environment construction and containment use one captured tier.

4. **P2 — The documentation overstates the default’s scope.**  
   [cli.md:1216](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-gomemlimit-991/docs/site/cli.md:1216) promises the default for instances generally. Lines 1220–1223 then say seeds and `carlos run` receive the same environment. They do not receive this default; rootfs launches also omit it, and gVisor retains root’s fixed value rather than this calculation or an app override.  
   **Fix:** explicitly limit the statement to capped native binary serving processes and clarify the seed, command, rootfs and gVisor exceptions.  
   **Invariant:** documented launch behavior matches the implemented scope.

No P3 findings.

## Census verdict

These approvals concern the submitted changes’ classes, claims and authority boundaries; they do not dismiss the functional findings above.

| Unit or envelope | Verdict |
|---|---|
| `ExecBackend.spawnUnitFrom` — **body**, retained `legacy / accepted-legacy` | **APPROVED.** [backend_exec.go:2904](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-gomemlimit-991/internal/activator/backend_exec.go:2904) captures the tier and changes child environment composition. The same tier reaches `startRole` at line 2961. Existing launch gates, start-identity validation and termination handling remain intact. |
| `ExecBackend.spawnChildFrom` — **sites**, retained `legacy / accepted-legacy` | **APPROVED.** [backend_exec.go:2605](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-gomemlimit-991/internal/activator/backend_exec.go:2605) moves the existing tier lookup to the caller; line 2692 passes it onward. The additional whole-route site introduces no new read source or authority. |
| `ExecBackend.startRole` — **sites**, retained `authority / E2` | **APPROVED.** [containment.go:359](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-gomemlimit-991/internal/activator/containment.go:359) retains sandbox and claim refusals before dispatch, folds the tier lookups, and preserves the supplied tier across start variants. |
| `internal/activator` envelope | **APPROVED.** The new [helper:32](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-gomemlimit-991/internal/activator/gomemlimit.go:32) performs map lookup and child-environment composition only. No new privileged input source or weakened check. |
| `internal/cgroup` envelope | **APPROVED.** [cgroup.go:167](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-gomemlimit-991/internal/cgroup/cgroup.go:167) adds only the specified arithmetic; containment behavior is unchanged. |

`git diff --check` passed. Targeted tests could not start because the read-only sandbox denied Go’s build directory. Census tests were not executed. Network restrictions also prevented reading discussion #991; its correction was assessed as recorded in the brief. No files were edited.

**READY AFTER FIXES**