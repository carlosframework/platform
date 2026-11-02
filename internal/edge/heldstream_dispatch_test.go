package edge

// The held-stream dispatch in Edge.ServeHTTP (spec 2026-10-28 edge-held
// streams §3.1, §3.4, §3.8): classification after the lookup, the hold
// branch after the password gate, the shared cache and asset catch skipping
// marked requests, and Reload closing streams for hosts it no longer holds.
// Every request goes through Edge.ServeHTTP on a real listener.

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/registry"
)

// dispatchUpstream answers every request with serve, counting hits and
// recording the raw query each one carried.
type dispatchUpstream struct {
	srv     *httptest.Server
	hits    atomic.Int64
	mu      sync.Mutex
	queries []string
}

func newDispatchUpstream(t *testing.T, serve func(w http.ResponseWriter, r *http.Request)) *dispatchUpstream {
	t.Helper()
	u := &dispatchUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.hits.Add(1)
		u.mu.Lock()
		u.queries = append(u.queries, r.URL.RawQuery)
		u.mu.Unlock()
		serve(w, r)
	}))
	t.Cleanup(u.srv.Close)
	return u
}

func (u *dispatchUpstream) addr() string { return u.srv.Listener.Addr().String() }

func (u *dispatchUpstream) lastQuery() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.queries) == 0 {
		return ""
	}
	return u.queries[len(u.queries)-1]
}

