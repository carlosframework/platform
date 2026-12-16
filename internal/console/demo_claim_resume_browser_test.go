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
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			// Past the server's deadline by more than the page's grace, and
			// still reporting progress: the page must call it stuck.
			deadline := time.Now().Add(5 * time.Minute).Unix()
			if r.URL.Query().Get("testProgress") == "stuck" {
				mode.Store(5)
				phase = "verifying"
				deadline = time.Now().Add(-100 * time.Second).Unix()
			}
			if r.URL.Query().Get("testProgress") == "starting" {
				mode.Store(5)
				phase = "verifying"
			}
			// Committed five minutes ago, well past the rollback deadline,
			// and still finishing: never the rollback box, the finishing one.
			if r.URL.Query().Get("testProgress") == "committed" {
				mode.Store(6)
				phase = "committed"
				deadline = time.Now().Add(-1000 * time.Second).Unix()
				if _, err := s.store.db.Exec(`INSERT OR REPLACE INTO demo_claim_commits(operation_id,demo_id,committed_at) SELECT id,demo_id,? FROM demo_claim_ops`, time.Now().Add(-300*time.Second).Unix()); err != nil {
					t.Error(err)
				}
			}
			if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET phase=?,deadline=?`, phase, deadline); err != nil {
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
			if mode.Load() == 5 {
				phase = "verifying"
			}
			if mode.Load() == 6 {
				phase = "committed"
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
	s.cfg.Origin = "http://" + ts.Listener.Addr().String()
	s.km.origin = s.cfg.Origin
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
	ts.Start()
	if _, err := s.store.SetAccountPlan(a.ID, "personal", nil, PlanSourceSponsored, nil, "test", "ops@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}

	// A second real flow renders the one-account state without changing the
	// multi-account flow used for the keyboard and fresh-auth round trip.
	single, _, singleToken := claimTestServer(t)
	single.registerRoute(routeDecl{Pattern: "GET /static/{hash}/{file...}"}, single.handleStatic)
	singleServer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	single.cfg.Origin = "http://" + singleServer.Listener.Addr().String()
	one := newClaimBrowser(t, single, singleToken)
	one.login("shop@example.com", MethodEmail, true)
	claimAccount(t, single, 601, "shop@example.com", RoleOwner)
	single.cfg.PlanCatalog = examplePlanCatalog(t)
	singleServer.Start()
	capacity, _, capacityToken := claimTestServer(t)
	capacity.registerRoute(routeDecl{Pattern: "GET /static/{hash}/{file...}"}, capacity.handleStatic)
	capacityServer := httptest.NewUnstartedServer(capacity.mux)
	defer capacityServer.Close()
	capacity.cfg.Origin = "http://" + capacityServer.Listener.Addr().String()
	capacity.cfg.PlanCatalog = examplePlanCatalog(t)
	capacityServer.Start()
	room := newClaimBrowser(t, capacity, capacityToken)
	room.login("shop@example.com", MethodEmail, true)
	for i, name := range []string{"Full account", "Over-full account"} {
		a := claimAccount(t, capacity, int64(701+i), "shop@example.com", RoleOwner)
		if _, err := capacity.store.db.Exec(`UPDATE accounts SET name=? WHERE id=?`, name, a.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := capacity.store.CreateAppIn(a.ID, "shop", "shop@example.com", time.Now()); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < 3+i; j++ {
			if _, err := capacity.cfg.Releases.Put(t.Context(), provision.RecordKey(a.Sqid, "shop", fmt.Sprintf("shop%d.example.com", j)), []byte(`{}`), ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Thirty accounts, as one person had on production: sponsored (no cap),
	// capped with room, full and view-only rows.
	picker, _, pickerToken := claimTestServer(t)
	picker.registerRoute(routeDecl{Pattern: "GET /static/{hash}/{file...}"}, picker.handleStatic)
	pickerServer := httptest.NewUnstartedServer(picker.mux)
	defer pickerServer.Close()
	picker.cfg.Origin = "http://" + pickerServer.Listener.Addr().String()
	picker.cfg.PlanCatalog = examplePlanCatalog(t)
	pickerServer.Start()
	many := newClaimBrowser(t, picker, pickerToken)
	many.login("shop@example.com", MethodEmail, true)
	unlimited := sponsorUnlimited()
	for i := 1; i <= 30; i++ {
		role := RoleOwner
		if i%7 == 0 {
			role = "viewer"
		}
		a := claimChoiceAccount(t, picker, int64(800+i), "shop@example.com", role)
		if _, err := picker.store.db.Exec(`UPDATE accounts SET name=? WHERE id=?`, fmt.Sprintf("team-%02d", i), a.ID); err != nil {
			t.Fatal(err)
		}
		apps, instances := i%2, 0
		switch i {
		case 1, 4, 12:
			if _, err := picker.store.SetAccountPlan(a.ID, "personal", nil, PlanSourceSponsored, &unlimited, "test", "ops@example.com", time.Now()); err != nil {
				t.Fatal(err)
			}
			apps = 17
		case 3, 10:
			apps, instances = 1, 3
		case 6:
			apps, instances = 1, 1
		}
		for j := 0; j < apps; j++ {
			if _, err := picker.store.CreateAppIn(a.ID, fmt.Sprintf("app%d", j), "shop@example.com", time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		for j := 0; j < instances; j++ {
			if _, err := picker.cfg.Releases.Put(t.Context(), provision.RecordKey(a.Sqid, "app0", fmt.Sprintf("app0-%d.example.com", j)), []byte(`{}`), ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	singleArgs, _ := json.Marshal(map[string]string{"target": singleServer.URL, "session": one.session, "cookie": one.cookie,
		"capacityTarget": capacityServer.URL, "capacitySession": room.session, "capacityCookie": room.cookie,
		"pickerTarget": pickerServer.URL, "pickerSession": many.session, "pickerCookie": many.cookie})
	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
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
