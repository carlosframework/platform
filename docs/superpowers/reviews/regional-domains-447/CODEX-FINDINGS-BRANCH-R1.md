Reviewed `91b222f3146b6e0dc3823f122d7eb0c6782b447e` against `origin/main`, whole-branch round 1 of 3. Rulings 1–9 and §10.5’s accepted residual were preserved. Census approval is excluded.

**P1: None found.** No new finding is in the covering-routes family.

1. **P2 — Both documented write examples are rejected by the CLI.**

   **Location and verified evidence:** [cli.md:1316](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/regional-domains-447/docs/site/cli.md:1316) places the hostname before `--set`, as does the following catch-all example. [domains_cli.go:494](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/regional-domains-447/domains_cli.go:494) uses Go’s flag parser, which stops at that hostname. The subsequent `NArg() > 1` check rejects the remaining arguments.

   **Failure scenario:** Copying either write example prints usage and exits before sending the PUT. Existing CLI tests put flags before the hostname and miss this mismatch.

   **Concrete fix:** Move the hostname after all flags in both examples and the corresponding design examples. Exercise the published argument order in a CLI test.

   **Fault family:** Documented CLI contract.

2. **P2 — Regional domains remain in “checking” indefinitely.**

   **Location and verified evidence:** [apidomains.go:1444](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/regional-domains-447/internal/console/apidomains.go:1444) and [appsettings.go:762](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/regional-domains-447/internal/console/appsettings.go:762) apply ordinary `claimState` to regional claims. Regional derivation deliberately creates no ordinary alias row ([aliases.go:434](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/regional-domains-447/internal/domains/aliases.go:434)). Heartbeat hostname readings come from routes and ordinary aliases, so the regional apex receives none. With no reading, [domainstate.go:109](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/regional-domains-447/internal/console/domainstate.go:109) returns `checking` and promises that checks should settle shortly.

   **Failure scenario:** A regional domain serves successfully and its placements GET reports ready, while the list, per-host GET, and settings page continue reporting transient checking forever.

   **Concrete fix:** Give regional claims an explicit state/detail directing readers to placements, shared by these surfaces. Preserve the existing request budget rather than adding placement reads per list row.

   **Fault family:** Regional lifecycle observability.

3. **P2 — Regional DNS advice drops the required wildcard delegation record.**

   **Location and verified evidence:** The regional branch at [apidomains.go:1451](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/regional-domains-447/internal/console/apidomains.go:1451) skips `domainRecords` entirely. That helper supplies both ordinary traffic records and the independent, required ACME delegation CNAME ([domainstate.go:226](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/regional-domains-447/internal/console/domainstate.go:226)). The later delegation check can report `missing`, but no corrective record accompanies it.

   **Failure scenario:** A regional wildcard’s delegation disappears. The domain read reports missing delegation and directs the member to placements, whose response contains addresses but no delegation record. The normal structured repair instruction has been lost.

   **Concrete fix:** Continue omitting ordinary traffic A/CNAME records for regional claims, but retain the required `_acme-challenge` CNAME. Cover a regional wildcard with missing delegation; the current no-records test covers only a claim without wildcard.

   **Fault family:** DNS repair information completeness.

4. **P3 — The floor comment describes the opposite old-reader behaviour.**

   **Location and verified evidence:** [layoutintent.go:249](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/regional-domains-447/internal/release/layoutintent.go:249) says a below-floor box serves the regional claim as an ordinary alias. Schema 2 specifically prevents that; `TestTodaysReaderRuleSkipsSchema2` pins the exclusion.

   **Failure scenario:** A maintainer diagnosing rollback receives an incorrect explanation of the floor’s purpose.

   **Concrete fix:** Explain that old readers skip schema-2 claims and that the barrier requires capable boxes before creation.

   **Fault family:** Floor documentation accuracy.

Of the ledger’s deferred minors, perpetual checking and the missing delegation record require correction before merge. The remaining listed minors can stay as follow-ups.

Source review covered admission, derivation, edge dispatch, readiness, CLI handling, remote registry transactions, certificate retention, rollback gates, request accounting, and the provider boundary. Changed Go files pass `gofmt` checking. The targeted release test could not start because the read-only sandbox blocked Go’s build directory; runtime and cross-compile results were not independently verified. No files changed, no subagents ran, no full suites ran, and `GOCACHE` remained unset.

With no P1, this review stops. Apply the P2 fixes without another round, retaining the required census and security checks.

READY AFTER FIXES