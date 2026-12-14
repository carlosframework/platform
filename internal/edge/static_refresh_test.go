package edge

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// slowSiteStore is a deployment bucket a long way off: opening the artifact
// at key takes until gate closes, and gives up when the caller's context
// ends, as an S3 read does.
type slowSiteStore struct {
	release.Store
	key     string
	gate    chan struct{}
	started chan struct{} // one send per open of key, while there is room
	opens   atomic.Int32
}

func (s *slowSiteStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	if key == s.key {
		s.opens.Add(1)
		select {
		case s.started <- struct{}{}:
		default:
		}
		select {
		case <-s.gate:
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	return release.OpenObject(ctx, s.Store, key)
}

// slowSite is a site serving nothing yet, promoted at v1, whose v2 artifact
// is slow to read. promote moves its channel.
func slowSite(t *testing.T, slowVersion string) (h *staticSite, store *slowSiteStore, promote func(string)) {
	t.Helper()
	inner := release.NewDirStore(filepath.Join(t.TempDir(), "store"))
	priv, pub := testKeys(t)
	for _, v := range []string{"v1", "v2", "v3"} {
		shipSite(t, inner, "site", v, map[string]string{"index.html": "home " + v})
	}
	promote = func(v string) {
		t.Helper()
		if err := release.Promote(context.Background(), inner, priv, release.OpsAccount, "site", "stable", v); err != nil {
			t.Fatalf("Promote %s: %v", v, err)
		}
	}
	promote("v1")
	store = &slowSiteStore{Store: inner, gate: make(chan struct{}), started: make(chan struct{}, 1),
		key: release.ArtifactKey(release.OpsAccount, "site", slowVersion, siteArtifactFile)}
	rt := registry.Route{Host: "site.example.com", Kind: "static", App: "site", Channel: "stable", Status: "ready"}
	h = newStaticHandler(rt, store, pub, filepath.Join(t.TempDir(), "cache")).(*staticSite)
	return h, store, promote
}

// getWithin asks h for the home page as a client that hangs up after d.
func getWithin(h http.Handler, d time.Duration) (code int, body string) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	req := httptest.NewRequest("GET", "http://site.example.com/", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

// wantHome asks h for the home page once, as a patient client.
func wantHome(t *testing.T, h http.Handler, want string) {
	t.Helper()
	if code, body := getWithin(h, 10*time.Second); code != http.StatusOK || body != want {
		t.Fatalf("got %d %q, want %q", code, body, want)
	}
}

// settle waits for the running refresh, if any.
func (s *staticSite) settle() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.refresh != nil {
		s.awaitLocked(context.Background(), s.refresh, time.Minute)
	}
}

// recv waits for a signal a test depends on.
func recv(t *testing.T, c <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(10 * time.Second):
		t.Fatalf("after 10s: %s", what)
	}
}

// A far box's clients all hang up before the new release has downloaded (a
// health checker waits about 2 s). The download carries on without them,
// once, and the new release is served (#1964: carloku.com's Sydney box
// served the old release for nine minutes).
func TestStaticDownloadOutlivesTheClientThatAskedForIt(t *testing.T) {
	h, store, promote := slowSite(t, "v2")
	h.patience = 10 * time.Millisecond
	wantHome(t, h, "home v1")
	promote("v2")
	for i := 0; i < 20; i++ {
		h.recheckNow()
		code, body := getWithin(h, 5*time.Millisecond)
		if code != http.StatusOK || body != "home v1" {
			t.Fatalf("request %d during the download = %d %q, want the release already here", i, code, body)
		}
	}
	close(store.gate)
	h.settle()
	wantHome(t, h, "home v2")
	if n := store.opens.Load(); n != 1 {
		t.Errorf("the artifact was downloaded %d times, want once", n)
	}
}

// While a release downloads, everyone else is answered from the one already
// here, at once.
func TestStaticDownloadHoldsUpNobody(t *testing.T) {
	h, store, promote := slowSite(t, "v2")
	h.patience = 10 * time.Millisecond
	wantHome(t, h, "home v1")
	promote("v2")
	h.recheckNow()
	asked := make(chan struct{})
	go func() { defer close(asked); getWithin(h, time.Minute) }()
	recv(t, store.started, "the download never started")
	h.recheckNow()
	// The gate is still shut, so an answer at all is one that did not wait.
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		if code, body := getWithin(h, time.Minute); code != http.StatusOK || body != "home v1" {
			t.Errorf("during the download: %d %q, want home v1", code, body)
		}
	}()
	recv(t, answered, "a request waited for someone else's download")
	recv(t, asked, "the client that started the download is still waiting")
	close(store.gate)
	h.settle()
	wantHome(t, h, "home v2")
}

