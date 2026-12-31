# Review findings — edge-cache-range-368, R2

Reviewed `origin/main...0c132c362b65d1ad7616f83259f410b0c4d2d4d1` against discussion #368’s invariant.

## Round 1 disposition

- **P1-1 — Decline upheld.** `Connection: Range` removes the range from the forwarded request. The receiving edge handles a plain GET. No wrong-byte sequence established.
- **P1-2 — Decline upheld.** Removing `Content-Range` cannot remove a 206 status. The independent status check prevents storage.
- **P2-1 — Decline upheld.** An unannounced trailer cannot conceal a 206 status either. The reported failure requires a malformed partial 200.
- **P2-2 — Outside scope confirmed.** Asset and image-source admission still accept an otherwise eligible 200 carrying `Content-Range`. Both reject 206.
- **P2-3 — Fixed.** `internal/edge/rangecache_test.go:119–182` independently exercises a 206 without `Content-Range` and the three lower-level request refusals.

## P1

None.

## P2

None.

## P3

### P3-1 — The cache eligibility comments are incomplete

**Evidence** — `internal/edge/edge.go:3419–3424,3641–3647,3675–3677,3690–3694`.

**Invariant** — The documented admission rules should describe every exclusion needed to keep partial responses out of the LRU.

**Failure scenario** — A future maintainer following the existing comments could treat `lruBypassed` as the complete request exclusion predicate or assume a cacheable 2xx response always qualifies for storage. Both assumptions now omit the range checks.

**Fix** — Update the comments on `lruBypassed` and `maybeStore` to name the separate range exclusion and the partial-response refusals. Follow-up only.

## Verification

**Request and response paths.** `internal/edge/edge.go:3292–3306,3331–3359` excludes ranged requests before lookup and recording on ordinary and hibernating routes. `internal/edge/cache.go:436–461` independently refuses both lookup methods. All production response-LRU fills pass through `maybeStore`, which refuses ranged requests, 206 responses and visible `Content-Range` fields before its sole `Put` at `internal/edge/edge.go:3671–3698,3759`.

**Across a hop.** Ordinary ranges survive the backhaul and tunnel rewrites at `internal/edge/edge.go:5900–5929,6446–6458`. Go’s `net/http/httputil/reverseproxy.go:435,482,512–516,675–683` removes connection-specific fields from an outbound clone. The receiving edge evaluates the request it actually receives. The response recorder retains the final status independently of header removal at `internal/edge/edge.go:4077–4090`.

**Other caches.** Page admission already excludes ranged requests, non-200 responses and `Content-Range` at `internal/edge/pagecache.go:318–324,366–377,388–406`. Asset fills construct independent full-object requests at `internal/edge/assetcatch.go:693–725`, and asset serving handles ranges from the complete identity representation at `internal/edge/assetserve.go:41–89`. The malformed-200 limitation remains in `internal/edge/assetadmit.go:54–126`, shared by image sources through `internal/edge/imagesource.go:82–90`.

**Plain GET and regression coverage.** The existing key and route identity remain unchanged. `internal/edge/rangecache_test.go:84–93` requires the second plain GET to hit. Source comparison against `origin/main:internal/edge/edge.go:3288–3302,3665–3677,3742` establishes why all five new tests would fail on the base. The tests exercise local service routing and direct cache calls. Cross-hop and hibernating behavior were checked by inspection.

**Execution limitation.** `git diff --check` and `gofmt -l` were clean. The targeted Go tests could not start because the sandbox denied creation of Go’s build directory and the escalation request failed. No full suite was run.

**Merge and census.** The reviewed merge’s second parent is `f8e193f97356b818edc13837edfd371653322720`, matching `origin/main`. The write inventory preserves `openSavesWriteCensusInventory()` at `internal/provision/edge_cache_range_368_census_test.go:12–13`. The read chain retains main’s overlay at `internal/provision/testdata/plan14-root-reads-chain.tsv:484` and appends this branch at line 485.

I independently recomputed both changed function digests, the 157-file Linux edge envelope, the legacy fingerprint and all 483 chain seals. They match the proposed inventory. The 42 recorded `ServeHTTP` read sites retain their kinds and referenced expressions.

## Census verdicts

| Unit | Verdict | Basis |
|---|---|---|
| `Edge.ServeHTTP` | **approve** | `internal/edge/edge.go:3292–3294,3441–3443`. The additional predicate reads an existing request header and narrows eligibility. No new root-owned input, authority or weakened check. The `legacy / accepted-legacy` disposition remains appropriate. |
| `internal/edge` envelope | **approve** | `internal/edge/cache.go:436–461` and `internal/edge/edge.go:3292–3294,3441–3443,3671–3694`. Every changed production function adds an in-memory inspection or refusal. No new open, execution, query or path-following operation is introduced. |
| `Edge.maybeStore` | **approve** | `internal/edge/edge.go:3671–3694,3740–3759`, `internal/edge/cache.go:586–630`, `internal/provision/edge_cache_range_368_census_test.go:12–27`. The additional early returns narrow admission. The sole `Put` still updates the in-memory response cache. `nonrecord / sel:Put` remains correct. |

**READY**