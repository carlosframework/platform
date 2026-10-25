Reviewed HEAD `daf34151639d840551d227609f58b3c514ab3664`. No Critical findings.

1. **Important — failed storage rewrites never retry.** [planstorage.go:54](/home/paulca/.cache/tmp/claude-1001/plans-4b-after-grace/internal/console/planstorage.go:54)  
   `SetWritesDenied` commits before `GrantIn` rewrites the policy. If IAM fails—or claim admission refuses the regrant—the next pass sees the desired record value and skips it permanently. Setting can leave uploads allowed above the ceiling; clearing can leave uploads refused after cleanup or upgrade. Track successful policy application separately or retry the regrant until it succeeds.

2. **Important — concurrent pauses can erase a rate or manual pause.** [planmail.go:65](/home/paulca/.cache/tmp/claude-1001/plans-4b-after-grace/internal/console/planmail.go:65)  
   The active/per-instance checks use the earlier listing. Between that check and `SetSenderPaused`, another event or operator can pause the sender. `SetSenderPaused` rereads it but unconditionally replaces its pause kind with `plan`, so tomorrow’s sweep resumes a sender that must remain paused. Claim-mode serialization does not protect the preceding eligibility check. The new resume sweep has the corresponding stale-snapshot risk. Check eligibility inside the serialized mutation, before changing keys.

3. **Important — delayed SES events reapply yesterday’s account pause.** [mailcounts.go:227](/home/paulca/.cache/tmp/claude-1001/plans-4b-after-grace/internal/console/mailcounts.go:227)  
   This forwards `now`, which the SES caller supplies from the original message’s `SentAt`. After Monday’s capped account resumes on Tuesday, a delayed delivery or bounce for Monday reads Monday’s over-limit count and pauses every active sender again, including siblings with no Tuesday usage. Preserve event-day attribution for counters, but enforce the account’s daily ceiling against the current UTC day.

4. **Important — one broken app prevents unrelated apps from converging.** [planmail.go:72](/home/paulca/.cache/tmp/claude-1001/plans-4b-after-grace/internal/console/planmail.go:72), [planmail.go:97](/home/paulca/.cache/tmp/claude-1001/plans-4b-after-grace/internal/console/planmail.go:97), [planstorage.go:41](/home/paulca/.cache/tmp/claude-1001/plans-4b-after-grace/internal/console/planstorage.go:41)  
   These account-wide loops stop at the first failure. Apps are ordered alphabetically: an unreadable record or persistently failing credential in app `a` prevents app `z` from pausing, resuming, or changing its storage policy on every subsequent pass. Continue across independent senders/stores and aggregate failures.

5. **Important — removing a storage limit leaves its existing deny indefinitely.** [plangracepass.go:86](/home/paulca/.cache/tmp/claude-1001/plans-4b-after-grace/internal/console/plangracepass.go:86)  
   With the catalog still enabled, moving an account to a plan with `StorageBytes == 0` stops storage measurement. The pass deletes the cap-state row without running storage convergence, leaving `WritesDenied` and the IAM deny intact forever. Handle removal of this individual cap explicitly; distinguish it from an unreadable measurement and from disabling plans entirely.

6. **Minor — the displayed email stage can disagree with the actual pause.** [plangracepass.go:342](/home/paulca/.cache/tmp/claude-1001/plans-4b-after-grace/internal/console/plangracepass.go:342)  
   After a free account pauses at 100 sends, upgrading its limit to 1,000 immediately removes the `email_paused` stage because the calculated threshold changes. Its credentials remain paused until the next UTC day. This discrepancy persists beyond the acknowledged hourly measurement lag. Derive the displayed stage from applied enforcement state.

7. **Minor — the MinIO contract never exercises the new deny.** [writesdenied_test.go:32](/home/paulca/.cache/tmp/claude-1001/plans-4b-after-grace/internal/objstore/writesdenied_test.go:32)  
   The new tests inspect JSON and the memory provisioner. The live fixture still installs only the existing writable policy at [.amadan/ci.d/30-minio-contract:298](/home/paulca/.cache/tmp/claude-1001/plans-4b-after-grace/.amadan/ci.d/30-minio-contract:298). A green contract run therefore does not establish that the new stage refuses uploads while preserving downloads, listing, and deletion, or that clearing restores uploads.

Static checks confirmed that the policy preserves both anti-forgery denies and the scanning deny; environment stores are enumerated; unreadable storage measurements leave enforcement unchanged; and catalog-off entry points skip new enforcement. The hourly mail sweep lists every live app and reads its senders each hour.

Targeted tests were attempted with `GOFLAGS=-buildvcs=false`, but Go could not create its build directory in the read-only sandbox. No tests ran. HEAD and the working tree remain unchanged.

**Census verdicts**, limited to the card’s root-read question:

- **`internal/console`: approve.** Reviewed the changed enforcement, notification, and adapter functions and their downstream calls. Existing claim authorization remains in [claim_backends.go:205](/home/paulca/.cache/tmp/claude-1001/plans-4b-after-grace/internal/console/claim_backends.go:205); purge still refuses provisioning. No new root filesystem or execution authority was identified.
- **`internal/mail`: approve.** [mail.go:83](/home/paulca/.cache/tmp/claude-1001/plans-4b-after-grace/internal/mail/mail.go:83) adds a pause-kind constant only.
- **`internal/objstore`: approve.** [writesdenied.go:16](/home/paulca/.cache/tmp/claude-1001/plans-4b-after-grace/internal/objstore/writesdenied.go:16) uses existing validated record reads and CAS writes through `PutIn`; policy generation adds a deny without changing resource selection, existing validation, or root read targets.

**Verdict: changes required.**