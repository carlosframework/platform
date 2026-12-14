package edge

import (
	"bytes"
	"context"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/imageurl"
	"github.com/carlosframework/platform/internal/imagewire"
	"github.com/carlosframework/platform/internal/imagewire/imagewiretest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// Acceptance of image resizing (edge image resize plan 1, Task 15; spec §15),
// with the stub helper on a real socket. The TestImageE2E tests with two
// edges run the visitor's whole path over TLS: either edge, the backhaul
// between them, a real store and a real app. Both edges are armed, so a job
// at the far one would show. The abuse tests run on one edge, in process:
// what they bound is per box.

// imgAccept is two edges, the app's keys on the home's row, and a stub
// helper whose answer depends on the source.
type imgAccept struct {
	*imageE2E
	k1, k2, k3 imageurl.Key
}

func newImgAccept(t *testing.T) *imgAccept {
	t.Helper()
	s := &imgAccept{imageE2E: &imageE2E{}, k1: imgNewKey(t), k2: imgNewKey(t), k3: imgNewKey(t)}
	s.assetE2E = newAssetE2E(t, assetE2EOpts{
		handler: func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("Cache-Control", "public, max-age=3600")
			h.Set("Content-Type", "image/jpeg")
			body := imgJPEG + r.URL.Path
			switch r.URL.Path {
			case "/assets/private.jpg":
				h.Set("Cache-Control", "private")
			case "/assets/cookie.jpg":
				h.Set("Set-Cookie", "session=1")
			case "/assets/fixed.jpg":
				h.Set("Cache-Control", "public, max-age=3600, no-transform")
			case "/assets/logo.svg":
				h.Set("Content-Type", "image/svg+xml")
				body = imgSVG
			}
			io.WriteString(w, body)
		},
		route: func(rt *registry.Route) {
			rt.ImageKeys = provision.EncodeImageKeys([]provision.ImageKey{imgEntry(s.k1, "1")})
		},
	})
	s.policy.sizes = []int{80, 112}
	s.settle(t)
	s.jobs = imgE2EArmWith(t, s.a.edge, func(_ imagewire.Request, src []byte) imagewiretest.Behaviour {
		switch {
		case bytes.HasSuffix(src, []byte("/assets/huge.jpg")):
			return imagewiretest.TooLarge
		case bytes.HasSuffix(src, []byte("/assets/broken.jpg")):
			return imagewiretest.Invalid
		}
		return imagewiretest.Resize
	})
	s.farJobs = imgE2EArm(t, s.b.edge)
	return s
}

func (s *imgAccept) edges() map[string]*backhaulEdge {
	return map[string]*backhaulEdge{"home": s.a, "far": s.b}
}

// want fetches path at be and checks the status, Carlos-Image and, unless it
// is "", Carlos-Cache, which a far edge does not pass on from the home.
func (s *imgAccept) want(t *testing.T, be *backhaulEdge, path string, status int, image, cache string, hdr ...string) (*http.Response, string) {
	t.Helper()
	resp, body := s.fetch(t, be, path, hdr...)
	if resp.StatusCode != status || resp.Header.Get(imageHeader) != image || (cache != "" && resp.Header.Get("Carlos-Cache") != cache) {
		t.Fatalf("%s = %d, Carlos-Image %q, Carlos-Cache %q, %.60q; want %d, %q, %q", path, resp.StatusCode,
			resp.Header.Get(imageHeader), resp.Header.Get("Carlos-Cache"), body, status, image, cache)
	}
	if status >= 400 && resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("%s: a %d has Cache-Control %q, want no-store", path, status, resp.Header.Get("Cache-Control"))
	}
	return resp, body
}

