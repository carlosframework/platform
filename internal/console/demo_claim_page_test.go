package console

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

const browserClaimCookieName = "carlos_demo_claim_flow"

var browserNonceRE = regexp.MustCompile(`name="nonce" value="([^"]+)"`)

type claimBrowser struct {
	t                      *testing.T
	s                      *Server
	cookie, session, nonce string
	cookies                map[string]*http.Cookie
}

func (b *claimBrowser) request(method, path string, form url.Values) *httptest.ResponseRecorder {
	b.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if method == "POST" {
		r.Header.Set("Origin", b.s.cfg.Origin)
	}
	for _, c := range b.cookies {
		if strings.HasPrefix(r.URL.Path, c.Path) {
			r.AddCookie(c)
		}
	}
	if b.cookie != "" && strings.HasPrefix(r.URL.Path, "/demo/claim") {
		r.AddCookie(&http.Cookie{Name: browserClaimCookieName, Value: b.cookie})
	}
	if b.session != "" {
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: b.session})
	}
	w := httptest.NewRecorder()
	b.s.mux.ServeHTTP(w, r)
	if b.cookies == nil {
		b.cookies = make(map[string]*http.Cookie)
	}
	for _, c := range w.Result().Cookies() {
		if c.Name != browserClaimCookieName && c.Name != sessionCookie {
			if c.MaxAge < 0 {
				delete(b.cookies, c.Name)
			} else {
				b.cookies[c.Name] = c
			}
		}
		if c.Name == browserClaimCookieName {
			b.cookie = c.Value
		}
		if c.Name == sessionCookie {
			b.session = c.Value
		}
	}
	if m := browserNonceRE.FindStringSubmatch(w.Body.String()); len(m) == 2 {
		b.nonce = m[1]
	}
	return w
}
func (b *claimBrowser) post(path string, form url.Values) *httptest.ResponseRecorder {
	if form == nil {
		form = url.Values{}
	}
	form.Set("nonce", b.nonce)
	form.Set("csrf", b.session)
	return b.request("POST", path, form)
}
func newClaimBrowser(t *testing.T, s *Server, token string) *claimBrowser {
	t.Helper()
	if _, pattern := s.mux.Handler(httptest.NewRequest("GET", "/auth/email/link", nil)); pattern == "" {
		s.registerRoute(routeDecl{Pattern: "GET /auth/email/link"}, s.handleEmailLinkPage)
		s.registerRoute(routeDecl{Pattern: "POST /auth/email/link"}, s.handleEmailLink)
	}
	b := &claimBrowser{t: t, s: s}
	if w := b.request("GET", "/demo/claim", nil); w.Code != 200 {
		t.Fatalf("page: %d %s", w.Code, w.Body.String())
	}
	if w := b.post("/demo/claim/intent", url.Values{"claimToken": {token}}); w.Code != 303 {
		t.Fatalf("intent: %d %s", w.Code, w.Body.String())
	}
	b.request("GET", "/demo/claim", nil)
	return b
}
func (b *claimBrowser) login(address, method string, fresh bool) {
	b.t.Helper()
	now := time.Now()
	m, _, err := b.s.store.ResolveSignIn(method, address, now)
	if err != nil {
		b.t.Fatal(err)
	}
	b.session, err = b.s.store.CreateSessionVia(m.Address, "", method, m.ID, now)
	if err != nil {
		b.t.Fatal(err)
	}
	if fresh {
		if err = b.s.store.RecordStepUp(b.session, m.Address, now, now); err != nil {
			b.t.Fatal(err)
		}
	}
	b.request("GET", "/demo/claim", nil)
}
func claimBrowserCount(t *testing.T, s *Server, table string) int {
	t.Helper()
	var n int
	if err := s.store.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDemoClaimFragment(t *testing.T) {
	s, _, token := claimTestServer(t)
	b := &claimBrowser{t: t, s: s}
	w := b.request("GET", "/demo/claim?claimToken="+token, nil)
	if w.Code != 200 {
		t.Fatalf("page: %d", w.Code)
	}
	if strings.Contains(w.Body.String(), token) || claimBrowserCount(t, s, "demo_claim_flows") != 0 || claimBrowserCount(t, s, "demo_claim_ops") != 0 {
		t.Fatal("scanner GET leaked or acted on token")
	}
	if w.Header().Get("Referrer-Policy") != "origin" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("missing privacy headers")
	}
	if b.cookie == "" || b.nonce == "" {
		t.Fatal("no browser nonce")
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == browserClaimCookieName && (!c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/demo/claim" || c.MaxAge > 900) {
			t.Fatalf("cookie: %+v", c)
		}
	}
	js, err := staticFS.ReadFile("static/demo_claim.js")
	if err != nil {
		t.Fatal(err)
	}
	script := string(js)
	clear := strings.Index(script, "history.replaceState")
	post := strings.Index(script, "fetch(")
	if clear < 0 || post < clear || !strings.Contains(script, "location.hash") || !strings.Contains(script, "claimToken") {
		t.Fatal("fragment must be cleared before POST exchange")
	}
	for _, bad := range []string{"localStorage", "sessionStorage", "sendBeacon", "console.log", "https://"} {
		if strings.Contains(script, bad) {
			t.Fatalf("unsafe script: %s", bad)
		}
	}
	if w = b.post("/demo/claim/intent", url.Values{"claimToken": {token}}); w.Code != 303 {
		t.Fatalf("exchange: %d %s", w.Code, w.Body.String())
	}
	if claimBrowserCount(t, s, "demo_claim_ops") != 0 {
		t.Fatal("intent claimed")
	}
	if w = claimPost(s, "/api/demo/claims/select", map[string]string{"flowToken": b.cookie, "accountId": "anything"}); w.Code != 401 {
		t.Fatalf("browser cookie authorized agent API: %d", w.Code)
	}
}

