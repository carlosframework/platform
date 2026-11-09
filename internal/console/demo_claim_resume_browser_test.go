package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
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
	s.registerRoute(routeDecl{Pattern: "GET /static/{hash}/{file...}"}, s.handleStatic)
	var polls, mode atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/demo/claim" && r.URL.Query().Has("testProgress") {
			polls.Store(0)
			mode.Store(1)
			if r.URL.Query().Get("testProgress") == "abort" {
				mode.Store(2)
			}
			phase := "copying"
			if r.URL.Query().Get("testProgress") == "stopping" {
				mode.Store(3)
				phase = "verifying"
			}
			if r.URL.Query().Get("testProgress") == "unknown" {
				mode.Store(4)
				phase = "future-phase"
			}
			if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET phase=?`, phase); err != nil {
				t.Error(err)
			}
		}
		if r.URL.Path == "/demo/claim/status" {
			n := polls.Add(1)
			if mode.Load() == 1 {
				if n%2 == 1 {
					jsonError(w, 503, demoClaimUnavailable)
				} else {
					demoClaimReply(w, 200, map[string]any{"state": "<img src=x onerror=alert(1)>", "step": 2})
				}
				return
			}
			phase := "verifying"
			if n >= 4 {
				phase = "done"
			}
			if mode.Load() == 3 {
				phase = "aborting"
				if n >= 3 {
					phase = "aborted"
				}
			}
			if mode.Load() == 4 {
				phase = "future-phase"
			}
			if mode.Load() == 2 {
				phase = "aborted"
			}
			if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET phase=?`, phase); err != nil {
				t.Error(err)
			}
			if phase == "done" {
				stampSourcePageFixture(t, s)
			}
		}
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
	first := claimAccount(t, s, 501, "claimant@example.com", RoleOwner)
	if _, err := s.store.db.Exec(`UPDATE accounts SET name='Shop team' WHERE id=?`, first.ID); err != nil {
		t.Fatal(err)
	}
	claimChoiceAccount(t, s, 503, "claimant@example.com", "viewer")
	a := claimAccount(t, s, 502, "claimant@example.com", RoleOwner)
	if _, err := s.store.db.Exec(`UPDATE accounts SET name='Personal projects' WHERE id=?`, a.ID); err != nil {
		t.Fatal(err)
	}
	s.cfg.PlanCatalog = examplePlanCatalog(t)
	if _, err := s.store.SetAccountPlan(a.ID, "personal", nil, 0, PlanSourceSponsored, nil, "test", "ops@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}

	// A second real flow renders the one-account state without changing the
	// multi-account flow used for the keyboard and fresh-auth round trip.
	single, _, singleToken := claimTestServer(t)
	single.registerRoute(routeDecl{Pattern: "GET /static/{hash}/{file...}"}, single.handleStatic)
	singleServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("long") {
			if _, err := single.store.db.Exec(`UPDATE accounts SET name=? WHERE id=601`, strings.Repeat("LongAccountName", 10)); err != nil {
				t.Error(err)
			}
			claimAccount(t, single, 602, "shop@example.com", RoleOwner)
			host := strings.Repeat("long-demo-", 6) + "." + strings.Repeat("long-domain-", 5) + ".example.com"
			if _, err := single.store.db.Exec(`UPDATE demo_apps SET host=?`, host); err != nil {
				t.Error(err)
			}
		}
		single.mux.ServeHTTP(w, r)
	}))
	defer singleServer.Close()
	single.cfg.Origin = singleServer.URL
	one := newClaimBrowser(t, single, singleToken)
	one.login("shop@example.com", MethodEmail, true)
	claimAccount(t, single, 601, "shop@example.com", RoleOwner)
	single.cfg.PlanCatalog = examplePlanCatalog(t)
	capacity, _, capacityToken := claimTestServer(t)
	capacity.registerRoute(routeDecl{Pattern: "GET /static/{hash}/{file...}"}, capacity.handleStatic)
	capacityServer := httptest.NewServer(capacity.mux)
	defer capacityServer.Close()
	capacity.cfg.Origin = capacityServer.URL
	capacity.cfg.PlanCatalog = examplePlanCatalog(t)
	room := newClaimBrowser(t, capacity, capacityToken)
	room.login("shop@example.com", MethodEmail, true)
	for i, name := range []string{"Full account", "Almost full account"} {
		a := claimAccount(t, capacity, int64(701+i), "shop@example.com", RoleOwner)
		if _, err := capacity.store.db.Exec(`UPDATE accounts SET name=? WHERE id=?`, name, a.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := capacity.store.CreateAppIn(a.ID, "shop", "shop@example.com", time.Now()); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < 2-i; j++ {
			if _, err := capacity.cfg.Releases.Put(t.Context(), provision.RecordKey(a.Sqid, "shop", fmt.Sprintf("shop%d.example.com", j)), []byte(`{}`), ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	singleArgs, _ := json.Marshal(map[string]string{"target": singleServer.URL, "session": one.session, "cookie": one.cookie,
		"capacityTarget": capacityServer.URL, "capacitySession": room.session, "capacityCookie": room.cookie})
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "testdata/demo_claim_resume_browser.mjs", chromium, t.TempDir(), ts.URL, b.session, b.cookie, a.Sqid, os.Getenv("CARLOS_DEMO_CLAIM_SCREENSHOTS"), string(singleArgs))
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
