# Console perf, plan 1: measure every screen Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Time every console request against a 150 ms first-byte budget, say where the time went in `Server-Timing`, show per-route p50/p95 on `/fleet/metrics`, and add a CI walk of every HTML screen that injects S3 and app-host latency and counts remote calls, with today's slow screens recorded as `over:` so CI stays green.

**Architecture:** A new `internal/perf` package copies the design of Rastrillo's `perf` (no import): a ResponseWriter wrapper that stamps first byte, writes `Server-Timing`, keeps a 2,048-sample ring and throttles over-budget warnings. `console.NewServer` wraps its own mux with it, so every test built on `NewServer` and the production binary share one handler chain. Spans are opened at the seams: the S3 client's HTTP doer (`cmd/console`), the instance fetcher (`instances.go`), the console-DB reads in the shared page gates, the registry read in `Assemble`, and template execution in `render`. The CI walk (`internal/console/perfwalk_test.go`) derives its screen list from `registerRoute`'s own inventory and reads exceptions from `internal/console/testdata/perf-budgets.txt`.

**Tech Stack:** Go 1.26, `net/http` ServeMux patterns, `log/slog`, `net/http/httptrace`, aws-sdk-go-v2 `service/s3` (`Options.HTTPClient`), SQLite console store, `release.DirStore` in tests.

**Spec:** `docs/superpowers/specs/2026-10-25-console-ux-perf-design.md`, Part 2, §2.1 to §2.3 and §2.5 steps 1 and 2. Read Part 2 whole before starting; plan 2 (`2026-10-25-console-perf-2-fixes.md`) implements §2.4 and depends on the names this plan defines. Where this plan and the spec disagree, the spec wins and the plan is the bug. Model reading: Rastrillo's `docs/site/reference/perf.md` and `perftest.md` (in `/home/paulca/amadan.net/rastrillo/rastrillo-scaffold-shapes`) and its source `rastrillo/perf/perf.go` and `perf/perftest/screens.go` (in `/home/paulca/amadan.net/rastrillo/rastrillo`). Copy the design; never import rastrillo.

**Branch:** `console-perf-1`, cut from amadan `main` after the spec branch `console-ux-perf` has landed. Part 1 of the spec (navigation and layout) is a separate plan built in parallel; it moves Placement into Settings and turns `/deployments` into a 303 to `/releases`. Nothing here depends on those templates' layout. The walk's expected statuses are whatever `main` answers when Task 10 is written; a branch that later changes a screen's status (the nav plan's 303s for `/deployments`, `GET /pipeline` and `/settings/advanced`) updates `perfTargets` in the same branch, because the walk fails otherwise. That is the gate working, not a merge chore. Part 3 (operator `/fleet*` pages on the Rastrillo design system, in design) rewrites `metrics.html`; Task 7 keeps the Console speed table one self-contained section so it moves across intact.

## Global Constraints

Every task's requirements include this section.

- **Targeted local tests; CI runs the full suite.** Run only the touched packages' tests, with `-run`: `go test ./internal/perf/ -count=1`, `go test ./internal/console/ -run 'TestName' -count=1`. Never `make test`, never a whole `internal/console` or root package run. `go build ./...`, `go vet ./...` and `gofmt -l .` stay clean. Prefix go commands with `GOFLAGS=-buildvcs=false` if the sandbox refuses VCS stamping.
- **Cross-compiles stay green:** `GOOS=darwin GOARCH=arm64 go build ./...` and `GOOS=windows GOARCH=amd64 go build ./...` before every push. Nothing here needs a Linux-only syscall.
- **Go cache:** leave `GOCACHE`, `GOMODCACHE` and `GOTMPDIR` at their defaults (`~/.cache/go-build`). Do not point them at `/tmp` or at a per-task directory, whatever AGENTS.md's sandbox note says. Run go with the sandbox off if the default cache is read-only.
- **Production wiring, not stand-ins.** Every console test here builds the server with `NewServer` through the existing fixture (`newConsoleFixture*`, `internal/console/server_test.go:43-107`), the same constructor `cmd/console` calls (`cmd/console/main.go:520`). The only substitutes are at the seams the spec names for injection: the object store's far end (a real `release.S3Store` talking to an in-process S3 fake, Task 9) and `Config.AppClient`. A pure unit test in `internal/perf` says "not acceptance" in its doc comment.
- **S3 requests cost money.** Nothing in this plan adds an S3 request to any request path, timer or poll. Measuring adds zero requests.
- **The budget, verbatim.** A GET or HEAD to a console screen sends its first byte within 150 ms. POST, PUT, DELETE have no budget. A stream or download is judged on when it started answering. No cold-start budget. Groups are route patterns, never paths. Over-budget warnings: at most once a minute per route and 120 a minute overall. Ring: the last 2,048 requests. Skip: `/healthz` (the console serves no static assets: templates are embedded, `internal/console/server.go:64`, and CSS is inline).
- **The CI walk, verbatim.** Ten requests per screen, the first two discarded; the median within 150 ms and no single one over 450 ms. Before them, one cold request per screen within 150 ms (Task 10). Latency: 25 ms per S3 call, 40 ms per HTTP call to a box or app host. Default allowance: zero remote calls on a warm-cache GET. Fails on timing only when `CI` (or `AMADAN_CI`) is set; locally it prints. Whole test well under 10 s.
- **Copy goes through a Luna pass before it is written into a template.** Every user-facing string is a row in `docs/superpowers/plans/2026-10-25-console-perf-copy.md` (Task 1), reviewed by Luna (`codex exec -m gpt-5.6-luna`, delegated by Paul for plan copy) before any template carries it. House voice: no em dashes (a full stop and a new sentence, continuing in lower case); human text only (log lines, diagnostics, route patterns and JSON keys are not copy). No tenant names anywhere: code, tests, fixtures and copy use neutral names (`shop`, `example.com`; the existing fixture app `kass` and account `ops` may be reused).
- **Console security gate order is unchanged:** session, then CSRF, then owner (byte-identical 404), then `requireFreshAuth`. The perf middleware sits outside the mux and reads nothing from the request but its pattern, method and timing.
- **A ResponseWriter wrapper that edits headers needs care** (AGENTS.md, "Rules this repo has paid for"). The perf wrapper adds exactly one header, `Server-Timing`, once, at commit, before the real `WriteHeader`. It keeps `Flush`, `Hijack` and `Unwrap` working.
- **Commit per task.** Every commit message ends with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- **Amadan tasks.** One amadan task per plan task on the branch, advanced as each closes.
- **Test weights.** A new top-level test in `internal/console` taking a second or more gets a row in `.amadan/test-weights.tsv`.
- **Merge main first.** Before review and before merging: `git fetch origin && git merge origin/main`, re-run the census card (Task 11), push, wait for CI on that tip. Merge with `amadan branch merge carlos/platform console-perf-1 -expect <tip> -message "..."`. Never a bare `amadan branch merge`.

## Review Focus

