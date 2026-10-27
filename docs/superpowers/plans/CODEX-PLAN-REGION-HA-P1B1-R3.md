- **r2.1 P1 — Resolved by N-HA9:** takeover now requires expiry; the early takeover rows and 60-second settle are removed.
- **r2.2 P2 — Resolved:** finalization uses independent termination truth, passes visibility and expiry, and supplies confirmation and wake attempts before checking I5.
- **r2.3 P2 — Resolved:** Task 2 specifies describe and first-evidence logs; Task 6 specifies their collection.

Reviewed `region-ha-p1b1-takeover` at `1f187aeaf13ec5dac292629d0dcbcff99d18a7cb`. No files changed, subagents spawned, or tests run.

No P1 findings.

1. **P2 — Task 6, Step 2: complete the third-box configuration instructions.**

   [Plan:227](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/docs/superpowers/plans/2026-10-27-region-ha-p1b1-takeover.md:227) specifies copying `region-ie-b.tf` and changing three names. Those substitutions leave both output declarations named `ie_b_eip` and `ie_b_instance_id`, duplicating the declarations in the original file ([region-ie-b.tf:22](/home/paulca/amadan.net/carlos/platform-infrastructure/dev/region-ie-b.tf:22)). I verified this by applying the specified substitutions in memory.

   **Failure scenario:** following the recipe produces duplicate output definitions, preventing configuration validation. After correcting those names, the newly added module also needs installation before apply; OpenTofu documents that step under `init`. [https://opentofu.org/docs/cli/commands/init/](https://opentofu.org/docs/cli/commands/init/)

   **Fix:** explicitly rename the outputs to `ie_c_eip` and `ie_c_instance_id`, retain their references to `module.host_ie_c`, and run `tofu init` and validation before reviewing and applying the targeted plan.

   **Fault family:** drill reproducibility and acceptance evidence.

The remaining checks support the plan:

- **Single writer:** the new row preserves expiry and requires termination evidence. Competing survivors remain serialized by the conditional write and reclassification loop ([legacytake.go:82](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/lease/legacytake.go:82)). Same-box recovery retains its startup-sweep and acquired-here checks.
- **Evidence and identity:** the proposed predicate matches the relevant identity and state checks in `Verify`. Negative/error caching delays recovery without granting authority. Production identity becomes complete once and then remains stable; failed early wakes are removed so subsequent requests retry ([activator.go:1924](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/activator/activator.go:1924)).
- **Restore:** acquisition preserves the old view. `restorePlain` passes it to `restoreHA`; no marker prevents local reuse. Database restore is followed by clean files restoration, including the file-based secrets and platform environment ([backend_exec.go:844](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/activator/backend_exec.go:844), [hawake.go:434](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/activator/hawake.go:434), [hawake.go:605](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/activator/hawake.go:605)).
- **Simulation:** the proposed witnesses are catchable: hung-owner takeover violates the running-unit check; premature takeover is exposed by the late upload’s holder check; suppressed confirmation fails the independent final I5 check.

No P3 findings. Fix the listed P2 without reopening this review.

**READY AFTER FIXES**