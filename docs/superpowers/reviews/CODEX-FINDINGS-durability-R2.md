- P1-1: **resolved**.
- P1-2: **partly** — fresh identities avoid copied locks, but recovery does not prevent launch before installation finishes.
- P1-3: **resolved**.
- P1-4: **resolved**.
- P1-5: **resolved**.
- P1-6: **partly** — files-publication dependencies are covered; app-release dependencies are described incorrectly.
- P2-7: **resolved**.
- P2-8: **resolved**.
- P2-9: **partly** — checking checkpoint completion does not make the main-file counter a reliable freshness witness.
- P2-10: **partly** — the drill host cannot publish its verdict with the specified credentials.
- P2-11: **resolved**.
- P2-12: **resolved**.
- P2-13: **resolved**.

Reviewed rev 3 at `88080932`; its specification is unchanged at checkout HEAD `435caec0`. No files changed, subagents spawned, or tests run. Live facts were assessed for internal consistency only. #284 slice A remains an ordering dependency.

**P1-2 — §8: A new hostname does not hold recovery installation closed.**

**Problem and evidence:** [Design:910](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:910) assumes the new host receives no traffic before its hostname is handed out. However, `--from` publishes the seed and bumps the serial immediately ([apiinstanceseed.go:544](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/console/apiinstanceseed.go:544)). A ready replica seed proceeds through ordinary provisioning without an installation hold ([seedreconcile.go:108](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/provision/seedreconcile.go:108)).

**Failure scenario:** A request reaches the new platform hostname before the runbook installs the old files, database siblings and `.env`. Its first launch can mint and publish a new key because its new prefix has no escrow. Recovery then installs the old key and files beside a running process using different state.

**Concrete fix:** Reserve recovery creates under a durable hold before making them runnable. Release that hold only after the complete database set, files, original secrets and private-store copy are installed and verified. Every launch and mint path must honor it.

**Fault family:** Restored data must have coordination state usable exclusively by its new execution authority.

**P1-6 — §5.5: App-release checkpoints omit a required dependency layer.**

**Problem and evidence:** [Design:681](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:681) defines a release unit as “one pointer version and the artifact it names.” An app channel pointer names a **version and manifest digest**, not an artifact ([release.go:213](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/release/release.go:213)). Recovery must fetch that version’s manifest ([release.go:830](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/release/release.go:830)), which names the artifacts uploaded separately ([release.go:779](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/release/release.go:779)). The specified catch-all treats those objects independently.

**Failure scenario:** A promoted pointer is copied during a changed-unit pass before discovery copies its new manifest and artifacts. Its declared unit completes, and the checkpoint advances, but adoption after restore cannot load the referenced release.

**Concrete fix:** Define dependencies for every supported pointer shape. For app channels, require pointer → verified manifest → every required artifact, including retained rollback targets if rollback is promised. Advance the checkpoint only after that transitive set is present.

**Fault family:** An advertised recovery point must contain a complete, internally consistent object set.

**P1-14 — §§5.3–5.4: Widened file publication exposes rendered secrets.**

**Problem and evidence:** [Design:531](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:531) includes every instance-directory entry, excluding databases and runtime files. That includes `<host>.config.env` ([paths.go:52](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/activator/paths.go:52)), containing decrypted secret values ([materialize.go:54](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/appconfig/materialize.go:54)). Section 5.4 seals the host-env item and trio, but does not cover this separate rendered file. The ordinary publisher uploads its input bytes directly ([publisher.go:168](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/hostfiles/publisher.go:168)). The HA authority explicitly excludes generated config and sidecar environments from replication ([HA design:335](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md:335)).

**Failure scenario:** A non-HA host’s publication uploads its rendered secret configuration unsealed. A bucket reader without the deployment or fleet decryption key can read those secrets; the copier receives them in plaintext.

**Concrete fix:** Exclude generated config and sidecar environments and regenerate them from sealed configuration. Explicitly exclude the raw host-env/trio paths from ordinary publication when their sealed representations are published. Enforce this classification in one place.

**Fault family:** File publication must preserve the secrets’ existing decryption boundary.

**P2-9 — §5.2: Fully checkpointed WAL does not prove counter-based freshness.**

**Problem and evidence:** [Design:458](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:458) treats `mxFrame == nBackfill` as sufficient to make the main-header counter a true watermark. The existing comparison accepts an equal counter ([freshness.go:105](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/ops/freshness.go:105)). SQLite does not guarantee that counter advances for each WAL transaction. [https://www.sqlite.org/fileformat2.html#file_change_counter](https://www.sqlite.org/fileformat2.html#file_change_counter)

**Failure scenario:** Replication stops; an application updates existing rows without changing page 1, then checkpoints. All frames are backfilled, but the stale replica and source retain equal header counters. The drill reports current.

**Concrete fix:** Report freshness unknown whenever counter equality cannot establish currency, including this case. A stronger pass needs a content or replication-position witness covering the committed state. Retain the promised alert for repeated unknown results.

**Fault family:** Restore integrity must not be presented as proof of replication currency.

**P2-10 — §5.2: The drill host’s verdict write lacks authorization.**

**Problem and evidence:** [Design:481](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:481) gives the drill host read-only destination credentials, then requires it to write `_status/drill.json` ([design:487](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:487)).

**Failure scenario:** Successful drills cannot publish their verdict. The copier continually reports an overdue drill.

**Concrete fix:** Grant a narrowly scoped write to that status key, or specify a separate writable status destination, while retaining read-only access to backup data.

**Fault family:** Every claimed recovery source needs recurring proof and an independent failure signal.

**P2-15 — §5.1: Group-box replication requirements contradict each other.**

**Problem and evidence:** The generator “always claims the box registry, on every box kind” ([design:411](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:411)). The next paragraph says group boxes have nothing to replicate box-wide and consequently receive no configuration ([design:417](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:417)).

**Failure scenario:** Following the latter rule leaves group registries unreplicated despite the universal coverage requirement; following the former creates an unbudgeted group-box replicator.

**Concrete fix:** Choose one rule explicitly. Either replicate group registries and include their bootstrap, drills and request cost, or declare them rebuildable and remove them from the universal replication claim.

**Fault family:** Coverage, bootstrap behavior and request accounting must describe the same replication set.

The recurring families P1-2, P1-6, P2-9 and P2-10 now have findings in two consecutive rounds. Stopping rule 2 applies before another fix: refuse the affected case, cut the feature, or enforce the invariant in one place with a guard test or simulation.

**NOT READY**