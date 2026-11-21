# Path Routes Across Boxes Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A path route's prefix reaches its target route on any box of the deployment, whichever box the request arrives on, with one hop at most.

**Architecture:** Every box derives every path-routed host's `route_paths` rows. The ingress box selects the prefix itself (local map, or a new remote map for hosts it does not serve), validates front and target in one place, and either serves a local target or makes one signed backhaul to the target's box with wire `Host` unchanged and every holder/HA decision keyed on the target. The receiving box re-selects and serves only a local answer.

**Tech Stack:** Go; SQLite registry (`internal/registry`); edges files in the bucket (`internal/host`, `internal/edge/homemap.go`); edge proxy (`internal/edge`).

**Spec:** `docs/superpowers/specs/2026-11-19-path-routes-across-boxes-design.md` (rev 5, approved by Paul 2026-11-19). Read it first; section numbers below are its.

**Plan history.** Rev 1 reviewed by Astra (`docs/superpowers/reviews/ASTRA-FINDINGS-path-routes-across-boxes-plan-R1.md`: 4 P1, 7 P2, 1 P3). Rev 2 answers each: P1-1 one validated selection (Task 6), P1-2 selection before admission (Task 8), P1-3 owner in the front mark (Tasks 6, 8), P1-4 same-box eligibility kept (Global Constraints, Tasks 3, 6), P2-5 pinned requests (Task 6), P2-6 one atomic snapshot (Task 5), P2-7 benchmark boundaries (Tasks 1, 5, 13), P2-8 harness addresses (Task 8), P2-9 test matrix and guard (Tasks 4, 6, 8, 9, end), P2-10 interfaces (Tasks 5, 8, 10), P2-11 census (Task 13), P3-12 (Task 12). Rev 2 reviewed (`...-plan-R2.md`: 4 P1, 3 P2). Three families repeated, so rule 2 applied and Paul chose its third option (2026-11-20): **one selection entry point**, enforced by the existing structural guard; case 1 is today's code plus one guard; the arrived-hop fallback is settled inside selection (Task 6). The new families are fixed directly: a remote selection is dispatched before any front HA step (Tasks 8, 9), and the pre-roll check reads published maps, not derived rows (Task 12's `pathmapcheck`, Task 13). Rev 3 reviewed (`...-plan-R3.md`: 3 P1, 1 P2, 1 P3); Paul chose to fix and build without a fourth plan round (2026-11-20). Rev 4: an explicit `LocalTarget` outcome for HA and login (R3 P1-1), all five `selectUpstream` callers and exact guard allowlists (R3 P1-2), a fail-closed claim inventory in `pathmapcheck` (R3 P1-3), `pathMatch` as an `Edge` method over the demo-aware lookup (R3 P2-4), matrix names (R3 P3-5).

## Global Constraints

