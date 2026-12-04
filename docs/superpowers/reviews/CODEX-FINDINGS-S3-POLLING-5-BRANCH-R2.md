1. R1 finding 1 — **Resolved.** Static counts are now 319 code lines for `SyncExecWithCallbacks` and 3,150 for `agent.go`, within their allowances.
2. R1 finding 2 — **Partly resolved.** Successful listings are evicted correctly; failed first listings leave gate marks behind.
3. R1 finding 3 — **Resolved.** Test helpers now clear or restore all three change-index globals.
4. R1 finding 4 — **Not resolved; accepted follow-up.** The controller’s deferral stands. No new evidence warrants reopening it.

**P2 — Eviction misses apps whose first overlay listing failed.**

**Evidence:** [overlayindex.go:94](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/appconfig/overlayindex.go:94) stores a failed gate mark without adding a host-set entry. The new eviction loop at [overlayindex.go:142](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/appconfig/overlayindex.go:142) visits only `ix.hosts`, so it never forgets those marks.

**Failure scenario:** An app’s first listing fails, then its routes leave before a successful retry. Every subsequent full pass retains its gate mark indefinitely. Repeated churn during listing failures still grows process memory with departed apps.

**Fix:** Enforce one lifetime rule covering both successful and failed listings. For example, forget the overlay scope on listing failure instead of storing a failed mark; an unmarked scope remains due. Add a failed-first-listing churn witness that checks retained marks directly.

**Fault family:** Cache lifetime and bounded memory — recurring from R1. Stopping rule 2 applies: choose upfront refusal, removal of the cache, or centralized enforcement with a guard test. I recommend centralized enforcement.

No P1 findings or other new defects found in `9eac03462..a9465667b`. The extraction preserves behavior, and filtered/wake passes skip eviction. `git diff --check` passed. Targeted tests could not start because Go attempted to update `go.mod` in the read-only workspace. No files changed.

**READY AFTER FIXES**