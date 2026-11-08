Reviewed `5128198f710f6083bbcab604b8ad3084fc844c03`, round 1. The referenced implementation matches `origin/main`. No files changed or test suites run.

1. **P1 — §4: unsent challenges defeat the claimed five-code bound.**

   The spec says send limits bound address-wide matching to five live codes. However, refused sends create ordinary challenges with random, redeemable codes: [server.go:3935](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/server.go:3935), [emailsignin_store.go:151](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/emailsignin_store.go:151), and [emailsignin_store.go:204](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/emailsignin_store.go:204).

   An attacker can create fresh flows for a victim’s address, accumulating unsent challenges beyond the five-email limit. Under “ANY live challenge,” each submitted guess tests all those codes. Additional IPs multiply the candidate set without increasing the address’s guess count.

   **Fix:** distinguish refused-send placeholders from redeemable challenges, exclude placeholders from successful matching, and enforce an explicit address-wide candidate bound. Preserve indistinguishable failure responses.

   **Invariant:** a refused send must not expand the authentication search space.

2. **P1 — §4: another browser can burn the victim’s emailed link.**

   Keeping “five wrong codes burn a challenge” while selecting challenges by a supplied address exposes another browser’s challenge to destructive guesses. The fifth failure deletes the entire row, including its link: [emailsignin_store.go:332](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/emailsignin_store.go:332). Today the lookup is restricted to the requester’s flow: [emailsignin.go:453](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/emailsignin.go:453).

   With one live challenge for the victim, an attacker submits five wrong codes using that address. Both the victim’s code and emailed link stop working. This breaks the retained protection that other browsers’ links survive guessing, stated in the email-sign-in authority at [line 204](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/docs/superpowers/specs/2026-10-21-console-email-signin-design.md:204).

   **Fix:** separate code exhaustion from link validity. Address-wide failures may exhaust the code budget, but must leave the high-entropy link redeemable. Specify attempt accounting across multiple candidate rows.

   **Invariant:** knowing an address does not authorize destroying its mailbox holder’s sign-in link.

3. **P1 — §4: removing flow binding removes the fallback login-CSRF protection.**

   `sameOrigin` deliberately accepts requests carrying neither `Origin` nor `Sec-Fetch-Site`: [emailsignin.go:70](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/emailsignin.go:70). The existing code handler then requires the browser’s challenge-bearing flow. The earlier design explicitly relies on that cookie for CSRF protection: [email-signin design:229](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/docs/superpowers/specs/2026-10-21-console-email-signin-design.md:229).

   In a supported browser that omits both headers, an attacker can auto-submit their own address and valid emailed code into the victim’s browser. The proposed fallback accepts it without a flow cookie and signs the victim into the attacker’s account.

   **Fix:** require a browser-bound form nonce for every code submission, including “I already have a code.” The nonce can be independent of the challenge, preserving R2.

   **Invariant:** possession of a valid code does not authorize signing an unrelated browser into that identity.

4. **P2 — §3: the existing CLI limiter does not actually bound lookups.**

   The current handler resolves the code first and increments the limiter only after failure: [authcli.go:1688](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/authcli.go:1688). Approval and denial have the same ordering at [line 1666](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/authcli.go:1666).

   After exhausting the budget, a caller can continue probing: misses return 429, while a live code still produces its description or succeeds. Copying this mechanism onto GET preserves an unlimited oracle, despite the spec’s reliance on a guessing bound. This defect already exists in the POST path.

   **Fix:** require a shared budget check before resolution or decision, with concurrency-safe accounting. Test a valid code after exhausting the budget, rather than merely checking that wrong codes eventually return 429.

   **Invariant:** exhausted guessing budgets prevent further code validation.

5. **P2 — §4: challenge replacement and successful cleanup are described incorrectly.**

   The spec presents address-wide cleanup as existing behaviour and motivates older-email acceptance by asking twice. Today, creating another challenge deletes earlier challenges in the same flow, and successful redemption clears that flow—not the address: [emailsignin_store.go:128](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/emailsignin_store.go:128), [emailsignin_store.go:185](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/emailsignin_store.go:185), and [emailsignin_store.go:349](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/emailsignin_store.go:349).

   A second successful request in the same browser therefore makes the older email unusable before the proposed matching runs. Keeping today’s redemption code also leaves other flows’ challenges alive.

   **Fix:** explicitly specify the required storage changes, whether older same-flow emails remain valid, and atomic address-wide invalidation on success. Reconcile “own flow first,” “newest,” and “ANY” into one algorithm.

   **Invariant:** issuance, matching and consumption must agree on which challenges remain valid.

6. **P2 — §3: the Keymail promises exceed current behaviour.**

   Keymail carries `next`, including `?code=`, when its ceremony stays in one browser. A callback in another browser fails without the original state/PKCE cookie: [server.go:4020](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/server.go:4020).

   Also, an ordinary fresh Keymail sign-in does not establish step-up freshness. Only the special fresh ceremony supplies `authTime`; email sign-in records freshness automatically: [server.go:4053](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/server.go:4053), [emailsignin.go:335](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/emailsignin.go:335).

   **Failure scenario:** moving the OAuth callback between browsers fails; completing ordinary Keymail sign-in still requires another confirmation on Approve.

   **Fix:** qualify both promises, or explicitly extend the validated fresh-Keymail ceremony to CLI sign-in. Do not infer freshness merely from session creation.

   **Invariant:** browser continuity and fresh authentication require their respective proofs.

7. **P2 — §2: pending-file cleanup can violate “newest wins.”**

   The spec allows replacement while a previous `--wait` may still be running, then instructs successful waits to delete the pending file.

   **Failure scenario:** wait A reads login A; another command saves login B; A succeeds and deletes B. B then cannot be collected. Denied and unknown terminal states also lack an explicit cleanup rule; both exist today at [auth.go:762](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/auth.go:762).

   **Fix:** serialize pending-file updates and delete only when the stored attempt still matches the completing attempt. Specify terminal-state cleanup and retention on transient failures. Reuse the credential store’s atomic 0600 write pattern at [auth.go:174](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/auth.go:174).

   **Invariant:** completion of an older attempt cannot erase its replacement.

8. **P2 — §3: the existing GeoIP answer has no city.**

   The cited API supplies country, subdivision and coordinates, not city: [apigeo.go:16](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/apigeo.go:16). The underlying answer likewise has no city field: [answer.go:39](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/geoip/answer.go:39).

   **Failure scenario:** the builder cannot render the promised city from the specified interface.

   **Fix:** specify country/subdivision with IP fallback and required source attribution, or explicitly scope the additional city-data work.

   **Invariant:** displayed location must be supported by the available data.

**NOT READY**