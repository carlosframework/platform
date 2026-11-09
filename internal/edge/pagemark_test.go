package edge

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// The page cache's response marker (edge page cache design §4.1; slice 1
// plan Task 5): read once from the final response header into the request's
// holder, stripped from every response on every box, and never an entry in
// today's in-memory LRU.

// markedResponse is a final response to a request carrying a fresh holder,
// with the given Carlos-Page-Cache lines.
func markedResponse(status int, values ...string) *http.Response {
	req := withPageMarkHolder(httptest.NewRequest(http.MethodGet, "http://pm.example.com/", nil))
	resp := &http.Response{StatusCode: status, Header: http.Header{}, Trailer: http.Header{}, Request: req}
	for _, v := range values {
		resp.Header.Add(pageCacheHeader, v)
	}
	return resp
}

func TestPageMarkParses(t *testing.T) {
	marked := func(ignore ...string) pageMark { return pageMark{Marked: true, Ignore: ignore} }
	bad := pageMark{Bad: true}
	for _, tc := range []struct {
		name   string
		values []string
		want   pageMark
	}{
		{"absent", nil, pageMark{}},
		{"on", []string{"on"}, marked()},
		{"on with space", []string{"  on  "}, marked()},
		{"on in capitals", []string{"ON"}, marked()},
		{"one ignored cookie", []string{`on; ignore-cookies="consent"`}, marked("consent")},
		{"two ignored cookies", []string{`on; ignore-cookies="a,b"`}, marked("a", "b")},
		{"spaced list", []string{`on ;ignore-cookies=" a , b "`}, marked("a", "b")},
		{"parameter name in capitals", []string{`on; Ignore-Cookies="a"`}, marked("a")},
		{"empty value", []string{""}, bad},
		{"off", []string{"off"}, bad},
		{"yes", []string{"yes"}, bad},
		{"two lines", []string{"on", "on"}, bad},
		{"comma list", []string{"on, on"}, bad},
		{"trailing semicolon", []string{"on;"}, bad},
		{"parameter first", []string{`ignore-cookies="a"; on`}, bad},
		{"unquoted list", []string{"on; ignore-cookies=a"}, bad},
		{"empty list", []string{`on; ignore-cookies=""`}, bad},
		{"empty name", []string{`on; ignore-cookies="a,,b"`}, bad},
		{"name with a space", []string{`on; ignore-cookies="a b"`}, bad},
		{"name with a semicolon", []string{`on; ignore-cookies="a;b"`}, bad},
		{"escaped quote", []string{`on; ignore-cookies="a\"b"`}, bad},
		{"unterminated quote", []string{`on; ignore-cookies="a`}, bad},
		{"space before equals", []string{`on; ignore-cookies ="a"`}, bad},
		{"repeated parameter", []string{`on; ignore-cookies="a"; ignore-cookies="b"`}, bad},
		{"unknown parameter", []string{`on; max="1"`}, bad},
		{"bare parameter", []string{"on; ignore-cookies"}, bad},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := markedResponse(http.StatusOK, tc.values...)
			takePageMark(resp)
			got := pageMarkOf(resp.Request)
			if got == nil {
				t.Fatal("the holder went missing")
			}
			if !reflect.DeepEqual(*got, tc.want) {
				t.Fatalf("Carlos-Page-Cache %q = %+v, want %+v", tc.values, *got, tc.want)
			}
		})
	}

	t.Run("no holder", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://pm.example.com/", nil)
		if m := pageMarkOf(req); m != nil {
			t.Fatalf("a request with no holder reported %+v", *m)
		}
		resp := &http.Response{StatusCode: 200, Header: http.Header{pageCacheHeader: {"on"}}, Request: req}
		takePageMark(resp) // must not panic
		takePageMark(&http.Response{StatusCode: 200, Header: http.Header{pageCacheHeader: {"on"}}})
		if m := pageMarkOf(req); m != nil {
			t.Fatalf("takePageMark attached a holder: %+v", *m)
		}
	})
	t.Run("informational", func(t *testing.T) {
		resp := markedResponse(http.StatusEarlyHints, "on")
		takePageMark(resp)
		if m := pageMarkOf(resp.Request); m.Marked || m.Bad {
			t.Fatalf("a 103 marked the page: %+v", *m)
		}
	})
	t.Run("trailer only", func(t *testing.T) {
		resp := markedResponse(http.StatusOK)
		resp.Trailer.Set(pageCacheHeader, "on")
		resp.Header.Set(http.TrailerPrefix+pageCacheHeader, "on")
		takePageMark(resp)
		if m := pageMarkOf(resp.Request); m.Marked || m.Bad {
			t.Fatalf("a trailer marked the page: %+v", *m)
		}
	})
	t.Run("read once, then stripped", func(t *testing.T) {
		resp := markedResponse(http.StatusOK, `on; ignore-cookies="consent"`)
		takePageMark(resp)
		stripAssetResponseHeaders(resp.Header)
		if v := resp.Header.Values(pageCacheHeader); len(v) > 0 {
			t.Fatalf("the scrub left %q", v)
		}
		if m := pageMarkOf(resp.Request); !reflect.DeepEqual(*m, marked("consent")) {
			t.Fatalf("after the scrub the holder says %+v", *m)
		}
	})
	t.Run("each final response replaces the record", func(t *testing.T) {
		resp := markedResponse(http.StatusOK, "on")
		takePageMark(resp)
		resp.Header.Del(pageCacheHeader)
		takePageMark(resp)
		if m := pageMarkOf(resp.Request); m.Marked || m.Bad {
			t.Fatalf("an unmarked final response kept the earlier mark: %+v", *m)
		}
	})
}

