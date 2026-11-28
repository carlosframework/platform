Reviewer: **Codex GPT-6-Astra**

Reviewed round 1 at `b26d155b5a63b737e3f67dfa72b8ffd43d005bc0` against `origin/main` `cdf98181c40def06a8ebc780c2c58a04e42e0c59`. No files changed, no tests run, and nothing posted.

Below, **spec** means `docs/superpowers/specs/2026-11-20-platform-push-submission-design.md`; **plan** means `docs/superpowers/plans/2026-11-20-platform-push-submission.md`.

1. **P1 — Task 3 shares connections between keys Apple requires to be separated.**

   **Evidence:** spec:260–265 and plan:121 prescribe one transport per environment. Plan:103–105 accepts multiple keys, including unrelated topic-specific keys and different teams.

   **Failure scenario:** after a production connection authenticates with Equipo’s key, a request using another unrelated production key reuses that connection. Apple rejects it with `UnrelatedKeyIdInToken`; different teams cannot share a connection either. This defeats decision 9’s supported multiple-key configuration. [Apple’s token-based connection rules](https://developer.apple.com/documentation/usernotifications/establishing-a-token-based-connection-to-apns) explicitly describe these restrictions.

   **Fix:** partition transports by environment and authentication identity—one pool per key is sufficient here. Define connection replacement on key rotation and topic-set changes. Add alternating-key tests that enforce Apple’s connection binding, rather than merely checking headers.

   **Fault family:** APNs connection authentication must match every request using that connection.

2. **P1 — Tasks 1 and 4 do not account for existing gates their prescribed edits break.**

   **Evidence:** plan:34 allows additional call-site lines in `agent.go`; plan:80 and :135 require them. `.amadan/code-health.tsv:2228` caps that file at 3,214 code lines, and :2210 caps `runAgent` at 688. `internal/codehealth/codehealth_test.go:90–131` rejects increases; there is no “few call sites” exemption.

   Task 1 also changes exact `InaccessiblePaths` strings without updating their existing assertions:
   - `internal/host/units_rootfs_test.go:71,82–95`
   - `internal/host/dbreads_test.go:127,133–135`

   **Failure scenario:** following the listed edits increases the capped agent code and makes the binary/rootfs restatement and dbread assertions disagree with the unit files. The planned passing gates cannot pass as written.

   **Fix:** explicitly extract existing agent wiring/reporting into helpers so both file and function counts stay within their allowances. Include the affected unit assertions in Task 1, retaining their isolation guarantees. Update the planned census scope for the extraction. Also correct the claim that `backend_exec.go` is necessarily over the ratchet’s code-line threshold: physical lines are not its metric.

   **Fault family:** the implementation plan must preserve existing executable gates.

3. **P2 — Task 3 contradicts the response contract and Task 6 retries too early.**

   **Evidence:** spec:132–152 promises Apple’s responses, including `500` and `503`, inside a platform `200`. Plan:122 instead maps every Apple `5xx` to `503 APNS_UNAVAILABLE` with `Retry-After: 5`; plan:172 retries platform `503` after 1, 2 and 2 seconds.

   **Failure scenario:** Apple’s actual response is lost, and the library immediately resends during an Apple outage. It also ignores the platform’s own retry delay. Apple advises waiting 15 minutes before retrying APNs `5xx` responses. [Apple’s response guidance](https://developer.apple.com/documentation/usernotifications/handling-notification-responses-from-apns).

   **Fix:** preserve Apple `5xx` results as decision 8 requires, document their retry delay, and make library retries respect `Retry-After` and the caller’s deadline. Explicitly map a final `ExpiredProviderToken`—after a failed or ineligible refresh—to `503`; plan:122 currently leaves that terminal branch ambiguous. Test all these cases.

   **Fault family:** response provenance and retry timing.

4. **P2 — The claimed provider-token guarantee lacks reload and concurrency rules.**

   **Evidence:** spec:255–259 claims nothing can cause excessive token updates. Plan:106 reloads configuration on changes and `SIGHUP`, while :107 defines token state “per key” without specifying preservation across reloads or synchronization.

   **Failure scenario:** reconstructing `Tokens` after a grant-only reload mints another JWT while the existing connection remains open. Concurrent first use can also mint competing tokens unless serialized.

   **Fix:** retain synchronized token state for unchanged key identities across reloads; replace the associated connection when authentication identity changes. Test concurrent first use, grant-only reloads, repeated `SIGHUP`, and refresh races. Qualify the absolute claim: Apple describes the update limit **per connection**, so separate processes or restarts with new connections are not, by themselves, proof of a violation. [Apple’s refresh rules](https://developer.apple.com/documentation/usernotifications/establishing-a-token-based-connection-to-apns).

   **Fault family:** provider-token lifecycle must remain consistent with connection lifecycle.

5. **P2 — The residual understates pause bypass and overstates network confinement.**

   **Evidence:** spec:285–299 claims paused apps cannot send, but places pause enforcement entirely in the agent. Spec:213–220 allows localhost as well as Apple addresses. Decision 5 also describes mail’s route check as box-exact, although the merged mail spec:81 explicitly says it is region-and-pool-wide for records without `FleetBox`.

   **Failure scenario:** a compromised agent submits directly to the pusher despite an operator pause; the pusher has no independent pause check. A compromised pusher can also contact reachable loopback services, so “can talk to Apple only” is inaccurate.

   **Fix:** state explicitly that agent compromise bypasses pause and per-host attribution/rates, leaving grants and the key-wide bucket as the controls. Describe localhost/resolver access as exceptions and correct the comparison with mail. Preserve the already accepted no-bucket-read decision.

   **Fault family:** documented guarantees must match the component enforcing them.

6. **P2 — The device-token length restriction is not an APNs contract.**

   **Evidence:** spec:114 and plan:25 require 32–100 decoded bytes. Apple says device tokens have variable length and providers must not assume their size. [Apple’s device-token documentation](https://developer.apple.com/documentation/uikit/uiapplicationdelegate/application(_:didregisterforremotenotificationswithdevicetoken:)).

   **Failure scenario:** an otherwise valid token outside that interval is rejected locally without reaching Apple.

   **Fix:** validate nonempty, even-length hexadecimal within the overall request-size bound. If a separate platform limit remains necessary, identify it as a platform restriction rather than an Apple rule and justify it.

   **Fault family:** opaque provider identifiers must not be constrained by undocumented assumptions.

7. **P2 — Status reports readiness that the console cannot establish.**

   **Evidence:** plan:154 says the console cannot see grants, yet :155 displays `Push: on`. The copy deck’s `PPS-C4` calls an armed box `ready`, and `PPS-C11` says pause stops every notification “at once.” Plan:135 instead uses serial refresh and retains the previous pause value on read errors.

   **Failure scenario:** an ungranted app appears ready because another app’s key armed the box, while every submission receives `TOPIC_NOT_ALLOWED`. A newly requested pause can also remain unapplied during a store read failure.

   **Fix:** label the observable states accurately: “not paused” and “pusher armed,” with grant availability unverified. Describe pause propagation and its read-error limitation; distinguish unknown initial state from an absent record. Add status cases for an ungranted app and delayed pause propagation.

   **Fault family:** operator-visible state must not imply unobserved authorization or propagation.

8. **P2 — The disarm command does not reliably remove the key.**

   **Evidence:** plan:203 uses `sudo rm /etc/carlos-pusher/AuthKey_*.p8`; spec:217–220 makes the parent directory `0750 root:carlos-pusher`.

   **Failure scenario:** an ordinary Session Manager user cannot enumerate that directory. Its shell expands the wildcard **before** invoking `sudo`, so it either leaves a literal wildcard or rejects the command. The secret remains on disk after the documented cleanup.

   **Fix:** for this exact key, remove `/etc/carlos-pusher/AuthKey_NS36T57NS4.p8` explicitly; for general cleanup, perform enumeration inside the privileged command. Verify absence afterward. Restore the mail runbook’s explicit session-recording check before pasting the key.

   **Fault family:** operator cleanup must actually remove credential material.

9. **P3 — The template census count is inconsistent.**

   **Evidence:** plan:76 says twelve templates but enumerates nine unit templates plus `claimunit_template.go` and `demo_units/demo.conf`: eleven. The current matching production files agree with eleven.

   **Fix:** correct the count and keep the test’s derived set authoritative. Keep rootfs’s separate namespace treatment explicit.

   **Fault family:** review inventory accuracy.

The existing `EdgeMainPIDPeer` plus `vettedListener.Accept` supports the proposed peer boundary, including its stated same-UID tracing residual. The root-owned directory and file permissions provide the proposed credential separation. Optional `-` paths accommodate directories absent at unit startup; they do not retrospectively hide directories created later.

The resolver design is viable with a loopback systemd-resolved stub; direct queries to an upstream resolver outside the allow-list fail. Task 1’s explicit stop-and-report gate is appropriate. The IMDS-only fallback would materially weaken the stated confinement and must remain subject to review.

**NOT READY**