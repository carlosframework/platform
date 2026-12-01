# Task 3 review, round 1 (Astra, gpt-6-astra, on eb615f8fe)

1. **P1 — Recovery can orphan an address key when `HostClaim` is off.**

   **Evidence:** [addresses.go:483](/home/paulca/amadan.net/carlos/platform-instance-senders-1/internal/mail/addresses.go:483) and `:508` run recovery and grants without serialization for unmarked stores. This is a supported console path: [claim_mail_admitter.go:224](/home/paulca/amadan.net/carlos/platform-instance-senders-1/internal/console/claim_mail_admitter.go:224) returns the bare store when `HostClaim` is false.

   **Failure scenario:** A grant writes `Reserving`, then pauses before creating the key. Concurrent recovery sees no key and removes the reservation ([addresses.go:329](/home/paulca/amadan.net/carlos/platform-instance-senders-1/internal/mail/addresses.go:329), `:359`). The grant resumes and creates the key at `:262`; its final update skips the address because the reservation is gone (`:269`). Both calls succeed, leaving a key that its sender no longer names. Subsequent recovery cannot discover it.

   The same missing serialization permits domain sharing to race with grant preflight: both checks can pass before either operation writes.

   **Invariant broken:** Decision 15’s record-to-key ownership invariant; decision 6’s exclusive-domain condition.

   **Fix:** Enforce shared serialization for address transitions and domain membership changes in every supported mode, or refuse instance-address operations before any write when that serialization is unavailable. Sender-record CAS alone does not protect this multi-object transition.

2. **P2 — The guard never exercises overlapping operations.**

   **Evidence:** [addresses_guard_test.go:143](/home/paulca/amadan.net/carlos/platform-instance-senders-1/internal/mail/addresses_guard_test.go:143) completes each operation before starting the next. The failure wrapper returns an error before the selected write; it never pauses an operation while another runs.

   **Failure scenario:** The grant/recovery overlap above cannot occur in this test, regardless of seed or iteration count. The guard can pass while the required invariant is broken.

   **Invariant broken:** Decision 15’s guard must cover interleavings of grant, revoke and recovery.

   **Fix:** Add deterministic, channel-controlled schedules around reservation, key creation/deletion and final record updates. Include the flag-off production store path and the grant/recovery schedule above; use signals, not sleeps.

No P3 findings.

Within the serialized path, I found no additional issue with refusal ordering, canonical uniqueness, separator rejection or domain-hook placement. The changed census classifications are appropriate: `putAddressClaim` writes an address key rather than an instance record; the `mailwire` change tightens validation and adds no root reads.

Targeted tests could not start: the read-only sandbox prevented Go from creating its build directory. Census tests were therefore not executed. No files were edited.

**NOT READY**