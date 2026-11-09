package console

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
)

// Demo lifecycle, build work and source bytes cannot be mutated in claims mode,
// even through a valid app permit. The outbox has no direct app identity.
func TestDemoSQLClaimsRefuseBuildState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.db")
	initial, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer initial.Close()
	if _, err = initial.db.Exec(`INSERT INTO demo_caps(demo_id,lifetime,request_cap,byte_cap) VALUES('demo','life',2000,200000000)`); err != nil {
		t.Fatal(err)
	}
	// Seed before arming so UPDATE and DELETE exercise actual rows rather
	// than succeed without firing a trigger.
	for _, query := range []string{
		`INSERT INTO demo_apps(demo_id,account_id,account_sqid,app,name,fleet,claim_token_hash,created_at,creating_ip,source_sha256,client) VALUES('demo',7,'shop','blog','shop','demo',zeroblob(32),1,'hash',X'','test')`,
		`INSERT INTO demo_reports(id,demo_id,host,category,details,created_at,ip_hash) VALUES('report','demo','shop.example.com','other','',1,zeroblob(32))`,
		`INSERT INTO demo_jobs(id,demo_id,generation,attempt,box,deadline,state,wire,job) VALUES('job','demo',1,1,'box',1,'queued',X'',X'')`,
		`INSERT INTO demo_job_outbox(job_id,source) VALUES('job',X'')`,
		`INSERT INTO demo_retirements(demo_id,wire) VALUES('demo',X'')`,
		`INSERT INTO demo_host_tombstones(host,demo_id,purged_at) VALUES('shop.example.com','demo',1)`,
	} {
		if _, err := initial.db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := initial.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenGated(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	seedGateApp(t, s)
	if _, err := s.AddDemoReport(context.Background(), "shop.example.com", "other", "", "192.0.2.1", time.Now()); !errors.Is(err, demo.ErrConfig) {
		t.Fatalf("claims report: %v", err)
	}
	var attempts int
	if err := s.db.QueryRow(`SELECT count(*) FROM demo_report_attempts`).Scan(&attempts); err != nil || attempts != 0 {
		t.Fatalf("claims attempts %d: %v", attempts, err)
	}
	if rule := claimSQLTables["demo_report_attempts"]; rule.NonApp == "" || rule.App != "" {
		t.Fatal("attempts must remain deployment-scoped")
	}
	err = s.withClaimSQL(context.Background(), []claimSQLScope{gateScope}, allowAllClaimSQL, func(v *Store) error {
		for _, query := range []string{
			`INSERT INTO demo_reports(id,demo_id,host,category,details,created_at,ip_hash) VALUES('other','demo','shop.example.com','other','',1,zeroblob(32))`,
			`UPDATE demo_reports SET state='resolved'`, `DELETE FROM demo_reports`,
			`INSERT INTO demo_caps(demo_id,lifetime,request_cap,byte_cap) VALUES('other','life',2000,200000000)`,
			`UPDATE demo_caps SET initialized=1`, `DELETE FROM demo_caps`,
			`INSERT INTO demo_apps(demo_id,account_id,account_sqid,app,name,fleet,claim_token_hash,created_at,creating_ip,source_sha256,client) VALUES('other',7,'shop','other','other','demo',randomblob(32),1,'hash',X'','test')`,
			`UPDATE demo_apps SET generation=2`, `DELETE FROM demo_apps`,
			`INSERT INTO demo_jobs(id,demo_id,generation,attempt,box,deadline,state,wire,job) VALUES('other','other',1,1,'box',1,'queued',X'',X'')`,
			`UPDATE demo_jobs SET state='failed'`, `DELETE FROM demo_jobs`,
			`INSERT INTO demo_job_outbox(job_id,source) VALUES('other',X'')`,
			`UPDATE demo_job_outbox SET source=X'01'`, `DELETE FROM demo_job_outbox`,
			`INSERT INTO demo_retirements(demo_id,wire) VALUES('other',X'')`,
			`UPDATE demo_retirements SET acknowledged=1`, `DELETE FROM demo_retirements`,
			`INSERT INTO demo_host_tombstones(host,demo_id,purged_at) VALUES('other.example.com','other',1)`,
			`UPDATE demo_host_tombstones SET purged_at=2`, `DELETE FROM demo_host_tombstones`,
		} {
			_, err := v.db.Exec(query)
			requireDenied(t, query, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDemoProtectionsSQLScopes(t *testing.T) {
	for _, name := range []string{"demo_serving", "demo_report_attempts"} {
		rule := claimSQLTables[name]
		if rule.NonApp == "" || rule.App != "" {
			t.Errorf("%s must be deployment-wide NonApp", name)
		}
	}
	rule := claimSQLTables["demo_reports"]
	if rule.App != "demo_id" || rule.Refuse == "" {
		t.Fatal("reports need refusal-only demo identity scope")
	}
	for _, name := range []string{"demo_traffic", "demo_assignments", "demo_control"} {
		if _, ok := claimSQLTables[name]; ok {
			t.Errorf("box-local %s in console inventory", name)
		}
	}
}

func TestDemoProtectionsClaimsMode(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.Demo = demoTestConfig(t)
	fx.srv.registerDecls(func(d routeDecl) bool { return d.Gate == gateDemo })
	fx.srv.cfg.SystemOperators = []string{"operator@example.com"}
	token := cliToken(t, fx, "operator@example.com", "demo-claims")
	if code, _, body := rawReq(t, "GET", fx.ts.URL+"/api/cli/system/demos", token, ""); code != 200 {
		t.Fatalf("ungated operator precondition: %d %s", code, body)
	}
	fx.srv.cfg.HostClaim = true
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/api/cli/system/demos", ""},
		{"PUT", "/api/cli/system/demos/serving", `{"enabled":true}`},
		{"POST", "/api/cli/system/demos/takedown", `{"host":"shop.example.com"}`},
		{"GET", "/api/cli/system/demos/takedown?host=shop.example.com", ""},
		{"GET", "/api/cli/system/demos/reports", ""},
		{"POST", "/api/cli/system/demos/reports/report/resolve", ""},
	} {
		code, _, body := rawReq(t, tc.method, fx.ts.URL+tc.path, token, tc.body)
		if code != 404 {
			t.Errorf("claims door %s: %d %s", tc.path, code, body)
		}
	}
	for _, method := range []string{"GET", "HEAD", "POST"} {
		out := httptest.NewRecorder()
		fx.srv.mux.ServeHTTP(out, httptest.NewRequest(method, fx.srv.cfg.Origin+"/demo/report?host=shop.example.com", nil))
		if out.Code != http.StatusBadRequest {
			t.Errorf("claims report %s: %d", method, out.Code)
		}
	}
	if err := fx.srv.setDemoServing(t.Context(), true, "operator@example.com", time.Now()); !errors.Is(err, demo.ErrConfig) {
		t.Fatalf("claims switch mutation: %v", err)
	}
	for _, table := range []string{"demo_reports", "demo_report_attempts"} {
		var count int
		if err := fx.st.db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("claims %s changed: %d %v", table, count, err)
		}
	}
	var enabled bool
	if err := fx.st.db.QueryRow(`SELECT enabled FROM demo_serving WHERE id=1`).Scan(&enabled); err != nil || enabled {
		t.Fatalf("claims switch opened: %t %v", enabled, err)
	}
}
