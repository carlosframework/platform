package console

import (
	"context"
	"errors"
	"fmt"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func demoTestServer(t *testing.T) *Server {
	t.Helper()
	st, _ := demoTestStore(t)
	s := &Server{store: st, cfg: Config{Demo: demoTestConfig(t)}, mux: http.NewServeMux()}
	s.registerDemoRoutes()
	return s
}
func demoRequest(s *Server, token, ip string) *demoRecorder {
	r := httptest.NewRequest("POST", "/api/demo/apps", strings.NewReader("not an archive"))
	r.RemoteAddr = ip + ":1234"
	r.Header.Set("Content-Type", "application/gzip")
	if token != "" {
		r.Header.Set("Authorization", token)
	}
	w := newDemoRecorder()
	s.mux.ServeHTTP(w, r)
	return w
}
func TestDemoAdmissionHTTP(t *testing.T) {
	s := demoTestServer(t)
	for i := 0; i < 31; i++ {
		r := httptest.NewRequest("POST", "/api/demo/apps", strings.NewReader("invalid"))
		r.RemoteAddr = "192.0.2.1:1234"
		r.Header.Set("X-Forwarded-For", fmt.Sprintf("198.51.100.%d", i))
		r.Header.Set("Content-Type", "application/gzip")
		w := newDemoRecorder()
		s.mux.ServeHTTP(w, r)
		want := 503
		if i == 30 {
			want = 429
		}
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("attempt%d: %d %s", i+1, w.Code, w.Body.String())
		}
	}
	var count int
	s.store.db.QueryRow(`SELECT count(*) FROM demo_apps`).Scan(&count)
	if count != 0 {
		t.Fatal("unwired handler reserved demo")
	}
	for i := 0; i < 70; i++ {
		w := demoRequest(s, "", fmt.Sprintf("198.51.100.%d", i+1))
		if w.Code != 503 {
			t.Fatalf("global attempt%d: %d", i+31, w.Code)
		}
	}
	if w := demoRequest(s, "", "203.0.113.1"); w.Code != 429 {
		t.Fatalf("global101=%d", w.Code)
	}
}
func TestDemoUpdateAuthority(t *testing.T) {
	s := demoTestServer(t)
	for _, token := range []string{"Bearer invalid", "Basic abc", "Bearer ", "Bearer a b"} {
		if w := demoRequest(s, token, "192.0.2.1"); w.Code != 401 {
			t.Fatalf("invalid auth: %d", w.Code)
		}
	}
	var count int
	s.store.db.QueryRow(`SELECT count(*) FROM demo_admissions`).Scan(&count)
	if count != 0 {
		t.Fatal("invalid bearer fell back to create")
	}
	in := demoTestAdmission(t, s.cfg.Demo)
	row, err := s.store.ReserveDemo(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	w := demoRequest(s, "Bearer "+in.Identity.Token, "192.0.2.1")
	if w.Code != 503 {
		t.Fatalf("update %d %s", w.Code, w.Body.String())
	}
	got, err := s.store.LookupDemoToken(t.Context(), in.Identity.Token)
	if err != nil || got.ID != row.ID || got.UpdateAttempts != 1 {
		t.Fatalf("update: %+v %v", got, err)
	}
	life, _ := s.store.AppLife(42, row.App)
	if life.ExpiresAt != in.Now.Add(24*time.Hour).Unix() {
		t.Fatal("expiry changed")
	}
	s.store.db.Exec(`UPDATE demo_apps SET active_job_id='job' WHERE demo_id=?`, row.ID)
	if w := demoRequest(s, "Bearer "+in.Identity.Token, "192.0.2.1"); w.Code != 409 {
		t.Fatalf("active update: %d", w.Code)
	}
}
func TestDemoConfigOff(t *testing.T) {
	s := demoTestServer(t)
	s.cfg.Demo.Enabled = false
	if w := demoRequest(s, "", "192.0.2.1"); w.Code != 404 {
		t.Fatalf("off=%d", w.Code)
	}
	var count int
	s.store.db.QueryRow(`SELECT count(*) FROM demo_admissions`).Scan(&count)
	if count != 0 {
		t.Fatal("off spent budget")
	}
	if temporaryAppCap != 20 || cliTemporaryCreateBurst != 50 {
		t.Fatal("ordinary bounds changed")
	}
}
func TestDemoIdentityStatus(t *testing.T) {
	s := demoTestServer(t)
	in := demoTestAdmission(t, s.cfg.Demo)
	if _, err := s.store.ReserveDemo(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 61; i++ {
		r := httptest.NewRequest("GET", "/api/demo/jobs/unknown", nil)
		r.RemoteAddr = "192.0.2.1:1234"
		w := newDemoRecorder()
		s.mux.ServeHTTP(w, r)
		want := 404
		if i == 60 {
			want = 429
		}
		if w.Code != want || strings.Contains(w.Body.String(), in.Identity.Token) || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Retry-After") != "2" {
			t.Fatalf("status%d: %d %v %s", i, w.Code, w.Header(), w.Body.String())
		}
	}
}

type demoUnreadBody struct{ read bool }

func (b *demoUnreadBody) Read([]byte) (int, error) { b.read = true; return 0, io.EOF }
func (b *demoUnreadBody) Close() error             { return nil }
func TestDemoAdmissionBodyBounds(t *testing.T) {
	s := demoTestServer(t)
	r := httptest.NewRequest("POST", "/api/demo/apps", strings.NewReader(strings.Repeat("a", 5_000_001)))
	r.RemoteAddr = "192.0.2.1:1234"
	r.Header.Set("Content-Type", "application/gzip")
	w := newDemoRecorder()
	s.mux.ServeHTTP(w, r)
	if w.Code != 413 {
		t.Fatalf("oversize=%d", w.Code)
	}
	s.cfg.Demo.CreatePerIPDay = 1
	b := new(demoUnreadBody)
	r = httptest.NewRequest("POST", "/api/demo/apps", nil)
	r.Body = b
	r.RemoteAddr = "192.0.2.1:1234"
	w = newDemoRecorder()
	s.mux.ServeHTTP(w, r)
	if w.Code != 429 || b.read {
		t.Fatalf("budget before body: %d read=%v", w.Code, b.read)
	}
}

type demoRecorder struct{ *httptest.ResponseRecorder }

func newDemoRecorder() *demoRecorder                    { return &demoRecorder{httptest.NewRecorder()} }
func (w *demoRecorder) SetReadDeadline(time.Time) error { return nil }

func TestDemoConfigStartup(t *testing.T) {
	st, _ := demoTestStore(t)
	regPath := filepath.Join(t.TempDir(), "registry.db")
	reg, err := registry.Open(regPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		regMu.Lock()
		if cached := regCache[regPath]; cached != nil {
			cached.Close()
			delete(regCache, regPath)
		}
		regMu.Unlock()
		reg.Close()
	})
	if _, err := reg.CreateFleet(registry.Fleet{Name: "demo", Account: "shop", Bucket: "demo-data"}); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Demo: demoTestConfig(t), Origin: "https://console.example.com", AppsDomain: "apps.example.com", Registry: regPath, Releases: release.NewDirStore(t.TempDir())}
	if err := validateDemoConfig(cfg, st); err != nil {
		t.Fatalf("valid: %v", err)
	}
	for _, domain := range []string{"example.com", "console.example.com", "apps.example.com", "x.apps.example.com"} {
		bad := cfg
		bad.Demo.Domain = domain
		if err := validateDemoConfig(bad, st); err == nil {
			t.Errorf("overlap accepted: %s", domain)
		}
	}
	bad := cfg
	bad.Demo.Account = "ops"
	if err := validateDemoConfig(bad, st); err == nil {
		t.Fatal("ops accepted")
	}
	bad = cfg
	bad.Demo.Fleet = "missing"
	if err := validateDemoConfig(bad, st); err == nil {
		t.Fatal("missing fleet accepted")
	}
	bad = cfg
	bad.HostClaim = true
	if err := validateDemoConfig(bad, st); err == nil {
		t.Fatal("claims accepted")
	}
	if _, err := st.db.Exec(`INSERT INTO memberships(account_id,address,role,added_at) VALUES(42,'owner@example.com','owner',0)`); err != nil {
		t.Fatal(err)
	}
	if err := validateDemoConfig(cfg, st); err == nil {
		t.Fatal("holding account member accepted")
	}
	st.db.Exec(`DELETE FROM memberships WHERE account_id=42`)
	if _, err := cfg.Releases.Put(t.Context(), "domains/demo.example.com.json", []byte("unreadable"), ""); err != nil {
		t.Fatal(err)
	}
	if err := validateDemoConfig(cfg, st); err == nil {
		t.Fatal("customer claim overlap accepted")
	}
	cfg.Demo.Enabled = false
	cfg.Releases = demoFailStore{}
	if err := validateDemoConfig(cfg, st); err != nil {
		t.Fatalf("disabled consulted deployment: %v", err)
	}
}