// A first visitor has nothing older to be shown, so it waits for the
// download; one that gives up leaves the download running for the next.
func TestStaticFirstDownloadIsShared(t *testing.T) {
	h, store, _ := slowSite(t, "v1")
	if code, _ := getWithin(h, 5*time.Millisecond); code != http.StatusBadGateway {
		t.Fatalf("an impatient first visitor got %d, want 502", code)
	}
	recv(t, store.started, "the download never started")
	close(store.gate)
	wantHome(t, h, "home v1")
	if n := store.opens.Load(); n != 1 {
		t.Errorf("the artifact was downloaded %d times, want once", n)
	}
}

// A release whose bytes cannot be read is tried again within seconds, then
// less and less often, up to the recheck window.
func TestStaticRefreshRetriesWithinSeconds(t *testing.T) {
	h, _, _ := slowSite(t, "none")
	wantHome(t, h, "home v1")
	fail := errors.New("no bucket today")
	broken := &failingSiteStore{Store: h.store, err: fail}
	h.store = broken
	for _, want := range []time.Duration{2, 4, 8, 16, 32, 60, 60} {
		h.recheckNow()
		h.mu.Lock()
		rf, _ := h.refreshLocked()
		h.mu.Unlock()
		<-rf.done
		if !errors.Is(rf.err, fail) {
			t.Fatalf("refresh: %v, want %v", rf.err, fail)
		}
		h.mu.Lock()
		got := h.windowLocked()
		h.mu.Unlock()
		if got != want*time.Second {
			t.Fatalf("next try after %s, want %s", got, want*time.Second)
		}
	}
	broken.err = nil
	h.recheckNow()
	wantHome(t, h, "home v1")
	h.mu.Lock()
	defer h.mu.Unlock()
	if got := h.windowLocked(); got != staticRecheck {
		t.Fatalf("after a good refresh the next check is in %s, want %s", got, staticRecheck)
	}
}

// failingSiteStore fails or panics on every read while told to.
type failingSiteStore struct {
	release.Store
	err   error
	panic bool
	gets  atomic.Int32
}

func (s *failingSiteStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.gets.Add(1)
	if s.panic {
		panic("a bug in the store")
	}
	if s.err != nil {
		return nil, "", s.err
	}
	return s.Store.Get(ctx, key)
}

// A panic in a refresh costs that refresh: it runs on no request's goroutine,
// where net/http would have caught it, and one site must not end the edge.
func TestStaticRefreshPanicIsAFailure(t *testing.T) {
	h, _, _ := slowSite(t, "none")
	wantHome(t, h, "home v1")
	h.mu.Lock()
	h.store = &failingSiteStore{Store: h.store, panic: true}
	rf, _ := h.refreshLocked()
	h.mu.Unlock()
	<-rf.done
	if rf.err == nil || !strings.Contains(rf.err.Error(), "a bug in the store") {
		t.Fatalf("refresh: %v, want the panic as its error", rf.err)
	}
	if code, body := getWithin(h, time.Second); code != http.StatusOK || body != "home v1" {
		t.Fatalf("after the panic: %d %q, want home v1", code, body)
	}
}

