# Static Markdown twins Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let any static site ship Markdown beside an HTML page and serve it at the same URL when the request prefers Markdown.

**Architecture:** Resolve the existing HTML file first, then select its regular-file Markdown sibling using Accept quality values. Keep the static serving path, file validators, compression and shared-response-cache bypass; no application server is added.

**Tech Stack:** Existing Go edge, `net/http`, filesystem static trees and Go tests; no new dependency.

**Spec:** Paul's fixed 2026-11-04 ruling in this task: general platform negotiation for `index.html`/`index.md` and `page.html`/`page.md`, with HTML otherwise. This supersedes the website-server approach and User-Agent selection in `docs/superpowers/specs/2026-11-02-agent-start-demo-design.md:297`. That design motivates the first consumer; the feature has no demo-specific paths or configuration.

## Global Constraints

- A twin must exist beside an already resolved HTML page. Never generate Markdown, manufacture a missing HTML route or select an unrelated file. Examples use `shop` and `example.com`.
- Markdown wins only when its effective quality is positive and strictly greater than HTML's. Ties, absent Accept and an unacceptable pair fall back to HTML; no new 406 or User-Agent rules.
- Always send `Vary: Accept` on both representations of a twin-bearing page, including HEAD, conditional and range responses. Preserve existing Vary values, including compression's `Accept-Encoding`. Pages without twins retain existing behaviour.
- Negotiated Markdown is exactly `text/markdown; charset=utf-8`, including when tag computation is busy or fails. HTML keeps its existing MIME behaviour. Explicit `.md` requests keep working through existing file serving; changing their MIME policy is outside this slice.
- No off-by-default switch is needed: without a shipped twin, representation selection does not change. Activation is the edge release; the first merge includes working negotiation and its docs. Plan 4 waits for this plan merged and released to the edges serving its website.
- Human-facing runtime strings: none expected. Task 2's `docs/site` prose requires Paul's copy review before writing; any new diagnostic found necessary joins that review. This session writes plans only, with no product code, commits, pushes or other agents.

## Review Focus

1. Specificity, explicit `q=0`, malformed quality values and repeated Accept fields must not select the wrong body: Task 1's `TestStaticMarkdownPreference`.
2. A missing/non-regular twin, rewrite or directory redirect must preserve the existing file and guard boundaries: Task 1's `TestStaticMarkdownResolution`.
3. Identical HTML/Markdown bytes and tag-budget exhaustion must still yield correct types and validators: Task 1's `TestStaticMarkdownValidators`.
4. Alternating Accept and Accept-Encoding, including HEAD/304/206, must not reuse the other representation: Task 2's `TestStaticMarkdownDelivery`.
5. Adding/removing a twin on release or rollback must not leave a shared cached body or stale version: Task 2's `TestStaticMarkdownRelease`.

---

## Evidence and file map

| Current code | Implementation boundary |
|---|---|
| `internal/edge/static.go:577`, `:599`, `:632`, `:668`, `:691`, `:702` | Resolve HTML and existing redirects first; select the sibling immediately before `serveFile`. Keep slash/index canonicalisation and `_redirects` precedence. |
| `internal/edge/static.go:647`, `:746`, `:789` | Preserve target hard-tier guards and open-file checks; the selected Markdown path is also a target to check. Archive extraction rejects links at `:553`. |
| `internal/edge/static.go:819`, `:874`, `:922`, `:969` | Tags cover bytes plus MIME type. Memoised/in-flight entries must distinguish a forced negotiated type from ordinary extension/sniff selection. |
| `internal/edge/edge.go:2536`, `:2570`, `:2601`; `internal/edge/compress.go:128`, `:196`, `:241` | Compression already supports text types and owns a private header map. Static routes bypass shared cache lookup and storage, including tunnel-served static routes; preserve this. |
| `internal/edge/headerwriter.go:67`; `internal/edge/static_headers_test.go:262`, `:292` | `_headers` applies at response commitment; test its coexistence with Vary and the existing static-cache bypass witnesses. |
| `docs/site/cli.md:363`, `:406`, `:450` | Add the Markdown-twin contract beside the static deployment/redirect/header documentation. |

