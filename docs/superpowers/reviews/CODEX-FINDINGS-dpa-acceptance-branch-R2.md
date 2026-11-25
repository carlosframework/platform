- **R1 P1-1 — Resolved by source inspection:** legal-store calls now carry contexts; the settings helper was extracted without raising ratchet allowances. Gate execution remains unverified here.
- **R1 P1-2 — Resolved:** active-account and owner checks now share the acceptance transaction; deletion and reap cases have regression tests.
- **R1 P1-3 — Resolved:** baseline classification happens inside the publication transaction, after fetching; stale first-publication forms are refused.
- **R1 P2-4 — Resolved:** document ID determines “newest” consistently.
- **R1 P2-5 — Resolved:** the pane displays the bound processor, version link and escaped summary.
- **R1 P2-6 — Resolved:** unique violations use `errors.As` and SQLite’s extended constraint code.
- **R1 P2-7 — Resolved in implementation:** all three handlers use the shared sentence matching DPA-C98. Paul’s approval remains pending as the brief states.

No new P1, P2 or P3 findings in `57605869..9490007c`.

The acceptance transaction checks account state, ownership and reference existence before inserting at [legal_store.go:332](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/internal/console/legal_store.go:332). Publication classification and insertion share a transaction at [legal_store.go:172](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/internal/console/legal_store.go:172). Neither change weakens the existing route gates.

Moving `accountSettingsPage` is a fair extraction, not ratchet gaming: it moves a complete page-building concern used by both settings and DPA error rendering, with no allowance increase. An account-settings file would be a clearer home than [dpapane.go:417](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/internal/console/dpapane.go:417), but that is optional organization.

The hidden `mode` field correctly protects submitted first-publication forms at [oplegal.go:468](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/internal/console/oplegal.go:468). Missing or altered modes cannot recreate the baseline exemption because classification uses transactional database state. The documented fallback can reinterpret a mode-less terms/privacy baseline submission as a later, notice-required publication; it does not reopen the round-1 notice bypass.

Deferred-list triage:

| Item | Status and disposition |
|---|---|
| String-based unique-error matching | Fixed. |
| Ignored publication/letterhead errors in store tests | Previously fixed; retained. |
| Missing document/letterhead validation tests | Fixed; missing references and wrong document kind are covered. |
| Blurred fetch-error categories | Open; follow-up. |
| Nested accepted-ID check | Previously fixed. |
| Unicode format characters in agreement links | Previously fixed. |
| Malformed bidi-link test | Previously fixed. |
| Stale `agreementHref` comment | Previously fixed. |
| No way to remove a logo | Open; follow-up. |
| No cap inside shared pending-action stash | Open; these routes retain incoming-form caps. Follow-up. |
| Mixed quotes accepted by `svgFuncsOK` | Open at `oplegal.go:750`; retain the deferred single-quote-consumption fix. |
| Raw bidi rune literals | Fixed with Unicode escapes. |
| Concurrent acceptance refusal handler untested | Fixed with the deterministic hook test. |
| Dead record link | Previously fixed. |
| Rate-limit copy | Implementation fixed. Obtain the explicitly pending C98 approval before merge; its `approved` label does not establish approval. |
| U+2028/U+2029 in single-line fields | Open; follow-up. |
| Header hidden when printing other pages | Accepted intentional effect; no fix required. |
| Short-digest guard untested | Open; follow-up. |

The fix wave changes no route or parity declarations. Its claim-probe changes only supply contexts; assertions remain intact.

`git diff --check` and formatting checks passed. `make code-health` and targeted Go tests could not start because the read-only sandbox refused scratch-file creation. The fixer’s reported passes were therefore not independently reproduced. No files changed.

**READY**