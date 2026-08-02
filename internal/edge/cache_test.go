package edge

import (
	"net/http"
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
	c.Put(key, resp)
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
	c.Put(key, resp)
	if _, ok := c.Get(key); ok {
		t.Fatal("expected miss on expired entry")
	}
}

func TestCachePutOverMaxBodyBytesIsDropped(t *testing.T) {
	c := NewCache(10, 4) // 4-byte cap
	key := CacheKey{Host: "a", Method: "GET", Path: "/event"}
	resp := &CachedResponse{StatusCode: 200, Header: http.Header{}, Body: []byte("way too big"), StoredAt: time.Now(), TTL: time.Minute}
	c.Put(key, resp)
	if _, ok := c.Get(key); ok {
		t.Fatal("expected oversized body to never be cached")
	}
}

func TestCacheEvictsLeastRecentlyUsedAtCapacity(t *testing.T) {
	c := NewCache(2, 1<<20)
	mk := func(p string) CacheKey { return CacheKey{Host: "a", Method: "GET", Path: p} }
	put := func(p string) {
		c.Put(mk(p), &CachedResponse{StatusCode: 200, Header: http.Header{}, Body: []byte(p), StoredAt: time.Now(), TTL: time.Minute})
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

func TestCachePurgeURLRemovesAllVaryVariants(t *testing.T) {
	c := NewCache(10, 1<<20)
	en := CacheKey{Host: "a", Method: "GET", Path: "/event", VaryValue: "en"}
	fr := CacheKey{Host: "a", Method: "GET", Path: "/event", VaryValue: "fr"}
	other := CacheKey{Host: "a", Method: "GET", Path: "/other"}
	mkResp := func(b string) *CachedResponse {
		return &CachedResponse{StatusCode: 200, Header: http.Header{}, Body: []byte(b), StoredAt: time.Now(), TTL: time.Minute}
	}
	c.Put(en, mkResp("en"))
	c.Put(fr, mkResp("fr"))
	c.Put(other, mkResp("other"))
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