## Task 1: Negotiate existing twins and preserve file validators

**Risk/review:** serving boundary, cache and root-binary source. Independent cross-family review and census approval required for the final diff; carry the budget below.

**Files:** Create `internal/edge/static_markdown.go`, `internal/edge/static_markdown_test.go`; modify `internal/edge/static.go:702`, `:746`, `:874`, `:922`, `:969` and affected calls in `internal/edge/static_cache_test.go`.

**Interfaces:**

- `prefersMarkdown(accept http.Header) bool`: combine all Accept field lines. Resolve quality independently for `text/markdown; charset=utf-8` and `text/html; charset=utf-8`, by most-specific matching media range, then matching media parameters; equally specific duplicates use the highest quality. No match means zero; absent Accept accepts both equally. Media types/parameter names are case-insensitive. Parse quoted parameters without splitting embedded commas; parameters before `q` must match the representation. Quality defaults to 1 and accepts only HTTP qvalue grammar (0–1, at most three decimal places); ignore malformed ranges, never interpret invalid/NaN/out-of-range quality as 1.
- `selectStaticRepresentation(fp string, fi os.FileInfo, accept http.Header) staticRepresentation`, with `staticRepresentation{path string, info os.FileInfo, contentType string, varies bool}`. Only a resolved regular `.html` file can have a twin; replace that suffix with `.md` and require a regular non-symlink sibling. `varies` is true whenever that twin exists, even for an HTML request. A selected twin sets `contentType` to the exact Markdown type; other selections leave it empty.
- Add `contentType string` after `fi` to `(*staticSite).serveFile`, `(*tagCache).tag` and `(*tagCache).hash`; empty preserves existing inference. Use `staticTagKey{path, contentType string}` for both tag memo and in-flight maps. Hash the actual forced type with the file bytes and set it before `ServeContent` even on the no-tag fallback. Keep existing tag limits, waits, cancellation and file-identity checks; update old callers with `""`.
- In `serveTree`, select after existing resolution/redirects, enforce the existing hard-tier guard on the selected target, add Accept to Vary when `varies`, and pass the selected path/info/type to `serveFile`. Missing twins fall back to HTML; errors opening a selected file retain existing refusal handling, never another page's bytes. Do not change URL, query, header-rule matching, rewrite status or default cache policy.

- [ ] **Step 1: Write failing tests.** `TestStaticMarkdownPreference` uses this assertion table; repeat cases through separate header lines, case variants and reordered ranges:

  ```text
  Accept                                                        prefersMarkdown
  (absent), */*, text/*, text/markdown,text/html                  false
  text/markdown                                                 true
  text/markdown;q=0.8,text/html;q=0.2                             true
  text/markdown;q=0.2,text/html;q=0.8                             false
  text/markdown;q=0,text/*;q=1                                   false
  text/html;q=0,text/*;q=0.5                                    true
  text/markdown;q=0,text/html;q=0                               false
  text/markdown;q=NaN,text/html                                 false
  text/markdown;q=1.001,text/html                               false
  text/markdown;charset=iso-8859-1,text/html                     false
  text/markdown;q=0.2,text/markdown;q=0.8,text/html;q=0.5          true
  ```

  `TestStaticMarkdownResolution` asserts exact HTML/Markdown bodies for `/shop/` and `/page.html`; absent or directory/symlink twins leave HTML, a lone `index.md` creates no index page, `/shop` and `/shop/index.html` keep their redirects/query, and rewritten HTML can negotiate without bypassing hard-tier refusals. Explicit `.md` still serves its file; an HTML-only tree stays unchanged. `TestStaticMarkdownValidators` asserts identical bytes with different types yield different ETags, a cross-variant validator returns 200, a matching one returns 304, and tag-budget failure still sends Markdown's exact type with no false tag.