// markApp answers GET and POST alike as a cacheable page carrying mark (when
// not empty) as its Carlos-Page-Cache header.
func markApp(mark string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Cache-Control", "public, max-age=600")
		if mark != "" {
			w.Header().Set(pageCacheHeader, mark)
		}
		io.WriteString(w, "page "+r.URL.Path)
	}
}

// wantNoPageMark fails when h carries the marker under any key, a trailer
// key included.
func wantNoPageMark(t *testing.T, where string, h http.Header) {
	t.Helper()
	for k, v := range h {
		if strings.Contains(strings.ToLower(k), "page-cache") {
			t.Errorf("%s carried %s %q", where, k, v)
		}
		if strings.EqualFold(k, "Trailer") {
			for _, s := range v {
				if strings.Contains(strings.ToLower(s), "page-cache") {
					t.Errorf("%s announced the marker trailer: %q", where, s)
				}
			}
		}
	}
}

// pmStored returns the LRU's entry for GET host/path, or nil.
func pmStored(e *Edge, host, path string) *CachedResponse {
	resp, ok := e.cache.get(CacheKey{Host: host, Method: http.MethodGet, Path: path})
	if !ok {
		return nil
	}
	return resp
}

// On an edge with no page index, the visitor never sees the marker, on the
// direct and the activator path, GET and POST, cached or not.
func TestPageMarkStrippedFinalHeader(t *testing.T) {
	for _, hibernate := range []bool{false, true} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			for _, mark := range []string{"on", `on; ignore-cookies="consent"`, "garbage"} {
				t.Run(fmt.Sprintf("hibernate=%v/%s/%s", hibernate, method, mark), func(t *testing.T) {
					const host = "pm-final.example.com"
					e, _ := purgeEdge(t, host, hibernate, markApp(mark))
					for i := 0; i < 2; i++ {
						rec := httptest.NewRecorder()
						e.ServeHTTP(rec, httptest.NewRequest(method, "http://"+host+"/p", nil))
						if rec.Code != http.StatusOK || rec.Body.String() != "page /p" {
							t.Fatalf("answer %d = %d %q", i, rec.Code, rec.Body.String())
						}
						wantNoPageMark(t, fmt.Sprintf("answer %d", i), rec.Header())
					}
					if c := pmStored(e, host, "/p"); c != nil {
						wantNoPageMark(t, "the LRU entry", c.Header)
					}
				})
			}
		}
	}
	// The local asset catch's miss and its hit off the store.
	t.Run("asset catch", func(t *testing.T) {
		s := newLAScene(t, assetOK(laBody, pageCacheHeader, "on"))
		first := s.get(t, "/assets/app.js")
		wantCache(t, first, "miss")
		wantNoPageMark(t, "the miss", first.Header())
		second := s.get(t, "/assets/app.js")
		wantCache(t, second, "hit")
		wantNoPageMark(t, "the hit", second.Header())
	})
}

