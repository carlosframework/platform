package edge

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/imageurl"
	"github.com/carlosframework/platform/internal/imagewire"
	"github.com/carlosframework/platform/internal/imagewire/imagewiretest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// Serving /.carlos/img/ on a box that holds the route (edge image resize plan
// 1, Task 10). Not acceptance: one Edge over a real registry and store, a
// fake policy, and the stub helper on a real socket.

const (
	imgJPEG = "\xff\xd8\xffa jpeg, as far as the edge looks"
	imgPNG  = "\x89PNG\r\n\x1a\na png, as far as the edge looks"
	imgSVG  = `<svg xmlns="http://www.w3.org/2000/svg"/>`

	imgPath   = "/media/a.jpg"
	imgURL    = "/.carlos/img/w=80,h=80,fit=cover" + imgPath
	imgChrome = "image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8"
)

type imgScene struct {
	*laScene
	st    *imageState
	units *imgUnits
	jobs  *atomic.Int64
	key   imageurl.Key

	mu      sync.Mutex
	behave  func(imagewire.Request, []byte) imagewiretest.Behaviour
	sources []string // what each job was sent
	ahead   time.Duration

	spawned sync.WaitGroup
}

// imgAnswer is an app answering body as a cacheable image.
func imgAnswer(body, mediaType string, extra ...string) http.HandlerFunc {
	return assetOK(body, append([]string{"Content-Type", mediaType}, extra...)...)
}

// newImgScene is newLAScene armed with the stub helper, whose app answers h.
// Its policy catches /media/ and declares four sizes, and its row holds key.
func newImgScene(t *testing.T, h http.HandlerFunc, extra ...registry.Route) *imgScene {
	t.Helper()
	s := &imgScene{units: &imgUnits{}, key: imgNewKey(t)}
	s.laScene = newLAScene(t, h, extra...)
	s.local.set(laHost, imgAssets())
	s.setKeys(t, imgEntry(s.key, "1"))
	s.e.assets.Store(&assetState{store: s.store, local: s.local, now: s.clock})
	sock, jobs := imagewiretest.Serve(t, genSockDir(t), func(q imagewire.Request, src []byte) imagewiretest.Behaviour {
		s.mu.Lock()
		s.sources = append(s.sources, string(src))
		behave := s.behave
		s.mu.Unlock()
		if behave == nil {
			return imagewiretest.Resize
		}
		return behave(q, src)
	})
	s.jobs = jobs
	s.e.EnableImageResize(ImageResizeConfig{Helper: sock, Slots: 2, Open: (&imgOpener{}).open, Units: s.units.count,
		Engine: imagewire.Reply{Status: imagewire.StatusInfo, Engine: "stub-1", AVIF: true, Inputs: []string{"jpeg", "png", "webp"}}})
	s.st = s.e.images.Load()
	if s.st == nil {
		t.Fatal("not armed")
	}
	waitUntil(t, "the starting drain to end", func() bool { return !s.st.admit.isDraining() })
	return s
}

func imgAssets() HostAssets {
	a := laAssets()
	a.Paths, a.Sizes = []string{"/media/"}, []int{48, 64, 80, 112}
	return a
}

// setKeys makes entries the keys of the app's row.
func (s *imgScene) setKeys(t *testing.T, entries ...provision.ImageKey) {
	t.Helper()
	if err := s.reg.SetImageKeys(laHost, provision.EncodeImageKeys(entries)); err != nil {
		t.Fatal(err)
	}
	if err := s.e.Reload(); err != nil {
		t.Fatal(err)
	}
}

func (s *imgScene) clock() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return time.Now().Add(s.ahead)
}

func (s *imgScene) always(b imagewiretest.Behaviour) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.behave = always(b)
}

// imgSignedURL is source's URL at opts, signed with k.
func imgSignedURL(k imageurl.Key, opts, source, rawQuery string) string {
	u := imageurl.Prefix + opts + ",s=" + imageurl.Sign(k, opts, source, rawQuery) + source
	if rawQuery != "" {
		u += "?" + rawQuery
	}
	return u
}

// wantImage checks an answer's status, Carlos-Image and, for a served one,
// Carlos-Cache. A refusal must be kept by nobody.
func wantImage(t *testing.T, rec *httptest.ResponseRecorder, code int, image, cache string) {
	t.Helper()
	h := rec.Header()
	if rec.Code != code || h.Get("Carlos-Image") != image || h.Get("Carlos-Cache") != cache {
		t.Fatalf("answered %d, Carlos-Image %q, Carlos-Cache %q, body %.60q; want %d, %q, %q",
			rec.Code, h.Get("Carlos-Image"), h.Get("Carlos-Cache"), rec.Body.String(), code, image, cache)
	}
	if code >= 400 && h.Get("Cache-Control") != "no-store" {
		t.Fatalf("a %d has Cache-Control %q, want no-store", code, h.Get("Cache-Control"))
	}
}

// wantWork checks how many helper jobs and app requests there have been.
func (s *imgScene) wantWork(t *testing.T, jobs, requests int64) {
	t.Helper()
	if j, n := s.jobs.Load(), s.b.n.Load(); j != jobs || n != requests {
		t.Fatalf("%d helper jobs and %d app requests, want %d and %d", j, n, jobs, requests)
	}
}

// wantIdle: nothing is reserved in the store, and every slot is free.
func (s *imgScene) wantIdle(t *testing.T) {
	t.Helper()
	if st := s.store.Stats(); st.Reserved != 0 || s.st.admit.slotsInUse() != 0 {
		t.Fatalf("%d bytes reserved, %d slots in use, want none", st.Reserved, s.st.admit.slotsInUse())
	}
}

