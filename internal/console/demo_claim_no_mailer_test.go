package console

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

func claimNoMailerServer(t *testing.T) (*Server, string) {
	t.Helper()
	s, _, token := claimTestServer(t)
	claimActivationFixture(t, s)
	s.consoleMail = nil
	fk := newFakeKeymail(t, "shop@example.com")
	fk.mu.Lock()
	fk.lookupStatus["shop@example.com"] = 404
	fk.mu.Unlock()
	s.km = NewKeymail(fk.srv.URL, s.cfg.Origin)
	return s, token
}

func claimNoSendBudget(t *testing.T, s *Server) {
	t.Helper()
	s.limits.mu.Lock()
	defer s.limits.mu.Unlock()
	if len(s.limits.addrSends.hits) != 0 || len(s.limits.ipSends.hits) != 0 || len(s.limits.globalSend) != 0 {
		t.Fatal("claim start changed shared send-limit state")
	}
}

func TestDemoClaimEmailNoMailer(t *testing.T) {
	s, token := claimNoMailerServer(t)
	claimNoSendBudget(t, s)
	for range 31 {
		_, w := claimStart(t, s, token, "shop@example.com", "")
		var reply struct{ Error string }
		if w.Code != 503 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Error != demoClaimUnavailable {
			t.Fatalf("no mailer: %d %s", w.Code, w.Body)
		}
		claimNoSendBudget(t, s)
	}
	if claimBrowserCount(t, s, "demo_claim_flows") != 0 {
		t.Fatal("unavailable email start created a flow")
	}
	_, w := claimStart(t, s, token, "shop@"+s.km.Host(), "")
	var reply struct{ State, ClaimURL string }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.State != "browser_required" || reply.ClaimURL != s.cfg.Origin+"/demo/claim#"+token {
		t.Fatalf("Keymail without mailer: %d %s", w.Code, w.Body)
	}
	claimNoSendBudget(t, s)
}

func TestDemoClaimBrowserNoMailer(t *testing.T) {
	s, token := claimNoMailerServer(t)
	b := newClaimBrowser(t, s, token)
	claimNoSendBudget(t, s)
	for range 31 {
		w := b.post("/demo/claim/prove", url.Values{"email": {"shop@example.com"}})
		if w.Code != 503 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") || !strings.Contains(w.Body.String(), `<p role="alert">`+demoClaimUnavailable+`</p>`) {
			t.Fatalf("no mailer: %d %s", w.Code, w.Body)
		}
		claimNoSendBudget(t, s)
	}
	w := b.post("/demo/claim/prove", url.Values{"email": {"shop@" + s.km.Host()}})
	if w.Code != 303 || w.Header().Get("Location") != "/auth/signin?next=%2Fdemo%2Fclaim" {
		t.Fatalf("Keymail without mailer: %d %s", w.Code, w.Body)
	}
	claimNoSendBudget(t, s)
}