type demoFailStore struct{ release.Store }

func (demoFailStore) List(context.Context, string) ([]string, error) {
	return nil, errors.New("injected")
}

func TestDemoAdmissionFailsClosed(t *testing.T) {
	s := demoTestServer(t)
	s.store.Close()
	b := new(demoUnreadBody)
	r := httptest.NewRequest("POST", "/api/demo/apps", nil)
	r.RemoteAddr = "192.0.2.1:1234"
	r.Body = b
	w := newDemoRecorder()
	s.mux.ServeHTTP(w, r)
	if w.Code != 503 || b.read {
		t.Fatalf("DB failure=%d, read=%v", w.Code, b.read)
	}
}

func TestDemoAdmissionReadDeadline(t *testing.T) {
	s := demoTestServer(t)
	r := httptest.NewRequest("POST", "/api/demo/apps", strings.NewReader("archive"))
	r.RemoteAddr = "192.0.2.1:1234"
	r.Header.Set("Content-Type", "application/gzip")
	w := &demoDeadlineRecorder{demoRecorder: newDemoRecorder()}
	before := time.Now()
	s.mux.ServeHTTP(w, r)
	if w.Code != 503 || len(w.deadlines) != 1 || w.deadlines[0].Sub(before) < 29*time.Second || w.deadlines[0].Sub(before) > 31*time.Second {
		t.Fatalf("deadline: %d %v", w.Code, w.deadlines)
	}
}