func TestUnarmedEdgeForwardsImagePathsAsToday(t *testing.T) {
	t.Parallel()
	s := newLAScene(t, assetOK(laBody))
	s.local.set(laHost, imgAssets())
	if rec := s.get(t, imgURL); rec.Code != 200 || rec.Body.String() != laBody || rec.Header().Get("Carlos-Image") != "" {
		t.Fatalf("answered %d %q, want the app's own answer", rec.Code, rec.Body.String())
	}
	if got := s.b.lastReq(); got == nil || got.URL.Path != imgURL {
		t.Fatalf("the app saw %v, want the request as it came", got)
	}
}

func TestImageRefusalsTable(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"),
		registry.Route{Host: "blog.example.com", Kind: "instance", Addr: "127.0.0.1:1", Status: "ready", Account: "abc", App: "blog", AssetGen: laGen, Version: laBuild})
	other := imgNewKey(t)
	a := imgAssets()
	a.Paths = []string{"/media/", "/.carlos/"}
	s.local.set(laHost, a)
	for _, c := range []struct {
		name, method, target string
		want                 int
	}{
		{"post", "POST", imgURL, 405},
		{"host that does not catch", "GET", "http://blog.example.com" + imgURL, 404},
		{"no source", "GET", "/.carlos/img/w=80", 404},
		{"no options", "GET", "/.carlos/img/", 404},
		{"unknown option", "GET", "/.carlos/img/w=80,z=1/media/a.jpg", 400},
		{"options out of order", "GET", "/.carlos/img/h=80,w=80/media/a.jpg", 400},
		{"one-sided cover", "GET", "/.carlos/img/w=80,fit=cover/media/a.jpg", 400},
		{"outside the folders", "GET", "/.carlos/img/w=80/private/a.jpg", 404},
		{"dot segments", "GET", "/.carlos/img/w=80/media/../private/a.jpg", 404},
		{"doubled slash", "GET", "/.carlos/img/w=80//media/a.jpg", 404},
		{"encoded slash", "GET", "/.carlos/img/w=80/media%2Fa.jpg", 404},
		{"itself as the source", "GET", "/.carlos/img/w=80" + imgURL, 404},
		{"the platform's own path", "GET", "/.carlos/img/w=80/.carlos/geo", 404},
		{"marked as a held stream", "GET", imgURL + "?carlos_hold=1", 404},
		{"undeclared size", "GET", "/.carlos/img/w=81/media/a.jpg", 403},
		{"undeclared quality", "GET", "/.carlos/img/w=80,q=50/media/a.jpg", 403},
		{"another key", "GET", imgSignedURL(other, "w=80", imgPath, ""), 403},
		{"another source", "GET", strings.Replace(imgSignedURL(s.key, "w=80", imgPath, ""), "a.jpg", "b.jpg", 1), 403},
		{"another query", "GET", imgSignedURL(s.key, "w=80", imgPath, "v=1") + "2", 403},
	} {
		t.Run(c.name, func(t *testing.T) {
			target := c.target
			if target[0] == '/' {
				target = "http://" + laHost + target
			}
			rec := s.do(t, c.method, target)
			wantImage(t, rec, c.want, "", "")
			if c.want == 405 && rec.Header().Get("Allow") != "GET, HEAD" {
				t.Errorf("Allow = %q", rec.Header().Get("Allow"))
			}
		})
	}
	s.wantWork(t, 0, 0)
}

func TestDeclaredSizeMissThenHit(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg", "ETag", `"src"`, "Last-Modified", "Mon, 02 Jan 2026 15:04:05 GMT",
		"Content-Disposition", "inline; filename=a.jpg", "Content-Security-Policy", "default-src 'none'", "Digest", "sha-256=abc"))
	want, _ := imagewiretest.Output(imagewire.Request{Options: "w=80,h=80,fit=cover", Class: "avif"}, nil)
	for _, cache := range []string{"miss", "hit", "hit"} {
		rec := s.get(t, imgURL, "Accept", imgChrome)
		wantImage(t, rec, 200, "resized", cache)
		h := rec.Header()
		if rec.Body.String() != want || h.Get("Content-Type") != "image/avif" || h.Get("Content-Length") != strconv.Itoa(len(want)) {
			t.Fatalf("%s: %q as %s, %s bytes; want %q as image/avif", cache, rec.Body.String(), h.Get("Content-Type"), h.Get("Content-Length"), want)
		}
		if h.Get("ETag") != `"`+sha256Hex(want)+`"` || h.Get("Last-Modified") != "" || h.Get("Content-Disposition") != "" || h.Get("Digest") != "" {
			t.Fatalf("%s: headers of the source's bytes, or no ETag of its own: %v", cache, h)
		}
		if h.Get("Content-Security-Policy") != "default-src 'none'" || h.Get("Cache-Control") != "public, max-age=3600" || h.Get("Vary") != "Accept" {
			t.Fatalf("%s: the app's own headers are missing: %v", cache, h)
		}
	}
	s.wantWork(t, 1, 1)
	s.wantIdle(t)
}

func TestSignedOddSize(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	u := imgSignedURL(s.key, "w=333,q=60,f=webp", imgPath, "v=2&x=%2F")
	wantImage(t, s.get(t, u), 200, "resized", "miss")
	rec := s.get(t, u)
	wantImage(t, rec, 200, "resized", "hit")
	if rec.Header().Get("Content-Type") != "image/webp" || rec.Header().Get("Vary") != "" {
		t.Fatalf("an explicit format answered %v", rec.Header())
	}
	if got := s.b.lastReq(); got.URL.Path != imgPath || got.URL.RawQuery != "v=2&x=%2F" {
		t.Fatalf("the app was asked for %s", got.URL)
	}
	s.wantWork(t, 1, 1)
}

