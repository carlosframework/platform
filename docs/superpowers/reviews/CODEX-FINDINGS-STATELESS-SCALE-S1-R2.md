# Astra findings: #892 S1 census after merging main, round 2

Reviewer: Astra (codex exec -m gpt-6-astra, effort high, read-only), brief CODEX-REVIEW-BRIEF-STATELESS-SCALE-S1-R2.md, tip 819b7cfb. Final answer verbatim below.

**P1: none. P2: none. P3: none.** Round 1 had no outstanding findings.

Reviewed commit `819b7cfb4f26719583b9ae1143e629dcf0199c33` against amadan’s `origin/main` at `d3266e8e6fbbad5367453a9d75ed016182b84a84`.

The `spawnRootfs` merge resolution preserves both parents’ changes without meaningful reordering. `withMemoryVar` wraps the completed environment composition; `warnUndeclaredMailBuild` remains immediately afterward, before the launch-file write and execution gate. The warning neither modifies that environment nor changes the requested memory limit.

All paths below are under `internal/activator/`; ranges identify lines read.

| Unit | Verdict | Lines read | Reason |
|---|---|---|---|
| `ExecBackend.spawnRootfs` | Approve | `rootfs.go:331–446`; `mailbuild.go:12–59` | Uses `tier.MemoryMax`, also passed to root at line 388. Preserves gates, identity validation, refusal handling and retained file environment. No new read source or root authority. |
| `ExecBackend.rootfsCmdVars` | Approve | `rootfsenv.go:39–46,56–63`; `cmdunit.go:209–239`; `backend_rootfs.go:385–407` | Removes the name after composition; release inherits removal. Existing socket, database and credential handling remains intact. |
| `ExecBackend.rootfsTTYVars` | Approve | `rootfsenv.go:48–54`; `cmdunit.go:232–239`; `backend_rootfs.go:385–407` | Removes the name from the final session environment without weakening existing checks or introducing reads. |
| `ExecBackend.rootfsWorkerVars` | Approve | `rootfsenv.go:65–76`; `backend_rootfs.go:563–651` | Uses `g.Tier.MemoryMax`, matching root’s request at line 623. Overrides tenant input while preserving storage-mode handling and launch checks. |
| `internal/activator` envelope | Approve | Above; `rootfsenv.go:19–37`; `backend_exec.go:2883–2912,3624–3654`; `prepare.go:344–373`; `rootfs_memoryvar_test.go:1–134`; `rootfs_invariants_test.go:1197–1220`; `rootfsenv_test.go:55–98` | All changed production functions preserve existing root boundaries. The helper copies maps and formats an existing integer. Changed tests cover requested limits, tenant overrides, one-shot removal, rounding and input preservation. |

The census chain retains main’s entries and appends the S1 overlay. All four units retain their recorded dispositions.

Source review only: no Go commands or tests ran, as instructed. No files changed or external verdicts posted.

**READY**