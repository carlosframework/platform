package console

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// The stub drives the browser redirect as well as the server-side exchange.
func claimStepUpStub(t *testing.T, s *Server) *fakeKeymail {
	t.Helper()
	fk := newFakeKeymail(t, "claimant@example.com")
	original := fk.srv.Config.Handler
	fk.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/authorize" {
			original.ServeHTTP(w, r)
			return
		}
		q := r.URL.Query()
		fk.mu.Lock()
		fk.challenge, fk.expectCode, fk.authTime = q.Get("code_challenge"), "claim-stepup", time.Now()
		fk.mu.Unlock()
		http.Redirect(w, r, q.Get("redirect_uri")+"?code=claim-stepup&state="+url.QueryEscape(q.Get("state")), 303)
	})
	s.km = NewKeymail(fk.srv.URL, s.cfg.Origin)
	s.km.SetSigningKey(testSigningKey(t))
	s.registerRoute(routeDecl{Pattern: "GET /auth/stepup/callback"}, s.handleStepUpCallback)
	s.registerRoute(routeDecl{Pattern: "POST /auth/email/stepup/code"}, s.handleStepUpEmailCode)
	return fk
}

func claimFinishKeymail(t *testing.T, b *claimBrowser, location string) *httptest.ResponseRecorder {
	t.Helper()
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := c.Get(location)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 303 {
		t.Fatalf("stub: %d", response.StatusCode)
	}
	callback, err := url.Parse(response.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return b.request("GET", callback.RequestURI(), nil)
}

func TestDemoClaimSelectStepUpRoundTrip(t *testing.T) {
	for _, method := range []string{MethodKeymail, MethodEmail} {
		t.Run(method, func(t *testing.T) {
			s, m, token := claimTestServer(t)
			fk := claimStepUpStub(t, s)
			b := newClaimBrowser(t, s, token)
			b.login("claimant@example.com", method, false)
			claimAccount(t, s, 501, "claimant@example.com", RoleOwner)
			a := claimAccount(t, s, 502, "claimant@example.com", RoleOwner)
			page := b.request("GET", "/demo/claim", nil)
			if !strings.Contains(page.Header().Get("Content-Security-Policy"), "form-action 'self' "+fk.srv.URL+";") {
				t.Error("rendered page CSP does not allow the configured step-up origin")
			}
			w := b.post("/demo/claim/select", url.Values{"accountId": {a.Sqid}})
			if claimBrowserCount(t, s, "demo_claim_ops") != 0 || claimBrowserCount(t, s, "pending_actions") != 1 {
				t.Fatal("select did not stop at step-up")
			}
			if method == MethodKeymail {
				if w.Code != 303 {
					t.Fatalf("step-up: %d %s", w.Code, w.Body)
				}
				w = claimFinishKeymail(t, b, w.Header().Get("Location"))
			} else {
				code, _ := claimMail(t, s, m)
				w = b.request("POST", "/auth/email/stepup/code", url.Values{"code": {code}})
			}
			if w.Code != 303 || w.Header().Get("Location") != "/demo/claim" {
				t.Fatalf("resume: %d %s", w.Code, w.Body)
			}
			if claimBrowserCount(t, s, "pending_actions") != 0 || claimBrowserCount(t, s, "demo_claim_ops") != 0 {
				t.Fatal("resume must consume stash without claiming")
			}
			w = b.request("GET", "/demo/claim", nil)
			if !strings.Contains(w.Body.String(), `data-auto-submit`) || !strings.Contains(w.Body.String(), `<input type="hidden" name="accountId" value="`+a.Sqid+`">`) {
				t.Fatalf("selected account was not resumed: %s", w.Body)
			}
			// The first paint of a resumed choice is the progress view: no
			// account list flashes up before the script posts the choice.
			body := w.Body.String()
			for _, banned := range []string{`type="radio"`, `class="claim-card"`, demoClaimUX24, `id="claim-accounts"`, demoClaimIdentityLabel} {
				if strings.Contains(body, banned) {
					t.Errorf("auto-submit first paint shows the account list (%q)", banned)
				}
			}
			if !strings.Contains(body, `<div id="claim-progress" data-stage="0" data-pending`) || !strings.Contains(body, `<h1 id="claim-heading" tabindex="-1">`+demoClaimPageTitle+`</h1>`) || !strings.Contains(body, "<noscript><button type=\"submit\">") {
				t.Errorf("auto-submit first paint is not the progress view with a no-script button: %s", body)
			}
			if claimBrowserCount(t, s, "demo_claim_ops") != 0 {
				t.Fatal("GET claimed")
			}
			if w = b.post("/demo/claim/select", url.Values{"accountId": {a.Sqid}}); w.Code != 303 {
				t.Fatalf("auto POST: %d %s", w.Code, w.Body)
			}
			if claimBrowserCount(t, s, "demo_claim_ops") != 1 {
				t.Fatal("want exactly one reservation")
			}
			hash, err := s.store.demoClaimBrowserHash(t.Context(), b.cookie, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			op, err := s.store.demoClaimOpForFlow(t.Context(), hash)
			if err != nil || op.Target.Sqid != a.Sqid {
				t.Fatalf("wrong destination: %+v %v", op, err)
			}
			w = b.request("GET", "/demo/claim", nil)
			if !strings.Contains(w.Body.String(), demoClaimCopying) {
				t.Fatal("no claiming state")
			}
			// Reload or back after the automatic post renders the claim's
			// progress, never the resumed choice again: nothing replays it.
			if strings.Contains(w.Body.String(), "data-auto-submit") || strings.Contains(w.Body.String(), "data-pending") {
				t.Fatal("a reload after the automatic post would post the choice again")
			}
			b.post("/demo/claim/select", url.Values{"accountId": {a.Sqid}})
			if claimBrowserCount(t, s, "demo_claim_ops") != 1 {
				t.Fatal("duplicate reservation")
			}
		})
	}
}

func claimResumeSelection(t *testing.T, b *claimBrowser, form url.Values) *http.Cookie {
	t.Helper()
	form.Set("nonce", b.nonce)
	r := httptest.NewRequest("GET", "/auth/stepup/callback", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: b.session})
	w := httptest.NewRecorder()
	b.s.resume(w, r, &pendingAction{Method: "POST", Path: "/demo/claim/select", Form: form.Encode()})
	for _, c := range w.Result().Cookies() {
		if c.Path == "/demo/claim" {
			if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.MaxAge != 120 || strings.Contains(c.Value, b.session) {
				t.Fatalf("unsafe selection cookie: %+v", c)
			}
			b.cookies[c.Name] = c
			return c
		}
	}
	t.Fatal("resume did not set a selection cookie")
	return nil
}

func TestDemoClaimSelectStepUpWrongDemo(t *testing.T) {
	for _, afterMarker := range []bool{false, true} {
		name := "beforeCallback"
		if afterMarker {
			name = "afterMarker"
		}
		t.Run(name, func(t *testing.T) {
			s, _, tokenA := claimTestServer(t)
			claimStepUpStub(t, s)
			inB := demoTestAdmission(t, s.cfg.Demo)
			if _, err := s.store.ReserveDemo(t.Context(), inB); err != nil {
				t.Fatal(err)
			}
			b := newClaimBrowser(t, s, tokenA)
			b.login("claimant@example.com", MethodKeymail, false)
			a := claimAccount(t, s, 501, "claimant@example.com", RoleOwner)
			b.request("GET", "/demo/claim", nil)
			staleNonce := b.nonce
			w := b.post("/demo/claim/select", url.Values{"accountId": {a.Sqid}})
			if w.Code != 303 || claimBrowserCount(t, s, "pending_actions") != 1 || claimBrowserCount(t, s, "demo_claim_ops") != 0 {
				t.Fatalf("demo A did not stop at step-up: %d", w.Code)
			}
			callback := w.Header().Get("Location")
			finish := func() {
				t.Helper()
				w := claimFinishKeymail(t, b, callback)
				if w.Code != 303 || w.Header().Get("Location") != "/demo/claim" || claimBrowserCount(t, s, "pending_actions") != 0 {
					t.Fatalf("step-up callback: %d %s", w.Code, w.Header().Get("Location"))
				}
			}
			if afterMarker {
				finish()
				w := b.request("GET", "/demo/claim", nil)
				if !strings.Contains(w.Body.String(), "data-auto-submit") {
					t.Fatal("demo A selection did not render its marker")
				}
				staleNonce = b.nonce
			}
			if w := b.post("/demo/claim/intent", url.Values{"claimToken": {inB.Identity.Token}}); w.Code != 303 {
				t.Fatalf("demo B intent: %d %s", w.Code, w.Body)
			}
			if !afterMarker {
				finish()
			}
			w = b.request("GET", "/demo/claim", nil)
			if w.Code != 200 || strings.Contains(w.Body.String(), "data-auto-submit") || !strings.Contains(w.Body.String(), `action="/demo/claim/select"`) {
				t.Fatal("demo B must retain the manual form without an auto-submit marker")
			}
			hash, err := s.store.demoClaimBrowserHash(t.Context(), b.cookie, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			flow, err := s.store.demoClaimFlowByHash(t.Context(), hash, time.Now())
			demoB, lookupErr := s.store.LookupDemoToken(t.Context(), inB.Identity.Token)
			if err != nil || lookupErr != nil || flow.DemoID != demoB.ID || b.nonce == staleNonce {
				t.Fatalf("manual form is not bound to demo B: %+v %v %v", flow, err, lookupErr)
			}
			if claimBrowserCount(t, s, "demo_claim_ops") != 0 {
				t.Fatal("switching demos or rendering reserved a claim")
			}
			if afterMarker {
				w = b.request("POST", "/demo/claim/select", url.Values{"accountId": {a.Sqid}, "nonce": {staleNonce}, "csrf": {b.session}})
				if w.Code != 403 || !strings.Contains(w.Body.String(), demoClaimWrongSite) || claimBrowserCount(t, s, "demo_claim_ops") != 0 {
					t.Fatalf("stale demo A form was not refused: %d", w.Code)
				}
			}
		})
	}
}

func TestDemoClaimResumedSelectionGates(t *testing.T) {
	for _, which := range []string{"absent", "forged", "otherSession", "expired", "otherFlow", "removedAccount", "demotedAccount", "newMembership", "valid", "create", "csrf", "nonce", "staleAuth"} {
		t.Run(which, func(t *testing.T) {
			s, _, token := claimTestServer(t)
			fk := claimStepUpStub(t, s)
			b := newClaimBrowser(t, s, token)
			b.login("claimant@example.com", MethodKeymail, true)
			form := url.Values{"create": {"1"}}
			if which != "create" && which != "newMembership" {
				a := claimAccount(t, s, 501, "claimant@example.com", RoleOwner)
				form = url.Values{"accountId": {a.Sqid}}
			}
			b.request("GET", "/demo/claim", nil)
			if which != "absent" {
				c := claimResumeSelection(t, b, form)
				switch which {
				case "forged":
					c.Value += "tampered"
				case "otherSession":
					b.login("claimant@example.com", MethodKeymail, true)
					b.cookies[c.Name] = c
				case "expired":
					c.Value = s.demoClaimSelectionValue(b.session, form, time.Now().Add(-3*time.Minute))
				case "otherFlow":
					other := newClaimBrowser(t, s, token)
					b.cookie = other.cookie
				case "demotedAccount":
					if _, err := s.store.db.Exec(`UPDATE memberships SET role=? WHERE account_id=501`, "viewer"); err != nil {
						t.Fatal(err)
					}
				case "newMembership":
					claimAccount(t, s, 502, "claimant@example.com", RoleOwner)
				case "removedAccount":
					// Preserve a different choice so the stale account cannot become create=1.
					claimAccount(t, s, 502, "claimant@example.com", RoleOwner)
					if _, err := s.store.db.Exec(`DELETE FROM memberships WHERE account_id=501`); err != nil {
						t.Fatal(err)
					}
				}
			}
			w := b.request("GET", "/demo/claim", nil)
			auto := strings.Contains(w.Body.String(), "data-auto-submit")
			want := which == "valid" || which == "create" || which == "csrf" || which == "nonce" || which == "staleAuth"
			if auto != want {
				t.Fatalf("auto-submit=%v want %v", auto, want)
			}
			if claimBrowserCount(t, s, "demo_claim_ops") != 0 {
				t.Fatal("GET reserved")
			}
			var proved int
			if err := s.store.db.QueryRow(`SELECT count(*) FROM demo_claim_flows WHERE person!=''`).Scan(&proved); err != nil || proved != 0 {
				t.Fatal("GET proved identity", err)
			}
			if strings.Contains(b.request("GET", "/demo/claim", nil).Body.String(), "data-auto-submit") {
				t.Fatal("reload replayed selection after cookie clear")
			}
			switch which {
			case "create":
				if w := b.post("/demo/claim/select", form); w.Code != 303 || claimBrowserCount(t, s, "demo_claim_ops") != 1 {
					t.Fatalf("resumed create: %d %s", w.Code, w.Body)
				}
			case "csrf", "nonce":
				form.Set("nonce", b.nonce)
				form.Set("csrf", b.session)
				form.Del(which)
				if w := b.request("POST", "/demo/claim/select", form); w.Code != 403 {
					t.Fatalf("missing %s: %d", which, w.Code)
				}
			case "removedAccount", "demotedAccount", "newMembership":
				if w := b.post("/demo/claim/select", form); w.Code != 404 {
					t.Fatalf("removed account: %d", w.Code)
				}
			case "staleAuth":
				if err := s.store.ClearStepUp(b.session); err != nil {
					t.Fatal(err)
				}
				w := b.post("/demo/claim/select", form)
				if w.Code != 303 || !strings.HasPrefix(w.Header().Get("Location"), fk.srv.URL) {
					t.Fatalf("stale auto POST skipped step-up: %d", w.Code)
				}
				if strings.Contains(b.request("GET", "/demo/claim", nil).Body.String(), "data-auto-submit") {
					t.Fatal("automatic retry loop")
				}
				if claimBrowserCount(t, s, "pending_actions") != 1 {
					t.Fatal("wrong repeated step-up count")
				}
			}
		})
	}
}

func TestDemoClaimResumedSelectionCopiedCookieReplay(t *testing.T) {
	s, _, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	b.login("claimant@example.com", MethodKeymail, true)
	a := claimAccount(t, s, 501, "claimant@example.com", RoleOwner)
	c := claimResumeSelection(t, b, url.Values{"accountId": {a.Sqid}})
	if !strings.Contains(b.request("GET", "/demo/claim", nil).Body.String(), "data-auto-submit") {
		t.Fatal("first use did not resume")
	}
	b.cookies[c.Name] = c
	if strings.Contains(b.request("GET", "/demo/claim", nil).Body.String(), "data-auto-submit") {
		t.Fatal("copied cookie replayed after clear")
	}
	if claimBrowserCount(t, s, "demo_claim_ops") != 0 {
		t.Fatal("GET reserved")
	}
}

func TestDemoClaimResumedSelectionConcurrentGET(t *testing.T) {
	s, _, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	b.login("claimant@example.com", MethodKeymail, true)
	a := claimAccount(t, s, 501, "claimant@example.com", RoleOwner)
	c := claimResumeSelection(t, b, url.Values{"accountId": {a.Sqid}})
	results := make(chan bool, 2)
	for i := 0; i < 2; i++ {
		go func() {
			r := httptest.NewRequest("GET", "/demo/claim", nil)
			r.AddCookie(c)
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: b.session})
			r.AddCookie(&http.Cookie{Name: demoClaimBrowserCookie, Value: b.cookie})
			w := httptest.NewRecorder()
			s.mux.ServeHTTP(w, r)
			results <- strings.Contains(w.Body.String(), "data-auto-submit")
		}()
	}
	n := 0
	for i := 0; i < 2; i++ {
		if <-results {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("concurrent GETs resumed %d times", n)
	}
	if claimBrowserCount(t, s, "demo_claim_ops") != 0 {
		t.Fatal("GET reserved")
	}
}
