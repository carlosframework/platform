package console

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestDemoClaimBrowserIdentity(t *testing.T) {
	t.Run("noSession", func(t *testing.T) {
		s, _, token := claimTestServer(t)
		b := newClaimBrowser(t, s, token)
		w := b.post("/demo/claim/select", nil)
		if w.Code != 303 || !strings.Contains(w.Header().Get("Location"), "next=") {
			t.Fatalf("signin: %d %s", w.Code, w.Header())
		}
	})
	t.Run("actualIdentityAndExplicitConfirmation", func(t *testing.T) {
		s, _, token := claimTestServer(t)
		b := newClaimBrowser(t, s, token)
		b.login("actual@example.com", MethodKeymail, true)
		a := claimAccount(t, s, 501, "actual@example.com", RoleOwner)
		w := b.request("GET", "/demo/claim", nil)
		if !strings.Contains(w.Body.String(), "actual@example.com") || !strings.Contains(w.Body.String(), a.Sqid) {
			t.Fatal("actual person and account missing")
		}
		if claimBrowserCount(t, s, "demo_claim_ops") != 0 {
			t.Fatal("GET claimed")
		}
		var n int
		s.store.db.QueryRow(`SELECT count(*) FROM demo_claim_flows WHERE person!=''`).Scan(&n)
		if n != 0 {
			t.Fatal("GET proved")
		}
	})
	t.Run("multipleAccounts", func(t *testing.T) {
		s, _, token := claimTestServer(t)
		b := newClaimBrowser(t, s, token)
		b.login("shop@example.com", MethodEmail, true)
		a := claimAccount(t, s, 501, "shop@example.com", RoleOwner)
		c := claimAccount(t, s, 502, "shop@example.com", RoleOwner)
		w := b.request("GET", "/demo/claim", nil)
		if !strings.Contains(w.Body.String(), a.Sqid) || !strings.Contains(w.Body.String(), c.Sqid) {
			t.Fatal("picker missing")
		}
		w = b.post("/demo/claim/select", nil)
		if w.Code != 404 {
			t.Fatalf("implicit multi-account selection: %d", w.Code)
		}
	})
	t.Run("staleSessionFreshAuthLast", func(t *testing.T) {
		s, _, token := claimTestServer(t)
		b := newClaimBrowser(t, s, token)
		b.login("shop@example.com", MethodEmail, false)
		a := claimAccount(t, s, 501, "shop@example.com", RoleOwner)
		w := b.post("/demo/claim/select", url.Values{"accountId": {a.Sqid}})
		if w.Code == 404 || w.Code == 401 || claimBrowserCount(t, s, "demo_claim_ops") != 0 {
			t.Fatalf("stepup: %d %s", w.Code, w.Body.String())
		}
		if claimBrowserCount(t, s, "pending_actions") != 1 {
			t.Fatal("no fresh auth request")
		}
	})
}