// A store that stops answering ends the download; one that is only slow does
// not.
func TestStaticStallGuard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, g := withStallGuard(context.Background(), staticStall)
		defer g.stop()
		r := guardedReader{strings.NewReader("slow"), g}
		for i := 0; i < 4; i++ {
			<-time.After(staticStall - time.Second)
			if _, err := r.Read(make([]byte, 1)); err != nil || ctx.Err() != nil {
				t.Fatalf("byte %d: read %v, context %v; a slow store is not a stalled one", i, err, context.Cause(ctx))
			}
		}
		start := time.Now()
		<-ctx.Done()
		if took := time.Since(start); took != staticStall || !errors.Is(context.Cause(ctx), errStaticStall) {
			t.Fatalf("ended after %s with %v, want %s with %v", took, context.Cause(ctx), staticStall, errStaticStall)
		}
	})
}

// staticEdge is an edge serving site.example.com from the change-indexed
// store of slowSite's shape, following watch.
func staticEdge(t *testing.T, slowVersion string) (e *Edge, reg *registry.Registry, store *slowSiteStore, promote func(string)) {
	t.Helper()
	inner := release.NewDirStore(filepath.Join(t.TempDir(), "store"))
	inner.EnableChangeIndex()
	priv, pub := testKeys(t)
	for _, v := range []string{"v1", "v2", "v3"} {
		shipSite(t, inner, "site", v, map[string]string{"index.html": "home " + v})
	}
	promote = func(v string) {
		t.Helper()
		if err := release.Promote(context.Background(), inner, priv, release.OpsAccount, "site", "stable", v); err != nil {
			t.Fatalf("Promote %s: %v", v, err)
		}
	}
	promote("v1")
	store = &slowSiteStore{Store: inner, gate: make(chan struct{}), started: make(chan struct{}, 1),
		key: release.ArtifactKey(release.OpsAccount, "site", slowVersion, siteArtifactFile)}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := reg.Upsert(registry.Route{Host: "site.example.com", Kind: "static", App: "site", Channel: "stable", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	watch := release.NewChangeWatch(inner)
	e, err = New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	WithChangeWatch(func() *release.ChangeWatch { return watch })(e)
	e.EnableStatic(store, pub, filepath.Join(t.TempDir(), "cache"))
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	return e, reg, store, promote
}

// siteOf is the live handler of the app's channel.
func siteOf(t *testing.T, e *Edge) *staticSite {
	t.Helper()
	s := e.staticLive[[3]string{release.OpsAccount, "site", "stable"}].Value()
	if s == nil {
		t.Fatal("no live handler")
	}
	return s
}

// servingVersion is what s serves now, without asking it for anything.
func (s *staticSite) servingVersion() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.version
}

// A promote reaches an edge that nobody is asking for the site, well inside
// the recheck window, because the change index says the app moved. A site
// nobody has asked for is not fetched, and an unmoved one is not re-read.
func TestStaticFollowsTheChangeIndex(t *testing.T) {
	e, _, _, promote := staticEdge(t, "none")
	s := siteOf(t, e)
	round := func() {
		e.followStaticOnce(context.Background(), 0)
		s.settle()
	}
	round()
	if v := s.servingVersion(); v != "" {
		t.Fatalf("a site nobody asked for was fetched: %s", v)
	}
	wantHome(t, s, "home v1")
	for _, v := range []string{"v2", "v3", "v1"} {
		promote(v)
		round()
		if got := s.servingVersion(); got != v {
			t.Fatalf("serving %s after %s was promoted", got, v)
		}
	}
	s.mu.Lock()
	before := s.checkedAt
	s.mu.Unlock()
	round()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.checkedAt.Equal(before) {
		t.Error("the channel was read again though nothing moved")
	}
}

// The follower's loop notices a move by itself.
func TestStaticFollowerRuns(t *testing.T) {
	e, _, _, promote := staticEdge(t, "none")
	s := siteOf(t, e)
	wantHome(t, s, "home v1")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); e.followStaticMoves(ctx, time.Millisecond, 0) }()
	t.Cleanup(func() { cancel(); <-done; s.settle() })
	promote("v2")
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for deadline := time.After(10 * time.Second); s.servingVersion() != "v2"; {
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatalf("still serving %s 10s after v2 was promoted", s.servingVersion())
		}
	}
}

