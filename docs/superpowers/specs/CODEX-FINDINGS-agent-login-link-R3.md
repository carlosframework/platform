- R2 finding 1, P1 — **Resolved by the cut:** cross-browser email-code matching is removed.
- R2 finding 2, P1 — **Resolved by the cut:** conditional address accounting is removed.
- R2 finding 3, P2 — **Resolved:** GET lookups and CSRF-protected decisions have separate budgets.
- R2 finding 4, P2 — **Partly resolved:** replacement invalidates older links, but the wording still incorrectly includes refused resend requests.
- R2 finding 5, P2 — **Resolved:** attribution from the same GeoIP snapshot is required.

Reviewed commit `1018f8bfed673828ccc6c65bf7bc06997cf01143`. The referenced implementation matches local `origin/main` at `0d55ef8c455e10c4bc709c45c9b3ab7a22aabee8`. No files changed, subagents spawned, or tests run.

No P1 findings.

1. **P2 — §4: requesting another email does not always invalidate the previous one.**

   **Problem:** [design:186](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/docs/superpowers/specs/2026-11-07-agent-login-link-design.md:186) says asking again kills the earlier link and code. Replacement happens only when a new challenge is created.

   **Evidence:** a rate-limited resend calls `HoldEmailChallenge` at [server.go:3936](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/server.go:3936), which preserves an existing live challenge at [emailsignin_store.go:171](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/emailsignin_store.go:171). The existing test explicitly checks successful redemption after refused requests at [emailsignin_test.go:1107](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-agent-login-link/internal/console/emailsignin_test.go:1107).

   **Failure scenario:** someone double-taps Continue or immediately requests another email. The second request is throttled; no replacement email arrives, and the first link remains valid despite the specification saying it was killed.

   **Concrete fix:** qualify replacement as occurring when an accepted request creates a new challenge. Explicitly state that a refused resend preserves the existing live challenge. No implementation change is needed.

   **Invariant:** documented challenge replacement must preserve the existing double-click and throttled-resend recovery behaviour.

No P3 findings. No remaining operative text depends on cross-browser email codes. The split-budget requirements preserve decision capacity against forced GETs and require refusal before resolution. The `next` chain, retained approval gates, and pending-file requirements are compatible with the current code.

Fix the P2 without another review round.

**READY AFTER FIXES**