// TestImageE2EHomeAndFar is acceptance: what a page may ask for, by size, by
// signature and by format, answers the same through either edge; the home
// does every job; a purge and a key rotation reach both.
func TestImageE2EHomeAndFar(t *testing.T) {
	s := newImgAccept(t)
	const src = "/assets/a.jpg"
	wantJobs := func(n int64, what string) {
		t.Helper()
		if s.jobs.Load() != n || s.farJobs.Load() != 0 {
			t.Fatalf("%s: %d jobs at the home and %d at the far edge, want %d and none", what, s.jobs.Load(), s.farJobs.Load(), n)
		}
	}
	// The far edge first, so that it is the one that finds nothing stored.
	both := func(path, image, mediaType, body string, hdr ...string) {
		t.Helper()
		for i, be := range []*backhaulEdge{s.b, s.a} {
			resp, got := s.want(t, be, path, 200, image, []string{"", "hit"}[i], hdr...)
			if resp.Header.Get("Content-Type") != mediaType || got != body {
				t.Fatalf("%s answered %q as %s, want %q as %s", path, got, resp.Header.Get("Content-Type"), body, mediaType)
			}
		}
	}
	stub := func(opts, class string) string { return "stub:" + opts + ":" + class }

	both("/.carlos/img/w=80"+src, imageResized, "image/avif", stub("w=80", "avif"), "Accept", imgChrome)
	both("/.carlos/img/w=80"+src, imageResized, "image/webp", stub("w=80", "webp"), "Accept", "image/webp")
	both("/.carlos/img/w=80"+src, imageResized, "image/jpeg", stub("w=80", "legacy"), "Accept", "image/jpeg")
	both("/.carlos/img/w=112,h=112,fit=cover"+src, imageResized, "image/avif", stub("w=112,h=112,fit=cover", "avif"))
	odd := imgSignedURL(s.k1, "w=333,q=60", src, "v=2")
	both(odd, imageResized, "image/avif", stub("w=333,q=60", "avif"))
	wantJobs(5, "five variants")
	both("/.carlos/img/w=80/assets/logo.svg", imagePassthrough, "image/svg+xml", imgSVG)
	for _, be := range s.edges() {
		s.want(t, be, "/.carlos/img/w=333"+src, 403, "", "")
	}
	wantJobs(5, "nothing more to resize")

	// A purge: the far edge asks the home, so it needs no poll of its own.
	asked := s.app.n.Load()
	s.setHome(t, func(rt *registry.Route) { rt.AssetGen = e2eGen2 })
	s.settle(t)
	both("/.carlos/img/w=80"+src, imageResized, "image/avif", stub("w=80", "avif"))
	wantJobs(6, "after a purge")
	if n := s.app.n.Load(); n != asked+1 {
		t.Fatalf("the app saw %d requests after a purge, want one for the source", n-asked)
	}

	// A rotation keeps the last key's URLs; the next one ends them.
	rotate := func(keys ...provision.ImageKey) {
		t.Helper()
		if err := s.a.edge.reg.SetImageKeys(laHost, provision.EncodeImageKeys(keys)); err != nil {
			t.Fatal(err)
		}
		if err := s.a.edge.Reload(); err != nil {
			t.Fatal(err)
		}
	}
	rotate(imgEntry(s.k2, "1"), imgEntry(s.k1, "1"))
	both(odd, imageResized, "image/avif", stub("w=333,q=60", "avif"))
	for _, be := range s.edges() { // another key's signature of the same thing is the same variant
		s.want(t, be, imgSignedURL(s.k2, "w=333,q=60", src, "v=2"), 200, imageResized, "")
	}
	rotate(imgEntry(s.k3, "1"), imgEntry(s.k2, "1"))
	for _, be := range s.edges() {
		s.want(t, be, odd, 403, "", "")
		s.want(t, be, imgSignedURL(s.k2, "w=333,q=60", src, "v=2"), 200, imageResized, "")
	}
	wantJobs(7, "after the rotations")
	if st := s.bStore.Stats(); st.Entries != 0 || st.Reserved != 0 {
		t.Fatalf("the far edge stored %+v", st)
	}
}

