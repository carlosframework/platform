Reviewed `0307a5b..35e4bb1` against the brief, spec §5.6 and the Plan 4b implementation plan. I found three blocking issues.

## P1 — Blocking

### 1. An automatic resume can reactivate a manually paused SMTP key

**Evidence:** `internal/console/planmailcap.go:57–72`, `internal/mail/walk.go:1402–1425,1467,2351–2355`, `internal/mail/perinstance.go:161–178`.

The automatic resume reads an eligible cap pause. An operator then completes a manual pause. The automatic resume subsequently activates the IAM key and loses its conditional sender write. The record still says manually paused, but the key is active.

The production console runs with claim serialization disabled (`internal/mail/applock.go:6–12`). The sender CAS cannot undo the IAM operation that preceded it.

**Invariant:** A manual pause must keep every sender credential inactive until explicitly resumed.

**Fix:** Serialize automatic and manual pause mutations under the same app lock, covering the eligibility read, IAM changes and conditional write. Provide a lock-held helper for existing callers such as `SetAppPause`. Add a deterministic interleaving test that checks both the persisted pause and the key state.

### 2. A plan change can overwrite an operator’s instance cap

**Evidence:** `internal/mail/instancesender.go:148–158`, `internal/console/apiinstancesender.go:450–474`, `internal/mail/plancap.go:47–52`.

An instance has a plan cap of 2,000. An operator explicitly sets its cap to 2,000. The existing setter returns early because the number matches, leaving the source as `plan`. The API reports and audits success. A subsequent email pack changes the cap to 4,000.

**Invariant:** An explicit operator cap survives every plan change, including when its value initially equals the plan cap.

**Fix:** Make the instance setter’s no-op condition require both the requested value and `Source == "operator"`. Test an equal-value override followed by a plan change.

### 3. The old resume path can bypass the spent-allowance check

**Evidence:** `internal/console/planmail.go:205–216`, `internal/console/planmailcap.go:65–72`, `internal/console/mailcounts.go:283–305`.

Suppose a sender has yesterday’s cap pause and another app has spent the account’s current hourly allowance. `convergeSenderCap` correctly declines to resume it. The immediately following `resumeStaleCapPause` accepts the same cap pause because its allowance check applies only to plan and plan-hour pauses.

The credential becomes active before the final account enforcement runs. If that enforcement fails, it remains active.

**Invariant:** A cap pause must never lift while the account’s daily or hourly allowance is spent.

**Fix:** Apply the shared allowance check to eligible cap resumes in `resumeStaleCapPause` too. Test yesterday’s cap pause with the current hour spent and with the current day spent, asserting that no key activation occurs.

## P2 — Fix before landing

### 4. SES enforcement can restore an obsolete cap pause

**Evidence:** `internal/console/mailcounts.go:353–354,387–396,415–418`, `internal/console/planmailcap.go:48–63`.

An SES event reads the old cap of 50. An upgrade writes 2,000 and sees an unpaused sender. The event then pauses it using the old cap because `stillUnpaused` checks only whether it can send and is currently unpaused. The paying app can remain paused until the next hourly pass.

**Invariant:** An automatic cap pause must reflect the grant current when the pause is applied.

**Fix:** Recheck the effective cap against the measured sends inside the mutation for cap decisions. Add an interleaving test covering an upgrade between the event’s initial read and its pause write.

### 5. Enable and instance creation can write stale plan limits

**Evidence:** `internal/console/apimail.go:1347–1364`, `internal/console/apiinstancesender.go:243–249`, `internal/console/planlapse.go:135–159`.

Both doors calculate the cap outside the lapse lock. An upgrade can finish its convergence between that calculation and the grant write. The door can then restore the previous plan’s cap for up to an hour. A downgrade produces the reverse error.

**Invariant:** An older plan snapshot must never supersede a completed plan transition.

**Fix:** Serialize the limits read and grant mutation with the account’s lapse lock, following the existing lock order. Derive the effective limit and ceiling from one plan-row read.

### 6. Legacy migration can drop environment credentials

**Evidence:** `internal/mail/plancap.go:43–53`, `internal/mail/mail.go:133,180–182,284–294`.

`legacySender()` omits `Record.Environments`. A legacy record containing that field loses it when the new hourly cap writer creates the canonical sender record. Subsequent reads prefer the incomplete canonical record.

**Invariant:** Recomputing a cap preserves every unrelated sender field.

**Fix:** Carry `Environments` through `legacySender()` and test a legacy record containing environment credentials through `SetPlanCap`.

### 7. A successful instance creation can still return an error after cap setup times out

**Evidence:** `internal/console/apiinstancesender.go:213–214,236–249,260–274`.

The best-effort cap operation shares its deadline with the mandatory response reads. If cap setup exhausts that deadline, its error is logged and ignored, but `answerInstanceSender` receives the expired context and can return HTTP 502 for the successful creation.

**Invariant:** A failed optional cap adjustment must preserve the successful create response.

**Fix:** Give cap setup a bounded child context that reserves time for the response reads. Test a cap operation that times out after creation succeeds.

### 8. The default-cap branch can exceed a configured ceiling

**Evidence:** `internal/console/planmailcap.go:20–24`, `internal/plans/catalog.go:444,458–462`.

A catalog with a daily ceiling of 25 clamps the effective limit to 25. `planSenderCap` then returns 50 unconditionally.

**Invariant:** A plan-derived cap never exceeds the plan’s positive ceiling.

**Fix:** Clamp the default result to any positive ceiling. Add a table case for a ceiling below 50.

### 9. Successful cap resumes lack an account audit event

**Evidence:** `internal/console/planmailcap.go:72–80`, `internal/console/mailcounts.go:311–320`, Plan 4b line 50.

The new resume records only a server log. It can also consume a previous-day cap pause before the existing audited resume path processes it.

**Invariant:** Every automatic resume is visible in the account audit with the figures behind it.

**Fix:** Emit `mail.resumed` after a successful cap resume, including the sender, sends and new cap. Assert the event in the same-day upgrade test.

### 10. Several new tests can pass without exercising the change

**Evidence:** `internal/console/planmailcap_test.go:141–174,178–193`.

- `TestPaidPlanLeavesOtherPauses` and `TestCapPauseStaysWhileTheNewCapIsSpent` pass if cap convergence is removed entirely.
- `TestPlanCapWithoutACatalogChangesNothing` also passes against the previous behaviour.
- `TestPaidPlanRaisesInstanceSenders` writes a sender directly, leaving the actual create door untested.

**Invariant:** Regression tests demonstrate that the relevant mutation ran and preserved the required state.

**Fix:** Assert the resulting grant and exact pause kind alongside the negative assertions. Exercise both API doors with a paid account. Add direct writer tests for CAS conflicts and unchanged grants, plus a pass with one failing sender and one healthy sibling.

## P3 — Follow-up

`internal/console/mailcounts.go:224–245` describes `resumeStaleCapPause` as the sole resume mechanism and rules out same-day resumes. Update that documentation to explain the new exception and its eligibility checks.

## Verification

The supplied sponsored-unlimited value safely doubles within `int64`. The normal paid-plan and pack calculations match the specification. `SetPlanCap` follows the neighbouring claim-admission pattern, retries CAS conflicts and skips unchanged grants. I found no recursive app-lock acquisition in its current callers.

`git diff --check` and formatting checks passed. The focused Go tests could not run because the read-only sandbox blocked Go’s build directory and both escalation requests failed. No files were edited and no full suites were run.

**NOT READY**