// pmApp sends the marker everywhere an app can: on a 103 beside a Link, on
// the final headers, and as a trailer announced or not, with an X-Kept
// trailer that must still flow.
func pmApp(body string, announced bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Link", "</assets/app.js>; rel=preload")
		h.Set(pageCacheHeader, "on")
		w.WriteHeader(http.StatusEarlyHints)
		h.Del("Link")
		h.Set("Content-Type", "text/html")
		h.Set("Cache-Control", "public, max-age=600")
		h.Set(pageCacheHeader, "on")
		prefix := http.TrailerPrefix
		if announced {
			h.Set("Trailer", "X-Kept, "+pageCacheHeader)
			prefix = ""
		}
		io.WriteString(w, body)
		w.(http.Flusher).Flush()
		h.Set(prefix+"X-Kept", "1")
		h.Set(prefix+pageCacheHeader, "on")
	}
}

// pmFetch requests path from front as host, recording every 1xx.
func pmFetch(t *testing.T, front *httptest.Server, method, host, path string) (*http.Response, []byte, []http.Header) {
	t.Helper()
	req, err := http.NewRequest(method, front.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	var mu sync.Mutex
	var early []http.Header
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		Got1xxResponse: func(code int, h textproto.MIMEHeader) error {
			mu.Lock()
			early = append(early, http.Header(h).Clone())
			mu.Unlock()
			return nil
		},
	}))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	return resp, b, early
}

// A mock older home returns the marker on an ordinary backhaul, in a 103,
// the final headers and a trailer. The visitor sees it nowhere, armed or
// not. Page caching has no arming of its own yet (that is Task 10), so
// "armed" here means this box's asset cache is armed and the far asset
// catch's paths (its uncached forward, its non-canonical fallback, its
// unacknowledged fill) carry the request; "unarmed" stores no asset state,
// so every request is a plain backhaul.
func TestPageMarkStrippedThroughBackhaul(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		unarmed    bool
		noAck      bool
		fill       bool // a fill forwards no 1xx
	}{
		{name: "unarmed", path: "/index.html", unarmed: true},
		{name: "unarmed under a prefix", path: "/assets/app.js", unarmed: true},
		{name: "armed, uncaught path", path: "/index.html"},
		{name: "armed, caught non-canonical fallback", path: "/assets//app.js"},
		{name: "armed, unacknowledged fill", path: "/assets/app.js", noAck: true, fill: true},
	} {
		for _, announced := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/announced=%v", tc.name, announced), func(t *testing.T) {
				s := newFarScene(t, pmApp(laBody, announced))
				if tc.unarmed {
					s.e.assets.Store(nil)
				}
				s.home.set(func(h *farHome) { h.ack = !tc.noAck })
				front := httptest.NewServer(s.e)
				t.Cleanup(front.Close)
				resp, body, early := pmFetch(t, front, http.MethodGet, laHost, tc.path)
				if string(body) != laBody {
					t.Fatalf("body = %q", body)
				}
				if n := s.rec.get().n; n == 0 {
					t.Fatal("the home was never asked: the test proves nothing")
				}
				switch {
				case tc.fill && len(early) != 0:
					t.Fatalf("1xx responses %v, want none from a fill", early)
				case !tc.fill && (len(early) != 1 || early[0].Get("Link") == ""):
					t.Fatalf("1xx responses %v, want the home's 103 with its Link", early)
				}
				for i, h := range early {
					wantNoPageMark(t, fmt.Sprintf("1xx %d", i), h)
				}
				wantNoPageMark(t, "the final headers", resp.Header)
				wantNoPageMark(t, "the trailers", resp.Trailer)
				if got := resp.Trailer.Get("X-Kept"); got != "1" {
					t.Errorf("X-Kept trailer = %q, want 1 (trailers %v)", got, resp.Trailer)
				}
			})
		}
	}
}

// An app's 103 carrying the marker reaches the visitor with its Link and
// without the marker, on the cacheable GET path, the plain POST path and the
// activator's.
func TestPageMarkStripped103(t *testing.T) {
	for _, hibernate := range []bool{false, true} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			t.Run(fmt.Sprintf("hibernate=%v/%s", hibernate, method), func(t *testing.T) {
				const host = "pm-103.example.com"
				e, _ := purgeEdge(t, host, hibernate, pmApp("page", true))
				front := httptest.NewServer(e)
				t.Cleanup(front.Close)
				resp, body, early := pmFetch(t, front, method, host, "/p")
				if string(body) != "page" {
					t.Fatalf("body = %q", body)
				}
				if len(early) != 1 || early[0].Get("Link") == "" {
					t.Fatalf("1xx responses %v, want the app's 103 with its Link", early)
				}
				wantNoPageMark(t, "the 103", early[0])
				wantNoPageMark(t, "the final headers", resp.Header)
			})
		}
	}
}