// TestImageE2ESourceRefusalsCachedOrNot is acceptance: a source the app does
// not let anyone keep or change is refused, saying why, whether or not a
// page has just loaded it.
func TestImageE2ESourceRefusalsCachedOrNot(t *testing.T) {
	for _, c := range []struct{ source, image string }{
		{"/assets/private.jpg", imageSourceNotCacheable},
		{"/assets/cookie.jpg", imageSourceNotCacheable},
		{"/assets/fixed.jpg", imageNoTransform},
	} {
		t.Run(c.image+c.source, func(t *testing.T) {
			s := newImgAccept(t)
			for _, warm := range []bool{false, true} {
				for name, be := range s.edges() {
					if warm {
						if resp, body := s.fetch(t, be, c.source); resp.StatusCode != 200 || body != imgJPEG+c.source {
							t.Fatalf("the source itself at the %s: %d %q", name, resp.StatusCode, body)
						}
					}
					s.want(t, be, "/.carlos/img/w=80"+c.source, 422, c.image, "")
				}
			}
			if s.jobs.Load() != 0 || s.farJobs.Load() != 0 {
				t.Fatalf("%d and %d jobs, want none", s.jobs.Load(), s.farJobs.Load())
			}
		})
	}
}

// TestImageE2EMeteredOnceAsAHop is acceptance (spec §15): through the far
// edge, whatever the answer, the app's bill is one request at the home, as a
// hop, of the bytes the visitor got, and nothing at the far edge.
func TestImageE2EMeteredOnceAsAHop(t *testing.T) {
	s := newImgAccept(t)
	check := func(path string, status int, image string) {
		t.Helper()
		_, body := s.want(t, s.b, path, status, image, "")
		home, far := s.wantMeteredOnce(t, "home")
		if home.hopRequests != 1 || home.hopBytes != int64(len(body)) || home.bytes != home.hopBytes || far.bytes != 0 {
			t.Fatalf("%s: metered home %+v far %+v, want one hop of %d bytes", path, home, far, len(body))
		}
	}
	const p = "/.carlos/img/w=80/assets/"
	check(p+"a.jpg", 200, imageResized)
	check(p+"a.jpg", 200, imageResized)
	check(p+"logo.svg", 200, imagePassthrough)
	check("/.carlos/img/w=80,z=1/assets/a.jpg", 400, "")
	check("/.carlos/img/w=81/assets/a.jpg", 403, "")
	check("/.carlos/img/w=80/elsewhere/a.jpg", 404, "")
	check(p+"private.jpg", 422, imageSourceNotCacheable)
	check(p+"fixed.jpg", 422, imageNoTransform)
	check(p+"huge.jpg", 422, imageTooLarge)
	check(p+"broken.jpg", 422, imageInvalid)
	s.holdSlots(t)
	check(p+"b.jpg", 503, imageBusy)
}

