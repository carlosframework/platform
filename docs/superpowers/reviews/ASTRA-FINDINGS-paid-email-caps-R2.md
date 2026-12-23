## Round 1 findings

| # | Severity | Status | Assessment |
|---|---|---|---|
| 1 | P1 | Resolved | Manual pauses and automatic resumes now share the app lock. |
| 2 | P1 | Resolved | An equal-value instance override now records operator ownership. |
| 3 | P1 | Partly | Stale cap resumes check both allowances, but can still use stale counts or the wrong hour. |
| 4 | P2 | Resolved | SES cap enforcement rechecks the current grant inside the mutation. |
| 5 | P2 | Partly | The settlement loop repairs ordinary races. Failed settlement and inconsistent plan reads remain possible. |
| 6 | P2 | Resolved | Legacy migration preserves environment credentials. |
| 7 | P2 | Partly | The child timeout does not guarantee time remains for the response. |
| 8 | P2 | Resolved | The default cap respects a positive ceiling below 50. |
| 9 | P2 | Partly | The audit event exists, but omits the send count and can incorrectly report a cap increase. |
| 10 | P2 | Partly | Coverage improved substantially. Some negative tests still pass without the behaviour they cover. |

## P1 — Blocking

### 1. An automatic resume can still leave an operator-capped sender active

**Evidence** — `internal/mail/walk.go:1063–1083,1402–1425,1467,2265–2278,2363–2366`, `internal/console/apimail.go:1751`, `internal/console/planmailcap.go:84–99`.

`ApplyGrant` takes no app lock. An automatic resume can read an eligible plan grant, then an operator can successfully replace that grant with a lower cap while retaining the pause. The automatic resume activates the key and loses its conditional sender write.

The record now has an operator cap and a pause, while the key is active. Subsequent plan convergence skips operator grants.

**Invariant** — Automatic resume must preserve agreement between credential state and the current grant and pause.

**Fix** — Serialize `ApplyGrant` with pause mutations under the app lock. Add a deterministic interleaving test covering an operator cap change during automatic resume, checking both the stored grant and the actual key.

### 2. A spent allowance can still be bypassed during resume

**Evidence** — `internal/console/planmailcap.go:84–99`, `internal/console/mailcounts.go:295–304,340–361`, `internal/console/planmail.go:88–119`, `internal/console/sesevents.go:544–549,620–625`.

Two paths remain.

- A status request checks an unspent allowance. Another app spends the last available send and completes account enforcement, which skips the already paused sender. The status request then resumes it. The locked eligibility callback checks the pause, but never rechecks the allowance.
- A delayed SES event passes its original send time into `resumeStaleCapPause`. Yesterday’s cap pause can therefore lift against an earlier, unspent hour even though the current hour is spent. The deferred enforcement uses the current time, but the key has already been activated.

**Invariant** — Automatic resume must never activate a sender while the current account allowance is spent.

**Fix** — Establish one account-level serialization rule for allowance-changing counts, enforcement and automatic resume. Recheck eligibility under that rule using the current UTC period. Keep the event timestamp for attribution and historical sender counts. Test both interleavings with a provisioner that records every activation.

## P2 — Fix before landing

### 3. Plan settlement can leave an obsolete cap in force

**Evidence** — `internal/console/apimail.go:1347–1378`, `internal/console/planmailcap.go:34–64`, `internal/console/planlimits.go:141–171`.

An enable reads a paid cap, a downgrade completes, and enable writes the old paid cap. If settlement's subsequent read fails, enable logs the error and proceeds. The stale cap survives until another convergence.

Separately, `planCeilings` silently substitutes the default plan's ceiling when its second database read fails. The hourly convergence has no settlement loop to correct that result.

**Invariant** — A completed plan transition must determine the persisted plan cap.

**Fix** — Derive limits and ceilings from one successful plan-row read. Serialize the grant calculation and write with the plan transition, following the established lock order. Add a transition-between-reads test and a failed-read test.

### 4. Optional cap setup can still turn successful creation into HTTP 502

**Evidence** — `internal/console/apiinstancesender.go:27,213–253,263–276`, `internal/mail/plancap.go:26`, `internal/mail/applock.go:30–37`.

