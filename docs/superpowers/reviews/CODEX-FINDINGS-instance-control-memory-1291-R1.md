Reviewed `origin/main...8316ed897130d4dbe601919799d755209b030a9c`, round 1 of 3.

**P1 — Memory replacements silently fail across release versions.**  
Fault family: preserving mode-specific resource settings through upgrades and rollbacks.

The new template changes the anchor to `MemoryMax=256M`, and the new renderer accepts only that anchor ([claimunit.go:31](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-control-memory-1291/internal/host/claimunit.go:31)). However, `system apply` runs the installed binary’s renderer against the candidate binary’s staged template: staging happens at [systemapply.go:1445](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-control-memory-1291/internal/host/systemapply.go:1445), rendering at line 1643. Renaming the executable does not replace the running updater.

Replaying the exact replacements against both versions confirmed:

| Updater → template | Claims result | Demo-worker result |
|---|---|---|
| Old → new | 256M; missing `GOMEMLIMIT=192MiB` | **256M instead of 1 GiB**; missing `GOMEMLIMIT=768MiB` |
| New → old | **64M instead of 256M**; missing GOMEMLIMIT | **64M instead of 1 GiB**; missing GOMEMLIMIT |

This affects the first upgrade and a subsequent channel rollback, potentially OOM-killing control under workloads previously supported. The new tests exercise only matching renderer/template versions ([claimunit_test.go:410](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-control-memory-1291/internal/host/claimunit_test.go:410)).

**Fix:** support both template versions and provide a transition that already-installed updaters can handle—for example, deploy a compatible renderer before changing the template. Add mixed-version upgrade and rollback coverage. Merely accepting both anchors in this candidate does not fix the old updater installing it.

No P2 or P3 findings.

The other requested checks:

- **Matching versions:** all four modes render correctly. Claims retain 256M/192MiB; workers retain 1 GiB/768MiB; off and demo-box modes receive 256M.
- **Apply and restart:** installation performs `daemon-reload`, then restarts control before the edge ([systemapply.go:801](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-control-memory-1291/internal/host/systemapply.go:801)). The updater runs in a separate service. In-flight wakes can be interrupted, as already expected by this release sequence; the socket remains available. The compatibility finding above prevents unconditional approval of rollout.
- **Sizing:** 256 MiB is a reasonable incident mitigation on the stated 3.9 GB box. It adds at most 192 MiB to the previous ceiling, without reserving that memory. It does not bound concurrent starts or guarantee twelve starts under every workload. Systemd defines this as an absolute usage limit: [https://www.freedesktop.org/software/systemd/man/latest/systemd.resource-control.html#MemoryMax=](https://www.freedesktop.org/software/systemd/man/latest/systemd.resource-control.html#MemoryMax=).

Census verdicts concern root-read authority separately from the blocking compatibility defect:

| Card entry | Verdict |
|---|---|
| `claimunit.go:claimUnitContent`, lines 141–199 | **APPROVE** existing authority disposition: no added reads, caller-controlled paths or expanded permissions. |
| `carlos-instance-control.service:external`, lines 26–65 | **APPROVE** existing authority disposition: the approved ceiling increase preserves execution, environment sources and filesystem protections. |
| `internal/host` envelope | **APPROVE**: reviewed the renderer, its callers and all changed tests; no additional authority change. |
| `internal/host/units` envelope | **APPROVE**: only the control unit’s comment and memory ceiling changed. |

`git diff --check` passed. Targeted Go tests could not start because Go attempted to update `go.mod` in the read-only workspace. No files changed, reviewers spawned or full suites run.

**NOT READY**