// holdSlots takes both of the home's slots.
func (s *imgAccept) holdSlots(t *testing.T) (release func()) {
	t.Helper()
	admit := s.a.edge.images.Load().admit
	var held []func(bool)
	for range 2 {
		r, ok := admit.acquire(context.Background(), "abc/holder", true)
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

// TestImageE2EExpiryFollowsTheSource is acceptance: a resized copy lives as
// long as its source and no longer, and a source that expires while its
// request waits for a slot is not resized.
func TestImageE2EExpiryFollowsTheSource(t *testing.T) {
	s := newImgAccept(t)
	var ahead atomic.Int64
	s.a.edge.stopAssetSweep()
	s.a.edge.assets.Store(&assetState{store: s.aStore, local: s.policy,
		now: func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }})

	const path = "/.carlos/img/w=80/assets/a.jpg"
	resp, _ := s.want(t, s.b, path, 200, imageResized, "")
	if cc := resp.Header.Get("Cache-Control"); cc != "public, max-age=3600" {
		t.Fatalf("Cache-Control = %q, want the source's", cc)
	}
	ahead.Store(int64(59 * time.Minute))
	resp, _ = s.want(t, s.b, path, 200, imageResized, "")
	if age, _ := strconv.Atoi(resp.Header.Get("Age")); age < 59*60 || age > 60*60 {
		t.Fatalf("Age = %s at 59 minutes", resp.Header.Get("Age"))
	}

	release := s.holdSlots(t)
	waiting := s.fetchAsync(s.b, "/.carlos/img/w=112/assets/a.jpg")
	admit := s.a.edge.images.Load().admit
	waitUntil(t, "the request to wait for a slot", func() bool {
		admit.mu.Lock()
		defer admit.mu.Unlock()
		return len(admit.waiters) == 1
	})
	ahead.Store(int64(61 * time.Minute))
	release()
	got := e2eAwait(t, waiting)
	if got.err != nil || got.resp.StatusCode != 422 || got.resp.Header.Get(imageHeader) != imageSourceNotCacheable {
		t.Fatalf("a source that expired in the queue answered %+v", got)
	}
	if n := s.jobs.Load(); n != 1 {
		t.Fatalf("%d jobs, want the first alone", n)
	}
}

// ---- abuse (spec §15) ----

// flood runs do for 0 to n-1, 16 at a time.
func flood(n int, do func(i int)) {
	var next atomic.Int64
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for i := int(next.Add(1)) - 1; i < n; i = int(next.Add(1)) - 1 {
				do(i)
			}
		})
	}
	wg.Wait()
}

// ask is get without a test's helper calls, for other goroutines.
func (s *imgScene) ask(target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://"+target, nil))
	return rec
}

// TestImageE2ENoUnsignedWorkOutsideTheSet is acceptance: 10,000 different
// options nobody signed cost no helper job and no request of the app.
func TestImageE2ENoUnsignedWorkOutsideTheSet(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	var bad atomic.Int64
	seen := make([]string, 10000)
	flood(len(seen), func(i int) {
		w := 1 + i%4096
		opts := []string{
			fmt.Sprintf("w=%d,h=%d", w, 1+(w+i)%4096), // never square
			fmt.Sprintf("w=80,q=%d,f=%s", 1+i%100, []string{"avif", "webp", "jpeg", "png"}[i/4%4]),
			fmt.Sprintf("w=%d,q=%d", w, 1+i/4096),
			fmt.Sprintf("h=%d,f=webp,x=%d", w, i), // not the grammar
		}[i%4]
		seen[i] = opts
		if rec := s.ask(laHost + "/.carlos/img/" + opts + imgPath); rec.Code != 403 && rec.Code != 400 {
			bad.Add(1)
		}
	})
	if n := bad.Load(); n != 0 {
		t.Fatalf("%d of %d were not refused", n, len(seen))
	}
	s.wantWork(t, 0, 0)
	s.wantIdle(t)
}

// TestImageE2EDeclaredSizesNeverEmptyTheSignedBucket is acceptance: anyone
// may ask for declared sizes of as many sources as they like, and what the
// app signs is still resized.
func TestImageE2EDeclaredSizesNeverEmptyTheSignedBucket(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	wantImage(t, s.get(t, imgURL), 200, "resized", "miss") // the source is stored
	var busy atomic.Int64
	flood(10000, func(i int) {
		if s.ask(fmt.Sprintf("%s/.carlos/img/w=80/media/%d.jpg", laHost, i)).Code == 503 {
			busy.Add(1)
		}
	})
	if busy.Load() == 0 {
		t.Fatal("the flood never emptied the unsigned bucket, so this proves nothing")
	}
	for i := range 10 {
		wantImage(t, s.get(t, imgSignedURL(s.key, fmt.Sprintf("w=%d", 200+i), imgPath, "")), 200, "resized", "miss")
	}
	s.wantIdle(t)
}

