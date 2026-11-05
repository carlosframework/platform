package console

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgeproof"
	"github.com/carlosframework/platform/internal/svcrole"
)

func reportFixture(t *testing.T) (*Server, DemoRow) {
	t.Helper()
	s := demoTestServer(t)
	s.cfg.Origin = "https://console.example.com"
	d, err := s.store.ReserveDemo(t.Context(), demoTestAdmission(t, s.cfg.Demo))
	if err != nil {
		t.Fatal(err)
	}
	return s, d
}
func reportForm(t *testing.T, s *Server, host string) (*http.Cookie, url.Values) {
	t.Helper()
	r := httptest.NewRequest("GET", s.cfg.Origin+"/demo/report?host="+url.QueryEscape(host), nil)
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, r)
	if w.Code != 200 || strings.Contains(w.Body.String(), "<script") {
		t.Fatalf("form %d %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Referrer-Policy"); got != "same-origin" {
		t.Fatalf("form Referrer-Policy = %q, want same-origin", got)
	}
	if !strings.Contains(w.Body.String(), `maxlength="1000"`) {
		t.Fatal("form must bound details to 1000 UTF-16 code units")
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies %v", cookies)
	}
	c := cookies[0]
	if c.Name != "__Host-carlos-demo-report" || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Domain != "" || c.MaxAge != 900 {
		t.Fatalf("cookie %+v", c)
	}
	return c, url.Values{"host": {host}, "category": {"phishing"}, "details": {"<script>alert(1)</script>"}, "csrf": {c.Value}}
}
func reportPost(s *Server, c *http.Cookie, v url.Values, origin, ip string) *httptest.ResponseRecorder {
	// Model a same-origin browser form submission using the document's policy.
	page := httptest.NewRecorder()
	s.renderDemoReport(page, 200, v.Get("host"), v.Get("csrf"), "")
	if origin == s.cfg.Origin && page.Header().Get("Referrer-Policy") == "no-referrer" {
		origin = "null"
	}
	r := httptest.NewRequest("POST", s.cfg.Origin+"/demo/report", strings.NewReader(v.Encode()))
	r.RemoteAddr = ip + ":1234"
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", origin)
	r.Header.Set("X-Forwarded-For", "203.0.113.99")
	if c != nil {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, r)
	return w
}
func TestDemoReportQueue(t *testing.T) {
	s, d := reportFixture(t)
	c, v := reportForm(t, s, d.Host)
	rows, _, err := s.store.ListDemoReports(t.Context(), "", 50)
	if err != nil || len(rows) != 0 {
		t.Fatalf("prefetch %v %v", rows, err)
	}
	var attempts int
	if err := s.store.db.QueryRow(`SELECT count(*) FROM demo_report_attempts`).Scan(&attempts); err != nil || attempts != 0 {
		t.Fatalf("prefetch attempts %d: %v", attempts, err)
	}
	w := reportPost(s, c, v, s.cfg.Origin, "192.0.2.1")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Your report was sent to the operator.") || w.Header().Get("Location") != "" {
		t.Fatalf("post %d %s", w.Code, w.Body.String())
	}
	rows, _, err = s.store.ListDemoReports(t.Context(), "", 50)
	if err != nil || len(rows) != 1 || rows[0].Host != d.Host || rows[0].State != "open" {
		t.Fatalf("rows %+v %v", rows, err)
	}
	now := time.Now()
	if err = s.store.ResolveDemoReport(t.Context(), rows[0].ID, "operator@example.com", now); err != nil {
		t.Fatal(err)
	}
	if err = s.store.ResolveDemoReport(t.Context(), rows[0].ID, "other@example.com", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	var actor string
	s.store.db.QueryRow(`SELECT resolved_by FROM demo_reports`).Scan(&actor)
	if actor != "operator@example.com" {
		t.Fatalf("resolve changed actor: %s", actor)
	}
	for i := 0; i < 3; i++ {
		if _, err = s.store.AddDemoReport(t.Context(), d.Host, "other", "", fmt.Sprintf("192.0.2.%d", i+2), now); err != nil {
			t.Fatal(err)
		}
	}
	first, next, err := s.store.ListDemoReports(t.Context(), "", 2)
	if err != nil || len(first) != 2 || next != first[1].ID {
		t.Fatalf("page %+v %q %v", first, next, err)
	}
	second, next, err := s.store.ListDemoReports(t.Context(), next, 2)
	if err != nil || len(second) != 2 || next != "" || second[0].ID == first[1].ID {
		t.Fatalf("page2 %+v %q %v", second, next, err)
	}
}
func TestDemoReportAbuse(t *testing.T) {
	for _, kind := range []string{"origin", "missing-cookie", "token", "duplicate", "foreign", "oversize", "utf8", "control", "query", "expired-cookie"} {
		t.Run(kind, func(t *testing.T) {
			s, d := reportFixture(t)
			c, v := reportForm(t, s, d.Host)
			origin := s.cfg.Origin
			switch kind {
			case "origin":
				origin = "https://evil.example.com"
			case "missing-cookie":
				c = nil
			case "token":
				v.Set("csrf", "forged")
			case "duplicate":
				v.Add("host", d.Host)
			case "foreign":
				v.Set("host", "https://example.com/")
			case "oversize":
				v.Set("details", strings.Repeat("x", 4097))
			case "utf8":
				v.Set("details", string([]byte{255}))
			case "control":
				v.Set("details", "bad\x1b[31m")
			case "query":
				v.Set("redirect", "https://example.com/")
			case "expired-cookie":
				c.Value, _ = s.demoReportToken(t.Context(), time.Now().Add(-16*time.Minute))
				v.Set("csrf", c.Value)
			}
			w := reportPost(s, c, v, origin, "192.0.2.1")
			if w.Code != 400 || w.Header().Get("Location") != "" || !strings.Contains(w.Body.String(), "We could not accept this report.") {
				t.Fatalf("refusal %d %s", w.Code, w.Body.String())
			}
			var attempts, rows int
			s.store.db.QueryRow(`SELECT count(*) FROM demo_report_attempts`).Scan(&attempts)
			s.store.db.QueryRow(`SELECT count(*) FROM demo_reports`).Scan(&rows)
			if attempts != 1 || rows != 0 {
				t.Fatalf("attempts %d rows %d", attempts, rows)
			}
		})
	}
	t.Run("forged-xff", func(t *testing.T) {
		s, d := reportFixture(t)
		c, v := reportForm(t, s, d.Host)
		v.Set("category", "invalid")
		for i := 0; i < 11; i++ {
			w := reportPost(s, c, v, s.cfg.Origin, "192.0.2.1")
			want := 400
			if i == 10 {
				want = 429
			}
			if w.Code != want {
				t.Fatalf("attempt %d: %d", i, w.Code)
			}
		}
	})
}
func TestDemoReportRetention(t *testing.T) {
	st, path := demoTestStore(t)
	d, err := st.ReserveDemo(t.Context(), demoTestAdmission(t, demoTestConfig(t)))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	id, err := st.AddDemoReport(t.Context(), d.Host, "other", "details", "192.0.2.1", now)
	if err != nil {
		t.Fatal(err)
	}
	other, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	rows, _, err := other.ListDemoReports(t.Context(), "", 50)
	if err != nil || len(rows) != 1 || rows[0].ID != id {
		t.Fatalf("restart %+v %v", rows, err)
	}
	if _, err = st.db.Exec(`UPDATE demo_apps SET purged_at=?,state='retired' WHERE demo_id=?`, now.Unix(), d.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = st.db.Exec(`INSERT INTO demo_host_tombstones(host,demo_id,purged_at) VALUES(?,?,?)`, d.Host, d.ID, now.Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err = other.AddDemoReport(t.Context(), d.Host, "other", "", "192.0.2.2", now.Add(6*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	late := now.Add(7 * 24 * time.Hour)
	for _, host := range []string{d.Host, "shop.example.com"} {
		if _, err = other.AddDemoReport(t.Context(), host, "other", "", "192.0.2.3", late); !errors.Is(err, ErrDemoReportRefused) {
			t.Fatalf("old/unknown %v", err)
		}
	}
	if err = other.WipeDemoAbuse(t.Context(), late.Add(25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"demo_reports", "demo_report_attempts"} {
		var n int
		other.db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n)
		if n != 0 {
			t.Fatalf("%s retained %d", table, n)
		}
	}
	var n int
	other.db.QueryRow(`SELECT count(*) FROM demo_host_tombstones WHERE host=?`, d.Host).Scan(&n)
	if n != 1 {
		t.Fatal("tombstone lost")
	}
}
func TestDemoReportWhileStopped(t *testing.T) {
	s, d := reportFixture(t)
	s.cfg.Demo.Enabled = false
	s.cfg.Demo.EdgeProtections = false
	s.cfg.Releases = nil
	if _, err := s.store.db.Exec(`UPDATE demo_serving SET enabled=0`); err != nil {
		t.Fatal(err)
	}
	c, v := reportForm(t, s, d.Host)
	w := reportPost(s, c, v, s.cfg.Origin, "192.0.2.1")
	if w.Code != 200 {
		t.Fatalf("stopped %d %s", w.Code, w.Body.String())
	}
}

func TestDemoReportBudgets(t *testing.T) {
	t.Run("per-ip-restart", func(t *testing.T) {
		st, path := demoTestStore(t)
		now := time.Now()
		for i := 0; i < 10; i++ {
			if _, err := st.AddDemoReport(t.Context(), "shop.example.com", "invalid", "", "::ffff:192.0.2.1", now); !errors.Is(err, ErrDemoReportRefused) {
				t.Fatal(err)
			}
		}
		other, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer other.Close()
		if _, err = other.AddDemoReport(t.Context(), "shop.example.com", "other", "", "192.0.2.1", now); !errors.Is(err, ErrDemoReportLimit) {
			t.Fatalf("restart cap %v", err)
		}
		if _, err = other.AddDemoReport(t.Context(), "shop.example.com", "other", "", "192.0.2.1", now.Add(time.Hour)); !errors.Is(err, ErrDemoReportRefused) {
			t.Fatalf("hour reset %v", err)
		}
	})
	t.Run("host-concurrent", func(t *testing.T) {
		st, path := demoTestStore(t)
		d, err := st.ReserveDemo(t.Context(), demoTestAdmission(t, demoTestConfig(t)))
		if err != nil {
			t.Fatal(err)
		}
		other, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer other.Close()
		now := time.Now()
		results := make(chan error, 40)
		for i := 0; i < 40; i++ {
			go func(i int) {
				db := st
				if i%2 == 0 {
					db = other
				}
				_, err := db.AddDemoReport(t.Context(), d.Host, "other", "", fmt.Sprintf("192.0.2.%d", i+1), now)
				results <- err
			}(i)
		}
		accepted := 0
		for i := 0; i < 40; i++ {
			err := <-results
			if err == nil {
				accepted++
			} else if !errors.Is(err, ErrDemoReportLimit) {
				t.Fatal(err)
			}
		}
		if accepted != 20 {
			t.Fatalf("accepted %d", accepted)
		}
		if _, err = other.AddDemoReport(t.Context(), d.Host, "other", "", "192.0.2.99", now.Add(24*time.Hour)); err != nil {
			t.Fatalf("day reset %v", err)
		}
	})
	t.Run("global-restart", func(t *testing.T) {
		st, path := demoTestStore(t)
		now := time.Now()
		if _, err := st.db.Exec(`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<500) INSERT INTO demo_report_attempts SELECT zeroblob(32),? FROM n`, now.UnixNano()); err != nil {
			t.Fatal(err)
		}
		other, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer other.Close()
		if _, err = other.AddDemoReport(t.Context(), "shop.example.com", "other", "", "192.0.2.1", now); !errors.Is(err, ErrDemoReportLimit) {
			t.Fatalf("global %v", err)
		}
		if _, err = other.AddDemoReport(t.Context(), "shop.example.com", "other", "", "192.0.2.1", now.Add(24*time.Hour)); !errors.Is(err, ErrDemoReportRefused) {
			t.Fatalf("reset %v", err)
		}
	})
	t.Run("full-queue", func(t *testing.T) {
		s, d := reportFixture(t)
		now := time.Now()
		if _, err := s.store.db.Exec(`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<2000) INSERT INTO demo_reports(id,demo_id,host,category,details,created_at,ip_hash) SELECT cast(x AS TEXT),?,'shop.example.com','other','',?,zeroblob(32) FROM n`, d.ID, now.Add(-48*time.Hour).Unix()); err != nil {
			t.Fatal(err)
		}
		c, v := reportForm(t, s, d.Host)
		w := reportPost(s, c, v, s.cfg.Origin, "192.0.2.1")
		if w.Code != 429 {
			t.Fatalf("queue %d %s", w.Code, w.Body.String())
		}
		var n int
		s.store.db.QueryRow(`SELECT count(*) FROM demo_reports`).Scan(&n)
		if n != 2000 {
			t.Fatalf("eviction %d", n)
		}
	})
}

func TestDemoReportOperatorAuthority(t *testing.T) {
	fx := newConsoleFixture(t)
	unsigned := httptest.NewRecorder()
	fx.srv.cliNotSignedIn(unsigned)
	fx.srv.cfg.Demo = demoTestConfig(t)
	fx.srv.cfg.SystemOperators = []string{"operator@example.com"}
	owner := cliToken(t, fx, "owner@example.com", "report-owner")
	if err := fx.st.AddMember(OpsAccountID, "owner@example.com", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	listed := cliToken(t, fx, "operator@example.com", "report-listed")
	member := cliToken(t, fx, "member@example.com", "report-member")
	if err := fx.st.AddMember(OpsAccountID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	svc := serviceToken(t, fx.st, OpsAccountID, "report-admin", "shop", svcrole.Admin)
	app, err := fx.st.NewAppToken(OpsAccountID, "shop", "owner@example.com", "report-app", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("%016x-%s", time.Now().Unix(), strings.Repeat("a", 32))
	if _, err = fx.st.db.Exec(`INSERT INTO demo_reports(id,demo_id,host,category,details,created_at,ip_hash) VALUES(?,'demo','shop.example.com','other',?,?,?)`, id, "<script>alert(1)</script>", time.Now().Unix(), []byte(strings.Repeat("x", 32))); err != nil {
		t.Fatal(err)
	}
	paths := []struct{ method, path string }{{"GET", "/api/cli/system/demos/reports"}, {"POST", "/api/cli/system/demos/reports/" + id + "/resolve"}}
	for _, p := range paths {
		for _, token := range []string{member, svc, app, "forged", ""} {
			status, _, body := rawReq(t, p.method, fx.ts.URL+p.path, token, "")
			wantStatus, want := http.StatusNotFound, "404 page not found\n"
			if token == "" || token == "forged" {
				wantStatus, want = unsigned.Code, unsigned.Body.String()
			}
			if status != wantStatus || body != want {
				t.Fatalf("authority %s %d %s", p.path, status, body)
			}
		}
		for _, token := range []string{owner, listed} {
			status, _, body := rawReq(t, p.method, fx.ts.URL+p.path, token, "")
			if status != 200 {
				t.Fatalf("operator %d %s", status, body)
			}
			for _, secret := range []string{"ip_hash", "claim_token", "resolved_by", strings.Repeat("x", 32), "<script>"} {
				if strings.Contains(body, secret) {
					t.Fatalf("leak %s: %s", secret, body)
				}
			}
		}
	}
	for _, query := range []string{"?limit=0", "?limit=101", "?limit=x", "?after=invalid", "?limit=1&limit=2", "?secret=x"} {
		status, _, _ := rawReq(t, "GET", fx.ts.URL+paths[0].path+query, owner, "")
		if status != 400 {
			t.Fatalf("query %s %d", query, status)
		}
	}
}

func TestDemoReportEscapingAndUniformRefusal(t *testing.T) {
	s, d := reportFixture(t)
	w := httptest.NewRecorder()
	s.renderDemoReport(w, 200, `"><script>alert(1)</script>`, "token", "")
	if strings.Contains(w.Body.String(), "<script>") || !strings.Contains(w.Body.String(), "&lt;script&gt;") || !strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatalf("escape %s", w.Body.String())
	}
	_, afterStyle, ok := strings.Cut(w.Body.String(), "<style>")
	css, _, closed := strings.Cut(afterStyle, "</style>")
	if !ok || !closed || css == "" || strings.Contains(w.Body.String(), "<link ") {
		t.Fatal("report must inline the console stylesheet")
	}
	styleHash := sha256.Sum256([]byte(css))
	wantPolicy := "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(styleHash[:]) + "'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"
	if got := w.Header().Get("Content-Security-Policy"); got != wantPolicy {
		t.Fatalf("report stylesheet policy = %q, want %q", got, wantPolicy)
	}
	c, v := reportForm(t, s, d.Host)
	v.Set("details", strings.Repeat("a", 1000))
	if w := reportPost(s, c, v, s.cfg.Origin, "192.0.2.1"); w.Code != 200 {
		t.Fatalf("1000 %d", w.Code)
	}
	v.Set("details", strings.Repeat("é", 501))
	if w := reportPost(s, c, v, s.cfg.Origin, "192.0.2.2"); w.Code != 400 {
		t.Fatalf("1002 bytes %d", w.Code)
	}
	if _, err := s.store.db.Exec(`UPDATE demo_apps SET purged_at=? WHERE demo_id=?`, time.Now().Add(-7*24*time.Hour).Unix(), d.ID); err != nil {
		t.Fatal(err)
	}
	var want string
	for _, host := range []string{d.Host, "shop.example.com", "shop.example.com:443", "https://example.com", "SHOP.example.com"} {
		r := httptest.NewRequest("GET", "/demo/report?host="+url.QueryEscape(host), nil)
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		if want == "" {
			want = w.Body.String()
		}
		if w.Code != 400 || w.Body.String() != want {
			t.Fatalf("uniform %s %d", host, w.Code)
		}
	}
}

func TestDemoReportForwardingUsesSharedKeyCache(t *testing.T) {
	s, d := reportFixture(t)
	storage := &demoCountingStore{Store: s.cfg.Releases}
	s.cfg.Releases = storage
	c, v := reportForm(t, s, d.Host)
	key := []byte("0123456789abcdef0123456789abcdef")
	if _, err := storage.Store.Put(t.Context(), edgeproof.MeshKeyObject, []byte(hex.EncodeToString(key)), ""); err != nil {
		t.Fatal(err)
	}
	for i, mode := range []string{"unsigned", "cold", "valid", "forged", "stale-cache", "stale-proof", "wrong-host", "extra-xff"} {
		now := time.Now()
		xff := fmt.Sprintf("198.51.100.%d", i+1)
		r := httptest.NewRequest("POST", "https://console.example.com/demo/report", strings.NewReader(v.Encode()))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", s.cfg.Origin)
		r.AddCookie(c)
		r.Header.Set("X-Forwarded-For", xff)
		r.Header.Set(edgeproof.Header, edgeproof.Sign(key, r.Host, xff, now))
		s.edgeProof.mu.Lock()
		s.edgeProof.at = now
		s.edgeProof.current = key
		switch mode {
		case "cold":
			s.edgeProof.at = time.Time{}
		case "stale-cache":
			s.edgeProof.at = now.Add(-time.Minute)
		case "stale-proof":
			r.Header.Set(edgeproof.Header, edgeproof.Sign(key, r.Host, xff, now.Add(-2*edgeproof.Skew)))
		case "forged":
			r.Header.Set(edgeproof.Header, "forged")
		case "unsigned":
			r.Header.Del(edgeproof.Header)
		case "wrong-host":
			r.Header.Set(edgeproof.Header, edgeproof.Sign(key, "shop.example.com", xff, now))
		case "extra-xff":
			r.Header.Add("X-Forwarded-For", "192.0.2.99")
		}
		s.edgeProof.mu.Unlock()
		got := s.clientIPWithProof(r, s.demoReportForwardedByEdge)
		want := "127.0.0.1"
		if mode == "cold" || mode == "valid" || mode == "stale-cache" {
			want = xff
		}
		if got != want {
			t.Fatalf("%s IP %s want %s", mode, got, want)
		}
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%s %d %s", mode, w.Code, w.Body.String())
		}
	}
	// Cold and expired caches each load the current and next keys once.
	if storage.gets.Load() != 4 || storage.puts.Load() != 0 || storage.polls.Load() != 0 || storage.lists.Load() != 0 {
		t.Fatalf("storage: gets=%d puts=%d polls=%d lists=%d", storage.gets.Load(), storage.puts.Load(), storage.polls.Load(), storage.lists.Load())
	}
}

func TestDemoReportForwardedClientBudgetsColdCache(t *testing.T) {
	for _, distinct := range []bool{true, false} {
		t.Run(fmt.Sprintf("distinct=%t", distinct), func(t *testing.T) {
			s, d := reportFixture(t)
			key := []byte("0123456789abcdef0123456789abcdef")
			if _, err := s.cfg.Releases.Put(t.Context(), edgeproof.MeshKeyObject, []byte(hex.EncodeToString(key)), ""); err != nil {
				t.Fatal(err)
			}
			storage := &demoCountingStore{Store: s.cfg.Releases}
			s.cfg.Releases = storage
			c, v := reportForm(t, s, d.Host)
			if !s.edgeProof.at.IsZero() {
				t.Fatal("expected cold key cache")
			}
			for i := 0; i < 11; i++ {
				xff := "198.51.100.1"
				if distinct {
					xff = fmt.Sprintf("198.51.100.%d", i+1)
				}
				r := httptest.NewRequest("POST", s.cfg.Origin+"/demo/report", strings.NewReader(v.Encode()))
				r.RemoteAddr = "127.0.0.1:1234"
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				r.Header.Set("Origin", s.cfg.Origin)
				r.Header.Set("X-Forwarded-For", xff)
				r.Header.Set(edgeproof.Header, edgeproof.Sign(key, r.Host, xff, time.Now()))
				r.AddCookie(c)
				w := httptest.NewRecorder()
				s.mux.ServeHTTP(w, r)
				want := 200
				if !distinct && i == 10 {
					want = 429
				}
				if w.Code != want {
					t.Fatalf("attempt %d: status %d, want %d: %s", i+1, w.Code, want, w.Body.String())
				}
			}
			// Login consumes the same populated cache, with no additional load.
			probe := httptest.NewRequest("POST", s.cfg.Origin+"/api/cli/auth/start", nil)
			probe.RemoteAddr = "127.0.0.1:1234"
			probe.Header.Set("X-Forwarded-For", "198.51.100.99")
			probe.Header.Set(edgeproof.Header, edgeproof.Sign(key, probe.Host, "198.51.100.99", time.Now()))
			if got := s.clientIP(probe); got != "198.51.100.99" {
				t.Fatalf("login IP = %q", got)
			}
			var attempts, clients int
			if err := s.store.db.QueryRow(`SELECT count(*),count(DISTINCT ip_hash) FROM demo_report_attempts`).Scan(&attempts, &clients); err != nil {
				t.Fatal(err)
			}
			wantAttempts, wantClients := 10, 1
			if distinct {
				wantAttempts, wantClients = 11, 11
			}
			if attempts != wantAttempts || clients != wantClients {
				t.Fatalf("attempts=%d clients=%d, want %d/%d", attempts, clients, wantAttempts, wantClients)
			}
			if storage.gets.Load() != 2 || storage.puts.Load() != 0 || storage.polls.Load() != 0 || storage.lists.Load() != 0 {
				t.Fatalf("storage: gets=%d puts=%d polls=%d lists=%d", storage.gets.Load(), storage.puts.Load(), storage.polls.Load(), storage.lists.Load())
			}
		})
	}
}

func TestDemoReportCookieAndOrigin(t *testing.T) {
	for _, mode := range []string{"missing-origin", "http-origin", "null-origin", "duplicate-origin", "duplicate-cookie", "forged-matching-cookie", "future-cookie", "query-values"} {
		t.Run(mode, func(t *testing.T) {
			s, d := reportFixture(t)
			c, v := reportForm(t, s, d.Host)
			if mode == "forged-matching-cookie" {
				c.Value = strings.Repeat("x", len(c.Value))
				v.Set("csrf", c.Value)
			}
			if mode == "future-cookie" {
				c.Value, _ = s.demoReportToken(t.Context(), time.Now().Add(time.Hour))
				v.Set("csrf", c.Value)
			}
			target := "/demo/report"
			if mode == "query-values" {
				target += "?host=" + d.Host
			}
			r := httptest.NewRequest("POST", target, strings.NewReader(v.Encode()))
			r.RemoteAddr = "192.0.2.1:1234"
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", s.cfg.Origin)
			r.AddCookie(c)
			switch mode {
			case "missing-origin":
				r.Header.Del("Origin")
			case "http-origin":
				r.Header.Set("Origin", "http://console.example.com")
			case "null-origin":
				r.Header.Set("Origin", "null")
			case "duplicate-origin":
				r.Header.Add("Origin", s.cfg.Origin)
			case "duplicate-cookie":
				r.AddCookie(c)
			}
			w := httptest.NewRecorder()
			s.mux.ServeHTTP(w, r)
			if w.Code != 400 {
				t.Fatalf("%d %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestDemoReportCursorAfterPrune(t *testing.T) {
	s, d := reportFixture(t)
	now := time.Now()
	for i := 0; i < 3; i++ {
		if _, err := s.store.AddDemoReport(t.Context(), d.Host, "other", "", "192.0.2.1", now); err != nil {
			t.Fatal(err)
		}
	}
	first, next, err := s.store.ListDemoReports(t.Context(), "", 1)
	if err != nil || len(first) != 1 || next == "" {
		t.Fatalf("first %+v %s %v", first, next, err)
	}
	if _, err = s.store.db.Exec(`DELETE FROM demo_reports WHERE id=?`, next); err != nil {
		t.Fatal(err)
	}
	rest, _, err := s.store.ListDemoReports(t.Context(), next, 100)
	if err != nil || len(rest) != 2 {
		t.Fatalf("pruned cursor %+v %v", rest, err)
	}
	if rest[0].ID >= rest[1].ID {
		t.Fatalf("unstable same-time order %+v", rest)
	}
}
