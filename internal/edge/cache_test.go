package edge

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCacheGetMissOnEmpty(t *testing.T) {
	c := NewCache(10, 1<<20)
	if _, ok := c.Get(CacheKey{Host: "a", Method: "GET", Path: "/"}); ok {
		t.Fatal("expected miss on empty cache")
	}
}

func TestCachePutThenGetHits(t *testing.T) {
	c := NewCache(10, 1<<20)
	key := CacheKey{Host: "a", Method: "GET", Path: "/event"}
	resp := &CachedResponse{StatusCode: 200, Header: http.Header{}, Body: []byte("hi"), StoredAt: time.Now(), TTL: time.Minute}
	c.Put(key, "", resp)
	got, ok := c.Get(key)
	if !ok {
		t.Fatal("expected hit after put")
	}
	if string(got.Body) != "hi" {
		t.Fatalf("body = %q, want %q", got.Body, "hi")
	}
}

func TestCacheEntryExpiresAfterTTL(t *testing.T) {
	c := NewCache(10, 1<<20)
	key := CacheKey{Host: "a", Method: "GET", Path: "/event"}
	resp := &CachedResponse{StatusCode: 200, Header: http.Header{}, Body: []byte("hi"), StoredAt: time.Now().Add(-2 * time.Minute), TTL: time.Minute}
	c.Put(key, "", resp)
	if _, ok := c.Get(key); ok {
		t.Fatal("expected miss on expired entry")
	}
}

func TestCachePutOverMaxBodyBytesIsDropped(t *testing.T) {
	c := NewCache(10, 4) // 4-byte cap
	key := CacheKey{Host: "a", Method: "GET", Path: "/event"}
	resp := &CachedResponse{StatusCode: 200, Header: http.Header{}, Body: []byte("way too big"), StoredAt: time.Now(), TTL: time.Minute}
	c.Put(key, "", resp)
	if _, ok := c.Get(key); ok {
		t.Fatal("expected oversized body to never be cached")
	}
}

func TestCacheEvictsLeastRecentlyUsedAtCapacity(t *testing.T) {
	c := NewCache(2, 1<<20)
	mk := func(p string) CacheKey { return CacheKey{Host: "a", Method: "GET", Path: p} }
	put := func(p string) {
		c.Put(mk(p), "", &CachedResponse{StatusCode: 200, Header: http.Header{}, Body: []byte(p), StoredAt: time.Now(), TTL: time.Minute})
	}
	put("/one")
	put("/two")
	c.Get(mk("/one")) // touch /one so /two becomes the LRU victim
	put("/three")
	if _, ok := c.Get(mk("/two")); ok {
		t.Fatal("expected /two to have been evicted as least-recently-used")
	}
	if _, ok := c.Get(mk("/one")); !ok {
		t.Fatal("expected /one to survive (recently touched)")
	}
	if _, ok := c.Get(mk("/three")); !ok {
		t.Fatal("expected /three to have been inserted")
	}
}

// varyOf reports the Vary field value the response behind k must have carried:
// a key only has a VaryValue because its response varied by something, and Put
// needs to be told which something.
func varyOf(k CacheKey) string {
	if k.VaryValue == "" {
		return ""
	}
	return "Accept-Language"
}

// The Vary names travel with the entry, so one URL holds as many schemes as
// its responses produce. A response that carries no Vary no longer invalidates
// the variants stored from Vary-carrying ones: both stay reachable, and each
// request is matched against the scheme its own shape produced.
//
// This replaces a test that pinned the opposite — the old design kept ONE Vary
// scheme per URL, so storing a non-varying response swept every varying entry
// beside it.
func TestCacheMixedVarySchemesCoexistForOneURL(t *testing.T) {
	c := NewCache(10, 1<<20)
	uk := CacheKey{Host: "a", Method: "GET", Path: "/page"}.urlKey()
	mkResp := func(b string) *CachedResponse {
		return &CachedResponse{StatusCode: 200, Header: http.Header{}, Body: []byte(b), StoredAt: time.Now(), TTL: time.Minute}
	}

	varied := CacheKey{Host: "a", Method: "GET", Path: "/page", VaryValue: "Origin=https://x;"}
	c.Put(varied, "Origin", mkResp("cors"))
	plain := CacheKey{Host: "a", Method: "GET", Path: "/page"}
	c.Put(plain, "", mkResp("plain"))

	c.mu.Lock()
	variants := len(c.byURL[uk])
	c.mu.Unlock()
	if variants != 2 {
		t.Fatalf("URL holds %d entries, want 2 — a response with no Vary must not evict the variants stored from Vary-carrying ones", variants)
	}

	// An Origin-bearing request resolves to the Origin variant; anything else
	// to the non-varying one.
	corsReq := httptest.NewRequest("GET", "http://a/page", nil)
	corsReq.Header.Set("Origin", "https://x")
	if got, ok := c.GetFor(plain, corsReq); !ok || string(got.Body) != "cors" {
		t.Fatalf("GetFor(Origin: https://x) = %v, %v; want the cors body — the varying entry is the one selected on this request's headers", got, ok)
	}
	if got, ok := c.GetFor(plain, httptest.NewRequest("GET", "http://a/page", nil)); !ok || string(got.Body) != "plain" {
		t.Fatalf("GetFor(no Origin) = %v, %v; want the plain body", got, ok)
	}
}

