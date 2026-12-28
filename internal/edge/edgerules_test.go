package edge

// App-reserved request headers and private paths (#1689, spec
// 2026-12-04-edge-reserved-rules §3-§4): the edge's one check, right after
// planDisabledAdmit, against the final upstream's rules, and the 503 for an
// armed edge's route whose app has no row yet.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const (
	rulesAcct  = "bae"
	rulesHost  = "shop.example.com"
	rulesTito  = `{"schema":1,"headers":["X-Tito-Auth-*","X-Tito-Partner-Brand"],"paths":["/__internal"]}`
	rulesEmpty = `{"schema":1,"headers":[],"paths":[]}`
)

// rulesSeen is what a rules backend recorded: every request it was handed,
// with its headers, its trailers once the body was read, and its path.
type rulesSeen struct {
	mu      sync.Mutex
	hits    int
	header  http.Header
	trailer http.Header
	path    string
}

func (s *rulesSeen) get() (int, http.Header, http.Header, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits, s.header.Clone(), s.trailer.Clone(), s.path
}

// rulesBackend is a unix-socket app that records each request and answers
// "ok <path>", or 101 to an upgrade.
func rulesBackend(t *testing.T) (string, *rulesSeen) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "r.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		if errors.Is(err, syscall.EPERM) || strings.Contains(err.Error(), "operation not permitted") {
			t.Skipf("unix-socket listeners not permitted in this environment: %v", err)
		}
		t.Fatalf("listen unix: %v", err)
	}
	seen := &rulesSeen{}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		seen.mu.Lock()
		seen.hits++
		seen.header, seen.trailer, seen.path = r.Header.Clone(), r.Trailer.Clone(), r.URL.Path
		seen.mu.Unlock()
		if isUpgradeRequest(r) {
			c, buf, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("hijack: %v", err)
				return
			}
			defer c.Close()
			buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
			buf.Flush()
			return
		}
		io.WriteString(w, "ok "+r.URL.Path)
	})}}
	srv.Start()
	t.Cleanup(srv.Close)
	return sock, seen
}

// rulesRoute is a ready service route for rulesAcct/app over sock.
func rulesRoute(host, app, sock string) registry.Route {
	return registry.Route{Host: host, Kind: "service", Socket: sock, Status: "ready", Account: rulesAcct, App: app}
}

func setRules(t *testing.T, reg *registry.Registry, app, body string) {
	t.Helper()
	if err := reg.SetEdgeRules(context.Background(), registry.EdgeRulesRow{Account: rulesAcct, App: app, Rules: []byte(body)}); err != nil {
		t.Fatalf("set edge rules %s: %v", app, err)
	}
}

// rulesEdge is New over reg with act, served by an httptest server.
func rulesEdge(t *testing.T, reg *registry.Registry, act Activator) (*Edge, *httptest.Server) {
	t.Helper()
	e, err := New(reg, act)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(e.probers.Stop)
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	return e, srv
}

// rulesDo sends method target to host on the edge with hdr, and returns the
// response with its body read.
func rulesDo(t *testing.T, srvURL, method, host, target string, hdr http.Header) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, srvURL+target, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	for k, vv := range hdr {
		req.Header[k] = vv
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s%s: %v", method, host, target, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func wantPrivate404(t *testing.T, resp *http.Response, body, what string) {
	t.Helper()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("%s: status %d %q, want 404", what, resp.StatusCode, body)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("%s: Cache-Control %q, want no-store", what, cc)
	}
	if resp.Request.Method != http.MethodHead && !strings.Contains(body, "404 page not found") {
		t.Fatalf("%s: body %q, want the plain 404", what, body)
	}
}

// foldedHas reports whether h has a key that folds (case, _ as -) to name.
func foldedHas(h http.Header, name string) bool {
	for k := range h {
		if strings.EqualFold(strings.ReplaceAll(k, "_", "-"), name) {
			return true
		}
	}
	return false
}

func titoHeaders() http.Header {
	return http.Header{
		"X-Tito-Auth-User":     {"u_123"},
		"x_tito_auth_user":     {"u_456"},
		"X-Tito-Partner-Brand": {"acme"},
		"X-Tito-Pay-Now":       {"yes"},
	}
}

func TestEdgeRulesStripHeaders(t *testing.T) {
	sock, seen := rulesBackend(t)
	reg := openReg(t)
	if err := reg.Upsert(rulesRoute(rulesHost, "site", sock)); err != nil {
		t.Fatal(err)
	}
	setRules(t, reg, "site", rulesTito)
	e, srv := rulesEdge(t, reg, nil)
	e.EnableEdgeRules(nil)

	resp, body := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/", titoHeaders())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d %q, want 200", resp.StatusCode, body)
	}
	_, hdr, _, _ := seen.get()
	for _, name := range []string{"X-Tito-Auth-User", "X-Tito-Partner-Brand"} {
		if foldedHas(hdr, name) {
			t.Errorf("backend saw %s (or an underscore spelling): %v", name, hdr)
		}
	}
	if hdr.Get("X-Tito-Pay-Now") != "yes" {
		t.Errorf("backend lost X-Tito-Pay-Now: %v", hdr)
	}
}

// rulesTrailerRaw is a chunked POST to rulesHost with a reserved trailer
// and an unrelated one, in the shape of frontTrailerRequest.
const rulesTrailerRaw = "POST / HTTP/1.1\r\nHost: " + rulesHost + "\r\nTransfer-Encoding: chunked\r\nTrailer: X-Tito-Auth-User, x_tito_auth_user, X-Other\r\n\r\n" +
	"4\r\nbody\r\n0\r\nx-TiTo-AuTh-UsEr: forged\r\nx_tito_auth_user: forged\r\nX-Other: preserved\r\n\r\n"

