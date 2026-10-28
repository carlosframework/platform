Reviewed `26578a2c..17349ef79a311d9f01113b0e40590a8d92fcd8e1`, round 1.

- **P1 — Brief §6: a subsequent pass can discard a settling host’s retry deadline.**  
  `pass()` skips hosts whose `nextAttempt` remains in the future at [certwarm.go:473](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/cert-warm-443/internal/edge/certwarm.go:473), but updates `settleWait` only when it receives another settling error at [certwarm.go:519](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/cert-warm-443/internal/edge/certwarm.go:519). Consequently, a pass that skips outstanding holds can return the hourly delay at [certwarm.go:561](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/cert-warm-443/internal/edge/certwarm.go:561). The loop then replaces `passDue` at [certwarm.go:289](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/cert-warm-443/internal/edge/certwarm.go:289).

  **Failure scenario:** A is held for 45 seconds. At 20 seconds, an existing DNS retry for baseline host B succeeds and triggers a pass. That pass skips A, warms B, and returns one hour. Without another qualifying wake or an issuer handshake, A remains without a certificate for approximately an hour. Different hold deadlines can produce the same failure when the earliest hold expires.

  **Fix:** retain outstanding settlement deadlines across passes and include skipped settling hosts when calculating the next pass. Compute the remaining delay from absolute deadlines. Add clock-controlled regressions for an intervening DNS-triggered pass and multiple hold deadlines. The current test manually deletes `nextAttempt` before retrying at [certsettle_test.go:225](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/cert-warm-443/internal/edge/certsettle_test.go:225), so it cannot catch this.

  **Fault family:** retry scheduling — every pending settlement must retain a scheduled retry through unrelated passes.

No additional P2 or P3 findings.

The other inspected paths preserve the existing admission checks. Mirror/local-cache fallback remains available during a hold; renewal timers require an existing certificate; wildcard issuance is unaffected. The tracker uses replaced snapshots, and the wire error is generic. Test coverage does not directly pin every requested case, including failed-boot baseline handling, an empty box label, and a held `seen == true` renewal re-arm.

**Census — `internal/edge`: APPROVE** for this commit. Reviewed the new tracker and error helpers in [certsettle.go:54](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/cert-warm-443/internal/edge/certsettle.go:54), the policy change at [certsync.go:204](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/cert-warm-443/internal/edge/certsync.go:204), and the warm changes cited above. They add an in-memory refusal and retry bookkeeping, introduce no new external read targets or execution paths, and preserve the host and issuer checks. The scheduling defect does not expand root authority.

The permitted targeted test command could not start: Go could not create its work directory on the read-only filesystem. `git diff --check` passed. No files were edited.

**NOT READY**