type demoDeadlineRecorder struct {
	*demoRecorder
	deadlines []time.Time
}

func (w *demoDeadlineRecorder) SetReadDeadline(at time.Time) error {
	w.deadlines = append(w.deadlines, at)
	return nil
}

func TestDemoAdmissionFreshNamespace(t *testing.T) {
	s := demoTestServer(t)
	s.cfg.Registry = filepath.Join(t.TempDir(), "registry.db")
	s.cfg.Releases = release.NewDirStore(t.TempDir())
	t.Cleanup(func() {
		regMu.Lock()
		defer regMu.Unlock()
		if reg := regCache[s.cfg.Registry]; reg != nil {
			reg.Close()
			delete(regCache, s.cfg.Registry)
		}
	})
	acct, err := s.store.AccountBySqid("shop")
	if err != nil || acct == nil {
		t.Fatal(acct, err)
	}
	name := "tmp-demo-bright-otter-42"
	if !reservedAppName(acct, name) {
		t.Fatal("demo namespace available to ordinary create")
	}
	if err := s.checkDemoFreshName(t.Context(), acct, name); err != nil {
		t.Fatalf("fresh name: %v", err)
	}
	if _, err := s.cfg.Releases.Put(t.Context(), "control/app-policy/shop/"+name+".json", []byte("stale policy"), ""); err != nil {
		t.Fatal(err)
	}
	if err := s.checkDemoFreshName(t.Context(), acct, name); err == nil {
		t.Fatal("fresh demo could inherit old policy")
	}
	if got, _, _ := s.claimAppWith(t.Context(), acct, "shop", "owner@example.com", "fleet/demo", false, regionReq{}, time.Time{}); got != claimReserved {
		t.Fatalf("ordinary creation on demo fleet: %v", got)
	}
}

func TestDemoAdmissionChunkedBodyCap(t *testing.T) {
	s := demoTestServer(t)
	r := httptest.NewRequest("POST", "/api/demo/apps", strings.NewReader(strings.Repeat("a", 5_000_001)))
	r.ContentLength = -1
	r.RemoteAddr = "192.0.2.1:1234"
	r.Header.Set("Content-Type", "application/gzip")
	w := newDemoRecorder()
	s.mux.ServeHTTP(w, r)
	if w.Code != 413 {
		t.Fatalf("chunked cap=%d", w.Code)
	}
}
