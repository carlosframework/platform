1. **P2 — Verification rejects supported file/directory conflicts.** [internal/hostfiles/present.go:27](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-1b-next-build/internal/hostfiles/present.go:27) requires every live manifest entry to exist as a regular file. Existing `Restore` supports overlapping entries such as `a` and `a/b`, restoring whichever has the newer sequence. `Present` cannot accept that successful restore, so `EnsureLocal` repeatedly repairs it without reaching probing. Share Restore’s conflict resolution and test both directions.

2. **P2 — A transient claim failure discards a successful probe.** [internal/hostrelocate/participant.go:229](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-1b-next-build/internal/hostrelocate/participant.go:229). If the claim read or `RecordProbe` CAS fails after `ProbeWake` succeeds, the healthy probe remains live without a recorded result. On the next pass, preflight sees P already opened and changes the operation to `probe_failed`. Recover the existing probe’s operation/session-bound result before considering another attempt. C11 concerns launching another attempt; this case needs no new launch.

3. **P2 — Repair can invalidate the install receipt it must satisfy.** [internal/host/relocationeffects.go:306](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-1b-next-build/internal/host/relocationeffects.go:306). When a missing file requires repair after an ordinary configuration change, installation renders the current configuration and writes a new journal digest. `EnsureLocal` then verifies against the original receipt, ignoring the repaired receipt’s digest. Subsequent retries keep failing that comparison. Preserve the recorded render or safely update the receipt before admission; test repair across a configuration change.

**Verdict: not ready to merge dormant.** These findings need fixes. Task 11’s joint review and branch checks also remain explicit merge gates.

Reviewed through `a9650a52`. `git diff --check` passed. Targeted tests could not start because Go’s build directory is read-only.

---

**FIRST PROMPT:**
Review `cf22260a..HEAD` using the stage B review brief.

**WHAT:**
Review stage B’s implementation and activation gates.

**STATUS:**
Review complete: three P2 findings; no files changed.

**NEEDED:**
Nothing for this review.

**RECOMMENDED:**
Fix the three findings, add regression coverage, and complete Task 11 before landing.

**SESSION:**
Safe to close. No processes left running; the read-only environment prevented saving `.claude/HANDOFF.md`.