func TestEdgeRulesStripTrailers(t *testing.T) {
	sock, seen := rulesBackend(t)
	reg := openReg(t)
	if err := reg.Upsert(rulesRoute(rulesHost, "site", sock)); err != nil {
		t.Fatal(err)
	}
	setRules(t, reg, "site", rulesTito)
	e, srv := rulesEdge(t, reg, nil)
	e.EnableEdgeRules(nil)

	// Through the edge end to end: the backend's trailer map lacks it.
	c, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := io.WriteString(c, rulesTrailerRaw); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200", resp.StatusCode)
	}
	hits, _, tr, _ := seen.get()
	if hits != 1 {
		t.Fatalf("backend hits %d, want 1", hits)
	}
	if foldedHas(tr, "X-Tito-Auth-User") {
		t.Errorf("backend trailers %v carry X-Tito-Auth-User", tr)
	}

	// At the check itself: the declared trailer is gone at once, and the
	// value that only arrives at EOF is gone once the body is read.
	r, err := http.ReadRequest(bufio.NewReader(strings.NewReader(rulesTrailerRaw)))
	if err != nil {
		t.Fatal(err)
	}
	up, ok := e.current()[rulesHost]
	if !ok {
		t.Fatal("no upstream for " + rulesHost)
	}
	if !e.edgeRulesAdmit(httptest.NewRecorder(), r, up) {
		t.Fatal("edgeRulesAdmit refused a plain POST")
	}
	if foldedHas(r.Trailer, "X-Tito-Auth-User") {
		t.Errorf("declared trailers %v still carry X-Tito-Auth-User", r.Trailer)
	}
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		t.Fatal(err)
	}
	if foldedHas(r.Trailer, "X-Tito-Auth-User") {
		t.Errorf("trailers at EOF %v still carry X-Tito-Auth-User", r.Trailer)
	}
	if r.Trailer.Get("X-Other") != "preserved" {
		t.Errorf("unrelated trailer lost: %v", r.Trailer)
	}
}

func TestEdgeRulesPrivatePathEndToEnd(t *testing.T) {
	sock, seen := rulesBackend(t)
	reg := openReg(t)
	if err := reg.Upsert(rulesRoute(rulesHost, "site", sock)); err != nil {
		t.Fatal(err)
	}
	upsertAlias(t, reg, "www.shop.test", rulesHost)
	setRules(t, reg, "site", rulesTito)
	e, srv := rulesEdge(t, reg, nil)
	e.EnableEdgeRules(nil)

	for _, host := range []string{rulesHost, "www.shop.test"} {
		for _, target := range []string{"/__internal/canonical-host", "/__INTERNAL/x", "/%5f%5finternal/x", "/__internal", "//__internal/x"} {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				resp, body := rulesDo(t, srv.URL, method, host, target, nil)
				wantPrivate404(t, resp, body, method+" "+host+target)
			}
		}
	}
	if hits, _, _, _ := seen.get(); hits != 0 {
		t.Fatalf("backend saw %d private request(s)", hits)
	}
	resp, body := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/__internals", nil)
	if resp.StatusCode != http.StatusOK || body != "ok /__internals" {
		t.Fatalf("/__internals: %d %q, want it served", resp.StatusCode, body)
	}
}

func TestEdgeRulesDoorCaller(t *testing.T) {
	s := newDoorScene(t)
	setRules(t, s.e.reg, "titogo", rulesTito)
	setRules(t, s.e.reg, "other", rulesEmpty)
	s.e.EnableEdgeRules(nil)

	wantServed(t, s.do(t, http.MethodGet, doorOwnHost, "/", s.key,
		map[string]string{"X-Tito-Auth-User": "u_123", "X-Tito-Pay-Now": "yes"}, nil), doorOwnBody, "door caller")
	n, hdr, _ := s.own.seen()
	if foldedHas(hdr, "X-Tito-Auth-User") || hdr.Get("X-Tito-Pay-Now") != "yes" {
		t.Fatalf("door caller's headers at the app: %v", hdr)
	}
	rec := s.do(t, http.MethodGet, doorOwnHost, "/__internal/canonical-host", s.key, nil, nil)
	if rec.Code != http.StatusNotFound || rec.Header().Get("Cache-Control") != "no-store" || !strings.Contains(rec.Body.String(), "404 page not found") {
		t.Fatalf("door private path: %d %v %q, want the plain 404", rec.Code, rec.Header(), rec.Body.String())
	}
	if upstreamCalls(s.own) != n {
		t.Fatal("the private path reached the app through the door")
	}
}