func okUpstream(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") }

// heldRoute is shop.example.com as a hibernating instance on addr.
func heldRoute(addr string) registry.Route {
	return registry.Route{Host: heldTestHost, Kind: "instance", Addr: addr, Status: "ready", App: "web", Hibernate: true}
}

// newDispatchEdge serves rt from an edge with act, the short held config and
// a front server that turns rlPeerHeader into the peer address.
func newDispatchEdge(t *testing.T, act Activator, cfg HeldConfig, rt registry.Route) (*Edge, *registry.Registry, *httptest.Server) {
	t.Helper()
	reg := openReg(t)
	if err := reg.Upsert(rt); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	e, err := New(reg, act)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	e.SetHeldConfig(cfg)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p := r.Header.Get(rlPeerHeader); p != "" {
			r.Header.Del(rlPeerHeader)
			r.RemoteAddr = net.JoinHostPort(p, "40000")
		}
		e.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	return e, reg, front
}

// dispatchDo sends one request to host through front and returns the
// response with its body unread (closed at cleanup).
func dispatchDo(t *testing.T, front *httptest.Server, method, host, target string, hdr map[string]string, body io.Reader) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, front.URL+target, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	req.Header.Set("Accept-Encoding", "identity")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	c := &http.Client{
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

var sseAccept = map[string]string{"Accept": "text/event-stream"}

// A marked request that is not a held-stream request is answered 400 at the
// classification point and never reaches the activator (§3.1).
func TestMarkedRequestNeverReachesActivator(t *testing.T) {
	up := newDispatchUpstream(t, okUpstream)
	act := &scriptActivator{}
	act.asleep.Store(true)
	_, _, front := newDispatchEdge(t, act, heldTestConfig(), heldRoute(up.addr()))
	cases := []struct {
		name, method string
		hdr          map[string]string
	}{
		{"POST", http.MethodPost, sseAccept},
		{"PUT", http.MethodPut, sseAccept},
		{"GET without SSE Accept", http.MethodGet, map[string]string{"Accept": "text/html"}},
		{"upgrade", http.MethodGet, map[string]string{"Accept": "text/event-stream", "Connection": "Upgrade", "Upgrade": "websocket"}},
	}
	for _, c := range cases {
		resp := dispatchDo(t, front, c.method, heldTestHost, "/live?carlos_hold=1", c.hdr, nil)
		if resp.StatusCode != http.StatusBadRequest {
			b, _ := io.ReadAll(resp.Body)
			t.Errorf("%s: status %d %q, want 400", c.name, resp.StatusCode, b)
		}
	}
	if n := act.served.Load(); n != 0 {
		t.Fatalf("activator ServeHTTP called %d times, want 0", n)
	}
	if n := up.hits.Load(); n != 0 {
		t.Fatalf("upstream hits = %d, want 0", n)
	}
}

// A marked login POST is answered 400 before the login handling can answer
// it with a redirect (§3.8, r2 P2-1).
func TestMarkedLoginPostIs400(t *testing.T) {
	act := &scriptActivator{}
	act.asleep.Store(true)
	e, srv, _, _ := gatedEdge(t, act, true)
	e.SetHeldConfig(heldTestConfig())
	form := url.Values{"password": {"correct horse"}, "next": {"/docs"}}
	resp := dispatchDo(t, srv, http.MethodPost, "gated.example.com", gate.LoginPath+"?carlos_hold=1",
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, strings.NewReader(form.Encode()))
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status %d (Location %q), want 400", resp.StatusCode, resp.Header.Get("Location"))
	}
	if gateCookie(resp) != "" {
		t.Fatal("a marked login POST was given a gate cookie")
	}
	if n := act.served.Load(); n != 0 {
		t.Fatalf("activator ServeHTTP called %d times, want 0", n)
	}
}

// A held-stream request to a sleeping instance is answered by the edge's
// hold branch: a 200 event stream with heartbeats, no activator call.
func TestHeldStreamRequestDispatchesToHold(t *testing.T) {
	up := newDispatchUpstream(t, okUpstream)
	act := &scriptActivator{}
	act.asleep.Store(true)
	_, _, front := newDispatchEdge(t, act, heldTestConfig(), heldRoute(up.addr()))
	resp := dispatchDo(t, front, http.MethodGet, heldTestHost, "/live?carlos_hold=1", sseAccept, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("status %d Content-Type %q, want 200 text/event-stream", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	got, _ := readFor(resp.Body, 300*time.Millisecond)
	if !strings.Contains(got, ": ping\n") {
		t.Fatalf("body %q, want heartbeats", got)
	}
	if n := act.served.Load(); n != 0 {
		t.Fatalf("activator ServeHTTP called %d times, want 0", n)
	}
	if n := up.hits.Load(); n != 0 {
		t.Fatalf("upstream hits = %d, want 0 while asleep", n)
	}
}

// The hold branch gives its rate-limit slot back when the held response's
// headers are written, not when the stream ends (plan review r1 P1-2).
func TestHeldStreamFreesRateSlotAtHeaders(t *testing.T) {
	t.Setenv("CARLOS_RATE_LIMIT", "enforce")
	up := newDispatchUpstream(t, okUpstream)
	act := &scriptActivator{}
	act.asleep.Store(true)
	rt := heldRoute(up.addr())
	rt.RateLimit = `{"busy_at":1,"client_share":1}`
	cfg := heldTestConfig()
	cfg.MaxHold = 30 * time.Second
	e, _, front := newDispatchEdge(t, act, cfg, rt)
	const peer = "203.0.113.7"

	held := dispatchDo(t, front, http.MethodGet, heldTestHost, "/live?carlos_hold=1",
		map[string]string{"Accept": "text/event-stream", rlPeerHeader: peer}, nil)
	if held.StatusCode != http.StatusOK || held.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("held stream: status %d Content-Type %q", held.StatusCode, held.Header.Get("Content-Type"))
	}
	if n := e.rateLimiter.InFlight(heldTestHost); n != 0 {
		t.Fatalf("InFlight = %d with a held stream open, want 0", n)
	}
	resp := dispatchDo(t, front, http.MethodGet, heldTestHost, "/page", map[string]string{rlPeerHeader: peer}, nil)
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("ordinary request beside a held stream: status %d %q, want 200", resp.StatusCode, b)
	}
}

// On a route that is not hibernating the marker is stripped and the request
// proxied as an ordinary one (§3.1).
func TestMarkerStrippedOnAlwaysOnRoute(t *testing.T) {
	up := newDispatchUpstream(t, okUpstream)
	rt := heldRoute(up.addr())
	rt.Hibernate = false
	act := &scriptActivator{}
	_, _, front := newDispatchEdge(t, act, heldTestConfig(), rt)
	resp := dispatchDo(t, front, http.MethodGet, heldTestHost, "/live?a=1&carlos_hold=1&b=%20x", sseAccept, nil)
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(b) != "ok" {
		t.Fatalf("status %d %q, want 200 ok", resp.StatusCode, b)
	}
	if q := up.lastQuery(); q != "a=1&b=%20x" {
		t.Fatalf("upstream query %q, want %q", q, "a=1&b=%20x")
	}
	if n := act.served.Load(); n != 0 {
		t.Fatalf("activator ServeHTTP called %d times on an always-on route", n)
	}
}

// The shared cache neither answers nor stores a marked request, even once
// the marker is stripped from its query (§3.8, r2 P2-7).
func TestMarkedRequestSkipsSharedCacheAfterStrip(t *testing.T) {
	up := newDispatchUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "public, max-age=60")
		io.WriteString(w, "data: x\n\n")
	})
	rt := heldRoute(up.addr())
	rt.Hibernate = false
	e, _, front := newDispatchEdge(t, &scriptActivator{}, heldTestConfig(), rt)
	e.EnableCache(NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))

	// Control: the same answer to an unmarked request is stored.
	for range 2 {
		resp := dispatchDo(t, front, http.MethodGet, heldTestHost, "/live", sseAccept, nil)
		io.ReadAll(resp.Body)
	}
	if n := up.hits.Load(); n != 1 {
		t.Fatalf("control: upstream hits = %d, want 1 (the answer is cacheable)", n)
	}
	for range 2 {
		resp := dispatchDo(t, front, http.MethodGet, heldTestHost, "/live?carlos_hold=1", sseAccept, nil)
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK || string(b) != "data: x\n\n" {
			t.Fatalf("marked request: status %d %q", resp.StatusCode, b)
		}
	}
	if n := up.hits.Load(); n != 3 {
		t.Fatalf("upstream hits = %d, want 3: both marked requests must reach the upstream", n)
	}
}

