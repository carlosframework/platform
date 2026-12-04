# T3 review, round R4 (Astra, gpt-6-astra, on cf32b998b)

Round-3 P1 (stale nonce consuming a later reservation): **Resolved** for the listed address operations: the app mutex spans recovery through finalization.
Round-3 P2 (interleaving guard): **Partly resolved**: the exported-operation test detects missing serialization under normal scheduling, but lacks a signal proving the second operation attempted entry before its 300 ms timeout.
Round-3 P2 (permanent domain exclusivity): **Not resolved**: `AddressApp` still persists after the last revocation; `addresses.go:664–669` still refuses sharing with zero dependencies.

New finding in `7fdd2ffcf..cf32b998b`:

1. **P1 — Submission-off bypasses the app mutex and can strand a newly created sender.**

   **Evidence:** The new inventory check at [submission.go:368](internal/mail/submission.go:368) runs through `SwitchOff`, which takes no app mutex (`:464–467`). `CreateInstanceSender` takes that mutex at [instancesender.go:98](internal/mail/instancesender.go:98), but it cannot exclude an unlocked caller.

   **Failure scenario:** Start with submission on and no instance senders. `SwitchOff` passes its empty-inventory check and pauses. `CreateInstanceSender` then sees submission on and successfully creates a sender with addresses. `SwitchOff` resumes, rereads the app record and sets submission off (`submission.go:393–400`). Both calls succeed; the instance sender has lost its required transport. The final app-record CAS does not detect creation of a separate sender record.

   **Invariant:** Decision 1—instance senders exist only while submission is on; switching off must refuse while any exists.

   **Fix:** Hold the same `(account, app)` mutex throughout exported `SwitchOff`, including its inventory check and final switch write. Add a signal-controlled create-versus-switch-off test.

All nine operations named in the brief acquire the same app lock. Internal recovery/removal helpers avoid re-entry. The domain pin and EnsureDomain app-add acquire the same domain lock; I found no app/domain lock-order cycle. Within those paths, rounds 1–3’s schedules cannot proceed while the original grant remains paused.

`TestExportedAddressOpsSerialize` uses `other(base)`, bypassing the paused store wrapper. Removing the mutex therefore lets the second operation finish and triggers the failure at `addresses_interleave_test.go:263`, provided it runs within 300 ms. This is meaningful coverage, but not deterministic proof; it also omits create, mode/cap changes, teardown, domain removal and domain joining.

Reviewed the requested commit directly because the checkout is newer. No files changed; no tests or mutation experiments run in the read-only checkout. Line references above refer to the reviewed tip.

There is one new P1, caused by incomplete serialization coverage. The previous nonce P1 is resolved; the previous domain-sharing P2 remains outstanding.

**NOT READY**