# Task 4 review, round 1 (Astra, gpt-6-astra, on 86a793ccd)

1. **P1 — Pause eligibility is checked outside the CAS mutation.**
   Evidence: [planmail_instance.go:49](internal/console/planmail_instance.go:49), [perinstance.go:130](internal/mail/perinstance.go:130). Resume reads an expired hold and checks spending, then unconditionally clears whatever hold the mutation reads. A concurrent enforcement can install a current-day hold between those operations; resume deletes it. Similarly, hourly enforcement can overwrite a daily hold installed after its initial read.

   **Invariant broken:** automatic changes must preserve a newer or stronger pause. The claim gate covers the setter, not the earlier eligibility reads.
   **Fix:** evaluate pause eligibility against the record inside the CAS callback, including each retry, as `SetSenderPausedIf` does. Add deterministic interleaving tests for replacement-before-clear and daily-before-hourly-write.

2. **P1 — Daily plan enforcement replaces a carried rate hold.**
   Evidence: [planmail_instance.go:30](internal/console/planmail_instance.go:30). When `InstancesPause.Kind == rate` and the requested kind is `plan`, every preservation condition is false. Enforcement replaces the rate hold with a plan hold, which subsequently clears at the day roll.

   **Failure scenario:** enable per-instance mode on an app paused for bounce/complaint rate, then enforce its exhausted daily allowance. The permanent abuse hold becomes temporary.
   **Invariant broken:** rate holds never automatically resume.
   **Fix:** preserve rate and other non-expiring holds; permit only the intended hourly-to-daily upgrade. Test rate-hold preservation through enforcement and the next day’s resume.

3. **P1 — A carried cap hold never clears at the day roll.**
   Evidence: [perinstance.go:89](internal/mail/perinstance.go:89), [planmail_instance.go:54](internal/console/planmail_instance.go:54), [mailcounts.go:266](internal/console/mailcounts.go:266). Enabling the mode copies a cap pause into `InstancesPause`. The new resume helper accepts only plan pauses, while the existing resume helper skips per-instance app senders.

   **Failure scenario:** switch a capped app to per-instance mode; its inherited hold remains after midnight indefinitely unless another operation replaces or clears it.
   **Invariant broken:** cap pauses expire on the UTC day roll.
   **Fix:** provide a conditional day-roll resume for carried cap holds while preserving manual/rate holds and the per-instance sentinel. Add a switch-with-cap → next-day regression test.

No additional P2 or P3 findings. Task 3’s serialization redesign remains outside this review.

`git diff --check` and formatting checks on the new implementation/test files passed. Focused tests could not start: Go’s work-directory creation failed under the read-only sandbox. No files were edited.

**NOT READY**