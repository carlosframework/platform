**No P1/P2/P3 findings. Ready to merge from this review, subject to required CI passing on the final tip.**

1. **Diff scope:** Against `f97898f1`, the code changes are exactly the exported helper, its test, and the Plan 14 overlay. There are also eleven review briefs/reports. Existing readers, writers, Restore, and scanning behavior are unchanged.
2. **Cap equivalence:** `RestorableWithinCap` delegates directly to `manifestWithinCap`. Both it and `checkManifest` apply `withinTreeCap` to every `m.Entries` key, regardless of entry state. Passing the helper prevents a cap rejection by `checkManifest`; other validation can still fail.
3. **Census:** The overlay changes only the `internal/hostfiles` source envelope. I independently recomputed its hash and the legacy seal; both match. No existing root-read units changed.

Static review at `4c8665519f9e9ecc725d76e0e61b91245a43626e`. No builds or tests ran, including the full `internal/host` suite. `git diff --check` passed.

---

**FIRST PROMPT:**
Review brief 6 at HEAD `4c866551`, read-only, without the full internal/host suite.

**WHAT:**
Assess the minimal cap helper, census overlay, and merge readiness.

**STATUS:**
Review complete; no findings.

**NEEDED:**
Nothing from you for this review.

**RECOMMENDED:**
Land through amadan once required CI passes on the final tip.

**SESSION:**
Safe to close. HEAD and worktree unchanged; no files or background processes created.