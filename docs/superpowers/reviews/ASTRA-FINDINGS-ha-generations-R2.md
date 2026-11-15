Round 2, commit `4d99ceca`.

| Previous P1 | Disposition |
|---|---|
| **gen-1.1 — History continuity** | **Partly resolved; still P1.** §4 copies the newest L0 **at or below** `T`, but it must establish position **at `T`**. A predecessor can have L9 through 100 and L0 only through 90: snapshots use the [local DB position](/home/paulca/go/pkg/mod/github.com/benbjohnson/litestream@v0.5.14/db.go:2338), while [startup reads L0](/home/paulca/go/pkg/mod/github.com/benbjohnson/litestream@v0.5.14/db.go:1414). The successor resumes at 91; its writes through 100 are hidden by the copied L9. The no-L0 fallback does not cover this case. Require a baseline establishing both positions at `T`, or refuse before starting. |
| **gen-1.2 — Referenced-version lifetime** | **Resolved.** Exact-version copies remove the long-lived noncurrent-version dependency. |
| **gen-1.3 — Ownership compatibility boundary** | **Resolved at design level.** The revised release owner remains HA and fails old HA acquisition. Held-lock protection depends on the specified gate, floor and advance refusal release. |
| **gen-1.4 — History across relocation** | **Partly resolved; still P1.** Copying every generation addresses missing objects and version-ID remapping. Namespace collisions and changed timestamps still break retained history; see gen-2.2 and gen-2.3. |

New findings:

1. **P1 — The drain does not prove every request completed.**  
   **Family: G1, predecessor-request completion; §5.2.** Disabling store compaction/retention monitors leaves `Replica.MonitorEnabled` on. [`DB.Close`](/home/paulca/go/pkg/mod/github.com/benbjohnson/litestream@v0.5.14/db.go:767) cancels its context; its [shutdown retry loop](/home/paulca/go/pkg/mod/github.com/benbjohnson/litestream@v0.5.14/db.go:884) can subsequently return success after an ambiguous attempt. Separately, [`FinishSnapshot` records snapshot failure outside `finishErr`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-generations/internal/lease/release.go:243). Waiting for the scheduler and obtaining a successful final sync therefore permits a drained marker while an earlier request can still land in the reused generation. Require completion accounting for all mutation attempts, including replica sync, final snapshots and retries; uncertainty must permanently disqualify that release from reuse.

2. **P1 — Imported generation names can collide with destination generations.**  
   **Family: G1/G3/G5, history across relocation; §§3, 6.3.** `g-N` is unique only within one lock’s counter. [`MirrorPrefix` deliberately excludes `lock.json`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-generations/internal/lease/mirror.go:231), so destination counters remain independent. Imported history can already contain `g-2` when the destination creates its new `g-2`. Copying history then shares a prefix with the current writer; retained files can overwrite or outrank its baseline. Give imported generations collision-free identities and remap references, or refuse such moves before copying.

3. **P1 — Whole-prefix copies destroy historical PITR timestamps.**  
   **Family: G4/G5, history across relocation; §§6.2–6.3.** Today’s [`ListLevel`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-generations/internal/dbdoor/plan_from.go:30) explicitly uses S3 `LastModified` as `CreatedAt`. Copies receive new modification times, while copied `history` entries retain their old tenure intervals. After a move, an in-window `--at` before the move selects the correct historical generation but excludes its newly dated files. Preserve the original PITR timestamps through copying and require readers to use them.

4. **P1 — One restore can resolve different generations.**  
   **Family: G4, reader history identity; §6.1.** The claim-free DB door resolves [each listing](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-generations/internal/lease/../console/apidb.go:307) and [each download](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-generations/internal/console/apidb.go:354) independently. Switching these calls to the current-head resolver allows a listing from G and a download from H. After an unclean fork, identical TXID coordinates can contain different histories. Specify one generation binding across the complete restore—listings, downloads and retries—with a refusal/restart on mismatch. Returning an ETag without that contract does not fence the read.

**Stopping rule 2 applies:** history continuity and history across relocation remain faulty in consecutive rounds. Before a third fix, choose an upfront refusal, a feature cut, or one centrally enforced invariant with witnesses. I recommend refusing unsupported baseline shapes and generation-aware moves until their invariants are established.

**§10 recommendations:** server-side copies; remove expiry waits only after the complete fence is verified; retain per-holder generations until the drain proves request completion.

Source review only. No files changed, tests run, or oldest-live-binary verification performed.

**NOT READY**