// A reload that leaves the host not hibernating here closes its held
// streams (§3.4).
func TestReloadClosesHeldStreamsForUnmanagedHost(t *testing.T) {
	up := newDispatchUpstream(t, okUpstream)
	act := &scriptActivator{}
	act.asleep.Store(true)
	cfg := heldTestConfig()
	cfg.MaxHold = 30 * time.Second
	rt := heldRoute(up.addr())
	e, reg, front := newDispatchEdge(t, act, cfg, rt)
	resp := dispatchDo(t, front, http.MethodGet, heldTestHost, "/live?carlos_hold=1", sseAccept, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("held stream: status %d Content-Type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if got, err := readFor(resp.Body, 200*time.Millisecond); err != nil || !strings.Contains(got, ": ping") {
		t.Fatalf("before reload: %q, %v; want an open stream with heartbeats", got, err)
	}
	rt.Hibernate = false
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if _, err := readFor(resp.Body, 3*time.Second); err == nil {
		t.Fatal("held stream still open 3s after a reload made the host always-on")
	}
}

// ---- fix round 1 (T6 review) --------------------------------------------

// A marked login POST on an always-on front whose `next` resolves to a
// gated hibernating prefix target is classified again on that target and
// answered 400, not given the gate's redirect (finding 1).
func TestMarkedLoginPostToHibernatingPrefixIs400(t *testing.T) {
	front, frontSeen := hostEchoBackend(t, "the front app")
	target := newDispatchUpstream(t, okUpstream)
	h, err := gate.Hash("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "front.example.com", Kind: "service",
		Addr: front.Listener.Addr().String(), Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "gated.example.com", Kind: "instance",
		Addr: target.addr(), Status: "ready", Hibernate: true, Gate: h}); err != nil {
		t.Fatal(err)
	}
	upsertPath(t, reg, "front.example.com", "paulca", "gated.example.com")
	act := &scriptActivator{}
	act.asleep.Store(true)
	e, err := New(reg, act)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	e.SetHeldConfig(heldTestConfig())
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)

	login := func(target string) *http.Response {
		form := url.Values{"password": {"correct horse"}, "next": {"/paulca/live"}}
		return dispatchDo(t, srv, http.MethodPost, "front.example.com", target,
			map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, strings.NewReader(form.Encode()))
	}
	// Control: unmarked, the target's gate answers 303.
	if resp := login(gate.LoginPath); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("control: unmarked login POST = %d, want 303", resp.StatusCode)
	}
	resp := login(gate.LoginPath + "?carlos_hold=1")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("marked login POST to a hibernating prefix = %d (Location %q), want 400", resp.StatusCode, resp.Header.Get("Location"))
	}
	if gateCookie(resp) != "" {
		t.Fatal("a marked login POST was given a gate cookie")
	}
	if *frontSeen != "" || target.hits.Load() != 0 || act.served.Load() != 0 {
		t.Fatalf("reached: front %q, target %d, activator %d", *frontSeen, target.hits.Load(), act.served.Load())
	}
}