- One hop, ever: no code path may forward a verified hop (`hopVerified(ctx)`) onward. Existing guards in `backhaul`/`backhaulTo` stay first in their functions.
- No new hop header. The receiving box re-selects from `Host` and path.
- A target must be in the claim's account on every box (09-02 rule, spec §5.3).
- The matcher stays the 09-02 one: first segment, cleaned form then raw form, cleaned wins, one hop of indirection. One implementation, shared by the local and remote maps.
- **Two eligibility rules, never mixed.** *Same-box* (case 1: the front and the target are both local): **today's `lookupUpstreamPath` answer, unchanged, plus one guard**: the target entry is refused when it is an attached alias (`alias && !platformAlias`) or its route's account differs from the front entry's route account. Platform-alias targets and every route kind (`service` included) keep working. *Cross-box* (cases 2 and 3): `PathFront` for the front, `PathTarget` for the target.
- **One selection entry point.** `selectUpstream` is the only function that chooses a request's upstream, for the main dispatch and for the login re-selection alike. Its pinned branch stays first. `TestSelectUpstreamIsTheOnlySite` is extended so the new selection functions and the routing table's remote map can only be reached from it.
- `PathTarget(rt)`: `rt.Status == "ready"`, `rt.Kind` is `instance` or `static`, and not `IsForward()`, `IsDemo()` or `IsSidecar()`. `PathFront(rt)`: `rt.Kind` is `instance` or `static`, not `IsForward()`, `IsDemo()` or `IsSidecar()`. HA changes neither.
- No `path-hops-1` capability and no roll gate (spec §8, Paul's cut).
- New edges-file fields are additive and `omitempty`: `route_account`, `route_app`, `path_front`, `path_target`. Absent reads as false/empty.
- Door calls never select across boxes (cases 2 and 3), and a door-marked hop never takes a remote-map answer.
- Cost budget (spec §6): at 10 hosts × 10,000 prefixes, the reconcile pass's path section, one `Fingerprint` and one `Reload` each under 100 ms on a dev box; an unchanged republish writes zero rows.
- Code health (AGENTS.md "Writing Go here"): `internal/edge/edge.go` is past 3,000 lines and `ServeHTTP` past 300, so neither may grow. New edge code goes in new files (`pathremote.go`, `pathselect.go`, `pathhop.go`); `ServeHTTP` gains calls, not bodies, and loses at least as many lines as it gains (extract existing blocks if needed). Run `make code-health` before pushing.
- Tests wait on signals, never `time.Sleep`. Errors compared with `errors.Is`/`errors.As`. Tests in `internal/edge` that read the standard log use `captureLog`.
- Local runs are targeted only: `go test ./internal/<pkg>/ -run '<Names>' -count=1`. No full suites, no `-race` loops locally (CI runs them on amadan). `gofmt -l .` clean. `GOOS=darwin go build ./...` and `GOOS=windows go build ./...` once before handoff.
- User-facing copy (the gate refusal; log lines are not copy) goes through the copy-review skill before it is written into a file.

## Review Focus

1. **A wildcard catch-all whose primary has a prefix map, hit for another account's exact hostname homed elsewhere.** Expect the ownership block to send it to the exact name's box, never the wildcard's prefix target. Test in Task 8.
2. **Sender and receiver maps disagree for a few seconds after a republish** (prefix moved from T1 on box B to T2 on box C). Expect the receiver to answer `staleHopRefusal` or serve its own local answer, never forward. Test in Task 8.
3. **A path-routed host that is also a regional name on some box.** Expect no remote map and no cross-box selection for it. Test in Task 5.
4. **A target route that exists but is not ready on its box.** Expect today's fall-through (host's route / backhaul to host's home), not a 502. Test in Task 6.
5. **`/paulca/../bob` and `//paulca/x` on a host this box does not serve.** Expect the same selection the home box makes (both spellings, cleaned wins). Test in Task 6.

---

### Task 1: Diff the path writes, and the cost benchmarks

**Files:**
- Modify: `internal/domains/aliases.go` (the `route_paths` write loop near the end of `ReconcileAliasesReport`)
- Test: `internal/domains/paths_cost_test.go` (create), `internal/registry/registry_paths_bench_test.go` (create), `internal/edge/path_reload_bench_test.go` (create)

**Interfaces:**
- Produces: the write loop upserts only rows whose `(target, account, app)` differs from `existingPaths`; three benchmarks later tasks re-run.

- [ ] **Step 1: Write the failing test** `TestReconcileUnchangedPathsWritesNothing` in `paths_cost_test.go`. Add `var upsertPathHook func(registry.RoutePath)` to `aliases.go` (nil in production, called just before each `UpsertPath`). Reconcile once with one claim of 3 prefixes (local host, local ready targets), set the hook to count, reconcile again with the same claim, assert 0 calls and that all 3 rows remain.
- [ ] **Step 2: Run it.** `go test ./internal/domains/ -run TestReconcileUnchangedPathsWritesNothing -count=1` → FAIL (3 calls).
- [ ] **Step 3: Implement.** Build `existingByKey` from `existingPaths` before the upsert loop; skip `UpsertPath(p)` when the existing row equals `p`.
- [ ] **Step 4: Run it** → PASS.
- [ ] **Step 5: Add the benchmarks**, each at 1, 5 and 10 hosts × 10,000 prefixes, workload built so it **survives the code under test** (local front routes and local ready targets until Task 3; Task 3 and Task 5 switch them to non-local, see their last steps):
  - `BenchmarkReconcilePathSection` (domains): times one `ReconcileAliases` call **after** an initial derivation, i.e. the unchanged steady state; a sub-benchmark `initial` times the first derivation into an empty table. Each asserts after timing that the row count equals hosts × 10,000.
  - `BenchmarkFingerprintPaths` (registry): times one `Fingerprint()` over the populated table.
  - `BenchmarkReloadPaths` (edge): times one `Reload()` over the populated registry; asserts the live map holds every path row afterwards.
  Run `go test ./internal/domains/ ./internal/registry/ ./internal/edge/ -run XXX -bench 'PathSection|FingerprintPaths|ReloadPaths' -benchtime 5x`.
- [ ] **Step 6: Record** the numbers, the CPU model (`lscpu | grep 'Model name'`) and Go version in the ledger and the branch description. Over 100 ms at 10 hosts: stop the plan and report with the numbers (spec §6).
- [ ] **Step 7: Commit** `domains: write only changed path rows; path cost benchmarks`.

### Task 2: The shared eligibility predicates

**Files:**
- Create: `internal/registry/pathroute.go`
- Test: `internal/registry/pathroute_test.go`

**Interfaces:**
- Produces: `func PathFront(rt Route) bool`, `func PathTarget(rt Route) bool` in package `registry`; `var PathEligibilityCases []PathEligibilityCase` (exported test table: `struct{ Name string; Route Route; Front, Target bool }`) for Task 4's equivalence guard.

- [ ] **Step 1: Write the failing tests.** `PathEligibilityCases` covers: ready `instance` (T,T); ready `static` (T,T); starting `instance` (front T, target F); ready `service` (F,F); ready `sidecar` (F,F); ready `KindForward` (F,F); ready instance with `DemoID` set so `IsDemo()` (F,F); ready instance `HA:true` (T,T); ready instance `Replica:true` (T,T); ready instance `Hibernate:true` (T,T). `TestPathEligibility` runs the table through both functions. `TestPathPredicatesNameEveryKind`: every kind named in the comment on `Route.Kind` plus `KindForward` appears in the table, so a new kind fails until classified.
- [ ] **Step 2: Run** `go test ./internal/registry/ -run 'TestPathEligibility|TestPathPredicatesNameEveryKind' -count=1` → FAIL (undefined).
- [ ] **Step 3: Implement** both functions as specified in Global Constraints.
- [ ] **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `registry: PathFront and PathTarget, the shared path eligibility rule`.

### Task 3: Derive path rows on every box

**Files:**
- Modify: `internal/domains/aliases.go` (the `if len(c.Paths) > 0` block, ~line 627-740)
- Test: `internal/domains/aliases_paths_test.go`

**Interfaces:**
- Produces: `route_paths` rows for every claim with `Paths`, on every box.

Rules (spec §5.1): sidecar-suffix refusals unchanged. Host local → today's tenancy check, refuse on mismatch. Host not local → derive. **Target local → today's checks unchanged** (refuse cross-account; unready counts as unresolved; any kind, so a `service` target keeps working). Target not local → derive; the edge validates it (Task 6). Cap and sorted truncation unchanged. The unresolved log drops "a path target must be homed on the SAME box as %s" and reads: `domains: paths on %s: %d prefix(es) name a local route that is not ready (e.g. %s). Those prefixes serve %s's own route.`

- [ ] **Step 1: Change the existing tests to the new rules.** `TestReconcileSkipsUnknownTarget` becomes `TestReconcileDerivesNonLocalTarget`. `TestReconcileSkipsWhenClaimHostIsNotALocalRoute` becomes `TestReconcileDerivesRowsForNonLocalHost` (rows carry the claim's account/app). `TestReconcileSkipsUnreadyTarget`, `TestReconcileRefusesCrossTenantTarget`, the sidecar refusals stay. `TestReconcileLogsUnresolvedTargetsOncePerHost` asserts the new wording. Add `TestReconcileKeepsLocalServiceTarget` (ready `service` target: row present) and `TestReconcileCapIdenticalForNonLocalHost`.
- [ ] **Step 2: Run** `go test ./internal/domains/ -run 'TestReconcile' -count=1` → the changed tests FAIL.
- [ ] **Step 3: Implement** the rules above.
- [ ] **Step 4: Run** → PASS; `go test ./internal/registry/ -run TestFingerprint -count=1` stays green.
- [ ] **Step 5:** Switch `BenchmarkReconcilePathSection`'s workload to non-local hosts and targets and re-run it; record in the ledger. Over budget: stop and report.
- [ ] **Step 6: Commit** `domains: derive path rows on every box (#186)`.

### Task 4: Route owner and eligibility in the edges file

**Files:**
- Modify: `internal/host/edgesfile.go` (`edgeHost`; the route loop in `edgesFileWriteClaims` ~line 733)
- Modify: `internal/edge/homemap.go` (`edgesHostView`, `homeEntry`, `foldHomes`)
- Create: `internal/edge/pathroute_home.go`
- Test: `internal/host/edgesfile_pathroute_test.go`, `internal/edge/pathroute_home_test.go`

**Interfaces:**
- Consumes: `registry.PathFront`, `registry.PathTarget`, `registry.PathEligibilityCases`.
- Produces: edges-file fields `route_account`, `route_app`, `path_front`, `path_target`; in package `edge`:

```go
type pathRouteInfo struct {
	Account, App  string
	Front, Target bool
	Dial, Box     string
	Owner         backhaulOwner // backhaulOwnerOf(resolution.Authority)
	Stamp         int64
	Incarnation   uint64
}
// exactPathRoute answers the exact (never wildcard) dialable route row another
// box published for host, from one snapshot. false when absent, held, an alias
// or "*." row, or published without route_account.
func (m *homeMap) exactPathRoute(host string) (pathRouteInfo, bool)
```

Writer rule: the four fields only on real route rows (not `*.`-prefixed, not a `platformSources` alias, not an attached alias); `RouteAccount = release.RouteAccount(r)`, `RouteApp = r.App`, `PathFront = registry.PathFront(r)`, `PathTarget = registry.PathTarget(r)`. Today's `account`/`app` untouched. Reader: the four values travel with the dial winner, never merged.

- [ ] **Step 1: Write the failing tests.** Host: `TestEdgesFilePublishesRouteOwner` (instance route with path rows to other apps: `account`/`app` empty, route fields set, both marks true); `TestEdgesFileAliasRowsCarryNoRouteOwner`; **`TestEdgesFilePathMarksMatchPredicates`** (the spec §5.1 guard: for every `registry.PathEligibilityCases` entry, write that route through `edgesFileWriteClaims`; when the writer publishes the row, assert `path_front`/`path_target` equal `PathFront`/`PathTarget` of the route; when the writer excludes it by its existing filters (a non-ready route, a sidecar), assert the row is absent, and list which cases are absent in the test so a filter change shows up; a forward row is never a target). The existing mixed-owner test stays green. Edge: `TestExactPathRouteIgnoresWildcard`; `TestExactPathRouteReadsWinner`; `TestExactPathRouteAbsentFieldsAreFalse`.
- [ ] **Step 2: Run** `go test ./internal/host/ -run 'TestEdgesFile(PublishesRouteOwner|AliasRowsCarryNoRouteOwner|PathMarksMatchPredicates)' -count=1` and `go test ./internal/edge/ -run TestExactPathRoute -count=1` → FAIL.
- [ ] **Step 3: Implement** writer fields, reader fields, fold carry-through and `exactPathRoute` (via `resolveHomeName(host, nil, true, snap.hosts)`; require `State == NameDialable`, `Authority.Class == NameRoute`, the entry's `routeAccount != ""`).
- [ ] **Step 4: Run** → PASS.
- [ ] **Step 5: Commit** `edges file: publish route owner and path eligibility (#186)`.

### Task 5: One routing snapshot with a remote map

**Files:**
- Create: `internal/edge/pathremote.go`
- Modify: `internal/edge/edge.go` (`upstreams` field type; `Reload`'s store; `current()`), `internal/edge/certsettle.go`, `internal/edge/demo_api.go`, `internal/edge/replicaconsole.go` and `holdsHost` (each `e.upstreams.Load()` reader), and every test that calls `e.upstreams.Store` (24 sites; replace with `e.storeHosts(m)`)
- Test: `internal/edge/pathremote_test.go`

**Interfaces:**
- Produces:

```go
type remotePathMap struct {
	prefixes     map[string]string // prefix -> target host
	account, app string            // the claim's, from the rows
}
// routeTable is the one atomically published routing snapshot.
type routeTable struct {
	hosts  map[string]upstream
	remote map[string]remotePathMap
}
// Edge field becomes: upstreams atomic.Pointer[routeTable]
func (e *Edge) current() map[string]upstream // unchanged signature: table.hosts, nil before the first store
func (e *Edge) table() *routeTable           // the whole snapshot; nil before the first store
func (e *Edge) storeHosts(m map[string]upstream) // in internal/edge/routetable_test.go only (TestReloadIsTheOnlyPublisher): publishes {hosts: m, remote: nil}
func buildRemotePaths(m map[string]upstream, rows []registry.RoutePath, forwardHosts, regional map[string]bool, demoReserved func(string) bool) map[string]remotePathMap
```

`Reload` builds `remote` from the rows it already read, `forwardHosts` from its routes list (`IsForward()`), `regional` from the names its regional fold put in `m` with `regional != regionalNone`, and stores one `&routeTable{hosts: m, remote: remote}`. Skipped rows: host present in `m`; host in `forwardHosts`; host or target `demoReserved`; host in `regional`. A host whose rows disagree on account/app is dropped and logged. Pointer-identity readers (`certsettle.go`'s `own == a.own`) compare `*routeTable` pointers.

- [ ] **Step 1: Write the failing tests.** `TestRemotePathsBuiltForUnservedHosts`; `TestRemotePathsSkipRegionalName` (Review Focus 3); `TestRemotePathsSkipForwardHost`; `TestRemotePathsSkipDemoReserved`; `TestReloadPublishesOneSnapshot` (concurrently: a reader goroutine loops `e.table()` while `Reload` runs N times on an unchanged registry; every observed table has `remote["hub.example"]` populated; the reader stops on a channel, no sleeps).
- [ ] **Step 2: Run** `go test ./internal/edge/ -run 'TestRemotePaths|TestReloadPublishesOneSnapshot' -count=1` → FAIL.
- [ ] **Step 3: Implement**, including the mechanical `storeHosts` replacement in tests.
- [ ] **Step 4: Run** `go test ./internal/edge/ -run 'TestRemotePaths|TestReloadPublishesOneSnapshot|TestPath|TestCertSettle|TestDemoAPI|TestReplicaConsole' -count=1` → PASS; `go vet ./internal/edge/`.
- [ ] **Step 5: Reload under budget (controller ruling after Task 1).** Task 1 added a `route_paths` generation counter (SQLite triggers) and measured Reload at ~124 ms at 10 hosts, ~86 ms of it `ListPaths`. Reload keeps the path rows it last read, and the `remote` map and per-host `paths` maps it built from them, keyed by that generation; while the generation is unchanged it reuses them instead of calling `ListPaths` (the host fold still reattaches `paths` to the fresh `m`). Test `TestReloadReusesPathsWhileGenerationUnchanged` (a second Reload with no path write does not call `ListPaths`, through a counting seam; a path write between the two makes it read again). Then switch `BenchmarkReloadPaths` to unserved hosts (rows land in `remote`), re-run all three benchmarks, record in the ledger. Reload over 100 ms at 10 hosts: stop and report.
- [ ] **Step 6: Commit** `edge: one routing snapshot with a remote path map (#186)`.

### Task 6: One selection entry point

**Files:**
- Create: `internal/edge/pathselect.go`
- Modify: `internal/edge/edge.go` (`lookupUpstreamPath` wraps the new match; `selectUpstream` returns the full selection), `internal/edge/linkpin_test.go` (`TestSelectUpstreamIsTheOnlySite`'s anchors and allowlists)
- Test: `internal/edge/pathselect_test.go`

**Interfaces:**
- Consumes: `e.table()`, `exactPathRoute`, `registry.PathFront/PathTarget`.
- Produces:

```go
// matchPrefix is the 09-02 matcher: cleaned first segment, then raw; cleaned wins.
func matchPrefix(prefixes map[string]string, urlPath string) (prefix, target string, ok bool)

// pathMatch is today's lookupUpstreamPath over one map, plus case 1's guard,
// reporting what it matched: up/ok are exactly what lookupUpstreamPath returns
// (the target's entry on a valid local hit, else the front's), prefix/target
// are set whenever a prefix matched, local says the TARGET's entry was answered
// (true for a platform-alias target too, whose route.Host is its instance's).
// A method: the host half is e.lookupDemoAware, exactly as today, so demo
// namespace rules hold (demo_test.go's reserved-apex witness stays green).
func (e *Edge) pathMatch(m map[string]upstream, host, urlPath string) (up upstream, ok bool, prefix, target string, local bool)

type frontMark struct {
	Host, Account, App string
	Stamp              int64
	Incarnation        uint64
}
type remoteTarget struct {
	Target string        // the target route's host
	Route  pathRouteInfo // its published row: Dial, Box, Owner
}
// requestSelection is everything a request's dispatch reads from selection.
type requestSelection struct {
	Up     upstream      // dispatch this through the normal stages when OK
	OK     bool
	Remote *remoteTarget // non-nil: hop to the target instead (Task 8); Up/OK then hold nothing
	Prefix string        // the matched prefix, whenever one matched
	Target string        // the matched target host, whenever one matched
	// LocalTarget: Up is the matched target's own entry, served here (case 1
	// or case 3). The ONLY signal downstream consumers (HA identity, login)
	// use for "a target was selected"; never compare Target with Up.route.Host,
	// which differ for a platform-alias target.
	LocalTarget bool
}
// selectUpstream is THE selection: pinned branch first and unchanged; then
// pathMatch on the local map; then selectAcross for cases 2 and 3. The
// arrived-hop rule is settled here: on a verified hop a remote answer never
// leaves Remote set; it becomes the front's own entry when this box serves the
// front (spec §5.4), else OK=false (the caller's existing stale-hop refusal).
func (e *Edge) selectUpstream(r *http.Request, host, urlPath string) requestSelection
// selectAcross runs cases 2 and 3 over one table; called only by selectUpstream.
func (e *Edge) selectAcross(t *routeTable, host, urlPath string, front upstream, frontOK bool, prefix, target string, door, doorHop bool) requestSelection
```

`upstream` gains `front *frontMark`, set only on a case 3 local target (the front is not served here). `door` and `doorHop` are read from `r.Context()` inside `selectUpstream` (`doorCallerFrom`, `hopDoorFrom`); `hopped` from `hopVerified`.

Rules:
- **Case 1** is `pathMatch`: today's code with one guard (Global Constraints). A refused target answers the front's entry, as a missing one does today.
- **Case 2** (front served here, a prefix matched, target not local): the front must be reached by its exact key and be a route's own entry (`!alias && !platformAlias && regional == regionalNone`) with `PathFront(route)`; `exactPathRoute(T)` must have `Target` and `Account` equal to the front route's account → `Remote`. Otherwise the front's entry, as today.
- **Case 3** (front not served here, `t.remote[host]` present, not a door caller, not a door hop): `exactPathRoute(host)` with `Front` and `Account`/`App` equal to the remote map's. Prefix miss → `OK=false` (today's backhaul to the front's home). Target local, a route's own entry with `PathTarget` and the map's account → `Up` = target entry with `front` set from `exactPathRoute(host)`. Target remote with `exactPathRoute(T)` `Target` and account → `Remote`. Anything else → `OK=false`.
- A door caller never gets cases 2 or 3 (front's entry, or `OK=false`).
- Each cross-box refusal logs once per host, throttled, key `path-skip <host>`, naming the reason (spec §5.6).
- `lookupUpstreamPath(host, path)` keeps its signature and answer: `pathMatch`'s `up, ok`.
- The guard, `TestSelectUpstreamIsTheOnlySite`, with three exact allowlists (each entry carries its reason, as `mapReadSites` does):
  - **selection entry**: callers of `selectAcross`: `selectUpstream` only. Callers of `pathMatch`: `selectUpstream` and `lookupUpstreamPath` (the compatibility wrapper, which stays restricted to `lookupNonRequestSites` as today). The anchor check becomes "`selectUpstream` calls `pathMatch`".
  - **lookup primitives**: `mapReadSites["lookupDemoAware"]` gains `pathMatch`; `lookupUpstreamPath` stays in it while it still calls `lookupDemoAware` indirectly only through `pathMatch` (drop it if it no longer reads directly).
  - **remote-map reads** (new kind `routeTable.remote`): `selectAcross`, `buildRemotePaths`, `Reload`, `purgeOwnsIn`, `resolvePurgeOwnersIn`.
  `storeHosts` lives in a `_test.go` file (`TestReloadIsTheOnlyPublisher`).

- [ ] **Step 1: Write the failing tests** (home map from the edges-file helpers in `homemap_test.go`): `TestSelectCase1LocalTarget`; `TestSelectCase1ServiceTarget`; `TestSelectCase1PlatformAliasTarget` (plan R2 P1-2: a same-account platform-minted target keeps working, `LocalTarget` true); `TestSelectDemoApexNotViaCatchAll` (R3 P2-4: the reserved demo apex is never resolved through a parent catch-all, as `demo_test.go` asserts today); `TestSelectCase1AttachedAliasRefused` (an attached alias of account B's route: the front's entry); `TestSelectCase1OtherAccountRefused`; `TestSelectCase2RemoteTarget`; `TestSelectCase2TargetOtherAccount`; `TestSelectCase2TargetNotReady` (Review Focus 4); `TestSelectCase2ForwardFrontNeverRemote`; `TestSelectCase3LocalTarget` (front mark carries host, account, app, stamp, incarnation); `TestSelectCase3LocalTargetOtherAccount`; `TestSelectCase3RemoteTargetOtherAccount`; `TestSelectCase3LocalServiceTargetRefused`; `TestSelectCase3FrontOwnerMismatch`; `TestSelectCase3PrefixMiss`; `TestSelectBothSpellings` (Review Focus 5, case 3); `TestSelectWildcardFrontNeverAcross`; `TestSelectAliasFrontNeverAcross`; `TestSelectForwardTargetNeverSelected`; `TestSelectDoorNeverAcross`; `TestSelectDoorHopIgnoresRemoteMap`; `TestSelectHATarget`; `TestSelectArrivedHopRemoteServesFront` (front served here: front's entry, `Remote == nil`); `TestSelectArrivedHopRemoteNotServed` (`OK=false`, `Remote == nil`); `TestSelectPinnedIgnoresPathMaps` (a pinned request whose app's hostname has local and remote prefixes: the pinned entry, no `Prefix`, no `Remote`). Extend `TestSelectUpstreamIsTheOnlySite` as above.
- [ ] **Step 2: Run** `go test ./internal/edge/ -run 'TestSelect|TestPathMatch' -count=1` → FAIL.
- [ ] **Step 3: Implement.** Migrate all five production callers of `selectUpstream` to the new return type with no behaviour change: `ServeHTTP` (~edge.go:2485), the login block (~edge.go:2789), `demo.go:94`, `demo.go:120`, `pagecache.go:533`. Each reads `sel.Up`/`sel.OK`; until Task 8, a `Remote` selection is treated as the front's entry (today's answer) by a one-line adapter in `ServeHTTP` that Task 8 removes; the other four never dispatch a remote and treat it the same way permanently.
- [ ] **Step 4: Run** `-run 'TestSelect|TestPath|TestFirstSegment|TestLinked|TestReloadIsTheOnlyPublisher'` → PASS.
- [ ] **Step 5: Commit** `edge: one selection entry point for path routes across boxes (#186)`.

### Task 7: A backhaul for a route under another Host

**Files:**
- Modify: `internal/edge/edge.go` (`backhaulTo` becomes a one-line wrapper), `internal/edge/backhaul_holder.go` (`backhaulTarget`, `backhaulAttempt`), `internal/edge/backhaul_retry.go` callers
- Create: `internal/edge/pathhop.go`
- Test: `internal/edge/pathhop_test.go`

**Interfaces:**
- Produces:

```go
// backhaulRouteTo is backhaulTo for a request whose wire Host (signed, SNI,
// sent) is wireHost while every holder, alternative and handover decision is
// keyed on routeHost. backhaulTo(w, r, h, ...) == backhaulRouteTo(w, r, h, h, ...).
func (e *Edge) backhaulRouteTo(w http.ResponseWriter, r *http.Request, wireHost, routeHost, eip, box string, owner backhaulOwner) bool
```

`backhaulTarget`, `backhaulAlternative`, `handoverAlternative`, `backhaulHolders.get/remember/drop`, `dropBackhaulHolder` and their log keys use `routeHost`; `hopTo`/`signHop`/`backhaulProxy` use `wireHost`. The `hopVerified` guard stays first.

- [ ] **Step 1: Write the failing tests** using the `BackhaulHolderScene` pattern (`backhaul_holder_export_test.go`: distinct `127.0.0.N` box addresses, per-destination `backhaulTransport(ip).DialContext`): `TestBackhaulRouteToSignsWireHost` (the receiving edge verifies the MAC for `hub.example` and the backend sees `r.Host == "hub.example"`); `TestBackhaulRouteToKeysHolderOnRoute` (a holder refusal naming box C is remembered under `tenant.example`, not `hub.example`); `TestBackhaulRouteToRefusesArrivedHop`. Existing `-run 'TestBackhaul'` tests stay green.
- [ ] **Step 2: Run** `go test ./internal/edge/ -run 'TestBackhaulRouteTo' -count=1` → FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `-run 'TestBackhaul'` → PASS.
- [ ] **Step 5: Commit** `edge: backhaul a route under its front Host (#186)`.

**Review:** Astra task review (the hop: rule 3).

### Task 8: Dispatch a remote selection in ServeHTTP

**Files:**
- Modify: `internal/edge/edge.go` (`ServeHTTP`: calls only, net lines not growing; the ownership block reads `up.front`)
- Modify: `internal/edge/pathhop.go`, `internal/edge/pagecache.go` (lines ~244 and ~277: `up.front != nil` is not eligible)
- Test: `internal/edge/path_across_e2e_test.go` (create)

**Interfaces:**
- Consumes: Tasks 5-7.
- Produces:

```go
// servePathRemote answers a non-hop request whose selection is Remote:
// backhaulRouteTo(w, r, host, rt.Target, rt.Route.Dial, rt.Route.Box, rt.Route.Owner).
// Never reached on a verified hop (selectUpstream settles that).
func (e *Edge) servePathRemote(w http.ResponseWriter, r *http.Request, host string, rt *remoteTarget) bool
```

Placement (spec §5.5): `ServeHTTP` reads `sel := e.selectUpstream(...)` where it calls `selectUpstream` today, so a case 3 local target is the `up` that the demo, **admission**, replica-probe, regional, HA and ownership checks all see. A `Remote` selection is dispatched **immediately after `regionalGate`** and before `routeHAIngress`, the ownership block, `frontForwardHA`, the far asset catch and the miss arm, whether or not the front is served here (plan R2 P1-1: no front HA step runs once a prefix selected a target elsewhere). The Task 6 adapter is removed. Ownership block: skip only when `up.front != nil`, `up.front.Host == host`, and `exactPathRoute(host)` still returns `Front` with the same `Account`, `App`, `Stamp` and `Incarnation`.

Harness: a three-edge scene on the `BackhaulHolderScene` pattern: boxes A (hub), B (tenant), C (neither) at `127.0.0.1-3`, one TLS listener each, per-destination `DialContext` on every sender, every edge's home map and cert mirror refreshed after each edges-file publish. Backends record `r.Host` and `r.URL.Path` and answer `X-Carlos-Version: tenant-1` or `hub-1`; a per-destination dial counter on each transport.

- [ ] **Step 1: Write the failing e2e tests:** `TestPathAcrossFromFrontBox` (request on A for `hub.example/acme/api/version`: B's backend saw `Host: hub.example`, path `/acme/api/version`; response `X-Carlos-Version: tenant-1`); `TestPathAcrossFromTenantBox` (on B: local, case 3, zero dials); `TestPathAcrossFromThirdBox` (on C: exactly one dial, to B); `TestPathAcrossPrefixMissGoesToHub`; `TestPathAcrossRemovedPrefixStopsWithinOneFold`; `TestPathAcrossReceiverMapDiffers` (Review Focus 2: 503 `Retry-After: 2`, no dial from B); `TestPathAcrossHopToHubSelectingRemoteServesHub`; `TestPathAcrossWildcardDoesNotBeatExactName` (Review Focus 1); `TestPathAcrossDoorCallStaysSameBox`; `TestPathAcrossDoorHopMapsDiffer`; `TestPathAcrossAdmissionClosedRefusesCase3` (B's tenant admission closed: refused by admission, exemption judged against the tenant route); `TestPathAcrossFrontOwnerChangedBetweenChecks`; `TestPathAcrossNeverASecondHop`; `TestPathAcrossPageCacheExcludesCase3`.
- [ ] **Step 2: Run** `go test ./internal/edge/ -run 'TestPathAcross' -count=1` → FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `-run 'TestPathAcross|TestPath|TestSelect|TestBackhaul|TestAdmission|TestLinked'` → PASS. `make code-health`.
- [ ] **Step 5: Commit** `edge: path targets across boxes in ServeHTTP (#186)`.

**Review:** Astra task review (security gate and hop).

### Task 9: Region HA on the selected route

**Files:**
- Modify: `internal/edge/haingress.go` (`routeHAIngress` gains `routeName string`), `internal/edge/edge.go` (its one call site)
- Test: `internal/edge/path_across_ha_test.go`

**Interfaces:**
- Produces: `func (e *Edge) routeHAIngress(w http.ResponseWriter, r *http.Request, host, routeName string, up upstream, local bool) bool`. Every identity lookup in it uses `routeName`: `ingressRoute`, `resolveName`, the servesExactly name, and the `haIngressBlocked` check (today `[host] || [rt.Host]`, becomes `[routeName] || [rt.Host]`; plan R2 P1-1). `frontForwardHAIngress(w, r, host, rt)` keeps `host` as the wire Host. The call site passes `sel.Up.route.Host` when `sel.LocalTarget`, else `host` (a platform-alias target's identity is its instance's route, which is what `Up.route.Host` holds). A `Remote` selection never reaches it (Task 8). `frontForwardHA` and `moveGate` already take identity from the route and wire from `host`; the tests pin that.

- [ ] **Step 1: Write the failing tests** on Task 8's scene with T born-HA, B and C in T's pool: `TestPathAcrossHATargetFromFrontBox`; `TestPathAcrossHATargetFromThirdBox`; `TestPathAcrossHATargetFromNonHolderPoolBox` (B not holder: B's 503 names C; A follows to C with wire `Host: hub.example`; C serves; holder remembered under T); `TestPathAcrossHAHandoverFollowKeyedOnTarget`; `TestPathAcrossHAFrontRemoteTargetSkipsFrontHA` (hub HA, its lease elsewhere and its name in `haIngressBlocked`; a prefix selects remote T: the request reaches T, no front forward, no HA refusal); `TestPathAcrossHAFrontLocalTargetSkipsFrontHA` (same with T local); `TestPathAcrossHAFrontNoPrefixAsToday`; `TestPathAcrossHAFrontPlatformAliasTarget` (R3 P1-1: HA front H, same-box platform-alias target P backed by instance I: `routeHAIngress` gets I, the request is served by I, H's blocked state does not refuse it).
- [ ] **Step 2: Run** `go test ./internal/edge/ -run 'TestPathAcrossHA' -count=1` → FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `-run 'TestPathAcross|TestHAIngress|TestForwardHA|TestHandover'` → PASS.
- [ ] **Step 5: Commit** `edge: HA dispatch follows the selected path route (#186)`.

**Review:** Astra task review (HA).

### Task 10: Case 3 bypasses the response cache (revised 2026-11-20)

Rev 4's Task 10 (purge across boxes) was built (c3897881, 1c9df470) and cut by Paul under rule 2 after two Astra rounds in the shared-host cache authority family; spec §7.2 (rev 5.1) records it.

**Files:** revert the functional changes of c3897881 and 1c9df470 (`internal/edge/purge_header.go`, `pagecache.go`, `pathselect.go`, the guard allowlists); modify the response-cache lookup and store in `ServeHTTP`'s cache stage (call only; logic in `pathhop.go`). Test: `internal/edge/path_across_cache_test.go`.

- A request whose selected upstream carries `front != nil` (case 3) neither looks up nor stores in the response LRU. Purge code is today's.
- Tests: `TestPathAcrossCase3NotCached` (a cacheable case 3 response is not stored; a second identical request reaches the backend again); `TestPathAcrossCase3NeverServedFromCatchAllCache` (a local catch-all's cached page under H is not served to a case 3 request for H's prefix); `TestPathAcrossSameBoxStillCached` (case 1 caching unchanged); `TestPurgeAcrossSkipped` (a target's `Carlos-Purge-Host: <front>` on a box that does not serve the front evicts nothing and errors nothing).

**Review:** Astra task review (cache).

### Task 11: Refuse a gate login for a cross-box target

**Files:**
- Modify: `internal/edge/edge.go` (the login POST block, ~line 2784: call only), `internal/edge/pathhop.go` (helper and copy constant `copyPathGateAcross`)
- Test: `internal/edge/path_across_gate_test.go`

**Interfaces:**
- Consumes: Task 6's `selectUpstream` (the login block already re-selects through it, with `lookupPath` parsed from `next` by `url.ParseRequestURI`).
- Produces: `func refuseLoginAcross(w http.ResponseWriter, sel requestSelection) bool`: true (and the refusal written: 409, `Cache-Control: no-store`, the approved sentence) when `sel.Prefix != ""` and the answer is not a same-box target: `!sel.LocalTarget`, or `sel.Up.front != nil`. Called on the login block's existing selection result, before `admissionRefuses`, any password hash or cookie. A pinned login has no `Prefix` (Task 6) and is never refused.

- [ ] **Step 1: Draft the refusal sentence and run the copy-review skill on it.** Draft: "This page's sign-in isn't available here. Open the page again from its own address." Write only the approved text.
- [ ] **Step 2: Write the failing tests.** `TestGateLoginRefusedForRemoteTarget` (409, the copy, no `Set-Cookie`, the front's gate never consulted); `TestGateLoginRefusedWhenTargetIneligible`; `TestGateLoginRefusedWithQueryString` (`next=/acme?tab=1`); `TestGateLoginRefusedWithEncodedPrefix` (`next=/%61cme/x`); `TestGateLoginPinnedNotRefused`; `TestGateLoginSameBoxUnchanged`; `TestGateLoginSameBoxPlatformAliasTarget` (R3 P1-1: not refused).
- [ ] **Step 3: Run** `go test ./internal/edge/ -run 'TestGateLogin' -count=1` → FAIL.
- [ ] **Step 4: Implement.**
- [ ] **Step 5: Run** `-run 'TestGateLogin|TestGate|TestLinked'` → PASS.
- [ ] **Step 6: Commit** `edge: refuse a gate login whose page lives on another box (#186)`.

### Task 12: Readers of route_paths, the pre-roll checker, docs

**Files:**
- Modify: `internal/console/apiroutes.go` (comment near the `routeFor[p.Host]` filter: rows now exist for hosts on other boxes; behaviour already right), `internal/host/assetpolicy.go` (`pathHosts` comment), `docs/superpowers/specs/2026-09-02-path-based-routing-design.md` (§6 "Same box", §11 "Cross-box path targets": a paragraph each pointing at the new spec), `domains_cli.go` (~line 462: the help text saying non-local targets disappear from `routes`; reword for rows on every box), any `docs/site` page stating the one-box limit (`grep -rn -i "same box" docs/site`)
- Create: `scripts/pathmapcheck/main.go`, `scripts/pathmapcheck/main_test.go`, `docs/superpowers/runbooks/path-routes-across-boxes-rollout.md`
- Test: `internal/console/apiroutes_paths_test.go`

**Interfaces:**
- Produces: `scripts/pathmapcheck` (plan R2 P1-4), a read-only Go program: `go run ./scripts/pathmapcheck -bucket <control bucket> -region <region>` (AWS credentials from `AWS_PROFILE`). It lists every key under `domains.ClaimsPrefix` with the store's own listing and reads each with `domains.GetClaim`, **failing closed** (R3 P1-3): any listing error, failed GET or undecodable claim is reported and makes the verdict exit 1 (`domains.ListClaims` is not used: it skips unreadable claims). It keeps claims with `Paths`, reads every edges file under `control/edges/` and, for each front and each target, folds its home with `edge.FoldedHome`. It prints one line per map: `front`, prefix count, cross-box target count, and up to three examples, and exits 1 when any target's home box differs from its front's, or is unknown. Core logic in `func check(ctx context.Context, s release.Store) (report, error)` so the test runs against a fake store.

- [ ] **Step 1: Write the tests.** `TestRoutesListingOmitsOrphanPathRows` (regression; passes today, plan R1 P3-12). `TestPathMapCheckFindsAllRemoteMap` (a claim whose every target is homed on another box, with no derived rows anywhere: reported, exit status 1); `TestPathMapCheckSameBoxMapClean`; `TestPathMapCheckUnknownTargetReported`; `TestPathMapCheckFailedClaimReadFails` (one claim GET errors: exit 1, the key named); `TestPathMapCheckMalformedClaimFails`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run TestRoutesListingOmitsOrphanPathRows -count=1` (PASS) and `go test ./scripts/pathmapcheck/ -count=1` (FAIL).
- [ ] **Step 3: Implement** `pathmapcheck`; update the comments, help text and docs (`docs/site` prose through copy review). The runbook names: the pre-roll `pathmapcheck` run on dev and flagship, the full roll, and that the Rastrillo hub scaffold publishes cross-box maps only after it, with its version poll allowing at least a minute (spec §6).
- [ ] **Step 4: Run** both again → PASS; `go test ./internal/host/ -run 'TestAssetPolicy' -count=1` stays green.
- [ ] **Step 5: Commit** `pathmapcheck, routes listing, docs, rollout runbook (#186)`.

### Task 13: Branch gate, census, pre-roll check, dev witness

- [ ] **Step 1: Benchmarks, final.** Re-run Task 1's three benchmarks on the branch tip (non-local workloads); record in the ledger and branch description. Over budget: stop and report.
- [ ] **Step 2: Gate.** `gofmt -l .`, `go vet ./internal/edge/ ./internal/domains/ ./internal/host/ ./internal/registry/ ./internal/console/`, `make code-health`, `GOOS=darwin go build ./...`, `GOOS=windows go build ./...`.
- [ ] **Step 3: Census** (AGENTS.md "The census"; plan R1 P2-11). `make census-card`; write `$TMPDIR/claims-path-routes.tsv` (`<file>:<unit><TAB><what changed, which read if any>`, one line per changed unit); `make census-propose NAME=path-routes-across-boxes CLAIMS=$TMPDIR/claims-path-routes.tsv`; commit the overlay, chain line and card; an independent reviewer (Astra, brief from `REVIEW-BRIEF-TEMPLATE.md`, carrying this plan's review history) approves each unit and envelope; record the approved tip on discussion #280.
- [ ] **Step 4:** Push; `amadan ci status carlos/platform -branch path-routes-across-boxes` until green.
- [ ] **Step 5: Whole-branch review** by Astra (rule 1's budget), then its single fix wave.
- [ ] **Step 6: Pre-roll check (spec §8 step 1), read-only.** Run `scripts/pathmapcheck` against dev's and flagship's control buckets (named AWS profiles: dev `kass`, flagship `keymail`). Record its output on the branch; exit 1 (any cross-box or unknown target): stop and tell Paul.
- [ ] **Step 7: Merge** only with Paul's go (`amadan branch merge carlos/platform path-routes-across-boxes -squash -expect <tip>` with a message file); release and roll by the release recipe with Paul's GO, dev first.
- [ ] **Step 8: Dev witness (spec §9, rule 6)** after the dev roll: a hub on one dev box, a tenant on another, `curl https://<hub>/<slug>/api/version` through each box's ingress returns the tenant's `X-Carlos-Version`. Record on #186. Tell the Rastrillo session the scaffold may now publish cross-box maps on dev.

## Spec requirement → test matrix

| Spec | Requirement | Test(s) |
|---|---|---|
| §5.1 | rows on every box; local checks unchanged | Task 3 tests |
| §5.1 | diffed writes | `TestReconcileUnchangedPathsWritesNothing` |
| §5.1 | route owner + marks; door owner unchanged | Task 4 tests |
| §5.1 | one rule, published = local | `TestEdgesFilePathMarksMatchPredicates`, `TestPathPredicatesNameEveryKind` |
| §5.2 | remote map, filters, one snapshot | Task 5 tests |
| §5.3 | four cases, front/target rules, accounts, one entry point | Task 6 tests; `TestSelectUpstreamIsTheOnlySite` (extended) |
| §5.4 | wire Host vs route host, no second hop, receiver re-resolves, home box rule | Task 7 tests; `TestPathAcrossNeverASecondHop`, `TestPathAcrossReceiverMapDiffers`, `TestPathAcrossHopToHubSelectingRemoteServesHub` |
| §5.5 | placement, admission, ownership mark, page cache, no front HA for a remote selection | Task 8 tests; `TestPathAcrossHAFront*` |
| §5.6 | operator logs | Task 6 refusal tests assert the log key via `captureLog` |
| §5.7 | HA on the selected route | Task 9 tests |
| §6 | cost budget | Task 1 Step 5, Task 3 Step 5, Task 5 Step 5, Task 13 Step 1 |
| §7.1 | regional names | `TestRemotePathsSkipRegionalName` |
| §7.2 | purge | Task 10 tests |
| §7.3 | gate refusal (pinned, query, encoded) | Task 11 tests |
| §7.4 | door cut | `TestSelectDoorNeverAcross`, `TestSelectDoorHopIgnoresRemoteMap`, `TestPathAcrossDoorCallStaysSameBox`, `TestPathAcrossDoorHopMapsDiffer` |
| §7.5 | fleets | `TestSelectForwardTargetNeverSelected`, `TestRemotePathsSkipForwardHost` |
| §8 | ordering rule | `pathmapcheck` tests; Task 12 runbook; Task 13 Steps 6-8 |
| §9 | dev witness | Task 13 Step 8 |