// TestImageSignedOverTheDecodedPath: the signature covers the source path as
// written, before percent-encoding, and the URL carries it in Go's
// EscapedPath form. A signature over the encoded form is refused.
func TestImageSignedOverTheDecodedPath(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	const src = "/media/my photo é.jpg"
	escaped := (&url.URL{Path: src}).EscapedPath()
	if escaped != "/media/my%20photo%20%C3%A9.jpg" {
		t.Fatalf("escaped as %s", escaped)
	}
	opts := "w=333"
	overEscaped := imageurl.Prefix + opts + ",s=" + imageurl.Sign(s.key, opts, escaped, "") + escaped
	wantImage(t, s.get(t, overEscaped), 403, "", "")
	s.wantWork(t, 0, 0)
	overDecoded := imageurl.Prefix + opts + ",s=" + imageurl.Sign(s.key, opts, src, "") + escaped
	wantImage(t, s.get(t, overDecoded), 200, "resized", "miss")
	if got := s.b.lastReq(); got.URL.Path != src {
		t.Fatalf("the app was asked for %q, want %q", got.URL.Path, src)
	}
	s.wantWork(t, 1, 1)
}

// TestRevokedOrUnansweredKeysAreRefused: a key signs only while the route's
// row holds it and the policy answers for the host. The policy stops an hour
// after its last confirmed read (internal/host, TestDeletedKeyStopsWithinThe
// FreshnessBound), so a key deleted while this box cannot read is refused
// then, though the row still has it.
func TestRevokedOrUnansweredKeysAreRefused(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	u := imgSignedURL(s.key, "w=333", imgPath, "")
	wantImage(t, s.get(t, u), 200, "resized", "miss")
	s.local.mu.Lock()
	delete(s.local.hosts, laHost)
	s.local.mu.Unlock()
	wantImage(t, s.get(t, u), 404, "", "")
	s.local.set(laHost, imgAssets())
	wantImage(t, s.get(t, u), 200, "resized", "hit")
	s.setKeys(t)
	wantImage(t, s.get(t, u), 403, "", "")
	s.e.retainImageKeys()
	if n := len(s.st.keys.byID); n != 0 {
		t.Errorf("%d opened keys kept after no row holds them", n)
	}
}

func TestVaryAcceptAndPerFormatKeys(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	for _, c := range []struct{ accept, mediaType, cache string }{
		{imgChrome, "image/avif", "miss"},
		{"*/*", "image/avif", "hit"},
		{"", "image/avif", "hit"},
		{"image/avif;q=0,image/webp", "image/webp", "miss"},
		{"image/avif;q=0,image/webp;q=0,image/jpeg", "image/jpeg", "miss"},
		{"image/png", "image/jpeg", "hit"},
	} {
		var hdr []string
		if c.accept != "" {
			hdr = []string{"Accept", c.accept}
		}
		rec := s.get(t, imgURL, hdr...)
		wantImage(t, rec, 200, "resized", c.cache)
		if rec.Header().Get("Content-Type") != c.mediaType || rec.Header().Get("Vary") != "Accept" {
			t.Errorf("Accept %q answered %s, Vary %q", c.accept, rec.Header().Get("Content-Type"), rec.Header().Get("Vary"))
		}
	}
	s.wantWork(t, 3, 1)

	// An engine without AVIF.
	noAVIF := &imageState{admit: s.st.admit, keys: s.st.keys, helper: s.st.helper, engine: s.st.engine}
	noAVIF.engine.AVIF = false
	if rec := serveWith(s, noAVIF, "Accept", imgChrome); rec.Header().Get("Content-Type") != "image/webp" {
		t.Errorf("without AVIF, Chrome was answered %s", rec.Header().Get("Content-Type"))
	}
}

// serveWith asks for imgURL with the edge's image state replaced by st, built
// field by field since a state holds locks.
func serveWith(s *imgScene, st *imageState, hdr ...string) *httptest.ResponseRecorder {
	s.e.images.Store(&imageState{admit: st.admit, keys: st.keys, helper: st.helper, engine: st.engine})
	req := httptest.NewRequest("GET", "http://"+laHost+imgURL, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	s.e.ServeHTTP(rec, req)
	return rec
}

// TestUpstreamMismatchIsBusyWarmAndCold (P1-2).
func TestUpstreamMismatchIsBusyWarmAndCold(t *testing.T) {
	t.Parallel()
	for _, warm := range []bool{false, true} {
		t.Run(fmt.Sprintf("warm=%v", warm), func(t *testing.T) {
			s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
			if warm {
				wantImage(t, s.get(t, imgURL), 200, "resized", "miss")
			}
			jobs, requests, entries := s.jobs.Load(), s.b.n.Load(), s.store.Stats().Entries
			moved := imgAssets()
			moved.Account = "xyz"
			s.local.set(laHost, moved)
			rec := s.get(t, imgURL)
			wantImage(t, rec, 503, "busy", "")
			if rec.Header().Get("Retry-After") != "2" {
				t.Errorf("Retry-After = %q", rec.Header().Get("Retry-After"))
			}
			s.wantWork(t, jobs, requests)
			if n := s.store.Stats().Entries; n != entries {
				t.Errorf("%d entries stored, want %d", n, entries)
			}
		})
	}
}

func TestSourceNotCacheableTable(t *testing.T) {
	t.Parallel()
	chunked := func(w http.ResponseWriter, r *http.Request) { // no Content-Length to refuse it by
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		io.WriteString(w, imgJPEG)
		http.NewResponseController(w).Flush()
		_, _ = io.Copy(w, io.LimitReader(zeros{}, 33<<20))
	}
	trailer := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Trailer", "Set-Cookie")
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		io.WriteString(w, imgJPEG)
		w.Header().Set("Set-Cookie", "a=b")
	}
	for name, h := range map[string]http.HandlerFunc{
		"set-cookie":         imgAnswer(imgJPEG, "image/jpeg", "Set-Cookie", "a=b"),
		"set-cookie trailer": trailer,
		"private":            imgAnswer(imgJPEG, "image/jpeg", "Cache-Control", "private, max-age=3600"),
		"no lifetime":        imgAnswer(imgJPEG, "image/jpeg", "Cache-Control", "public"),
		"no cache-control": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/jpeg")
			io.WriteString(w, imgJPEG)
		},
		"404":              http.NotFound,
		"html":             imgAnswer("<!doctype html>", "text/html"),
		"33 MiB":           imgAnswer(imgJPEG+strings.Repeat("x", 33<<20), "image/jpeg"),
		"33 MiB, unstated": chunked,
		// Over what an entry may keep beside its body.
		"oversized headers": imgAnswer(imgJPEG, "image/jpeg", "Content-Security-Policy", strings.Repeat("x", assetcache.MaxMeta)),
	} {
		t.Run(name, func(t *testing.T) {
			s := newImgScene(t, h)
			wantImage(t, s.get(t, imgURL), 422, "source-not-cacheable", "")
			s.wantWork(t, 0, 1)
			s.wantIdle(t)
			if n := s.store.Stats().Entries; n != 0 {
				t.Errorf("%d entries stored", n)
			}
		})
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// TestSourceFailureIsBusy: an app that breaks off, cannot be reached or says
// "not now" says nothing about whether its image can be stored.
func TestSourceFailureIsBusy(t *testing.T) {
	t.Parallel()
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { http.Error(w, "not now", code) }
	}
	for name, h := range map[string]http.HandlerFunc{
		"breaks off": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/jpeg")
			w.Header().Set("Cache-Control", "public, max-age=3600")
			w.Header().Set("Content-Length", "1000")
			io.WriteString(w, imgJPEG)
			http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		},
		// The proxy's own 502, as for an app that cannot be reached, without
		// the 13 s a refused dial is retried for (localDialHold).
		"gone before its headers": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
		"500":                     status(500),
		"503":                     status(503),
		"429":                     status(429),
	} {
		t.Run(name, func(t *testing.T) {
			s := newImgScene(t, h)
			wantImage(t, s.get(t, imgURL), 503, "busy", "")
			s.wantWork(t, 0, 1)
			s.wantIdle(t)
		})
	}
}