// TestImageE2EOneAppCannotSlowAnother is acceptance: an app signing variants
// without end is told busy, and another app's pages on the box never wait on
// it. The time bound is wide because CI machines stall; the spec's 10% is
// measured on a real box (plan 2's rollout).
func TestImageE2EOneAppCannotSlowAnother(t *testing.T) {
	t.Parallel()
	const blog = "blog.example.com"
	page := newLABackend(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "a page") })
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"),
		registry.Route{Host: blog, Kind: "instance", Addr: page.srv.Listener.Addr().String(), Status: "ready", Account: "abc", App: "blog"})
	s.mu.Lock()
	s.behave = func(imagewire.Request, []byte) imagewiretest.Behaviour {
		<-time.After(20 * time.Millisecond)
		return imagewiretest.Resize
	}
	s.mu.Unlock()

	stop, done := make(chan struct{}), make(chan struct{})
	var asked, busy, served atomic.Int64
	go func() {
		defer close(done)
		flood(10000, func(i int) {
			select {
			case <-stop:
				return
			default:
			}
			asked.Add(1)
			switch s.ask(laHost + imgSignedURL(s.key, fmt.Sprintf("w=%d,q=%d", 1+i%4096, 1+i/4096), imgPath, "")).Code {
			case 503:
				busy.Add(1)
			case 200:
				served.Add(1)
			}
		})
	}()
	waitUntil(t, "the flood to be told busy", func() bool { return busy.Load() > 0 })
	var slowest time.Duration
	for range 300 {
		began := time.Now()
		if rec := s.ask(blog + "/"); rec.Code != 200 || rec.Body.String() != "a page" {
			t.Fatalf("the other app answered %d %q", rec.Code, rec.Body.String())
		}
		slowest = max(slowest, time.Since(began))
	}
	close(stop)
	<-done
	if slowest > imageSlotWait/2 {
		t.Errorf("the slowest of the other app's pages took %v", slowest)
	}
	if most := int64(imageSignedBurst + 1); served.Load() == 0 || busy.Load() < asked.Load()-served.Load() || s.jobs.Load() > most+int64(imageSignedRate*30) {
		t.Errorf("%d asked, %d resized, %d busy, %d jobs", asked.Load(), served.Load(), busy.Load(), s.jobs.Load())
	}
	s.wantIdle(t)
}

// TestImageE2EAdmissionUnderMixedLoad is acceptance: whatever mix of requests
// arrives at once, no more images are worked on than there are slots. One
// app's bucket runs out long before the queue is full, so the queue's limit is
// TestImageE2EAFullQueueIsBusyAtOnce's, and that a slot outlasts its worker is
// TestJobHandsExitProofToAdmission's.
func TestImageE2EAdmissionUnderMixedLoad(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".svg") {
			imgAnswer(imgSVG, "image/svg+xml")(w, r)
			return
		}
		imgAnswer(imgJPEG, "image/jpeg")(w, r)
	})
	var running, mostRunning atomic.Int64
	s.mu.Lock()
	s.behave = func(imagewire.Request, []byte) imagewiretest.Behaviour {
		n := running.Add(1)
		defer running.Add(-1)
		for old := mostRunning.Load(); n > old && !mostRunning.CompareAndSwap(old, n); old = mostRunning.Load() {
		}
		<-time.After(5 * time.Millisecond)
		return imagewiretest.Resize
	}
	s.mu.Unlock()
	var wrong atomic.Int64
	want := func(i, code int, allowed ...int) {
		for _, a := range allowed {
			if code == a {
				return
			}
		}
		wrong.Add(1)
		t.Errorf("request %d answered %d, want one of %v", i, code, allowed)
	}
	var wg sync.WaitGroup
	for i := range 300 {
		wg.Go(func() {
			switch i % 3 {
			case 0:
				want(i, s.ask(fmt.Sprintf("%s/.carlos/img/w=80,w=%d%s", laHost, i, imgPath)).Code, 400)
			case 1:
				// One piece of work has at most assetMaxWaiters waiting on it.
				want(i, s.ask(laHost+"/.carlos/img/w=80/media/logo.svg").Code, 200, 503)
			case 2:
				want(i, s.ask(laHost+imgSignedURL(s.key, fmt.Sprintf("w=%d", 100+i), imgPath, "")).Code, 200, 503)
			}
		})
	}
	wg.Wait()
	if mostRunning.Load() > 2 || mostRunning.Load() == 0 {
		t.Fatalf("%d images worked on at once over 2 slots", mostRunning.Load())
	}
	s.wantIdle(t)
}

