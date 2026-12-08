- R1 P1-1 — **Partly resolved:** renewal can still erase a lapse during store calls; carried forward below.
- R1 P1-2 — **Resolved:** acceptance and folding recheck expiry after blocking work.
- R1 P1-3 — **Resolved:** currency mismatches reach durable refusal recording; replay logging is deduplicated.
- R1 P1-4 — **Resolved:** restore state gates revision persistence, including racing `ErrRestorePending`.
- R1 P2-5 — **Resolved:** strict nested decoding has explicit witnesses.
- R1 P2-6 — **Resolved:** underlying request counts are reconciled with wrapper counts.
- R1 P2-7 — **Resolved:** the held-revision floor has an independent witness.

1. **P1 — Task 3: renewal still erases a lapse during store I/O.**  
   The previous snapshot is checked at `t1`, before `RestorePending`, `SeenRevision` and `RecordRevision`. Acceptance subsequently checks only the candidate’s expiry before replacing the snapshot. Step 5 checks the replacement. Evidence: [plan:479](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-2-authority.md:479), [plan:504](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-2-authority.md:504), [plan:513](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-2-authority.md:513).

   **Failure scenario:** accept revision 1 at T; subsequent reads fail. At T+15m, GET returns revision 2 with unchanged parents and a fresh expiry. Step 2 finds the old lease live at the exact boundary. `RecordRevision` advances time to T+15m+1s. Acceptance replaces the now-lapsed snapshot with `lastOK=T+15m`; neither the revocation predicate nor step 5 cuts anything. Existing streams survive the lapse, violating [§5.3:712](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:712). A blocking `RestorePending` creates the equivalent gap before 304 renewal.

   **Concrete fix:** centralize snapshot renewal/replacement behind a fresh check of the previous snapshot, after blocking calls and before replacement. Add clock-advancing witnesses for both 200 acceptance and 304 renewal.  
   **Fault family:** lease lapse must terminate existing streams.

   This family has findings in two consecutive rounds. Stopping rule 2 applies before another patch: Paul chooses upfront refusal, removal of automatic recovery, or centralized enforcement with a guard test. Recommend centralized enforcement.

2. **P2 — Task 1: the signing-side size limit has no test witness.**  
   The plan promises that signing cannot publish something the gateway refuses, but the only size test exercises `Verify`; it does not exercise oversized output from `Sign`. Evidence: [plan:252](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-2-authority.md:252), [plan:276](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-2-authority.md:276).

   **Failure scenario:** sufficiently many otherwise valid apps or credits produce a signed wrapper exceeding 16 MiB. A signer without an encoded-size check passes the specified tests while producing an object the reader necessarily rejects.

   **Concrete fix:** explicitly require `Sign` to check the final wrapper’s byte length and return `ErrInvalid` above `MaxWireBytes`. Test this with a shape-valid oversized object and make removal of that check fail the test.  
   **Fault family:** signed projections must satisfy the reader’s wire-size limit.

**NOT READY**