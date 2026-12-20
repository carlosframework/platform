# Findings — round 1 of 3

Reviewed tip `44c1d96c4ec71c668388d39b804a3b6915d2f7d7` against `origin/main` at `7322b243cebb68eb08f6741f9361a8c23ae5a00b`, using `git diff origin/main..HEAD`.

## P1

None found. The macOS test compilation limitation below is also present on main, not introduced by this branch.

## P2

### P2-1 — Caching: the new fallback does not guarantee no-cache for the devbox caller

- **Problem:** `serveNotFound` relies on `staticSite.ServeHTTP` having set `Cache-Control: no-cache`, but that is not the only production entry into `serveTree`. The local static handler calls it directly. Consequently the newly introduced automatic HTML/Markdown 404 response has no cache policy on that path, contrary to the new feature's contract.
- **Evidence:** `internal/edge/static.go:242-243` sets the header in `staticSite.ServeHTTP`; `internal/edge/localstatic.go:64-74` instead calls `l.site.serveTree` directly without setting it. This handler is selected by `internal/edge/edge.go:1096-1101`. The new fallback at `internal/edge/static.go:889-909` does not set the header, and the non-200 sender at `internal/edge/static.go:970-996` copies only the four page-policy headers. The promised policy is explicit at `docs/site/cli.md:617-618` and `docs/superpowers/specs/2026-10-29-static-headers-design.md:242-247`.
- **Failure scenario:** A devbox static snapshot contains root `404.html`; GET or HEAD of a missing path now receives that page with status 404 but without `Cache-Control: no-cache`. A browser or intermediary may retain the negative response instead of checking again after the snapshot gains that path. The edge's own shared LRU remains excluded.
- **Concrete fix:** Set `Cache-Control: no-cache` in the new fallback after the guard permits serving the page and before calling `serveFile`, so the new response does not depend on which caller reached it. Add a focused test through an edge configured with `WithLocalStatic`, covering GET and HEAD and a matching `_headers` cache rule. Re-pin/check the affected census unit and envelope for that fix within this round.
- **Fault family / invariant:** Automatic not-found responses require revalidation on every static serving entry point; handler-local assumptions must not leave the devbox entry outside that policy. The missing default on older devbox responses predates this branch; this finding concerns the newly added fallback and its stated guarantee.

## P3

### P3-1 — Review evidence: the updated redirect test does not traverse Edge.ServeHTTP

- **Problem:** Brief item 7 claims that the new tests and both updated tests exercise the real edge. The updated redirect test does not.
- **Evidence:** `docs/superpowers/reviews/static-404-page-2050/ASTRA-BRIEF-R1.md:56-57`; `TestStaticRedirects` calls `redirectFixture` at `internal/edge/redirects_test.go:195-196`, and that fixture puts `newStaticHandler` directly behind `httptest.NewServer` at `internal/edge/redirects_test.go:146-148`. The changed missing-rewrite assertion is at `internal/edge/redirects_test.go:239-241`.
- **Failure scenario:** This assertion verifies the new missing-rewrite body and status at the static handler, but cannot establish their interaction with the edge's guard, shared-cache gate, or compression wrappers. Treating it as an integrated witness overstates the evidence. The new general fallback tests and the updated header test do use the real edge.
- **Concrete fix:** Correct the brief's coverage statement. As a follow-up, add the missing-rewrite case to the existing `staticHeadersEdge` fixture if integrated coverage is intended.
- **Fault family / invariant:** Review claims must accurately identify the execution path exercised by their tests. This is a coverage-description correction, not an observed serving failure, and does not reopen review.

## Checks and limitations

