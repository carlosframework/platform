# Review findings — edge-cache-range-368, R1

Reviewed `efd5bd59f..9f12b00a3ad0143ff2c4bf15ddccd91466075412` against discussion #368’s invariant.

The ordinary local request path is correct. Two cases remain where the reverse proxy removes the evidence the new checks depend on.

## P1

### P1-1 — A ranged request can reach the next edge as a plain GET

**Invariant** — A request carrying `Range` never reads or fills the response LRU, including across a hop.

**Evidence** — `internal/edge/edge.go:3433–3443`, `3506–3512`, `5900–5928`, `6446–6458`. Go’s `net/http/httputil/reverseproxy.go:482,512–516,675–683` removes headers named by `Connection` before calling `Rewrite`.

**Failure scenario** — An HTTP/1.1 request carries both `Range` and a `Connection` field naming `Range`. The sending edge sees the range, but the reverse proxy removes it from the outbound request. `carryCacheBypass` considers only `lruBypassed`, so it sends no bypass mark. The receiving edge can answer from its LRU or populate it. A local proxy also drops the range before the app sees it.

**Fix** — Reject this conflicting header combination at ingress, before any forwarding or cache decision. Alternatively, preserve the original request’s LRU exclusion across the hop independently of the forwarded headers. Keep ordinary asset range handling intact. Add a two-edge regression test covering both a primed and an empty receiving LRU.

### P1-2 — A partial 200 can lose its Content-Range before admission

**Invariant** — The response LRU never stores an answer carrying `Content-Range`, whatever its status.

**Evidence** — `internal/edge/edge.go:3692–3694,3740–3759`. Go’s `net/http/httputil/reverseproxy.go:597–603,675–683` removes response headers named by `Connection` before `ModifyResponse` and before copying headers to the recorder. The repository documents this same ordering in `internal/edge/purge_header.go:155–166`.

**Failure scenario** — An upstream sends a cacheable 200 containing a partial body and `Content-Range`, with that field also named by `Connection`. The recorder receives the partial body without the field. Both new response checks pass, and the next plain GET receives the stored fragment.

**Fix** — Record a storage veto while the upstream response headers are still available, before the reverse proxy removes hop-by-hop fields. Carry that decision through to `maybeStore`. Add a regression test that verifies the next plain GET reaches the app.

## P2

### P2-1 — An unannounced Content-Range trailer escapes the storage check

**Invariant** — A response carrying a partial-content indication must never enter the LRU.

**Evidence** — `internal/edge/edge.go:3692,3742,3769–3782,4044–4050`. Go’s `net/http/httputil/reverseproxy.go:630–649` places unannounced trailers under `http.TrailerPrefix`.

**Failure scenario** — A cacheable 200 ends with an unannounced `Content-Range` trailer. The recorder holds it under `Trailer:Content-Range`, which `Header.Values("Content-Range")` misses. The cloned header map and body enter the cache.

**Fix** — Generalize the existing trailer check for `Set-Cookie` to recognize `Content-Range` too. Test the unannounced form. Although this is an invalid use of a trailer by the upstream, the proxy accepts it.

### P2-2 — Asset and image-source admission still accept a partial 200

**Invariant** — An entry subsequently treated as a complete asset or image source must contain the complete representation.

**Evidence** — `internal/edge/assetadmit.go:54–126`, `internal/edge/assetcatch.go:630–645,975–984,1424–1426`, `internal/edge/imagesource.go:47–57,82–90`.

**Failure scenario** — Asset fills correctly make a fresh GET without the visitor’s range, and `assetAdmit` rejects 206. But a 200 carrying `Content-Range` can still satisfy every admission check and be committed. Both local and far assets use that decision. Image sources share the same fill and store.

**Fix** — Refuse `Content-Range` in `assetAdmit` and add a shared admission test. This is a pre-existing fault outside the changed LRU code. It can be tracked separately from #368.

### P2-3 — The tests do not independently establish the status refusal or the lower-level guards

