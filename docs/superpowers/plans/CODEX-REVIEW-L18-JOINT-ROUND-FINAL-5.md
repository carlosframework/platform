**Verdict: yes—relocation may merge dormant, subject to the required green CI gate.** Reviewed `c8aa4780` against model `3b895b42`. No new P1/P2/P3 findings in the two diffs.

- **Round-4 item 1 closed.** [relocationwake.go:147](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-1b-next-build/internal/host/relocationwake.go:147) forwards `Staged` through every successful selection. The regression test exercises real runtime admission/preparation and checks the activator’s required version equality.
- **Round-4 item 2 closed.** [regionha_test.go:2659](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-two-box-build/internal/sim/hostlife/regionha_test.go:2659) matches production’s recorded-admission check. Files protection, INV-30, and install parking now distinguish dirty returns without target admission.
- **The exclusion is sound.** [regionha_witness_test.go:1265](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-two-box-build/internal/sim/hostlife/regionha_witness_test.go:1265) excludes only the separate liveness check. Recovery uses the returned seal, so losing the old manifest need not prevent progress. The witness remains registered in `TestWitnesses`, requiring the mutation to fail INV-30.

Targeted tests could not execute: Go’s build-directory creation failed on the read-only filesystem. The full `internal/host` suite was not run.

---

**FIRST PROMPT:**
Review round 5 at `c8aa4780` against model `3b895b42`, read-only.

**WHAT:**
Confirm both fixes and judge the dormant merge.

**STATUS:**
Both findings closed; exclusion sound; no new findings. Test execution blocked by filesystem restrictions.

**NEEDED:**
Nothing for this review.

**RECOMMENDED:**
Land dormant through the reviewed branch once required CI is green.

**SESSION:**
Safe to close; no files changed or background processes started.