1. **A handler that panics.** The middleware must record the request as a 500 and re-raise the panic untouched, so `net/http`'s own recovery still owns the response and the connection. Test: Task 3, `TestPanicIsRecordedAndReraised`.
2. **A template that fails half way.** Today `render` writes the status and then streams the template, so a failed template leaves a truncated 200. With `render` and `renderCLI` buffering through one seam (Task 4) a person expects a plain 500 instead of half a page, and the first byte now honestly includes template time. Test: Task 4, `TestRenderTemplateErrorAnswers500` (both renderers).
3. **A URL that carries a secret.** `/invite/{token}` and any unknown path must never reach the ring, the log or the Console speed table as a concrete path. Test: Task 4, `TestPerfGroupsNeverCarryPaths` (requests `/invite/<token>` and `/no/such/path`, then asserts no group's screen contains the token or `/no/such/path`).
4. **A method-less registration** (`/fleet/architecture`, `server.go:1473`). The walk must still find and time it, and production must group it under its pattern. Test: Task 8, `TestPerfInventoryIncludesMethodlessScreens`; Task 4, `TestPerfGroupsMethodlessPattern`.
5. **Spans ended from goroutines a handler started, after the first byte.** They must not race the sample a reader of the ring holds, and must not reach a header already sent. Test: Task 3, `TestLateSpanDoesNotTouchRecordedSample` (run with `-race`).

---

## File structure

| File | Responsibility |
|---|---|
| `internal/perf/perf.go` (create) | `Sample`, `Group`, `Recorder`, `Groups`, `percentile`, the ring and the throttled log. |
| `internal/perf/middleware.go` (create) | `Options`, `Middleware`, the writer wrapper, `Span`, `SpanContext`, `SpanFor`, `Doer`, `TimeDoer`. |
| `internal/perf/perf_test.go`, `middleware_test.go` (create) | Unit tests (not acceptance). |
| `internal/console/authcli.go` (modify) | `renderCLI` at `:1417` through the shared buffered seam. |
| `internal/console/server.go` (modify) | `Config.Perf`, `Server.perf`, `Server.handler`, wrap in `NewServer`, `ServeHTTP` at `:1775-1783`, `writeTemplate` and buffered `render` at `:2202-2215`, db spans at the gate reads, Console speed rows in `handleFleetMetrics` at `:3144-3156`, `ctx` into `Assemble`/`Versions` calls. |
| `internal/console/perfspeed.go` (create) | `consoleSpeedRows`: `[]perf.Group` to template rows. |
| `internal/console/view.go` (modify) | `Assemble(ctx, …)` at `:552`, `Versions(ctx, …)` at `:941`, db span round `reg.List()` at `:558`. |
| `internal/console/instances.go` (modify) | box span round `f.client.Do` at `:130`. |
| `internal/console/apiversion.go` (modify) | `Versions` caller at `:205`. |
| `internal/console/templates/metrics.html` (modify) | the Console speed table. |
| `cmd/console/main.go` (modify), `internal/console/perfs3.go` (create) | time and count every S3 request the deployment and seed-data stores make. |
| `internal/s3fake/` (create), `internal/release/s3fake_contract_test.go` (create) | an S3 fake for tests that counts at the transport, held to the MinIO contract. |
| `docs/superpowers/plans/2026-10-25-console-perf-copy.md` (create) | the copy record, rows `CPF-1` on. |
| `approved_console_perf_copy_test.go` (create, repo root) | copy gate, modelled on `approved_asset_cache_copy_test.go`. |
| `docs/superpowers/plans/LUNA-COPY-BRIEF-CONSOLE-PERF.md`, `LUNA-COPY-REVIEW-CONSOLE-PERF.md` (create) | the Luna brief and its answer. |
| `internal/console/perfbudgets_test.go` (create) | `perf-budgets.txt` parser and the screen inventory. |
| `internal/console/perflatency_test.go` (create) | latency-injecting, call-counting store and app client. |
| `internal/console/perfwalk_test.go` (create) | the walk: fixtures, targets, measurement. |
| `internal/console/testdata/perf-budgets.txt` (create) | exceptions, each with a reason. |
| `internal/console/testdata/perf-session-s3.txt` (create) | the scripted session's S3 request ceiling. |
| `internal/console/server_test.go` (modify) | `newConsoleFixtureWith` options constructor. |

---

### Task 1: Copy record and Luna pass

**Files:**
- Create: `docs/superpowers/plans/2026-10-25-console-perf-copy.md`
- Create: `approved_console_perf_copy_test.go`
- Create: `docs/superpowers/plans/LUNA-COPY-BRIEF-CONSOLE-PERF.md`, `docs/superpowers/plans/LUNA-COPY-REVIEW-CONSOLE-PERF.md`

**Interfaces:**
- Produces: rows `CPF-1` to `CPF-11` (this plan) with status `approved`; `consolePerfCopyBuilt []string` in the gate, empty in this task. Plan 2 adds rows from `CPF-20` and appends to the same gate. Task 7 adds `CPF-1` to `CPF-11` to `consolePerfCopyBuilt`.

The record uses the moves record's format (one table per heading, columns id, file, text, status), so the gate reuses the moves gate's parser exactly as `approved_asset_cache_copy_test.go` does (`assetCacheBuiltRows`, `checkAssetCacheBuilt`, `mustParseAssetCacheCopyRecord` there are the model; name them `consolePerfBuiltRows`, `checkConsolePerfBuilt`, `mustParseConsolePerfCopyRecord`).

Draft rows (Luna may change any text; the ids and files are fixed):

| id | file | draft text |
|---|---|---|
| CPF-1 | `internal/console/templates/metrics.html` | Console speed |
| CPF-2 | same | How long this console took to send the first byte of each page, over the last 2,048 requests it served. Pages should answer within 150 ms. |
| CPF-3 | same | Route |
| CPF-4 | same | Requests |
| CPF-5 | same | Over 150 ms |
| CPF-6 | same | p50 |
| CPF-7 | same | p95 |
| CPF-8 | same | No requests measured since the console started. |
| CPF-9 | `internal/console/perfspeed.go` | `<n> ms` (a time in whole milliseconds) |
| CPF-10 | `internal/console/templates/metrics.html` | S3 requests |
| CPF-11 | same | S3 requests made outside any page request since the console started: <n>. |

- [ ] **Step 1: Write the record** with the rows above as `pending`, a placeholder note (`<n>` a whole number), and the house rules section copied from `2026-10-24-edge-asset-cache-copy.md`.
- [ ] **Step 2: Write the gate test** `approved_console_perf_copy_test.go` with `TestConsolePerfCopyInventory` (every row parses, ids unique, no em dash in any text) and `TestConsolePerfCopyBuiltRowsAreApprovedAndPresent` (every id in `consolePerfCopyBuilt` is `approved` and its text is in the named file).
- [ ] **Step 3: Run the gate.** `go test . -run 'TestConsolePerfCopy' -count=1`. Expected: PASS (nothing built yet).
- [ ] **Step 4: Write the Luna brief** `LUNA-COPY-BRIEF-CONSOLE-PERF.md`: the house rules (no em dashes, full stop and lower-case continuation; plain words; human text only; neutral names; keep placeholders), where each string appears (an operator-only metrics page, a table under the box metrics), and the output shape: a table `id | current | new | why`, then one line of counts. Commit the record, gate and brief before running Luna so it reviews a fixed commit.
- [ ] **Step 5: Run Luna** from the worktree with the sandbox off, from a script file (the inline form is refused): `codex exec -m gpt-5.6-luna -s read-only -c 'sandbox_permissions=["disk-full-read-access"]' -o docs/superpowers/plans/LUNA-COPY-REVIEW-CONSOLE-PERF.md "Review the copy rows CPF-1 to CPF-11 in docs/superpowers/plans/2026-10-25-console-perf-copy.md following docs/superpowers/plans/LUNA-COPY-BRIEF-CONSOLE-PERF.md" </dev/null`. Expected: the review file exists with a table.
- [ ] **Step 6: Apply Luna's text verbatim**, mark each row `approved` with the note "approved by delegation to Luna, 2026-10-25" (Paul's standing delegation for plan copy). Serve Paul only rows Luna flags.
- [ ] **Step 7: Run the gate again**, expected PASS, then commit.

```bash
git add docs/superpowers/plans/2026-10-25-console-perf-copy.md approved_console_perf_copy_test.go docs/superpowers/plans/LUNA-COPY-*-CONSOLE-PERF.md
git commit -m "console perf: copy record and Luna pass for the Console speed table

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

### Task 2: `internal/perf`: samples, the ring, groups and the throttled log

**Files:**
- Create: `internal/perf/perf.go`
- Test: `internal/perf/perf_test.go`

**Interfaces:**
- Produces:
  - `const Capacity = 2048`; `const DefaultBudget = 150 * time.Millisecond`
  - `type Sample struct { At time.Time; Screen, Method string; Status int; TTFB, Total float64; Spans map[string]float64; Calls map[string]int; Budget float64; Over bool }` (times in milliseconds; `Calls` counts outbound HTTP requests per span name, filled by `TimeDoer` in Task 3; JSON tags as Rastrillo's minus `label`, `startup_ms`, `cold`, plus `calls`)
  - `type Group struct { Screen, Method string; Requests, Over int; P50, P95, Total95 float64; Calls map[string]int }` (`Calls` summed over the group's samples)
  - `type Recorder struct { /* unexported; zero value ready */ }`
  - `func (c *Recorder) Snapshot() []Sample` (oldest first), `func (c *Recorder) Groups() []Group`, `func Groups(samples []Sample) []Group`
  - `func (c *Recorder) Background() map[string]int64`: outbound requests per span name made on a context no measured request owns (background passes, view-cache loads), counted since the process started; a copy
  - unexported `func (c *Recorder) add(s Sample, log *slog.Logger)`, `func (c *Recorder) countBackground(name string)` and `func percentile(values []float64, p int) float64`

Copy Rastrillo's `Recorder`, `Groups` and `percentile` (nearest rank, `-1` for no values), minus `Label`, cold start and startup. Groups key on (screen, method), slowest p95 first, ties by method then screen.

- [ ] **Step 1: Write the failing tests** (doc comment on the file: "unit tests, not acceptance"):
  - `TestRingKeepsTheLast2048`: add 2,050 samples with `TTFB` 0..2049; `Snapshot()` has length 2048, first `TTFB` 2, last 2049.
  - `TestGroupsPercentilesNearestRank`: one screen with TTFB 1..100 → `Requests` 100, `P50` 50, `P95` 95; a sample with `Over: true` counts in `Over`.
  - `TestGroupsSlowestFirst`: screens A (p95 10) and B (p95 90) → `[B, A]`.
  - `TestGroupsSplitByMethod`: same screen, GET and POST → two groups.
  - `TestOverBudgetLogIsThrottled`: with a `slog` handler that counts records, add over-budget samples for screen `GET /x` at `t0`, `t0+30s`, `t0+61s` → 2 log records; then 200 over-budget samples for 200 distinct screens inside one minute → at most 120 records in that minute.
  - `TestUnderBudgetNeverLogs`: `Over: false` samples log nothing.
  - `TestGroupsSumCalls`: two samples of one screen with `Calls{"s3": 3}` and `Calls{"s3": 2}` → the group's `Calls["s3"]` is 5.
  - `TestBackgroundCountsAccumulate`: three `countBackground("s3")` → `Background()["s3"] == 3`; mutating the returned map changes nothing inside.
- [ ] **Step 2: Run** `go test ./internal/perf/ -count=1`. Expected: FAIL (package does not compile).
- [ ] **Step 3: Implement** `perf.go` with the interfaces above. The log line is `log.Warn("request over performance budget", "screen", …, "method", …, "status", …, "ttfb_ms", …, "total_ms", …, "budget_ms", …, "spans_ms", …)` (a diagnostic, not copy).
- [ ] **Step 4: Run** `go test ./internal/perf/ -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `internal/perf/perf.go internal/perf/perf_test.go`, message `perf: the sample ring, per-route p50/p95 and the throttled over-budget log`, ending with the Co-Authored-By line.

