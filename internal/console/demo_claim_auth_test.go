package console

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// claimTestServer returns the demo's claim code: the credential its claim
// link carries. claimTestDemo also returns the admission, whose
// Identity.Token is the update bearer.
func claimTestServer(t *testing.T) (*Server, *fakeConsoleMail, string) {
	t.Helper()
	s, m, in := claimTestDemo(t)
	return s, m, in.ClaimCode
}

func claimTestDemo(t *testing.T) (*Server, *fakeConsoleMail, DemoAdmission) {
	t.Helper()
	s := demoTestServer(t)
	s.demoClaimTestEnabled = true
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s.cfg.ReleasePub = pub
	s.cfg.Key = priv
	s.cfg.Origin = "https://console.example.com"
	m := &fakeConsoleMail{ready: true}
	s.consoleMail = m
	s.challengeSem = make(chan struct{}, challengeSendSlots)
	s.challengeSent = make(chan struct{}, 512)
	in := demoTestAdmission(t, s.cfg.Demo)
	if _, err := s.store.ReserveDemo(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	return s, m, in
}

func claimPost(s *Server, path string, fields map[string]string) *httptest.ResponseRecorder {
	b, _ := json.Marshal(fields)
	return claimRaw(s, path, string(b))
}
func claimRaw(s *Server, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.RemoteAddr = "192.0.2.10:1234"
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, r)
	return w
}
func claimStart(t *testing.T, s *Server, token, email, flow string) (string, *httptest.ResponseRecorder) {
	t.Helper()
	w := claimPost(s, "/api/demo/claims", map[string]string{"claimToken": token, "email": email, "flowToken": flow})
	var body struct {
		Flow string `json:"flowToken"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Flow, w
}

var claimCodeRE = regexp.MustCompile(`\b[0-9]{6}\b`)

func claimMail(t *testing.T, s *Server, m *fakeConsoleMail) (string, string) {
	t.Helper()
	select {
	case <-s.challengeSent:
	case <-time.After(10 * time.Second):
		t.Fatal("email did not finish")
	}
	sent := m.sentCopy()
	body := sent[len(sent)-1]
	code := claimCodeRE.FindString(body)
	link := signinLinkRe.FindStringSubmatch(body)
	if code == "" || len(link) != 2 {
		t.Fatalf("missing claim code/link: %q", body)
	}
	return code, link[1]
}
func claimVerify(s *Server, flow, code string) *httptest.ResponseRecorder {
	return claimPost(s, "/api/demo/claims/verify", map[string]string{"flowToken": flow, "code": code})
}
func claimNoProof(t *testing.T, s *Server, raw string) {
	t.Helper()
	var person, method string
	if err := s.store.db.QueryRowContext(t.Context(), `SELECT person,method FROM demo_claim_flows WHERE hash=?`, hashToken(raw)).Scan(&person, &method); err != nil {
		t.Fatal(err)
	}
	if person != "" || method != "" {
		t.Fatalf("unexpected proof: person=%q method=%q", person, method)
	}
}

func TestDemoClaimProofBinding(t *testing.T) {
	for _, which := range []string{"otherDemo", "otherFlow", "signinCode", "stepupCode", "oldResend"} {
		t.Run(which, func(t *testing.T) {
			s, m, token := claimTestServer(t)
			flow, w := claimStart(t, s, token, "shop@example.com", "")
			if w.Code != 202 {
				t.Fatalf("start %d: %s", w.Code, w.Body)
			}
			code, _ := claimMail(t, s, m)
			target := flow
			switch which {
			case "otherDemo", "otherFlow":
				otherToken := token
				if which == "otherDemo" {
					in := demoTestAdmission(t, s.cfg.Demo)
					if _, err := s.store.ReserveDemo(t.Context(), in); err != nil {
						t.Fatal(err)
					}
					otherToken = in.ClaimCode
				}
				target, _ = claimStart(t, s, otherToken, "shop@example.com", "")
			case "signinCode", "stepupCode":
				purpose := ChallengeSignIn
				if which == "stepupCode" {
					purpose = ChallengeStepUp
				}
				var err error
				_, code, err = s.store.CreateEmailChallenge(EmailChallenge{Purpose: purpose, Address: "shop@example.com", FlowHash: hashToken(flow), SessionHash: hashToken(flow)}, time.Now())
				if err != nil {
					t.Fatal(err)
				}
			case "oldResend":
				s.limits.now = func() time.Time { return time.Now().Add(61 * time.Second) }
				again, r := claimStart(t, s, token, "shop@example.com", flow)
				if r.Code != 202 || again != flow {
					t.Fatalf("resend %d", r.Code)
				}
				fresh, _ := claimMail(t, s, m)
				if fresh == code {
					t.Fatal("random code collision; rerun")
				}
			}
			if r := claimVerify(s, target, code); r.Code == 200 {
				t.Fatalf("foreign code accepted: %s", r.Body)
			}
			claimNoProof(t, s, target)
		})
	}
	t.Run("concurrentVerify", func(t *testing.T) {
		s, m, token := claimTestServer(t)
		flow, _ := claimStart(t, s, token, "shop@example.com", "")
		code, _ := claimMail(t, s, m)
		var successes atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 12; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if claimVerify(s, flow, code).Code == 202 {
					successes.Add(1)
				}
			}()
		}
		wg.Wait()
		if successes.Load() != 1 {
			t.Fatalf("proofs=%d", successes.Load())
		}
		f, err := s.store.demoClaimFlow(t.Context(), flow, time.Now())
		if err != nil || f.Person != "shop@example.com" || f.Method != MethodEmail {
			t.Fatalf("proof %+v %v", f, err)
		}
	})
	t.Run("resendBindingAndExpiry", func(t *testing.T) {
		s, m, token := claimTestServer(t)
		d, err := s.store.LookupDemoClaim(t.Context(), token)
		if err != nil {
			t.Fatal(err)
		}
		expiry := time.Now().Add(5 * time.Minute).Unix()
		if _, err = s.store.db.Exec(`UPDATE apps SET expires_at=? WHERE demo_id=?`, expiry, d.ID); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		flow, _ := claimStart(t, s, token, " Shop@Example.COM ", "")
		claimMail(t, s, m)
		f, err := s.store.demoClaimFlow(t.Context(), flow, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if f.ExpiresAt.After(start.Add(15*time.Minute)) || f.ExpiresAt.Unix() > expiry {
			t.Fatalf("expiry %v", f.ExpiresAt)
		}
		in := demoTestAdmission(t, s.cfg.Demo)
		if _, err = s.store.ReserveDemo(t.Context(), in); err != nil {
			t.Fatal(err)
		}
		for _, v := range []struct{ token, email string }{{in.ClaimCode, "shop@example.com"}, {token, "other@example.com"}} {
			_, r := claimStart(t, s, v.token, v.email, flow)
			if r.Code == 202 {
				t.Fatal("flow rebound")
			}
		}
		s.limits.now = func() time.Time { return time.Now().Add(61 * time.Second) }
		claimStart(t, s, token, "shop@example.com", flow)
		claimMail(t, s, m)
		after, err := s.store.demoClaimFlow(t.Context(), flow, time.Now())
		if err != nil || !after.ExpiresAt.Equal(f.ExpiresAt) {
			t.Fatalf("resend extended: %+v %v", after, err)
		}
		if _, err = s.store.demoClaimFlow(t.Context(), flow, f.ExpiresAt); err == nil {
			t.Fatal("flow live at expiry")
		}
	})
}

func TestDemoClaimEmailPrivacy(t *testing.T) {
	s, m, token := claimTestServer(t)
	flow, sent := claimStart(t, s, token, "shop@example.com", "")
	code, _ := claimMail(t, s, m)
	_, throttled := claimStart(t, s, token, "shop@example.com", flow)
	_, unknown := claimStart(t, s, token, "unknown@example.com", "")
	claimMail(t, s, m)
	shape := func(w *httptest.ResponseRecorder) string {
		var v map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		delete(v, "flowToken")
		delete(v, "expiresAt")
		b, _ := json.Marshal(v)
		return string(b)
	}
	for _, w := range []*httptest.ResponseRecorder{sent, throttled, unknown} {
		if w.Code != 202 || shape(w) != shape(sent) || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("privacy %d %s", w.Code, w.Body)
		}
	}
	if claimVerify(s, flow, code).Code != 202 {
		t.Fatal("throttled resend destroyed sent challenge")
	}
	t.Run("noMailer", func(t *testing.T) {
		s, m, token := claimTestServer(t)
		m.ready = false
		for i := 0; i < 31; i++ {
			_, w := claimStart(t, s, token, "shop@example.com", "")
			if w.Code != 503 {
				t.Fatalf("no mailer: %d", w.Code)
			}
		}
		if len(s.limits.globalSend) != 0 || len(m.sentCopy()) != 0 {
			t.Fatal("no mailer spent send limit")
		}
	})
	t.Run("discovery", func(t *testing.T) {
		s, m, token := claimTestServer(t)
		fx, _ := newEmailFixture(t, true)
		s.km = fx.srv.km
		_, w := claimStart(t, s, token, "shop@"+s.km.Host(), "")
		if w.Code != 200 || !strings.Contains(w.Body.String(), "browser_required") || strings.Contains(w.Body.String(), "flowToken") || len(m.sentCopy()) != 0 {
			t.Fatalf("Keymail: %d %s", w.Code, w.Body)
		}
		lookupAnswers(fx, "shop@example.com", 500)
		_, w = claimStart(t, s, token, "shop@example.com", "")
		if w.Code != 202 {
			t.Fatalf("lookup fallback %d", w.Code)
		}
		claimMail(t, s, m)
	})
}

func TestDemoClaimSharedLimits(t *testing.T) {
	for _, cap := range []string{"submit", "hour", "day", "ip", "global", "gap"} {
		t.Run(cap, func(t *testing.T) {
			s, m, token := claimTestServer(t)
			now := time.Now()
			s.limits.now = func() time.Time { return now }
			addr, ip := "shop@example.com", "192.0.2.10"
			switch cap {
			case "submit":
				for i := 0; i < 30; i++ {
					if !s.limits.submit(ip) {
						t.Fatal("early submit refusal")
					}
				}
			case "hour":
				for i := 0; i < 5; i++ {
					now = now.Add(time.Minute)
					if !s.limits.signinSend(addr, ip) {
						t.Fatal("early hour refusal")
					}
				}
				now = now.Add(time.Minute)
			case "day":
				for i := 0; i < 20; i++ {
					now = now.Add(61 * time.Minute)
					if !s.limits.signinSend(addr, ip) {
						t.Fatal("early day refusal")
					}
				}
				now = now.Add(61 * time.Minute)
			case "ip":
				for i := 0; i < 10; i++ {
					if !s.limits.signinSend(fmt.Sprintf("shop%d@example.com", i), ip) {
						t.Fatal("early IP refusal")
					}
				}
			case "global":
				for i := 0; i < 200; i++ {
					if !s.limits.signinSend(fmt.Sprintf("shop%d@example.com", i), fmt.Sprint(i)) {
						t.Fatal("early global refusal")
					}
				}
			case "gap":
				if !s.limits.signinSend(addr, ip) {
					t.Fatal("first send refused")
				}
				now = now.Add(59 * time.Second)
			}
			flow, w := claimStart(t, s, token, addr, "")
			if w.Code != 202 || len(m.sentCopy()) != 0 {
				t.Fatalf("limit %d %s", w.Code, w.Body)
			}
			if cap == "submit" {
				var n int
				if err := s.store.db.QueryRow(`SELECT count(*) FROM demo_claim_flows`).Scan(&n); err != nil || n != 0 {
					t.Fatalf("submission cap wrote flows: %d %v", n, err)
				}
			}
			if cap != "submit" {
				if _, ok := s.store.LiveEmailChallenge(ChallengeDemoClaim, hashToken(flow), time.Now()); !ok {
					t.Fatal("no held unsent challenge")
				}
			}
		})
	}
	for _, cap := range []string{"challenge", "address", "ip"} {
		t.Run("guess_"+cap, func(t *testing.T) {
			s, m, token := claimTestServer(t)
			flow, _ := claimStart(t, s, token, "shop@example.com", "")
			code, _ := claimMail(t, s, m)
			switch cap {
			case "challenge":
				for i := 0; i < 5; i++ {
					if claimVerify(s, flow, "wrong").Code == 200 {
						t.Fatal("bad code worked")
					}
				}
			case "address":
				for i := 0; i < 10; i++ {
					done, ok := s.limits.reserveGuess("shop@example.com", "other-ip")
					if !ok {
						t.Fatal("early guess refusal")
					}
					done(false)
				}
			case "ip":
				for i := 0; i < 30; i++ {
					done, ok := s.limits.reserveGuess(fmt.Sprintf("shop%d@example.com", i), "192.0.2.10")
					if !ok {
						t.Fatal("early IP guess refusal")
					}
					done(false)
				}
			}
			if claimVerify(s, flow, code).Code == 202 {
				t.Fatal("guess limit bypassed")
			}
			claimNoProof(t, s, flow)
		})
	}
	t.Run("claimChargesSignin", func(t *testing.T) {
		s, m, token := claimTestServer(t)
		claimStart(t, s, token, "shop@example.com", "")
		claimMail(t, s, m)
		if s.limits.signinSend("shop@example.com", "other-ip") {
			t.Fatal("claim did not share send window")
		}
		if s.limits.submits.count("192.0.2.10", time.Now().Add(-time.Hour)) != 1 {
			t.Fatal("claim did not charge submission")
		}
	})
}

func TestDemoClaimProofHTTP(t *testing.T) {
	s, m, token := claimTestServer(t)
	for _, body := range []string{`{`, `null`, `{"email":"a","email":"b"}`, `{"EMAIL":"a"}`, `{"email":null}`, `{"email":"a","unknown":"x"}`, `{} {}`, `{"email":"` + strings.Repeat("x", 4096) + `"}`} {
		if w := claimRaw(s, "/api/demo/claims", body); w.Code != 400 {
			t.Fatalf("strict JSON %d for %.100s", w.Code, body)
		}
	}
	flow, _ := claimStart(t, s, token, "shop@example.com", "")
	code, _ := claimMail(t, s, m)
	for _, origin := range []string{"https://foreign.example.com", "http://console.example.com", "null"} {
		b, _ := json.Marshal(map[string]string{"flowToken": flow, "code": code})
		r := httptest.NewRequest("POST", "/api/demo/claims/verify", strings.NewReader(string(b)))
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		if w.Code != 403 || w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("origin %s: %d", origin, w.Code)
		}
	}
	r := httptest.NewRequest("GET", "/api/demo/claims/status", nil)
	r.AddCookie(&http.Cookie{Name: flowCookie, Value: flow})
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatalf("cookie authority %d", w.Code)
	}
	s.demoClaimTestEnabled = false
	if w = claimVerify(s, flow, code); w.Code != 503 || !strings.Contains(w.Body.String(), "unavailable") {
		t.Fatalf("gate %d %s", w.Code, w.Body)
	}
}

func TestDemoClaimEmailLink(t *testing.T) {
	s, m, token := claimTestServer(t)
	flow, _ := claimStart(t, s, token, "shop@example.com", "")
	_, link := claimMail(t, s, m)
	w := httptest.NewRecorder()
	getLink := httptest.NewRequest("GET", "/auth/email/link?t="+link, nil)
	getLink.Header.Set("Sec-Fetch-Site", "cross-site")
	s.handleEmailLinkPage(w, getLink)
	if w.Code != 200 {
		t.Fatalf("link GET %d", w.Code)
	}
	if _, ok := s.store.PeekEmailLink(link, time.Now()); !ok {
		t.Fatal("GET spent link")
	}
	var nonce *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == linkConfirmCookie {
			nonce = c
		}
	}
	if nonce == nil {
		t.Fatal("no nonce")
	}
	form := url.Values{"t": {link}, "nonce": {nonce.Value}}
	post := func(origin string, cookie bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/auth/email/link", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
		if cookie {
			r.AddCookie(nonce)
		}
		w := httptest.NewRecorder()
		s.handleEmailLink(w, r)
		return w
	}
	if post(s.cfg.Origin, false).Code != 403 || post("https://foreign.example.com", true).Code != 403 {
		t.Fatal("link CSRF bypass")
	}
	claimNoProof(t, s, flow)
	w = post(s.cfg.Origin, true)
	if w.Code != 200 {
		t.Fatalf("link POST %d %s", w.Code, w.Body)
	}
	f, err := s.store.demoClaimFlow(t.Context(), flow, time.Now())
	if err != nil || f.Person == "" {
		t.Fatalf("no link proof %+v %v", f, err)
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookie {
			t.Fatal("claim signed in")
		}
	}
}

func TestDemoClaimProofStatusAndSelection(t *testing.T) {
	s, m, token := claimTestServer(t)
	flow, _ := claimStart(t, s, token, "shop@example.com", "")
	code, _ := claimMail(t, s, m)
	status := func(auth string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/api/demo/claims/status", nil)
		r.Header.Set("Authorization", auth)
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		return w
	}
	for _, bearer := range []string{"Bearer " + token, "Basic " + flow, "Bearer " + flow + "=", "Bearer invalid"} {
		if status(bearer).Code != 401 {
			t.Fatal("invalid status authority")
		}
	}
	if w := status("Bearer " + flow); w.Code != 200 || !strings.Contains(w.Body.String(), "email_required") {
		t.Fatalf("unproved status %d %s", w.Code, w.Body)
	}
	if claimVerify(s, flow, code).Code != 202 {
		t.Fatal("verify failed")
	}
	if w := status("Bearer " + flow); w.Code != 202 || !strings.Contains(w.Body.String(), "claiming") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("proved status %d %s", w.Code, w.Body)
	}
	w := claimPost(s, "/api/demo/claims/select", map[string]string{"flowToken": flow, "accountId": "shop"})
	if w.Code != 404 {
		t.Fatalf("foreign selection %d %s", w.Code, w.Body)
	}
	for _, path := range []string{"/api/demo/claims", "/api/demo/claims/verify", "/api/demo/claims/select", "/api/demo/claims/status"} {
		s.demoClaimTestEnabled = false
		if path == "/api/demo/claims/status" {
			w = status("Bearer " + flow)
		} else {
			w = claimRaw(s, path, "{}")
		}
		want := 503
		if path == "/api/demo/claims/status" {
			want = 202
		}
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("disabled %s: %d", path, w.Code)
		}
	}
}