**Invariant** — Each storage and lookup refusal remains effective independently of the outer `ServeHTTP` decision.

**Evidence** — `internal/edge/rangecache_test.go:84–137`, especially `117–125`. Compare `internal/edge/doorcache_test.go:151–188`.

**Failure scenario** — Both unsolicited partial-response cases set `Content-Range`. Removing the explicit 206 refusal would leave both passing, despite multipart 206 responses having no top-level `Content-Range`. The request tests enter through `ServeHTTP`, so they also pass if the additional `GetFor`, `GetForRoute` and `maybeStore` range checks disappear.

**Fix** — Add an unsolicited 206 without a top-level `Content-Range`, and directly exercise both lookup methods and `maybeStore` with a ranged request and an otherwise cacheable recorder. Include the cross-hop cases from P1.

## P3

None.

## Other checks

**Plain GET** — Preserved. `internal/edge/edge.go:3292–3306,3353–3357` retains the existing key, route identity and store path. The control at `internal/edge/rangecache_test.go:84–92` requires two upstream requests across a ranged GET and two subsequent plain GETs.

**Hibernating routes** — Both activator-handled and proxied responses use the same `cacheable` decision and pass through `maybeStore` at `internal/edge/edge.go:3331–3350`. No other production response-LRU fill was found.

**Page cache** — Already handles the ordinary cases correctly. `internal/edge/pagecache.go:318–324,366–377,388–406` excludes ranged reads and fills, requires 200 and refuses `Content-Range`. The proxy stripping caveat in P1-2 also applies where the page recorder receives already-filtered headers.

**Asset range handling** — `internal/edge/assetcatch.go:693–722` constructs an independent full-object request. `internal/edge/assetserve.go:41–89` serves ranges from the stored identity body. Keeping `rangedRequest` separate from `lruBypassed` preserves this behavior.

**Regression tests against the base** — Source inspection establishes that all four new tests exercise failures in the original implementation. The base admits all 2xx responses and performs lookup without a range exclusion at `efd5bd59f:internal/edge/edge.go:3288–3302,3675–3686,3742`. Runtime confirmation was blocked because the sandbox refused Go’s build directory and the escalation request failed. `gofmt -l` and `git diff --check` were clean. No full suite was run.

## Census verdicts

I independently recomputed both changed function digests, the Linux `internal/edge` envelope, the legacy fingerprint and the chain seal. All match the proposed inventory at the reviewed tip.

| Unit | Verdict | Basis |
|---|---|---|
| `Edge.ServeHTTP` | **approve** | `internal/edge/edge.go:3292–3294,3441–3443`. The added predicate reads the existing request header and narrows cache eligibility. All 42 recorded read sites remain unchanged in kind. No new root-owned input, authority or weakened check. The `legacy / accepted-legacy` disposition remains appropriate. |
| `internal/edge` envelope | **approve** | `internal/edge/cache.go:436–444,453–461` and `internal/edge/edge.go:3292–3294,3441–3443,3671–3694`. Every changed production function adds an in-memory refusal or header inspection. None introduces an open, execution, query or path-following operation. |
| `Edge.maybeStore` | **approve** | `internal/edge/edge.go:3671–3694,3740–3759`, `internal/edge/cache.go:586–630`, `internal/provision/edge_cache_range_368_census_test.go:12–27`. The sole `Put` still updates the in-memory response cache. Additional early returns preserve `nonrecord / sel:Put`. |

These approvals cover the reviewed diff. The functional findings do not alter its existing authority classifications.

**Integration note** — Amadan’s `origin/main` advanced to `f8e193f97` during review. It now selects `openSavesWriteCensusInventory()` at `internal/provision/plan9_b8_census_test.go:369` and appends its own overlay at `internal/provision/testdata/plan14-root-reads-chain.tsv:484`. Preserve that inventory and regenerate the branch’s census chain against the new base before landing.

**NOT READY**