func TestDemoClaimBrowserHeadless(t *testing.T) {
	chromium, err := exec.LookPath("chromium")
	if err != nil {
		t.Skip("no installed headless browser")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no installed node for browser protocol")
	}
	s, m, token := claimTestServer(t)
	s.cfg.DemoTermsURL = "https://example.com/terms/demos/"
	s.cfg.DemoAbuseAddress = strings.Repeat("a", 64) + "@" + strings.Repeat("b", 63) + ".example.com"
	s.registerRoute(routeDecl{Pattern: "GET /static/{hash}/{file...}"}, s.handleStatic)
	var mu sync.Mutex
	var leaked bool
	var exchange int
	var requests []string
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		if strings.Contains(r.URL.String(), token) || strings.Contains(r.Header.Get("Referer"), token) {
			leaked = true
		}
		if r.Method == "POST" && r.URL.Path == "/demo/claim/intent" {
			exchange++
		}
		mu.Unlock()
		s.mux.ServeHTTP(w, r)
	}))
	defer ts.Close()
	s.cfg.Origin = "http://" + ts.Listener.Addr().String()
	ts.Start()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "testdata/demo_claim_browser.mjs", chromium, t.TempDir(), ts.URL+"/demo/claim#"+token, os.Getenv("CARLOS_DEMO_CLAIM_SCREENSHOTS"))
	output, err := cmd.CombinedOutput()
	if err != nil {
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("headless: %v requests=%v %s", err, requests, output)
	}
	t.Log(strings.TrimSpace(string(output)))
	claimMail(t, s, m)
	mu.Lock()
	defer mu.Unlock()
	if leaked || exchange != 1 {
		t.Fatalf("browser transport: leaked=%v exchanges=%d", leaked, exchange)
	}
	if claimBrowserCount(t, s, "demo_claim_ops") != 0 {
		t.Fatal("keyboard discovery claimed")
	}
}

func TestDemoClaimBrowserNextDemo(t *testing.T) {
	s, _, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	b.login("shop@example.com", MethodEmail, true)
	if w := b.post("/demo/claim/select", url.Values{"create": {"1"}}); w.Code != 303 {
		t.Fatalf("reserve: %d %s", w.Code, w.Body)
	}
	old := *b
	for _, path := range []string{"prove", "select"} {
		if w := old.post("/demo/claim/"+path, url.Values{"email": {"shop@example.com"}, "create": {"1"}}); w.Code != 401 {
			t.Fatalf("reserved %s: %d", path, w.Code)
		}
	}
	in := demoTestAdmission(t, s.cfg.Demo)
	d, err := s.store.ReserveDemo(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if w := b.post("/demo/claim/intent", url.Values{"claimToken": {in.ClaimCode}}); w.Code != 303 {
		t.Fatalf("next intent: %d %s", w.Code, w.Body)
	}
	if b.cookie == old.cookie {
		t.Fatal("cookie not rotated")
	}
	hash, err := s.store.demoClaimBrowserHash(t.Context(), b.cookie, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f, err := s.store.demoClaimFlowByHash(t.Context(), hash, time.Now())
	if err != nil || f.DemoID != d.ID {
		t.Fatalf("next flow: %+v %v", f, err)
	}
	for _, path := range []string{"prove", "select"} {
		if w := old.post("/demo/claim/"+path, nil); w.Code != 401 {
			t.Fatalf("old status cookie %s: %d", path, w.Code)
		}
	}
}