func TestDemoClaimBrowserCSRF(t *testing.T) {
	for _, which := range []string{"wrongOrigin", "missingNonce", "crossFlow", "missingSessionCSRF"} {
		t.Run(which, func(t *testing.T) {
			s, _, token := claimTestServer(t)
			b := newClaimBrowser(t, s, token)
			b.login("shop@example.com", MethodEmail, true)
			nonce := b.nonce
			if which == "missingNonce" {
				nonce = ""
			}
			if which == "crossFlow" {
				other := newClaimBrowser(t, s, token)
				nonce = other.nonce
			}
			form := url.Values{"nonce": {nonce}, "csrf": {b.session}, "accountId": {"missing"}}
			if which == "missingSessionCSRF" {
				form.Del("csrf")
			}
			r := httptest.NewRequest("POST", "/demo/claim/select", strings.NewReader(form.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", s.cfg.Origin)
			if which == "wrongOrigin" {
				r.Header.Set("Origin", "https://other.example.com")
			}
			r.AddCookie(&http.Cookie{Name: browserClaimCookieName, Value: b.cookie})
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: b.session})
			w := httptest.NewRecorder()
			s.mux.ServeHTTP(w, r)
			if w.Code != 403 {
				t.Fatalf("csrf: %d %s", w.Code, w.Body.String())
			}
		})
	}
	t.Run("membershipBeforeFreshAuth", func(t *testing.T) {
		s, _, token := claimTestServer(t)
		b := newClaimBrowser(t, s, token)
		b.login("shop@example.com", MethodEmail, false)
		w := b.post("/demo/claim/select", url.Values{"accountId": {"foreign"}})
		if w.Code != 404 || w.Body.String() != "404 page not found\n" || claimBrowserCount(t, s, "pending_actions") != 0 {
			t.Fatalf("membership gate: %d %s", w.Code, w.Body.String())
		}
	})
	t.Run("externalNext", func(t *testing.T) {
		if safeNext("https://other.example.com/demo/claim") != "" {
			t.Fatal("external next allowed")
		}
	})
	t.Run("emailedLinkGET", func(t *testing.T) {
		s, m, token := claimTestServer(t)
		b := newClaimBrowser(t, s, token)
		w := b.post("/demo/claim/prove", url.Values{"email": {"shop@example.com"}})
		if w.Code != 303 {
			t.Fatalf("send: %d %s", w.Code, w.Body.String())
		}
		_, link := claimMail(t, s, m)
		w = b.request("GET", "/auth/email/link?t="+link, nil)
		if w.Code != 200 {
			t.Fatalf("link GET: %d", w.Code)
		}
		if _, ok := s.store.PeekEmailLink(link, time.Now()); !ok {
			t.Fatal("GET consumed link")
		}
		if claimBrowserCount(t, s, "demo_claim_ops") != 0 {
			t.Fatal("GET claimed")
		}
	})
}

func TestDemoClaimBrowserRecovery(t *testing.T) {
	t.Run("returnFromOAuthSameIntent", func(t *testing.T) {
		s, _, token := claimTestServer(t)
		b := newClaimBrowser(t, s, token)
		cookie := b.cookie
		r := httptest.NewRequest("GET", "/auth/callback", nil)
		w := httptest.NewRecorder()
		s.finishSignin(w, r, "actual@example.com", "", MethodKeymail, "/demo/claim")
		if w.Code != 303 || w.Header().Get("Location") != "/demo/claim" {
			t.Fatalf("return: %d", w.Code)
		}
		for _, c := range w.Result().Cookies() {
			if c.Name == sessionCookie {
				b.session = c.Value
			}
		}
		as, err := s.store.AccountsFor("actual@example.com")
		if err != nil || len(as) != 0 {
			t.Fatalf("signin minted account: %v %v", as, err)
		}
		w = b.request("GET", "/demo/claim", nil)
		if w.Code != 200 || b.cookie != cookie || !strings.Contains(w.Body.String(), "actual@example.com") || strings.Contains(w.Body.String(), "data-auto-submit") {
			t.Fatal("intent lost")
		}
	})
	t.Run("expiredIntent", func(t *testing.T) {
		s, _, token := claimTestServer(t)
		b := newClaimBrowser(t, s, token)
		if _, err := s.store.db.Exec(`UPDATE demo_claim_flows SET expires_at=1`); err != nil {
			t.Fatal(err)
		}
		w := b.post("/demo/claim/prove", url.Values{"email": {"shop@example.com"}})
		if w.Code != 401 {
			t.Fatalf("expired: %d %s", w.Code, w.Body.String())
		}
	})
	t.Run("committedTokenReuse", func(t *testing.T) {
		s, _, token := claimTestServer(t)
		b := newClaimBrowser(t, s, token)
		if _, err := s.store.db.Exec(`UPDATE demo_apps SET claim_token_hash=NULL`); err != nil {
			t.Fatal(err)
		}
		w := b.post("/demo/claim/intent", url.Values{"claimToken": {token}})
		if w.Code != 401 {
			t.Fatalf("reuse: %d", w.Code)
		}
	})
	t.Run("disabledAdmission", func(t *testing.T) {
		s, _, token := claimTestServer(t)
		b := newClaimBrowser(t, s, token)
		s.demoClaimTestEnabled = false
		for _, path := range []string{"intent", "prove", "select"} {
			w := b.post("/demo/claim/"+path, nil)
			if w.Code != 503 || !strings.Contains(w.Body.String(), "unavailable") {
				t.Fatalf("disabled %s: %d", path, w.Code)
			}
		}
	})
}

