Round 1, commit `b31a503b`. **Four P1 findings.**

1. **P1 — A snapshot-only base resets replication to TXID 1.**  
   **Family: history continuity; §§3.1, 5.1.** The usual clean-handover base contains only L9. Both `checkDatabaseBehindReplica` ([db.go:1414](/home/paulca/go/pkg/mod/github.com/benbjohnson/litestream@v0.5.14/db.go:1414)) and `Replica.calcPos` ([replica.go:210](/home/paulca/go/pkg/mod/github.com/benbjohnson/litestream@v0.5.14/replica.go:210)) inspect **L0 only**. On a cold restore, neither establishes `base.txid`; the first local sync starts at 1. With a base snapshot through TXID 100, successor writes below 100 are then skipped by restore in favour of that snapshot. This is data loss, not merely extra snapshot bandwidth. Specify a bootstrap mechanism that establishes both local and replica positions at the pinned boundary, including snapshot-only and compacted-only bases.

2. **P1 — The six-hour snapshot target does not guarantee pin survival.**  
   **Family: G5, referenced-version lifetime; §§5.3, 8.** A predecessor’s late overwrite makes a pinned version noncurrent. If its successor crashes before becoming self-contained and receives no wake for seven days, lifecycle can permanently delete the only baseline. Repeated short generations can also inherit an already-aged pin; their new take times do not restart its expiry. Historical restores still need earlier bases after the current generation becomes self-contained. The bucket’s [unconditional lifecycle rule](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-generations/infra/modules/deployment-buckets/main.tf:106) does not consult references. An alarm cannot enforce G5. Specify storage protection or durable immutable copies covering every live and historical dependency, including sleeping instances.

3. **P1 — The old-binary fence opens the legacy acquire path.**  
   **Family: ownership compatibility boundary; §9.** The proposed formats correctly make old `HAOn` false and make `ParseOwner` reject `;gen=1`. However, [takeLegacy](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-generations/internal/lease/legacytake.go:61) accepts an expired lock precisely when `HAOn` is false. Thus an old legacy-route wake or [move checkpoint](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-generations/internal/lease/lease.go:531) can take a v2 release marker immediately and write the root layout. Preserve old HA recognition while making old HA acquisition refuse the payload. Test both acquisition paths, not just `DecideAcquire`.

4. **P1 — Moving only the current generation loses retained restore history.**  
   **Family: G4/G5, history across relocation; §§6.2–6.3.** A self-contained current snapshot removes dependencies for latest restore only. Copying `head.json` and that generation omits earlier generations and historical head versions still required by `history`. Cross-bucket copies also receive new version IDs; copying JSON does not translate its pins. After landing, an otherwise valid `--at` request into a previous generation cannot resolve. Specify either copying and remapping the retained dependency graph, or retaining explicitly addressed source history until its restore window closes.

For §10: **Q1:** prefer references once G5 has enforceable protection. **Q2:** remove the termination expiry wait once the complete fence works. **Q3:** keep one generation per holder; measure before considering coalescing.

Source review only; no files changed, tests run, or oldest-live-binary verification performed.

**NOT READY**