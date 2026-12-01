# Whole-branch review, round 2 (Astra, gpt-6-astra, on bb78b3eb5)

- **R1 P1-1 — Resolved:** sender creation and instance deletion now share the app lock, with the existence check inside it and signal-controlled tests for both orderings.
- **R1 P1-2 — Partly resolved:** steady-mode pauses write `InstancesPause`; a concurrent mode switch can still defeat the pause.
- **R1 P2-3 — Resolved:** removal retries reconcile unused domain pins even after the sender record disappears; failure-injection assertions cover pin release.
- **R1 P2-4 — Resolved:** `mailSessionE` now uses error-returning account validation.

**1. P1 — Operator pause still races the mode switch.**

Evidence: [apiinstancesender.go:470](internal/console/apiinstancesender.go:470) reads `PerInstance` before acquiring the mutation’s lock. When that read returns false, the handler falls through to `SetPaused`. A concurrent `per-instance on` can finish first; the subsequent pause then writes only `Pause`, because [walk.go:1378](internal/mail/walk.go:1378) refuses only *resume* in per-instance mode. The mailer continues sending because `InstancesPause` remains empty.

The reverse ordering also fails: the initial read sees per-instance mode, mode switches off with no instance senders, and [perinstance.go:137](internal/mail/perinstance.go:137) silently skips the hold. The handler nevertheless audits and returns success.

**Invariant / fault family:** a successful operator pause must enforce the stop it reports, across mode transitions. This carries R1 P1-2 forward.

**Fix:** choose the pause destination and mutate it within one serialized operation shared with mode switching. Preserve the compatibility sentinel and test both interleavings through the HTTP door and mailer admission.

This is the second consecutive round in this fault family. Under stopping rule 2, stop patching pending Paul’s choice: refuse the unsupported case under an atomic gate, cut app-wide per-instance pause support, or enforce this invariant centrally with a signal-controlled guard. I recommend the central operation.

**2. P2 — Combined pause-and-cap requests silently discard the cap.**

Evidence: [apimail.go:1657](internal/console/apimail.go:1657) returns after handling the per-instance pause, before the existing `DailyCap` processing at line 1663.

**Failure scenario:** POST `{"paused":true,"daily_cap":1000}` without `host` to a per-instance app. The request succeeds and pauses instances, but never applies the requested cap. Cap-only requests still reach the existing grant mutation.

**Invariant / fault family:** a successful request must apply every supported requested change.

**Fix:** process both fields, or explicitly refuse this combination before writing. Add a combined-request regression test.

The Task 3 R4 fixes remain present: SwitchOn/SwitchOff use the app lock, unpinning checks dependencies under the domain lock, and serialization tests signal attempted lock entry. No sleeps were added by the fix diff.

Census verdicts for `bb78b3eb5`:

| Envelope | Verdict | Evidence and basis |
|---|---|---|
| `.` | **APPROVE** | `accounts.go:872–895`, `mail_instance_cli.go:113–336`, `mail_cli.go:215–246,1649–1658,2101–2136`, `services.go:173–179`: CLI requests, validation and rendering; no new root-local authority. |
| `internal/mailer` | **APPROVE** | `policy.go:156–175,198–226`, `ses.go:80–90`: stamped sender selection, exact-address enforcement and `InstancesPause` consumption remain sound. The remaining P1 is in console mutation routing; **the mailer itself needs no change**. |
| `internal/mailsubmit` | **APPROVE** | `proto.go:54–61`: additive refusal code. |
| `internal/mailwire` | **APPROVE** | `instance.go:50–158`, `mailwire.go:83–120`: additive projections and pure validation retain domain verification and exclusive-app checks. |
| `internal/svcrole` | **APPROVE** | `svcrole.go:90–107`: explicit role admission; console registrations admit `mail` to exactly five doors. |

The record-write classifications at `internal/provision/instance_senders_1_census_test.go:23–24` remain appropriate: SwitchOff is a reference writer; the address-key writer is nonrecord.

Validation was static. Targeted tests could not start because Go attempted to update `go.mod` in the read-only checkout. `git diff --check` passed; the worktree remains clean. No files edited, reviewers spawned, or full suites run.

**NOT READY**