func TestDemoClaimBrowserEmailCompletion(t *testing.T) {
	for _, door := range []string{"code", "linkOtherBrowser"} {
		t.Run(door, func(t *testing.T) {
			s, m, token := claimTestServer(t)
			b := newClaimBrowser(t, s, token)
			if w := b.post("/demo/claim/prove", url.Values{"email": {"shop@example.com"}}); w.Code != 303 {
				t.Fatalf("send: %d %s", w.Code, w.Body.String())
			}
			code, link := claimMail(t, s, m)
			if door == "code" {
				w := b.post("/demo/claim/prove", url.Values{"code": {code}})
				if w.Code != 303 {
					t.Fatalf("code: %d %s", w.Code, w.Body.String())
				}
			} else {
				other := &claimBrowser{t: t, s: s}
				w := other.request("GET", "/auth/email/link?t="+link, nil)
				var ck *http.Cookie
				for _, c := range w.Result().Cookies() {
					if c.Name == linkConfirmCookie {
						ck = c
					}
				}
				if ck == nil {
					t.Fatal("no link nonce")
				}
				if got := w.Header().Get("Content-Security-Policy"); got != emailLinkCSP || !strings.HasPrefix(got, "default-src 'none'; ") {
					t.Fatalf("link page CSP %q", got)
				}
				r := httptest.NewRequest("POST", "/auth/email/link", strings.NewReader(url.Values{"t": {link}, "nonce": {ck.Value}}.Encode()))
				r.Header.Set("Origin", s.cfg.Origin)
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				r.AddCookie(ck)
				w = httptest.NewRecorder()
				s.mux.ServeHTTP(w, r)
				if w.Code != 303 || w.Header().Get("Location") != "/demo/claim" {
					t.Fatalf("link finish: %d %s", w.Code, w.Body.String())
				}
				for _, c := range w.Result().Cookies() {
					if c.Name == browserClaimCookieName {
						other.cookie = c.Value
					}
					if c.Name == sessionCookie {
						other.session = c.Value
					}
				}
				if other.cookie == b.cookie || other.cookie == "" {
					t.Fatal("no independent browser credential")
				}
				h1, e1 := s.store.demoClaimBrowserHash(t.Context(), b.cookie, time.Now())
				h2, e2 := s.store.demoClaimBrowserHash(t.Context(), other.cookie, time.Now())
				if e1 != nil || e2 != nil || h1 != h2 {
					t.Fatal("other browser changed intent")
				}
				b = other
			}
			if b.session == "" {
				t.Fatal("no browser session")
			}
			if as, err := s.store.AccountsFor("shop@example.com"); err != nil || len(as) != 0 {
				t.Fatal("proof minted account")
			}
			if claimBrowserCount(t, s, "demo_claim_ops") != 0 {
				t.Fatal("proof claimed without confirmation")
			}
			w := b.request("GET", "/demo/claim", nil)
			if !strings.Contains(w.Body.String(), "shop@example.com") {
				t.Fatal("identity not shown")
			}
			if w = b.post("/demo/claim/select", url.Values{"create": {"1"}}); w.Code != 303 {
				t.Fatalf("confirm: %d %s", w.Code, w.Body.String())
			}
			if claimBrowserCount(t, s, "demo_claim_ops") != 1 {
				t.Fatal("no reservation")
			}
		})
	}
}