Creation consumes 25 seconds of the 30-second request budget. The nominal ten-second child timeout inherits the remaining five seconds. A slow cap adjustment exhausts them, leaving the mandatory response reads with an expired context.

Waiting for the app mutex is also insensitive to context cancellation.

**Invariant** — Optional cap setup must preserve the successful creation response.

**Fix** — Reserve response time from the actual remaining deadline, skipping optional work when insufficient time remains. Ensure optional lock acquisition respects that budget. Test slow creation followed by stalled cap setup.

### 5. One unreadable app sender prevents healthy instance grants from converging

**Evidence** — `internal/mail/mail.go:337–366`, `internal/console/planmail.go:200–205`.

`ListSenders` collects readable instance senders but discards them all when the app sender's own read fails. `resumePlanMail` then skips the entire app.

The new failure-isolation test exercises two different apps and a failed write. It misses this same-app failure.

**Invariant** — One sender's failure must leave healthy siblings eligible for convergence.

**Fix** — Provide a convergence-specific enumeration that returns readable senders alongside individual errors, preserving the existing legacy-fallback safeguards. Test an unreadable app sender beside a healthy instance.

### 6. Raising the cap can resume a sender already beyond the rate thresholds

**Evidence** — `internal/console/mailcounts.go:55–60,391–408`, `internal/console/planmailcap.go:89–99`.

At 50 sends and three bounces, the cap check wins before the bounce-rate check. The sender receives a cap pause. An upgrade then resumes it despite its 6% bounce rate exceeding the 5% threshold.

**Invariant** — Raising a plan allowance must preserve the sender's independent rate protection.

**Fix** — Share the rate-threshold calculation between enforcement and same-day cap convergence. Preserve or apply a rate pause when the current figures require one.

### 7. Resume audits can describe an increase that never happened

**Evidence** — `internal/console/planmailcap.go:75–106`, `internal/console/planmail.go:205–213`, Plan 4b line 50.

A sender with yesterday's cap pause, an unchanged plan cap and zero sends today is resumed by `convergeSenderCap`. Its audit says the cap was raised, although it stayed unchanged. The event also omits the send count.

**Invariant** — Automatic resume audits must accurately identify the reason and supporting figures.

**Fix** — Leave ordinary day-roll resumes to the existing audited path, or distinguish them explicitly. Include sends and cap in the same-day resume event.

### 8. Several regression tests remain insufficiently discriminating

**Evidence** — `internal/console/planmailcap_test.go:175–198,246–263,312–352`, `internal/mail/plancap_test.go:153–165`.

- The spent-cap test starts and ends at 50 if convergence is removed entirely. Assert the intermediate 2,000 grant and final pause kind.
- The no-catalog test still passes against the old behaviour. Add a positive control on the same fixture.
- The stale-cap test covers daily exhaustion only. Add hourly exhaustion and assert that no key activation occurred.
- The lock test signals before mutex acquisition. Without the resume lock, scheduling can still produce the expected final state. Assert lock ownership while activation is blocked.
- Neither API test exercises failed settlement or timeout.

**Invariant** — Regression tests must fail when the behaviour they protect is removed.

**Fix** — Add the controls and deterministic failure cases above.

## P3 — Follow-up

`internal/console/mailcounts.go:240–249` still says same-day resumes would make the cap meaningless, despite the new exception documented above it. Qualify that statement to distinguish ordinary day-roll processing from cap convergence.

## Verification

I reviewed `0307a5b7..b8b972c3` against both authorities. The additional checkout commit contains review documents only.

The sponsored-unlimited value doubles safely within `int64`. I found no recursive app-lock acquisition in the current pause callers, including `SetAppPause` and the console's instance-delete path. The new cap writer follows the existing claim-admission and CAS conventions.

`git diff --check` and formatting checks passed. The focused Go tests could not start because the sandbox blocked Go's build directory. The escalation request failed at approval. No files were edited and no full suites were run.

The credential-state and spent-allowance invariants have now produced findings in two consecutive rounds. Under the repository's stopping rule, I recommend consolidating each invariant behind one serialization boundary with deterministic guard tests before another implementation round.

**NOT READY**