### Task 3: `internal/perf`: middleware, Server-Timing and spans

**Files:**
- Create: `internal/perf/middleware.go`
- Test: `internal/perf/middleware_test.go`

**Interfaces:**
- Consumes: Task 2's `Recorder`, `Sample`, `DefaultBudget`.
- Produces:
  - `type Options struct { Screen func(*http.Request) string; Skip func(*http.Request) bool; Budget time.Duration; Logger *slog.Logger }`. Nil `Screen` is `r.Pattern`, or `"unmatched"` when empty or the method is CONNECT. Nil `Skip` skips `/healthz` only. Zero `Budget` is `DefaultBudget`. Nil `Logger` is `slog.Default()`.
  - `func Middleware(c *Recorder, opts Options) func(http.Handler) http.Handler`
  - `func Span(r *http.Request, name string) func()`
  - `func SpanContext(ctx context.Context, name string) func()`
  - `func SpanFor(w http.ResponseWriter, name string) func()`: finds the perf writer by walking `Unwrap() http.ResponseWriter`; a no-op when there is none.
  - `type Doer interface { Do(*http.Request) (*http.Response, error) }`
  - `func TimeDoer(d Doer, name string, c *Recorder) Doer`: each `Do` is one span `name` and one count in `Calls[name]` on the measured request its context belongs to; on a context no measured request owns it counts into `c.countBackground(name)` (a nil `c` drops it). Counting happens at the HTTP boundary, so every page of a paginated listing is one count. The span stays open until the response body reaches EOF or is closed (whichever comes first, once), so a prompt header followed by a slow body is charged to `name`; a `Do` that returns an error ends the span at once. A nil `d` uses `http.DefaultClient`.

Copy Rastrillo's writer wrapper (`commit`, `WriteHeader` with 1xx passthrough, `Write`, `Flush`/`FlushError` committing first, `Hijack` closing the sample as 101, `Unwrap`, `finish` recording a panic as 500 and re-raising, the lost-route warning, clearing `r2.Pattern` on the copy it passes down, folding unknown methods to `OTHER`). Drop cold start, `Started`, startup and `Label`. `Server-Timing` is `app;dur=%.3f` then each span sorted by name, `, <name>;dur=%.3f`. A GET or HEAD gets `Budget`; other methods get `Budget: 0` and are never over.

- [ ] **Step 1: Write the failing tests** (not acceptance):
  - `TestServerTimingCarriesAppAndSpans`: a mux route `GET /x/{id}` whose handler calls a helper twice, `func work(r *http.Request) { defer perf.Span(r, "db")(); time.Sleep(2 * time.Millisecond) }`, and writes only after both calls have returned (so both spans have ended before the header commits); the response's `Server-Timing` starts `app;dur=` and contains `db;dur=` once with a value of at least 4; the recorded sample's `Screen` is `GET /x/{id}`.
  - `TestSpanContextReachesTheSample`: the handler passes `r.Context()` to a helper that calls `perf.SpanContext(ctx, "s3")`; the header has `s3;dur=`.
  - `TestSpanForFindsTheWriterThroughUnwrap`: the handler wraps `w` in a type with `Unwrap()` and calls `perf.SpanFor(wrapped, "render")`; the header has `render;dur=`.
  - `TestTimeDoerSpansAndCountsEachCall`: an `httptest.Server`; a handler calls `perf.TimeDoer(http.DefaultClient, "box", c).Do(req.WithContext(r.Context()))` twice before writing; the sample's `Spans["box"]` is positive, `Calls["box"] == 2`, and the header has one `box;dur=`.
  - `TestTimeDoerSpanCoversASlowBody`: a server that sends its headers and flushes, sleeps 30 ms, then writes the body; the handler reads the body to EOF and closes it before writing; `Spans["box"]` is at least 30. A body closed unread ends the span at the close.
  - `TestTimeDoerCountsBackgroundCalls`: `Do` on `context.Background()` twice → `c.Background()["box"] == 2` and no sample is recorded.
  - `TestOverBudgetIsJudgedOnFirstByte`: with `Budget: 20 * time.Millisecond`, a handler that flushes at once then sleeps 50 ms is not over; one that sleeps 50 ms before writing is over; a POST that sleeps 50 ms is not over and has `Budget` 0.
  - `TestSkipLeavesHealthzUnmeasured`: `GET /healthz` records nothing and has no `Server-Timing`.
  - `TestUnmatchedPathsGroupAsUnmatched`: a 404 for `/secret/abc123` records `Screen == "unmatched"`.
  - `TestPanicIsRecordedAndReraised`: a handler panics with value `"boom"`; calling the middleware's `ServeHTTP` directly re-panics with `"boom"` and the ring holds one sample with `Status` 500.
  - `TestLateSpanDoesNotTouchRecordedSample`: the handler starts a goroutine that ends a `db` span 20 ms after the handler returns; after waiting for it, the sample taken from `Snapshot()` right after the handler returned is unchanged. Run with `-race`.
  - `TestFlushAndHijackStillWork`: `http.NewResponseController(w).Flush()` succeeds through the wrapper; a hijack records status 101.
- [ ] **Step 2: Run** `go test ./internal/perf/ -count=1 -race`. Expected: FAIL (undefined names).
- [ ] **Step 3: Implement** `middleware.go` with the interfaces above.
- [ ] **Step 4: Run** `go test ./internal/perf/ -count=1 -race`. Expected: PASS.
- [ ] **Step 5: Commit** `internal/perf/middleware.go internal/perf/middleware_test.go`, message `perf: middleware, Server-Timing, spans by request, context, writer and HTTP doer`, ending with the Co-Authored-By line.

### Task 4: Wire perf into the console's handler and make `render` measurable

**Files:**
- Modify: `internal/console/server.go`: `Config` (add `Perf`), `Server` struct (near `:888`, beside `claimEntries`), `NewServer` (`:1338`; after the struct literal at `:1385-1414`), `ServeHTTP` (`:1775-1783`), `render` (`:2202-2215`)
- Modify: `internal/console/authcli.go:1417-1423` (`renderCLI`, the second HTML renderer: the CLI approval page and the personal settings page, `authcli.go:1609`)
- Test: `internal/console/perfwiring_test.go` (create)

