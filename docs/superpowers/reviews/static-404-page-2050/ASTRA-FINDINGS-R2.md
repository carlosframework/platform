Round-1 P2-1 — resolved: `serveNotFound` now sets `Cache-Control: no-cache` after the guard permits the page and before `serveFile` (`internal/edge/static.go:902-914`), covering the devbox caller too. Round 1 had no P1 findings.

# Findings — round 2 (census check of the round-1 fix)

Reviewed tip `b05a5e8dc0915a54c58ce71fa790304674541c38`, diff `44c1d96c4ec71c668388d39b804a3b6915d2f7d7..static-404-page`. This review is limited to that fix and its census changes; round 1's approved behavior is not reopened.

## P1

None found.

## P2

None outstanding or newly found.

The automatic HTML and Markdown fallback both pass the header write at `internal/edge/static.go:910`. Its non-200 sender copies only `pagePolicyHeaders` before committing the response (`static.go:975-1001`); that list excludes Cache-Control (`internal/edge/headers.go:78-87`). A matching immutable `_headers` rule therefore cannot replace the fallback's no-cache. The local handler reaches this same code through `serveTree` (`internal/edge/localstatic.go:64-74`), selected by `internal/edge/edge.go:1096-1101`. The earlier returns for an absent/nonregular page or a guard refusal do not send the site's fallback page (`static.go:890-904`); their pre-existing behavior is outside this fix. The policy matches `docs/superpowers/specs/2026-10-29-static-headers-design.md:234-247` and discussion #2050.

`TestStaticNotFoundPageLocalStatic` constructs a static route, applies `WithLocalStatic`, reloads the edge, and serves the edge itself (`internal/edge/static_notfound_test.go:225-247`). Its successful GET verifies that the fixture's immutable rule is active, and its GET/HEAD missing-path cases check status, body, no-cache and absent ETag (`249-267`). The HTTP helper sets the correct host and sends real requests (`internal/edge/static_headers_golden_test.go:85-104`); the header assertion examines all Cache-Control values (`internal/edge/static_headers_test.go:58-65`). Static inspection supports the claimed regression witness: removing the new header write leaves this local fallback without no-cache. I did not repeat the author's mutation experiment.

## P3

None newly found. Round-1 P3-1 is resolved: the coverage statement now distinguishes the static-handler redirect test from tests through the edge (`docs/superpowers/reviews/static-404-page-2050/ASTRA-BRIEF-R1.md:56-61`). The missing-rewrite case is present in `TestStaticNotFoundPage` (`internal/edge/static_notfound_test.go:30,35,52-73`), whose fixture serves `Edge.ServeHTTP` (`internal/edge/static_headers_golden_test.go:46-72`).

Read every use of `notFoundTree()` (`internal/edge/static_notfound_test.go:23-219`). The added rule names only `/missing-rewrite`, targeting an absent file; the other requested paths do not match it. The rule does not name `/wp-login.php`, change slash handling for `/docs`, or expose `/_redirects`, which remains excluded by `internal/edge/static.go:758-760`. The existing cache, Markdown and guard assertions retain their expectations. Rule resolution and exact-name handling were checked at `internal/edge/redirects.go:370-475`.

## Checks and limitations

- Read AGENTS.md's stopping rules (`64-126`) and census instructions (`472-579`), the round-1 findings, both briefs, the proposal card and overlay, the relevant spec sections, and discussion #2050 using the read-only Amadan CLI.
- `GOOS=linux go vet ./internal/edge/` passed with GOCACHE left at its default. `git diff --check 44c1d96c4ec71c668388d39b804a3b6915d2f7d7..HEAD` passed.
- No tests were executed: per the supplied macOS/main limitation, this check used Linux-targeted vet and static review. No full suite or census test ran; no claim is made to have independently recomputed the census seal.
- The worktree remained clean. No repository files were edited and nothing was committed, pushed or posted; this requested findings file is the only output artifact.

## Census verdicts — tip b05a5e8dc0915a54c58ce71fa790304674541c38

### Unit: internal/edge/static.go — staticSite.serveNotFound — APPROVE

Read `internal/edge/static.go:879-915,947-1007`, `internal/edge/static_markdown.go:19-34`, and `internal/edge/localstatic.go:49-94`. The fix adds only the literal response-header write at `static.go:910` and explanatory comments. The fixed-name Lstat, regular-file check, representation selection, guard decision and existing file-open path are unchanged. No read is added, no root authority is expanded, and no check is weakened. The updated accepted-legacy basis and frozen unit in `internal/provision/testdata/plan14-root-reads-static-404-page.tsv:5,7` accurately describe the change.

### Unit: internal/edge/static.go — staticSite.serveTree — APPROVE

Read `internal/edge/static.go:728-872` and verified its function text is byte-for-byte unchanged since `44c1d96c4ec71c668388d39b804a3b6915d2f7d7`. Both Stat sites (`752,756`), guard/rule ordering and fallback call (`815-817`) remain as approved in round 1. The unchanged accepted-legacy rows at `internal/provision/testdata/plan14-root-reads-static-404-page.tsv:4,6` remain appropriate.

### Envelope: internal/edge — APPROVE

Read the complete incremental package diff: `serveNotFound` is the only changed production function; `notFoundTree`, `TestStaticNotFoundPage` and `TestStaticNotFoundPageLocalStatic` are the changed test functions (`internal/edge/static_notfound_test.go:23-129,225-268`). Read their shared-fixture consumers (`133-219`), HTTP fixture/helpers (`internal/edge/static_headers_golden_test.go:46-104`), local-tree helpers (`internal/edge/localstatic_test.go:15-44`), and guard fixture (`internal/edge/static_guard_test.go:22-62`). Serving dependencies are cited above; also checked static cache exclusion and final dispatch (`internal/edge/edge.go:3276-3290,3337-3343`) and header propagation through compression (`internal/edge/compress.go:187-289`). The header write introduces no new root read/run/query/follow operation, production storage behavior, or weakened check. The re-pinned envelope at `internal/provision/testdata/plan14-root-reads-static-404-page.tsv:8` is approved at this tip.

The proposal card's seal (`docs/superpowers/notes/census-proposal-static-404-page.md:21`) and chain entry (`internal/provision/testdata/plan14-root-reads-chain.tsv:433`) both name `1b6b782c18d71fce1f41beb056bfcba0b2900d5bda054ba5ded487d31be03221`. These verdicts are ready for recording on #280; this review posted nothing.

READY
