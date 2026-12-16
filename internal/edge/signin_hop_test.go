package edge

// The sign-in gate across boxes and dispatch arms (#852, plan Task 6; spec
// §9): the legs and the pass travel the verified backhaul to the box that
// holds the record host by exact key, and no arm that reaches tenant code
// carries a sign-in cookie.

import (
	"crypto/ed25519"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/signin"
)

// signinHome is the home box's 443 door: the home edge behind real TLS
// for sgHost and sgOpen under a test CA, counting what arrives.
type signinHome struct {
	mu     sync.Mutex
	n      int
	cookie string // the Cookie header of the last request
}

func (h *signinHome) calls() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.n
}

func (h *signinHome) lastCookie() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cookie
}

// signinTwoBoxes is a far edge (annie, serving locals) and a home edge
// (betty, a signinScene) that homes sgHost and sgOpen, reached over the
// verified backhaul.
func signinTwoBoxes(t *testing.T, locals ...string) (*Edge, *signinScene, *signinHome) {
	t.Helper()
	far, m, _ := hopEdge(t, "annie", locals...)
	home := newSigninScene(t, m.s, "betty")
	door := &signinHome{}
	ca := newE2ECA(t)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		door.mu.Lock()
		door.n++
		door.cookie = r.Header.Get("Cookie")
		door.mu.Unlock()
		home.e.ServeHTTP(w, r)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{ca.leaf(t, sgHost), ca.leaf(t, sgOpen)}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	eip, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	oldPort, oldCAs := backhaulPort, backhaulRootCAs
	backhaulPort, backhaulRootCAs = port, ca.pool
	t.Cleanup(func() { backhaulPort, backhaulRootCAs = oldPort, oldCAs })
	homedOn(t, m, "betty", eip, sgHost, sgOpen)
	return far, home, door
}

// TestSigninFullFlowAcrossBackhaul: the whole flow at an edge that does not
// hold the record host: every leg and the admitted request go to the home
// box over the hop, which answers them; the far edge answers none itself.
func TestSigninFullFlowAcrossBackhaul(t *testing.T) {
	far, home, rec := signinTwoBoxes(t)
	serve := func(target string, cookies ...string) *httptest.ResponseRecorder {
		return signinServe(far, http.MethodGet, sgHost, target, cookies...)
	}
	signinFlow(t, serve, home.meshKey, home.root)
	if n := rec.calls(); n != 5 {
		t.Fatalf("the home box was handed %d requests, want all 5", n)
	}
	if saw := home.appSaw(); len(saw) != 1 || saw[0] != "keep=1" {
		t.Fatalf("the app saw %q", saw)
	}
}

// TestSigninLegsFarEdgeBackhaul: a leg at an edge with no row for its host
// is never answered there: it is handed to the home box, whose answer
// (here the 404 of an ungated row, and the start leg's 303 on the target)
// is the one the visitor gets.
func TestSigninLegsFarEdgeBackhaul(t *testing.T) {
	far, _, rec := signinTwoBoxes(t)
	r := signinServe(far, http.MethodGet, sgOpen, signin.LegPrefix+"/start?next=/")
	if r.Code != http.StatusNotFound || rec.calls() != 1 {
		t.Fatalf("leg on a homed ungated host: %d, home calls %d", r.Code, rec.calls())
	}
	r = signinServe(far, http.MethodGet, sgHost, signin.LegPrefix+"/start?next=/a")
	if r.Code != http.StatusSeeOther || !strings.HasPrefix(r.Header().Get("Location"), sgConsole+"/signin/begin?") || rec.calls() != 2 {
		t.Fatalf("start on the target: %d %q, home calls %d", r.Code, r.Header().Get("Location"), rec.calls())
	}
	// The sign-in cookies ride the verified hop (§9): the home box judges.
	signinServe(far, http.MethodGet, sgOpen, "/", passCookie("p"), gate.SigninTxCookieName+"=t")
	cookie := rec.lastCookie()
	if !strings.Contains(cookie, gate.SigninCookieName+"=p") || !strings.Contains(cookie, gate.SigninTxCookieName+"=t") {
		t.Fatalf("the hop carried Cookie %q, want both sign-in cookies kept", cookie)
	}
}

