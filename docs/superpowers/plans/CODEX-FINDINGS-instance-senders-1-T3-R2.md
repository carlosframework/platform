# Task 3 review, round 2 (Astra, gpt-6-astra, on d21ea91ae)

Round-1 P1: **Partly resolved.** The original two-call schedule is fixed, but grant/recover/revoke can still orphan a key; domain sharing remains unserialized.
Round-1 P2: **Partly resolved.** Signal-controlled tests now cover overlaps, but omit the schedule below and bypass public recovery in the revoke/grant test.

1. **P1 — Recovery can finish a reservation while its original writer remains able to recreate the key.**

   **Evidence:** Recovery now creates the key at [addresses.go:368](/home/paulca/amadan.net/carlos/platform-instance-senders-1/internal/mail/addresses.go:368) and moves the reservation into grants at line 386. The original grant still writes its saved `todo` at line 293, then silently skips an absent reservation at line 300.

   **Failure scenario, with HostClaim off:**
   - Grant reserves address A, then pauses before its key write.
   - Recovery creates A’s key and moves A into `Grant.Addresses`.
   - `RevokeAddress` completes: it deletes the key and removes A from the record.
   - The paused grant resumes, recreates the key, finds no reservation, and returns success.

   The key now names a sender whose record no longer names A. Further recovery sees no pending transition and cannot repair it. This uses the public operations and requires no failed storage operation.

   **Invariant:** Decision 15, every owned key remains named until deletion.

   **Fix:** Require shared serialization for these transitions, or refuse them before writes when serialization is unavailable. Rolling reservations forward does not fence an older writer.

2. **P2 — The new interleaving tests miss the remaining ownership failure.**

   **Evidence:** [addresses_interleave_test.go:109](/home/paulca/amadan.net/carlos/platform-instance-senders-1/internal/mail/addresses_interleave_test.go:109) completes recovery and immediately resumes the grant. At line 153, the revoke/grant test calls the internal grant step specifically to bypass public recovery.

   **Failure scenario:** All added schedules can pass while the P1 schedule above leaves an orphan.

   **Invariant:** Decision 15’s guard must exercise grant/revoke/recovery interleavings.

   **Fix:** Extend the existing paused-grant schedule with a completed public revoke before resuming. Exercise public `GrantAddress` during a paused revoke too, and check the invariant at intermediate boundaries.

3. **P2 — Send-time rejection does not implement the required domain-change refusal.**

   **Evidence:** The replacement justification at [addresses.go:28](/home/paulca/amadan.net/carlos/platform-instance-senders-1/internal/mail/addresses.go:28) relies on [instance.go:154](/home/paulca/amadan.net/carlos/platform-instance-senders-1/internal/mailwire/instance.go:154). The sharing inventory check remains separate from subsequent writes at [walk.go:190](/home/paulca/amadan.net/carlos/platform-instance-senders-1/internal/mail/walk.go:190).

   **Failure scenario:** With HostClaim off, another app passes the empty-inventory check and pauses. A grant completes against the still-exclusive domain. The joining app resumes and shares it. Both operations succeed; the new mailwire check subsequently rejects the instance’s sends.

   **Invariant:** Decision 6 requires sharing to be refused up front while addresses depend on the domain. Rejecting subsequent mail does not satisfy that requirement.

   **Fix:** Serialize domain membership changes with address transitions, or refuse address operations without that protection.

No P3 findings. The mailwire change tightens authorization and adds no root reads; its envelope re-pin is appropriate. I found no new canonicalization or gated refusal-ordering defect.

Focused tests could not start: Go attempted to update `go.mod`, which the read-only sandbox rejected. No files were edited.

This is the second round in the same ownership-invariant fault family, so stopping rule 2 applies. Choose refusal without serialization, removal of that unsupported mode, or one centrally enforced invariant with a guard. I recommend refusal without serialization.

**NOT READY**