# App-reserved headers and private paths at the edge: Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** An app declares request headers and path prefixes that only its private callers may use. carlos-edge deletes those headers and answers 404 for those paths on every request it serves for the app.

**Architecture:** The setting is a bucket object `apps/<acct>/<app>/edge-rules.json`, written by a console endpoint and a `carlos reserved` command. The host pass copies it into a new registry table `app_edge_rules`. `Edge.Reload` compiles the table onto each upstream, and `ServeHTTP` enforces it on the final upstream right after `planDisabledAdmit`. A route whose app has no row yet answers 503 while a host hook fetches the rules.

**Tech Stack:** Go, SQLite registry (`internal/registry`), `release.Store`, `release.ReadGate`, `httputil.ReverseProxy`.

**Spec:** `docs/superpowers/specs/2026-12-04-edge-reserved-rules-design.md` (rev 2, approved by Paul 2026-12-04). Read it before any task.

## Global Constraints

- Rules apply to door callers too. There is no bypass for any request that reaches the check (ruling P1).
- Object key: `release.AppPrefix(acct, app) + "edge-rules.json"`. Body: `{"schema":1,"headers":[...],"paths":[...]}`.
- Limits: 32 header entries, 16 path entries, each ≤128 bytes, no duplicates (case-folded). A header prefix is the entry with a trailing `*`, and needs at least 4 characters before the `*`.
- Refused headers. Exact names: `Host`, `Content-Length`, `Content-Type`, `Transfer-Encoding`, `Connection`, `Upgrade`, `TE`, `Trailer`, `Forwarded`, `X-Real-IP`. Prefixes: `X-Forwarded-`, `Carlos-`, `X-Carlos-` (this covers `geoip`'s `X-Carlos-Geo-*`).
- Header matching folds case and folds `_` to `-`, as `stripVisitorHeaders` does (`internal/edge/devboxfront.go:105`).
- Path entries start with `/`, are not `/` alone, and equal their own `path.Clean`. Matching runs on `path.Clean(r.URL.Path)`, lower-cased, at a `/` boundary.
- A failed or garbled read never removes or weakens a row. Only a confirmed absence, or a valid object, replaces one.
- No new steady-state S3 requests while the change index is armed (Paul, 2026-10-25).
- The pending answer is `Unavailable(w, "edge-rules-pending", "temporarily busy", 1)` with `Cache-Control: no-store`. The private-path answer is `http.Error(w, "404 page not found", 404)` with `Cache-Control: no-store`. Neither adds new visitor-facing copy.
- Every string the CLI prints, including the console error bodies the CLI relays, goes through the copy-review skill before it is written into code. No em dashes, and CLI lines are lower case.
- Commit subjects are under 80 characters. Never run `git worktree prune`, and never create or remove worktrees.
- Unix-socket tests: run them with `TMPDIR=/tmp/g` (`mkdir -p /tmp/g` first) so socket paths fit. Run only the changed packages with `-run` locally. CI runs the full suite.

**Erratum to spec §2:** clearing the rules writes the object with both lists empty. It does not delete the object. Deletes are denied on some store roles (the 2026-09-09 lease outage), and an empty object reads the same as an absent one in §3's table.

## Review Focus

1. **Odd header spellings** (`x_tito_auth_user`, `X-TITO-PARTNER-BRAND`, the same header repeated, and a reserved header sent as a trailer) are all stripped. Tests: Task 1 `TestStripFoldsCaseAndUnderscore`, Task 3 `TestEdgeRulesStripTrailers`.
2. **Every spelling of a private path** (`/__Internal/`, `/%5f%5finternal/x`, `/a/..//__internal`, `//__internal`, with a query string, by `HEAD` and `OPTIONS`) gets 404, and `/__internals` does not. Tests: Task 1 `TestPrivatePathSpellings`, Task 3 `TestEdgeRulesPrivatePathEndToEnd`.
3. **A WebSocket upgrade** to a private path, or carrying a reserved header, gets the same treatment, because the check runs before the upgrade branch. Test: Task 3 `TestEdgeRulesUpgradeRequest`.
4. **A private-path request to a hibernated instance never wakes it.** Test: Task 3 `TestEdgeRulesPrivatePathDoesNotWake`.
5. **An app with an empty rules row** sees byte-identical requests to today, and a registry with no rows fingerprints exactly as before. Tests: Task 3 `TestEdgeRulesEmptyRowIsTransparent`, Task 2 `TestFingerprintUnchangedWithoutEdgeRules`.

---

### Task 1: `internal/edgerules` package (grammar, validation, matching)

**Files:**
- Create: `internal/edgerules/edgerules.go`
- Test: `internal/edgerules/edgerules_test.go`

**Interfaces:**
- Produces:
  - `const Schema = 1`, `MaxHeaders = 32`, `MaxPaths = 16`, `MaxEntryBytes = 128`, `MinPrefixLen = 4`.
  - `type Rules struct { Schema int "json:\"schema\""; Headers []string "json:\"headers\""; Paths []string "json:\"paths\"" }`
  - `func Key(acct, app string) string`, which is `release.AppPrefix(acct, app) + "edge-rules.json"`.
  - `func KeyFor(key string) (acct, app string, ok bool)`, the inverse of `Key`. It needs exactly four segments, `release.ValidApp(app)`, and the file name `edge-rules.json`.
  - `func Valid(r Rules) error`. It covers every Global Constraints refusal, and its error message names the offending entry.
  - `func Normalize(r Rules) Rules`. It lower-cases paths, canonicalizes header case with `textproto.CanonicalMIMEHeaderKey` (keeping a trailing `*`), and sets `Schema` to 1.
  - `func Parse(body []byte) (Rules, error)`. It unmarshals, refuses `Schema != 1` with `ErrSchema`, then calls `Valid`.
  - `func (r Rules) Empty() bool`
  - `type Matcher struct` (unexported fields), `func Compile(r Rules) *Matcher` (input must be valid), `func (m *Matcher) StripHeaders(h http.Header)`, and `func (m *Matcher) PrivatePath(urlPath string) bool`.
  - `var ErrSchema = errors.New("edgerules: unsupported schema")`

- [ ] **Step 1: Write failing tests**
  - `TestValidRefusals` is table-driven. Each of these returns an error naming the entry: `"Host"`, `"x-forwarded-for"`, `"X-Forwarded-*"`, `"X-Carl*"`, `"carlos-visitor-login"`, `"X-Carlos-Geo-Country"`, `"X-*"` (under 4 before `*`), `"Bad Header"` (not a token), `"*"`, a 129-byte name, 33 headers, a duplicate differing only in case, `"/"`, `"__internal"` (no slash), `"/a/../b"` (not clean), `"/x/"` (not clean), 17 paths. Valid: `{"X-Tito-Auth-*","X-Tito-Partner-Brand"}` with `{"/__internal"}`.
  - `TestStripFoldsCaseAndUnderscore`: the rules `X-Tito-Auth-*` and `X-Tito-Partner-Brand` delete `X-Tito-Auth-User`, `x_tito_auth_user`, `X-TITO-PARTNER-BRAND` and `X_Tito_Partner_Brand`. They keep `X-Tito-Pay-Now` and `X-Tito-Authx`. (`X-Tito-Auth-` is the prefix, so `X-Tito-Authx` does not match.)
  - `TestPrivatePathSpellings`: `/__internal` blocks `/__internal`, `/__internal/`, `/__internal/canonical-host`, `/__INTERNAL/x`, `//__internal/x`, `/x/../__internal/x`, and `/__internal/../__internal/x`. The test passes these as already-decoded `URL.Path` values, so `/%5f%5finternal` arrives as `/__internal`. It does not block `/__internals`, `/x/__internal` or `/`.
  - `TestParseSchema`: `{"schema":2}` gives `ErrSchema`. Garbage JSON is an error. `{"schema":1}` parses to `Empty()`.
  - `TestKeyRoundTrip`: `KeyFor(Key("abc","shop"))` returns `"abc","shop",true`. `KeyFor` rejects `apps/abc/shop/x/edge-rules.json` and `apps/abc/shop/edge-rules.json.bak`.

- [ ] **Step 2: Run them and see them fail.** Run `go test ./internal/edgerules/ -count=1`. Expected: a build failure, because nothing is defined yet.
- [ ] **Step 3: Implement.** In `PrivatePath`, run `p := strings.ToLower(path.Clean("/" + urlPath))` once, and a prefix matches when `p == pre || strings.HasPrefix(p, pre+"/")`. In `StripHeaders`, fold each key with `strings.ReplaceAll(key, "_", "-")` plus `strings.EqualFold` against exact names, and use a case-folded `HasPrefix` for prefixes. Check overlap for refusals in both directions: an entry prefix that covers a protected name, or that a protected prefix covers.
- [ ] **Step 4: Run them and see them pass.** Run `go test ./internal/edgerules/ -count=1`. Expected: PASS.
- [ ] **Step 5: Commit.** Message: `edgerules: grammar, validation and matching for app edge rules (#1689)`

---

### Task 2: Registry table `app_edge_rules`

**Files:**
- Modify: `internal/registry/registry.go`. Add a migrator to the chain at `:929-950`, accessors, a Fingerprint section near `link_channels` at `:4396`, and a `SnapshotFingerprint` section at `:4522` if that function hashes tables.
- Modify: `internal/registry/remote_dispatch.go` (cases and request fields) and `internal/registry/remote.go` if a sentinel crosses the wire.
- Create: `internal/registry/edgerules.go` (the accessors and the migrator).
- Test: `internal/registry/edgerules_test.go`

**Interfaces:**
- Produces:
  - `type EdgeRulesRow struct { Account, App string; Rules []byte; Unconfirmed bool }`
  - `func (r *Registry) ListEdgeRules() ([]EdgeRulesRow, error)`
  - `func (r *Registry) SetEdgeRules(row EdgeRulesRow) error`. This is an upsert. When `Rules` and `Unconfirmed` both equal the stored row, it writes nothing.
  - `func (r *Registry) DeleteEdgeRules(account, app string) error`
  - DDL: `CREATE TABLE IF NOT EXISTS app_edge_rules (account TEXT NOT NULL, app TEXT NOT NULL, rules BLOB NOT NULL, unconfirmed INTEGER NOT NULL DEFAULT 0, updated_at INTEGER NOT NULL, PRIMARY KEY(account, app))`

- [ ] **Step 1: Write failing tests**
  - `TestEdgeRulesRoundTrip`: set two rows, list both, delete one, list one.
  - `TestEdgeRulesSetUnchangedIsNoop`: setting the same row twice leaves `updated_at` unchanged and `Fingerprint()` equal.
  - `TestFingerprintUnchangedWithoutEdgeRules`: the fingerprint of a registry with routes and no edge-rules rows equals the fingerprint computed with the section code absent. Mirror `TestFingerprintsUnchangedWithoutRateLimit` (`ratelimit_fingerprint_test.go:14`).
  - `TestFingerprintMovesOnEdgeRulesChange`: the fingerprint changes when a row is added, when `Rules` changes, and when `Unconfirmed` flips.
  - `TestRemoteEdgeRules`: the round trip through the remote client, the pattern of `TestRemoteSetRateLimit` (`ratelimit_column_test.go:100`).
- [ ] **Step 2: Run them and see them fail.** Run `go test ./internal/registry/ -run 'EdgeRules' -count=1`.
- [ ] **Step 3: Implement.** Write the fingerprint section marker only when at least one row exists. Hash `account`, `app`, `rules` and `unconfirmed`, not `updated_at`. Each public method opens with the `if r.remote != nil` branch, as `SetRateLimit` does at `registry.go:2822`.
- [ ] **Step 4: Run them and see them pass.** Run `go test ./internal/registry/ -run 'EdgeRules|Fingerprint|Remote' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit.** Message: `registry: app_edge_rules table with fingerprint and remote calls (#1689)`

---

### Task 3: Edge enforcement

**Files:**
- Create: `internal/edge/edgerules.go`
- Modify: `internal/edge/edge.go`. Add the `upstream` fields at `:615`, the `Edge` field, the `Reload` load before the route loop (`:1171`), the upstream build at `:1492`, and the `ServeHTTP` call right after `planDisabledAdmit` (`:2717-2719`).
- Test: `internal/edge/edgerules_test.go`

**Interfaces:**
- Consumes: Task 1's `edgerules.Parse`, `Compile`, `*Matcher`, and Task 2's `(*registry.Registry).ListEdgeRules`.
- Produces:
  - `func (e *Edge) EnableEdgeRules(missing func(account, app string))`. It arms enforcement, then calls `e.Reload()` so the upstreams carry rules before the first request. A nil `missing` is allowed.
  - New `upstream` fields: `rules *edgerules.Matcher` and `rulesPending bool`.
  - `func (e *Edge) edgeRulesAdmit(w http.ResponseWriter, r *http.Request, up upstream) bool`

**Behaviour:**
- Unarmed: `Reload` never reads the table, both fields stay zero, and `edgeRulesAdmit` returns true.
- Armed: every route with `App != ""` and `Kind != "status"` gets the matcher for `release.RouteAccount(rt) + "/" + rt.App`.
  - A row that fails `Parse` counts as no row: log it once per reload.
  - With no row, `rulesPending = true`. After `e.upstreams.Store(...)`, `Reload` calls `missing(acct, app)` once per pending pair, outside any lock.
- Aliases, path routes and platform aliases copy the upstream struct. The test for path routes must show that the matcher used belongs to the **target** route's app.
- `edgeRulesAdmit` runs in this order:
  1. If `up.rulesPending`, set `Cache-Control: no-store`, call `MarkAnswered(r)`, then `Unavailable(w, "edge-rules-pending", "temporarily busy", 1)`, and return false.
  2. If `up.rules.PrivatePath(r.URL.Path)`, set `Cache-Control: no-store`, call `MarkAnswered(r)`, then `http.Error(w, "404 page not found", http.StatusNotFound)`, and return false.
  3. Otherwise, run `StripHeaders` on `r.Header` and `r.Trailer`. If the body is not `http.NoBody`, wrap it in a reader that runs `StripHeaders(r.Trailer)` again at `io.EOF`, the same shape as `devboxTrailerBody`. Return true.

- [ ] **Step 1: Write failing tests.** Use a real registry (`openReg`), a unix-socket echo backend that writes the request's headers, trailers and path back (as `frontSocketBackend` does in `devboxfront_test.go:270`), `New(reg, nil)`, `EnableEdgeRules`, and `httptest.NewServer(e)`. Rows are written with `reg.SetEdgeRules`, followed by `e.Reload()`.
  - `TestEdgeRulesStripHeaders`: the rules `X-Tito-Auth-*` and `X-Tito-Partner-Brand`. The backend sees neither `X-Tito-Auth-User` nor `x_tito_auth_user`, and does see `X-Tito-Pay-Now`.
  - `TestEdgeRulesStripTrailers`: a chunked POST with trailer `X-Tito-Auth-User`. The backend's trailer map lacks it. Copy the shape of `frontTrailerRequest` (`devboxfront_test.go:539`).
  - `TestEdgeRulesPrivatePathEndToEnd`: `GET` and `HEAD` to `/__internal/canonical-host`, `/__INTERNAL/x` and `/%5f%5finternal/x` all get 404, `Cache-Control: no-store`, and zero backend hits. `/__internals` reaches the backend.
  - `TestEdgeRulesDoorCaller`: the same request through the door path (follow the door tests' setup in `door_test.go`) is stripped and 404'd too.
  - `TestEdgeRulesPathRouteUsesTargetApp`: host `shop.example.com` (app `site`, no rules) has a path route `/api` to app `api`, whose rules make `/api/__internal` private. Then `/api/__internal` gets 404 and `/__internal` on `site` reaches `site`. Path routes match on the first segment, so put the private prefix under the routed segment.
  - `TestEdgeRulesUpgradeRequest`: a WebSocket upgrade to `/__internal` gets 404, and an upgrade carrying `X-Tito-Auth-User` arrives without it.
  - `TestEdgeRulesPrivatePathDoesNotWake`: a hibernating route with an activator stub. A `/__internal` request gets 404, and the activator is never called.
  - `TestEdgeRulesEmptyRowIsTransparent`: with an empty row, the backend sees exactly the header set it sees when unarmed.
  - `TestEdgeRulesPending`: armed, a route with no row gets 503, `Retry-After: 1`, `Cache-Control: no-store`, and `X-Carlos-Answer: edge-rules-pending`. The `missing` hook is called with `(acct, app)`. After a row is set and `Reload` runs, the route serves.
  - `TestEdgeRulesRestart`: a registry already holding a row, then a fresh `New` plus `EnableEdgeRules`. The first request is already enforced.
  - `TestEdgeRulesUnarmed`: with rows present and `EnableEdgeRules` never called, nothing is stripped, no 503, no 404.
- [ ] **Step 2: Run them and see them fail.** Run `mkdir -p /tmp/g && TMPDIR=/tmp/g go test ./internal/edge/ -run 'EdgeRules' -count=1`.
- [ ] **Step 3: Implement** as described under Behaviour.
- [ ] **Step 4: Run them and see them pass,** plus the guards. Run `TMPDIR=/tmp/g go test ./internal/edge/ -run 'EdgeRules|Unavailable|Door|Path' -count=1`. Expected: PASS. `unavailable_guard_test.go` must accept the new site.
- [ ] **Step 5: Commit.** Message: `edge: enforce app reserved headers and private paths (#1689)`

---

### Task 4: Store door "absent" mark for edge-rules keys

**Files:**
- Modify: `internal/edge/storedoor.go`. Add `edgeRulesRead(sqid, key string) bool` beside `appPolicyRead` (`:733`), and set the mark when `appPolicyRead(sqid, key) || edgeRulesRead(sqid, key)` (`:247`). Also set it on the streaming GET path, if that path has its own missing branch (see `storedoor_stream_test.go:120,328`).
- Modify: `internal/fleetapi/fleetapi.go:204`. `notFound` treats `edgerules.KeyFor(key)` keys like app-policy keys: absent only when marked, and `release.ErrRefused` otherwise.
- Test: `internal/edge/storedoor_test.go`, `internal/fleetapi/fleetapi_test.go`

**Interfaces:**
- Consumes: Task 1's `edgerules.KeyFor`.
- Produces: on a fleet box, reading a missing edge-rules key through the door returns `os.ErrNotExist` when the door is new, and `release.ErrRefused` when the door is old or the read was refused.

- [ ] **Step 1: Write failing tests**
  - `TestStoreDoorMarksAbsentEdgeRules`: the box's own `apps/<sqid>/<app>/edge-rules.json`, missing, gets 404 with `Carlos-Store-Absent: 1`. Another account's key gets a 404 with no mark. `apps/<sqid>/<app>/other.json` gets no mark.
  - `TestEdgeRulesThroughTheDoor`: through the door, a present key gives its body, and a missing key gives `errors.Is(err, os.ErrNotExist)`.
  - `TestEdgeRulesRefusalFromAnOldDoorIsNotAbsence`: an unmarked 404 gives `errors.Is(err, release.ErrRefused)`. Mirror `TestPolicyRefusalFromAnOldDoorIsNotAbsence` (`fleetapi_test.go:473`).
- [ ] **Step 2: Run them and see them fail.** Run `TMPDIR=/tmp/g go test ./internal/edge/ ./internal/fleetapi/ -run 'EdgeRules|StoreDoorMarks|Policy' -count=1`.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run them and see them pass.** Same command. Expected: PASS, including the existing app-policy tests.
- [ ] **Step 5: Commit.** Message: `storedoor: mark absent edge-rules objects for fleet boxes (#1689)`

---

### Task 5: Host pass and missing-rules fetcher

**Files:**
- Create: `internal/host/edgerules_pass.go`
- Modify: `internal/host/changeindex.go:528` (call it beside `telemetryPass` in `(*passLegs).run`), `internal/host/instancesfloor.go:86` (beside `telemetryPass`), and `internal/host/agent.go`, in the ready hook near `armEdgeAssetCache` (`:1468`).
- Test: `internal/host/edgerules_pass_test.go`

**Interfaces:**
- Consumes: Task 1 (`Key`, `Parse`, `Normalize`), Task 2's registry methods, Task 3's `EnableEdgeRules`, and Task 4's error contract.
- Produces:
  - `func edgeRulesPass(ctx context.Context, s release.Store, reg *registry.Registry)`
  - `func readEdgeRules(ctx context.Context, s release.Store, reg *registry.Registry, acct, app string) error`
  - `type edgeRulesFetcher struct` with `func newEdgeRulesFetcher(s func() release.Store, reg *registry.Registry) *edgeRulesFetcher` and `func (f *edgeRulesFetcher) Missing(account, app string)`
  - `edgeRulesGate`: a process-level `*release.ReadGate` rebuilt when `armedChangeWatch` changes, the same shape as `currentTelemetryReads` (`telemetry_pass.go:130`).

**Behaviour of `readEdgeRules`** (the spec §3 table):
- A valid object → `SetEdgeRules{Rules: normalized JSON, Unconfirmed: false}`. An empty object counts as valid.
- `os.ErrNotExist` → `SetEdgeRules{Rules: {"schema":1,"headers":[],"paths":[]}, Unconfirmed: false}`.
- `release.ErrRefused`:
  - If a row exists, keep it and return the error.
  - If not, set the empty rules with `Unconfirmed: true`, log `agent: edge rules <acct>/<app>: store door cannot confirm absence; serving without rules until it can`, and return the error.
- An invalid object, `ErrSchema`, or any other error → keep the row, log, and return the error.

**Behaviour of `edgeRulesPass`:**
- Walk the distinct `(release.RouteAccount(rt), rt.App)` pairs over `reg.List()`, skipping status routes and an empty `App`.
- For each pair, `gen, due := gate.Due(scope, now)`. Read when there is no row, when the row is `Unconfirmed`, or when `due`. Then call `gate.Mark(scope, gen, now, err == nil)`.
- Afterwards, `DeleteEdgeRules` every row whose pair has no route.
- A pass that can't list routes changes nothing.

**Behaviour of `edgeRulesFetcher.Missing`:**
- It deduplicates in-flight pairs and runs `readEdgeRules` in a goroutine with a 10 s timeout.
- When the store func returns nil (store not open yet), it does nothing. The next pass fills the row.

**Wiring:** in the ready hook, `e.EnableEdgeRules(fetcher.Missing)`, with a store getter that returns the store `passLegs` uses. Region boxes and fleet boxes both arm it. Devbox, standalone `carlos edge` and `ServeLinked` don't run this hook, so they stay unarmed. Check that, and say in the commit body which file proves it.

- [ ] **Step 1: Write failing tests** with a `release.DirStore` and a real registry (`telemetryRoutes`, `readgate_test.go:362`).
  - `TestEdgeRulesPassTable`: one subtest per §3 row: present, absent, invalid (row kept), schema 2 (row kept), read error from a failing store (row kept), and an app with no routes (row deleted).
  - `TestEdgeRulesRefusedWithoutRow`: a store returning `release.ErrRefused` and no row gives `Unconfirmed: true` with empty rules. The next pass with the object present replaces it with `Unconfirmed: false`.
  - `TestEdgeRulesRefusedKeepsRow`: an existing real row plus `ErrRefused` keeps the row unchanged.
  - `TestEdgeRulesPassRequestBudget`: use `newCICountingStore` (`changeindex_test.go:29`), an armed watch (restore it in a cleanup), `pollWatch` and `newGateClock`.
    - Two apps, first pass: exactly one `Get` per key.
    - Second quiet pass: zero `Get`.
    - After a `Put` to app A's scope and `pollWatch`: one `Get` for A's key, zero for B's.
  - `TestEdgeRulesFetcherFillsRow`: `Missing("abc","shop")` writes the row within 2 s. Two concurrent calls for the same pair give one store `Get`.
- [ ] **Step 2: Run them and see them fail.** Run `TMPDIR=/tmp/g go test ./internal/host/ -run 'EdgeRules' -count=1`.
- [ ] **Step 3: Implement** as described above.
- [ ] **Step 4: Run them and see them pass.** Run `TMPDIR=/tmp/g go test ./internal/host/ -run 'EdgeRules|Telemetry|InstancesFloor' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit.** Message: `host: copy app edge rules into the registry and arm the edge (#1689)`

---

### Task 6: Console endpoint

**Files:**
- Create: `internal/console/apiedgerules.go`
- Modify: `internal/console/routedecls.go` (two rows beside the telemetry rows at `:771-774`), `internal/console/linkedpolicy.go` (classify them the same way as the telemetry rows at `:202-203`), and the census inventory in `internal/provision`. That means a new `censusEntry` for the handler's store write, in a new `edge_rules_census_test.go` layered on the current head the way `probe_burst_limit_census_test.go` is.
- Test: `internal/console/apiedgerules_test.go`

**Interfaces:**
- Consumes: Task 1 (`Key`, `Parse`, `Valid`, `Normalize`).
- Produces:
  - `GET /api/cli/apps/{account}/{app}/edge-rules` → 200 with a `Rules` body, plus the `ETag` response header. When the object is absent, the body is `{"schema":1,"headers":[],"paths":[]}` and the ETag is empty.
  - `PUT /api/cli/apps/{account}/{app}/edge-rules`, with a `Rules` body of at most 16 KiB.
    - It needs either `If-Match: <etag>` (replace-only) or `If-None-Match: *` (create-only). With neither, it answers 428.
    - It answers 400 with `Valid`'s message, 412 on a CAS conflict, and 200 with the stored body and the new `ETag`.
    - Empty lists are stored as an empty object (the Erratum above).
  - Both use `telemetryGate` (`apierrors.go:107`): Operate only, owner authority, and an app's own token is refused. Routes are `Kind: kindCLI, Allow: svcrole.Allow(svcrole.Operate)`.

- [ ] **Step 1: Write failing tests**
  - `TestEdgeRulesGetAbsent`: 200 with an empty body and an empty ETag.
  - `TestEdgeRulesPutCreateThenReplace`: `If-None-Match: *` creates. A second create gives 412. A replace with the returned ETag succeeds. A stale ETag gives 412.
  - `TestEdgeRulesPutValidates`: `"Host"` gives 400, with a message containing `Host`.
  - `TestEdgeRulesPutNeedsPrecondition`: 428.
  - `TestEdgeRulesPutNormalizes`: `"/__INTERNAL"` is stored as `/__internal`, and `x-tito-auth-*` as `X-Tito-Auth-*`.
  - `TestEdgeRulesAppTokenRefused`: the app's own service token gets the same refusal `telemetryGate` gives.
  - `TestEdgeRulesWriteBumpsAppScope`: with the change index enabled on the test store, a `PUT` moves the `apps/<a>/<b>` generation.
- [ ] **Step 2: Run them and see them fail.** Run `go test ./internal/console/ -run 'EdgeRules|LinkedPolicy' -count=1`.
- [ ] **Step 3: Implement.** The store `Put` carries `ifMatch`, with `""` meaning create-only, mapping `release.ErrCASConflict` to 412.
- [ ] **Step 4: Run them and see them pass,** plus the census. Run `go test ./internal/console/ -run 'EdgeRules|LinkedPolicy|Route' -count=1 && go test ./internal/provision/ -run 'Census' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit.** Message: `console: GET and PUT an app's edge rules (#1689)`

---

### Task 7: `carlos reserved` CLI, copy-reviewed

**Files:**
- Create: `reserved_cli.go` (repo root, package `main`), `approved_edge_rules_copy_test.go`, and `docs/superpowers/plans/2026-12-04-edge-reserved-rules-copy.md` (the copy record, IDs `ER-<n>`).
- Modify: `commands.go` (register beside `raw("protection", ...)` at `:167`), `apimode.go` (session helpers), `commands_test.go:61` (`TestTopLevelWordsUnchanged`), and `testdata/clireg-golden.jsonl`.
- Test: `reserved_cli_test.go`

**Interfaces:**
- Consumes: Task 6's endpoint and Task 1's `Rules`.
- Produces:
  - `func reservedCommand() clireg.Node`, modelled on `ratelimitCommand()` (`ratelimit_cli.go:82`), with `show`, `set` and `clear` children and a usage fallback.
  - `func (s *apiSession) edgeRulesGet(ctx context.Context, a apiAcct, app string) (edgerules.Rules, string, error)`
  - `func (s *apiSession) edgeRulesPut(ctx context.Context, a apiAcct, app string, r edgerules.Rules, etag string) (string, error)`. An empty `etag` sends `If-None-Match: *`.

**Behaviour:**
- `show [--app] [--account|--account-id]` prints the headers and paths, one per line under two labels. The output says boxes pick up a change within about 6 minutes.
- `set` takes `--header H` (repeatable) and `--path P` (repeatable). It replaces only the lists whose flag was given, and needs at least one flag. It does GET, merge, then PUT with the ETag, retrying up to 3 times on 412.
- `clear` empties both lists.
- Console errors are printed from `apiErrorFromBody`.

- [ ] **Step 1: Run copy review.** Invoke the copy-review skill on every string `reserved_cli.go` will print: usage, labels, the propagation note, the confirmations, the "nothing to set" refusal, the retry-exhausted error, and the console error bodies from Task 6 that the CLI relays. Run it from `~/amadan.net/carlos/copy-edge-reserved-rules/`, per the copy-review location memory. Apply Paul's edits verbatim to the copy record. **Stop and wait for the review. No string goes into code before it.**
- [ ] **Step 2: Write failing tests**
  - `reserved_cli_test.go` runs against an `httptest` console stub. Show prints the record's approved lines. `set --path /__internal` on an existing header list keeps the headers. A 412 then 200 succeeds. Three 412s print the approved retry error. `clear` sends empty lists with the ETag. `set` with no flags prints the approved refusal and exits non-zero.
  - `approved_edge_rules_copy_test.go`: record completeness, no em dash, and built copy approved and applied. Copy the structure of `approved_edge_protect_copy_test.go`, using the helpers in `approved_moves_copy_test.go`.
- [ ] **Step 3: Run them and see them fail.** Run `go test . -run 'Reserved|EdgeRulesCopy|TopLevelWords|Golden' -count=1`.
- [ ] **Step 4: Implement,** register the command, and update `TestTopLevelWordsUnchanged` and the golden file. Regenerate the golden with the flag its test documents.
- [ ] **Step 5: Run them and see them pass.** Same command. Expected: PASS.
- [ ] **Step 6: Commit.** Message: `cli: carlos reserved shows and sets an app's edge rules (#1689)`

---

### Task 8: Branch gate and review

- [ ] **Step 1:** Run `gofmt -l .` (expected: no output) and `go vet ./internal/edgerules/ ./internal/registry/ ./internal/edge/ ./internal/host/ ./internal/console/ ./internal/fleetapi/ .`. Also run `GOOS=darwin go build ./... && GOOS=windows go build ./...`, since CI cross-builds.
- [ ] **Step 2:** Push the branch, then check CI with `amadan ci status carlos/platform -branch edge-reserved-rules-1689`. CI runs the full suite. Fix anything red before review.
- [ ] **Step 3:** Run one whole-branch Astra review (the session model is Opus) against the spec, with a brief following `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`. Tasks 3, 4 and 5 touch a security gate and the cache path, so the brief names them as the focus. Round budget: stop at the first round with no P1, and a fourth round needs Paul.
- [ ] **Step 4:** Update the branch description and handoff, and end with "say merge".

**After merge (not this branch):**
1. Release, then roll to dev.
2. On dev, the witness is an echo app with rules set. `curl -H 'X-Tito-Auth-User: x'` shows the header gone, and `/__internal` returns 404.
3. Titogo sets its rules on flagship.
4. `GET https://compose-from-canary.go.tito.io/__internal/canonical-host` returning 404 is the done line.
