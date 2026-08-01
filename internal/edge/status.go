// The status serving class (routes with Kind=="status"): the fleet status
// page's three published objects (see internal/status's PublishFleet),
// served straight out of the deployment bucket behind a per-key,
// short-lived in-memory cache. Modeled on static.go's staticSite but much
// simpler: PublishFleet overwrites the same three keys in place every
// publish cycle (no signed, versioned channel pointer to resolve), so there
// is no "which version" question — just "read the key, cache it briefly,
// serve it, and don't fall over when the bucket hiccups."
package edge

import (
	"context"
	"log"
	"net/http"
	"path"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// statusCacheTTL is how long a fetched status object is trusted before the
// handler re-reads the store — mirrors staticRecheck's "trust briefly, then
// recheck" tradeoff, tuned loose because the backing data only changes every
// 5 minutes (PublishFleet's publish cadence per the design spec).
const statusCacheTTL = 60 * time.Second

// statusRoutes is the fleet status page's fixed, allowlisted menu: the
// public path a browser requests, mapped to the bucket key PublishFleet
// wrote it under and the Content-Type to serve it with. Unlike static.go's
// staticSite (an arbitrary extracted file tree), the status route never
// serves anything outside this map — a request for any other path 404s,
// same as an unlisted key would on a real file server.
var statusRoutes = map[string]struct {
	key   string
	ctype string
}{
	"/":           {"status/index.html", "text/html; charset=utf-8"},
	"/fleet.json": {"status/fleet.json", "application/json"},
	"/status.css": {"status/status.css", "text/css; charset=utf-8"},
}

// statusCached is one fetched-and-cached bucket object.
type statusCached struct {
	body    []byte
	ctype   string
	fetched time.Time
}

// statusHandler serves the fleet status page's three files out of a
// release.Store, cached per key. The cache is the point of this handler, not
// an optimization bolted on afterward: the fleet status page exists so an
// operator can tell whether the fleet is healthy, which means IT must not go
// dark the instant the deployment bucket has a blip. So the contract is
// asymmetric by design —
//
//   - inside the TTL: always serve the cached copy, even if the store has
//     moved on (bounds bucket read volume/cost to once per key per TTL).
//   - outside the TTL with a store error and a cached copy in hand: still
//     serve the (now stale) cached copy rather than fail the request — the
//     status page outliving a transient bucket error is the whole point;
//     fleet.json's own staleness bands (internal/status/fleet.go) are what
//     tell the operator the DATA is old, so this handler doesn't need to
//     lie by omission (503) to be honest — the page itself says "stale".
//   - outside the TTL with a store error and NO cached copy (nothing has
//     ever been successfully fetched): 503. There is nothing honest left to
//     serve.
type statusHandler struct {
	store release.Store
	// ttl and now are both overridable by tests (a tiny ttl plus a fake
	// clock lets a TTL-expiry test run in microseconds instead of sleeping
	// 60 real seconds); production always gets statusCacheTTL and time.Now.
	ttl time.Duration
	now func() time.Time

	mu    sync.Mutex
	cache map[string]statusCached
}

// newStatusHandler builds the handler for one status route. store is shared
// with the static serving class (see EnableStatic's doc comment) — the
// status page has no per-route config of its own (no app, no channel), so
// unlike newStaticHandler this takes no registry.Route.
func newStatusHandler(store release.Store) *statusHandler {
	return &statusHandler{
		store: store,
		ttl:   statusCacheTTL,
		now:   time.Now,
		cache: make(map[string]statusCached),
	}
}

func (h *statusHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rt, ok := statusRoutes[path.Clean(r.URL.Path)]
	if !ok {
		http.NotFound(w, r)
		return
	}
	body, ctype, err := h.get(r.Context(), rt.key, rt.ctype)
	if err != nil {
		log.Printf("edge: status %s: %v", rt.key, err)
		http.Error(w, "status page unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Write(body)
}

// get implements the cache contract documented on statusHandler: fresh cache
// hit wins outright (no store touch at all — that's what bounds read
// volume); otherwise it tries the store, falling back to a stale cached copy
// on error, and only fails when there is nothing cached to fall back to.
func (h *statusHandler) get(ctx context.Context, key, ctype string) ([]byte, string, error) {
	h.mu.Lock()
	c, cached := h.cache[key]
	fresh := cached && h.now().Sub(c.fetched) < h.ttl
	h.mu.Unlock()
	if fresh {
		return c.body, c.ctype, nil
	}

	body, _, err := h.store.Get(ctx, key)
	if err != nil {
		if cached {
			log.Printf("edge: status %s: store read failed outside TTL (%v) — serving stale copy fetched at %s",
				key, err, c.fetched.Format(time.RFC3339))
			return c.body, c.ctype, nil
		}
		return nil, "", err
	}

	entry := statusCached{body: body, ctype: ctype, fetched: h.now()}
	h.mu.Lock()
	h.cache[key] = entry
	h.mu.Unlock()
	return body, ctype, nil
}