- Read the named AGENTS.md sections: stopping rules (`64-126`), census (`472-579`), and header-owning ResponseWriter wrappers (`649-660`); the census proposal and overlay; the changed source, tests and documentation; and discussion #2050 through the read-only Amadan CLI. Checked the commit messages against these. The separate remote branch description could not be retrieved: the CLI exposes a description setter but no reader, the branch has no handoff, and web access to the repository failed. No claim is made to have verified that separate description.
- `go test ./internal/edge/ -run 'Static|NotFound|Redirect|Headers'` failed at package compilation on macOS: undefined `readerConn` in `link_e2e_test.go:208`, `link_sim_test.go:339`, `tunnel_register_race_test.go:109`, `tunnel_upgrade_test.go:251`, and `upgrades_test.go:460`. Its definition is in Linux-only `tunnel_ws_e2e_test.go`; the Linux build tag and an affected reference were checked on `origin/main`. No tests executed.
- `GOOS=linux go vet ./internal/edge/` passed. `git diff --check origin/main..HEAD` passed. GOCACHE was not changed; no full suite ran.
- For release-store static serving, status 404 is passed explicitly (`static.go:909`) and written by the non-200 branch (`970-996`), which never calls ServeContent or creates validators. Conditional/range requests cannot turn this fallback into 200, 206 or 304. Only `pagePolicyHeaders` are copied (`headers.go:82-87`); a `_headers` Cache-Control cannot replace its default. Static routes are excluded from shared-cache lookup and store by `edge.go:3276-3290,3337-3343`. Direct `/404.html` remains an ordinary successful file; explicit successful rewrites are likewise outside the automatic fallback.
- The dot-dot refusal still runs first (`static.go:728-734`). Missing files and indexless folders reach the fallback before either canonical redirect (`815-851`). Probe/burst refusals return before fallback (`770-817`); the selected HTML/Markdown target is checked against the hard tier (`896-904`), matching the existing selected-file check (`853-864`). Binary routes do not select this handler (`fleetforward.go:253-260`, `edge.go:1546-1547`). Devbox static routes also reach it, as P2-1 records.
- **The missing-rewrite behavior is correct:** rules resolve once, a missing destination remains a 404, and the site's root error page supplies its body (`static.go:783-817`). It neither retries rules nor turns a failed 200 rewrite into success. An existing explicit 404 rewrite still serves its chosen file.
- Read all new tests (`static_notfound_test.go:20-215`) and both updated tests (`static_headers_test.go:396-454`, `redirects_test.go:195-277`). The new tests and header test use `staticHeadersEdge`/`staticDo` (`static_headers_golden_test.go:46-104`); the guard test uses the real edge via `static_guard_test.go:22-62`. These cover the stated core behavior, subject to the execution limitation and P3-1 above.

## Census verdict — tip 44c1d96c4ec71c668388d39b804a3b6915d2f7d7

### Unit: internal/edge/static.go — staticSite.serveTree — APPROVE

Read `internal/edge/static.go:728-872`, including both unchanged Stat sites (`752,756`), guard/rule ordering (`770-814`), and the sole executable change (`815-817`). Read the callees in `redirects.go:370-475`, `headers.go:225-244`, `static_markdown.go:19-156`, and `guard.go:213-280`. The body still has two direct read sites; its new call delegates the additional fixed-name read to the separately inventoried unit. The rooted lookup, traversal refusal, rule processing and guard checks remain intact. The accepted-legacy disposition remains appropriate; this change adds no root authority.

### Unit: internal/edge/static.go — staticSite.serveNotFound — APPROVE

Read `internal/edge/static.go:874-910`, `static_markdown.go:19-34`, and `static.go:952-996`. Its one new direct read is `os.Lstat` at line 891 of `filepath.Join(tree.dir, "404.html")`; the request cannot choose that filename. Only a regular file qualifies. Markdown selection uses the existing sibling Lstat, and opening is the existing `serveFile` Open at line 953. Read extraction confinement/type handling at `static.go:597-645` and the selected-target guard at `static.go:897-904`. The deployed agent identity is `/opt/carlos/carlos agent` under `User=carlos` (`internal/host/units/carlos-edge.service:41,70-76`). Also read the existing local-static caller (`localstatic.go:49-93`): its spool path is another existing static tree input, not a new root execution path. The new accepted-legacy `+file:Lstat` disposition is appropriate. P2-1 is a response-cache-policy correction, not a census trust-boundary rejection.

### Envelope: internal/edge — APPROVE

Read both changed production function bodies above and their serving/routing/header/guard dependencies, including `edge.go:1096-1115,1546-1547,1600-1619,3180-3196,3276-3343`, `fleetforward.go:240-262`, `localstatic.go:49-93`, `headers.go:78-87,225-244`, `guard.go:213-307`, and `compress.go:187-289`. Read every added/modified test function and their fixtures as cited above. The only production behavior change is the fallback; no writer wrapper, root service, extraction policy, redirect authority, or production storage writer changes. The overlay inventories the changed body and new Lstat unit and re-pins this package (`internal/provision/testdata/plan14-root-reads-static-404-page.tsv:4-8`). No newly reachable root read/run/query/follow operation or weakened root check was found. This approves the envelope at the reviewed tip; the P2 fix still requires the ordinary census check/re-pin within the existing review budget.

READY AFTER FIXES
