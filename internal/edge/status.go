// The status serving class (routes with Kind=="status"): the fleet status
// page's three published objects (see internal/status's PublishFleet),
// served straight out of the deployment bucket behind a per-key,
// short-lived in-memory cache. Modeled on static.go's staticSite but much
// simpler: PublishFleet overwrites the same three keys in place every
// publish cycle (no signed, versioned channel pointer to resolve), so there
// is no "which version" question — just "read the key, cache it briefly,
// serve it, and don't fall over when the bucket hiccups."
//
// The same host also publishes open ledgers (internal/ledger) under
// /ledgers/<sqid>/<app>/..., path-for-key, gated per app by that app's
// opt-in manifest — see serveLedger.
package edge

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/ledger"
	"github.com/carlosframework/platform/internal/release"
)

// ledgerPrefix is the one path prefix on the status host that is NOT the
// fixed three-object menu: open ledgers (internal/ledger) are served from
// here, path-for-key, gated per app by that app's opt-in manifest.
const ledgerPrefix = "/ledgers/"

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
	p := path.Clean(r.URL.Path)
	if strings.HasPrefix(p, ledgerPrefix) {
		h.serveLedger(w, r, p)
		return
	}
	rt, ok := statusRoutes[p]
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

// serveLedger maps /ledgers/<sqid>/<app>/... 1:1 onto the bucket key — that
// identity is what lets `carlos ledger verify -url` walk a public chain over
// HTTPS with the very keys the store uses, no URL scheme to keep in sync.
//
// Everything here is fail-closed: the ONLY way to get a body out of this
// handler is an app whose manifest reads, parses, and says public:true. No
// manifest, an unreadable one, an unparseable one, or public:false all end
// in the same plain 404 as an app that was never created — a caller must
// not be able to probe which apps exist, let alone which have ledgers. A
// missing object under a public app is a 404 too: the 503 "nothing honest
// left to serve" contract above belongs to the fleet page's own three
// objects, which are the page, not arbitrary reads.
//
// Ledger objects fall into two cache classes, because unlike the fleet
// page's three fixed objects a public ledger has unboundedly many:
//
//   - ledgers.json and HEAD.json are MUTABLE and few — one manifest per
//     public app, one HEAD per ledger — so they ride h.get's shared 60s
//     cache. Revoking public therefore takes at most one TTL, and a cached
//     public manifest keeps serving through a store outage exactly like any
//     other cached object (get's stale-on-error half). The cache map cannot
//     be grown by a stranger probing random sqids: get only writes an entry
//     AFTER a successful store read (see its tail), so a miss — the whole
//     of "no such app" — is never cached. Bounded by what actually exists.
//   - entries/*.json and blobs/* are IMMUTABLE and unbounded in number
//     (an entry per append, blobs up to ledger.MaxBlob each), so they are
//     NOT cached in this process at all: a direct store read plus a
//     year-long immutable Cache-Control, which puts the caching in browsers
//     and CDNs where the memory isn't ours. That is deliberate: a public
//     chain walker must not be able to pin arbitrary edge memory by simply
//     reading every entry of a public ledger.
func (h *statusHandler) serveLedger(w http.ResponseWriter, r *http.Request, p string) {
	// path.Clean above already collapsed dot and empty segments; re-check
	// them anyway, because this is the one place where a public request
	// chooses the bucket key and "the cleaner surely handled it" is how
	// traversal bugs get written. Note ServeHTTP sees the DECODED path, so
	// %2e%2e arrives here as ".." and dies on this check (or, once Clean
	// has resolved it out of the /ledgers/ prefix entirely, never reaches
	// this function at all).
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/") // ["ledgers", sqid, app, ...]
	if len(parts) < 4 {
		http.NotFound(w, r)
		return
	}
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			http.NotFound(w, r)
			return
		}
	}
	servable, immutable := ledgerShape(parts[3:])
	if !servable {
		http.NotFound(w, r)
		return
	}
	sqid, app := parts[1], parts[2]

	mb, _, err := h.get(r.Context(), ledger.ManifestKey(sqid, app), "application/json")
	if err != nil {
		http.NotFound(w, r) // fail-closed: no readable manifest = not public
		return
	}
	var m ledger.Manifest
	if err := json.Unmarshal(mb, &m); err != nil || !m.Public {
		http.NotFound(w, r)
		return
	}

	key := strings.TrimPrefix(p, "/")
	ctype := "application/json"
	if !strings.HasSuffix(key, ".json") {
		ctype = "application/octet-stream" // blobs are opaque bytes
	}

	if immutable {
		// Uncached class: straight to the store, and let the caller cache
		// it forever — an entry key commits to its own bytes (the ts-sha
		// key) and a blob key IS its sha256, so neither can ever change
		// meaning. A store error here is the same plain 404 as a key that
		// was never written; nothing is logged, for the same reason the
		// rest of this handler logs nothing.
		body, _, err := h.store.Get(r.Context(), key)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", ctype)
		w.Header().Set("Cache-Control", ledgerImmutableCacheControl)
		w.Write(body)
		return
	}

	body, ctype, err := h.get(r.Context(), key, ctype)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Write(body)
}

// ledgerImmutableCacheControl is what entries and blobs are served with: a
// year, immutable. Content-addressed keys make that safe, and it is what
// keeps the caching of an unbounded object set in browsers and CDNs instead
// of this process's memory. ledgers.json and HEAD.json deliberately get NO
// Cache-Control — they are the mutable head of the chain and their freshness
// is the 60s server-side TTL's job, not a client's.
const ledgerImmutableCacheControl = "public, max-age=31536000, immutable"

// ledgerShape is the object-shape allowlist inside one app's ledger subtree,
// given the path segments AFTER ledgers/<sqid>/<app>/. The ledger primitive
// writes exactly four shapes (internal/ledger/ledger.go's key builders) and
// the edge publishes exactly those: living under a public app's prefix is
// not, by itself, a reason to hand an object to the internet. Same allowlist
// spirit as statusRoutes, one level down.
//
// immutable splits the two cache classes documented on serveLedger — true
// for content-addressed entries and blobs, false for the mutable
// ledgers.json/HEAD.json pair. It is only meaningful when servable is true.
func ledgerShape(rest []string) (servable, immutable bool) {
	switch {
	case len(rest) == 1: // ledgers/<sqid>/<app>/ledgers.json
		return rest[0] == "ledgers.json", false
	case len(rest) == 2: // .../<ledger>/HEAD.json
		return rest[1] == "HEAD.json", false
	case len(rest) == 3 && rest[1] == "entries": // .../<ledger>/entries/<ts>-<sha>.json
		return strings.HasSuffix(rest[2], ".json"), true
	case len(rest) == 3 && rest[1] == "blobs": // .../<ledger>/blobs/<sha>
		return true, true
	}
	return false, false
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