// TestStalledSourceEndsAtTheDeadline: an app that accepts the request and
// never answers holds nothing here past the fill's deadline. Not parallel:
// the deadline is the package's, and the test ends it once the app has the
// request.
func TestStalledSourceEndsAtTheDeadline(t *testing.T) {
	t.Setenv("CARLOS_RATE_LIMIT", "enforce")
	expire := holdFillDeadlines(t)
	var left atomic.Bool
	asked := make(chan struct{})
	arrived := sync.OnceFunc(func() { close(asked) })
	s, open := newGatedImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	held := s.b.handler
	s.b.mu.Lock()
	s.b.handler = func(w http.ResponseWriter, r *http.Request) {
		stop := context.AfterFunc(r.Context(), func() {
			left.Store(true)
			open()
		})
		defer stop()
		arrived()
		held(w, r)
	}
	s.b.mu.Unlock()
	got := make(chan *httptest.ResponseRecorder, 1)
	s.spawn(func() { got <- s.get(t, imgURL) })
	select {
	case <-asked:
	case <-time.After(10 * time.Second):
		t.Fatal("the app was never asked")
	}
	if n := s.e.rateLimiter.InFlight(laHost); n != 1 {
		t.Fatalf("%d rate limit slots held by the fill, want 1", n)
	}
	expire()
	select {
	case rec := <-got:
		wantImage(t, rec, 503, "busy", "")
	case <-time.After(10 * time.Second):
		t.Fatal("still waiting for the app long after the fill's deadline")
	}
	waitUntil(t, "the app's request to be cancelled", left.Load)
	if n := s.e.rateLimiter.InFlight(laHost); n != 0 {
		t.Errorf("%d rate limit slots still held", n)
	}
	if n := len(s.e.assets.Load().flight.m) + len(s.st.flight.m); n != 0 {
		t.Errorf("%d flights left behind", n)
	}
	s.wantIdle(t)
	wantImage(t, s.get(t, imgURL), 200, "resized", "miss")
}

func TestNoTransformRefusedCachedOrNot(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg", "Cache-Control", "public, max-age=3600, no-transform"))
	wantImage(t, s.get(t, imgURL), 422, "no-transform", "")
	wantCache(t, s.get(t, imgPath), "hit")
	wantImage(t, s.get(t, imgURL), 422, "no-transform", "")
	wantImage(t, s.get(t, imgSignedURL(s.key, "w=333", imgPath, "")), 422, "no-transform", "")
	s.wantWork(t, 0, 1)
}

func TestPassthroughForSvgGifAndUnknown(t *testing.T) {
	t.Parallel()
	for name, c := range map[string][2]string{
		"svg":         {imgSVG, "image/svg+xml"},
		"gif":         {"GIF89a and some pixels", "image/gif"},
		"unknown":     {"something else", "application/octet-stream"},
		"short":       {"\xff\xd8", "image/jpeg"},
		"empty":       {"", "image/jpeg"},
		"unread avif": {"\x00\x00\x00\x1cftypavif", "image/avif"}, // not one of the engine's inputs
	} {
		t.Run(name, func(t *testing.T) {
			// The app's own Carlos-Image never stands.
			s := newImgScene(t, imgAnswer(c[0], c[1], "Carlos-Image", "resized"))
			for _, cache := range []string{"miss", "hit"} {
				rec := s.get(t, imgURL)
				wantImage(t, rec, 200, "passthrough", cache)
				if rec.Body.String() != c[0] || rec.Header().Get("Content-Type") != c[1] || len(rec.Header().Values("Carlos-Image")) != 1 {
					t.Fatalf("answered %q as %s", rec.Body.String(), rec.Header().Get("Content-Type"))
				}
			}
			s.wantWork(t, 0, 1)
		})
	}
}