// hintingActivator writes a 103 of its own, carrying the marker, before it
// proxies: whatever writes to the writer ServeHTTP hands the activator, a
// 1xx loses the client scrub vocabulary.
type hintingActivator struct{ fakeActivator }

func (a *hintingActivator) ServeHTTP(w http.ResponseWriter, r *http.Request, rt registry.Route, proxy http.Handler) bool {
	w.Header().Set("Link", "</a.js>; rel=preload")
	w.Header().Set(pageCacheHeader, "on")
	w.WriteHeader(http.StatusEarlyHints)
	w.Header().Del("Link")
	return a.fakeActivator.ServeHTTP(w, r, rt, proxy)
}

func TestPageMarkStripped103FromTheActivatorsWriter(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			const host = "pm-act.example.com"
			backend := httptest.NewServer(markApp(""))
			t.Cleanup(backend.Close)
			reg := openReg(t)
			if err := reg.Upsert(registry.Route{Host: host, Kind: "instance", Addr: backend.Listener.Addr().String(), Status: "ready", Hibernate: true}); err != nil {
				t.Fatalf("upsert: %v", err)
			}
			e, err := New(reg, &hintingActivator{})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			e.EnableCache(NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))
			front := httptest.NewServer(e)
			t.Cleanup(front.Close)
			_, body, early := pmFetch(t, front, method, host, "/p")
			if string(body) != "page /p" {
				t.Fatalf("body = %q", body)
			}
			if len(early) != 1 || early[0].Get("Link") == "" {
				t.Fatalf("1xx responses %v, want the activator's 103 with its Link", early)
			}
			wantNoPageMark(t, "the 103", early[0])
		})
	}
}

// A marker sent as a trailer, announced or not, never reaches the visitor
// and never marks the page: the response is still today's LRU entry.
func TestPageMarkStrippedTrailers(t *testing.T) {
	for _, announced := range []bool{true, false} {
		t.Run(fmt.Sprintf("announced=%v", announced), func(t *testing.T) {
			const host = "pm-trailer.example.com"
			e, _ := purgeEdge(t, host, false, func(w http.ResponseWriter, r *http.Request) {
				h := w.Header()
				h.Set("Content-Type", "text/html")
				h.Set("Cache-Control", "public, max-age=600")
				prefix := http.TrailerPrefix
				if announced {
					h.Set("Trailer", "X-Kept, "+pageCacheHeader)
					prefix = ""
				}
				io.WriteString(w, "page")
				w.(http.Flusher).Flush()
				h.Set(prefix+"X-Kept", "1")
				h.Set(prefix+pageCacheHeader, "on")
			})
			front := httptest.NewServer(e)
			t.Cleanup(front.Close)
			resp, body, _ := pmFetch(t, front, http.MethodGet, host, "/p")
			if string(body) != "page" {
				t.Fatalf("body = %q", body)
			}
			wantNoPageMark(t, "the final headers", resp.Header)
			wantNoPageMark(t, "the trailers", resp.Trailer)
			if got := resp.Trailer.Get("X-Kept"); got != "1" {
				t.Errorf("X-Kept trailer = %q, want 1 (trailers %v)", got, resp.Trailer)
			}
			c := pmStored(e, host, "/p")
			if c == nil {
				t.Fatal("a trailer marked the page: the response is not in the LRU")
			}
			wantNoPageMark(t, "the LRU entry", c.Header)
		})
	}
}

// A response carrying Carlos-Page-Cache: on is the page cache's, never the
// five-minute LRU's, on the direct and the activator path.
func TestMarkedResponseNeverEntersLRU(t *testing.T) {
	for _, hibernate := range []bool{false, true} {
		for _, mark := range []string{"on", `on; ignore-cookies="consent"`, " ON "} {
			t.Run(fmt.Sprintf("hibernate=%v/%s", hibernate, mark), func(t *testing.T) {
				const host = "pm-lru.example.com"
				e, _ := purgeEdge(t, host, hibernate, markApp(mark))
				for _, method := range []string{http.MethodGet, http.MethodHead} {
					rec := httptest.NewRecorder()
					e.ServeHTTP(rec, httptest.NewRequest(method, "http://"+host+"/p", nil))
					if rec.Code != http.StatusOK {
						t.Fatalf("%s = %d", method, rec.Code)
					}
					wantNoPageMark(t, method, rec.Header())
					if _, ok := e.cache.get(CacheKey{Host: host, Method: method, Path: "/p"}); ok {
						t.Fatalf("a marked %s response entered the LRU", method)
					}
				}
			})
		}
	}
}

