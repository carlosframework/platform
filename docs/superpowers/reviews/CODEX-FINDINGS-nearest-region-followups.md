Reviewed `origin/main..1bc9b1c4098e51770114d224ee3bcd0a558d9255`, round 1.

No P1, P2, or P3 findings.

The build targets stamp the full HEAD independently of `SHA`. Activation rejects missing or malformed commits before any store access. Existing empty-commit floors remain readable; migration’s release-version comparison remains unchanged. The commit validation accepts both SHA-1 and SHA-256 object names.

Sidecar normalization reaches validation, S4, the leftover check, claim placement, and persistence consistently. The new HTTP witness models dev’s home placement and would fail without the fix. The other named paths introduce no raw-home-code S4 regression.

Census verdicts:

- **Approve `.`** — [accounts_hostsused.go:48](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-followups/accounts_hostsused.go:48). Build identity now comes through `version.Revision()`; floor comparison and store access remain unchanged.
- **Approve `internal/provision`** — [hostsused.go:220](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-followups/internal/provision/hostsused.go:220). The added refusal precedes the unchanged conditional write to the fixed floor key. No new read or authority.
- **Approve `internal/version`** — [version.go:20](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-followups/internal/version/version.go:20). Reads linker-stamped identity or embedded Go build metadata; introduces no tenant-controlled path or runtime file access.

All three envelope hashes and the `WriteHostsFloor` record-write digest independently matched. Changed Go files pass formatting checks; `git diff --check` is clean.

Targeted tests were attempted but could not start because the read-only sandbox blocked Go’s work-directory creation. Runtime behavior therefore remains unverified here. No files were edited, subagents spawned, or full suites run.

**READY**