func TestEdgeRulesPathRouteUsesTargetApp(t *testing.T) {
	siteSock, site := rulesBackend(t)
	apiSock, api := rulesBackend(t)
	reg := openReg(t)
	for _, rt := range []registry.Route{rulesRoute(rulesHost, "site", siteSock), rulesRoute("api.target.test", "api", apiSock)} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	upsertPath(t, reg, rulesHost, "api", "api.target.test")
	setRules(t, reg, "site", `{"schema":1,"headers":["X-Site-Secret"],"paths":[]}`)
	setRules(t, reg, "api", `{"schema":1,"headers":["X-Api-Secret"],"paths":["/api/__internal"]}`)
	e, srv := rulesEdge(t, reg, nil)
	e.EnableEdgeRules(nil)

	resp, body := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/api/__internal", nil)
	wantPrivate404(t, resp, body, "/api/__internal")
	if hits, _, _, _ := api.get(); hits != 0 {
		t.Fatalf("api saw %d private request(s)", hits)
	}
	both := http.Header{"X-Site-Secret": {"s"}, "X-Api-Secret": {"a"}}
	if resp, body := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/api/x", both); resp.StatusCode != http.StatusOK {
		t.Fatalf("/api/x: %d %q", resp.StatusCode, body)
	}
	hits, hdr, _, _ := api.get()
	if hits != 1 || hdr.Get("X-Api-Secret") != "" || hdr.Get("X-Site-Secret") != "s" {
		t.Fatalf("api: hits %d headers %v, want its own rules only", hits, hdr)
	}
	if resp, body := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/__internal", both); resp.StatusCode != http.StatusOK || body != "ok /__internal" {
		t.Fatalf("site /__internal: %d %q, want it served", resp.StatusCode, body)
	}
	hits, hdr, _, _ = site.get()
	if hits != 1 || hdr.Get("X-Site-Secret") != "" || hdr.Get("X-Api-Secret") != "a" {
		t.Fatalf("site: hits %d headers %v, want its own rules only", hits, hdr)
	}
}

func TestEdgeRulesUpgradeRequest(t *testing.T) {
	sock, seen := rulesBackend(t)
	reg := openReg(t)
	if err := reg.Upsert(rulesRoute(rulesHost, "site", sock)); err != nil {
		t.Fatal(err)
	}
	setRules(t, reg, "site", rulesTito)
	e, srv := rulesEdge(t, reg, nil)
	e.EnableEdgeRules(nil)

	upgrade := func(target string, extra http.Header) *http.Response {
		t.Helper()
		hdr := http.Header{"Connection": {"Upgrade"}, "Upgrade": {"websocket"}}
		for k, vv := range extra {
			hdr[k] = vv
		}
		resp, _ := rulesDo(t, srv.URL, http.MethodGet, rulesHost, target, hdr)
		return resp
	}
	resp := upgrade("/__internal", nil)
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("private upgrade: %d %v, want 404 no-store", resp.StatusCode, resp.Header)
	}
	if hits, _, _, _ := seen.get(); hits != 0 {
		t.Fatalf("backend saw %d private upgrade(s)", hits)
	}
	resp = upgrade("/ws", http.Header{"X-Tito-Auth-User": {"u_123"}})
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %d, want 101", resp.StatusCode)
	}
	hits, hdr, _, _ := seen.get()
	if hits != 1 || foldedHas(hdr, "X-Tito-Auth-User") {
		t.Fatalf("upgrade at the app: hits %d headers %v", hits, hdr)
	}
}

func TestEdgeRulesPrivatePathDoesNotWake(t *testing.T) {
	sock, seen := rulesBackend(t)
	reg := openReg(t)
	rt := rulesRoute(rulesHost, "site", sock)
	rt.Kind, rt.Hibernate = "instance", true
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	setRules(t, reg, "site", rulesTito)
	act := &fakeActivator{}
	e, srv := rulesEdge(t, reg, act)
	e.EnableEdgeRules(nil)

	resp, body := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/__internal", nil)
	wantPrivate404(t, resp, body, "hibernating /__internal")
	if act.served != 0 {
		t.Fatalf("activator called %d time(s) for a private path", act.served)
	}
	// The route is the activator's: a plain request wakes it.
	if resp, body := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/x", nil); resp.StatusCode != http.StatusOK || act.served != 1 {
		t.Fatalf("/x: %d %q, activator calls %d; want 200 through the activator", resp.StatusCode, body, act.served)
	}
	if hits, _, _, path := seen.get(); hits != 1 || path != "/x" {
		t.Fatalf("backend hits %d path %q", hits, path)
	}
}

// requestShape is a request's header set, rendered in key order.
func requestShape(h http.Header) string {
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(h)) {
		fmt.Fprintf(&b, "%s=%q\n", k, h[k])
	}
	return b.String()
}

func TestEdgeRulesEmptyRowIsTransparent(t *testing.T) {
	sock, seen := rulesBackend(t)
	reg := openReg(t)
	if err := reg.Upsert(rulesRoute(rulesHost, "site", sock)); err != nil {
		t.Fatal(err)
	}
	e, srv := rulesEdge(t, reg, nil)
	send := func() http.Header {
		t.Helper()
		hdr := titoHeaders()
		hdr.Set("X-Forwarded-For", "192.0.2.1")
		if resp, body := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/__internal", hdr); resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d %q, want 200", resp.StatusCode, body)
		}
		_, h, _, _ := seen.get()
		return h
	}
	unarmed := send()
	setRules(t, reg, "site", rulesEmpty)
	e.EnableEdgeRules(nil)
	armed := send()
	if a, b := requestShape(unarmed), requestShape(armed); a != b {
		t.Fatalf("an empty row changed the request:\nunarmed:\n%s\narmed:\n%s", a, b)
	}
}

