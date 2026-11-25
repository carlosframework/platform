Reviewed `edaed836..b65435b8` with the brief’s exclusions. No files changed. Targeted Go tests could not start in the read-only sandbox; findings below distinguish source inspection from the in-memory SQL checks.

1. **P1 — CI: the code-health gate rejects this diff.**  
   [legal_store.go:73](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/internal/console/legal_store.go:73) introduces 12 context-free database calls without allowances. The scanner explicitly counts these interface methods. `server.go` also grows beyond its existing 4,223-line allowance. CI’s `60-code-health` therefore fails independently of the console tests.  
   **Fix:** pass contexts through the new store methods, use the context-aware SQL operations, and move a coherent concern out of `server.go`. Run `make code-health`.  
   **Fault family:** the code-health ratchet must not increase.

2. **P1 — Deletion: an in-flight acceptance can become live after account deletion.**  
   The owner check happens at [dpapane.go:307](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/internal/console/dpapane.go:307), but [legal_store.go:265](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/internal/console/legal_store.go:265) inserts without checking whether the account still exists and is active. If `DeleteAccount` or `ReapAccount` commits between those operations, its `endDPA` update finds no acceptance; the resumed request then creates one with `ended_at = NULL`. I reproduced that result using the branch’s schema and insert in an in-memory SQLite database.  
   **Fix:** check active-account status and current ownership in the same transaction as acceptance insertion. Add an interleaving test against both deletion paths.  
   **Fault family:** deleting an account must terminate—and prevent recreation of—its live acceptance.

3. **P1 — Publishing: concurrent first publications bypass notice requirements.**  
   [oplegal.go:390](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/internal/console/oplegal.go:390) reads existing documents before fetching. Lines 404–410 classify the document as the first version, while insertion occurs at line 458 without rechecking. Two different versions can both observe an empty table and both become immediately effective, with `NeedsNotice = false`. An owner can accept the first completed publication while the second fetch remains pending; the second then applies automatically without notice or explicit acceptance.  
   **Fix:** fetch first, then determine baseline status and validate effective dates inside the publication transaction. Refuse a stale baseline submission. Test two overlapping first publications with an intervening acceptance.  
   **Fault family:** only the first publication receives the baseline notice exemption.

4. **P2 — Version selection: “newest” uses two incompatible orders.**  
   [legal_store.go:196](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/internal/console/legal_store.go:196) selects by publication timestamp, then ID; [dpainforce.go:38](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/internal/console/dpainforce.go:38) compares IDs alone. Publication timestamps are assigned before the network fetch. When requests finish out of order, the form can offer one document while the in-force calculation treats another as newer. The in-memory SQL check confirmed the ordering disagreement.  
   **Fix:** define one publication order and use it consistently for offering, accepting, applicability and pending versions. Add an out-of-order completion test.  
   **Fault family:** every consumer must agree on document chronology.

5. **P2 — Acceptance pane: required agreement context is missing.**  
   [account_settings.html:227](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/internal/console/templates/account_settings.html:227) renders the stored fragment and customer form, but the letterhead appears only as a hidden ID. The processor’s identity is never shown. The form also omits the document URL and summary, including when accepting a version during its notice period. An owner therefore cannot review the processor details being bound to their acceptance, as §3.3 requires.  
   **Fix:** display escaped processor details from the bound letterhead, the stable document link and the version summary alongside the unchanged agreement fragment. Test these values in the rendered pane.  
   **Fault family:** the acceptance must identify the agreement and parties shown to the signer.

6. **P2 — Error handling: unique violations are classified by message text.**  
   [legal_store.go:122](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/internal/console/legal_store.go:122) uses `strings.Contains(err.Error(), ...)`, contrary to the repository’s explicit rule. A changed or wrapped diagnostic can turn duplicate acceptance/publication into a 500 instead of the intended response.  
   **Fix:** use `errors.As` with `*sqlite.Error` and its extended constraint code, following `pendingMintConstraint` in `platform_store.go`.  
   **Fault family:** database error classification must use typed errors.

7. **P2 — Copy: the deferred rate-limit message remains outside the approved deck.**  
   [dpapane.go:312](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/internal/console/dpapane.go:312) and [oplegal.go:311](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-and-retention/internal/console/oplegal.go:311) emit “too many requests. Wait a minute and try again”, which has no deck row. Users encounter it when throttled; the copy gate does not cover it.  
   **Fix:** use an approved shared message or add and review the missing deck entry, with a throttled-response assertion.  
   **Fault family:** shipped user-facing strings must have approved copy coverage.

No new P3 findings.

Deferred-list triage:

| Deferred item | Status and disposition |
|---|---|
| String-based unique-error matching | Still open; fix before merge—finding 6. |
| Ignored publication/letterhead errors in store tests | Fixed; the calls and shared helper check errors. |
| Missing document/letterhead foreign-key test | Still open. `Open` does not enable foreign keys. Add coverage when tightening acceptance validation; do not assume the declarations enforce references. |
| Blurred fetch-error categories | Still open; follow-up. |
| Awkward nested accepted-ID check | Fixed. |
| Unicode format characters accepted in `href` | Fixed; explicitly refused. |
| Bidi test passing because of malformed closing tag | Fixed; the test has a complete closing tag and checks the link error. |
| Stale `agreementHref` comment | Fixed. |
| No way to remove a logo | Still open; follow-up. |
| No cap inside the shared pending-action stash | Still open, but these routes cap incoming forms; follow-up. |
| Mixed quotes accepted by `svgFuncsOK` | Still open at line 722. Follow-up: consume at most one opening quote before requiring `#`. |
| Raw bidi rune literals | Still open at `dpapane.go:259`; recommend replacing them with escapes before merge. No review round needed. |
| Concurrent `ErrDPAAlreadyInForce` handler path untested | Still open; include a concurrent-owner test with the acceptance transaction fix. |
| Dead record link pending Task 6 | Fixed. |
| Undecked rate-limit message | Still open; fix before merge—finding 7. |
| U+2028/U+2029 in single-line fields | Still open; follow-up. |
| Header hidden when printing other console pages | Still present; intentional broader effect, no additional fix required. |
| Short-digest guard untested | Still open; follow-up. |

The route, parity and claim-census changes inspected are additive. The record page correctly reads the acceptance’s own document and letterhead IDs. Formatting checks passed. The Go tests and CI gate were not executed successfully here.

**NOT READY**