// TestSigninLegsGoToExactOwner: box A serves the record host only through a
// local catch-all; box B holds it by exact key. Every leg arriving at A
// reaches B through the ownership block and is answered there, never 404 at
// A and never A's catch-all app.
func TestSigninLegsGoToExactOwner(t *testing.T) {
	far, home, rec := signinTwoBoxes(t, "*."+sgAcct+".apps.example.com")
	if _, ok := far.lookupUpstream(sgHost); !ok || far.servesExactly(sgHost) {
		t.Fatal("precondition: A must serve the record host through its catch-all only")
	}
	serve := func(target string, cookies ...string) *httptest.ResponseRecorder {
		r := signinServe(far, http.MethodGet, sgHost, target, cookies...)
		if strings.HasPrefix(r.Body.String(), "xff=") {
			t.Fatalf("%s reached A's catch-all app", target)
		}
		return r
	}
	signinFlow(t, serve, home.meshKey, home.root)
	if n := rec.calls(); n != 5 {
		t.Fatalf("B was handed %d requests, want all 5", n)
	}
}

// TestSigninDemoTargetAdmitsNobody: through both demo entries
// (handleDemoRequest, ServeHTTP's first, and serveDemoTraffic), a leg path
// is the plain 404 and a demo route marked with a sign-in gate admits
// nobody, with a valid pass, before any app traffic (§22 item 1).
func TestSigninDemoTargetAdmitsNobody(t *testing.T) {
	var calls int
	var mu sync.Mutex
	var saw string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		saw = r.Header.Get("Cookie")
		mu.Unlock()
		io.WriteString(w, "demo app")
	})
	e, rt, _ := demoTrafficFixture(t, handler)
	pub, root, _ := ed25519.GenerateKey(nil)
	e.staticStore, e.staticPub = meshTestStore(t), pub
	e.useSigninLists(&fakeSigninLists{revoked: map[string]bool{}})
	pass := passCookie(mintPass(t, root, time.Now(), nil))

	// Unmarked: the demo app is served, without the sign-in cookies; a leg
	// is the 404.
	rec := signinServe(e, http.MethodGet, rt.Host, "/", "a=1", pass)
	if rec.Code != http.StatusOK || saw != "a=1" {
		t.Fatalf("unmarked demo: %d, app saw %q", rec.Code, saw)
	}
	for _, entry := range []string{"ServeHTTP", "serveDemoTraffic"} {
		up := e.current()[rt.Host]
		req := httptest.NewRequest(http.MethodGet, "https://"+rt.Host+signin.LegPrefix+"/callback?s=x&state=y", nil)
		w := httptest.NewRecorder()
		if entry == "ServeHTTP" {
			e.ServeHTTP(w, req)
		} else {
			e.serveDemoTraffic(w, req, up)
		}
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s: demo leg %d", entry, w.Code)
		}
	}

	marked := rt
	marked.SignIn = sgCol
	e.storeHosts(map[string]upstream{rt.Host: {route: marked, proxy: handler}})
	mu.Lock()
	calls = 0
	mu.Unlock()
	for _, entry := range []string{"ServeHTTP", "serveDemoTraffic", "handleDemoRequest"} {
		up := e.current()[rt.Host]
		req := httptest.NewRequest(http.MethodGet, "https://"+rt.Host+"/", nil)
		req.Header.Set("Cookie", pass)
		w := httptest.NewRecorder()
		switch entry {
		case "ServeHTTP":
			e.ServeHTTP(w, req)
		case "serveDemoTraffic":
			e.serveDemoTraffic(w, req, up)
		case "handleDemoRequest":
			if !e.handleDemoRequest(w, req, true) {
				t.Fatal("handleDemoRequest did not answer a demo host")
			}
		}
		wantSigninPage(t, entry+" marked demo", w, http.StatusUnauthorized, false)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 0 {
		t.Fatalf("the demo app was handed %d requests", calls)
	}
}

// signinCookies is a request's cookies with both sign-in cookies among them.
var signinCookies = []string{"a=1", gate.SigninCookieName + "=p", gate.SigninTxCookieName + "=t"}

func signinWantA1(t *testing.T, what, saw string) {
	t.Helper()
	if saw != "a=1" {
		t.Fatalf("%s: tenant code saw Cookie %q, want a=1 only", what, saw)
	}
}

