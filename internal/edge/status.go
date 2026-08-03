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
// opt-in manifest, plus the human-facing pages that browse them — see
// serveLedger. The viewer's own assets (ledgers.html via serveLedgerAsset,
// ledgers.css via statusRoutes) are published objects like the fleet page's,
// not tenant content.
package edge

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/ledger"
	"github.com/carlosframework/platform/internal/release"
)

// ledgerPrefix is the one path prefix on the status host that is NOT the
// fixed object menu: open ledgers (internal/ledger) are served from here,
// path-for-key, gated per app by that app's opt-in manifest. ledgerRoot is
// the same branch's bare discovery path — path.Clean folds "/ledgers/" into
// "/ledgers", so the prefix test alone would never see it.
const (
	ledgerPrefix = "/ledgers/"
	ledgerRoot   = "/ledgers"
)

// The human-facing half of the ledger branch. ONE published HTML shell serves
// every ledger page (/ledgers, /ledgers/<sqid>/<app>, and .../<ledger>); the
// shell reads location.pathname and fetches the JSON objects itself. That is
// why serving pages for N apps costs one cached asset read per TTL rather
// than one key per app, and why there is no per-app page key to invalidate.
//
// ledgerIndexSegment is the discovery index, published under status/ (so the
// publisher keeps its "only ever writes under status/" invariant) and served
// here so a reader finds it beside the chains. It makes "index.json" a
// RESERVED segment in the ACCOUNT position — harmless, because sqid alphabets
// are alphanumeric: no real account can be named "index.json", so no account
// can ever be shadowed by it.
const (
	ledgerPageKey      = "status/ledgers.html"
	ledgerPageCT       = "text/html; charset=utf-8"
	ledgerIndexSegment = "index.json"
	ledgerIndexKey     = "status/ledgers-index.json"
)

// statusCacheTTL is how long a fetched status object is trusted before the
// handler re-reads the store — mirrors staticRecheck's "trust briefly, then
// recheck" tradeoff, tuned loose because the backing data only changes every
// 5 minutes (PublishFleet's publish cadence per the design spec).
const statusCacheTTL = 60 * time.Second

// statusRoutes is the status page's fixed, allowlisted menu: the public path
// a browser requests, mapped to the bucket key the publisher wrote it under
// and the Content-Type to serve it with. Unlike static.go's staticSite (an
// arbitrary extracted file tree), the status route never serves anything
// outside this map — a request for any other path 404s, same as an unlisted
// key would on a real file server.
//
// /ledgers.css is the ledger viewer's stylesheet (internal/status's
// PublishLedgers). It is a publisher asset like the other four, not tenant
// content, so it belongs here and not behind the manifest gate — and it is a
// DIFFERENT path from the /ledgers/ prefix, so the two never overlap.
var statusRoutes = map[string]struct {
	key   string
	ctype string
}{
	"/":            {"status/index.html", "text/html; charset=utf-8"},
	"/fleet.json":  {"status/fleet.json", "application/json"},
	"/status.css":  {"status/status.css", "text/css; charset=utf-8"},
	"/ledgers.css": {"status/ledgers.css", "text/css; charset=utf-8"},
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
	// misses is the negative half of the ledger gate: manifest key → when
	// the "not servable" decision was taken. See markMiss.
	misses map[string]time.Time
}

// statusMissCacheMax bounds the negative cache. It exists because the
// positive cache's bound — "get only records an entry after a SUCCESSFUL
// store read, so only objects that exist can grow it" — is exactly the
// property a negative cache gives up: the prober picks the account and app
// segments, so the set of manifest keys they can name is unbounded. 1024
// apps' worth of decisions is far more than any real deployment publishes
// and costs a few tens of KiB; past it the map is CLEARED rather than
// evicted one entry at a time, because there is no access pattern here worth
// approximating with an LRU — the honest read of a full map is "this is
// being probed", and a probe's entries are the ones worth dropping.
const statusMissCacheMax = 1024

// newStatusHandler builds the handler for one status route. store is shared
// with the static serving class (see EnableStatic's doc comment) — the
// status page has no per-route config of its own (no app, no channel), so
// unlike newStaticHandler this takes no registry.Route.
func newStatusHandler(store release.Store) *statusHandler {
	return &statusHandler{
		store:  store,
		ttl:    statusCacheTTL,
		now:    time.Now,
		cache:  make(map[string]statusCached),
		misses: make(map[string]time.Time),
	}
}

