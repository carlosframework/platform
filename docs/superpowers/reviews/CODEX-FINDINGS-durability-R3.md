- P1-2: **resolved** — recovery remains held until installation and verification finish.
- P1-6: **resolved** — restore verifies complete transitive dependencies and reports fallbacks.
- P1-14: **resolved** — one classifier excludes raw platform secrets and generated configuration.
- P2-9: **resolved** — drills never claim “current.”
- P2-10: **resolved** — the drill host has a separate writable status bucket.
- P2-15: **resolved** — group registries are explicitly rebuildable, outside replication.

Reviewed rev 4 at `9c4a6b6e`; the design is unchanged at checkout `7f0c5ef1`. No files changed, subagents spawned, or tests run. Live facts were assessed for internal consistency only. #284 slice A remains an ordering dependency.

**P1-16 — §8: Rootfs hosts cannot use the specified recovery path.**

**Problem and evidence:** [Design:981](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:981) sends lost-region tenant hosts through `--from --recovery`. However, the create door rejects seeded creates for rootfs apps before reaching the seed handler ([rootfs.go:309](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/console/rootfs.go:309)). Record validation independently rejects any rootfs record carrying a seed ([runtime.go:59](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/provision/runtime.go:59)). The named recovery exceptions omit rootfs ([design:1057](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:1057)).

**Failure scenario:** A platform-hosted rootfs tenant loses its region. Its backups exist, but the prescribed recovery command refuses it. Adding `recovering` to seed states does not remove either runtime refusal.

**Concrete fix:** Explicitly refuse rootfs region recovery and disclose the resulting coverage limitation, or specify a rootfs recovery path that preserves the installation hold without assuming ordinary seeds support that runtime.

**Fault family:** Every promised recovery class must have an executable restoration path.

**P2-17 — §§5.1–5.2: Excluding group boxes from drills also excludes their tenant replicas.**

**Problem and evidence:** [Design:484](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:484) limits both `restore-verify` and `hibernate-verify` to fixed boxes. Group registries need no replication, but group-hosted tenants still have replicas. `HibernatingHosts` selects precisely those activator-owned databases, independently of box-wide configuration ([hibernate_verify.go:45](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/ops/hibernate_verify.go:45)).

**Failure scenario:** A group-hosted replica receives no scheduled source drill or daily freshness-unknown evaluation. Weekly sampling of three offsite hosts does not guarantee coverage of it.

**Concrete fix:** Exclude only box-wide replication and its drill on group boxes. Assign scheduled tenant-replica verification, bound duplicate work across group members, and budget its requests.

**Fault family:** Every claimed recovery source needs recurring proof.

**P2-18 — §§5.5, 9: The discovery budget leaves additional relists unbudgeted.**

**Problem and evidence:** [Design:725](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:725) requires full scans every 45 minutes plus relists every 15 minutes. At its stated 3,100-page bound, full scans alone consume `32 × 3,100 = 99,200` LIST requests daily. [Section 9:1099](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:1099) supplies approximately 100,000, without bounding the extra relists.

**Failure scenario:** More prefixes become active without the corpus growing. The copier exceeds the stated budget or stretches discovery beyond its promised bound.

**Concrete fix:** Separate the steady baseline from additional relist costs. State the active-page allowance, any scan/relist deduplication, and when that combined workload triggers Q8’s longer recovery window.

**Fault family:** Discovery latency and request accounting must describe the same workload.

The sole P1 comes from assuming every runtime supports seeded recovery. Refusing rootfs recovery up front, or cutting that recovery promise, removes it if the limitation is explicit. This is the final review round; the P2s require no reopening.

**NOT READY**