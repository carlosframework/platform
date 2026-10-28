| Unit / envelope | Class / disposition | Verdict | Lines read |
|---|---|---|---|
| `cli.go:runShip` | Body change; `legacy`, `accepted-legacy` retained | APPROVE | [cli.go:2261–2485](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-4/cli.go:2261) |
| `.` | Source envelope re-pinned | APPROVE | `apimode.go:3320–3340,3460–3480`; `instances_cli.go:308–374,670–690`; `instances_rootfs.go:1–73`; `ship_rootfs.go:25–354`; `ship_check.go:188–258`; `ship_runtime.go:47–91`; `apimode_rootfs.go:31–60` |

P1: None.  
P2: None.  
P3: None.

Reviewed `origin/main...b0f90c61d01276cb43147ecc02e0137b27766b3c`, based on `674fec48`.

The five additional root-package files are correctly covered by the `.` envelope. Their changed declarations introduce no separately tracked read sites. The scanner intentionally omits declarations without such sites while fingerprinting their complete source files. Both Linux architectures include these files. I independently reproduced the envelope hash, `runShip` digest, and its two recorded read-site offsets; all match the overlay.

`--env` is refused unless `--check` is active. Its values enter a cloned container environment and become individual `-e KEY=VALUE` arguments. They do not modify the runtime CLI’s environment, the manifest’s process map, or either shipping payload. The check returns before publication. No production-root authority or existing validation is weakened.

No record-write site or inventory changed. The [task report](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-4/.superpowers/sdd/2026-10-28-rootfs-apps-4-console/task-10-report.md:17) records all three targeted census tests passing with main’s record-write inventory. My rerun could not start because the read-only sandbox denied Go’s build directory; that pass is reported evidence, not independently rerun evidence.

The temporary CLAIMS file was deleted as instructed. Its claim is preserved in the overlay and task report and agrees with the diff. No files were edited or subagents spawned.

READY