func TestEdgeRulesPending(t *testing.T) {
	sock, seen := rulesBackend(t)
	reg := openReg(t)
	if err := reg.Upsert(rulesRoute(rulesHost, "site", sock)); err != nil {
		t.Fatal(err)
	}
	// A second route of the same app: still one call per reload.
	if err := reg.Upsert(rulesRoute("two.example.com", "site", sock)); err != nil {
		t.Fatal(err)
	}
	e, srv := rulesEdge(t, reg, nil)
	missed := make(chan string, 16)
	e.EnableEdgeRules(func(acct, app string) { missed <- acct + "/" + app })

	resp, body := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/", nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("pending: %d %q, want 503", resp.StatusCode, body)
	}
	for k, want := range map[string]string{"Retry-After": "1", "Cache-Control": "no-store", answerHeader: "edge-rules-pending"} {
		if got := resp.Header.Get(k); got != want {
			t.Errorf("pending %s = %q, want %q", k, got, want)
		}
	}
	if hits, _, _, _ := seen.get(); hits != 0 {
		t.Fatalf("backend saw %d pending request(s)", hits)
	}
	select {
	case got := <-missed:
		if got != rulesAcct+"/site" {
			t.Fatalf("missing(%s), want %s/site", got, rulesAcct)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("missing was never called")
	}
	select {
	case got := <-missed:
		t.Fatalf("missing called twice in one reload (second: %s)", got)
	case <-time.After(100 * time.Millisecond):
	}

	// A garbled row is no row.
	if err := reg.SetEdgeRules(context.Background(), registry.EdgeRulesRow{Account: rulesAcct, App: "site", Rules: []byte("{garbled")}); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if resp, _ := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/", nil); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("garbled row: %d, want 503", resp.StatusCode)
	}

	// An unconfirmed empty row is a real row.
	if err := reg.SetEdgeRules(context.Background(), registry.EdgeRulesRow{Account: rulesAcct, App: "site", Rules: []byte(rulesEmpty), Unconfirmed: true}); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if resp, body := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("after the row: %d %q, want 200", resp.StatusCode, body)
	}
}

// An edge armed with a map not yet rebuilt under the arm answers pending
// rather than serving an app unenforced.
func TestEdgeRulesArmedMapNotYetBuiltFailsClosed(t *testing.T) {
	sock, seen := rulesBackend(t)
	reg := openReg(t)
	if err := reg.Upsert(rulesRoute(rulesHost, "site", sock)); err != nil {
		t.Fatal(err)
	}
	setRules(t, reg, "site", rulesTito)
	e, srv := rulesEdge(t, reg, nil)
	e.edgeRules.Store(&edgeRulesArm{})
	if resp, _ := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/__internal", nil); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", resp.StatusCode)
	}
	if hits, _, _, _ := seen.get(); hits != 0 {
		t.Fatalf("backend saw %d request(s)", hits)
	}
}

func TestEdgeRulesRestart(t *testing.T) {
	sock, seen := rulesBackend(t)
	reg := openReg(t)
	if err := reg.Upsert(rulesRoute(rulesHost, "site", sock)); err != nil {
		t.Fatal(err)
	}
	setRules(t, reg, "site", rulesTito)
	e, srv := rulesEdge(t, reg, nil)
	e.EnableEdgeRules(func(acct, app string) { t.Errorf("missing(%s, %s) with the row present", acct, app) })

	resp, body := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/__internal", nil)
	wantPrivate404(t, resp, body, "first request")
	if resp, body := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/", titoHeaders()); resp.StatusCode != http.StatusOK {
		t.Fatalf("first plain request: %d %q", resp.StatusCode, body)
	}
	if hits, hdr, _, _ := seen.get(); hits != 1 || foldedHas(hdr, "X-Tito-Auth-User") {
		t.Fatalf("hits %d headers %v", hits, hdr)
	}
}

func TestEdgeRulesUnarmed(t *testing.T) {
	sock, seen := rulesBackend(t)
	reg := openReg(t)
	if err := reg.Upsert(rulesRoute(rulesHost, "site", sock)); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(rulesRoute("norow.example.com", "norow", sock)); err != nil {
		t.Fatal(err)
	}
	setRules(t, reg, "site", rulesTito)
	e, srv := rulesEdge(t, reg, nil)
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	for host, up := range e.current() {
		if up.rules != nil || up.rulesPending {
			t.Fatalf("unarmed upstream %s carries rules", host)
		}
	}
	if resp, body := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/__internal", titoHeaders()); resp.StatusCode != http.StatusOK || body != "ok /__internal" {
		t.Fatalf("unarmed private path: %d %q", resp.StatusCode, body)
	}
	if _, hdr, _, _ := seen.get(); hdr.Get("X-Tito-Auth-User") != "u_123" {
		t.Fatalf("unarmed edge stripped: %v", hdr)
	}
	if resp, body := rulesDo(t, srv.URL, http.MethodGet, "norow.example.com", "/", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("unarmed route without a row: %d %q", resp.StatusCode, body)
	}
}