func TestEngineInputsAddAFormat(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer("\x00\x00\x00\x1cftypavif and pixels", "image/avif"))
	more := &imageState{admit: s.st.admit, keys: s.st.keys, helper: s.st.helper, engine: s.st.engine}
	more.engine.Inputs = []string{"jpeg", "png", "webp", "avif"}
	wantImage(t, serveWith(s, more), 200, "resized", "miss")
}

func TestHelperAnswersPassthroughServesTheSource(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	s.always(imagewiretest.Passthrough)
	rec := s.get(t, imgURL)
	wantImage(t, rec, 200, "passthrough", "miss")
	if rec.Body.String() != imgJPEG {
		t.Fatalf("answered %q, want the source", rec.Body.String())
	}
	s.wantWork(t, 1, 1)
	s.wantIdle(t)
}

// TestHelperRefusalsStoreNothing: TestTooLargeAnswers422,
// TestInvalidAnswers422AndStoresNothing and a worker that breaks the
// protocol.
func TestHelperRefusalsStoreNothing(t *testing.T) {
	t.Parallel()
	for status, b := range map[string]imagewiretest.Behaviour{
		"too-large": imagewiretest.TooLarge,
		"invalid":   imagewiretest.Invalid,
		"invalid ":  imagewiretest.Garbage,
	} {
		t.Run(status, func(t *testing.T) {
			s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
			s.always(b)
			wantImage(t, s.get(t, imgURL), 422, strings.TrimSpace(status), "")
			s.wantWork(t, 1, 1)
			s.wantIdle(t)
			if n := s.store.Stats().Entries; n != 1 {
				t.Errorf("%d entries stored, want the source alone", n)
			}
		})
	}
}

// holdSlots takes both of the box's slots until release.
func (s *imgScene) holdSlots(t *testing.T) (release func()) {
	t.Helper()
	var held []func(bool)
	for range 2 {
		r, ok := s.st.admit.acquire(context.Background(), "abc/holder", true)
		if !ok {
			t.Fatal("no free slot to hold")
		}
		held = append(held, r)
	}
	release = func() {
		for _, r := range held {
			r(true)
		}
	}
	t.Cleanup(release)
	return release
}

func (s *imgScene) waiting() int {
	s.st.admit.mu.Lock()
	defer s.st.admit.mu.Unlock()
	return len(s.st.admit.waiters)
}

func TestBusyIsNoStoreAndNeverTheSource(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	s.holdSlots(t)
	rec := s.get(t, imgURL)
	wantImage(t, rec, 503, "busy", "")
	if rec.Header().Get("Retry-After") != "2" || rec.Header().Get(answerHeader) != "image-busy" || strings.Contains(rec.Body.String(), "jpeg") {
		t.Fatalf("busy answered %v %q", rec.Header(), rec.Body.String())
	}
	s.wantWork(t, 0, 1)
}

// TestRefusedHelperAnswersBusyAndStoresNothing (Review Focus 2). Whether the
// worker exited is not known then, so the box drains and stays busy until it
// is.
func TestRefusedHelperAnswersBusyAndStoresNothing(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	gone := &imageState{admit: s.st.admit, keys: s.st.keys, helper: unixHelper("/nonexistent/img.sock"), engine: s.st.engine}
	wantImage(t, serveWith(s, gone), 503, "busy", "")
	if n := s.store.Stats().Entries; n != 1 {
		t.Errorf("%d entries stored, want the source alone", n)
	}
	waitUntil(t, "the drain to end", func() bool { return !s.st.admit.isDraining() })
	wantImage(t, serveWith(s, s.st), 200, "resized", "miss")
}

// TestImageFromAnotherEngineIsNotStored (Paul's ruling of 2026-12-18): a
// variant's key names the engine the edge armed on, so a body another
// engine made is never stored under it. Just after an update or a rollback
// the helper on the box may not be the agent's; the visitor is told to try
// again, and nothing of the job is kept or reserved.
func TestImageFromAnotherEngineIsNotStored(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	s.always(imagewiretest.OtherEngine)
	for range 2 {
		wantImage(t, s.get(t, imgURL), 503, "busy", "")
	}
	if n := s.store.Stats().Entries; n != 1 {
		t.Errorf("%d entries stored, want the source alone", n)
	}
	s.wantIdle(t)
	s.always(imagewiretest.Resize)
	wantImage(t, s.get(t, imgURL), 200, "resized", "miss")
	wantImage(t, s.get(t, imgURL), 200, "resized", "hit")
	s.wantWork(t, 3, 1)
}

func TestVariantExpiryAndAgeFollowTheSource(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg", "Age", "600"))
	wantImage(t, s.get(t, imgURL), 200, "resized", "miss")
	src, ok := s.store.Get(s.key_(imgPath))
	if !ok {
		t.Fatal("the source is not stored")
	}
	v, ok := s.store.Get(variantKey(s.key_(imgPath), "w=80,h=80,fit=cover", "avif", "stub-1"))
	if !ok || !v.Meta.Expires.Equal(src.Meta.Expires) || v.Meta.Lifetime != src.Meta.Lifetime {
		t.Fatalf("the variant's lifetime %v to %v is not the source's %v to %v", v.Meta.Lifetime, v.Meta.Expires, src.Meta.Lifetime, src.Meta.Expires)
	}
	if age, _ := strconv.Atoi(s.get(t, imgURL).Header().Get("Age")); age < 600 || age > 660 {
		t.Errorf("Age = %d, want the source's 600", age)
	}
}

// key_ is the stored source's key (key names the scene's signing key).
func (s *imgScene) key_(path string) assetcache.Key { return s.laScene.key(path, "") }

