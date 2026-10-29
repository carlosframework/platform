Reviewed `d1ec32cc..b53764c4` at `782a301d`, Task 6 round 1. No P1 findings.

1. **P2 — Trailing-dot hostnames miss the regional claim.**  
   **Location:** [cli.go:181](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/regional-domains-447/cli.go:181).  
   **Evidence:** `regionalClaimHost` lowercases and removes `*.`, but retains a trailing dot. `NormalizeAliasHost` removes that dot (`internal/domains/claims.go:954`), and the claim writer requires canonical names (`claims.go:250`). `GetClaim` reads the supplied key without normalization (`claims.go:604`).  
   **Failure scenario:** With a regional claim on `shop.example.com`, adding `shop.example.com.` or `*.shop.example.com.` reads `domains/shop.example.com..json`. Not-found permits the add despite the readable canonical claim. Verified by tracing these functions.  
   **Fix:** Normalize the claim host after removing the wildcard prefix. Preserve existing add behavior when normalization fails. Cover trailing dots, mixed case, and normalization failures in tests.  
   **Fault family:** Consistent hostname identity between claim writes and refusal reads.

2. **P2 — The binary test does not isolate deployment configuration.**  
   **Location:** [cli_add_regional_test.go:47](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/regional-domains-447/cli_add_regional_test.go:47), lines 53 and 103.  
   **Evidence:** `carlosTestEnv` inherits deployment variables (`scopedkeys_e2e_test.go:29–51`). `run(nil, claimed)` therefore does not unset the store or public key. The configured-store cases also leave `CARLOS_DEPLOYMENT_BUCKET` inherited; that variable takes precedence over the fixture directory (`cli.go:2058–2065`).  
   **Failure scenario:** Running from a configured deployment shell can read its bucket instead of the fixture, or make the “no store” assertion fail. Verified from environment construction and store selection.  
   **Fix:** Explicitly clear `CARLOS_DEPLOYMENT_BUCKET`, `CARLOS_DEPLOYMENT_DIR`, and `CARLOS_RELEASE_PUBKEY` before applying each case’s overrides.  
   **Fault family:** Test isolation from operator deployment state.

Targeted tests could not start because the read-only sandbox prevented Go from creating its work directory. `GOCACHE` remained unset. No files were edited; no full suites or subagents were run. Apply these P2 fixes without reopening review.

READY AFTER FIXES