Reviewed `f887860aa2826def6b1fcaf4178d3527d710655e`, round 1 of 3. Found one P1 and three P2s.

1. **P1 — The proposed CLI scan misses existing verb paths.**
   Builder call 4 specifies the top-level switch and first-argument switches, but dispatch already uses other forms:
   - `version target`, `releases retention` and `releases authorize` use `if` branches in [main.go](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/main.go:75).
   - `apps source pull` uses a rejecting condition in [apps_source.go](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/apps_source.go:26).
   - `instances import commit/abort` use a nested conditional in [instances_import.go](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/instances_import.go:116).
   - `config destinations add/set/remove/...` dispatch through a local `verb` variable in [config_cli.go](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/config_cli.go:79).
   - `__cgexec` and `__cgprobe` dispatch through constants in another package, before main’s switch: [shim.go](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/internal/cgroup/shim.go:39).

   A switch-only implementation either rejects legitimate inventory members or omits them from both enumeration and stock, allowing subsequent changes to escape. Specify recursive argument dispatch, conditional and constant handling, aliases, and valid bare-command forms. Unsupported dispatch shapes must fail explicitly; alternatively, commit to the dispatch-backed registry. Require fixtures covering these existing shapes and additions within each.

   **Fault family:** completeness of CLI enumeration.

2. **P2 — Enabling known route groups does not guard against new configuration gates.**
   [Builder call 3](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/docs/superpowers/specs/2026-11-09-parity-guard-design.md:96) relies on a test server with every optional group enabled. But `claimEntries` records only registrations that execute. For example, [registerDemoRoutes](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/internal/console/apidemo.go:269) returns before registering anything when its configuration is off.

   A new browser route behind a new, default-false flag can be absent from both the fixture and table while the guard passes. The existing [one-registrar test](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/internal/console/claim_routes_test.go:54) prevents direct mux registration but does not detect this omission.

   Require a code-derived completeness check against registration sites, or unconditional route declarations consumed by production registration. Test a newly gated route with the fixture flag unset. Reject empty discovery independently of table equality.

   **Fault family:** completeness of console enumeration.

3. **P2 — Exclusive route membership forces unrelated capabilities into one row.**
   [Builder call 1](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/docs/superpowers/specs/2026-11-09-parity-guard-design.md:83) permits each registered route in exactly one capability row. However, `GET /a/{sqid}/apps/{app}/settings/{section}` serves storage, email, feature flags and other separate capabilities: [registration](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/internal/console/server.go:2111), [section dispatch](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/internal/console/server.go:5207).

   Consequently, separate rows for `store status`, `email status`, `features list` and email credential management cannot all name their actual browser counterpart. Combining them produces a broad row with one status across independent capabilities—including the inventory’s partial credential support—and obscures progress.

   Separate route coverage from capability references: retain exact coverage and stale-reference checks, but allow explicitly shared routes across capability rows. Keep duplicate capability IDs and duplicate members within a row invalid.

   **Fault family:** capability granularity and faithful parity reporting.

4. **P2 — Status validation does not enforce the status definitions.**
   [The guard’s validation rules](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/docs/superpowers/specs/2026-11-09-parity-guard-design.md:31) check allowed status names and selected notes, while builder call 1 allows zero members on either side. They do not require `both` and `partial` to contain both sides.

   Removing a counterpart from code and its table member can therefore leave a one-sided `both` row passing every stated check. Empty rows could also inflate counts.

   Require nonempty capability rows, both sides for `both`/`partial`, exactly one side for `gap`, the appropriate side for `cli-only`/`console-only`, and the required explanation for `partial` and every reason-bearing classification. Add negative fixtures for these contradictions.

   **Fault family:** structural validity of parity classifications.

The census assumption is sound for tests, docs and an unlinked helper package. A production dispatch registry requires census approval. If that fallback replaces main’s switch, it also requires updating [the documentation scanner](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/internal/docsite/cliscan.go:36): [its existing test](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/internal/docsite/cli_test.go:14) fails when the switch disappears. Route identities must also preserve methodless registrations, which exist for operator endpoints.

No files changed, subagents used, or test suites run.

NOT READY