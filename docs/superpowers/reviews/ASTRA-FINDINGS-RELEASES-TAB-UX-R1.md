Reviewer: Astra (codex exec -m gpt-6-astra, effort high, read-only), brief CODEX-REVIEW-BRIEF-RELEASES-TAB-UX.md, tip 4d4ce1eb0. Round 1. Final answer verbatim below.

1. **P2 — Items 2–3: Canary versions lose Make live on one-channel apps.**  
   [releasesview.go:24](internal/console/releasesview.go:24) includes every channel in `Live` and `Previous`. [app_releases.html:93](internal/console/templates/app_releases.html:93) then hides Make live whenever `Live` is true.

   With gated `edge` serving `v1` and `canary/rc1` serving `v2`, both rows say Live, and `v2` loses its control for promotion onto `edge`. Canary history can also produce an unrelated Before marker. `liveNowTargets` already filters these channels correctly.

   **Fix:** Derive one-channel row state from the declared pipeline channel only. Add coverage with a distinct canary version, including an unreadable declared pointer. **Fault family:** Row state and action availability must describe the channel the action targets.

2. **P2 — Live now: Rollbacks attribute the current change to an earlier promoter.**  
   [app_releases.html:54](internal/console/templates/app_releases.html:54) combines the current pointer’s timestamp with `Actor`. However, [view.go:919](internal/console/view.go:919) selects the newest audit entry matching the version. Rollback preserves that old audit trail ([release.go:1573](internal/release/release.go:1573)) while signing assigns a fresh timestamp.

   If Alice originally promoted `v1` and Bob later rolls back to it, Live now says “just now by Alice.”

   **Fix:** Append the actor only when the audit record describes the current pointer change; otherwise omit attribution. Add a rollback case with different original and current actors. **Fault family:** Displayed time and actor must refer to the same event.

Checked all eight numbered items. No further findings: authority gates and rollback conditions remain unchanged; malformed pending payloads fall back correctly; Overview supplies the required fields; escaping, markup, time-helper boundaries and JSON projections check out. Updated assertions remain meaningful.

Validation limits: focused tests could not start because Go’s attempted `go.mod` update was refused by the read-only sandbox. Amadan was unreachable, and rendered viewport checks were not performed. `git diff --check` passed. A `go.mod` working-tree change appeared during review; it was excluded from this committed-tip review and left untouched.

**READY AFTER FIXES**