**Interfaces:**
- Consumes: `perf.Middleware`, `perf.Recorder`, `perf.Options`, `perf.SpanFor`.
- Produces:
  - `Config.Perf *perf.Recorder`: the recorder `cmd/console` shares with its S3 clients (Task 5); nil makes `NewServer` create one. `Server.perf *perf.Recorder` and `Server.handler http.Handler`, set in `NewServer` to `perf.Middleware(s.perf, perf.Options{Skip: consolePerfSkip})(s.mux)`.
  - `func consolePerfSkip(r *http.Request) bool`: true only for path `/healthz`.
  - `func (s *Server) PerfGroups() []perf.Group` and `func (s *Server) PerfBackground() map[string]int64` (exported for the metrics page and plan 2's tests).
  - `func (s *Server) writeTemplate(w http.ResponseWriter, status int, name string, data any) error`: the one buffered seam both renderers use. `render` keeps its signature `func (s *Server) render(w http.ResponseWriter, status int, name string, p page)` and `renderCLI` keeps `func (s *Server) renderCLI(w http.ResponseWriter, status int, name string, p cliPage)`; both call `writeTemplate` after filling their chrome.

`ServeHTTP` keeps the redirect-host branch first (unmeasured, unchanged) and then calls `s.handler.ServeHTTP(w, r)` instead of `s.mux.ServeHTTP`. The perf middleware must wrap `s.mux` directly, with nothing between them, so the mux's pattern reaches it (with `HostClaim` on, `registerRoute`'s `r.WithContext` at `claim_routes.go:66` runs inside the mux, after the pattern is set, which is fine). The step-up resume's direct `s.mux.ServeHTTP` (`stepup.go:467`) stays as it is: it runs inside an already-measured POST.

`writeTemplate` executes the template into a buffer taken from a `sync.Pool` (buffers grown past 1 MiB are not returned), timing the execution with `perf.SpanFor(w, "render")`, then sets `Content-Type`, calls `w.WriteHeader(status)` and writes the buffer. On a template error it logs as today and answers `http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)` and returns the error; `render`'s `recordBannerNotice` (`:2214`) runs only after a successful write, as now.

- [ ] **Step 1: Write the failing tests** in `perfwiring_test.go`, each on `newConsoleFixture` and `signInPaul`:
  - `TestServerTimingOnAnAppPage`: GET `fx.u("/apps/kass")`; header `Server-Timing` matches `^app;dur=[0-9.]+` and contains `render;dur=`.
  - `TestPerfGroupsByPattern`: after that GET, `fx.srv.PerfGroups()` has a group with `Screen == "GET /a/{sqid}/apps/{app}"` and `Method == "GET"`, and no group's `Screen` contains `kass`.
  - `TestPerfGroupsMethodlessPattern`: GET `fx.ts.URL + "/fleet/architecture"` as Paul; a group has `Screen == "/fleet/architecture"`.
  - `TestPerfGroupsNeverCarryPaths`: GET `/invite/tok-abc123` and `/no/such/path`; no group's `Screen` contains `tok-abc123` or `/no/such/path`; `unmatched` is present.
  - `TestHealthzIsNotMeasured`: GET `/healthz`; no `Server-Timing` header and no group for it.
  - `TestRenderTemplateErrorAnswers500`: call `fx.srv.render(rec, 200, "no-such-template", page{})` on an `httptest.ResponseRecorder`; `rec.Code == 500` and the body does not contain `<html`. The same for `fx.srv.renderCLI(rec, 200, "no-such-template", cliPage{})`.
  - `TestCLIPagesAreTimed`: GET `fx.ts.URL + "/settings"` (the personal settings page, rendered by `renderCLI`) as Paul; `Server-Timing` contains `render;dur=`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestServerTimingOnAnAppPage|TestPerfGroups|TestHealthzIsNotMeasured|TestRenderTemplateErrorAnswers500|TestCLIPagesAreTimed' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** `Config.Perf`, the fields, `consolePerfSkip`, the wrap in `NewServer`, `ServeHTTP`, `writeTemplate` and both renderers as above.
- [ ] **Step 4: Run** the same command. Expected: PASS. Then run the existing tests that pin chrome, redirects and the CLI pages: `go test ./internal/console/ -run 'TestHealthzCarriesTheBuild|TestConsoleE2E|TestAppTabBar|TestRedirect|TestCLIApprove|TestCLITokens' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `internal/console/server.go internal/console/perfwiring_test.go`, message `console: perf middleware around the mux; both renderers buffer so first byte includes the template`, ending with the Co-Authored-By line.

### Task 5: Spans at the seams: S3, app host, console DB, registry

**Files:**
- Create: `internal/console/perfs3.go`; Test: `cmd/console/perfs3_test.go`
- Modify: `cmd/console/main.go:718-731` (`openStore` takes the recorder), `:365` (its caller), `:389` (seed data store), `:520` (`cfg.Perf`); `cmd/console/member.go:104` (via `optionalStore`, passes nil)
- Modify: `internal/console/instances.go:52-81` (fetcher construction and its client field), `:122-131` (`fetch`)
- Modify: `internal/console/view.go:552-560` (`Assemble`), `:941-943` (`Versions`)
- Modify: `internal/console/server.go`: `Assemble` callers `:3251`, `:3407`; `Versions` callers `:3543`, `:3604`; `ListTags` at `:3622` (uses `context.Background()`); db spans at `:2241`, `:2426`, `:3088`, `:3344`, `:3353`, `:3384`, `:3419`, `:3566`, `:3571`, `:3594`, `:3948`
- Modify: `internal/console/apiversion.go:205`; `internal/console/view_test.go` (the 16 `Assemble`/`Versions` call sites get `context.Background()`)
- Test: `internal/console/perfwiring_test.go` (extend)

**Interfaces:**
- Consumes: `perf.SpanContext`, `perf.Span`, `perf.TimeDoer`.
- Produces:
  - `func Assemble(ctx context.Context, regPath string, s release.Store, pub ed25519.PublicKey, acct string, apps []string, dns DNSTargets) ([]AppView, error)` (the `ctx := context.Background()` at `view.go:553` goes)
  - `func Versions(ctx context.Context, s release.Store, acct, app string) ([]VersionView, error)` (the `ctx := context.Background()` at `view.go:942` goes)
  - `internal/console`: `func TimeS3Store(s *release.S3Store, rec *perf.Recorder) *release.S3Store` (exported so `cmd/console` and Task 9's fixture share one wrapper) replacing `s.Client` with `awss3.New(s.Client.Options(), func(o *awss3.Options) { o.HTTPClient = perf.TimeDoer(o.HTTPClient, "s3", rec) })`; `cmd/console`: `func openStore(rec *perf.Recorder) release.Store` calls it. `serve()` makes one `rec := new(perf.Recorder)`, passes it to `openStore`, the seed data store and `cfg.Perf`, so every S3 HTTP request the console makes is counted: in the request that made it, or in `Background()`.

Why at these seams and not by wrapping `Config.Releases`: code type-asserts the store for optional interfaces (`release.AppMutationRunner` at `claim_app_mutation.go:30` and `claim_relay.go:29`, `release.ModLister` at `runsweep.go:363`, `release.SizeLister` at `economicspass.go:141`, and `release.VersionCandidates`'s stamp check). A wrapper would change those answers, and for `AppMutationRunner` that is a claim boundary. Timing the S3 client's HTTP doer changes no method set. *(My call.)*

Why the db span wraps the gate's calls rather than the Store: almost every `Store` method takes no `context.Context` (only `PendingChangesForContext` and a few others do), and new `Store` methods fall under the claim SQL adapters and census (`claim_sql_auto.go:11-13`). So the `db` span is opened in `Server` code around the reads every page makes: `SessionAddress` (`:2241`), `AccountsFor` in `account` (`:2426`), `IsOperator` (`:3088`), `SetLastAccount` and `AccountsFor` in `accountPage` (`:3344`, `:3353`), `HasAppIn` (`:3384`), `AppLife` (`:3419`), `Events` (`:3566`, `:3948`), `PendingChangesForContext` (`:3571`, `:3594`), plus `reg.List()` inside `Assemble` (`view.go:558`) through `perf.SpanContext(ctx, "db")`. Other Store reads stay unattributed; their time shows as `app` minus the named spans. *(My call.)*

The only HTTP call on a screen path to a box or app host is the instance fetcher (`instances.go:130`, through `Config.AppClient`); `newInstanceFetcher` becomes `func (s *Server) newInstanceFetcher(client *http.Client, scheme string) *instanceFetcher`, called in `NewServer` after `s.perf` is set; the fetcher's `client` field becomes a `perf.Doer` holding `perf.TimeDoer(client, "box", s.perf)`, so the fetch is both timed and counted. Its timeout and size caps are unchanged.

- [ ] **Step 1: Write the failing tests:**
  - `cmd/console/perfs3_test.go` `TestOpenStoreTimesS3Requests`: an `httptest.Server` answering every request `404` with an S3 `NoSuchKey` XML body; `t.Setenv` `CARLOS_DEPLOYMENT_BUCKET=b`, `CARLOS_S3_ENDPOINT=<server URL>`, `AWS_ACCESS_KEY_ID=x`, `AWS_SECRET_ACCESS_KEY=y`, `AWS_REGION=us-east-1`; `rec := new(perf.Recorder)`; `st := openStore(rec)`; a `perf.Middleware(rec, …)`-wrapped handler calls `st.Get(r.Context(), "k")`; the response's `Server-Timing` contains `s3;dur=`, the server saw one request and the recorded sample's `Calls["s3"] == 1`; a `st.Get(context.Background(), "k")` then makes `rec.Background()["s3"] == 1`.
  - `internal/console` `TestServerTimingNamesDBAndRegistry`: on the fixture, GET the app page; `Server-Timing` contains `db;dur=`.
  - `internal/console` `TestRunningTabTimesTheAppHost`: on the fixture, replace the fetcher the way `NewServer` builds it, `fx.srv.instances = fx.srv.newInstanceFetcher(client, "http")` with `fx.srv.instances.timeout = 100 * time.Millisecond`, where `client`'s transport answers `200 []` for `/.carlos/instances` (Task 9's `newConsoleFixtureWith` is not there yet); GET `fx.u("/apps/kass/instances")`; `Server-Timing` contains `box;dur=`.
- [ ] **Step 2: Run** `go test ./cmd/console/ -run TestOpenStoreTimesS3Requests -count=1` and `go test ./internal/console/ -run 'TestServerTimingNamesDBAndRegistry|TestRunningTabTimesTheAppHost' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** the signature changes, the callers (every page caller passes `r.Context()`; `apiversion.go:205` passes `r.Context()`; `view_test.go` passes `context.Background()`), `ListTags` at `:3622` with `r.Context()`, the spans, `TimeS3Store` applied in `openStore`'s S3 branch and to the seed data store at `main.go:389`, and `cfg.Perf` set.
- [ ] **Step 4: Run** the Step 2 commands, then the existing view and app-page tests: `go test ./internal/console/ -run 'TestAssemble|TestVersions|TestAppPage|TestReleasesTab|TestInstancesTab' -count=1`. Expected: PASS. Then `go vet ./internal/console/ ./cmd/console/` and both cross-compiles.
- [ ] **Step 5: Commit** the touched files, message `console: spans at the seams (s3 doer, app host, gate db reads, registry); Assemble and Versions take the request context`, ending with the Co-Authored-By line.