func TestSourceExpiringWhileWaitingIsRefused(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	release := s.holdSlots(t)
	got := make(chan *httptest.ResponseRecorder, 1)
	go func() { got <- s.get(t, imgURL) }()
	waitUntil(t, "the request to wait for a slot", func() bool { return s.waiting() == 1 })
	s.mu.Lock()
	s.ahead = time.Hour + time.Minute
	s.mu.Unlock()
	release()
	wantImage(t, <-got, 422, "source-not-cacheable", "")
	s.wantWork(t, 0, 1)
	s.wantIdle(t)
}

// TestHeadFirstStoresTheVariant (Review Focus 3).
func TestHeadFirstStoresTheVariant(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	head := s.do(t, "HEAD", "http://"+laHost+imgURL)
	wantImage(t, head, 200, "resized", "miss")
	get := s.get(t, imgURL)
	wantImage(t, get, 200, "resized", "hit")
	if head.Body.Len() != 0 || head.Header().Get("Content-Length") != strconv.Itoa(get.Body.Len()) || head.Header().Get("ETag") != get.Header().Get("ETag") {
		t.Fatalf("HEAD answered %d bytes and %v", head.Body.Len(), head.Header())
	}
	s.wantWork(t, 1, 1)
}

func TestConditionalAndRangeFromTheVariant(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	// The first request is a range: the source fill must not be.
	part := s.get(t, imgURL, "Range", "bytes=0-3")
	wantImage(t, part, 206, "resized", "miss")
	whole := s.get(t, imgURL)
	if part.Body.String() != whole.Body.String()[:4] {
		t.Fatalf("range = %q", part.Body.String())
	}
	not := s.get(t, imgURL, "If-None-Match", whole.Header().Get("ETag"))
	wantImage(t, not, 304, "resized", "hit")
	s.wantWork(t, 1, 1)
}

// TestSignedPathWorksOnAnAlias (Review Focus 4).
func TestSignedPathWorksOnAnAlias(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	const alias = "www.shop.example.net"
	if err := s.reg.UpsertAlias(registry.RouteAlias{Alias: alias, Host: laHost, Account: "abc", App: "shop"}); err != nil {
		t.Fatal(err)
	}
	if err := s.e.Reload(); err != nil {
		t.Fatal(err)
	}
	s.local.set(alias, imgAssets())
	u := imgSignedURL(s.key, "w=333", imgPath, "")
	wantImage(t, s.get(t, u), 200, "resized", "miss")
	wantImage(t, s.do(t, "GET", "http://"+alias+u), 200, "resized", "miss")
	wantImage(t, s.do(t, "GET", "http://"+alias+u), 200, "resized", "hit")
	s.wantWork(t, 2, 2)
}

// TestTransformReadsTheIdentityBody (Review Focus 5).
func TestTransformReadsTheIdentityBody(t *testing.T) {
	t.Parallel()
	png := imgPNG + strings.Repeat(" the same again", 500)
	s := newImgScene(t, imgAnswer(png, "image/svg+xml", "Vary", "Accept-Encoding")) // a type worth compressing
	wantCache(t, s.get(t, imgPath, "Accept-Encoding", "gzip"), "miss")
	if src, ok := s.store.Get(s.key_(imgPath)); !ok || src.Meta.GzipSize == 0 {
		t.Fatal("the source has no gzip copy; the test is about one that does")
	}
	rec := s.get(t, imgURL, "Accept-Encoding", "gzip")
	wantImage(t, rec, 200, "resized", "miss")
	if len(s.sources) != 1 || s.sources[0] != png || rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("the worker read %d sources, Content-Encoding %q", len(s.sources), rec.Header().Get("Content-Encoding"))
	}
}

func TestPassthroughKeepsGzip(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgSVG+strings.Repeat("<!-- again -->", 500), "image/svg+xml"))
	wantImage(t, s.get(t, imgURL), 200, "passthrough", "miss")
	rec := s.get(t, imgURL, "Accept-Encoding", "gzip")
	wantImage(t, rec, 200, "passthrough", "hit")
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Errorf("Content-Encoding = %q", rec.Header().Get("Content-Encoding"))
	}
}

// newGatedImgScene is newImgScene whose app holds every answer until open. A
// test sends its requests with s.spawn, so that one that fails first still
// opens the gate and ends them before the scene's servers close.
func newGatedImgScene(t *testing.T, h http.HandlerFunc) (s *imgScene, open func()) {
	t.Helper()
	gate := make(chan struct{})
	s = newImgScene(t, func(w http.ResponseWriter, r *http.Request) {
		<-gate
		h(w, r)
	})
	open = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(func() {
		open()
		s.spawned.Wait()
	})
	return s, open
}

// spawn runs f beside the test. The scene's cleanup waits for it.
func (s *imgScene) spawn(f func()) {
	s.spawned.Add(1)
	go func() {
		defer s.spawned.Done()
		f()
	}()
}

// together sends n requests for imgURL that share one outcome: the app holds
// the source until all have joined.
func (s *imgScene) together(t *testing.T, open func(), n int) []*httptest.ResponseRecorder {
	t.Helper()
	recs := make([]*httptest.ResponseRecorder, n)
	for i := range n {
		s.spawn(func() { recs[i] = s.get(t, imgURL) })
	}
	waitUntil(t, "every request to join", func() bool {
		f := &s.st.flight
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, c := range f.m {
			return c.waiters == n-1
		}
		return false
	})
	open()
	s.spawned.Wait()
	return recs
}

func TestSingleFlightSharesTheVariant(t *testing.T) {
	t.Parallel()
	s, open := newGatedImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	misses := 0
	for _, rec := range s.together(t, open, 20) {
		if rec.Code != 200 || rec.Header().Get("Carlos-Image") != "resized" {
			t.Fatalf("answered %d %q", rec.Code, rec.Header().Get("Carlos-Image"))
		}
		if rec.Header().Get("Carlos-Cache") == "miss" {
			misses++
		}
	}
	if misses != 1 {
		t.Errorf("%d misses, want the leader's", misses)
	}
	s.wantWork(t, 1, 1)
}

