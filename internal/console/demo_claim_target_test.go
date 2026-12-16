package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

func claimProved(t *testing.T, s *Server, token, person string) (claimFlow, string) {
	t.Helper()
	d, err := s.store.LookupDemoClaim(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	life, err := s.store.AppLife(d.AccountID, d.App)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := randomToken()
	if err != nil {
		t.Fatal(err)
	}
	f, err := s.store.createDemoClaimFlow(t.Context(), raw, person, d, *life, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f, err = s.proveDemoClaim(t.Context(), f, MethodEmail, person, "192.0.2.10", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return f, raw
}
func claimAccount(t *testing.T, s *Server, id int64, person, role string) *Account {
	t.Helper()
	sqid := domains.Sqid(id)
	owner := person
	if role != RoleOwner {
		owner = "owner@example.com"
	}
	if err := s.store.CreateAccount(id, sqid, "shop", owner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if role != RoleOwner {
		if err := s.store.AddMember(id, person, role, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	return &Account{ID: id, Sqid: sqid, Name: "shop", Role: role}
}
func TestDemoClaimAccounts(t *testing.T) {
	for _, n := range []int{0, 1, 2} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			s, _, token := claimTestServer(t)
			f, _ := claimProved(t, s, token, "shop@example.com")
			for i := 0; i < n; i++ {
				claimAccount(t, s, int64(501+i), f.Person, RoleMember)
			}
			if n > 0 {
				if err := s.store.SetLastAccount(context.Background(), f.Person, 501); err != nil {
					t.Fatal(err)
				}
			}
			a, choices, err := s.chooseDemoClaimAccount(t.Context(), f, "")
			if err != nil {
				t.Fatal(err)
			}
			if n == 2 {
				if a != nil || len(choices) != 2 {
					t.Fatalf("implicit choice: %v %v", a, choices)
				}
				for _, choice := range choices {
					if apps, err := s.store.AppsIn(choice.ID); err != nil || len(apps) != 0 {
						t.Fatalf("created before choice: %v %v", apps, err)
					}
				}
				a, _, err = s.chooseDemoClaimAccount(t.Context(), f, choices[1].Sqid)
				if err != nil || a == nil || a.ID != choices[1].ID {
					t.Fatalf("exact choice: %v %v", a, err)
				}
			} else if a == nil {
				t.Fatal("no account")
			}
			if n == 0 {
				as, err := s.store.AccountsFor(f.Person)
				if err != nil || len(as) != 1 || as[0].Name != f.Person {
					t.Fatalf("personal accounts: %v %v", as, err)
				}
			}
		})
	}
	t.Run("foreignDeletedAndNameIdentical404", func(t *testing.T) {
		s, _, token := claimTestServer(t)
		f, raw := claimProved(t, s, token, "shop@example.com")
		a := claimAccount(t, s, 501, f.Person, RoleOwner)
		claimAccount(t, s, 502, "other@example.com", RoleOwner)
		if _, err := s.store.db.Exec(`UPDATE accounts SET deleted_at=1 WHERE id=?`, a.ID); err != nil {
			t.Fatal(err)
		}
		var body string
		for _, id := range []string{domains.Sqid(501), domains.Sqid(502), "missing", "shop", ""} {
			w := claimPost(s, "/api/demo/claims/select", map[string]string{"flowToken": raw, "accountId": id})
			if w.Code != 404 {
				t.Fatalf("%q: %d %s", id, w.Code, w.Body)
			}
			if body != "" && body != w.Body.String() {
				t.Fatal("account oracle")
			}
			body = w.Body.String()
		}
	})
}
func TestDemoClaimAccountRace(t *testing.T) {
	t.Run("memberRemovedAfterProof", func(t *testing.T) {
		s, _, token := claimTestServer(t)
		f, _ := claimProved(t, s, token, "shop@example.com")
		a := claimAccount(t, s, 501, f.Person, RoleMember)
		if err := s.store.RemoveMember(a.ID, f.Person); err != nil {
			t.Fatal(err)
		}
		if _, err := s.reserveDemoClaim(t.Context(), f, a, regionReq{}); !errors.Is(err, errDemoClaimAccount) {
			t.Fatalf("removed member: %v", err)
		}
	})
	t.Run("duplicateClaimsSamePerson", func(t *testing.T) {
		s, _, token := claimTestServer(t)
		f, _ := claimProved(t, s, token, "shop@example.com")
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, _, err := s.chooseDemoClaimAccount(t.Context(), f, ""); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		as, err := s.store.AccountsFor(f.Person)
		if err != nil || len(as) != 1 {
			t.Fatalf("accounts: %v %v", as, err)
		}
	})
	t.Run("sameDemoTwoPeople", func(t *testing.T) {
		s, _, token := claimTestServer(t)
		f, _ := claimProved(t, s, token, "shop@example.com")
		g, _ := claimProved(t, s, token, "other@example.com")
		a := claimAccount(t, s, 501, f.Person, RoleOwner)
		b := claimAccount(t, s, 502, g.Person, RoleOwner)
		var wg sync.WaitGroup
		errs := make(chan error, 2)
		for i, x := range []claimFlow{f, g} {
			wg.Add(1)
			go func(f claimFlow, a *Account) {
				defer wg.Done()
				_, err := s.reserveDemoClaim(t.Context(), f, a, regionReq{})
				errs <- err
			}(x, []*Account{a, b}[i])
		}
		wg.Wait()
		close(errs)
		successes := 0
		for err := range errs {
			if err == nil {
				successes++
			}
		}
		if successes != 1 {
			t.Fatalf("reservations=%d", successes)
		}
	})
}
func TestDemoClaimReservation(t *testing.T) {
	for _, role := range []string{RoleOwner, RoleMember} {
		t.Run(role, func(t *testing.T) {
			s, _, token := claimTestServer(t)
			f, raw := claimProved(t, s, token, "shop@example.com")
			a := claimAccount(t, s, 501, f.Person, role)
			d, err := s.store.LookupDemoClaim(t.Context(), token)
			if err != nil {
				t.Fatal(err)
			}
			// Even an owner must not adopt a name with objects but no console row.
			if _, err = s.cfg.Releases.Put(t.Context(), release.ManifestKey(a.Sqid, d.Name, "v1.0.0"), []byte(`{}`), ""); err != nil {
				t.Fatal(err)
			}
			op, err := s.reserveDemoClaim(t.Context(), f, a, regionReq{})
			if err != nil {
				t.Fatal(err)
			}
			if op.Target.App == d.Name || !strings.HasPrefix(op.Target.App, d.Name+"-") {
				t.Fatalf("adopted: %+v", op)
			}
			life, err := s.store.AppLife(a.ID, op.Target.App)
			if err != nil || life == nil || life.ExpiresAt != 0 || life.DemoID != "" || life.Lifetime != op.Target.Lifetime {
				t.Fatalf("life: %+v %v", life, err)
			}
			// The app and its instance: an app counted alone is one place too.
			if apps, err := s.runningApps(t.Context(), a); err != nil || len(apps) != 1 || !apps[op.Target.App][op.Target.Host] {
				t.Fatalf("reserved %v %v, want %s at %s", apps, err, op.Target.App, op.Target.Host)
			}
			if op.Phase != "reserved" || op.Deadline.After(time.Now().Add(5*time.Minute)) || op.Generation != d.Generation {
				t.Fatalf("op: %+v", op)
			}
			r := httptest.NewRequest("GET", "/api/demo/claims/status", nil)
			r.Header.Set("Authorization", "Bearer "+raw)
			w := httptest.NewRecorder()
			s.mux.ServeHTTP(w, r)
			if w.Code != 202 || !strings.Contains(w.Body.String(), `"phase":"reserved"`) {
				t.Fatalf("status: %d %s", w.Code, w.Body)
			}
			if _, err := s.store.LookupDemoClaim(t.Context(), token); err != nil {
				t.Fatalf("source token: %v", err)
			}
		})
	}
	t.Run("placementRefusal", func(t *testing.T) {
		s, _, token := claimTestServer(t)
		s.cfg.AppRegions = true
		s.cfg.HomeRegion = "ie"
		s.cfg.SecretsPub = testKeyPub
		historyActive(s)
		f, _ := claimProved(t, s, token, "shop@example.com")
		a := claimAccount(t, s, 501, f.Person, RoleOwner)
		if _, err := s.reserveDemoClaim(t.Context(), f, a, regionReq{explicit: "uk", hasExplicit: true}); err == nil {
			t.Fatal("cross-region accepted")
		}
		if _, err := s.store.LookupDemoClaim(t.Context(), token); err != nil {
			t.Fatal(err)
		}
		if n, err := s.runningThings(t.Context(), a); err != nil || n != 0 {
			t.Fatalf("refused reservation: %d %v", n, err)
		}
	})
}
func TestDemoClaimTargetIsolation(t *testing.T) {
	s, _, token := claimTestServer(t)
	f, _ := claimProved(t, s, token, "shop@example.com")
	a := claimAccount(t, s, 501, f.Person, RoleOwner)
	op, err := s.reserveDemoClaim(t.Context(), f, a, regionReq{})
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"ship", "promote", "delete", "seed", "run", "service-token", "lifecycle"} {
		t.Run(action, func(t *testing.T) {
			called := false
			err := s.appMutation(t.Context(), a, op.Target.App, action, func(context.Context) error { called = true; return nil })
			if err == nil || called {
				t.Fatalf("pending mutation admitted: %v", err)
			}
		})
	}
	if ref := s.demoMutationRefusal(context.Background(), a, op.Target.App); ref == nil || ref.Status != 409 {
		t.Fatalf("ordinary doors: %+v", ref)
	}
	if err := s.appMutation(withDemoClaimOperation(t.Context(), op.ID), a, op.Target.App, "claim-transfer", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	again, err := s.reserveDemoClaim(t.Context(), f, a, regionReq{})
	if err != nil || again.ID != op.ID || again.Target != op.Target {
		t.Fatalf("retry: %+v %v", again, err)
	}
	if n, err := s.runningThings(t.Context(), a); err != nil || n != 1 {
		t.Fatalf("double charged: %d %v", n, err)
	}
}

func TestDemoClaimReservationSQLGate(t *testing.T) {
	s, _, token := claimTestServer(t)
	f, _ := claimProved(t, s, token, "shop@example.com")
	a := claimAccount(t, s, 501, f.Person, RoleOwner)
	if _, err := s.reserveDemoClaim(t.Context(), f, a, regionReq{}); err != nil {
		t.Fatal(err)
	}
	gated, err := OpenGated(claimDatabasePath(t, s.store))
	if err != nil {
		t.Fatal(err)
	}
	defer gated.Close()
	seedGateApp(t, gated)
	if err = gated.withClaimSQL(t.Context(), []claimSQLScope{gateScope}, allowAllClaimSQL, func(v *Store) error {
		for _, q := range []string{`UPDATE demo_claim_ops SET kept_hash='forged'`, `UPDATE demo_claim_ops SET phase='done'`, `DELETE FROM demo_claim_ops`, `INSERT INTO demo_claim_ops SELECT * FROM demo_claim_ops`} {
			_, err := v.db.Exec(q)
			requireDenied(t, q, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if claimSQLTables["demo_claim_ops"].Refuse == "" || claimWriterReasons["sql/demo_claim_ops"] == "" {
		t.Fatal("missing gate inventory")
	}
}

type claimPipelineFailure struct {
	release.Store
	fail bool
}

func (f *claimPipelineFailure) Put(ctx context.Context, key string, b []byte, etag string) (string, error) {
	if f.fail && strings.HasSuffix(key, "/pipeline.json") {
		return "", errors.New("injected pipeline failure")
	}
	return f.Store.Put(ctx, key, b, etag)
}
func TestDemoClaimTargetIsolationPartialReservation(t *testing.T) {
	s, _, token := claimTestServer(t)
	f, raw := claimProved(t, s, token, "shop@example.com")
	a := claimAccount(t, s, 501, f.Person, RoleOwner)
	bucket := &claimPipelineFailure{Store: s.cfg.Releases, fail: true}
	s.cfg.Releases = bucket
	w := claimPost(s, "/api/demo/claims/select", map[string]string{"flowToken": raw, "accountId": a.Sqid})
	if w.Code != 202 || !strings.Contains(w.Body.String(), `"state":"claiming"`) || !strings.Contains(w.Body.String(), `"phase":"reserved"`) {
		t.Fatalf("pipeline failure response: %d %s", w.Code, w.Body)
	}
	op, err := s.store.demoClaimOpForFlow(t.Context(), f.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if apps, err := s.runningApps(t.Context(), a); err != nil || len(apps) != 1 || !apps[op.Target.App][op.Target.Host] {
		t.Fatalf("failed request released reservation: %v %v", apps, err)
	}
	if err := s.store.TrashAppRow(a.ID, op.Target.App, time.Now()); err == nil {
		t.Fatal("SQL lifecycle bypass")
	}
	if err := s.withRecordLock(a.Sqid, op.Target.App, func() error { t.Fatal("record lifecycle bypass"); return nil }); err == nil {
		t.Fatal("record writer allowed")
	}
	if ref := s.demoClaimMutationRefusal(withDemoClaimOperation(t.Context(), "wrong"), a.ID, op.Target.App); ref == nil {
		t.Fatal("foreign op admitted")
	}
	bucket.fail = false
	got, err := s.reserveDemoClaim(t.Context(), f, a, regionReq{})
	if err != nil || got.ID != op.ID || got.Target != op.Target {
		t.Fatalf("retry changed identity: %+v %v", got, err)
	}
	if p, err := release.GetPipeline(t.Context(), s.cfg.Releases, s.cfg.ReleasePub, op.Target.Sqid, op.Target.App); err != nil || p == nil || p.Entry() != "edge" {
		t.Fatalf("retry did not ensure default pipeline: %+v %v", p, err)
	}
	if _, err := s.store.db.Exec(`UPDATE demo_claim_flows SET expires_at=1 WHERE hash=?`, f.Hash); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.demoClaimStatusFlow(t.Context(), raw, time.Now()); err != nil {
		t.Fatal("status expired with proof", err)
	}
	if _, err := s.store.demoClaimStatusFlow(t.Context(), raw, time.Unix(op.SourceExpiresAt, 0).Add(24*time.Hour)); err == nil {
		t.Fatal("status outlived retention")
	}
	if _, err := s.store.demoClaimFlow(t.Context(), raw, time.Now()); err == nil {
		t.Fatal("expired selection allowed")
	}
}

func TestDemoClaimReservationRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, query, message string
		status               int
	}{
		{"reservedName", `UPDATE demo_apps SET name='new'`, demoClaimPending, 409},
		{"invalidName", `UPDATE demo_apps SET name='invalid/name'`, demoCopy["DEMO-TOKEN"], 401},
		{"expired", `UPDATE apps SET expires_at=1 WHERE demo_id<>''`, demoCopy["DEMO-TOKEN"], 401},
		{"retired", `UPDATE demo_apps SET state='retiring'`, demoCopy["DEMO-TOKEN"], 401},
		{"staleFlow", `UPDATE demo_apps SET generation=generation+1`, demoCopy["DEMO-TOKEN"], 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, token := claimTestServer(t)
			f, _ := claimProved(t, s, token, "shop@example.com")
			a := claimAccount(t, s, 501, f.Person, RoleOwner)
			if _, err := s.store.db.Exec(tc.query); err != nil {
				t.Fatal(err)
			}
			_, err := s.reserveDemoClaim(t.Context(), f, a, regionReq{})
			if err == nil {
				t.Fatal("reservation accepted")
			}
			w := httptest.NewRecorder()
			s.demoClaimAccountError(w, httptest.NewRequest("POST", "/api/demo/claims/select", nil), err)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.message) {
				t.Fatalf("refusal: %d %s, want %d %q", w.Code, w.Body, tc.status, tc.message)
			}
			if n, err := s.runningThings(t.Context(), a); err != nil || n != 0 {
				t.Fatalf("refusal reserved capacity: %d %v", n, err)
			}
		})
	}
}

func TestDemoClaimSettlePendingTarget(t *testing.T) {
	s, _, token := claimTestServer(t)
	f, _ := claimProved(t, s, token, "shop@example.com")
	a := claimAccount(t, s, 501, f.Person, RoleOwner)
	op, err := s.reserveDemoClaim(t.Context(), f, a, regionReq{})
	if err != nil {
		t.Fatal(err)
	}
	if err := release.TrashApp(t.Context(), s.cfg.Releases, a.Sqid, op.Target.App, f.Person, time.Now()); err != nil {
		t.Fatal(err)
	}
	unlock := s.lockApp(a.Sqid, op.Target.App)
	defer unlock()
	if err := s.settleApp(t.Context(), testSigninHold(s), a.ID, a.Sqid, op.Target.App, time.Now(), always(true)); err != nil {
		t.Fatalf("pending claim must be skipped: %v", err)
	}
	life, err := s.store.AppLife(a.ID, op.Target.App)
	if err != nil || life == nil || life.Trashed() || life.Lifetime != op.Target.Lifetime {
		t.Fatalf("settle changed pending target: %+v %v", life, err)
	}
}

func TestDemoClaimTargetIsolationHTTP(t *testing.T) {
	s, _, token := claimTestServer(t)
	s.cli = newCLILimits()
	f, _ := claimProved(t, s, token, "shop@example.com")
	a := claimAccount(t, s, 501, f.Person, RoleOwner)
	op, err := s.reserveDemoClaim(t.Context(), f, a, regionReq{})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []Principal{{Kind: PrincipalUser, Address: f.Person}, {Kind: PrincipalService, AccountID: a.ID, App: op.Target.App, Name: "deployer"}} {
		for _, method := range []string{"POST", "PUT", "DELETE"} {
			r := httptest.NewRequest(method, "/api/cli/apps/target/app", nil)
			r.SetPathValue("account", a.Sqid)
			r.SetPathValue("app", op.Target.App)
			r = r.WithContext(context.WithValue(r.Context(), cliRouteKey{}, p))
			w := httptest.NewRecorder()
			if _, _, _, ok := s.apiAccountApp(w, r); ok || w.Code != 409 || !strings.Contains(w.Body.String(), demoClaimPending) {
				t.Fatalf("kind=%d method=%s: %d %s", p.Kind, method, w.Code, w.Body)
			}
		}
	}
	// Service mint names its app in the body, outside apiAccountApp's path gate.
	r := httptest.NewRequest("POST", "/api/cli/services", strings.NewReader(fmt.Sprintf(`{"name":"deployer","role":"publish","app":%q}`, op.Target.App)))
	r.SetPathValue("account", a.Sqid)
	r.Header.Set("Content-Type", "application/json")
	r = r.WithContext(context.WithValue(r.Context(), cliRouteKey{}, Principal{Kind: PrincipalUser, Address: f.Person}))
	w := httptest.NewRecorder()
	s.handleAPIServiceCreate(w, r)
	if w.Code != 409 || !strings.Contains(w.Body.String(), demoClaimPending) {
		t.Fatalf("service mint: %d %s", w.Code, w.Body)
	}
}
func TestDemoClaimAccountsHTTPExactChoice(t *testing.T) {
	s, m, token := claimTestServer(t)
	person := "shop@example.com"
	a := claimAccount(t, s, 501, person, RoleMember)
	claimAccount(t, s, 502, person, RoleOwner)
	raw, _ := claimStart(t, s, token, person, "")
	code, _ := claimMail(t, s, m)
	if w := claimVerify(s, raw, code); w.Code != 200 || !strings.Contains(w.Body.String(), `"accounts"`) {
		t.Fatalf("picker: %d %s", w.Code, w.Body)
	}
	if n, err := s.runningThings(t.Context(), a); err != nil || n != 0 {
		t.Fatalf("early app: %d %v", n, err)
	}
	if w := claimPost(s, "/api/demo/claims/select", map[string]string{"flowToken": raw, "accountId": a.Sqid}); w.Code != 202 || !strings.Contains(w.Body.String(), `"phase":"reserved"`) {
		t.Fatalf("select: %d %s", w.Code, w.Body)
	}
	if rows := auditRowsOf(t, s.store, auditFirstSignin); len(rows) != 1 || rows[0].Address != person {
		t.Fatalf("first-signin audit: %+v", rows)
	}
	var n int
	if err := s.store.db.QueryRow(`SELECT count(*) FROM sessions`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("session issued: %d %v", n, err)
	}
}

func TestDemoClaimReservationStalePolicy(t *testing.T) {
	s, _, token := claimTestServer(t)
	f, _ := claimProved(t, s, token, "shop@example.com")
	a := claimAccount(t, s, 501, f.Person, RoleOwner)
	d, err := s.store.LookupDemoClaim(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	key := release.AppPolicyKey(a.Sqid, d.Name)
	if _, err := s.cfg.Releases.Put(t.Context(), key, []byte("old-policy"), ""); err != nil {
		t.Fatal(err)
	}
	op, err := s.reserveDemoClaim(t.Context(), f, a, regionReq{})
	if err != nil {
		t.Fatal(err)
	}
	if op.Target.App == d.Name {
		t.Fatal("reused name with stale policy")
	}
	b, _, err := s.cfg.Releases.Get(t.Context(), key)
	if err != nil || string(b) != "old-policy" {
		t.Fatalf("cleared policy before reserving: %q %v", b, err)
	}
}

func TestDemoClaimReservationFlowErasure(t *testing.T) {
	s, _, token := claimTestServer(t)
	f, raw := claimProved(t, s, token, "shop@example.com")
	a := claimAccount(t, s, 501, f.Person, RoleOwner)
	if _, err := s.reserveDemoClaim(t.Context(), f, a, regionReq{}); err != nil {
		t.Fatal(err)
	}
	in := demoTestAdmission(t, s.cfg.Demo)
	if _, err := s.store.ReserveDemo(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	g, otherRaw := claimProved(t, s, in.ClaimCode, f.Person)
	if _, err := s.reserveDemoClaim(t.Context(), g, a, regionReq{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.db.Exec(`DELETE FROM demo_claim_flows`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET flow_hash=''`); err != nil {
		t.Fatal("cannot erase multiple expired capabilities", err)
	}
	for _, raw := range []string{raw, otherRaw} {
		if _, err := s.store.demoClaimStatusFlow(t.Context(), raw, time.Now()); err == nil {
			t.Fatal("erased capability still works")
		}
	}
	apps, err := s.runningApps(t.Context(), a)
	if err != nil || len(apps) != 2 {
		t.Fatalf("erasing credential released reservations: %v %v", apps, err)
	}
	for app, hosts := range apps {
		if len(hosts) != 1 {
			t.Fatalf("erasing credential released the instance of %s: %v", app, apps)
		}
	}
}

func TestDemoClaimMutationGuardMissingAndBrokenStore(t *testing.T) {
	var absent *Store
	if ref := absent.demoClaimMutationRefusal(t.Context(), 1, "shop"); ref != nil {
		t.Fatal("a server without a store cannot own a claim destination")
	}
	s, _, _ := claimTestServer(t)
	if err := s.store.Close(); err != nil {
		t.Fatal(err)
	}
	if ref := s.demoClaimMutationRefusal(t.Context(), 1, "shop"); ref == nil || ref.Status != 503 {
		t.Fatalf("an unreadable claim marker must refuse: %+v", ref)
	}
}

func TestDemoClaimAccountMintSkipsReservedSqid(t *testing.T) {
	s, _, token := claimTestServer(t)
	f, _ := claimProved(t, s, token, "shop@example.com")
	// The next ID, 1168, encodes the reserved infrastructure label dev.
	const precedingID = 1167
	body, err := json.Marshal(domains.AccountManifest{ID: precedingID, Sqid: domains.Sqid(precedingID), Name: "shop", CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.cfg.Releases.Put(t.Context(), domains.AccountManifestKey(domains.Sqid(precedingID)), body, ""); err != nil {
		t.Fatal(err)
	}
	a, choices, err := s.chooseDemoClaimAccount(t.Context(), f, "")
	if err != nil || a == nil {
		t.Fatalf("mint: %v %v", a, err)
	}
	if len(choices) != 0 || a.ID != precedingID+2 || domains.IsReservedSqid(a.Sqid) {
		t.Fatalf("claim minted reserved account: %+v choices=%v", a, choices)
	}
}