// A marked request that fails the door's scope gets the plain unknown-host
// 404, never the fallback redirect (finding 2).
func TestMarkedDoorScopeRefusalDoesNotRedirect(t *testing.T) {
	up := newDispatchUpstream(t, okUpstream)
	act := &scriptActivator{}
	act.asleep.Store(true)
	rt := heldRoute(up.addr())
	rt.Account, rt.App = "abc", "web"
	e, _, _ := newDispatchEdge(t, act, heldTestConfig(), rt)
	e.fallbackURL = "https://fallback.example.org/"
	serve := func(target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://"+heldTestHost+target, nil)
		req.Header.Set("Accept", "text/event-stream")
		req = req.WithContext(context.WithValue(req.Context(), doorCallerKey{}, doorCaller{Account: "other", App: "app"}))
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec
	}
	if rec := serve("/live"); rec.Code != http.StatusFound {
		t.Fatalf("control: unmarked out-of-scope door call = %d, want the fallback 302", rec.Code)
	}
	rec := serve("/live?carlos_hold=1")
	if rec.Code != http.StatusNotFound || rec.Header().Get("Location") != "" {
		t.Fatalf("marked out-of-scope door call = %d Location %q, want 404 and no redirect", rec.Code, rec.Header().Get("Location"))
	}
	if act.served.Load() != 0 || up.hits.Load() != 0 {
		t.Fatalf("activator %d, upstream %d, want 0", act.served.Load(), up.hits.Load())
	}
}

