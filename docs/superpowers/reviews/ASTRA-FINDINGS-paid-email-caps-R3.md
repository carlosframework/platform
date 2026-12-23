Reviewed `0307a5b7a..649199c52`, including both previous rounds and the revised scope.

## P1 — Blocks merge

### 1. A concurrent cap increase can suppress a required rate pause

**Evidence** — `internal/console/mailcounts.go:392–425`

An SES event sees 50 sends and three bounces against a cap of 50. The cap check wins before the rate check. A plan upgrade raises the cap to 2,000 before the mutation. The new eligibility check rejects the cap pause and returns without considering the 6% bounce rate.

Main would have paused this sender. The branch leaves it active despite exceeding the 5% threshold. This regression occurs during enforcement, independently of the removed resume feature.

**Invariant** — A cap increase must preserve independent bounce and complaint protections.

**Fix** — Re-evaluate the pause reason against the current grant and measured counts inside the mutation. Extend `TestCapPauseIsJudgedOnTheCapInForce` with a rate breach and assert a rate pause.

## P2 — Fix before landing

### 2. Claim-enabled cap setup can still exhaust the response deadline

**Evidence** — `internal/console/apiinstancesender.go:247–266`, `internal/mail/plancap.go:35–42`, `internal/mail/claim_gate.go:18,469–481`

The ten-second response reserve works for ordinary store operations and app-lock contention. With claims enabled, however, the additional cap mutation releases its gate using a detached context with a 30-second timeout. A slow release can consume the entire parent deadline after creation succeeds.

This is conditional on claim mode, which is currently disabled in production.

**Invariant** — Optional cap setup must preserve sufficient time to answer a successful creation.

**Fix** — Skip inline settlement in claim mode when its cleanup cannot fit within the available budget, leaving convergence to the hourly pass. Preserve the existing gate cleanup guarantees.

### 3. A successful cap write can produce an incorrect create response

**Evidence** — `internal/console/planmailcap.go:38–47`, `internal/console/apiinstancesender.go:255–266`, `internal/console/apiinstancesender.go:75`

`SetPlanCap` successfully writes 2,000. The subsequent plan verification or sender refresh fails. `startOnPlanCap` returns the original sender, and the successful HTTP response reports 50 even though the persisted cap is 2,000.

**Invariant** — A successful create response must accurately describe the cap applied by that request.

**Fix** — Retain the last successfully written sender or grant through settlement and use it as the fallback. Add a test that fails a read after a successful write.

## Round 2 disposition

| Finding | Status |
|---|---|
| 3 | Resolved within the accepted scope. Limits and ceilings derive from one plan-row read. |
| 4 | Partly resolved. The response reserve and cancellable app lock work, subject to finding 2 above. |
| 5 | Resolved. Readable instances converge despite an unreadable app sender, and the legacy fallback safeguard remains intact. |
| 8 | Partly resolved. The positive control, sibling failure, lock ownership and deadline tests improve coverage. Failed settlement after a successful write remains untested. |

The same-day lift has been removed completely. `resumeStaleCapPause` is byte-identical to main, and I found no remaining implementation comment promising that lift. I excluded the accepted downgrade race and inherited resume races.

`git diff --check` and formatting checks passed. The focused Go tests could not start because the sandbox blocked Go’s build directory and the escalation request failed. No files were edited.

This concludes round 3. The rate-protection invariant recurred after round 2. Under the stopping rules, I recommend enforcing it in one place with a deterministic guard test. No fourth round without Paul's approval.

**NOT READY**
