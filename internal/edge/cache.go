package edge

import (
	"container/list"
	"net/http"
	"sync"
	"time"
)

// Admission caps that bound how much of the cache any single URL or path can
// occupy, independent of the global LRU. The global LRU alone does not stop
// one URL from being pumped full of noise entries that then evict OTHER
// hosts' useful entries — a crawler sending Accept-Language: xx-1 … xx-4096
// (distinct Vary variants) or ?x=1 … ?x=4096 (distinct query strings, part of
// the key because correctness requires it: different query strings can mean
// different content) would otherwise flush the whole cache on demand.
//
// Two caps, because the two floods land on different key components:
//   - maxVaryVariantsPerURL bounds the Vary variants of one exact URL
//     (host+method+path+query).
//   - maxEntriesPerPath bounds everything under one path regardless of query
//     string or variant, which is what actually bounds a query-string flood.
//
// Both evict the oldest entry in their group (by StoredAt) when exceeded.
const (
	maxVaryVariantsPerURL = 8
	maxEntriesPerPath     = 32
)

// CacheKey is the full key for a cached response, including Host, Method, Path, RawQuery,
// and VaryValue (concatenation of request-header values named by the response's Vary header).
type CacheKey struct {
	Host      string // request Host header, exact match
	Method    string // "GET" or "HEAD"
	Path      string
	RawQuery  string
	VaryValue string // concatenation of request-header values named by the response's own Vary header; "" if Vary absent
}

// CachedResponse holds a cached HTTP response along with TTL and storage time.
type CachedResponse struct {
	StatusCode int
	Header     http.Header
	Body       []byte
	StoredAt   time.Time
	TTL        time.Duration
}

// Cache is an in-memory, per-host response cache for cacheable GET/HEAD
// responses. It exists to let the edge answer bot/crawler/repeat traffic
// without invoking the hibernation activator (edge.go's ServeHTTP checks
// it before ever reaching the activator) — see
// docs/superpowers/specs/2026-08-02-edge-cache-before-wake-design.md.
// A nil *Cache disables caching entirely; callers must nil-check before use.
type Cache struct {
	mu           sync.Mutex
	maxEntries   int
	maxBodyBytes int
	order        *list.List // MRU at front, LRU at back
	entries      map[cacheFullKey]*list.Element
	byURL        map[cacheURLKey]map[cacheFullKey]*list.Element  // urlKey -> its Vary variants
	byPath       map[cachePathKey]map[cacheFullKey]*list.Element // pathKey -> every entry under that path
	// varyNames records, per URL, the raw Vary header value of the most recent
	// response stored for that URL. It is what makes the two-phase lookup
	// possible: at request time the response's Vary header isn't known yet, so
	// GetFor replays the last one seen to compute the same VaryValue Put
	// stored the entry under. Dropped when a URL's last entry goes away, so it
	// can't grow without bound.
	//
	// "Most recent", emphatically, not "first ever". A URL whose responses
	// vary conditionally (CORS middleware emitting Vary: Origin only for
	// Origin-bearing requests) would otherwise be poisoned by a single
	// request: the remembered names outlive the response that set them, later
	// non-varying responses are stored under the empty variant, and every
	// lookup keeps resolving against names nothing is stored under — a
	// permanent miss on that URL, which on a hibernating route is a permanent
	// wake per request. Put rewrites this record on every store, so a URL that
	// stops varying stops being resolved against stale names.
	varyNames map[cacheURLKey]string
}

type cacheURLKey struct {
	Host, Method, Path, RawQuery string
}

type cachePathKey struct {
	Host, Method, Path string
}

type cacheFullKey struct {
	cacheURLKey
	VaryValue string
}

type cacheEntry struct {
	key  cacheFullKey
	resp *CachedResponse
}

// NewCache creates a new cache with the given capacity (max entries) and max body size.
func NewCache(maxEntries, maxBodyBytes int) *Cache {
	return &Cache{
		maxEntries:   maxEntries,
		maxBodyBytes: maxBodyBytes,
		order:        list.New(),
		entries:      make(map[cacheFullKey]*list.Element),
		byURL:        make(map[cacheURLKey]map[cacheFullKey]*list.Element),
		byPath:       make(map[cachePathKey]map[cacheFullKey]*list.Element),
		varyNames:    make(map[cacheURLKey]string),
	}
}

func (k CacheKey) urlKey() cacheURLKey {
	return cacheURLKey{Host: k.Host, Method: k.Method, Path: k.Path, RawQuery: k.RawQuery}
}