// TestImageE2EAFullQueueIsBusyAtOnce is acceptance: with every slot taken and
// as many apps' jobs waiting as may wait, one more visitor is told busy
// without joining them, nobody who waits loses their place, and the next one
// after the queue has gone is served. The 64 stand in the queue with an hour
// to wait. A refused request is put in and taken out under one hold of the
// lock, so a 65th is only ever seen when the limit is not kept.
func TestImageE2EAFullQueueIsBusyAtOnce(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	release := s.holdSlots(t)
	queue := func(w []*imageWaiter) {
		s.st.admit.mu.Lock()
		defer s.st.admit.mu.Unlock()
		s.st.admit.waiters = w
	}
	var full []*imageWaiter
	for i := range imageMaxWaiting {
		full = append(full, &imageWaiter{app: fmt.Sprintf("other/app%d", i), signed: true, by: time.Now().Add(time.Hour), granted: make(chan struct{})})
	}
	queue(full)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- s.ask(laHost + "/.carlos/img/w=80" + imgPath) }()
	look := time.NewTicker(time.Millisecond)
	defer look.Stop()
	most := 0
	var rec *httptest.ResponseRecorder
	for rec == nil {
		select {
		case rec = <-answered:
		case <-look.C:
			most = max(most, s.waiting())
		}
	}
	if rec.Code != 503 || rec.Header().Get(imageHeader) != imageBusy || most > imageMaxWaiting {
		t.Errorf("with a full queue: %d, Carlos-Image %q, %d seen waiting, want busy without joining %d", rec.Code, rec.Header().Get(imageHeader), most, imageMaxWaiting)
	}
	if n := s.waiting(); n != imageMaxWaiting || s.jobs.Load() != 0 {
		t.Errorf("%d wait and %d jobs ran, want %d and none", n, s.jobs.Load(), imageMaxWaiting)
	}
	queue(nil)
	release()
	if rec := s.ask(laHost + "/.carlos/img/w=80" + imgPath); rec.Code != 200 || rec.Header().Get(imageHeader) != imageResized {
		t.Errorf("once the queue had gone: %d, Carlos-Image %q, want resized", rec.Code, rec.Header().Get(imageHeader))
	}
	s.wantIdle(t)
}

// ---- the provider boundary (spec §13) ----

// TestImageCodeImportsNoAWSSDK, in the way of TestAssetCodeImportsNoAWSSDK:
// the grammar and the wire reach no AWS package, and this directory's image
// code imports none. The scenes above are the run with no AWS configuration.
func TestImageCodeImportsNoAWSSDK(t *testing.T) {
	t.Parallel()
	const aws, module = "github.com/aws/", "github.com/carlosframework/platform/internal/"
	for _, pkg := range []string{module + "imageurl", module + "imagewire"} {
		out, err := exec.Command("go", "list", "-deps", pkg).Output()
		if err != nil {
			t.Fatalf("go list -deps %s: %v", pkg, err)
		}
		deps := strings.Fields(string(out))
		if len(deps) == 0 || deps[len(deps)-1] != pkg {
			t.Fatalf("go list -deps %s did not list the package itself", pkg)
		}
		for _, d := range deps {
			if strings.HasPrefix(d, aws) {
				t.Errorf("%s depends on %s", pkg, d)
			}
		}
	}
	files, err := filepath.Glob("image*.go")
	if err != nil {
		t.Fatal(err)
	}
	parsed := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		parsed++
		for _, imp := range af.Imports {
			if strings.HasPrefix(strings.Trim(imp.Path.Value, `"`), aws) {
				t.Errorf("%s imports %s", f, imp.Path.Value)
			}
		}
	}
	if parsed == 0 {
		t.Fatal("no image*.go file was read")
	}
}
