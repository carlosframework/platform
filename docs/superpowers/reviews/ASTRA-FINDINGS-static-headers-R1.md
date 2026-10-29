1. **P1 — Section 4.3: a 412 retains `immutable`.**

   The design [sets headers before `ServeContent`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/docs/superpowers/specs/2026-10-29-static-headers-design.md:185) and relies on its error handling. However, Go 1.26.10’s [`checkPreconditions`](/home/paulca/.local/go-dist/src/net/http/fs.go:652) writes 412 directly, without clearing headers.

   **Failure scenario:** request an existing `/1.0.0/fiesta.css` with `If-Match: "not-the-current-tag"`. The proposed implementation returns 412 with `Cache-Control: public, max-age=31536000, immutable`, despite serving no file bytes. This meets the brief’s explicit P1 criterion. Separately, [`serveError`](/home/paulca/.local/go-dist/src/net/http/fs.go:193) removes Cache-Control on a 416 but retains the four allowed cross-origin headers, contradicting the stated response scope.

   **Fix:** apply `_headers` overrides when the final status is known, only for 200, 206 and 304 from the successful-file branch. Preserve existing error behavior and the no-`_headers` behavior. Add production-wired tests for failing `If-Match`, unsatisfiable ranges, successful ranges, 304 and HEAD.

   **Fault family:** response-status isolation — file caching policy must not label an error response immutable.

2. **P2 — Section 4.4: the blanket “no static response is stored today” claim is incorrect.**

   [`Reload`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/internal/edge/edge.go:805) selects tunnel and fleet proxies before checking `Kind == "static"`; socket and address proxies also precede the [static handler](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/internal/edge/edge.go:891). Those responses never receive `staticSite.ServeHTTP`’s default `no-cache`. The current [cache eligibility check](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/internal/edge/edge.go:2072) admits these routes, and [`maybeStore`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/internal/edge/edge.go:2184) can store their responses.

   **Failure scenario:** a ready static-kind route with a tunnel backend returns a cacheable 200 with `max-age=300`. Today subsequent requests can hit the shared cache; the proposed exclusion makes every request reach the backend, even without `_headers`.

   **Fix:** retain the approved static-kind exclusion, but qualify the no-op claim to responses produced by the local static-tree handler. Document the broader cache exclusion for proxied static-kind routes and test both lookup and storage bypass on that path.

   **Fault family:** compatibility accounting — route kind does not establish which handler produced the response.

Reviewed the requested commit against the cited code and installed Go source. No files changed; no test suites run.

**NOT READY**