Round 1 P1: **resolved** — team authorization now covers the claim revision read or deleted.

Reviewed `422a90bf..aeb93839` against worktree HEAD `142629eed4cd0920d86bd837860b9496284267b1`, round 2 of 3.

No new P1 or P2 findings.

Verified:
- Detach rechecks scope under app-then-host locks in both lifetime modes and skips first-route retirement for teams: [apidomains.go:1047](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/regional-domains-447/internal/console/apidomains.go:1047).
- Deletion requires the authorized ETag and uses conditional deletion without an unconditional fallback: [claims.go:840](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/regional-domains-447/internal/domains/claims.go:840). Both DirStore and S3 enforce that condition.
- Both GET handlers authorize the actual claim snapshot returned: [apidomains.go:1452](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/regional-domains-447/internal/console/apidomains.go:1452), [apiplacements.go:98](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/regional-domains-447/internal/console/apiplacements.go:98).
- Non-team detach behavior and the host-claim alias-detach refusal remain intact.

Validation: code inspection and clean `git diff --check`. Targeted tests could not start because the read-only sandbox blocked Go’s work-directory creation. GOCACHE remained unset. No files were edited, no subagents were spawned, and no full suites were run.

This scoped review stops under stopping rule 1.

READY