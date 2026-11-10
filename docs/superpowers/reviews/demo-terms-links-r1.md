# Demo terms links: Opus review, round 1 of 3

Author: Codex (edge and integration), Sonnet (initial console footer), Haiku (alert pin).
Reviewer: Claude Opus, 2026-11-10. Local working-tree diff against origin/main
6c2c167afa9db90137bc405408523b50137f1596. No earlier rounds.
The review stops here because there are no P1 findings. P2 fixes do not reopen it;
P3 items below are follow-ups only. No production changes followed this review.
The local-only brief defers posting the census verdict on #280 to the coordinator.

No P1 findings. There are two P2s, both in docs and hygiene; nothing in the code needs reopening.

Tests I ran:
- Edge banner tests (`Demo|Banner` set): ok.
- Console footer, alert copy, claim CSP and claim page tests: ok.
- `cmd/console` `TestDemoClaimFooterEnv`: ok.
- `internal/provision` `Census|RootRead`: ok. It failed inside the sandbox because the Go cache was read-only for its subprocess, so I reran it with the sandbox off.
- `go vet` on the three changed packages and `gofmt -l`: clean.
- darwin and windows builds of the changed packages: ok.

## Findings

**P2-1: neither README nor any other doc mentions the new settings.** Fault family: operator configuration contract.
- The brief asked for the new variables to be documented next to `CARLOS_DEMO_CONSOLE_URL`. None of `CARLOS_DEMO_TERMS_URL` (edge and console) or `CARLOS_DEMO_ABUSE_ADDRESS` (console) appears outside code and tests.
- The existing edge setting is documented at `README.md:658`, and the console's `CARLOS_DEMO_*` table is at `README.md:632-642`.
- Correctly, nothing was added to `hostenv.Optional`: `CARLOS_DEMO_CONSOLE_URL` is a per-box host.env value too.
- **Fix:**
  - Add a sentence after `README.md:658`: set `CARLOS_DEMO_TERMS_URL` on demo edges, absolute HTTPS with no credentials; an invalid value is ignored with a log line; restart the edge after changing it.
  - Add two rows to the table at `README.md:632-642` for the console's `CARLOS_DEMO_TERMS_URL` and `CARLOS_DEMO_ABUSE_ADDRESS`: optional, independent, an invalid value hides only that item.
  - Use example.com values only.

**P2-2: committing with `git add -A .`, as the brief says, would pick up stray files.** Fault family: commit scope.
- `.demo-terms-work/` is untracked and not ignored. It holds about 30 PNG screenshots, `demo_alert_copy_mutant.go`, `escape.go` and logs.
- The sandbox also leaves zero-byte or device placeholders in the worktree (`.bashrc`, `.gitconfig`, `.gitmodules`, `.mcp.json`, `.idea`, `.vscode`, `.zprofile`, `.claude/{agents,settings.json,…}`), and they show up as untracked.
- **Fix:** move `.demo-terms-work/` out of the worktree. Stage the 17 modified files and 11 new files by path, then check `git diff --cached --stat` before committing.

**P3s (follow-up only)**
- `internal/edge/demo_copy.go:23`: `BANNER-UX-07` sits before `-06`. Reorder it.
- `banner.css:81` together with the leading space at `demo_banner.go:47`: the gap between the two links is a space plus `.75em`, and on a narrow screen a wrapped "Demo terms" starts indented. Use the space or the margin, not both.
- `cmd/console/main.go` `demoClaimFooterEnv` drops invalid values without a log line, while the edge logs once (`demo_banner.go:339`). A matching value-free log would help operators.
- `ValidDemoTermsURL` exists twice, in `internal/edge/demo_banner.go:329` and `internal/console/demo_claim_footer.go:33`. They are identical now but could drift apart; a shared helper would prevent that.

## The checks you asked for

1. **Edge terms URL: ok.**
   - Startup: `newEdge` calls `demoTermsURLFromEnv(os.Getenv)` (`edge.go:628`). That accepts only `validDemoTermsURL`: https scheme, a host, no userinfo, not opaque, no backslash, no whitespace or control characters. Otherwise it logs once, without the value, and the field stays empty (`demo_banner.go:329-341`).
   - Proxy: `demoProxy` passes `e.demoTermsURL` on (`demo_traffic.go:565`), and `transformDemoHTMLResponse` hands it to `demoBannerReader` and then `demoBannerMarkup`.
   - Markup: `demoBannerMarkup` checks the URL again and escapes it with `html.EscapeString` (`demo_banner.go:45-49`).
   - With the URL unset or invalid, the banner bytes equal the fixture `testdata/demo_banner_without_terms.html`.
   - The banner CSP is unchanged.
   - `serveDemoHTML` has no production caller.
   - The browser test checks both links fit inside the banner at 390 and 1280 px.