// A failed reload when the edge is armed owes a reload that Watch makes on
// its next tick, though the registry has not changed: otherwise the map
// built before the arm keeps answering every app pending.
func TestEdgeRulesFailedArmReloadRecoversThroughWatch(t *testing.T) {
	sock, seen := rulesBackend(t)
	reg := openReg(t)
	if err := reg.Upsert(rulesRoute(rulesHost, "site", sock)); err != nil {
		t.Fatal(err)
	}
	setRules(t, reg, "site", rulesTito)
	e, srv := rulesEdge(t, reg, nil)

	tick := make(chan time.Time)
	e.watchTick = tick
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		e.Watch(stop)
		close(done)
	}()
	t.Cleanup(func() {
		close(stop)
		<-done
	})
	send := func() {
		t.Helper()
		select {
		case tick <- time.Now():
		case <-time.After(5 * time.Second):
			t.Fatal("Watch did not take a tick within 5 s")
		}
	}
	// Watch baselines the fingerprint: the first tick's reload, then a
	// second tick taken once the first is handled.
	send()
	send()

	// Watch may still be on the second tick, and then makes the owed reload
	// at once: it waits until the failed one's answer has been seen (#1996).
	var reads atomic.Int32
	seen503 := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(seen503) })
	t.Cleanup(letGo)
	e.hooks = &reloadHooks{afterRead: func(uint64) error {
		if reads.Add(1) == 1 {
			return errors.New("injected registry read failure")
		}
		<-seen503
		return nil
	}}
	e.EnableEdgeRules(nil)
	if resp, _ := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/", nil); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("after the failed arm reload: %d, want 503", resp.StatusCode)
	}
	letGo()
	// No registry change: the next tick makes the owed reload, and the one
	// after it is taken once that is handled.
	send()
	send()
	if reads.Load() < 2 {
		t.Fatalf("Watch made no reload after the failed one (%d reload(s) read)", reads.Load())
	}
	resp, body := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/__internal", nil)
	wantPrivate404(t, resp, body, "after recovery")
	if resp, body := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/", titoHeaders()); resp.StatusCode != http.StatusOK {
		t.Fatalf("after recovery: %d %q, want 200", resp.StatusCode, body)
	}
	if hits, hdr, _, _ := seen.get(); hits != 1 || foldedHas(hdr, "X-Tito-Auth-User") {
		t.Fatalf("hits %d headers %v", hits, hdr)
	}
	if e.reloadOwed.Load() {
		t.Fatal("a successful reload left a reload owed")
	}
}

// rulesWatch runs e.Watch on a test tick channel until the test ends, and
// returns send, which hands Watch one tick (failing after 5 s). Watch
// baselines the fingerprint on its first tick; a tick sent after another
// is taken only once the earlier one is handled.
func rulesWatch(t *testing.T, e *Edge) (send func()) {
	t.Helper()
	tick := make(chan time.Time)
	e.watchTick = tick
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		e.Watch(stop)
		close(done)
	}()
	t.Cleanup(func() {
		close(stop)
		<-done
	})
	return func() {
		t.Helper()
		select {
		case tick <- time.Now():
		case <-time.After(5 * time.Second):
			t.Fatal("Watch did not take a tick within 5 s")
		}
	}
}

// A rules row written through another registry handle (the host agent's,
// in production) is in force after the watch tick that sees it: the rules
// Reload loads agree with the fingerprint Watch records beside them
// (ListEdgeRules reads a fresh connection, as List does).
func TestEdgeRulesWatchSeesAnotherHandlesWrite(t *testing.T) {
	sock, seen := rulesBackend(t)
	reg := openReg(t)
	if err := reg.Upsert(rulesRoute(rulesHost, "site", sock)); err != nil {
		t.Fatal(err)
	}
	setRules(t, reg, "site", rulesEmpty)
	e, srv := rulesEdge(t, reg, nil)
	e.EnableEdgeRules(nil)
	send := rulesWatch(t, e)
	send()
	send()
	if resp, body := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/__internal", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("before the write: %d %q, want 200", resp.StatusCode, body)
	}

	other, err := registry.Open(reg.Path())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Close() })
	setRules(t, other, "site", rulesTito)
	send()
	send()
	resp, body := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/__internal", nil)
	wantPrivate404(t, resp, body, "after the other handle's write")
	if hits, _, _, _ := seen.get(); hits != 1 {
		t.Fatalf("backend saw %d request(s), want only the one before the write", hits)
	}
}

// Rules follow what serves the route, not its kind: a row labelled status
// that carries an app and a backend proxies to that backend (dispatch puts
// a socket, address or tunnel ahead of the kind), so its app's rules apply
// like any other route's. Every route with an app is checked.
func TestEdgeRulesStatusKindWithBackend(t *testing.T) {
	sock, seen := rulesBackend(t)
	reg := openReg(t)
	rt := rulesRoute(rulesHost, "site", sock)
	rt.Kind = "status"
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	setRules(t, reg, "site", rulesTito)
	e, srv := rulesEdge(t, reg, nil)
	e.EnableEdgeRules(nil)

	resp, body := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/__internal/x", nil)
	wantPrivate404(t, resp, body, "status-kind private path")
	if resp, body := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/", titoHeaders()); resp.StatusCode != http.StatusOK {
		t.Fatalf("status-kind plain request: %d %q, want 200", resp.StatusCode, body)
	}
	if hits, hdr, _, _ := seen.get(); hits != 1 || foldedHas(hdr, "X-Tito-Auth-User") {
		t.Fatalf("hits %d headers %v", hits, hdr)
	}
}

