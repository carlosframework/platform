- R1 finding 1, P1 — **Resolved:** cross-browser matching excludes unsent rows and caps candidates at three.
- R1 finding 2, P1 — **Resolved:** cross-browser failures no longer burn challenges or their links.
- R1 finding 3, P1 — **Resolved:** code submissions require a browser-bound nonce before lookup.
- R1 finding 4, P2 — **Resolved:** CLI resolution now requires a shared, concurrency-safe budget check first.
- R1 finding 5, P2 — **Partly resolved:** replacement and code-success cleanup are explicit; the older-email link claim remains false.
- R1 finding 6, P2 — **Resolved:** Keymail’s browser binding and separate step-up are correctly qualified.
- R1 finding 7, P2 — **Resolved:** pending-file cleanup compares attempts, with terminal and transient outcomes specified.
- R1 finding 8, P2 — **Partly resolved:** country/subdivision replaces city, but required attribution remains unspecified.

Reviewed `519ccd5d42c4c599a425a91f7cb090fcbb02cc9a`. The referenced implementation matches local `origin/main` at `0d55ef8c455e10c4bc709c45c9b3ab7a22aabee8`. No files changed, subagents spawned, or test suites run.

1. **P1 — §4: a local challenge prevents “any browser” code redemption.**

   Path 1 checks only the browser’s own challenge; path 2 runs **otherwise**, rather than after a non-match. See [design:186](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/docs/superpowers/specs/2026-11-07-agent-login-link-design.md:186).

   **Failure scenario:** browser A requests an email. Browser B requests the same address within the resend interval and receives an unsent placeholder. The person enters A’s valid emailed code in B. B selects its placeholder through path 1 and rejects the code; cross-browser matching never runs. This follows directly from [server.go:3935](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/server.go:3935) and [emailsignin_store.go:151](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/emailsignin_store.go:151). Two browsers with different sent challenges have the same problem.

   **Concrete fix required if retained:** define one bounded matching operation that can accept another browser’s eligible sent code even when a local challenge exists. A local mismatch must not spend an additional guess or burn a challenge before that operation finishes. Include the refused-send placeholder scenario in the acceptance tests.

   **Invariant / family:** R2’s address-wide matching must accept an eligible emailed code independently of the receiving browser’s existing flow.

2. **P1 — §4: conditional address accounting exposes a live-challenge oracle.**

   The design requires a distinct “today’s throttled reply” after three cross-browser failures, but creates address counters only when a live sent challenge exists. See [design:208](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/docs/superpowers/specs/2026-11-07-agent-login-link-design.md:208). Today’s handler distinguishes throttled and wrong-code replies at [emailsignin.go:462](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/emailsignin.go:462) and [emailsignin.go:473](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/emailsignin.go:473).

   **Failure scenario:** from a browser without a challenge, obtain the form nonce and submit four incorrect codes for an address. A live sent challenge produces the address-hour throttle on submission four. Without one, only four of the IP’s thirty guesses have been spent, so that throttle does not occur. This reveals active sign-in state, rather than necessarily account membership. Saying “the reply is identical” for the no-challenge case does not reconcile these different response transitions.

   **Concrete fix required if retained:** specify indistinguishable responses for wrong, absent, expired and address-throttled cross-browser attempts, including consistent IP accounting and bounded equivalent work. Test the complete response sequence across those states, through and beyond the address cap.

   **Invariant / family:** R2’s address-wide matching must not expose another browser’s challenge or throttle state. This conflicts with the flow-cookie protection recorded at [email-signin design:521](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/docs/superpowers/specs/2026-10-21-console-email-signin-design.md:521).

3. **P2 — §3: GET can spend the victim’s approval budget.**

   “Resolving on GET changes no state” conflicts with charging failed GET lookups to the signed-in address and sharing that budget with POST decisions. See [design:133](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/docs/superpowers/specs/2026-11-07-agent-login-link-design.md:133). Session cookies are `SameSite=Lax` at [server.go:3041](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/server.go:3041); current POST accounting occurs behind the CSRF check at [authcli.go:1626](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/authcli.go:1626).

   **Failure scenario:** an attacker repeatedly navigates a signed-in browser to invalid approval links. Those top-level GETs carry its session cookie and exhaust its shared budget without a CSRF token. Valid Approve and Deny submissions then receive 429 until the window resets.

   **Concrete fix:** give GET resolution a separate bounded budget that cannot exhaust POST decision capacity; retain CSRF-protected accounting for POSTs. Describe the limiter mutation accurately and test forced GETs followed by a valid decision.

   **Invariant:** unsolicited navigation must not spend the browser’s protected decision budget.

4. **P2 — §4, carried from R1 finding 5: a replaced email’s link does not remain usable.**

   [Design:200](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/docs/superpowers/specs/2026-11-07-agent-login-link-design.md:200) says replacement kills the earlier link, then says the late older-email case is handled by that link.

   **Failure scenario:** two successful requests occur in the same flow, and the first email arrives last. Its link returns “Link expired” in every browser. `CreateEmailChallenge` deletes the earlier row at [emailsignin_store.go:139](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/emailsignin_store.go:139); [emailsignin_test.go:1018](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/emailsignin_test.go:1018) explicitly asserts that result.

   **Concrete fix:** state that only the newest successful same-flow issuance works. Restrict the cross-browser-link fallback claim to challenges that remain live.

   **Invariant:** the documented recovery path must agree with challenge replacement.

5. **P2 — §3, carried from R1 finding 8: GeoIP attribution is still missing.**

   [Design:124](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/docs/superpowers/specs/2026-11-07-agent-login-link-design.md:124) now names supported location fields but omits their source attribution. The API supplies attribution at [apigeo.go:58](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/apigeo.go:58), and [pointer.go:101](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/geoip/pointer.go:101) defines the credit a page displaying that data must carry.

   **Failure scenario:** the builder renders country/subdivision as specified but drops the accompanying required credit.

   **Concrete fix:** require attribution from the same lookup snapshot whenever `AttributionFor` returns one, with a rendering check.

   **Invariant:** displaying GeoIP data preserves the platform’s attribution contract.

No P3 findings. The `next` chain preserves `?code=` through email challenges, `finishSignin`, `handleHome`, and same-browser Keymail. Session, CSRF and fresh-auth approval gates remain compatible with R1.

Rev 2 closes the three original P1 mechanisms, but **does not close their address-wide-matching fault family**. Further corrective work would be needed in that family for a second consecutive round. Under the stopping rule, recommend cutting any-browser code redemption from this slice and retaining cross-browser emailed links, rather than starting another patch cycle. That scope change requires Paul’s decision because R2 remains a fixed ruling.

**NOT READY**