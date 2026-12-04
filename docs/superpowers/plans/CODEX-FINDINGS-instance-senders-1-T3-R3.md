# Task 3 review, round 3 (Astra, gpt-6-astra, on 7fdd2ffcf)

Round-2 P1: **Partly resolved.** Stale keys no longer block indefinitely, but an older grant can still consume a newer reservation and duplicate authority.
Round-2 P2 (tests): **Partly resolved.** Both requested schedules were added; the new nonce-check boundary remains uncovered.
Round-2 P2 (domain sharing): **Resolved for the reported race.** Domain-record CAS prevents both operations succeeding, but the sticky pin introduces an excessive refusal.

1. **P1 — A verified nonce can authorize a later reservation.**

   **Evidence:** [`addresses.go:470`](/home/paulca/amadan.net/carlos/platform-instance-senders-1/internal/mail/addresses.go:470) checks the nonce once. The subsequent mutation at [`addresses.go:478`](/home/paulca/amadan.net/carlos/platform-instance-senders-1/internal/mail/addresses.go:478) grants any current reservation containing that address. Neither the reservation nor the mutation carries the checked nonce.

   **Failure scenario, with HostClaim off:**
   - Grant G1 for sender A reserves address X, claims its key, passes `keyCarries`, then pauses before `mutateSender`.
   - Public recovery finishes A’s grant. Public revoke then removes X and its key.
   - A new public grant G2 for A reserves X, then pauses before claiming its key.
   - Sender B’s public grant succeeds: the key is absent, so B claims X and grants it.
   - G1 resumes, reads A’s **new** reservation, and moves it into `Grant.Addresses` using its saved `won` entry. Both A and B now grant X.

   Resuming G2 does not repair this: its losing-key path removes reservations, not the grant G1 installed.

   **Invariant broken:** No two sender records grant one address; a grant requires its own current key nonce.

   **Fix:** Refuse address transitions without shared serialization, or cut that unsupported mode. Retaining this mechanism requires durable reservation generations and fencing throughout finalization; another read before the existing mutation is insufficient.

2. **P2 — The concurrent guard can miss a temporary authority violation.**

   **Evidence:** [`addresses_guard_test.go:190`](/home/paulca/amadan.net/carlos/platform-instance-senders-1/internal/mail/addresses_guard_test.go:190) waits for every worker before checking the invariant. Subsequent random revokes can erase a duplicate grant before that check. The pausing wrapper at [`addresses_interleave_test.go:38`](/home/paulca/amadan.net/carlos/platform-instance-senders-1/internal/mail/addresses_interleave_test.go:38) intercepts writes, leaving the successful nonce-read boundary untested.

   **Failure scenario:** The P1 schedule occurs, followed by a revoke; the final state passes despite an interval of duplicate sending authority.

   **Invariant broken:** The guard must detect violations during interleavings, not only at quiescence.

   **Fix:** Add a signal-controlled reproduction of P1, pausing after nonce verification, and assert immediately after the stale finalizer resumes.

3. **P2 — Revoking every address never restores domain sharing.**

   **Evidence:** [`domain.go:74`](/home/paulca/amadan.net/carlos/platform-instance-senders-1/internal/mail/domain.go:74) makes `AddressApp` permanent until record deletion. [`addresses.go:656`](/home/paulca/amadan.net/carlos/platform-instance-senders-1/internal/mail/addresses.go:656) refuses another app even when the inventory count is zero.

   **Failure scenario:** Grant one address, revoke it completely, then add the domain to another app. `EnsureDomain` still returns `ErrAddressesInUse`, despite no grants, reservations or releases remaining.

   **Invariant broken:** Decisions 5–6 preserve app sharing except while instance-address dependencies prevent it.

   **Fix:** Provide a serialized, race-safe release of the pin when dependencies disappear, or obtain an explicit design change accepting permanent exclusivity.

No P3 findings. I found no new gated GrantAddress/RevokeAddress refusal-ordering or canonicalization defect. The changed record-write census classification is appropriate, and its function fingerprint matches.

Focused tests could not start because the read-only sandbox prevented Go from creating its work directory. No files were edited.

The blocking finding remains in the same ownership/fencing family as rounds 1–2. Refusing unserialized address transitions, or cutting that mode, removes the demonstrated failure. This exhausts the three-round budget; another review round requires Paul’s approval.

**NOT READY**