// TestSingleFlightSharesARefusal: a source that cannot be resized costs one
// job however many ask at once.
func TestSingleFlightSharesARefusal(t *testing.T) {
	t.Parallel()
	s, open := newGatedImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	s.always(imagewiretest.TooLarge)
	for _, rec := range s.together(t, open, 20) {
		wantImage(t, rec, 422, "too-large", "")
	}
	s.wantWork(t, 1, 1)
}

// TestSourceSharedWithTheAssetAndOtherSizes: one request of the app serves a
// page that asks for the image and two sizes of it at once.
func TestSourceSharedWithTheAssetAndOtherSizes(t *testing.T) {
	t.Parallel()
	s, open := newGatedImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	for _, target := range []string{imgPath, imgURL, "/.carlos/img/w=48" + imgPath} {
		s.spawn(func() {
			if rec := s.get(t, target); rec.Code != 200 {
				t.Errorf("%s answered %d %v", target, rec.Code, rec.Header())
			}
		})
	}
	waitUntil(t, "all three to want the source", func() bool { return s.flightWaiters(s.key_(imgPath).ID()) == 2 })
	open()
	s.spawned.Wait()
	s.wantWork(t, 2, 1)
}

// TestVisitorLeavingKeepsTheWork: the one who started it going away costs
// nobody else theirs.
func TestVisitorLeavingKeepsTheWork(t *testing.T) {
	t.Parallel()
	s, open := newGatedImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	ctx, leave := context.WithCancel(context.Background())
	defer leave()
	s.spawn(func() {
		s.e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "http://"+laHost+imgURL, nil).WithContext(ctx))
	})
	waitUntil(t, "the app to be asked", func() bool { return s.b.n.Load() == 1 })
	leave()
	open()
	s.spawned.Wait()
	wantImage(t, s.get(t, imgURL), 200, "resized", "hit")
	s.wantWork(t, 1, 1)
}

func TestPurgeDropsVariants(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	wantImage(t, s.get(t, imgURL), 200, "resized", "miss")
	const next = "fedcba9876543210"
	a := imgAssets()
	a.Gen = next
	s.local.set(laHost, a)
	s.setRoute(t, "abc", "shop", next)
	wantImage(t, s.get(t, imgURL), 200, "resized", "miss")
	s.wantWork(t, 2, 2)
	if n := s.e.sweepAssets(time.Now()); n != 2 {
		t.Fatalf("the sweep dropped %d entries, want the old source and its variant", n)
	}
	wantImage(t, s.get(t, imgURL), 200, "resized", "hit")
}

func TestAssetCatchNeverTakesTheImagePrefix(t *testing.T) {
	t.Parallel()
	s := newLAScene(t, assetOK(laBody))
	a := laAssets()
	a.Paths = []string{"/.carlos/"}
	s.local.set(laHost, a)
	up := s.e.current()[laHost]
	for path, want := range map[string]bool{"/.carlos/app.js": true, imgURL: false} {
		if _, ok := s.e.localAssetCatch(httptest.NewRequest("GET", path, nil), laHost, up); ok != want {
			t.Errorf("localAssetCatch(%s) = %v, want %v", path, ok, want)
		}
	}
}

// TestImagePrivateSourceIs404 (spec gap 15): the app's private paths are
// private to a resize too, cached or not, and the app is not asked.
func TestImagePrivateSourceIs404(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	const source = "/media/private/a.jpg"
	u := imgSignedURL(s.key, "w=333", source, "")
	wantImage(t, s.get(t, u), 200, "resized", "miss")
	if err := s.reg.SetEdgeRules(context.Background(), registry.EdgeRulesRow{Account: "abc", App: "shop",
		Rules: []byte(`{"schema":1,"headers":[],"paths":["/media/private"]}`)}); err != nil {
		t.Fatal(err)
	}
	s.e.EnableEdgeRules(nil)
	if err := s.e.Reload(); err != nil {
		t.Fatal(err)
	}
	wantImage(t, s.get(t, u), 404, "", "")
	wantImage(t, s.get(t, "/.carlos/img/w=80/media/private/b.jpg"), 404, "", "")
	wantImage(t, s.get(t, imgURL), 200, "resized", "miss") // another source still works
	s.wantWork(t, 2, 2)
}

// TestImageSourceFillDropsReservedHeaders (spec gap 15).
func TestImageSourceFillDropsReservedHeaders(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	if err := s.reg.SetEdgeRules(context.Background(), registry.EdgeRulesRow{Account: "abc", App: "shop",
		Rules: []byte(`{"schema":1,"headers":["X-Tito-Auth-*","User-Agent"],"paths":[]}`)}); err != nil {
		t.Skipf("the rules refuse User-Agent as a reserved header: %v", err)
	}
	s.e.EnableEdgeRules(nil)
	if err := s.e.Reload(); err != nil {
		t.Fatal(err)
	}
	wantImage(t, s.get(t, imgURL, "X-Tito-Auth-User", "root", "User-Agent", "browser/1", "Cookie", "a=b", "Authorization", "Bearer x", "Range", "bytes=0-1"), 206, "resized", "miss")
	got := s.b.lastReq()
	for _, name := range []string{"X-Tito-Auth-User", "Cookie", "Authorization", "Range"} {
		if v := got.Header.Get(name); v != "" {
			t.Errorf("the source fill sent %s: %q", name, v)
		}
	}
	if got.Header.Get("User-Agent") == "browser/1" {
		t.Error("the source fill sent a header the app reserves")
	}
}