// heldRulesOpen opens a held stream on heldTestHost through front and
// returns it once a heartbeat shows it open.
func heldRulesOpen(t *testing.T, front *httptest.Server) *http.Response {
	t.Helper()
	resp := dispatchDo(t, front, http.MethodGet, heldTestHost, "/live?carlos_hold=1", sseAccept, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("held stream: status %d Content-Type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if got, err := readFor(resp.Body, 200*time.Millisecond); err != nil || !strings.Contains(got, ": ping") {
		t.Fatalf("held stream: %q, %v; want an open stream with heartbeats", got, err)
	}
	return resp
}

func heldRulesWantOpen(t *testing.T, resp *http.Response, when string) {
	t.Helper()
	if got, err := readFor(resp.Body, 200*time.Millisecond); err != nil || !strings.Contains(got, ": ping") {
		t.Fatalf("%s: %q, %v; want the held stream still open", when, got, err)
	}
}

func heldRulesWantClosed(t *testing.T, resp *http.Response, when string) {
	t.Helper()
	if _, err := readFor(resp.Body, 3*time.Second); err == nil {
		t.Fatalf("%s: held stream still open 3s after the reload", when)
	}
}

// A held stream keeps the request it was admitted with, under the rules of
// that moment, and opens each new leg from it. A reload that changes its
// app's rules (another rule set, loaded to pending, or unarmed to armed)
// closes the app's held streams, as a reload that stops hibernating the
// host does, so each browser reconnects through the current rules. A
// reload that leaves the rules as they were leaves the stream open.
func TestEdgeRulesChangeClosesHeldStreams(t *testing.T) {
	up := newDispatchUpstream(t, okUpstream)
	act := &scriptActivator{}
	act.asleep.Store(true)
	cfg := heldTestConfig()
	cfg.MaxHold = 30 * time.Second
	rt := heldRoute(up.addr())
	rt.Account = rulesAcct
	e, reg, front := newDispatchEdge(t, act, cfg, rt)

	// Unarmed to armed.
	setRules(t, reg, rt.App, rulesEmpty)
	resp := heldRulesOpen(t, front)
	e.EnableEdgeRules(nil)
	heldRulesWantClosed(t, resp, "armed")

	// The same rules again: the stream stays.
	resp = heldRulesOpen(t, front)
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	heldRulesWantOpen(t, resp, "unchanged rules")

	// Another rule set.
	setRules(t, reg, rt.App, rulesTito)
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	heldRulesWantClosed(t, resp, "rules changed")

	// Loaded to pending, from empty rules: an app with rules is not held
	// at all (TestEdgeRulesAppWithRulesIsNotHeld).
	setRules(t, reg, rt.App, rulesEmpty)
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	resp = heldRulesOpen(t, front)
	if err := reg.DeleteEdgeRules(context.Background(), rulesAcct, rt.App); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	heldRulesWantClosed(t, resp, "rules now pending")
	if resp := dispatchDo(t, front, http.MethodGet, heldTestHost, "/live?carlos_hold=1", sseAccept, nil); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("pending app: status %d, want 503", resp.StatusCode)
	}
}

// heldRulesScene is a hibernating rulesAcct route on an armed edge whose
// app has empty rules, with an awake activator and an upstream that answers
// each leg with one event and ends it. Each leg the upstream sees arrives
// on legs, and every finished stream's reason on ends.
func heldRulesScene(t *testing.T) (e *Edge, reg *registry.Registry, front *httptest.Server, up *dispatchUpstream, legs <-chan struct{}, ends chan heldCloseReason) {
	t.Helper()
	legC := make(chan struct{}, 1024)
	up = newDispatchUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		select {
		case legC <- struct{}{}:
		default:
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "data: x\n\n")
	})
	act := &scriptActivator{}
	cfg := heldTestConfig()
	cfg.MaxHold = 30 * time.Second
	cfg.ShortLeg = 0 // no leg is short: legs reopen every ReopenSpacing
	rt := heldRoute(up.addr())
	rt.Account = rulesAcct
	e, reg, front = newDispatchEdge(t, act, cfg, rt)
	ends = make(chan heldCloseReason, 16)
	e.held.onFinish = func(_ string, r heldCloseReason) { ends <- r }
	setRules(t, reg, rt.App, rulesEmpty)
	e.EnableEdgeRules(nil)
	return e, reg, front, up, legC, ends
}

// heldRulesBody reads resp's body to its end on a goroutine; the channel
// closes when the stream has ended.
func heldRulesBody(resp *http.Response) <-chan struct{} {
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = io.Copy(io.Discard, resp.Body)
	}()
	return ended
}

// An app with non-empty rules is never held (#1689 R2 C1): a marked
// request to its hibernating route loses the marker and goes the ordinary
// way, to the activator and the proxy. No held stream, no held leg.
func TestEdgeRulesAppWithRulesIsNotHeld(t *testing.T) {
	up := newDispatchUpstream(t, okUpstream)
	act := &scriptActivator{}
	act.asleep.Store(true)
	rt := heldRoute(up.addr())
	rt.Account = rulesAcct
	e, reg, front := newDispatchEdge(t, act, heldTestConfig(), rt)
	setRules(t, reg, rt.App, rulesTito)
	e.EnableEdgeRules(nil)

	resp := dispatchDo(t, front, http.MethodGet, heldTestHost, "/live?carlos_hold=1", sseAccept, nil)
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Fatalf("marked request to an app with rules: %d %q, want the ordinary answer", resp.StatusCode, body)
	}
	if n := act.admits.Load(); n != 0 {
		t.Fatalf("%d held leg(s) admitted for an app with rules", n)
	}
	if n := act.served.Load(); n != 1 {
		t.Fatalf("activator served %d request(s), want 1 (the ordinary path)", n)
	}
	if q := up.lastQuery(); q != "" {
		t.Fatalf("the app saw query %q, want the marker stripped", q)
	}
	if hs := e.held.hosts(); len(hs) != 0 {
		t.Fatalf("held streams for %v", hs)
	}

	// The same app with empty rules is held as before.
	setRules(t, reg, rt.App, rulesEmpty)
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	act.asleep.Store(true)
	heldRulesOpen(t, front)
}