// Two responses that named different Vary headers must never share a slot,
// even when their rendered VaryValues collide. varyValue writes "Name=value;"
// pairs, so `A: b;C=d` under Vary: A renders exactly what `A: b` + `C: d`
// renders under Vary: A, C. With Vary out of the key the second store would
// overwrite the first's body while leaving the first's names on the entry, and
// the next request matching those names would be served a body computed for
// entirely different headers.
func TestCacheCollidingVaryValuesUnderDifferentSchemesStaySeparate(t *testing.T) {
	c := NewCache(10, 1<<20)
	mkResp := func(b string) *CachedResponse {
		return &CachedResponse{StatusCode: 200, Header: http.Header{}, Body: []byte(b), StoredAt: time.Now(), TTL: time.Minute}
	}
	const collide = "A=b;C=d;"
	key := CacheKey{Host: "a", Method: "GET", Path: "/page", VaryValue: collide}
	c.Put(key, "A", mkResp("selected-on-A"))
	c.Put(key, "A, C", mkResp("selected-on-A-and-C"))

	c.mu.Lock()
	variants := len(c.byURL[key.urlKey()])
	c.mu.Unlock()
	if variants != 2 {
		t.Fatalf("URL holds %d entries, want 2 — different Vary schemes rendering the same VaryValue are different variants", variants)
	}

	// The request that only matches Vary: A must get that response, not the
	// one computed for a request carrying both headers.
	req := httptest.NewRequest("GET", "http://a/page", nil)
	req.Header.Set("A", "b;C=d")
	if got, ok := c.GetFor(CacheKey{Host: "a", Method: "GET", Path: "/page"}, req); !ok || string(got.Body) != "selected-on-A" {
		t.Fatalf("GetFor(A: b;C=d) = %v, %v; want selected-on-A", got, ok)
	}
}

// A variant whose stored response has expired must not be returned, and must
// not shadow a live variant that also matches. The scan evicts what it walks
// past, so the expired entry is gone afterwards too.
func TestCacheGetForSkipsAndEvictsExpiredVariants(t *testing.T) {
	c := NewCache(10, 1<<20)
	base := CacheKey{Host: "a", Method: "GET", Path: "/page"}
	stale := CacheKey{Host: "a", Method: "GET", Path: "/page", VaryValue: "Accept-Language=en;"}
	c.Put(stale, "Accept-Language", &CachedResponse{
		StatusCode: 200, Header: http.Header{}, Body: []byte("stale-en"),
		StoredAt: time.Now().Add(-2 * time.Minute), TTL: time.Minute,
	})
	c.Put(base, "", &CachedResponse{
		StatusCode: 200, Header: http.Header{}, Body: []byte("plain"),
		StoredAt: time.Now(), TTL: time.Minute,
	})

	req := httptest.NewRequest("GET", "http://a/page", nil)
	req.Header.Set("Accept-Language", "en")
	if got, ok := c.GetFor(base, req); !ok || string(got.Body) != "plain" {
		t.Fatalf("GetFor = %v, %v; want the live non-varying entry — an expired variant must neither be served nor shadow a live match", got, ok)
	}
	c.mu.Lock()
	variants := len(c.byURL[base.urlKey()])
	c.mu.Unlock()
	if variants != 1 {
		t.Fatalf("URL holds %d entries after the lookup, want 1 — the expired variant should have been evicted on the way past", variants)
	}
}

// The per-URL cap bounds a URL's variants across every Vary scheme it holds,
// not per scheme: an app flip-flopping between schemes must not be able to
// multiply its own allowance.
func TestCacheVariantCapSpansVarySchemes(t *testing.T) {
	c := NewCache(1000, 1<<20)
	uk := CacheKey{Host: "a", Method: "GET", Path: "/page"}.urlKey()
	for i := 0; i < 4*maxVaryVariantsPerURL; i++ {
		// Alternate two schemes, each with its own fresh value every round.
		vary := "Accept-Language"
		if i%2 == 1 {
			vary = "Origin"
		}
		k := CacheKey{Host: "a", Method: "GET", Path: "/page", VaryValue: fmt.Sprintf("%s=v%d;", vary, i)}
		c.Put(k, vary, &CachedResponse{StatusCode: 200, Header: http.Header{}, Body: []byte("x"), StoredAt: time.Now(), TTL: time.Minute})
	}
	c.mu.Lock()
	n := len(c.byURL[uk])
	c.mu.Unlock()
	if n > maxVaryVariantsPerURL {
		t.Fatalf("one URL holds %d cached variants across two Vary schemes, want at most %d", n, maxVaryVariantsPerURL)
	}
}