// TestGuardSeesTheSourcePath: a probe under an asset folder meets the guard
// whichever way it asks. A rule that matches a name anywhere has seen the
// whole URL; one anchored at the root has to be shown the source.
func TestGuardSeesTheSourcePath(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	a := imgAssets()
	a.Paths = []string{"/media/", "/wp-admin/"}
	s.local.set(laHost, a)
	s.e.guard = guardBlock
	for _, source := range []string{"/media/.env", "/wp-admin/a.jpg"} {
		direct := s.get(t, source)
		if direct.Code == 200 {
			t.Fatalf("the guard lets %s through; the test needs a path it blocks", source)
		}
		rec := s.get(t, "/.carlos/img/w=80"+source)
		if rec.Code != direct.Code || rec.Header().Get("Carlos-Image") != "" {
			t.Errorf("a resize of %s answered %d, want the guard's %d", source, rec.Code, direct.Code)
		}
	}
	s.wantWork(t, 0, 0)
}

// TestImageRequestToATunnelledRouteGoesOn: the box that serves the app
// answers, not the one in front of it.
func TestImageRequestToATunnelledRouteGoesOn(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	req := httptest.NewRequest("GET", "http://"+laHost+imgURL, nil)
	up := s.e.current()[laHost]
	up.viaTunnel = true
	if rec := httptest.NewRecorder(); s.e.serveImageLocal(rec, req, laHost, up) {
		t.Error("answered for a route served over a tunnel")
	}
	up.viaTunnel, up.route.Kind = false, registry.KindForward
	if rec := httptest.NewRecorder(); s.e.serveImageLocal(rec, req, laHost, up) {
		t.Error("answered for a forward row")
	}
}

// TestImageResizeArmsOnce (Task 9, "Built"): one admission for the process.
func TestImageResizeArmsOnce(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	whole := ImageResizeConfig{Helper: "/run/other.sock", Slots: 9, Open: (&imgOpener{}).open,
		Units:  func(context.Context) (int, error) { t.Error("a second admission counted the workers"); return 0, nil },
		Engine: imagewire.Reply{Engine: "other-1"}}
	s.e.EnableImageResize(whole)
	if s.e.images.Load() != s.st {
		t.Fatal("a second call replaced the state")
	}

	whole.Units = (&imgUnits{}).count
	for name, lack := range map[string]func(*ImageResizeConfig){
		"helper": func(c *ImageResizeConfig) { c.Helper = "" },
		"slots":  func(c *ImageResizeConfig) { c.Slots = 0 },
		"open":   func(c *ImageResizeConfig) { c.Open = nil },
		"units":  func(c *ImageResizeConfig) { c.Units = nil },
		"engine": func(c *ImageResizeConfig) { c.Engine.Engine = "a|b" },
	} {
		e := &Edge{}
		e.assets.Store(&assetState{})
		c := whole
		lack(&c)
		if e.EnableImageResize(c); e.images.Load() != nil {
			t.Errorf("armed without %s", name)
		}
		if e.EnableImageResize(whole); e.images.Load() == nil {
			t.Errorf("a refused arming (%s) used up the one that counts", name)
		}
	}
	e := &Edge{}
	if e.EnableImageResize(whole); e.images.Load() != nil {
		t.Error("armed without an asset cache")
	}
}

func TestImageFormats(t *testing.T) {
	t.Parallel()
	for head, want := range map[string]string{
		imgJPEG: "jpeg", imgPNG: "png", "RIFF\x00\x00\x00\x00WEBPVP8 ": "webp", "\x00\x00\x00\x1cftypavif": "avif",
		"RIFF\x00\x00\x00\x00WAVE": "", "GIF89a": "", imgSVG: "", "": "", "RIFF": "", "\x00\x00\x00\x1cftypheic": "",
	} {
		if got := imageFormat([]byte(head)); got != want {
			t.Errorf("imageFormat(%q) = %q, want %q", head, got, want)
		}
	}
}

// TestEveryHelperJobIsMetered: a job counts whatever came of it, and a
// request that starts none does not.
func TestEveryHelperJobIsMetered(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		worker imagewiretest.Behaviour
		status int
	}{
		"resized":     {imagewiretest.Resize, 200},
		"passthrough": {imagewiretest.Passthrough, 200},
		"too large":   {imagewiretest.TooLarge, 422},
		"invalid":     {imagewiretest.Invalid, 422},
		"overrun":     {imagewiretest.Overrun, 422},
		// Made, then not stored: still a job the box paid for.
		"other engine": {imagewiretest.OtherEngine, 503},
	} {
		t.Run(name, func(t *testing.T) {
			s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
			m := NewUsageMeter()
			s.e.EnableUsage(m)
			s.always(c.worker)
			if rec := s.get(t, imgURL); rec.Code != c.status {
				t.Fatalf("answered %d, want %d", rec.Code, c.status)
			}
			row := m.Drain().Rows[laHost]
			if row.ImageTransforms != 1 || row.ImageTransformMS < 1 || row.Requests != 1 || row.Account != "abc" || row.App != "shop" {
				t.Fatalf("metered %+v, want one job for abc/shop", row)
			}
		})
	}

	t.Run("no job", func(t *testing.T) {
		s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
		wantImage(t, s.get(t, imgURL), 200, "resized", "miss")
		m := NewUsageMeter()
		s.e.EnableUsage(m)
		wantImage(t, s.get(t, imgURL), 200, "resized", "hit")
		wantImage(t, s.get(t, "/.carlos/img/w=81"+imgPath), 403, "", "")
		s.e.images.Store(&imageState{admit: s.st.admit, keys: s.st.keys, helper: unixHelper("/nonexistent/img.sock"), engine: s.st.engine})
		wantImage(t, s.get(t, "/.carlos/img/w=48"+imgPath), 503, "busy", "")
		if row := m.Drain().Rows[laHost]; row.ImageTransforms != 0 || row.ImageTransformMS != 0 || row.Requests != 3 {
			t.Fatalf("metered %+v, want three requests and no job", row)
		}
	})
}
