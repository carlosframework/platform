package console

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestDemoClaimBrowserFetchOrigin(t *testing.T) {
	js, err := staticFS.ReadFile("static/demo_claim.js")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(js), "no-referrer") {
		t.Error("fragment exchange suppresses the same-origin POST Origin")
	}
	s, _, _ := claimTestServer(t)
	r := httptest.NewRequest("POST", s.cfg.Origin+"/demo/claim/intent", nil)
	r.Header.Set("Origin", s.cfg.Origin)
	r.Header.Set("Referer", s.cfg.Origin+"/")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("Sec-Fetch-Mode", "same-origin")
	r.Header.Set("Sec-Fetch-Dest", "empty")
	if !s.demoClaimOrigin(r) {
		t.Error("same-origin fetch refused")
	}
	r.Header.Set("Origin", "null")
	if s.demoClaimOrigin(r) {
		t.Error("opaque origin accepted")
	}
}

func TestDemoClaimBrowserResultLifetime(t *testing.T) {
	s, _, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	b.login("shop@example.com", MethodEmail, true)
	hash, err := s.store.demoClaimBrowserHash(t.Context(), b.cookie, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// Reserve near the end of proof's lifetime without waiting fourteen minutes.
	proofExpiry := time.Now().Add(time.Minute).Unix()
	for _, q := range []string{`UPDATE demo_claim_flows SET expires_at=?`, `UPDATE demo_claim_browsers SET expires_at=?`} {
		if _, err = s.store.db.Exec(q, proofExpiry); err != nil {
			t.Fatal(err)
		}
	}
	w := b.post("/demo/claim/select", url.Values{"create": {"1"}})
	if w.Code != 303 {
		t.Fatalf("reserve: %d %s", w.Code, w.Body.String())
	}
	op, err := s.store.demoClaimOpForFlow(t.Context(), hash)
	if err != nil {
		t.Fatal(err)
	}
	// An email-link callback already proving this browser flow can still be
	// attaching its second-browser cookie when reservation changes the purpose.
	if !s.store.isDemoClaimBrowser(t.Context(), hash) {
		t.Error("reservation lost browser provenance for in-flight link completion")
	}
	// Recognizing browser provenance must not permit a second proof.
	f, err := s.store.demoClaimFlowByHash(t.Context(), hash, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.proveDemoClaim(t.Context(), f, MethodEmail, "other@example.com", "192.0.2.1", time.Now()); err == nil {
		t.Error("reserved browser flow allowed another identity proof")
	}
	deadline := time.Unix(op.SourceExpiresAt, 0).Add(24 * time.Hour)
	var expires int64
	if err = s.store.db.QueryRow(`SELECT expires_at FROM demo_claim_browsers WHERE hash=?`, hashToken(b.cookie)).Scan(&expires); err != nil {
		t.Fatal(err)
	}
	if expires != deadline.Unix() {
		t.Errorf("browser expires at %d, want result deadline %d", expires, deadline.Unix())
	}
	found := false
	for _, c := range w.Result().Cookies() {
		if c.Name == browserClaimCookieName {
			found = true
			if !c.Expires.Equal(deadline) || c.MaxAge <= 900 || !c.Secure || !c.HttpOnly || c.Path != "/demo/claim" || c.SameSite != http.SameSiteLaxMode {
				t.Errorf("status cookie: %+v", c)
			}
		}
	}
	if !found {
		t.Error("reservation did not extend browser cookie")
	}
	for _, path := range []string{"prove", "select"} {
		w = b.post("/demo/claim/"+path, url.Values{"email": {"shop@example.com"}, "create": {"1"}, "claimToken": {token}})
		if w.Code != 401 {
			t.Errorf("status cookie used for %s: %d", path, w.Code)
		}
	}
	if _, err = s.store.db.Exec(`UPDATE demo_claim_flows SET expires_at=1`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.store.db.Exec(`UPDATE demo_apps SET claim_token_hash=NULL`); err != nil {
		t.Fatal(err)
	}
	s.demoClaimTestEnabled = false
	for _, phase := range []string{"reserved", "committed", "done", "aborted"} {
		if _, err = s.store.db.Exec(`UPDATE demo_claim_ops SET phase=? WHERE id=?`, phase, op.ID); err != nil {
			t.Fatal(err)
		}
		w = b.request("GET", "/demo/claim", nil)
		if w.Code != 200 || strings.Contains(w.Body.String(), demoClaimIntentExpired) || strings.Contains(w.Body.String(), `action="/demo/claim/select"`) {
			t.Errorf("status after proof expiry (%s): %d %s", phase, w.Code, w.Body.String())
		}
		if phase == "done" && !strings.Contains(w.Body.String(), op.Target.Host) {
			t.Error("result missing")
		}
	}
	if got, err := s.store.demoClaimBrowserHash(t.Context(), b.cookie, deadline.Add(-time.Second)); err != nil || got != hash {
		t.Errorf("status lost before deadline: %s %v", got, err)
	}
	if _, err := s.store.demoClaimBrowserHash(t.Context(), b.cookie, deadline); err == nil {
		t.Error("status lives beyond result window")
	}
	if w := claimPost(s, "/api/demo/claims/select", map[string]string{"flowToken": b.cookie}); w.Code != 503 {
		t.Fatal("disabled agent gate changed")
	}
	s.demoClaimTestEnabled = true
	if w := claimPost(s, "/api/demo/claims/select", map[string]string{"flowToken": b.cookie}); w.Code != 401 {
		t.Fatal("browser cookie authorized agent")
	}
}

func TestDemoClaimBrowserReadableErrors(t *testing.T) {
	for _, which := range []string{"wrongCode", "csrf", "origin", "signupLimit", "expired", "invalidEmail"} {
		t.Run(which, func(t *testing.T) {
			s, m, token := claimTestServer(t)
			b := newClaimBrowser(t, s, token)
			form := url.Values{"code": {"999999"}}
			want, message := 401, demoClaimBadProof
			switch which {
			case "signupLimit":
				if w := b.post("/demo/claim/prove", url.Values{"email": {"shop@example.com"}}); w.Code != 303 {
					t.Fatal(w.Code)
				}
				code, _ := claimMail(t, s, m)
				form.Set("code", code)
				for i := 0; i < 20; i++ {
					s.limits.newPerson("192.0.2.1")
				}
				want, message = 429, demoClaimSignupBusy
			case "expired":
				if _, err := s.store.db.Exec(`UPDATE demo_claim_flows SET expires_at=1`); err != nil {
					t.Fatal(err)
				}
				message = demoClaimIntentExpired
			case "invalidEmail":
				form = url.Values{"email": {"bad"}}
				want, message = 400, demoClaimBadRequest
			case "csrf", "origin":
				want, message = 403, demoClaimWrongSite
			}
			form.Set("nonce", b.nonce)
			if which == "csrf" {
				form.Set("nonce", "wrong")
			}
			r := httptest.NewRequest("POST", "/demo/claim/prove", strings.NewReader(form.Encode()))
			r.RemoteAddr = "192.0.2.1:1234"
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", s.cfg.Origin)
			if which == "origin" {
				r.Header.Set("Origin", "https://other.example.com")
			}
			r.AddCookie(&http.Cookie{Name: browserClaimCookieName, Value: b.cookie})
			w := httptest.NewRecorder()
			s.mux.ServeHTTP(w, r)
			if w.Code != want || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") || !strings.Contains(w.Body.String(), message) || !strings.Contains(w.Body.String(), `href="/demo/claim"`) {
				t.Fatalf("error page: %d %s %s", w.Code, w.Header().Get("Content-Type"), w.Body.String())
			}
		})
	}
}

func TestDemoClaimBrowserCorrectEmail(t *testing.T) {
	s, m, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	if w := b.post("/demo/claim/prove", url.Values{"email": {"typo@example.com"}}); w.Code != 303 {
		t.Fatal(w.Code)
	}
	oldCode, oldLink := claimMail(t, s, m)
	oldHash, err := s.store.demoClaimBrowserHash(t.Context(), b.cookie, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	oldFlow, err := s.store.demoClaimFlowByHash(t.Context(), oldHash, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	w := b.post("/demo/claim/prove", url.Values{"email": {"shop@example.com"}})
	if w.Code != 303 {
		t.Fatalf("correct email: %d %s", w.Code, w.Body.String())
	}
	code, _ := claimMail(t, s, m)
	newHash, err := s.store.demoClaimBrowserHash(t.Context(), b.cookie, time.Now())
	if err != nil || newHash == oldHash {
		t.Fatalf("flow not replaced: %v", err)
	}
	f, err := s.store.demoClaimFlowByHash(t.Context(), newHash, time.Now())
	if err != nil || f.DemoID != oldFlow.DemoID || f.Lifetime != oldFlow.Lifetime || f.Generation != oldFlow.Generation || !f.ExpiresAt.Equal(oldFlow.ExpiresAt) || f.Address != "shop@example.com" {
		t.Fatalf("replacement binding: %+v %v", f, err)
	}
	if _, err = s.store.demoClaimFlowByHash(t.Context(), oldHash, time.Now()); err == nil {
		t.Error("old flow still live")
	}
	if _, err = s.proveDemoClaim(t.Context(), oldFlow, MethodEmail, oldFlow.Address, "192.0.2.1", time.Now()); err == nil {
		t.Error("in-flight old proof accepted after correction")
	}
	if _, ok := s.store.TakeEmailLink(oldLink, time.Now()); ok {
		t.Error("old link still live")
	}
	if code == oldCode {
		t.Fatal("random code collision; rerun")
	}
	if w = b.post("/demo/claim/prove", url.Values{"code": {oldCode}}); w.Code != 401 {
		t.Fatal("old code accepted")
	}
	if w = b.post("/demo/claim/prove", url.Values{"code": {code}}); w.Code != 303 || b.session == "" {
		t.Fatalf("new proof: %d", w.Code)
	}
}

func TestDemoClaimBrowserPickerPermission(t *testing.T) {
	s, _, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	b.login("shop@example.com", MethodEmail, true)
	allowed := claimAccount(t, s, 501, "shop@example.com", RoleMember)
	denied := claimAccount(t, s, 502, "shop@example.com", RoleMember)
	if _, err := s.store.db.Exec(`UPDATE memberships SET role='viewer' WHERE account_id=? AND address=?`, denied.ID, "shop@example.com"); err != nil {
		t.Fatal(err)
	}
	w := b.request("GET", "/demo/claim", nil)
	if !strings.Contains(w.Body.String(), `value="`+denied.Sqid+`" disabled`) || !strings.Contains(w.Body.String(), allowed.Sqid) {
		t.Error("picker must show the denied role disabled")
	}
	if w = b.post("/demo/claim/select", url.Values{"accountId": {denied.Sqid}}); w.Code != 404 {
		t.Fatal("forbidden membership accepted")
	}
	if _, err := s.store.db.Exec(`UPDATE memberships SET role='viewer' WHERE account_id=? AND address=?`, allowed.ID, "shop@example.com"); err != nil {
		t.Fatal(err)
	}
	w = b.request("GET", "/demo/claim", nil)
	if strings.Contains(w.Body.String(), `name="create"`) || strings.Contains(w.Body.String(), `action="/demo/claim/select"`) {
		t.Error("filtered memberships became a new-account confirmation")
	}
}

func TestContinueKeymailEmptyFlowNeutral(t *testing.T) {
	s, _, _ := claimTestServer(t)
	r := httptest.NewRequest("POST", "/auth/continue", nil)
	w := httptest.NewRecorder()
	s.continueKeymailSignin(w, r, "", "")
	if w.Code != 500 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") || !strings.Contains(w.Body.String(), "Could not start the sign-in flow.") {
		t.Fatalf("ordinary sign-in refusal: %d %s", w.Code, w.Body.String())
	}
}

func TestDemoClaimBrowserCorrectionLimits(t *testing.T) {
	for _, limit := range []string{"submit", "send"} {
		t.Run(limit, func(t *testing.T) {
			s, m, token := claimTestServer(t)
			b := newClaimBrowser(t, s, token)
			if w := b.post("/demo/claim/prove", url.Values{"email": {"typo@example.com"}}); w.Code != 303 {
				t.Fatal(w.Code)
			}
			_, oldLink := claimMail(t, s, m)
			oldHash, err := s.store.demoClaimBrowserHash(t.Context(), b.cookie, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			ip := s.clientIP(httptest.NewRequest("POST", "/demo/claim/prove", nil))
			if limit == "submit" {
				for i := 0; i < 40; i++ {
					s.limits.submit(ip)
				}
			} else if !s.limits.signinSend("shop@example.com", ip) {
				t.Fatal("could not consume shared send budget")
			}
			w := b.post("/demo/claim/prove", url.Values{"email": {"shop@example.com"}})
			if w.Code != 303 {
				t.Fatalf("limited correction: %d", w.Code)
			}
			hash, err := s.store.demoClaimBrowserHash(t.Context(), b.cookie, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if limit == "submit" {
				if hash != oldHash || claimBrowserCount(t, s, "demo_claim_flows") != 1 {
					t.Fatal("submission limit allowed replacement")
				}
			} else {
				if hash == oldHash {
					t.Fatal("send limit left typo bound")
				}
				if _, ok := s.store.TakeEmailLink(oldLink, time.Now()); ok {
					t.Fatal("send limit preserved old proof after correction")
				}
				// A withheld challenge must not be distinguishable from a sent one on the page.
				if w := b.request("GET", "/demo/claim", nil); !strings.Contains(w.Body.String(), "We sent a six-digit code to ") || !strings.Contains(w.Body.String(), `id="code"`) {
					t.Fatal("withheld challenge missing")
				}
			}
			if len(m.sentCopy()) != 1 {
				t.Fatal("correction bypassed shared mail limit")
			}
		})
	}
}

func TestDemoClaimBrowserKeymailCorrection(t *testing.T) {
	for _, limited := range []bool{false, true} {
		t.Run(map[bool]string{false: "correction", true: "submitCap"}[limited], func(t *testing.T) {
			s, m, token := claimTestServer(t)
			b := newClaimBrowser(t, s, token)
			if w := b.post("/demo/claim/prove", url.Values{"email": {"typo@example.com"}}); w.Code != 303 {
				t.Fatal(w.Code)
			}
			_, link := claimMail(t, s, m)
			hash, err := s.store.demoClaimBrowserHash(t.Context(), b.cookie, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			fk := newFakeKeymail(t, "actual@example.com")
			s.km = NewKeymail(fk.srv.URL, s.cfg.Origin)
			if limited {
				ip := s.clientIP(httptest.NewRequest("POST", "/demo/claim/prove", nil))
				for i := 0; i < 40; i++ {
					s.limits.submit(ip)
				}
			}
			w := b.post("/demo/claim/prove", url.Values{"email": {"typed@127.0.0.1"}})
			if w.Code != 303 || w.Header().Get("Location") != "/auth/signin?next=%2Fdemo%2Fclaim" || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("Keymail continuation: %d %s", w.Code, w.Header().Get("Location"))
			}
			after, err := s.store.demoClaimBrowserHash(t.Context(), b.cookie, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if limited {
				if after != hash {
					t.Fatal("submit cap allowed durable replacement")
				}
			} else {
				if after == hash {
					t.Fatal("Keymail correction retained old proof")
				}
				if _, ok := s.store.TakeEmailLink(link, time.Now()); ok {
					t.Fatal("old email proof survives Keymail correction")
				}
			}
			if len(m.sentCopy()) != 1 || claimBrowserCount(t, s, "demo_claim_ops") != 0 {
				t.Fatal("Keymail correction sent email or claimed")
			}
		})
	}
}
