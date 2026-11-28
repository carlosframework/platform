Reviewed rev 3 at `bd3753dd5b381acd5a892d954c4843876c8abd06`. Round 3, final. Read-only; no files changed.

| Round 2 finding | Result |
|---|---|
| R2-1. Import journals without route rows | **ADDRESSED** — rule 6 selects journal hosts, rule 7 includes their apps, and acceptance covers rollback and cleanup. [spec:84](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/specs/2026-11-27-s3-polling-4-design.md:84) |
| R2-2. Diagnostic equivalence | **ADDRESSED** — G2 explicitly permits skipped-read diagnostics and job-status changes; the oracle incorporates that exception. [spec:53](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/specs/2026-11-27-s3-polling-4-design.md:53) |

1. **P1 — Startup admission also consumes whole-scan completeness, without an active departure.**

   **Invariant: filtering preserves completeness and refusal gates.** [Rule 9](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/specs/2026-11-27-s3-polling-4-design.md:98) requires full judging when a departure scan is in progress, but the agent also checks departure-inventory completeness before recording `Reconciled: true` for startup admission at [agent.go:2377](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/host/agent.go:2377).

   Consider a starting box with its record view armed, no pending departure, and an unrelated remote record whose slot GET fails. The record matches none of rules 1–7. Today its failure populates `unread`, making the instance inventory incomplete at [reconcile.go:1507](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/provision/reconcile.go:1507). Startup cannot acquire its `Reconciled` fact. Filtering removes that failure; with the other startup conditions satisfied, admission can open at [group_admission.go:189](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/host/group_admission.go:189).

   Interpreting rule 9 as merely `cfg.Departures != nil` avoids this change but defeats the advertised box savings: every production reconcile unconditionally calls `DepartureInventory.Begin` at [agent.go:2330](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/host/agent.go:2330).

   **Required:** Define the full-scan trigger explicitly, including startup admission, and prevent filtered inventories from certifying whole-set completeness. Add a deterministic startup witness comparing `Reconciled`, admission, and hosting state with failure exclusively on an otherwise skipped record.

This remains in the completeness/refusal-gate family encountered in earlier rounds. The review budget is exhausted; I recommend retaining full Reconcile judging until that gate is defined centrally. No fourth round started.

**NOT READY**