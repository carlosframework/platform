- **Important 1: rollback bypassed the cooldown** — **ADDRESSED**. `internal/console/apisubdomain.go:583` re-retires both activation paths at `subdomainClock()`, conditional on their own ETag; fresh-create rollback still deletes at its own ETag (`:585`). `internal/domains/namespace.go:266` stamps the new retirement time. Coverage: `TestSubdomainRetiredRollbacks` (`internal/console/subdomain_retire_test.go:237`) and `TestSubdomainRollbackRestartsCooldown` (`:571`).
- **Important 2: same-second ETag ABA** — **ADDRESSED**. Both namespace Put paths stamp a fresh Revision (`internal/domains/namespace.go:149`, `:349`), generated from 16 random bytes (`:369`). The fixed-clock, same-operator sequence and stale rollback are covered at `internal/domains/namespace_retire_test.go:136` and `internal/console/subdomain_retire_test.go:330`.
- **Minor: census header and nil-error logging** — **ADDRESSED**. `internal/provision/account_subdomains_census_test.go:5` names `memberBackups2aWriteCensusInventory` and explains the merge. `internal/console/apisubdomain.go:517` supplies a descriptive error.

### New Breakage in the Fix Diff

- **Minor — interleaving test synchronization can race**, `internal/console/subdomain_retire_test.go:551`. `claimsListed` closes before the admitted request reads the claim body; the waiting callback returns at `:624`, allowing rollback to retire the claim first. `ClaimCache.listWithHosts` reads bodies after List (`internal/domains/claimcache.go:139`), so an unlucky schedule can reject the placement and fail the test despite correct production behavior. Follow-up: signal after capturing the active claim body, or when the request reaches its body read. No new Critical/Important breakage.

### Out-of-Scope Observations

- None.

### Census ruling

- **APPROVED — AttachAccountNamespace `93653b4a…`**, `internal/provision/account_subdomains_census_test.go:200`: remains `nonrecord / sel:Put`; same create-only claim key, now with Revision (`internal/domains/namespace.go:149`, `:165`).
- **APPROVED — putNamespace `de037943…`**, `internal/provision/account_subdomains_census_test.go:201`: remains `nonrecord / sel:Put`; same ETag-conditional claim key, now with Revision (`internal/domains/namespace.go:349`, `:358`).
- **APPROVED — newNamespaceRevision**, `internal/domains/namespace.go:369`: `legacy / accepted-legacy` is appropriate. `+file:Read` is `crypto/rand.Read` into a fixed 16-byte buffer; no tenant-selected path or new root input.
- **APPROVED — internal/domains envelope and seal**, `internal/provision/testdata/plan14-root-reads-account-subdomains.tsv:36` and `internal/provision/testdata/plan14-root-reads-chain.tsv:180`. The envelope covers the reviewed changes; the card records base `b130b2d6…` → `bc306a42…`.

### Checks

- Checked the appended output at `.superpowers/sdd/2026-11-11-account-subdomains/final-fix-report.md:396`: named regression tests and write/root-read/group-name census guards report PASS. Their test bodies cover the amended behavior, subject to the synchronization finding above.
- Read-only source and supplied-diff inspection; no tests rerun and no git commands or mutations performed.

### Verdict

**Fix round: All findings addressed, no new Critical/Important breakage.** No original findings remain open; the Minor test synchronization issue is a non-blocking follow-up.

**READY**