- **R3-1 — Partly resolved:** the persistent marker is specified, but the cooldown relies on an attempt lifetime Keymail does not enforce server-side.
- **R3-2 — Resolved:** the first terms/privacy row records the policy already in force.
- **R3-3 — Partly resolved:** the scope and promise follow Paul’s ruling; the operator action still lacks reliable backup ownership evidence.
- **R3-4 — Partly resolved:** inactive replicas are reported, but their fifteen-day erasure deadline remains unenforced.
- **R3-5 — Resolved:** initial recipients are snapshotted transactionally, with durable cohort membership.
- **R3-6 — Resolved:** the effective date now respects both the emailed lower bound and actual deliveries.
- **R3-7 — Resolved:** acceptance binds the letterhead and stored agreement; sanitization must preserve the fetched bytes.
- **R3-8 — Resolved:** UX and copy review precede implementation.

Reviewed commit `12a744b681673e15e2647b7fc7c79d3fbbdc9cb7`, limited to round 4’s scope. No files changed, subagents spawned, or test suites run.

1. **P1 — §6.2: the cooldown assumes a server-enforced Keymail attempt expiry that does not exist.**

   **Evidence:** [§6.2:581](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/docs/superpowers/specs/2026-11-25-dpa-and-retention-design.md:581) claims every attempt expires within fifteen minutes. Keymail’s state and verifier are stored in a cookie at [server.go:3860](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/internal/console/server.go:3860); the ten-minute lifetime is only cookie `MaxAge` ([server.go:3009](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/internal/console/server.go:3009)). The callback checks cookie contents and exchanges the code without checking the attempt’s age ([server.go:3905](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/internal/console/server.go:3905)).

   **Failure scenario:** a client retains the cookie and authorization URL from before deletion, then completes authorization after the cooldown. With a valid authorization code, the callback accepts the old state; the deletion gate now permits identity and session creation. Comparing lifetime constants cannot detect this missing enforcement.

   **Fix:** retain the one-hour cooldown, but enforce Keymail state expiry server-side—for example, through a single-use state record expiring after ten minutes. This needs no comparison between attempt-start and deletion timestamps. Test a retained cookie after the cooldown, using a valid provider response, and require refusal.

   **Fault family:** R1-2/R2-1/R3-1 — deletion must revoke outstanding authority to recreate an identity or issue credentials.

2. **P1 — §6.6: historical hostname use does not establish ownership of the backup being deleted.**

   **Evidence:** [§6.6:672](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/docs/superpowers/specs/2026-11-25-dpa-and-retention-design.md:672) selects hosts from audit history and trashed records, then deletes their replica prefixes unless a live record holds the host. Those prefixes are explicitly keyed by hostname alone ([createleftovers.go:4](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/internal/console/createleftovers.go:4)). Audit writes are best effort ([server.go:5218](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/internal/console/server.go:5218)), and purge removes the app’s records ([lifetimes_purge.go:86](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/internal/console/lifetimes_purge.go:86)).

   **Failure scenario:** app A’s backup is deleted, freeing its hostname. App B subsequently uses that hostname and is later deleted, leaving B’s backup. Repeating A’s cleanup finds A’s historical hostname and no live record, so the specified action deletes B’s backup. Separately, a missing audit entry followed by record removal can leave a backup undiscoverable through the proposed inputs.

   **Fix:** preserve a durable cleanup inventory before removing ownership records, identifying the app incarnation, storage location and backup generation or exact object versions. Record completed cleanup so retries cannot target a successor’s data. Require ownership and writer-exclusion proof throughout deletion; refuse ambiguous legacy prefixes. This can support the operator action without implementing #199’s automatic cleanup.

   **Fault family:** backup deletion must identify all—and only—the requesting app’s data; historical hostname association is insufficient deletion authority.

3. **P2 — §6.4: reporting inactive replicas does not enforce fifteen-day erasure.**

   **Evidence:** [§6.4:623](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/docs/superpowers/specs/2026-11-25-dpa-and-retention-design.md:623) adds an alert and manual deletion action, excludes the live prefix, and retains the unconditional fifteen-day promise. The bucket explicitly never expires current objects ([main.tf:137](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/infra/modules/deployment-buckets/main.tf:137)).

   **Failure scenario:** an abandoned replica remains after an operator misses the alert. A stopped replicator belonging to the current console is worse: its prefix is excluded from both reporting and deletion. Either can retain deleted rows beyond fifteen days.

   **Fix:** specify a deadline-enforcing cleanup workflow for authoritatively retired replicas, with retries and completion verification. Detect stalled current replication separately and require recovery or safe retirement before the deadline. Include both cases in the measurement; an alert alone is insufficient.

   **Fault family:** R1-9/R2-4/R3-4 — backup erasure deadlines must cover inactive and stalled replicas.

4. **P2 — §6.6 measurement: the acceptance criterion still assumes automatic database-backup purge.**

   **Evidence:** [§6.6:660](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/docs/superpowers/specs/2026-11-25-dpa-and-retention-design.md:660) correctly states that app purge leaves database backups. Yet [§6.6:682](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/docs/superpowers/specs/2026-11-25-dpa-and-retention-design.md:682) still says the measured purge deletes the whole replica prefix, including snapshots.

   **Failure scenario:** the prescribed measurement either fails against the intended implementation or counts operator cleanup as automatic purge, leaving the actual on-request promise unverified.

   **Fix:** measure automatic app-data cleanup separately from database-backup cleanup. For backups, start the thirty-day clock at the request and verify the operator action’s completion, retries and deletion of every version.

   **Fault family:** acceptance measurements must verify the promised deletion workflow and its actual starting event.

No P3 findings.

**NOT READY**