### Task 6: Over-budget warnings reach the console's log

**Files:**
- Test: `internal/console/perfwiring_test.go` (extend)

**Interfaces:**
- Consumes: Task 4's wiring. No production change unless the test fails: the console logs through the standard `log` package, and `slog.Default()` writes through it, so `Options.Logger` stays nil.

- [ ] **Step 1: Write the test** `TestOverBudgetPageIsLogged`: capture `log.SetOutput` into a buffer for the test (restore in `t.Cleanup`); build the fixture with `newConsoleFixtureOn(t, true, rel)` where `rel` is a fresh `release.NewDirStore` under `t.TempDir()` wrapped in a test type whose `Get` sleeps 160 ms (the app page's account-manifest read, `server.go:4092`, is a `Get` on every view, so the page goes over); GET `fx.u("/apps/kass")` twice within a second; the buffer contains `request over performance budget` once and `screen="GET /a/{sqid}/apps/{app}"`, and does not contain `kass`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run TestOverBudgetPageIsLogged -count=1`. Expected: PASS (if it fails, the fix is in Task 4's wiring, not a new logger).
- [ ] **Step 3: Commit** the test, message `console: pin that an over-budget page logs once, by pattern`, ending with the Co-Authored-By line.

### Task 7: The Console speed table on `/fleet/metrics`

**Files:**
- Create: `internal/console/perfspeed.go`; Test: `internal/console/perfspeed_test.go`
- Modify: `internal/console/server.go:3144-3156` (`handleFleetMetrics`), `page` struct (`:1817`, beside `Metrics` at `:1976`)
- Modify: `internal/console/templates/metrics.html` (a new section after the box metrics, before `{{template "bottom" .}}`)
- Modify: `approved_console_perf_copy_test.go` (`consolePerfCopyBuilt` gains `CPF-1` to `CPF-11`)

**Interfaces:**
- Consumes: `Server.PerfGroups()`, `Server.PerfBackground()`, `perf.Group`, approved rows `CPF-1` to `CPF-11`.
- Produces: `type consoleSpeedRow struct { Screen, Method string; Requests, Over, S3 int; P50, P95 string }` (`S3` is the group's `Calls["s3"]`); `func consoleSpeedRows(groups []perf.Group) []consoleSpeedRow` (order kept: slowest p95 first; `P50`/`P95` formatted with CPF-9, rounded to whole milliseconds); `page.ConsoleSpeed []consoleSpeedRow` and `page.ConsoleS3Background int64` (CPF-11's `<n>`).

