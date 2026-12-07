Reviewer: **Codex GPT-6-Astra**

Reviewed round 2 at `d6f8ae57e6957fdffe4fdc92eff86dbff2d35a83`, limited to the specified revision diff from `b26d155b5`. No files changed, tests run, subagents spawned, or content posted.

Below, **spec** means `docs/superpowers/specs/2026-11-20-platform-push-submission-design.md`; **plan** means `docs/superpowers/plans/2026-11-20-platform-push-submission.md`.

Round 1 disposition:

- **P1-1 — Partly resolved:** separate keys now have separate transports; topic-set changes still retain connections that Apple requires replacing.
- **P1-2 — Resolved:** the plan requires extraction before growth, updates both exact unit assertions, and includes the extraction in the planned census.
- **P2-3 — Partly resolved:** response provenance, terminal provider-token failures and client retry timing are corrected; Apple’s explicit 15-minute retry guidance remains diluted.
- **P2-4 — Resolved:** minting is serialized, unchanged keys retain token state, and changed signing identities replace tokens and transports.
- **P2-5 — Resolved:** the residual now states pause bypass, forged host attribution, the key-wide bound, loopback access and mail’s region-and-pool qualification.
- **P2-6 — Resolved:** the former size assumption is replaced by an explicitly identified platform cap.
- **P2-7 — Partly resolved:** readiness labels and grant visibility are corrected; operator-facing pause wording still promises propagation the system cannot guarantee.
- **P2-8 — Resolved:** cleanup uses the exact key path or privileged wildcard expansion, verifies absence, and restores the session-recording check.

1. **P1 — Tasks 2–3 retain an obsolete APNs topic mapping after reload.**  
   **Carried forward from R1 P1-1.**

   **Evidence:** plan:106 defines identity solely as key ID, team ID and key bytes, and explicitly retains the transport whenever those are unchanged. Spec:274–278 prescribes the same rule. Plan:110 tests grant-only edits and changed key bytes, but no topic-set change.

   **Failure scenario:** a connection authenticates before a new bundle ID is added at Apple. The operator then adds that topic to the same key’s configuration and grants it to an app. Reload succeeds, but the prescribed identity comparison retains the existing connection. Requests for the newly added topic fail: Apple establishes the team/bundle mapping on the first push and requires new connections for newly added topics. Separate transports per signing key do not address this lifecycle transition. [Apple’s connection mapping rules](https://developer.apple.com/documentation/usernotifications/establishing-a-token-based-connection-to-apns).

   **Concrete fix:** distinguish signing identity from connection configuration. Retain the synchronized JWT state when signing identity is unchanged, but replace the connection pool when its environment or configured topic set changes. Add a fake-server test that captures the topic mapping at connection establishment, rejects the newly added topic on the old connection, and accepts it on the replacement. Document reconnection for relevant Apple-side mapping changes too.

   **Fault family:** **APNs connection authentication must match every request on it.** This is the second consecutive round in the same family.

2. **P2 — §4.2 still omits Apple’s actual retry interval.**  
   **Carried forward from R1 P2-3.**

   **Evidence:** spec:158 describes Apple’s guidance as “minutes, not seconds.” Plan:173 correctly leaves retries of Apple answers to the application’s queue, making the specification’s guidance the remaining instruction for that queue.

   **Failure scenario:** an application retries an APNs `500` or `503` after one minute, satisfying the revised text but preceding Apple’s documented interval. Apple specifies retrying these responses after **15 minutes**, with backoff as appropriate. [Apple’s response guidance](https://developer.apple.com/documentation/usernotifications/handling-notification-responses-from-apns).

   **Concrete fix:** state the 15-minute guidance explicitly in §4.2 and the application-facing retry documentation. Keep rastrillo’s corrected rule of never automatically retrying Apple answers.

   **Fault family:** response provenance and retry timing.

3. **P2 — Task 5 still presents requested pause state as timely enforcement.**  
   **Carried forward from R1 P2-7.**

   **Evidence:** plan:155 requires documentation saying a pause reaches boxes within seconds. Spec:93 makes that statement while also acknowledging that read failures retain the previous value and an unread initial state permits sending. Plan:136 preserves those semantics. The referenced copy deck, `docs/superpowers/plans/platform-push-submission-copy.json:67`, still says pause “stops every notification … within seconds.”

   **Failure scenario:** the console successfully writes a pause, but an agent cannot read it and retains its previous unpaused value. The operator sees “paused” and documentation promising enforcement within seconds while that box continues sending. The status response contains no per-agent pause acknowledgement establishing otherwise.

   **Concrete fix:** describe status as the configured pause state and propagation as normally taking seconds when agents can read the store. State that read failures delay enforcement and identify disarming as the independent box-local brake. Add the previously requested status/documentation cases for an ungranted app and delayed pause propagation.

   **Fault family:** operator-visible state must not imply unobserved authorization or propagation.

4. **P3 — The template-count correction remains incomplete.**  
   **Existing R1 P3-9 follow-up; not a new blocker.**

   **Evidence:** spec:90 now correctly says eleven templates, but spec:355 still says twelve. Plan:210–212 lists no follow-ups.

   **Failure scenario:** the test inventory still gives an implementer conflicting counts.

   **Concrete fix:** retain this on the branch’s follow-up list and make §8.1 agree with the derived inventory.

   **Fault family:** review inventory accuracy.

The two-round stopping rule applies to finding 1. Paul’s choices are to gate topic-set changes before reload and report the required operator action, remove live topic-set reload support, or enforce connection compatibility in one place with a guard test. I recommend the third. This requires Paul’s choice before another fix in that family; nothing was posted because this review explicitly forbids posting.

**NOT READY**