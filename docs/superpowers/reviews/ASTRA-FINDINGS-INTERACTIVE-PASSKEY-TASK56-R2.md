Reviewer: Astra (codex exec -m gpt-6-astra, effort high, read-only), brief CODEX-REVIEW-BRIEF-INTERACTIVE-PASSKEY-TASK56-R2.md, fix commit 037588f15. Round 2. Final answer verbatim below.

R1 P1 — **Resolved:** outcome access now requires a permitted party’s current membership; rejected live rows cannot fall through to historical access.
R1 P2, uncertain bucket outcome — **Partly resolved:** response and reset audit corrected; the new cancellation audit repeats the same fault below.
R1 P2, missing cancellation audit — **Resolved:** cancelled approvals receive individual events, with an idempotency test.

**P2 — Cancellation audit claims interactive turned off even when the bucket write failed.** At `037588f15`, [apiinteractivesetting.go:163](/home/paulca/.cache/platform-passkey-gate/internal/console/apiinteractivesetting.go:163) emits cancellation events before handling the bucket error. [interactivecopy.go:73](/home/paulca/.cache/platform-passkey-gate/internal/console/interactivecopy.go:73) says “interactive sessions were turned off.”

**Failure scenario:** With interactive on and a pending settings approval, request `interactive:false` while the bucket rejects writes. The database cancellation commits and interactive remains on, but the activity log says it turned off.

**Fix:** Describe cancellation as caused by the request to turn interactive off. Add a guard test covering both rejected writes and writes that land but return an error, checking cancellation, actual bucket state and audit wording.

**Invariant:** Audit events distinguish confirmed database changes from unconfirmed bucket outcomes. This repeats the round-1 P2 fault family.

No P1 findings; stop review at round 2. Inspected named commits using `git show`; no files changed or tests run.

READY AFTER FIXES