// A deploy replaces the code behind a host, so every cached page for it is
// suspect — PurgeHost drops all of them, across paths and Vary variants, and
// nothing belonging to any other host.
func TestCachePurgeHostRemovesEveryEntryForThatHost(t *testing.T) {
	c := NewCache(100, 1<<20)
	mkResp := func(b string) *CachedResponse {
		return &CachedResponse{StatusCode: 200, Header: http.Header{}, Body: []byte(b), StoredAt: time.Now(), TTL: time.Minute}
	}
	keys := []CacheKey{
		{Host: "a", Method: "GET", Path: "/one"},
		{Host: "a", Method: "GET", Path: "/two", VaryValue: "en"},
		{Host: "a", Method: "GET", Path: "/two", VaryValue: "fr"},
		{Host: "a", Method: "HEAD", Path: "/one"},
		{Host: "a", Method: "GET", Path: "/one", RawQuery: "page=2"},
	}
	for _, k := range keys {
		c.Put(k, varyOf(k), mkResp(k.Path))
	}
	other := CacheKey{Host: "b", Method: "GET", Path: "/one"}
	c.Put(other, "", mkResp("b/one"))

	if n := c.PurgeHost("a"); n != len(keys) {
		t.Fatalf("PurgeHost removed %d entries, want %d", n, len(keys))
	}
	for _, k := range keys {
		if _, ok := c.Get(k); ok {
			t.Fatalf("entry %+v survived PurgeHost", k)
		}
	}
	if _, ok := c.Get(other); !ok {
		t.Fatal("PurgeHost(\"a\") must leave host b's entries untouched")
	}
	if n := c.PurgeHost("nobody"); n != 0 {
		t.Fatalf("PurgeHost on an uncached host removed %d, want 0", n)
	}
}

// An attacker pumping distinct query strings at one path must not be able to
// evict the rest of the fleet's cache: the per-path cap bounds how many
// entries a single path can occupy, independent of the global LRU.
func TestCacheQueryStringFloodIsBoundedPerPath(t *testing.T) {
	c := NewCache(1000, 1<<20)
	for i := 0; i < 10*maxEntriesPerPath; i++ {
		k := CacheKey{Host: "a", Method: "GET", Path: "/event", RawQuery: fmt.Sprintf("x=%d", i)}
		c.Put(k, "", &CachedResponse{StatusCode: 200, Header: http.Header{}, Body: []byte("x"), StoredAt: time.Now(), TTL: time.Minute})
	}
	c.mu.Lock()
	n := len(c.byPath[cachePathKey{Host: "a", Method: "GET", Path: "/event"}])
	total := len(c.entries)
	c.mu.Unlock()
	if n > maxEntriesPerPath {
		t.Fatalf("one path holds %d cached entries, want at most %d", n, maxEntriesPerPath)
	}
	if total > maxEntriesPerPath {
		t.Fatalf("cache holds %d entries after a query-string flood, want at most %d", total, maxEntriesPerPath)
	}
}

func TestCachePurgeURLRemovesAllVaryVariants(t *testing.T) {
	c := NewCache(10, 1<<20)
	en := CacheKey{Host: "a", Method: "GET", Path: "/event", VaryValue: "en"}
	fr := CacheKey{Host: "a", Method: "GET", Path: "/event", VaryValue: "fr"}
	other := CacheKey{Host: "a", Method: "GET", Path: "/other"}
	mkResp := func(b string) *CachedResponse {
		return &CachedResponse{StatusCode: 200, Header: http.Header{}, Body: []byte(b), StoredAt: time.Now(), TTL: time.Minute}
	}
	c.Put(en, "Accept-Language", mkResp("en"))
	c.Put(fr, "Accept-Language", mkResp("fr"))
	c.Put(other, "", mkResp("other"))
	n := c.PurgeURL("a", "/event", "")
	if n != 2 {
		t.Fatalf("purged %d entries, want 2", n)
	}
	if _, ok := c.Get(en); ok {
		t.Fatal("expected en variant purged")
	}
	if _, ok := c.Get(fr); ok {
		t.Fatal("expected fr variant purged")
	}
	if _, ok := c.Get(other); !ok {
		t.Fatal("expected unrelated URL to survive purge")
	}
}
