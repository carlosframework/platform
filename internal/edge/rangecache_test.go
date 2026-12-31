package edge

// The response LRU and byte ranges (#368). The LRU's key carries no range,
// so a stored part would be replayed as the whole file, and a stored whole
// would answer a player that asked for a part. A ranged request therefore
// never reads the LRU or fills it, and a partial answer is never stored,
// whoever asked for it.

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

var rangeCacheBody = bytes.Repeat([]byte("0123456789"), 200)

// rangeCacheApp serves rangeCacheBody as a Go app does, with
// http.ServeContent and a shareable lifetime, and counts its requests.
func rangeCacheApp(t *testing.T) (*Edge, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.Header().Set("ETag", `"v1"`)
		http.ServeContent(w, r, "track.mp3", time.Time{}, bytes.NewReader(rangeCacheBody))
	}))
	t.Cleanup(ts.Close)
	e := newRangeCacheEdge(t)
	addCacheRoute(t, e, ts.Listener.Addr().String())
	return e, &n
}

func newRangeCacheEdge(t *testing.T) *Edge {
	t.Helper()
	e, err := New(openReg(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func rangeCacheGet(t *testing.T, e *Edge, method string, header map[string]string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(method, "http://"+doorCacheHost+"/track.mp3", nil)
	req.Host = doorCacheHost
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec.Result()
}

func wantWhole(t *testing.T, res *http.Response, when string) {
	t.Helper()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK || !bytes.Equal(body, rangeCacheBody) || res.Header.Get("Content-Range") != "" {
		t.Fatalf("%s: GET = %d, %d bytes, Content-Range %q; want 200 and all %d bytes",
			when, res.StatusCode, len(body), res.Header.Get("Content-Range"), len(rangeCacheBody))
	}
}

func wantPart(t *testing.T, res *http.Response, contentRange string, want []byte, when string) {
	t.Helper()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusPartialContent || !bytes.Equal(body, want) || res.Header.Get("Content-Range") != contentRange {
		t.Fatalf("%s: ranged GET = %d, %d bytes, Content-Range %q; want 206, %d bytes, %q",
			when, res.StatusCode, len(body), res.Header.Get("Content-Range"), len(want), contentRange)
	}
}

// Safari opens a track with bytes=0-1. The next plain GET gets the file.
func TestARangedAnswerIsNeverReplayedAsTheWholeFile(t *testing.T) {
	e, n := rangeCacheApp(t)
	wantPart(t, rangeCacheGet(t, e, http.MethodGet, map[string]string{"Range": "bytes=0-1"}), "bytes 0-1/2000", rangeCacheBody[:2], "first")
	wantWhole(t, rangeCacheGet(t, e, http.MethodGet, nil), "after the range")
	// The control: the whole file is still cached for the next plain GET.
	wantWhole(t, rangeCacheGet(t, e, http.MethodGet, nil), "again")
	if got := n.Load(); got != 2 {
		t.Fatalf("the app saw %d requests, want 2: the second plain GET is a hit", got)
	}
}

// Two ranges of one URL are two answers, and neither is the cached whole.
func TestARangedRequestIsNeverAnsweredFromTheLRU(t *testing.T) {
	e, _ := rangeCacheApp(t)
	wantWhole(t, rangeCacheGet(t, e, http.MethodGet, nil), "prime")
	wantPart(t, rangeCacheGet(t, e, http.MethodGet, map[string]string{"Range": "bytes=10-19"}), "bytes 10-19/2000", rangeCacheBody[10:20], "over a cached whole")
	wantPart(t, rangeCacheGet(t, e, http.MethodGet, map[string]string{"Range": "bytes=1995-"}), "bytes 1995-1999/2000", rangeCacheBody[1995:], "a second range")
	wantWhole(t, rangeCacheGet(t, e, http.MethodGet, nil), "after both")
}

// A stale If-Range makes the app answer 200 with everything. It is right for
// this request and still not stored: a ranged request fills nothing.
func TestARangedRequestNeverFillsTheLRU(t *testing.T) {
	e, n := rangeCacheApp(t)
	wantWhole(t, rangeCacheGet(t, e, http.MethodGet, map[string]string{"Range": "bytes=0-1", "If-Range": `"old"`}), "stale If-Range")
	wantWhole(t, rangeCacheGet(t, e, http.MethodGet, nil), "after it")
	if got := n.Load(); got != 2 {
		t.Fatalf("the app saw %d requests, want 2", got)
	}
}

// An app can answer in part unasked (it read the range from the query, or a
// proxy of its own added one). A part is never stored: neither a 206 with no
// Content-Range, which is how several ranges at once are answered, nor any
// status with one.
func TestAPartialAnswerToAPlainRequestIsNotStored(t *testing.T) {
	for _, c := range []struct {
		status       int
		contentRange string
	}{
		{http.StatusPartialContent, "bytes 0-1/2000"},
		{http.StatusPartialContent, ""},
		{http.StatusOK, "bytes 0-1/2000"},
	} {
		var n atomic.Int64
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n.Add(1)
			w.Header().Set("Cache-Control", "public, max-age=60")
			if c.contentRange != "" {
				w.Header().Set("Content-Range", c.contentRange)
			}
			w.WriteHeader(c.status)
			w.Write(rangeCacheBody[:2])
		}))
		t.Cleanup(ts.Close)
		e := newRangeCacheEdge(t)
		addCacheRoute(t, e, ts.Listener.Addr().String())
		for range 2 {
			rangeCacheGet(t, e, http.MethodGet, nil).Body.Close()
		}
		if got := n.Load(); got != 2 {
			t.Errorf("status %d, Content-Range %q: the app saw %d requests, want 2: the part was stored", c.status, c.contentRange, got)
		}
	}
}

// The predicate at the cache and the store themselves, whatever ServeHTTP
// decided first (as TestLRUBypassedAtTheCacheAndTheStore does for the door).
func TestARangeIsRefusedAtTheCacheAndTheStore(t *testing.T) {
	e := &Edge{cache: NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes)}
	plain := httptest.NewRequest(http.MethodGet, "http://"+doorCacheHost+"/track.mp3", nil)
	plain.Host = doorCacheHost
	ranged := plain.Clone(plain.Context())
	ranged.Header.Set("Range", "bytes=0-1")
	key := cacheKeyFor(plain, doorCacheHost)
	const served = "served"
	store := func(r *http.Request) {
		rec := &recordingResponseWriter{ResponseWriter: httptest.NewRecorder(), request: r, cacheable: true,
			maxBody: DefaultCacheMaxBodyBytes, served: served}
		rec.Header().Set("Cache-Control", "public, max-age=60")
		rec.WriteHeader(http.StatusOK)
		rec.Write(rangeCacheBody)
		e.maybeStore(key, rec)
	}
	store(ranged)
	if _, hit := e.cache.GetForRoute(key, plain, served); hit {
		t.Fatal("maybeStore stored the answer to a ranged request")
	}
	store(plain)
	if _, hit := e.cache.GetForRoute(key, plain, served); !hit {
		t.Fatal("precondition: the plain answer was not stored")
	}
	if _, hit := e.cache.GetForRoute(key, ranged, served); hit {
		t.Error("GetForRoute answered a ranged request")
	}
	if _, hit := e.cache.GetFor(key, ranged); hit {
		t.Error("GetFor answered a ranged request")
	}
}