2. **Console footer: ok.**
   - The settings are read in `cmd/console/main.go` and checked again at render time in `demoClaimFooter()`.
   - The terms link and the abuse line are independent: either can show without the other.
   - The abuse address is a plain address. `AbuseURL` runs it through `url.PathEscape`, so `?` and `#` cannot open headers or a fragment, and a test checks the address round-trips.
   - `html/template` escapes everything; a test covers it.
   - The copy is exact: `Demo terms` and `Report abuse: ` followed by the mailto link.
   - The footer CSS renders only when the footer does (`demo_claim.html:145-147`), so its CSP hash is separate, and the header and the rendered page both read the same server configuration (`demo_claim_page.go:65-85`).
   - With no footer, the page bytes match the pre-footer digests for the template states, the error page, `GET /demo/claim` and `GET /demo/claim/kept`. I also checked by reading the template: with no footer the output is identical.
   - The page, error and kept paths all go through `renderDemoClaimPage`. No other template was touched.
   - `--rule` and `--muted` are existing tokens from `console_chrome.html`.
3. **Alert copy: ok.** Compared with `origin/main`, the only change to `demo_alert_copy.go` is the two-line comment. `TestDemoAlertCopyPinned` pins all nine strings verbatim.
4. **Tests: ok.**
   - The tests mean something: byte baselines, invalid-input tables, a proxy wiring test, mailto round-trips, CSP hash matching, and a layout check on the long-address case (64-character local part, 63-character label).
   - The only changes outside scope are the mechanical updates to `demoBannerMarkup` callers in tests.

## Census verdicts

**Units**

| Unit | Verdict | Evidence |
|---|---|---|
| `internal/edge/demo_assets/banner.css` `external` | **APPROVE** | One rule added (`banner.css:81`). No URL, `@import`, script or runtime read. The file is still compiled in and served under the reserved asset path. |
| `internal/edge/demo_banner.go` `transformDemoHTMLResponse` | **APPROVE** | The only change is the extra `termsURL` argument passed to `demoBannerReader` (`demo_banner.go:286`). The 512-byte sniff, the type, charset and encoding refusals, and the bounded-prefix streaming are unchanged. No new read. |
| `internal/edge/demo_traffic.go` `Edge.demoProxy` | **APPROVE** | It sets `termsURL: e.demoTermsURL` from the edge struct (`demo_traffic.go:565`). No new registry field or lookup. The transport choice and the forward/resident split are unchanged. |

**Envelopes**

- **`internal/edge`: APPROVE.** I read every changed function and what it calls:
  - `newEdge` reads one more variable from the root-owned process environment (`edge.go:628`).
  - `demoTermsURLFromEnv` and `validDemoTermsURL` are pure checks plus a value-free log.
  - `demoBannerMarkup`, `demoBannerReader`, `injectDemoBanner`, `serveDemoHTML`, the `demoBannerTransport` field and `RoundTrip` only thread a string through.
  - `demoUXCopy` gains one map entry.

  None of this opens, runs, queries or follows anything a tenant, app or agent can name. The URL comes only from operator configuration and goes into an `<a href>` in the banner as escaped text. No check is weakened: report-origin validation at `demo_banner.go:31` is untouched.
- **`internal/edge/demo_assets`: APPROVE.** Only `banner.css` changed, as described for its unit above.
- **Overlay and chain:** all three units keep their recorded `legacy`/`accepted-legacy` disposition, and the basis text is appended, not replaced. The seal goes from `eea13e9a…` to `c8e2c7ed…`, and the chain line is added to `plan14-root-reads-chain.tsv`. The `Census|RootRead` tests pass. `newEdge` has no census row, which is consistent with it having no read site.

READY AFTER FIXES

## Author disposition after round 1

- P2-1: pending copy approval for the prepared README paragraph. The branch is not ready to land until that documentation is applied.
- P2-2: task-owned screenshots, mutation source and scratch logs are removed before staging. The sandbox placeholders reported by the reviewer are absent from the actual worktree; none were deleted by pattern. Stage with the user-mandated `git add -A .` after cleanup.
- P3 items remain follow-ups; no second review round.
- The full requested console test selection reached Go’s default ten-minute timeout after 194 passes and one live-dev skip. Its last two tests passed in a separate invocation. The test-name inventory confirms all 197 matching tests are accounted for.
