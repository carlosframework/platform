1. **R1 P1 #1 — Resolved.** Unsubscribe clears confirmation and invalidates unused confirm tokens. Tests cannot lift the unsubscribe; fresh confirmation does so transactionally. [alertstore.go:1214](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertstore.go:1214).
2. **R1 P1 #2 — Resolved.** Each process checks sealed targets against its key and persists `needs_reentry`; the drain also marks decryption failures. [alertengine_pass.go:246](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertengine_pass.go:246).
3. **R1 P2 #3 — Resolved.** Flapping holds use the persisted quiet-start time, including when every member goes Gone. [alertengine.go:210](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertengine.go:210).
4. **R1 P2 #4 — Resolved.** Fresh certificate readings remain evaluated; missing members receive no Gone while any listed box is stale, as R-40b requires. [alertsignals.go:395](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertsignals.go:395).
5. **R1 P2 #5 — Resolved.** Conditional-read and timed-list errors propagate without unconditional retries; unsupported capabilities retain the permitted fallback. [alertsignals.go:80](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertsignals.go:80).
6. **R1 P2 #6 — Resolved.** Switching Off transactionally deletes unsent incident messages, and the drain rechecks rule enablement. [alertstore.go:1025](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertstore.go:1025), [alertnotify.go:516](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertnotify.go:516).
7. **R1 P2 #7 — Resolved.** The Luna documentation review is recorded, with the controller’s corrections identified. [LUNA-DOCS-RESULT-fleet-alerts-1.md:1](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/docs/superpowers/notes/LUNA-DOCS-RESULT-fleet-alerts-1.md:1).

No new P1, P2 or P3 findings in the fix diff. R1 P3 #8 is also resolved: the retired-watcher search returns no matches.

**Census verdicts**

| Class | Verdict |
|---|---|
| Body: `statusLoop`, `CollectBox` | R1 approval retained; unchanged. |
| New: `engineBeatLstat` | R1 `legacy/accepted-legacy` approval retained; unchanged. |
| Envelopes | No root-read envelope moves. All five R1 approvals retained. |
| Other root-read classes | No changes. |
| Record-write: `NewServer` | **Approve.** Independently recomputed both digests; the new digest matches the pin. The sole function change registers the confirm-link handler, which queues a console.db row without bucket writes. |
| Authority site: `seal.Open` | **Approve.** The entry matches [checkSealedTargets:257](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-alerts/internal/console/alertengine_pass.go:257): authenticated decryption of stored ciphertext, with plaintext discarded. |

Deferred-minor triage: R1’s must-fix items are resolved. Other R1 follow-up dispositions remain unchanged; the additional Task 11 documentation corrections are addressed. The two accepted residuals introduce no finding.

Reviewed commit `83960b910cbdfba0f1e04938362ae73663532a3a`, using the prescribed fix range. Regression tests were inspected, not executed. `git diff --check` passes. No files changed and no subagents spawned.

**READY**