// A held stream that registers after a reload stopped this edge holding its
// host is closed before any leg is admitted (finding 3). The request is
// paused just before registration while the reload completes.
func TestHeldStreamRegisteredAfterReloadIsClosed(t *testing.T) {
	up := newDispatchUpstream(t, okUpstream)
	act := &scriptActivator{} // awake: an unchecked stream would admit a leg
	cfg := heldTestConfig()
	cfg.MaxHold = 30 * time.Second
	rt := heldRoute(up.addr())
	e, reg, front := newDispatchEdge(t, act, cfg, rt)
	reached, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	e.held.beforeRegister = func() {
		once.Do(func() {
			close(reached)
			<-resume
		})
	}
	ends := make(chan heldCloseReason, 4)
	e.held.onFinish = func(_ string, r heldCloseReason) { ends <- r }

	type result struct {
		resp *http.Response
		body string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodGet, front.URL+"/live?carlos_hold=1", nil)
		req.Host = heldTestHost
		req.Header.Set("Accept", "text/event-stream")
		resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		if err != nil {
			done <- result{err: err}
			return
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		done <- result{resp: resp, body: string(b), err: err}
	}()
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		close(resume)
		t.Fatal("the request never reached registration")
	}
	rt.Hibernate = false
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	close(resume)
	select {
	case res := <-done:
		if res.err != nil {
			t.Fatalf("held request: %v", res.err)
		}
		if res.resp.StatusCode != http.StatusOK || res.resp.Header.Get("Content-Type") != "text/event-stream" || res.body != "" {
			t.Fatalf("got %d %q %q, want an empty event stream", res.resp.StatusCode, res.resp.Header.Get("Content-Type"), res.body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the stream registered after the reload is still open")
	}
	if r := <-ends; r != heldCloseUnmanaged {
		t.Fatalf("close reason %v, want unmanaged", r)
	}
	if n := act.admits.Load(); n != 0 {
		t.Fatalf("%d legs admitted for a host this edge no longer holds", n)
	}
	if n := up.hits.Load(); n != 0 {
		t.Fatalf("upstream hits = %d, want 0", n)
	}
}

// haHoldActivator is a sleeping instance that is born HA: ForwardTarget
// counts the decisions that would read the lock; ForwardTargetFromMemory
// answers mem/memOK.
type haHoldActivator struct {
	*scriptActivator
	reads atomic.Int64
	mem   ForwardDecision
	memOK bool
}

var _ HAForwarderFromMemory = (*haHoldActivator)(nil)

func (a *haHoldActivator) ForwardTarget(context.Context, registry.Route, func() boxchoice.WakeSnapshot) ForwardDecision {
	a.reads.Add(1)
	return ForwardDecision{}
}
func (a *haHoldActivator) NoteForward(string, ForwardResult) {}
func (a *haHoldActivator) ForwardTargetFromMemory(registry.Route, func() boxchoice.WakeSnapshot) (ForwardDecision, bool) {
	return a.mem, a.memOK
}

// A marked request to a hibernating HA route is routed from memory only: on
// a holder-cache miss a held-stream request gets the retry answer, and
// nothing calls the lock-reading ForwardTarget (finding 4).
func TestMarkedHARequestNeverReadsTheLock(t *testing.T) {
	up := newDispatchUpstream(t, okUpstream)
	act := &haHoldActivator{scriptActivator: &scriptActivator{}}
	act.asleep.Store(true)
	rt := heldRoute(up.addr())
	rt.HA = true
	_, _, front := newDispatchEdge(t, act, heldTestConfig(), rt)

	// Holder-cache miss: one retry event.
	resp := dispatchDo(t, front, http.MethodGet, heldTestHost, "/live?carlos_hold=1", sseAccept, nil)
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" ||
		resp.Header.Get("Cache-Control") != "no-store" || string(b) != "retry: 30000\n\n" {
		t.Fatalf("miss: %d %q %q %q, want the retry answer", resp.StatusCode, resp.Header.Get("Content-Type"), resp.Header.Get("Cache-Control"), b)
	}
	// A marked request that is not a held-stream request: 400 here.
	if resp := dispatchDo(t, front, http.MethodPost, heldTestHost, "/live?carlos_hold=1", sseAccept, nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("marked POST = %d, want 400", resp.StatusCode)
	}
	// A hit that says "serve here": held on this edge.
	act.memOK = true
	resp = dispatchDo(t, front, http.MethodGet, heldTestHost, "/live?carlos_hold=1", sseAccept, nil)
	if got, _ := readFor(resp.Body, 300*time.Millisecond); resp.StatusCode != http.StatusOK || !strings.Contains(got, ": ping\n") {
		t.Fatalf("hit, serve here: %d %q, want a held stream", resp.StatusCode, got)
	}
	if n := act.reads.Load(); n != 0 {
		t.Fatalf("ForwardTarget (the lock-reading decision) called %d times for marked requests, want 0", n)
	}
	if n := act.served.Load(); n != 0 {
		t.Fatalf("activator ServeHTTP called %d times, want 0", n)
	}
	// Control: an unmarked request still takes the full decision.
	dispatchDo(t, front, http.MethodGet, heldTestHost, "/page", nil, nil)
	if n := act.reads.Load(); n != 1 {
		t.Fatalf("control: ForwardTarget called %d times for an unmarked request, want 1", n)
	}
}

// ---- asset catch witnesses (finding 5) ----------------------------------

// The local catch neither answers a marked request from its store nor
// fills for one; the app answers it.
func TestMarkedRequestBypassesLocalAssetCatch(t *testing.T) {
	s := newLAScene(t, assetOK(laBody))
	wantCache(t, s.get(t, "/assets/app.js"), "miss")
	rec := s.get(t, "/assets/app.js?carlos_hold=1")
	if got := rec.Header().Get("Carlos-Cache"); got != "" || rec.Code != 200 || rec.Body.String() != laBody {
		t.Fatalf("marked request on a stored asset: Carlos-Cache %q, %d %q; want the app's answer", got, rec.Code, rec.Body.String())
	}
	if n := s.b.n.Load(); n != 2 {
		t.Fatalf("the backend saw %d requests, want 2", n)
	}
	rec = s.get(t, "/assets/other.js?carlos_hold=1")
	if got := rec.Header().Get("Carlos-Cache"); got != "" {
		t.Fatalf("marked request on an unstored asset: Carlos-Cache %q", got)
	}
	for _, q := range []string{"", "carlos_hold=1"} {
		if _, ok := s.store.Get(s.key("/assets/other.js", q)); ok {
			t.Fatalf("the catch stored a marked request (query %q)", q)
		}
	}
}

// The far catch neither answers nor fills a marked request: it is
// backhauled to the home as an ordinary request, marker and all.
func TestMarkedRequestBypassesFarAssetCatch(t *testing.T) {
	s := newFarScene(t, assetOK(laBody))
	rec := s.get(t, "/assets/app.js?carlos_hold=1")
	if got := rec.Header().Get("Carlos-Cache"); got != "" || rec.Code != 200 || rec.Body.String() != laBody {
		t.Fatalf("marked far request: Carlos-Cache %q, %d %q; want the home's answer", got, rec.Code, rec.Body.String())
	}
	seen := s.rec.get()
	if seen.n != 1 || seen.fill != "" {
		t.Fatalf("the home saw %d request(s), fill assertion %q; want one ordinary hop", seen.n, seen.fill)
	}
	if st := s.store.Stats(); st.Entries != 0 {
		t.Fatalf("the far edge stored %+v for a marked request", st)
	}
}

// The home side of a far fill does not fill or acknowledge a marked
// request, even with a valid assertion on a verified hop.
func TestMarkedRequestBypassesHopAssetFill(t *testing.T) {
	s := newLAScene(t, assetOK(laBody))
	key := s.armMesh(t)
	// Control: the same fill unmarked is acknowledged.
	if resp := s.hop(t, key, laHost, "/assets/app.js", laClaims("/assets/app.js")); resp.Header().Get(assetAckHeader) == "" {
		t.Fatalf("control: an unmarked fill was not acknowledged: %v", resp.Header())
	}
	for _, claimed := range []string{"/assets/b.js", "/assets/b.js?carlos_hold=1"} {
		resp := s.hop(t, key, laHost, "/assets/b.js?carlos_hold=1", laClaims(claimed))
		if resp.Header().Get(assetAckHeader) != "" || resp.Header().Get(assetExpiresHeader) != "" {
			t.Fatalf("a marked fill (claimed %q) was acknowledged: %v", claimed, resp.Header())
		}
		if got := resp.Header().Get("Carlos-Cache"); got != "" {
			t.Fatalf("a marked fill (claimed %q) was answered by the catch: Carlos-Cache %q", claimed, got)
		}
	}
	for _, q := range []string{"", "carlos_hold=1"} {
		if _, ok := s.store.Get(s.key("/assets/b.js", q)); ok {
			t.Fatalf("the home stored a marked fill (query %q)", q)
		}
	}
}