// missFresh reports whether the "not servable" decision for this manifest
// key was taken recently enough to reuse.
func (h *statusHandler) missFresh(key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	at, ok := h.misses[key]
	return ok && h.now().Sub(at) < h.ttl
}

// markMiss records that an app is not servable — no manifest, an unparseable
// one, or public:false — for the same TTL the positive cache trusts a fetched
// object. Publishing an app therefore takes effect within TWO ticks worst
// case (~2×TTL), one typically: the two caches are stamped independently, so
// a public:false manifest read at t=0 can still be serving from the positive
// cache at t=59s and stamp a NEGATIVE entry then, which outlives it. Revoking
// has the same shape from the other side. Both are bounded and small; the
// alternative — invalidating across the two caches — would buy a second off a
// 5-minute-cadence page.
//
// The bound is the point: see statusMissCacheMax.
func (h *statusHandler) markMiss(key string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.misses) >= statusMissCacheMax {
		if _, ok := h.misses[key]; !ok {
			clear(h.misses)
		}
	}
	h.misses[key] = h.now()
}

func (h *statusHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := path.Clean(r.URL.Path)
	if p == ledgerRoot || strings.HasPrefix(p, ledgerPrefix) {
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
// The branch serves two kinds of thing, dispatched in this order:
//
//	/ledgers                                    discovery page   ungated
//	/ledgers/index.json                         discovery index  ungated
//	/ledgers/<sqid>                             404              —
//	/ledgers/<sqid>/<app>/… a ledgerShape       the object       manifest (+ allowlist)
//	/ledgers/<sqid>/<app>                       app page         manifest
//	/ledgers/<sqid>/<app>/<ledger>              chain page       manifest + allowlist
//	anything else                               404              —
//
// OBJECT shapes are resolved before PAGE shapes so a published object can
// never be reinterpreted as a page. The two ungated shapes serve publisher-
// built objects from under status/ whose contents are, by construction, only
// what the publisher already chose to publish; every other shape passes the
// same manifest gate, through the same negative cache, as the JSON it wraps,
// so a page URL is never a cheaper existence oracle than an object URL.
//
// Everything here is fail-closed: the ONLY way to get a body out of this
// handler is an app whose manifest reads, parses, says public:true, and —
// for anything below the app level — names that ledger in its Ledgers list.
// No manifest, an unreadable one, an unparseable one, public:false, or a
// ledger the manifest doesn't name all end in the same plain 404 as an app
// that was never created: a caller must not be able to probe which apps
// exist, let alone which of their ledgers do. A missing object under a
// public app is a 404 too: the 503 "nothing honest left to serve" contract
// above belongs to the fleet page's own three objects, which are the page,
// not arbitrary reads.
//
// Manifest.Ledgers is read as an ALLOWLIST, not as a convenience index: an
// account accrues ledgers privately (the console writes chains whether or
// not anything is published), so "the app is public" cannot be allowed to
// mean "every chain it has ever written is public". Publishing is per
// ledger, by name; an empty list publishes nothing but the index itself.
//
// Ledger objects fall into two cache classes, because unlike the fleet
// page's three fixed objects a public ledger has unboundedly many:
//
//   - ledgers.json and HEAD.json are MUTABLE and few — one manifest per
//     public app, one HEAD per ledger — so they ride h.get's shared 60s
//     cache. Revoking public therefore takes at most one TTL, and a cached
//     public manifest keeps serving through a store outage exactly like any
//     other cached object (get's stale-on-error half). That map cannot be
//     grown by a stranger probing random sqids: get only writes an entry
//     AFTER a successful store read (see its tail), so it is bounded by what
//     actually exists. The REFUSALS a prober generates are remembered
//     separately, in the explicitly bounded negative cache (markMiss), so a
//     probe costs a bucket GET at most once per TTL per app rather than once
//     per request.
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
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			http.NotFound(w, r)
			return
		}
	}

	// The two UNGATED shapes, taken before any account/app is read out of the
	// path. Both serve a publisher-built object from under status/, whose
	// contents are by construction only what the publisher already chose to
	// publish — so gating them would gate nothing (ruling 10).
	switch {
	case len(parts) == 1: // /ledgers — path.Clean folds /ledgers/ into this
		h.serveLedgerAsset(w, r, ledgerPageKey, ledgerPageCT)
		return
	case len(parts) == 2 && parts[1] == ledgerIndexSegment: // /ledgers/index.json
		h.serveLedgerAsset(w, r, ledgerIndexKey, "application/json")
		return
	case len(parts) < 3:
		// /ledgers/<sqid>. There is no account-level shape, page or object:
		// serving one would answer "does this account exist" in the single
		// path position that sits ABOVE every manifest gate.
		http.NotFound(w, r)
		return
	}

	sqid, app := parts[1], parts[2]
	rest := parts[3:]
	// OBJECT shapes are decided BEFORE page shapes, so a published object can
	// never be reinterpreted as a page: ledgers.json stays the app's JSON
	// index rather than becoming a page for a ledger named "ledgers.json"
	// (which ValidName rejects anyway — no ledger name contains a dot).
	obj, isObject := ledgerShape(rest)
	// pageLedger is the chain a page request is for, "" for the app page.
	pageLedger := ""
	if !isObject {
		switch {
		case len(rest) == 0: // /ledgers/<sqid>/<app> — the app page
		case len(rest) == 1 && ledger.ValidName(rest[0]): // .../<ledger> — the chain page
			pageLedger = rest[0]
		default:
			http.NotFound(w, r)
			return
		}
	}

	// The negative half of the gate, checked BEFORE the store: a miss is
	// never recorded by get (it only caches successful reads), and
	// status-kind responses never enter the shared response cache, so
	// without this every probe at a made-up account/app costs one bucket GET
	// — and the prober writes the path.
	mkey := ledger.ManifestKey(sqid, app)
	if h.missFresh(mkey) {
		http.NotFound(w, r)
		return
	}
	mb, _, err := h.get(r.Context(), mkey, "application/json")
	if err != nil {
		// Only a genuine not-found is REMEMBERED. That is what the negative
		// cache is for: a prober names manifests that do not exist, and the
		// store answers os.ErrNotExist (release.Store's contract). Any other
		// error is a blip — a throttle, an expired credential — and stamping
		// it would take a live public app dark for the full TTL because the
		// bucket hiccuped once while this key's positive cache happened to be
		// cold. This request still 404s (fail-closed: nothing readable said
		// public); the next one retries.
		if errors.Is(err, os.ErrNotExist) {
			h.markMiss(mkey)
		}
		http.NotFound(w, r) // fail-closed: no readable manifest = not public
		return
	}
	var m ledger.Manifest
	if err := json.Unmarshal(mb, &m); err != nil || !m.Public {
		h.markMiss(mkey)
		http.NotFound(w, r)
		return
	}
	if !isObject {
		// Page shapes, gated exactly like the objects beside them (ruling
		// 10): a page URL must never be a cheaper existence oracle than the
		// JSON it wraps. public:true is the whole gate at the app level; a
		// chain page also needs the allowlist, because "this app is public"
		// must not confirm which chains it accrues privately.
		if pageLedger != "" && !slices.Contains(m.Ledgers, pageLedger) {
			http.NotFound(w, r)
			return
		}
		h.serveLedgerAsset(w, r, ledgerPageKey, ledgerPageCT)
		return
	}

	// obj.ledger is "" only for ledgers.json, the app's OWN published index,
	// which the app is publishing by setting public:true. Everything else
	// names a ledger and must be on the allowlist.
	if obj.ledger != "" && !slices.Contains(m.Ledgers, obj.ledger) {
		http.NotFound(w, r)
		return
	}

	key := strings.TrimPrefix(p, "/")
	ctype := obj.ctype
	// Sniffing is what would turn an opaque blob into something a browser
	// executes in this origin's context; the ledger's bytes are arbitrary
	// tenant content, so pin the declared type on every response, both
	// classes.
	w.Header().Set("X-Content-Type-Options", "nosniff")

	if obj.immutable {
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

// serveLedgerAsset serves one publisher-built asset of the ledger branch: the
// viewer shell (every human-facing ledger path) or the discovery index.
//
// The key is a CONSTANT, never derived from the request path. That is what
// makes every page shape traversal-proof by construction — a page URL selects
// WHICH GATE applies, never which object comes back — and it is why serving
// pages for N apps is one cached asset read per TTL rather than one key per
// app.
//
// Both assets are in the MUTABLE cache class: the lease holder republishes
// them on every 5-minute pass, so they ride h.get's 60s TTL and go out with
// NO Cache-Control, exactly like HEAD.json. A year-long immutable header here
// would strand a reader on an old viewer with no way to invalidate it.
//
// Size discipline: h.get bounds its cache by EXISTENCE, not by bytes (it
// records an entry only after a successful read of a key that exists), and
// these are two fixed keys. The discovery index is the largest object on the
// branch — a few MiB at the publisher's 1024-app cap — but it is one entry,
// refreshed once per TTL, that no prober can multiply, which is the same
// bargain fleet.json already makes. The unbounded object set (entries, blobs)
// stays uncached, below.
//
// That same 1024-app cap is also a CLIENT cost, not just a server one: the
// nav fetches this index on every fleet/ledger page load, so its size is
// bandwidth every visiting browser pays, not only memory this handler's
// cache holds.
//
// A missing or unreadable asset is the branch's usual bare 404, not the fleet
// page's 503: the "nothing honest left to serve" contract belongs to the
// fleet page's own objects, and a status host that has not published ledgers
// yet simply has no ledger pages.
func (h *statusHandler) serveLedgerAsset(w http.ResponseWriter, r *http.Request, key, ctype string) {
	body, ct, err := h.get(r.Context(), key, ctype)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	// Same reason as the object shapes: this origin also serves arbitrary
	// tenant bytes, so every response on the branch pins its declared type.
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", ct)
	w.Write(body)
}

// ledgerImmutableCacheControl is what entries and blobs are served with: a
// year, immutable. Content-addressed keys make that safe, and it is what
// keeps the caching of an unbounded object set in browsers and CDNs instead
// of this process's memory. ledgers.json and HEAD.json deliberately get NO
// Cache-Control — they are the mutable head of the chain and their freshness
// is the 60s server-side TTL's job, not a client's.
const ledgerImmutableCacheControl = "public, max-age=31536000, immutable"

// ledgerObject is everything the path shape alone decides about a servable
// ledger object — before any manifest is consulted.
type ledgerObject struct {
	// ctype comes from the SHAPE, never from the key's suffix: a blob is
	// named by its sha256 and a tenant may well upload one whose sha ends
	// ".json". Blobs are opaque bytes, and the shape is what knows that.
	ctype string
	// immutable selects the cache class documented on serveLedger.
	immutable bool
	// ledger is the ledger name this object belongs to, or "" for the
	// app-level index (ledgers.json) — the allowlist gate keys off it.
	ledger string
}

// ledgerShape is the object-shape allowlist inside one app's ledger subtree,
// given the path segments AFTER ledgers/<sqid>/<app>/. The ledger primitive
// writes exactly four shapes (internal/ledger/ledger.go's key builders) and
// the edge publishes exactly those: living under a public app's prefix is
// not, by itself, a reason to hand an object to the internet. Same allowlist
// spirit as statusRoutes, one level down. One switch decides shape, content
// type, cache class and owning ledger together, so those four cannot drift
// apart as shapes are added.
func ledgerShape(rest []string) (ledgerObject, bool) {
	const jsonCT, blobCT = "application/json", "application/octet-stream"
	switch {
	case len(rest) == 1 && rest[0] == "ledgers.json": // ledgers/<sqid>/<app>/ledgers.json
		return ledgerObject{ctype: jsonCT}, true
	case len(rest) == 2 && rest[1] == "HEAD.json": // .../<ledger>/HEAD.json
		return ledgerObject{ctype: jsonCT, ledger: rest[0]}, true
	case len(rest) == 3 && rest[1] == "entries" && strings.HasSuffix(rest[2], ".json"):
		return ledgerObject{ctype: jsonCT, immutable: true, ledger: rest[0]}, true
	case len(rest) == 3 && rest[1] == "blobs": // .../<ledger>/blobs/<sha>
		return ledgerObject{ctype: blobCT, immutable: true, ledger: rest[0]}, true
	}
	return ledgerObject{}, false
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