// TestSigninCookiesNeverReachTenant: one case per dispatch to tenant code
// (plan Task 6's table): the two sign-in cookies are gone before the app,
// the tunnel's far end, the fleet box, the link's app, the path hop's
// target or the demo console sees the request.
func TestSigninCookiesNeverReachTenant(t *testing.T) {
	t.Run("ordinary, password after Admit, sign-in after admission, prefix target", func(t *testing.T) {
		s := newSigninScene(t, meshTestStore(t), "annie")
		for _, rt := range []registry.Route{
			{Host: "pw.example.com", Kind: "instance", Addr: s.appAddr, Status: "ready", Account: sgAcct, App: "pw"},
			{Host: "front.example.com", Kind: "instance", Addr: s.appAddr, Status: "ready", Account: sgAcct, App: "front"},
		} {
			if err := s.reg.Upsert(rt); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.reg.SetGate("pw.example.com", s.hash, ""); err != nil {
			t.Fatal(err)
		}
		if err := s.reg.UpsertPath(registry.RoutePath{Host: "front.example.com", Prefix: "docs", Target: sgOpen, Account: sgAcct, App: "front"}); err != nil {
			t.Fatal(err)
		}
		if err := s.e.Reload(); err != nil {
			t.Fatal(err)
		}
		g := gate.CookieName + "=" + gate.Mint("pw.example.com", s.hash, time.Now().Add(time.Hour))
		good := passCookie(mintPass(t, s.root, time.Now(), nil))
		for _, c := range []struct {
			name, host, path string
			extra            []string
		}{
			{"ordinary", sgOpen, "/", nil},
			{"password after Admit", "pw.example.com", "/", []string{g}},
			{"sign-in after admission", sgHost, "/", []string{good}},
			{"prefix target", "front.example.com", "/docs/x", nil},
		} {
			rec := s.get(c.host, c.path, append(append([]string(nil), signinCookies...), c.extra...)...)
			if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), "app:") {
				t.Fatalf("%s: %d %q", c.name, rec.Code, rec.Body.String())
			}
			saw := s.appSaw()
			if len(saw) != 1 {
				t.Fatalf("%s: the app saw %d requests", c.name, len(saw))
			}
			signinWantA1(t, c.name, saw[0])
		}
	})

	t.Run("demo through handleDemoRequest and serveDemoTraffic", func(t *testing.T) {
		var saw []string
		var mu sync.Mutex
		e, rt, _ := demoTrafficFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			saw = append(saw, r.Header.Get("Cookie"))
			mu.Unlock()
		}))
		signinServe(e, http.MethodGet, rt.Host, "/", signinCookies...)
		req := httptest.NewRequest(http.MethodGet, "https://"+rt.Host+"/", nil)
		req.Header.Set("Cookie", strings.Join(signinCookies, "; "))
		e.serveDemoTraffic(httptest.NewRecorder(), req, e.current()[rt.Host])
		mu.Lock()
		defer mu.Unlock()
		if len(saw) != 2 {
			t.Fatalf("the demo app saw %d requests", len(saw))
		}
		for _, c := range saw {
			signinWantA1(t, "demo", c)
		}
	})

	t.Run("demo alias", func(t *testing.T) {
		var saw []string
		var mu sync.Mutex
		scene := NewDemoAPITestIngress(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			saw = append(saw, r.Header.Get("Cookie"))
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
		}), release.NewDirStore(t.TempDir()))
		client, base := scene.Client(0, "127.0.0.1")
		for _, cookie := range []string{strings.Join(signinCookies, "; "), "a=1; " + gate.SigninTxCookieName + `=a"b`} {
			req, _ := http.NewRequest(http.MethodPost, base+"/api/demo/apps", strings.NewReader("{}"))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Cookie", cookie)
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if strings.Contains(cookie, `"`) && resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("an unreadable sign-in cookie through the alias: %d, want 400", resp.StatusCode)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		if len(saw) != 1 || saw[0] != "" {
			t.Fatalf("the console saw %q, want one request with no cookie", saw)
		}
	})

	t.Run("path remote", func(t *testing.T) {
		s := newPathHopScene(t)
		var saw string
		box := s.box(t, "betty", "127.0.0.2", 5, func(w http.ResponseWriter, r *http.Request) { saw = r.Header.Get("Cookie") })
		s.refresh(t)
		r := pathHopRequest()
		r.Header.Set("Cookie", strings.Join(signinCookies, "; "))
		w := httptest.NewRecorder()
		if !s.sender.edge.servePathRemote(w, r, pathHopWire, &remoteTarget{Target: pathHopRoute, Route: s.target(t)}) {
			t.Fatal("servePathRemote did not answer")
		}
		if hosts, _ := box.seen(); len(hosts) != 1 {
			t.Fatalf("the target box saw %d requests", len(hosts))
		}
		signinWantA1(t, "path remote", saw)

		r = pathHopRequest()
		r.Header.Set("Cookie", gate.SigninCookieName+`=a"b`)
		w = httptest.NewRecorder()
		s.sender.edge.servePathRemote(w, r, pathHopWire, &remoteTarget{Target: pathHopRoute, Route: s.target(t)})
		if hosts, _ := box.seen(); w.Code != http.StatusBadRequest || len(hosts) != 1 {
			t.Fatalf("unreadable on a path hop: %d, target saw %d", w.Code, len(hosts))
		}
	})

	t.Run("tunnel", func(t *testing.T) {
		reg := openReg(t)
		if err := reg.Upsert(registry.Route{Host: "tun.example.com", Kind: "instance", Status: "ready", Tunnel: "t1", Account: fwdOwner, App: "tun"}); err != nil {
			t.Fatal(err)
		}
		e, err := New(reg, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(e.probers.Stop)
		srv := httptest.NewServer(e)
		t.Cleanup(srv.Close)
		u, _ := url.Parse(srv.URL)
		e.EnableTunnels(NewTunnelHub(u.Hostname(), map[string]string{"t1": fwdT1Tok}))
		if err := e.Reload(); err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		var saw []string
		stop := startFakeRemoteHost(t, srv.URL, "t1", fwdT1Tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			saw = append(saw, r.Header.Get("Cookie"))
			mu.Unlock()
		}))
		t.Cleanup(stop)
		waitForTunnelState(t, e.tunnels, "t1", "connected", e2eReconnectBound)
		resp := doHost(t, srv, http.MethodGet, "tun.example.com", "/", strings.Join(signinCookies, "; "))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("tunnel: %d", resp.StatusCode)
		}
		if resp := doHost(t, srv, http.MethodGet, "tun.example.com", signin.LegPrefix+"/callback?s=x&state=y", ""); resp.StatusCode != http.StatusNotFound {
			t.Fatalf("tunnel leg: %d", resp.StatusCode)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(saw) != 1 {
			t.Fatalf("the tunnel's far end saw %d requests", len(saw))
		}
		signinWantA1(t, "tunnel", saw[0])
	})

	t.Run("customer fleet", func(t *testing.T) {
		app, seen := cookieEchoBackend(t, "the app")
		hubURL, _, _ := forwardHubAndBox(t,
			[]registry.Route{forwardRow("shop.example.com", "home", fwdOwner)},
			[]registry.Route{{Host: "shop.example.com", Kind: "instance", Status: "ready", Addr: app.Listener.Addr().String(), Account: fwdOwner, App: "shop"}},
			nil)
		req, _ := http.NewRequest(http.MethodGet, hubURL+"/", nil)
		req.Host = "shop.example.com"
		req.Header.Set("Cookie", strings.Join(signinCookies, "; "))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("fleet: %d", resp.StatusCode)
		}
		signinWantA1(t, "customer fleet", *seen)
	})

	t.Run("link", func(t *testing.T) {
		dir := genSockDir(t)
		var saw string
		app := startGenApp(t, dir+"/a.sock", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { saw = r.Header.Get("Cookie") }))
		reg := openReg(t)
		if err := reg.Upsert(registry.Route{Host: laHost, Kind: "instance", Hibernate: true, Socket: dir + "/canon.sock",
			Status: "ready", Version: "v0", Account: "abc", App: "shop"}); err != nil {
			t.Fatal(err)
		}
		act := &genActivator{fakeGens: newFakeGens(true)}
		act.switchTo(laHost, GenInfo{Socket: app.sock, N: 1, Build: laBuild})
		e, err := New(reg, act)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(e.probers.Stop)
		want := LinkedTarget{Host: laHost, Account: "abc", App: "shop", PublicHost: "shop.pub.example.com"}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "http://"+want.PublicHost+"/", nil)
		req.Header.Set("Cookie", strings.Join(signinCookies, "; "))
		e.ServeLinked(rec, req, want)
		if rec.Code != http.StatusOK {
			t.Fatalf("link: %d %q", rec.Code, rec.Body.String())
		}
		signinWantA1(t, "link", saw)
	})
}

