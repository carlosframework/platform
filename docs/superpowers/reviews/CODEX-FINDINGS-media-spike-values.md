# Astra findings: media-spike-values, round 1 of 3

Reviewer: gpt-6-astra, reasoning effort high, read-only. Brief: `CODEX-REVIEW-BRIEF-media-spike-values.md`. Reviewed tip 2d5eb9f5cfbf444ef7450434427d40181a276c8a. The report below is the reviewer's final message, unedited.

---

No P1 findings.

- **P2 — Check 7: the simulation permits incorrect weights on retired settlements.** [invariants_test.go:382](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/media-spike-values/internal/sim/mediajobs/invariants_test.go:382) accepts weight 1 for every `retired` row, including one retired **after** its above-1080p result was read. That case must retain weight 2, as [track.go:248](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/media-spike-values/internal/mediajobs/track.go:248) currently does. A regression charging that fallback at weight 1 would pass this checker. The simulation records facts when the codec writes them ([world_test.go:480](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/media-spike-values/internal/sim/mediajobs/world_test.go:480)), so it cannot distinguish the two retirement cases. **Fix:** record successful result reads and add witnesses for retirement before and after reading a 4K result, requiring weights 1 and 2 respectively. **Fault family:** I3—settlement weight must reflect the source facts actually read.

- **P2 — Check 9: the allowance copy overstates failed-job charges.** [media-conversion.md:220](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/media-spike-values/docs/site/media-conversion.md:220), repeated in `docs.media.allowance.3`, says failed above-1080p video uses weight 2 unless the engine never read it. An honest short-class job probes a 4K source, refuses it with `needs_long_class`, and charges weight 1: [media.go:122](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/media-spike-values/internal/media/media.go:122) caps the weight by class. Likewise, the engine may read a source but leave no result for the console; that also charges weight 1. **Fix:** describe both exceptions explicitly: short-class failures use weight 1, and video settlements without source facts read by the console use weight 1. Update the page and deck together. **Fault family:** the published billing explanation must match settlement accounting.

No P3 findings.

Wire compatibility: mixed versions break video conversions. A new console sends `dr`/`hl`, which an old image’s strict decoder rejects; a new image can emit `hdr`, which an old console rejects. The new reader accepts older results without `hdr`. These mixed-version failures are not stated in A7; they are acceptable under the brief’s premise that no deployment runs the engine yet, provided initial activation pairs the console and image from this release.

Validation: `git diff --check` passed. Targeted Go tests were blocked by the read-only filesystem before execution; the reported simulation runs were not independently reproduced. GOCACHE remained unset.

Census verdict — **approve** `internal/plans`: [catalog.go:54](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/media-spike-values/internal/plans/catalog.go:54) changes only a comment, introducing no root reads or weakened checks. Independently recomputed the envelope hash; it matches [the overlay at line 3](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/media-spike-values/internal/provision/testdata/plan14-root-reads-media-spike-values.tsv:3).

**READY AFTER FIXES**