func (k CacheKey) fullKey() cacheFullKey {
	return cacheFullKey{cacheURLKey: k.urlKey(), VaryValue: k.VaryValue}
}

func (k cacheURLKey) pathKey() cachePathKey {
	return cachePathKey{Host: k.Host, Method: k.Method, Path: k.Path}
}

// Get retrieves a cached response if it exists and has not expired.
// Returns (nil, false) for a miss or an expired entry.
// Expired entries are evicted lazily on lookup, not swept on a timer.
//
// Get takes the VaryValue already resolved by the caller. Request handling
// goes through GetFor instead, which resolves it first — a request can't know
// the response's Vary header until the response exists.
func (c *Cache) Get(key CacheKey) (*CachedResponse, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fk := key.fullKey()
	el, ok := c.entries[fk]
	if !ok {
		return nil, false
	}
	e := el.Value.(*cacheEntry)
	if time.Since(e.resp.StoredAt) > e.resp.TTL {
		c.removeLocked(el)
		return nil, false
	}
	c.order.MoveToFront(el)
	return e.resp, true
}

// GetFor is the request-time lookup: phase one resolves which Vary variant r
// belongs to, phase two does the ordinary Get. baseKey carries everything
// known before the response exists (host, method, path, query) with VaryValue
// left empty.
//
// The Vary header names live on the RESPONSE, so at lookup time the only
// honest source for them is what the last response stored for this URL said
// (c.varyNames). With none on record — no response yet, or the last one
// carried no Vary — the lookup uses an empty VaryValue,
// which is exactly the no-Vary case and keeps that path byte-for-byte as it
// was. Both this and maybeStore compute the variant through varyValue, so
// store and lookup can never drift apart — the bug this method exists to fix
// was precisely that drift: storing under varyValue(request, vary) while
// looking up under "", so a Vary-carrying response never hit.
func (c *Cache) GetFor(baseKey CacheKey, r *http.Request) (*CachedResponse, bool) {
	c.mu.Lock()
	names := c.varyNames[baseKey.urlKey()]
	c.mu.Unlock()
	if names != "" {
		baseKey.VaryValue = varyValue(r, names)
	}
	return c.Get(baseKey)
}

// Put stores a response in the cache. Silently drops a response whose body
// exceeds maxBodyBytes. Evicts the least-recently-used entry when at
// maxEntries, and enforces the per-URL and per-path admission caps so no
// single URL or path can flood the cache (see the cap constants above).
//
// vary is the response's Vary field value — every line of it, comma-joined —
// and "" when the response carried no Vary header at all. It is a separate
// parameter rather than something read back off resp.Header because the caller
// must have computed key.VaryValue from this exact string (edge.go's maybeStore
// does, via varyValue), and because key.VaryValue == "" cannot stand in for
// "no Vary": a response may vary on a header the request never sent, which
// computes an empty value from a very real Vary header.
//
// Put records vary as this URL's Vary scheme so GetFor can resolve the same
// variant on the next request, and — this is the load-bearing half — clears
// or replaces that record when vary changes, including changing to "".
func (c *Cache) Put(key CacheKey, vary string, resp *CachedResponse) {
	if len(resp.Body) > c.maxBodyBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	fk := key.fullKey()
	uk := fk.cacheURLKey
	if vary != c.varyNames[uk] {
		// This URL's Vary scheme changed: it stopped varying, started, or
		// started varying by different headers. Every entry already stored for
		// it was keyed under the OLD scheme, while GetFor will now resolve
		// against the new one — none of them can ever be reached again, so
		// they are pure garbage holding LRU and per-URL-cap space. Dropping
		// them is what keeps a conditionally-varying URL from slowly filling
		// the cache with unreachable variants.
		//
		// The sweep runs before the record is rewritten because removeLocked
		// deletes varyNames[uk] once the URL's last entry goes.
		for _, el := range elementsOf(c.byURL[uk]) {
			c.removeLocked(el)
		}
		if vary == "" {
			delete(c.varyNames, uk)
		} else {
			c.varyNames[uk] = vary
		}
	}
	if el, ok := c.entries[fk]; ok {
		el.Value.(*cacheEntry).resp = resp
		c.order.MoveToFront(el)
		return
	}
	el := c.order.PushFront(&cacheEntry{key: fk, resp: resp})
	c.entries[fk] = el
	if c.byURL[uk] == nil {
		c.byURL[uk] = make(map[cacheFullKey]*list.Element)
	}
	c.byURL[uk][fk] = el
	pk := uk.pathKey()
	if c.byPath[pk] == nil {
		c.byPath[pk] = make(map[cacheFullKey]*list.Element)
	}
	c.byPath[pk][fk] = el

	c.capGroupLocked(c.byURL[uk], maxVaryVariantsPerURL, el)
	c.capGroupLocked(c.byPath[pk], maxEntriesPerPath, el)
	for len(c.entries) > c.maxEntries {
		victim := c.order.Back()
		if victim == nil {
			break
		}
		c.removeLocked(victim)
	}
}

