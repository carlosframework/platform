Round 3, commit `c746bfc3`.

| Previous finding | Disposition |
|---|---|
| gen-1.1 — History continuity | **Resolved at design level.** §4 requires both positions at the newest L0 TXID and refuses unsupported baselines. |
| gen-1.2 — Referenced-version lifetime | **Resolved.** Copies remove the enduring version-ID dependency. |
| gen-1.3 — Ownership compatibility | **Resolved at design level.** Release-marker refusal matches `HAOn`/`ParseOwner`; held locks still require the specified gate and floor. |
| gen-1.4 — History across relocation | **Resolved by scope cut.** Pre-landing history is explicitly unavailable. |
| gen-2.1 — Drain completion | **Resolved by scope cut.** Every take creates a generation. |
| gen-2.2 / gen-2.3 — Imported names and timestamps | **Resolved by scope cut.** Landing assigns its own generation and imports no history. |
| gen-2.4 — Restore generation binding | **Resolved.** §6.1 binds listings, downloads and retries. |

New findings:

1. **P1 — The files fence does not cover an absent manifest.**  
   **Family: predecessor-request fencing; §7.** An absent manifest is a supported restore baseline, with no ETag ([publisher.go:153](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-generations/internal/hostfiles/publisher.go:153)). A predecessor’s first manifest PUT can remain outstanding while its successor restores an empty tree. The prescribed `If-Match` rewrite cannot fence that absence. Skipping it permits the predecessor’s manifest to appear after takeover; attempting it without an ETag cannot complete the wake.

   Require an empty, generation-stamped manifest created with `If-None-Match: *` before serving. A conflict must fail/restart the wake, and the publisher must continue from the successful fence’s returned baseline.

2. **P1 — The narrowed move drops current non-database state.**  
   **Family: complete state across relocation; §§6.3–7.** Staging now copies “head.json and the current generation only,” and landing replaces whole-prefix promotion with the database start protocol. This excludes `files/0/` and root-level build state. Today the move explicitly carries request state into the prefix before mirroring ([movespass.go:1616](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-generations/internal/host/movespass.go:1616)); files restoration treats a missing manifest as an empty tree ([hawake.go:715](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-generations/internal/activator/hawake.go:715)). A fresh destination loses that state; a returning destination can retain stale state.

   Preserve transfer and authoritative installation of current non-database state, including the files manifest and its objects, while excluding old database generations. Alternatively, refuse generation-enabled moves in v1.

3. **P2 — Distinguish first creation from predecessor restoration.**  
   **Family: bootstrap availability; §4.** The no-L0 refusal needs an explicit boundary around the existing proven-empty first-wake path ([hawake.go:525](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-generations/internal/activator/hawake.go:525)). State whether creation bypasses §4 or establishes an empty generation, including recovery before its first upload. Otherwise the universal start wording sends a new instance into the no-L0 refusal.

**§10 recommendations:** server-side copies; remove waits only after the complete fence passes its drills; accept per-wake copies initially; accept unsupported-baseline refusals for existing data. Cut generation-enabled moves until current-state transfer is complete.

The P1s have separate causes. Refusing absent-manifest wakes and generation-enabled moves would remove their affected cases. Round 3 exhausts the budget; further review requires Paul’s approval.

Source review only. No files changed, tests run, or oldest-live-binary verification performed.

**NOT READY**