- [ ] **Step 2: Observe failure.** Run `go test ./internal/edge -run '^TestStaticMarkdown' -count=1`; expect missing selectors/negotiated responses, not a skipped test set.
- [ ] **Step 3: Implement the interfaces.** Add the small selector, wire it into existing serving and type-aware tagging, and update affected callers. Preserve the existing file boundary and compression wrapper order.
- [ ] **Step 4: Verify.** Repeat the focused tests and `go test ./internal/edge -run 'Test(Static|Tag|ServesShippedTree|ChannelAdvance)' -count=1`; expect PASS.
- [ ] **Step 5: Commit during implementation.** Subject `feat: negotiate Markdown twins for static HTML pages`. Keep both tasks on one branch until Task 2's gate; this authoring session makes no commit.

## Task 2: Prove edge delivery, document and release

**Files:** Extend `internal/edge/static_markdown_test.go`; modify `docs/site/cli.md:406`. Generate the census overlay/card under the implementation branch's name using the repository census tooling.

**Interfaces:** Consume Task 1's selector through real `Edge.ServeHTTP`, using the existing shipped-tree/cache-enabled fixtures and gzip switch. Publish a platform release with the merged SHA and the serving-edge version recorded for consumers.

- [ ] **Step 1: Add regression tests.** `TestStaticMarkdownDelivery` alternates both representations and identity/gzip through a static route with `_headers` max-age and the shared cache enabled. Assert decoded bytes/type/ETag belong to the selected file, Vary always includes Accept (plus Accept-Encoding on compressed delivery), HEAD has no body, matching conditional requests return 304 with Vary, and ranges return 206 of the chosen bytes. Seed the shared cache with the wrong variant and assert it is ignored; neither response is stored there. `TestStaticMarkdownRelease` advances and rolls back a shipped tree while adding/removing/changing its twin; assert current bytes, type, ETag and `X-Carlos-Version`, including after a prior cacheable HTML response.
- [ ] **Step 2: Verify.** Run `go test ./internal/edge -run 'TestStatic(Markdown|Headers|WithMaxAge|Ignores)' -count=1`; expect PASS. These integration checks may pass immediately if Task 1 is complete; record the result without inventing a red phase.
- [ ] **Step 3: Update static-site docs, copy review required.** In `docs/site/cli.md`, document `shop/index.html` plus `shop/index.md`, `page.html` plus `page.md`, strict Accept preference with q-values, HTML ties/fallback, Vary, existing slash redirects and explicit `.md` access. Use `example.com`; describe no application-server or switch requirement. Submit this prose to Paul through copy review and apply approved text verbatim before writing it into the docs page.
- [ ] **Step 4: Run the implementation gate and review.** Run `make census-card`, write per-unit claims and `make census-propose NAME=<branch> CLAIMS=<file>`. Have an independent other-family reviewer decide every changed unit/envelope and the serving/cache diff; record the verdict on #280 with reviewer and tip. Then run `go build ./...`, `go vet ./...`, `go test ./... -count=1` and `gofmt -l .` once; require clean results and repository cross-build/CI gates. Do not run these product suites during plan authoring.
- [ ] **Step 5: Land and release during implementation.** Commit subject `test: verify and document static Markdown variants`; describe/push the reviewed branch to amadan, land as one squash only with green tip CI, and read main's run. Use the existing authorised platform release workflow; any new production infrastructure scope needs approval. Record the release and verify an existing authorised static site with a twin on each serving edge before a consumer calls this dependency satisfied. No website conversion or demo-specific feature ships here.

## Review budget and self-review

Independent review rounds: **zero in this document-only session**. Serving/cache/census checks share the repository review budget; use `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`, carry the history with the change, stop at the first round without P1, apply P2s without restarting, and record P3 follow-ups. A fourth round needs Paul's go; two consecutive rounds in one fault family trigger the repository stop-and-choose rule. Review newly changed security/root/storage behaviour and the census within that same budget.

Self-review: Task 1 covers selection, missing twins, headers and validators; Task 2 covers compression, shared-cache isolation, release changes and reviewed docs. All five Review Focus items have named tests. There are no product edits or executed product tests in this authoring session.