// Without the marker (or with one that is not an opt-in) today's rules apply
// unchanged: the response is stored and the next request is a hit.
func TestUnmarkedResponseStillUsesLRU(t *testing.T) {
	for _, hibernate := range []bool{false, true} {
		for _, mark := range []string{"", "off", "on; ignore-cookies=consent"} {
			t.Run(fmt.Sprintf("hibernate=%v/%q", hibernate, mark), func(t *testing.T) {
				const host = "pm-unmarked.example.com"
				var hits int
				var mu sync.Mutex
				e, _ := purgeEdge(t, host, hibernate, func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					hits++
					mu.Unlock()
					markApp(mark)(w, r)
				})
				for i := 0; i < 2; i++ {
					rec := httptest.NewRecorder()
					e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://"+host+"/p", nil))
					if rec.Code != http.StatusOK || rec.Body.String() != "page /p" {
						t.Fatalf("answer %d = %d %q", i, rec.Code, rec.Body.String())
					}
					wantNoPageMark(t, fmt.Sprintf("answer %d", i), rec.Header())
				}
				if pmStored(e, host, "/p") == nil {
					t.Fatal("an unmarked response did not enter the LRU")
				}
				mu.Lock()
				defer mu.Unlock()
				if hits != 1 {
					t.Fatalf("the app saw %d requests, want 1 (the second a hit)", hits)
				}
			})
		}
	}
}

// markLog records, for each response responseModifier hands the
// pageMarkSeen seam, whether its request carried a holder and what the
// holder then said.
type markLog struct {
	mu   sync.Mutex
	seen []markSeen
}

type markSeen struct {
	path   string
	status int
	holder bool
	marked bool
	mark   *pageMark
}

func (l *markLog) hook(resp *http.Response) {
	s := markSeen{status: resp.StatusCode}
	if resp.Request != nil {
		s.path = resp.Request.URL.Path
		if m := pageMarkOf(resp.Request); m != nil {
			s.holder, s.marked, s.mark = true, m.Marked, m
		}
	}
	l.mu.Lock()
	l.seen = append(l.seen, s)
	l.mu.Unlock()
}