// Rules published between a held request's admission and its stream's
// registration (after the reload's sweep, so the sweep cannot see it): the
// guard at the first leg's open ends the stream, and no leg reaches the
// app (#1689 R2 C1, Astra R2 P1-1).
func TestEdgeRulesPublishedBeforeRegistrationServesNoLeg(t *testing.T) {
	e, reg, front, up, _, ends := heldRulesScene(t)
	reached, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	e.held.beforeRegister = func() {
		once.Do(func() {
			close(reached)
			<-resume
		})
	}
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
	setRules(t, reg, "web", rulesTito)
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
		t.Fatal("the stream registered after the rules changed is still open")
	}
	if r := <-ends; r != heldCloseUnmanaged {
		t.Fatalf("close reason %v, want unmanaged", r)
	}
	if n := up.hits.Load(); n != 0 {
		t.Fatalf("the app saw %d leg(s) of a stream admitted under the old rules", n)
	}
}

// Rules published between two legs end the stream before the next leg
// opens, without the reload's sweep: the reload is held after it publishes
// its map and before it sweeps the held set (#1689 R2 C1).
func TestEdgeRulesPublishedBetweenLegsEndsTheStream(t *testing.T) {
	e, reg, front, up, legs, ends := heldRulesScene(t)
	resp := dispatchDo(t, front, http.MethodGet, heldTestHost, "/live?carlos_hold=1", sseAccept, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("held stream: status %d Content-Type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	ended := heldRulesBody(resp)
	for i := range 3 {
		select {
		case <-legs:
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d leg(s) in 5s, want legs reopening", i)
		}
	}

	published, sweep := make(chan struct{}), make(chan struct{})
	var swept sync.Once
	letSweep := func() { swept.Do(func() { close(sweep) }) }
	e.hooks = &reloadHooks{afterPublish: func(uint64) error {
		close(published)
		<-sweep
		return nil
	}}
	setRules(t, reg, "web", rulesTito)
	reloaded := make(chan error, 1)
	go func() { reloaded <- e.Reload() }()
	t.Cleanup(letSweep)
	<-published
	atPublish := up.hits.Load()
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Fatalf("the stream is still open 3s after its app's rules were published (%d leg(s) since)", up.hits.Load()-atPublish)
	}
	// A leg already open when the map was published may finish; none
	// opens after it.
	if n := up.hits.Load() - atPublish; n > 1 {
		t.Fatalf("%d leg(s) opened after the rules were published, want at most the one in flight", n)
	}
	if r := <-ends; r != heldCloseUnmanaged {
		t.Fatalf("close reason %v, want unmanaged", r)
	}
	letSweep()
	if err := <-reloaded; err != nil {
		t.Fatal(err)
	}
}

// Watch's log names what made it reload: a reload owed by a failed one,
// with the registry unchanged, is not logged as a registry change.
func TestWatchLogsOwedReloadTrigger(t *testing.T) {
	sock, _ := rulesBackend(t)
	reg := openReg(t)
	if err := reg.Upsert(rulesRoute(rulesHost, "site", sock)); err != nil {
		t.Fatal(err)
	}
	setRules(t, reg, "site", rulesTito)
	e, _ := rulesEdge(t, reg, nil)
	buf := captureLog(t)
	send := rulesWatch(t, e)
	send()
	send()
	if !strings.Contains(buf.String(), "edge: registry changed") {
		t.Fatalf("first reload not logged as a registry change: %q", buf.String())
	}

	var reads atomic.Int32
	e.hooks = &reloadHooks{afterRead: func(uint64) error {
		if reads.Add(1) == 1 {
			return errors.New("injected registry read failure")
		}
		return nil
	}}
	e.EnableEdgeRules(nil)
	buf.Reset()
	send()
	send()
	if reads.Load() < 2 {
		t.Fatalf("Watch made no owed reload (%d reload(s) read)", reads.Load())
	}
	got := buf.String()
	if strings.Contains(got, "registry changed") || !strings.Contains(got, "edge: retried a failed reload (registry unchanged), reloaded") {
		t.Fatalf("owed reload logged as %q", got)
	}
}

// farRulesRow sets the far asset owner's (abc/shop) rules row on s's edge
// and reloads it. The key is the one the far catch looks up: the synthetic
// route's account, as edgeRulesFor keys a route's app.
func farRulesRow(t *testing.T, s *farScene, body string) {
	t.Helper()
	acct := release.RouteAccount(registry.Route{Account: "abc"})
	if err := s.e.reg.SetEdgeRules(context.Background(), registry.EdgeRulesRow{Account: acct, App: "shop", Rules: []byte(body)}); err != nil {
		t.Fatal(err)
	}
	if err := s.e.Reload(); err != nil {
		t.Fatal(err)
	}
}

// The far asset catch serves another box's app from this box's store, so
// its first step for an owner is that owner's rules (#1689 R2 C1). Only an
// owner with nothing to enforce is served here: the edge unarmed, or the
// owner's loaded row empty. An owner with rules, or with no row loaded, is
// forwarded to the home as an ordinary hop, before the guard, the meter,
// the store and any Range handling, though the entry was stored before the
// rules changed (the cache key's generation does not move on a rules
// change).
func TestFarCatchHonoursOwnerEdgeRules(t *testing.T) {
	s := newFarScene(t, assetOK(laBody))
	wantCache(t, s.get(t, "/assets/app.js"), "miss")
	wantCache(t, s.get(t, "/assets/app.js"), "hit")
	homeSaw := s.rec.get().n
	forwarded := func(what string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Header().Get("Carlos-Cache") == "hit" || rec.Code != http.StatusOK || rec.Body.String() != laBody {
			t.Fatalf("%s: %d %q Carlos-Cache %q, want the home's answer", what, rec.Code, rec.Body.String(), rec.Header().Get("Carlos-Cache"))
		}
		homeSaw++
		if seen := s.rec.get(); seen.n != homeSaw || seen.fill != "" {
			t.Fatalf("%s: the home saw %d request(s) (fill %q), want %d and an ordinary hop: the far edge served it", what, seen.n, seen.fill, homeSaw)
		}
	}

	// Armed, no row for the owner: forwarded to the home, not a hit.
	s.e.EnableEdgeRules(nil)
	forwarded("armed without the owner's rules", s.get(t, "/assets/app.js"))

	// The owner's empty rules: hits again.
	farRulesRow(t, s, rulesEmpty)
	wantCache(t, s.get(t, "/assets/app.js"), "hit")

	// Any rules at all, whether or not they cover the path: every asset
	// of the owner goes to the home, unmetered here, a Range included.
	for _, rules := range []string{
		`{"schema":1,"headers":[],"paths":["/assets/app.js"]}`,
		`{"schema":1,"headers":["X-App-Secret"],"paths":[]}`,
	} {
		farRulesRow(t, s, rules)
		s.row() // drain
		forwarded(rules+": stored path", s.get(t, "/assets/app.js"))
		forwarded(rules+": another asset", s.get(t, "/assets/other.js"))
		forwarded(rules+": a Range", s.get(t, "/assets/app.js", "Range", "bytes=0-3"))
		if got := s.rec.get().header.Get("Range"); got != "bytes=0-3" {
			t.Fatalf("%s: the home saw Range %q, want the visitor's", rules, got)
		}
		if n, b, ok := s.row(); ok {
			t.Fatalf("%s: this edge metered %d request(s), %d byte(s) of an owner it forwarded", rules, n, b)
		}
	}

	// Back to an empty row: the far cache serves the owner again.
	farRulesRow(t, s, rulesEmpty)
	wantCache(t, s.get(t, "/assets/app.js"), "hit")
}

// A request for an owner with rules never joins a fill already in flight:
// it goes to the home at once.
func TestFarJoinedFillHonoursOwnerEdgeRules(t *testing.T) {
	first, started, hold, release := fillGate()
	s := newFarScene(t, func(w http.ResponseWriter, r *http.Request) {
		if first() {
			close(started)
			hold()
		}
		assetOK(laBody)(w, r)
	})
	t.Cleanup(release)
	s.e.EnableEdgeRules(nil)
	farRulesRow(t, s, rulesEmpty)
	leader := s.async(s.req(http.MethodGet, "/assets/app.js"))
	<-started
	farRulesRow(t, s, `{"schema":1,"headers":[],"paths":["/assets"]}`)
	homeSaw := s.rec.get().n
	later := s.async(s.req(http.MethodGet, "/assets/app.js"))
	var rec *httptest.ResponseRecorder
	select {
	case rec = <-later:
	case <-time.After(5 * time.Second):
		t.Fatal("the request joined the held fill instead of going to the home")
	}
	if rec.Header().Get("Carlos-Cache") == "hit" || rec.Body.String() != laBody || s.rec.get().n != homeSaw+1 {
		t.Fatalf("owner with rules during a fill: %d %v, home saw %d, want the home's answer", rec.Code, rec.Header(), s.rec.get().n-homeSaw)
	}
	release()
	if lead := <-leader; lead.Body.String() != laBody {
		t.Fatalf("leader body = %q", lead.Body.String())
	}
	if rec := s.get(t, "/assets/app.js"); rec.Header().Get("Carlos-Cache") == "hit" {
		t.Fatal("after the fill stored: a far hit for an owner with rules")
	}
}

// A waiter that joined a fill while its owner had no rules is checked
// again when the fill is done: rules published meanwhile send it to the
// home, never to the entry the leader stored (#1689 R2 C1, Astra R2 P1-5).
func TestFarWaiterRechecksOwnerEdgeRules(t *testing.T) {
	first, started, hold, release := fillGate()
	s := newFarScene(t, func(w http.ResponseWriter, r *http.Request) {
		if first() {
			close(started)
			hold()
		}
		assetOK(laBody)(w, r)
	})
	t.Cleanup(release)
	s.e.EnableEdgeRules(nil)
	farRulesRow(t, s, rulesEmpty)
	leader := s.async(s.req(http.MethodGet, "/assets/app.js"))
	<-started
	waiter := s.async(s.req(http.MethodGet, "/assets/app.js"))
	laWaitFor(t, "the waiter", func() bool { return flightWaitersOf(s.e, s.key("/assets/app.js").ID()) == 1 })
	farRulesRow(t, s, `{"schema":1,"headers":[],"paths":["/assets"]}`)
	homeSaw := s.rec.get().n
	release()
	if lead := <-leader; lead.Body.String() != laBody {
		t.Fatalf("leader body = %q", lead.Body.String())
	}
	rec := <-waiter
	if rec.Header().Get("Carlos-Cache") == "hit" {
		t.Fatal("the waiter was served the stored entry after its owner's rules were published")
	}
	if seen := s.rec.get(); seen.n != homeSaw+1 || seen.fill != "" {
		t.Fatalf("the home saw %d more request(s) (fill %q), want the waiter forwarded as an ordinary hop", seen.n-homeSaw, seen.fill)
	}
}