The table lists every group, POSTs included (their over count is always 0). Column order: route (the pattern, as is), requests, over 150 ms, p50, p95, S3 requests (CPF-10). CPF-11 sits under the table. Together they are how Paul sees whether S3 use went down: per route, and for everything the console reads outside a request (passes, plan 2's background loads). It is one self-contained section at the bottom of the template. The spec's Part 3 (in design) redesigns the `/fleet*` operator pages on the Rastrillo design system; that work carries this section and `consoleSpeedRows` over as they are. The metrics read's error path (`:3150-3153`) is unchanged.

- [ ] **Step 1: Write the failing tests:**
  - `TestConsoleSpeedRowsFormat`: groups `{Screen: "GET /a", P50: 12.4, P95: 151.6, Requests: 3, Over: 1, Calls: {"s3": 7}}` → row `P50 == "12 ms"`, `P95 == "152 ms"` (CPF-9's approved form), `S3 == 7`, order preserved.
  - `TestFleetMetricsShowsConsoleSpeed`: Paul GETs `fx.u("/apps/kass")`, then `/fleet/metrics`; the body contains CPF-1's text, CPF-5's text and `GET /a/{sqid}/apps/{app}`, and does not contain `/apps/kass"` as a row.
  - `TestFleetMetricsConsoleSpeedEmptyState`: the existing `TestFleetMetricsEmptyState` setup; the body contains CPF-8's text only when no group exists. (The metrics GET itself is measured after it renders, so the first `/fleet/metrics` of a fresh fixture shows CPF-8.)
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestConsoleSpeedRows|TestFleetMetrics' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** `consoleSpeedRows`, the page field, the handler line and the template section with the approved strings verbatim; add `CPF-1` to `CPF-11` to `consolePerfCopyBuilt`.
- [ ] **Step 4: Run** the Step 2 command and `go test . -run TestConsolePerfCopy -count=1`. Expected: PASS.
- [ ] **Step 5: Commit**, message `console: Console speed table on /fleet/metrics`, ending with the Co-Authored-By line.

### Task 8: The budgets file and the screen inventory

**Files:**
- Create: `internal/console/perfbudgets_test.go`
- Create: `internal/console/testdata/perf-budgets.txt` (header comment only in this task)

**Interfaces:**
- Consumes: `claimEntry{Kind, Pattern, Handler}` and `s.claimEntries.snapshot()` (`claim_routes.go:12-47`), which `registerRoute` fills for every registration.
- Produces (test-only, package `console`):
  - `type perfRecord struct { Screen, Kind, Reason string; Calls, Line int }` with `Kind` one of `"over"`, `"skip"`, `"deferred"`, `"calls"`
  - `func parsePerfBudgets(r io.Reader) (map[string]perfRecord, error)`
  - `func loadPerfBudgets(t testing.TB) map[string]perfRecord` (reads `testdata/perf-budgets.txt`)
  - `func perfInventory(entries []claimEntry) []string`: sorted screen keys
  - `func perfScreenPath(screen string) (path string, hasParams bool)`: the method stripped, a trailing `{$}` removed; `hasParams` when any `{` remains

The file's grammar, one record per line, `#` starts a comment:

```
<screen> over: <reason>        # known slow today; measured and printed, never failed; plan 2 deletes it
<screen> calls <n>: <reason>   # this screen may make n remote calls on a warm-cache GET (n >= 1)
<screen> deferred: <reason>    # a deferred-part endpoint: timed and printed, exempt from 150 ms and the call count
<screen> skip: <reason>        # not requested (a POST-only door that answers GET with the gate's 404, a JSON door)
```

`<screen>` is the registered pattern verbatim: `GET /a/{sqid}/apps/{app}` (two fields when the first is an upper-case method) or `/fleet/architecture` (method-less registration). The inventory is every `claimEntry` with `Kind == "route"` whose pattern starts `GET ` or `/`, minus anything whose path is under `/api/` (the spec's call: CLI JSON doors are timed in production, not gated this round) and minus `GET /healthz` (perf skips it).

- [ ] **Step 1: Write the failing tests:**
  - `TestParsePerfBudgets`: parses one line of each kind; `GET /a/{sqid}/apps/{app} calls 2: reads the edges file` gives `Kind "calls"`, `Calls 2`, `Reason "reads the edges file"`; `/fleet/architecture skip: x` gives `Screen "/fleet/architecture"`.
  - `TestParsePerfBudgetsRefuses`: each of these is an error naming its line, and all are reported at once: a missing reason (`GET /a over:`), an unknown kind (`GET /a slow: x`), `calls 0: x`, `calls two: x`, a duplicate screen, a lower-case method (`get /a over: x`).
  - `TestPerfInventoryIncludesMethodlessScreens`: entries `{route, "GET /a"}`, `{route, "/fleet/architecture"}`, `{route, "POST /b"}`, `{route, "/api/economics/bill"}`, `{route, "GET /api/cli/x"}`, `{route, "GET /healthz"}`, `{worker, "StartX"}` → `["/fleet/architecture", "GET /a"]`.
  - `TestPerfInventoryOfTheRealConsole`: on `newConsoleFixture`, `perfInventory(fx.srv.claimEntries.snapshot())` contains `GET /a/{sqid}/apps/{app}`, `GET /a/{sqid}/apps/{app}/settings/{section}`, `/fleet/architecture`, `GET /fleet/metrics`, and contains nothing under `/api/` and no `POST `.
  - `TestPerfScreenPath`: `GET /{$}` → `/`, false; `GET /a/{sqid}/{$}` → `/a/{sqid}/`, true; `/fleet/architecture` → `/fleet/architecture`, false.
  - `TestPerfBudgetsFileParses`: `loadPerfBudgets(t)` succeeds.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestParsePerfBudgets|TestPerfInventory|TestPerfScreenPath|TestPerfBudgetsFileParses' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** the parser and inventory; write the file's header comment with the grammar above.
- [ ] **Step 4: Run** the same command. Expected: PASS.
- [ ] **Step 5: Commit**, message `console: perf-budgets.txt grammar and the screen inventory from registerRoute`, ending with the Co-Authored-By line.

### Task 9: Latency and request counting at the S3 transport and the app host

**Files:**
- Create: `internal/s3fake/s3fake.go` (a test helper package: no production code imports it), `internal/s3fake/s3fake_test.go`
- Create: `internal/release/export_test.go` (package `release`: `func PutRaw(s *S3Store, ctx context.Context, key string, body []byte, ifMatch string) (string, error)` and `func DeleteRaw(s *S3Store, ctx context.Context, key string) error`, thin wrappers over `putRaw` and `deleteRaw` that exist only in test builds), `internal/release/s3contract_test.go` and `internal/release/s3fake_contract_test.go` (both package `release_test`)
- Modify: `internal/release/s3_minio_test.go` (moves to package `release_test`; its body becomes `s3StoreContract(t *testing.T, s *release.S3Store)` in `s3contract_test.go`, calling `release.PutRaw` and `release.DeleteRaw` where it called `putRaw` and `deleteRaw`, `s3_minio_test.go:78`)
- Create: `internal/console/perflatency_test.go`
- Modify: `internal/console/server_test.go:49-107` (an options constructor; the three existing constructors call it)

**Interfaces:**
- Produces:
  - package `s3fake`: `func New(store *release.DirStore) *Server`; `type Server struct { … }` is an `http.Handler` speaking the S3 REST subset the console's `release.S3Store` uses, path-style, over the objects `store` holds: `GetObject` (with `If-None-Match`, answering 304), `HeadObject`, `PutObject` (with `If-Match` and `If-None-Match: *`, answering 412 on a lost race), `DeleteObject` (with `If-Match`), and `ListObjectsV2` (`prefix`, `delimiter`, `max-keys` defaulting to 1,000, `start-after`, `continuation-token`; `Contents` with `Key`, `LastModified`, `ETag`, `Size`, and `CommonPrefixes`). A delimiter page counts keys at the level and common prefixes against `max-keys`, as S3 does, so a `ListDirs` over a level with many objects takes as many pages as real S3 would. Authentication headers are accepted unchecked.
  - `func (s *Server) SetDelay(d time.Duration)`, `func (s *Server) Requests() int64` (every HTTP request it answered), and `func (s *Server) OnRequest(f func(r *http.Request) (status int, hold <-chan struct{}))`: a hook that may fail a request (non-zero status) or hold its response after the object has been read (plan 2 builds its test switches on it).
  - test-only in `internal/console`:
    - `type consoleFixtureOptions struct { WithKey bool; Releases release.Store; WrapReleases func(release.Store) release.Store; AppClient *http.Client; S3 *perfLatency }`
    - `func newConsoleFixtureWith(t *testing.T, o consoleFixtureOptions) *consoleFixture`: `newConsoleFixtureOn` becomes `newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: withKey, Releases: rel})`. With `S3` set, the fixture seeds its `DirStore` as today (`fx.rel`, so seeding is free and uncounted), starts an `s3fake` over the same `DirStore` under `httptest`, and gives `NewServer` a real `release.S3Store` made by `release.NewDeploymentS3Store` (change index on, as production), with `CARLOS_S3_ENDPOINT` set to the fake's URL and `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_REGION` and `AWS_EC2_METADATA_DISABLED=true` set with `t.Setenv` (so such a test is never parallel), its client wrapped by Task 5's `TimeS3Store` with the server's recorder (`Config.Perf`).
    - `type perfLatency struct { S3Delay, HostDelay time.Duration; … }` with `func (l *perfLatency) Enable(on bool)` (delays on or off for both), `func (l *perfLatency) Calls() (s3, host int64)` (`s3` is the fake's `Requests()`), `func (l *perfLatency) Fake() *s3fake.Server`.
    - `func (l *perfLatency) AppClient() *http.Client`: a transport that counts one host call, sleeps `HostDelay` when enabled, and answers `200` with body `[{"slug":"web-1","status":"ok"}]` for `/.carlos/instances` and `404` otherwise. It never dials.

Why a fake S3 server and not a counting store wrapper: counting at the HTTP transport is the only count that matches production. It includes every listing page (a `ListDirs` page is consumed by objects at the level as well as by the prefixes returned, `release/store.go:1201-1225`), the change-index `Get` and `Put` after every mutation (`store.go:966`, `changeindex.go:115-140`), and conditional requests. And the console under test runs the production `S3Store`, with every optional interface it really has, instead of a test type whose method set has to be kept in step. *(My call, after Astra round 2 on R1 #14.)* The fake's fidelity is held by the same contract the MinIO job runs.

The console makes no direct box HTTP call on a screen path today (Task 5); `HostDelay` is applied to `AppClient`, the app-host client. A future box client on a screen path must be added here.

- [ ] **Step 1: Write the failing tests:**
  - `internal/release` (package `release_test`) `TestS3StoreFakeContract`: `s3StoreContract(t, s)` (the body of `TestS3StoreMinioContract`, unchanged but for the two exported raw helpers) against an `S3Store` pointed at `s3fake.New` over a fresh `DirStore`. It runs in every `go test`, unlike the MinIO job. The import graph stays acyclic: `s3fake` imports `release`; only the external test package `release_test` imports `s3fake`, and Go builds external test packages after the package under test. *(Astra round 3, finding 1.)*
  - `TestS3FakePagesLikeS3` (in `s3fake`): 1,001 objects under one prefix take two `ListObjectsV2` requests for a `List` and for a `ListMod`; a level holding 1,500 objects and 2 sub-prefixes takes two requests for a `ListDirs`; an empty prefix takes one.
  - `TestS3FakeCountsChangeIndexRequests`: one `Put` through `NewDeploymentS3Store` of a key under `apps/<a>/<b>/` counts three requests (the write, then the change index's read and write).
  - `TestS3FakeDelayAndHook`: with `SetDelay(25 * time.Millisecond)` a `Get` takes at least 25 ms; an `OnRequest` hook answering 500 for one key makes that `Get` fail; a hold returned by the hook keeps the response until it is closed, after the object was read.
  - `TestLatencyAppClientAnswersTheContract`: `GET http://shop.example.com/.carlos/instances` answers 200 with one instance and counts `(0, 1)`.
  - `TestFixtureOverTheS3FakeServesAppPage`: `newConsoleFixtureWith` with `S3` set, signed in, GET `/apps/kass` answers 200, `Calls()` reports more than zero S3 requests, and the page's sample in `fx.srv.PerfGroups()` has `Calls["s3"]` equal to the fake's count for that request.
- [ ] **Step 2: Run** `go test ./internal/s3fake/ ./internal/release/ -run 'TestS3' -count=1` and `go test ./internal/console/ -run 'TestLatency|TestFixtureOverTheS3Fake' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** the fake, the contract refactor, the options constructor and the app client.
- [ ] **Step 4: Run** the Step 2 commands plus `go test ./internal/console/ -run 'TestConsoleE2E|TestCreateApp' -count=1` (existing fixture users). Expected: PASS. Both cross-compiles (the fake is plain `net/http`).
- [ ] **Step 5: Commit**, message `tests: an S3 fake that counts at the transport, its contract with the MinIO suite, fixture options and a counting app client`, ending with the Co-Authored-By line.

### Task 10: The walk: every screen, timed and counted

**Files:**
- Create: `internal/console/perfwalk_test.go`
- Modify: `internal/console/testdata/perf-budgets.txt` (the initial records)
- Modify: `.amadan/test-weights.tsv` (a row for `TestConsoleScreensMeetTheBudget` with its measured seconds)

**Interfaces:**
- Consumes: Tasks 8 and 9 (`perfInventory`, `perfScreenPath`, `loadPerfBudgets`, `perfRecord`, `newConsoleFixtureWith`, `perfLatency`, `s3fake`), `signInPaul`, `newBrowser`.
- Produces (test-only; plan 2 extends `perfTargets` and relies on these names):
  - `type perfTarget struct { Path string; Expect int; Anonymous bool }`
  - `func newPerfFixture(t *testing.T) (*consoleFixture, *perfLatency)`: `newConsoleFixtureWith` with `WithKey: true`, `S3` set to a `perfLatency` (`S3Delay` 25 ms, `HostDelay` 40 ms), `AppClient` from the same `perfLatency`, then the seeds below.
  - `func perfTargets(fx *consoleFixture) map[string][]perfTarget`
  - `type perfScreenTarget struct { Screen string; Target perfTarget; Record *perfRecord }` and `func perfWalkTargets(fx *consoleFixture) []perfScreenTarget`: every screen in `perfInventory`, with `perfTargets`' entries or the default target for a parameter-less screen, and its budgets record; `skip` screens left out. The walk iterates it, and so do plan 2's coverage checks, so nothing walked can escape them.
  - `func perfEnforce() bool`: `os.Getenv("CI") != "" || os.Getenv("AMADAN_CI") != ""`
  - `func TestConsoleScreensMeetTheBudget(t *testing.T)` (not parallel)
  - hooks plan 2 fills: `var perfQuiesce = func(fx *consoleFixture) {}`, called after every request before the call count is read; and `var perfColdReset = func(fx *consoleFixture) {}`, called before a screen's cold request so that it meets a console that has cached nothing for it.
  - `func TestPerfSessionS3Requests(t *testing.T)` and `internal/console/testdata/perf-session-s3.txt`: a scripted session's total S3 request count against a recorded ceiling (below).

Seeds `newPerfFixture` adds on top of the fixture's own (`kass` with `v1`, `v2`, channels `stable` and `canary/x`, routes `kass.carlosapp.dev`, `docs.kass.carlosapp.dev`):

- an invite: `fx.st.CreateInvite(OpsAccountID, "paul@keymail.dev", "paul@keymail.dev", time.Now())` returns the token (`store.go:1352`; used the same way at `server_test.go:685`); signed in as the invited address, `/invite/{token}` answers 200 `confirm_action`;
- a customer fleet `fleet-a` owned by `fx.sqid`: `registry.CreateFleet(registry.Fleet{Name: "fleet-a", Account: fx.sqid, …})` and one `AddFleetBox` through the registry at `fx.regPath`, as `updatesgate_test.go:80-90` does (`openTestReg`, `fleets_test.go:53`), plus a heartbeat with `writeFleetHeartbeat` (`fleets_test.go:648`);
- `seedFleetJSON(t, fx)` (`server_test.go:1629`) so `/fleet` and `/a/{sqid}/fleet` have a snapshot;
- an email sign-in link for `GET /auth/email/link?t=` from the store's `CreateEmailChallenge` if that needs no mailer; otherwise a `skip:` record saying why (an unknown token answers 410, which must not be measured);
- every section a screen renders populated, so a loop over records, environments or boxes actually runs: three instance records for `kass` (one with a gate and one with a rate limit), two config environments each with a store record (`stores/<env>.json`), a mail sender, feature flags, a custom domain claim `shop.example.com` with a cert-warm record, a pipeline, one pending change, two tags and a retention policy, a trashed app `shop-old`, an edges file, a metrics chunk and a status snapshot for two boxes, one log chunk, one error chunk and one analytics day. Seed each through the helper the section's existing test uses (grep the section's test file for its seeding call); write straight into `fx.rel` so seeding is not counted;
- 1,100 snapshot keys under `status/boxes/` aged past the 24-hour horizon (`os.Chtimes` on the `DirStore` files), so every box listing is two pages but no extra `Get`: the walk then sees pagination without the cost of 1,100 reads.

Neutral names only (`shop`, `fleet-a`, `example.com`).

`perfTargets` maps every screen with a path parameter to its paths: `{sqid}` is `fx.sqid`, `{app}` is `kass`, `{host}` is `kass.carlosapp.dev`, `{fleet}` is `fleet-a`, `{token}` the seeded invite, and `GET /a/{sqid}/apps/{app}/settings/{section}` gets one target per key of `appSettingsSections` (derived from the map, so a new section is walked without an edit). A parameter-less screen needs no entry: it gets `{Path: perfScreenPath(screen), Expect: 200}`. Entries are also how a parameter-less screen's status is set. Known today (inventory of 2026-10-25):

| screen | target(s) |
|---|---|
| `GET /{$}` | signed in, `Expect: 302` (landing redirect); and `Anonymous: true`, `Expect: 200` (front page) |
| `GET /auth/signin` | `Anonymous: true`, `Expect: 303` (builds the Keymail URL, makes no call) |
| `GET /auth/confirm` | `Expect: 200` ("link expired" page, no input needed) |
| `GET /auth/cli/tokens` | `Expect: 303` (to `/settings`) |
| `GET /apps`, `GET /apps/{app}` | `Expect: 302` (legacy redirects into the account) |
| `/fleet/architecture` | `Expect: 200` (method-less; GET and HEAD served) |

Every other screen expects 200. Run the walk once and set any status that differs, but never record a 404 or a redirect to sign-in for a screen that has a real page (that means a fixture is missing). Routes no fixture can drive honestly get a `skip:` record instead:

- `GET /auth/callback` and `GET /auth/stepup/callback`: need a live OAuth state and make a token POST to Keymail;
- `GET /auth/cli/whoami`: a bearer-token JSON door, timed in production;
- the method-less POST-only doors `/fleet/economics/scenarios`, `/fleet/economics/bill`, `/fleet/economics/tier`, `/fleet/architecture/refresh`: a GET answers 404 on its first line by design (`economicspass.go:1117`, `:1221`, `:1300`; `archpage.go:117`). (`/api/economics/*` is outside the inventory.)

The walk, per screen in `perfInventory`:

1. Structural checks, which fail always (not only under CI), all reported before anything is measured: a screen with a path parameter and no `perfTargets` entry; a `perfTargets` key or a budgets record naming no screen in the inventory ("stale: delete it"); a `skip` record on a screen that also has targets.
2. A `skip` screen is not requested.
3. An `over` screen: latency disabled; two requests; the call count of the second is printed with its reason as `"%s %s: over (%s): %d S3 and %d host calls warm"`. Its status must still equal `Expect` on both, failed always: `over` exempts a screen from the latency and call thresholds only, never from answering correctly. (Measured without latency so the slow screens cost the test milliseconds, not seconds; Astra round 4, finding 8.)
4. Every other screen: latency enabled; ten requests; the first two discarded. Time to first byte is `httptrace`'s `GotFirstResponseByte` as Rastrillo's `perftest` measures it; each response is read to the end. After each request, wait until the handler has returned (an in-flight counter in the `httptest` handler, as `perftest.screens` does), call `perfQuiesce(fx)`, then read the call delta. Status must equal `Expect`, always failed. Calls: the largest delta over the eight measured requests must not exceed the allowance (0, or `n` from a `calls n:` record), always failed, because counts are deterministic. *(My call: the spec says the test fails only when CI is set; that is applied to timing, which is noisy on a laptop, and not to counts, which are not.)* Time: median of the eight within 150 ms and none over 450 ms, failed only when `perfEnforce()`, printed always. A `deferred` screen is timed and printed but exempt from both the 150 ms rule and the count.
5. Every request the walk makes, cold or warm, of any kind of screen, has its status checked against `Expect`. Before its warm requests, every screen that is not `skip`, `over` or `deferred` gets one **cold** request: `perfColdReset(fx)`, latency on, one request, its time to first byte held to 150 ms (failed only when `perfEnforce()`, printed always). Then latency goes off until `perfQuiesce` returns, so the background loads that cold request started cost the test milliseconds, and back on for the warm requests. Spec §2.6 asks for the first view after a restart within 150 ms, and a screen that is fast only once cached would pass the warm requests alone. A screen that fails the cold request is recorded `over:` like any other. *(Astra round 2, finding 7.)*
6. Print each result with `t.Logf` (`cold`, `median`, `worst`, `calls`). At the end, print the total elapsed time; when `perfEnforce()` and it exceeds 10 s, fail.

Warm-page counts alone cannot show that total S3 use fell: they miss first views, deferred loads and a write's own reads. `TestPerfSessionS3Requests` covers the whole session. On `newPerfFixture`, latency disabled, signed in as Paul, it runs a fixed script and sums every counted S3 request, calling `perfQuiesce` after each step so background loads are included: each of the nine app tab URLs and the settings sections, twice each; the account home, Team, account settings and Trash, twice each; one promote of `v2` to `stable` through the browser form; then Overview and Releases again. The file `testdata/perf-session-s3.txt` holds one line, `<n> <reason>`. The test fails (always, since counts are deterministic) when the total exceeds `n`, and prints the total. This task records today's total as `n`. Plan 2 lowers it.

- [ ] **Step 1: Write the walk test** with the behaviour above and an empty records file (header only). Run it locally without `CI`: `go test ./internal/console/ -run TestConsoleScreensMeetTheBudget -count=1 -v`. Expected: structural failures only for missing fixtures and statuses; fix fixtures and `Expect` values until the only lines left are timing and call-count results.
- [ ] **Step 2: Run with `CI=1`.** Expected: FAIL, listing every screen over 150 ms or over its call allowance. That list is today's slow set.
- [ ] **Step 3: Record each of them** in `perf-budgets.txt` as `over:` with a reason naming what makes it slow, read from the printed call counts and from the spec's §2.4 C table (for example `GET /a/{sqid}/apps/{app} over: Overview reads every channel, the pipeline twice and up to 20 manifests (plan 2)`), `skip:` records for the routes listed above with their reasons, and `deferred: deferred part` for `GET /a/{sqid}/apps/{app}/logs/data`, the Logs tab's existing data endpoint.
- [ ] **Step 4: Run with `CI=1` again.** Expected: PASS, total under 10 s. Record the measured seconds in `.amadan/test-weights.tsv`. Run `TestPerfSessionS3Requests` once with no ceiling file to print today's total, write it to `testdata/perf-session-s3.txt` with the reason `baseline before plan 2, <date>`, and run it again (PASS).
- [ ] **Step 5: Prove the gate bites.** Temporarily delete one `over:` line and confirm `CI=1` fails on that screen; temporarily add a `Get` to `handleFleetMetrics` and confirm the call count fails without `CI`; restore both.
- [ ] **Step 6: Commit** `internal/console/perfwalk_test.go internal/console/testdata/perf-budgets.txt internal/console/testdata/perf-session-s3.txt .amadan/test-weights.tsv`, message `console: CI walk of every screen with latency injection and remote-call counts; today's slow screens recorded as over`, ending with the Co-Authored-By line.

### Task 11: Census, full gate, review and merge

**Files:**
- Create (by the tool): the census overlay and `docs/superpowers/notes/census-proposal-console-perf-1.md`

- [ ] **Step 1: Census card.** `make census-card`. For every changed unit write a CLAIMS line (`<file>:<unit><TAB><what changed, and that no read was added>`). The changes add no read of root-owned state: perf spans, a buffered render, context threading, an S3 HTTP doer wrapper. Then `make census-propose NAME=console-perf-1 CLAIMS=<file>`. Expected: it writes the overlay and the card and reports the census clean. A `reads`, `new`, `removed` or `other` class is a decision for Paul on #280, not an approval.
- [ ] **Step 2: Independent approval.** Give the card and the branch diff against amadan `main` to a reviewer of the other model family (Astra for this Claude-written branch); record each verdict on #280 with the reviewer and the tip.
- [ ] **Step 3: Local gate.** `gofmt -l .` (empty), `go vet ./...`, `go build ./...`, `GOOS=darwin GOARCH=arm64 go build ./...`, `GOOS=windows GOARCH=amd64 go build ./...`, and the targeted runs from Tasks 2 to 10. Then one `-race` run of `go test ./internal/perf/ -race -count=1`.
- [ ] **Step 4: Push, describe, wait for CI.** `amadan branch describe carlos/platform console-perf-1 -body -` (what changed, why, how it was tested, the census approval); `amadan ci status carlos/platform -branch console-perf-1` until exit 0.
- [ ] **Step 5: Squash, re-run CI on the squashed tip, merge** with the `-expect <tip>` form.

### Task 12: Roll and read the real numbers (after merge; needs Paul's go-ahead)

Not a code task. Spec §2.5 step 1: ship and roll this on its own and read flagship's numbers before plan 2 changes anything.

- [ ] **Step 1:** Release and roll in the house order (dev boxes, dev console, check, flagship boxes, flagship console), following the platform release and roll recipes in README and the memory notes. Ask Paul before the flagship console roll.
- [ ] **Step 2:** On flagship, open the four pages in spec §1 "Why" twice each and read `Server-Timing` from the second response (`curl -s -D - -o /dev/null` with a session cookie, or the browser's network panel). Note `app` and each span.
- [ ] **Step 3:** After a day, read the Console speed table on `/fleet/metrics`. Post both readings to the branch's amadan discussion as the "before" numbers plan 2 is judged against.

---

## Self-review

- **Spec coverage.** §2.1: budget, methods, streams, no cold start (Tasks 2, 3); API GETs timed in production but not walked (Task 8 inventory). §2.2: middleware on the console mux (Task 4), `Server-Timing` with `app` and spans (Task 3), spans `db`, `s3`, `box`, `render` at the seams (Tasks 4, 5), grouping by pattern (Tasks 3, 4), throttled warning (Tasks 2, 6), the 2,048 ring and Console speed table (Tasks 2, 7), `Skip` `/healthz` (Task 4). §2.3: walk over every `registerRoute` screen including method-less ones (Tasks 8, 10), production constructor (Tasks 9, 10), latency injection 25 ms and 40 ms (Task 9), warm-cache call counts with default zero and `perf-budgets.txt` reasons (Tasks 8, 10), fixtures for every parameter and failure for a missing one (Task 10), deferred parts listed and exempt (Task 8 grammar, Task 10), fails only under `CI` for timing (Task 10), under 10 s (Task 10). §2.5 steps 1 and 2: Tasks 1 to 10 and 12.
- **Calls that cross plans.** Plan 2 uses `perf.SpanContext`, `perf.TimeDoer`, `Config.Perf`, `Server.PerfGroups`, `Server.PerfBackground`, `TimeS3Store`, `newPerfFixture`, `newConsoleFixtureWith`, `perfTargets`, `perfTarget`, `perfWalkTargets`, `perfQuiesce`, `perfColdReset`, `perfLatency` (`Enable`, `Calls`, `Fake`), `s3fake.Server` (`OnRequest`, `Requests`), `perfRecord`, `loadPerfBudgets`, `TestPerfSessionS3Requests` with `perf-session-s3.txt`, and the `perf-budgets.txt` grammar by these names.
- **Review round 4 (Astra, `CODEX-FINDINGS-CONSOLE-PLANS-R4.md`).** Finding 8: every request's status is checked, `over` included; `over` exempts only latency and call counts (Task 10). Finding 6 (plan 2): `perfWalkTargets` is the one expanded target list (Task 10).
- **Review round 3 (Astra, `CODEX-FINDINGS-CONSOLE-PLANS-R3.md`).** Finding 1: the contract runs from `release_test` with the raw helpers exported only in test builds, so `release → s3fake → release` never forms (Task 9). Finding 6 (plan 2's seam): this plan's `TestRunningTabTimesTheAppHost` and `TestOverBudgetPageIsLogged` run on untracked fixtures, which plan 2 reads inline, so they keep testing request-path instrumentation.
- **Review round 2 (Astra, `CODEX-FINDINGS-CONSOLE-PLANS-R2.md`).** R1 #14: requests are now counted at the HTTP transport against an S3 fake running the production `S3Store` (listing pages including objects a delimiter page skips, change-index requests on writes), Task 9. Finding 7: a cold first request per screen, enforced, Task 10. Finding 8: `TimeDoer`'s span stays open to body EOF or close, Task 3.
- **Review round 1 (Astra, at `e9f42e19`).** Finding 8 (span test ended its spans after the write: Task 3 now ends them first), 14 (listings counted per 1,000-key page and at the HTTP boundary in production; populated sections and paginated box listings seeded; a whole-session S3 ceiling, Tasks 2, 3, 5, 7, 9, 10), 16 (`renderCLI` shares the buffered seam, Task 4).