func TestDemoClaimBrowserSQLGate(t *testing.T) {
	s, _, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	gated, err := OpenGated(claimDatabasePath(t, s.store))
	if err != nil {
		t.Fatal(err)
	}
	defer gated.Close()
	seedGateApp(t, gated)
	err = gated.withClaimSQL(t.Context(), []claimSQLScope{gateScope}, allowAllClaimSQL, func(v *Store) error {
		for _, q := range []string{`UPDATE demo_claim_browsers SET operation_id='other',reveal=1`, `INSERT INTO demo_claim_browsers(hash,flow_hash,purpose,expires_at) VALUES('other','flow','demo-claim-browser',1)`, `UPDATE demo_claim_browsers SET purpose='other'`, `DELETE FROM demo_claim_browsers`} {
			_, err := v.db.Exec(q)
			requireDenied(t, q, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = gated.demoClaimBrowserHash(t.Context(), b.cookie, time.Now()); err == nil {
		t.Fatal("gated cookie readable")
	}
	if claimWriterReasons["sql/demo_claim_browsers"] == "" {
		t.Fatal("missing writer inventory")
	}
	var stored string
	if err = s.store.db.QueryRow(`SELECT hash FROM demo_claim_browsers`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == b.cookie || stored != hashToken(b.cookie) {
		t.Fatal("raw cookie persisted")
	}
}

func TestDemoClaimBrowserStatus(t *testing.T) {
	s, op, _ := claimTransferFixture(t)
	raw, _ := randomToken()
	f := claimFlow{Hash: op.FlowHash, ExpiresAt: time.Now().Add(15 * time.Minute)}
	if err := s.store.attachDemoClaimBrowser(t.Context(), raw, f); err != nil {
		t.Fatal(err)
	}
	b := &claimBrowser{t: t, s: s, cookie: raw}
	s.demoClaimTestEnabled = false
	for _, phase := range []string{"reserved", "committed", "done", "aborted"} {
		if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET phase=? WHERE id=?`, phase, op.ID); err != nil {
			t.Fatal(err)
		}
		w := b.request("GET", "/demo/claim", nil)
		if w.Code != 200 {
			t.Fatalf("%s status: %d", phase, w.Code)
		}
		if phase == "done" && (!strings.Contains(w.Body.String(), op.Target.Host) || !strings.Contains(w.Body.String(), op.Target.App) || !strings.Contains(w.Body.String(), sourceMissing)) {
			t.Fatalf("result missing: %s", w.Body.String())
		}
	}
}

func TestDemoClaimBrowserActualSubject(t *testing.T) {
	s, m, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	b.post("/demo/claim/prove", url.Values{"email": {"typed@example.com"}})
	claimMail(t, s, m)
	b.login("actual@example.com", MethodKeymail, true)
	a := claimAccount(t, s, 501, "actual@example.com", RoleOwner)
	w := b.request("GET", "/demo/claim", nil)
	if !strings.Contains(w.Body.String(), "actual@example.com") || strings.Contains(w.Body.String(), "typed@example.com") {
		t.Fatal("typed address presented as identity")
	}
	w = b.post("/demo/claim/select", url.Values{"accountId": {a.Sqid}})
	if w.Code != 303 {
		t.Fatalf("select: %d %s", w.Code, w.Body.String())
	}
	var person, method string
	if err := s.store.db.QueryRow(`SELECT person,method FROM demo_claim_flows`).Scan(&person, &method); err != nil {
		t.Fatal(err)
	}
	if person != "actual@example.com" || method != MethodKeymail {
		t.Fatalf("proof: %s %s", person, method)
	}
}

func TestDemoClaimBrowserStepUpReturn(t *testing.T) {
	s, _, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	b.login("shop@example.com", MethodEmail, true)
	r := httptest.NewRequest("GET", "/auth/stepup/callback", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: b.session})
	w := httptest.NewRecorder()
	s.resume(w, r, &pendingAction{Path: "/demo/claim/select", Method: "POST", Form: "accountId=foreign"})
	if w.Code != 303 || w.Header().Get("Location") != "/demo/claim" || claimBrowserCount(t, s, "demo_claim_ops") != 0 {
		t.Fatalf("stepup return: %d %s", w.Code, w.Body.String())
	}
}

func TestDemoClaimBrowserKeymail(t *testing.T) {
	s, m, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	fk := newFakeKeymail(t, "actual@example.com")
	s.km = NewKeymail(fk.srv.URL, s.cfg.Origin)
	s.km.SetSigningKey(testSigningKey(t))
	w := b.post("/demo/claim/prove", url.Values{"email": {"typed@127.0.0.1"}})
	if w.Code != 303 || w.Header().Get("Location") != "/auth/signin?next=%2Fdemo%2Fclaim" {
		t.Fatalf("discovery: %d %s", w.Code, w.Body.String())
	}
	if len(m.sentCopy()) != 0 {
		t.Fatal("Keymail discovery sent email")
	}
	r := httptest.NewRequest("GET", w.Header().Get("Location"), nil)
	w = httptest.NewRecorder()
	s.handleSignin(w, r)
	u, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	fk.mu.Lock()
	fk.challenge = u.Query().Get("code_challenge")
	fk.expectCode = "browser-proof"
	fk.mu.Unlock()
	r = httptest.NewRequest("GET", "/auth/callback?state="+url.QueryEscape(u.Query().Get("state"))+"&code=browser-proof", nil)
	for _, c := range w.Result().Cookies() {
		r.AddCookie(c)
	}
	w = httptest.NewRecorder()
	s.handleCallback(w, r)
	if w.Code != 303 || w.Header().Get("Location") != "/demo/claim" {
		t.Fatalf("OAuth: %d", w.Code)
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookie {
			b.session = c.Value
		}
	}
	if b.session == "" {
		t.Fatal("OAuth session missing")
	}
	w = b.request("GET", "/demo/claim", nil)
	if !strings.Contains(w.Body.String(), "actual@example.com") || strings.Contains(w.Body.String(), "typed@") {
		t.Fatal("actual OAuth identity missing")
	}
	if as, err := s.store.AccountsFor("actual@example.com"); err != nil || len(as) != 0 {
		t.Fatal("OAuth minted an account")
	}
	fk.mu.Lock()
	fk.reauth = false
	fk.mu.Unlock()
	w = b.post("/demo/claim/select", url.Values{"create": {"1"}})
	if w.Code != 503 || len(m.sentCopy()) != 0 || claimBrowserCount(t, s, "demo_claim_ops") != 0 {
		t.Fatalf("Keymail downgraded: %d", w.Code)
	}
}

func TestDemoClaimBrowserLinkedIdentity(t *testing.T) {
	s, _, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	b.login("person@example.com", MethodEmail, true)
	if _, err := s.store.db.Exec(`INSERT INTO sign_in_methods(kind,subject,address,added_at) VALUES('keymail','alias@example.com','person@example.com',?)`, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	b.login("alias@example.com", MethodKeymail, true)
	a := claimAccount(t, s, 501, "person@example.com", RoleOwner)
	w := b.post("/demo/claim/select", url.Values{"accountId": {a.Sqid}})
	if w.Code != 303 {
		t.Fatalf("linked: %d %s", w.Code, w.Body.String())
	}
	var person, address, method string
	if err := s.store.db.QueryRow(`SELECT person,address,method FROM demo_claim_flows`).Scan(&person, &address, &method); err != nil {
		t.Fatal(err)
	}
	if person != "person@example.com" || address != "alias@example.com" || method != MethodKeymail {
		t.Fatalf("identity: %s %s %s", person, address, method)
	}
}

func TestDemoClaimBrowserCreateIsExplicit(t *testing.T) {
	s, _, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	b.login("shop@example.com", MethodEmail, true)
	fraw, err := s.store.demoClaimBrowserHash(t.Context(), b.cookie, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f, err := s.store.demoClaimFlowByHash(t.Context(), fraw, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f, err = s.proveDemoClaim(t.Context(), f, MethodEmail, "shop@example.com", "192.0.2.1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	claimAccount(t, s, 501, "shop@example.com", RoleOwner)
	// Simulate a membership appearing after the browser's zero-account gate.
	if a, _, err := s.chooseDemoClaimAccountForBrowser(t.Context(), f, "", true); err == nil || a != nil {
		t.Fatal("create confirmation silently chose a concurrent membership")
	}
}

func TestDemoClaimBrowserRestart(t *testing.T) {
	s, _, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	b.login("shop@example.com", MethodEmail, true)
	before, err := s.store.demoClaimBrowserHash(t.Context(), b.cookie, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	path := claimDatabasePath(t, s.store)
	if err = s.store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	s.store = reopened
	after, err := s.store.demoClaimBrowserHash(t.Context(), b.cookie, time.Now())
	if err != nil || before != after {
		t.Fatal("restart lost intent")
	}
	if w := b.request("GET", "/demo/claim", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "shop@example.com") {
		t.Fatal("restart lost person")
	}
}

func TestDemoClaimBrowserDoorsCSRF(t *testing.T) {
	s, _, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	for _, door := range []string{"intent", "prove", "select"} {
		b.login("shop@example.com", MethodEmail, true)
		for _, which := range []string{"nonce", "origin", "fetchSite"} {
			form := url.Values{"nonce": {b.nonce}, "csrf": {b.session}, "claimToken": {token}, "email": {"shop@example.com"}, "create": {"1"}}
			if which == "nonce" {
				form.Del("nonce")
			}
			r := httptest.NewRequest("POST", "/demo/claim/"+door, strings.NewReader(form.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", s.cfg.Origin)
			if which == "origin" {
				r.Header.Set("Origin", "https://other.example.com")
			}
			if which == "fetchSite" {
				r.Header.Set("Sec-Fetch-Site", "cross-site")
			}
			r.AddCookie(&http.Cookie{Name: browserClaimCookieName, Value: b.cookie})
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: b.session})
			w := httptest.NewRecorder()
			s.mux.ServeHTTP(w, r)
			if w.Code != 403 {
				t.Fatalf("%s/%s: %d", door, which, w.Code)
			}
		}
	}
	if claimBrowserCount(t, s, "demo_claim_ops") != 0 {
		t.Fatal("CSRF started claim")
	}
}

// H4-M11 review round 1: proof is used exactly as proved. A (legacy)
// mixed-case Keymail session's claim is refused, and is never lower-cased into
// the person sam@ — no row for that twin, and the flow stays unproved.
func TestDemoClaimBrowserRefusesANonCanonicalKeymailProof(t *testing.T) {
	s, _, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	b.login("Sam@example.com", MethodKeymail, true)
	a := claimAccount(t, s, 501, "Sam@example.com", RoleOwner)
	w := b.post("/demo/claim/select", url.Values{"accountId": {a.Sqid}})
	if w.Code == http.StatusSeeOther {
		t.Fatalf("a non-canonical Keymail proof claimed the demo: %d", w.Code)
	}
	var n int
	if err := s.store.db.QueryRow(`SELECT COUNT(*) FROM users WHERE address = 'sam@example.com'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("the proof was lower-cased into the person sam@example.com")
	}
	var person string
	if err := s.store.db.QueryRow(`SELECT person FROM demo_claim_flows`).Scan(&person); err != nil {
		t.Fatal(err)
	}
	if person != "" {
		t.Fatalf("flow proved for %q", person)
	}
}