// TestSigninCookiesStrippedOnALearnedForward: a request whose wake here
// learns another box's lease is handed on as it arrived (#1815), from the
// copy taken before this box's gate step. That is an HA hop to a platform
// edge, which strips the sign-in cookies itself; and a request the holder
// hands back is served here from the stripped one. Neither app sees them.
func TestSigninCookiesStrippedOnALearnedForward(t *testing.T) {
	cookies := gate.SigninCookieName + "=pass; " + gate.SigninTxCookieName + "=tx"
	for _, back := range []bool{false, true} {
		act := newLearnAct("betty")
		var bAct Activator
		want, box := LearnedAnswered, "betty"
		if back {
			bAct = &rpMover{fwAct: &fwAct{}, mode: "handover", ref: "annie"}
			want, box = LearnedServeHere, "annie"
		}
		x, _ := learnScene(t, act, bAct)
		if resp, body := visit(t, x, "GET", fwHost, "/in", "", "Cookie", cookies); resp.StatusCode != 200 || !strings.HasPrefix(body, box+"|") {
			t.Fatalf("handed back %v: %d %q, want %s's 200", back, resp.StatusCode, body, box)
		}
		wantHanded(t, act, want)
		if a, b := x.aApp.creds.Load(), x.bApp.creds.Load(); a != 0 || b != 0 {
			t.Fatalf("handed back %v: a cookie reached an app (annie %d, betty %d)", back, a, b)
		}
	}
}