// A reload in the middle of a download keeps the handler: the release already
// here goes on being served and the download is not started again.
func TestStaticReloadKeepsTheDownload(t *testing.T) {
	e, reg, store, promote := staticEdge(t, "v2")
	s := siteOf(t, e)
	s.patience = 10 * time.Millisecond
	wantHome(t, s, "home v1")
	promote("v2")
	s.recheckNow()
	wantHome(t, s, "home v1")
	if err := reg.Upsert(registry.Route{Host: "www.example.com", Kind: "static", App: "site", Channel: "stable", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if again := siteOf(t, e); again != s {
		t.Fatal("the reload built another handler for the channel")
	}
	if code, body := getWithin(s, time.Second); code != http.StatusOK || body != "home v1" {
		t.Fatalf("after the reload: %d %q, want home v1 at once", code, body)
	}
	close(store.gate)
	s.settle()
	wantHome(t, s, "home v2")
	if n := store.opens.Load(); n != 1 {
		t.Errorf("the artifact was downloaded %d times, want once", n)
	}
}

// A reload during a download may be about something newer than the release
// coming down, so the next request checks again (Astra R1 P2-1).
func TestStaticReloadDuringADownloadChecksAgain(t *testing.T) {
	h, store, promote := slowSite(t, "v2")
	h.patience = 10 * time.Millisecond
	wantHome(t, h, "home v1")
	promote("v2")
	h.recheckNow()
	wantHome(t, h, "home v1")
	recv(t, store.started, "the download never started")
	promote("v3")
	h.recheckNow()
	close(store.gate)
	h.settle()
	h.patience = 10 * time.Second
	wantHome(t, h, "home v3")
}

// A release that will not stage does not hold up the one promoted to replace
// it (Astra R1 P2-3).
func TestStaticGoodPromoteDuringBackoff(t *testing.T) {
	e, _, store, promote := staticEdge(t, "none")
	s := siteOf(t, e)
	wantHome(t, s, "home v1")
	round := func() {
		e.followStaticOnce(context.Background(), 0)
		s.settle()
	}
	inner := store.Store
	store.Store = &failingSiteStore{Store: inner, err: errors.New("v2 will not stage")}
	promote("v2")
	round()
	s.mu.Lock()
	s.retry = staticRecheck // as after a run of failures
	s.mu.Unlock()
	round()
	s.mu.Lock()
	if s.retry != staticRecheck || s.version != "v1" {
		t.Errorf("serving %s, next try in %s: the same failure was tried again before its wait was up", s.version, s.retry)
	}
	s.mu.Unlock()
	store.Store = inner
	promote("v3")
	round()
	if v := s.servingVersion(); v != "v3" {
		t.Fatalf("serving %s after v3 was promoted, want v3 at once", v)
	}
}

// A site that has never served reads its bucket at most once per
// staticRetryFirst, however many ask for it, and starts serving within that
// of its first promote (Astra R1 P2-5).
func TestStaticUnservedSiteBacksOff(t *testing.T) {
	h, _, _ := slowSite(t, "none")
	broken := &failingSiteStore{Store: h.store, err: errors.New("no bucket today")}
	h.store = broken
	for i := 0; i < 20; i++ {
		if code, _ := getWithin(h, 10*time.Second); code != http.StatusBadGateway {
			t.Fatalf("request %d = %d, want 502", i, code)
		}
	}
	if n := broken.gets.Load(); n != 1 {
		t.Errorf("20 requests read the bucket %d times, want once", n)
	}
	broken.err = nil
	h.mu.Lock()
	h.checkedAt = h.checkedAt.Add(-staticRetryFirst)
	h.mu.Unlock()
	wantHome(t, h, "home v1")
}
