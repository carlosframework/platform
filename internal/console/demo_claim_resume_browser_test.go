package console

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestDemoClaimSelectStepUpHeadless(t *testing.T) {
	chromium, err := exec.LookPath("chromium")
	if err != nil {
		t.Skip("no installed headless Chromium")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no installed node")
	}
	s, _, token := claimTestServer(t)
	fk := claimStepUpStub(t, s)
	s.registerRoute("GET /static/{hash}/{file...}", s.handleStatic)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/auth/") {
			if _, err := r.Cookie(browserClaimCookieName); err == nil {
				t.Error("claim cookie reached auth path")
			}
		}
		if r.URL.Query().Get("csp") == "before" {
			rec := httptest.NewRecorder()
			s.mux.ServeHTTP(rec, r)
			for k, v := range rec.Header() {
				w.Header()[k] = v
			}
			w.Header().Set("Content-Security-Policy", strings.ReplaceAll(w.Header().Get("Content-Security-Policy"), "form-action 'self' "+fk.srv.URL, "form-action 'self'"))
			w.WriteHeader(rec.Code)
			w.Write(rec.Body.Bytes())
			return
		}
		s.mux.ServeHTTP(w, r)
	}))
	defer ts.Close()
	s.cfg.Origin = ts.URL
	s.km.origin = ts.URL
	b := newClaimBrowser(t, s, token)
	b.login("claimant@example.com", MethodKeymail, false)
	claimAccount(t, s, 501, "claimant@example.com", RoleOwner)
	a := claimAccount(t, s, 502, "claimant@example.com", RoleOwner)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "testdata/demo_claim_resume_browser.mjs", chromium, t.TempDir(), ts.URL, b.session, b.cookie, a.Sqid, os.Getenv("CARLOS_DEMO_CLAIM_SCREENSHOTS"))
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("headless: %v %s", err, output)
	}
	t.Log(strings.TrimSpace(string(output)))
	if claimBrowserCount(t, s, "demo_claim_ops") != 1 {
		t.Fatal("JS did not reserve exactly one operation")
	}
	hash, err := s.store.demoClaimBrowserHash(t.Context(), b.cookie, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	op, err := s.store.demoClaimOpForFlow(t.Context(), hash)
	if err != nil || op.Target.Sqid != a.Sqid {
		t.Fatalf("wrong browser destination: %+v %v", op, err)
	}
}