// capGroupLocked drops the oldest entries (by StoredAt) from one admission
// group until it holds at most max, never dropping keep (the entry just
// inserted — evicting it would make the flood self-defeating in the wrong
// direction, turning every request into a permanent miss AND a permanent
// insert). Caller must hold c.mu.
func (c *Cache) capGroupLocked(group map[cacheFullKey]*list.Element, max int, keep *list.Element) {
	for len(group) > max {
		var oldest *list.Element
		for _, el := range group {
			if el == keep {
				continue
			}
			if oldest == nil || el.Value.(*cacheEntry).resp.StoredAt.Before(oldest.Value.(*cacheEntry).resp.StoredAt) {
				oldest = el
			}
		}
		if oldest == nil {
			return
		}
		c.removeLocked(oldest)
	}
}

// removeLocked drops el from every index. Caller must hold c.mu.
func (c *Cache) removeLocked(el *list.Element) {
	e := el.Value.(*cacheEntry)
	c.order.Remove(el)
	delete(c.entries, e.key)
	uk := e.key.cacheURLKey
	if variants := c.byURL[uk]; variants != nil {
		delete(variants, e.key)
		if len(variants) == 0 {
			delete(c.byURL, uk)
			// No entries left for this URL, so the remembered Vary names have
			// nothing to resolve against — dropping them keeps varyNames
			// bounded by the number of live URLs.
			delete(c.varyNames, uk)
		}
	}
	pk := uk.pathKey()
	if group := c.byPath[pk]; group != nil {
		delete(group, e.key)
		if len(group) == 0 {
			delete(c.byPath, pk)
		}
	}
}

// PurgeURL drops every cached variant (every VaryValue) of (host, path, rawQuery)
// for both GET and HEAD methods and returns how many entries it actually removed.
// Returns 0 if none were cached — not an error.
func (c *Cache) PurgeURL(host, path, rawQuery string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	// GET and HEAD are purged together — a write invalidates both.
	for _, method := range [...]string{"GET", "HEAD"} {
		uk := cacheURLKey{Host: host, Method: method, Path: path, RawQuery: rawQuery}
		for _, el := range elementsOf(c.byURL[uk]) {
			c.removeLocked(el)
			n++
		}
	}
	return n
}

// PurgePath drops every cached entry for (host, path) REGARDLESS of query
// string — every query variant and every Vary variant of each, for both GET
// and HEAD — and returns how many it removed.
//
// This is the primitive behind a bare-path Carlos-Purge target. PurgeURL
// needs the exact RawQuery, so an app that wrote to /events/42 and purged
// "/events/42" left /events/42?utm_source=newsletter serving the pre-write
// body until its TTL ran out — the cached copies a campaign or a locale
// switcher created are exactly the ones a reader is most likely to land on.
//
// It rides the byPath index, which already groups entries by
// (Host, Method, Path) for the per-path admission cap, so this costs two map
// lookups rather than a scan. Both method keys are purged for the same reason
// PurgeURL does it: a write invalidates the GET and the HEAD alike.
func (c *Cache) PurgePath(host, path string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, method := range [...]string{"GET", "HEAD"} {
		pk := cachePathKey{Host: host, Method: method, Path: path}
		for _, el := range elementsOf(c.byPath[pk]) {
			c.removeLocked(el)
			n++
		}
	}
	return n
}

// PurgeHost drops every cached entry for host — all paths, all query strings,
// all Vary variants — and returns how many it removed. This is what a deploy
// calls: a fresh process for a host means new code and potentially new
// content, so everything cached from the old one is suspect. A whole-cache
// scan is fine here; it happens once per spawn, not per request.
func (c *Cache) PurgeHost(host string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	var doomed []*list.Element
	for key, el := range c.entries {
		if key.Host == host {
			doomed = append(doomed, el)
		}
	}
	for _, el := range doomed {
		c.removeLocked(el)
	}
	return len(doomed)
}

// elementsOf snapshots a group's elements so the caller can remove them while
// iterating (removeLocked mutates the very map being ranged over).
func elementsOf(group map[cacheFullKey]*list.Element) []*list.Element {
	els := make([]*list.Element, 0, len(group))
	for _, el := range group {
		els = append(els, el)
	}
	return els
}
