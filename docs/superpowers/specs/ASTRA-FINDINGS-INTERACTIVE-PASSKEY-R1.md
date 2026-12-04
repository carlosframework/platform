# Astra findings, interactive passkey gate spec, round 1

Reviewer: Astra (codex exec -m gpt-6-astra, effort high, read-only), brief CODEX-REVIEW-BRIEF-INTERACTIVE-PASSKEY.md, spec commit e94a80ce0. Final answer verbatim below.

Reviewed `e94a80ce0dd445b657455497082a3cb10c38e3c5`, round 1 of 3. No files changed or tests run.

1. **P1 — §6: a stolen owner CLI credential can disable the protection.**  
   The spec makes disabling approvals owner-only but requires no fresh authentication ([spec:128](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:128)). The existing endpoint checks the bearer’s membership and owner role, then writes the setting without step-up ([apiinteractivesetting.go:30](/home/paulca/.cache/platform-passkey-gate/internal/console/apiinteractivesetting.go:30)). An attacker holding an owner’s CLI credential can disable the gate and immediately open a session, contradicting the claim that the credential alone opens nothing.  
   **Fix:** retain the owner opt-out, but require a fresh passkey approval bound to the policy-loosening operation before committing it.  
   **Fault family:** CLI possession must not authorize bypassing the presence requirement.

2. **P1 — §7.4: spending a gesture is not atomic across approvals.**  
   The proposed wrapper checks whether the gesture was spent, followed by a CAS on one approval row ([spec:267](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:267), [spec:280](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:280)). Two POSTs for different pending sessions can both pass the check before either writes; both row CAS operations then succeed. The existing session-keyed step-up upsert provides no consumption protection ([stepup.go:160](/home/paulca/.cache/platform-passkey-gate/internal/console/stepup.go:160)).  
   **Fix:** read and validate the exact proof, check its address-wide spending state, and record its consumption together with the approval transition in one transaction. Requester and owner approvals must share that mechanism. Require a concurrent two-approval test.  
   **Fault family:** one gesture authorizes at most one session approval.

3. **P1 — §7.4 / §9.5: the timestamp comparison does not establish freshness across clock skew.**  
   The spec accepts `auth_time > created_at` while retaining future-side skew tolerance ([spec:264](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:264)). Existing validation accepts Keymail timestamps up to 60 seconds ahead ([stepup.go:78](/home/paulca/.cache/platform-passkey-gate/internal/console/stepup.go:78), [stepup.go:169](/home/paulca/.cache/platform-passkey-gate/internal/console/stepup.go:169)). With Keymail 30 seconds ahead, a gesture made at console time 12:00:00 is stamped 12:00:30. A session requested at 12:00:10 accepts that earlier, unspent gesture. No new gesture is required.  
   **Fix:** bind a forced step-up attempt and its verified callback to the particular approval and stage, with the attempt created after that stage becomes eligible. Do not establish ordering solely by comparing clocks. Specify tests for both skew directions and second-resolution timestamps.  
   **Fault family:** proof of presence must occur after the session request.

4. **P1 — §7.2: authorization can expire during the approval wait without preventing admission.**  
   The flow reads policy once and proceeds after approval, explicitly rechecking only busy state ([spec:189](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:189)). Current bearer validation and membership checks occur before upgrade ([authcli.go:503](/home/paulca/.cache/platform-passkey-gate/internal/console/authcli.go:503), [apiinteractive.go:103](/home/paulca/.cache/platform-passkey-gate/internal/console/apiinteractive.go:103)); admission’s record CAS checks neither ([interactive.go:62](/home/paulca/.cache/platform-passkey-gate/internal/provision/interactive.go:62)). A member can open a pending request, be removed from the account, then approve using their still-valid personal browser session and passkey. The specified requester-address check still passes. Revoking the CLI credential during the wait has the same gap.  
   **Fix:** before consumption/admission, revalidate the original credential, requester membership, app eligibility and applicable policy. Cancel requests whose authority disappeared; explicitly define how tightened policy affects pending requests.  
   **Fault family:** authorization must remain valid when execution is admitted.

5. **P1 — §6: older config writers silently remove owner approval and session limits.**  
   Absence is safe for the passkey flag, but means **off** for owner approval and **no limit** for the cap ([spec:122](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:122)). Existing writers decode into a typed `Manifest`, discard unknown fields, and marshal it back ([store.go:107](/home/paulca/.cache/platform-passkey-gate/internal/appconfig/store.go:107), [store.go:308](/home/paulca/.cache/platform-passkey-gate/internal/appconfig/store.go:308)). An older bucket-mode CLI changing an unrelated configuration variable therefore removes both restrictions while preserving `interactive: true`. This can happen while the upgraded console remains running; it is separate from the accepted console-rollback risk.  
   **Fix:** place the new policy in storage legacy manifest writers cannot overwrite, or specify an enforced version/migration barrier. A schema bump alone also affects old box readers, which reject unsupported schemas ([store.go:84](/home/paulca/.cache/platform-passkey-gate/internal/appconfig/store.go:84)); reconcile that with “no box roll.”  
   **Fault family:** unrelated configuration writes must not weaken session policy.

6. **P1 — §§7.2–7.5: the specified consume transition rejects fully approved requests.**  
   Consumption requires `approved → used` ([spec:203](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:203)), but successful approval ends in `ready` both with and without owner approval ([spec:280](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:280)). Implemented literally, every fully approved request fails consumption. Consuming the intermediate `approved` state instead risks skipping the owner stage.  
   **Fix:** define one transition table: `pending → ready` without owner approval; otherwise `pending → owner-pending → ready`; only `ready → used` admits. Include expiry and terminal-state conditions in every transition.  
   **Fault family:** admission requires completion of every required approval stage.

7. **P2 — §§6–7.2: combinations with passkey approval disabled are undefined.**  
   Settings apply while interactive sessions are on ([spec:139](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:139)), but the passkey-off branch says to admit exactly as today ([spec:190](/home/paulca/.cache/platform-passkey-gate/docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md:190)). That leaves an accepted owner-approval setting or session cap potentially ineffective.  
   **Fix:** define valid combinations and their enforcement. Reject owner-approval-on/passkey-off unless a separate owner-only flow is specified, and explicitly enforce configured limits independently of the requester-passkey branch.  
   **Fault family:** accepted settings must match effective policy.

8. **P2 — §7.6: the existing limit message and end accounting cannot be reused unchanged.**  
   The CLI’s `sessionLimitMsg` explicitly says “6 hour limit,” so a five-minute cap produces a false explanation ([interactive_cli.go:62](/home/paulca/.cache/platform-passkey-gate/interactive_cli.go:62)). The existing console timer starts when splicing begins and creates an End without `Started` ([interactivehub.go:732](/home/paulca/.cache/platform-passkey-gate/internal/console/interactivehub.go:732), [interactivehub.go:757](/home/paulca/.cache/platform-passkey-gate/internal/console/interactivehub.go:757)). Closing the box leg prevents obtaining its later End carrying the actual start time ([interactive.go:708](/home/paulca/.cache/platform-passkey-gate/internal/host/interactive.go:708)).  
   **Fix:** define how the console observes and records session start, arm the cap from that event, populate the synthetic End’s timing fields, and update CLI wording. Test startup delay, duration accounting and actual process termination.  
   **Fault family:** session limits and audit timestamps must describe the executed session accurately.

**NOT READY**