// want waits briefly for a response to path, then requires that every one
// seen carried a holder and that the holder's Marked is marked.
func (l *markLog) want(t *testing.T, path string, marked bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		l.mu.Lock()
		var got []markSeen
		for _, s := range l.seen {
			if s.path == path {
				got = append(got, s)
			}
		}
		l.mu.Unlock()
		if len(got) > 0 {
			for _, s := range got {
				if !s.holder {
					t.Fatalf("a proxied request to %s (status %d) carried no page mark holder (seen %+v)", path, s.status, got)
				}
				if s.marked != marked {
					t.Fatalf("the holder for %s (status %d) says Marked=%v, want %v", path, s.status, s.marked, marked)
				}
			}
			return
		}
		if time.Now().After(deadline) {
			l.mu.Lock()
			defer l.mu.Unlock()
			t.Fatalf("no response to %s reached the response hook (seen %+v)", path, l.seen)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Every proxied request to an instance route carries a page mark holder,
// whatever the method and whichever branch of ServeHTTP proxies it: the
// ordinary, plain and activator paths, the upgrade branch, a held stream's
// legs, the local asset catch's fill and fallback, and the home side of a
// far edge's asset fill (R2-6).
func TestPageMarkHolderOnEveryProxiedPath(t *testing.T) {
	for _, tc := range []struct {
		name      string
		hibernate bool
		method    string
	}{
		{"GET", false, http.MethodGet},
		{"POST", false, http.MethodPost},
		{"DELETE", false, http.MethodDelete},
		{"activator GET", true, http.MethodGet},
		{"activator POST", true, http.MethodPost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const host = "pm-holder.example.com"
			e, _ := purgeEdge(t, host, tc.hibernate, markApp("on"))
			log := &markLog{}
			e.pageMarkSeen = log.hook
			e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(tc.method, "http://"+host+"/p", nil))
			log.want(t, "/p", true)
		})
	}

	t.Run("upgrade answered without switching", func(t *testing.T) {
		const host = "pm-holder.example.com"
		e, _ := purgeEdge(t, host, false, markApp("on"))
		log := &markLog{}
		e.pageMarkSeen = log.hook
		req := httptest.NewRequest(http.MethodGet, "http://"+host+"/ws", nil)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		wantNoPageMark(t, "the answer", rec.Header())
		log.want(t, "/ws", true)
	})

	t.Run("upgrade switched", func(t *testing.T) {
		const host = "pm-holder.example.com"
		e, _ := purgeEdge(t, host, false, func(w http.ResponseWriter, r *http.Request) {
			c, bw, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer c.Close()
			bw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n" +
				pageCacheHeader + ": on\r\n\r\n")
			bw.Flush()
			io.Copy(io.Discard, c)
		})
		log := &markLog{}
		e.pageMarkSeen = log.hook
		front := httptest.NewServer(e)
		t.Cleanup(front.Close)
		conn, err := net.Dial("tcp", front.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		io.WriteString(conn, "GET /ws HTTP/1.1\r\nHost: "+host+"\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("status %d, want 101", resp.StatusCode)
		}
		wantNoPageMark(t, "the 101", resp.Header)
		// A 101 is a 1xx: the holder is there, and takePageMark leaves it
		// unmarked.
		log.want(t, "/ws", false)
	})

	t.Run("held stream leg", func(t *testing.T) {
		up := newDispatchUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set(pageCacheHeader, "on")
			io.WriteString(w, "data: one\n\n")
			w.(http.Flusher).Flush()
		})
		act := &scriptActivator{}
		e, _, front := newDispatchEdge(t, act, heldTestConfig(), heldRoute(up.addr()))
		log := &markLog{}
		e.pageMarkSeen = log.hook
		resp := dispatchDo(t, front, http.MethodGet, heldTestHost, "/live?carlos_hold=1", sseAccept, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d, want 200", resp.StatusCode)
		}
		// Each leg ends after one event, so the task reopens: several legs.
		readFor(resp.Body, 600*time.Millisecond)
		if up.hits.Load() < 2 || act.admits.Load() < 2 {
			t.Fatalf("want at least two legs (hits %d, admits %d): the test proves nothing", up.hits.Load(), act.admits.Load())
		}
		wantNoPageMark(t, "the held stream", resp.Header)
		log.want(t, "/live", true)
		// A leg's context derives from the browser request's, so without a
		// holder of its own each leg would write the browser's: a retired
		// leg still finishing would share it with its replacement.
		log.mu.Lock()
		defer log.mu.Unlock()
		holders := map[*pageMark]bool{}
		legs := 0
		for _, s := range log.seen {
			if s.path == "/live" {
				legs++
				if holders[s.mark] {
					t.Fatalf("two legs shared one page mark holder (seen %+v)", log.seen)
				}
				holders[s.mark] = true
			}
		}
		if legs < 2 {
			t.Fatalf("the hook saw %d legs, want at least two", legs)
		}
	})

	t.Run("local asset catch", func(t *testing.T) {
		s := newLAScene(t, assetOK(laBody, pageCacheHeader, "on"))
		log := &markLog{}
		s.e.pageMarkSeen = log.hook
		wantCache(t, s.get(t, "/assets/app.js"), "miss")
		log.want(t, "/assets/app.js", true)
		wantCache(t, s.get(t, "/assets//app.js"), "bypass")
		log.want(t, "/assets//app.js", true)
	})

	t.Run("home side of a far fill", func(t *testing.T) {
		var home *laScene
		log := &markLog{}
		s := newFarEdge(t, func(key []byte, m *homeMap) http.Handler {
			home = newLAScene(t, assetOK(laBody, pageCacheHeader, "on"))
			hm := newHomeMap(m.s, "betty")
			refreshHomeMap(t, hm)
			home.e.homes.Store(hm)
			home.e.pageMarkSeen = log.hook
			return home.e
		})
		rec := s.get(t, "/assets/app.js")
		wantCache(t, rec, "miss")
		wantNoPageMark(t, "the far answer", rec.Header())
		log.want(t, "/assets/app.js", true)
	})
}
