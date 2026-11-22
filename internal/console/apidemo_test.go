package console

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func demoTestServer(t *testing.T) *Server {
	t.Helper()
	st, _ := demoTestStore(t)
	s := &Server{store: st, cfg: demoTestDeploymentConfig(t), mux: http.NewServeMux(), storeWalks: newStoreWalkLocks()}
	s.media = s.newMediaJobs() // the demo purges retire media jobs (mediaPurgeRetire)
	demoTestWorker(t, s)
	s.registerDecls(func(d routeDecl) bool { return d.Gate == gateDemo })
	return s
}
func demoTestWorker(t *testing.T, s *Server) {
	t.Helper()
	s.demoJobs.peers = map[string]*demoPeer{"box": {name: "demo/box", token: "worker-token", ready: demobuild.WorkerReady{ServingProbe: 1, Capability: "anonymous-demo-v1", GOARCH: "arm64", BundleSHA256: strings.Repeat("a", 64), Slots: 1}, seen: time.Now()}}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: "demo", Label: "box", TokenHash: hashToken("worker-token"), Status: "active"}); err != nil {
		t.Fatal(err)
	}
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
		want := 400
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
		t.Fatal("invalid source reserved demo")
	}
	for i := 0; i < 70; i++ {
		w := demoRequest(s, "", fmt.Sprintf("198.51.100.%d", i+1))
		if w.Code != 400 {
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
	if w.Code != 400 {
		t.Fatalf("update %d %s", w.Code, w.Body.String())
	}
	got, err := s.store.LookupDemoUpdate(t.Context(), in.Identity.Token)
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
	cfg := demoTestDeploymentConfig(t)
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
	if err := validateDemoAdmissionState(t.Context(), bad, st); err == nil {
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
	if err := validateDemoAdmissionState(t.Context(), cfg, st); err == nil {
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
	if w.Code != 400 || len(w.deadlines) != 1 || w.deadlines[0].Sub(before) < 29*time.Second || w.deadlines[0].Sub(before) > 31*time.Second {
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

func demoTestDeploymentConfig(t *testing.T) Config {
	t.Helper()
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
	return cfg
}

func TestDemoConfigCatchallClaims(t *testing.T) {
	for _, tc := range []struct {
		host   string
		refuse bool
	}{
		{"*.shop.example.com", false},
		{"*.demo.example.com", true},
		{"*.shop.demo.example.com", true},
		{"*.example.com", true},
		{"*bad.example.com", true},
	} {
		t.Run(tc.host, func(t *testing.T) {
			st, _ := demoTestStore(t)
			cfg := demoTestDeploymentConfig(t)
			if _, err := cfg.Releases.Put(t.Context(), "domains/"+tc.host+".json", []byte("unreadable"), ""); err != nil {
				t.Fatal(err)
			}
			if err := validateDemoAdmissionState(t.Context(), cfg, st); (err != nil) != tc.refuse {
				t.Fatalf("refuse=%v: %v", tc.refuse, err)
			}
		})
	}
}

func TestDemoStatusIPv6AndOverflow(t *testing.T) {
	t.Run("IPv6 subnet", func(t *testing.T) {
		s := demoTestServer(t)
		for i := range 8192 {
			r := httptest.NewRequest("GET", "/api/demo/jobs/unknown", nil)
			r.RemoteAddr = net.JoinHostPort(fmt.Sprintf("2001:db8::%x", i), "1234")
			w := newDemoRecorder()
			s.mux.ServeHTTP(w, r)
			want := 404
			if i >= 60 {
				want = 429
			}
			if w.Code != want {
				t.Errorf("request %d: got %d, want %d", i, w.Code, want)
				break
			}
		}
		if len(s.demoStatus.entries) != 1 {
			t.Errorf("one /64 used %d entries", len(s.demoStatus.entries))
		}
		r := httptest.NewRequest("GET", "/api/demo/jobs/unknown", nil)
		r.RemoteAddr = "192.0.2.1:1234"
		w := newDemoRecorder()
		s.mux.ServeHTTP(w, r)
		if w.Code != 404 {
			t.Fatalf("fresh IPv4 status=%d", w.Code)
		}
	})
	t.Run("overflow", func(t *testing.T) {
		var l demoStatusLimiter
		now := time.Now()
		for i := range 8192 {
			if !l.allow(fmt.Sprintf("2001:db8:%x::1", i), now) {
				t.Fatalf("entry %d refused", i)
			}
		}
		for i := range 61 {
			got := l.allow(fmt.Sprintf("198.51.100.%d", i), now)
			if got != (i < 60) {
				t.Fatalf("overflow request %d allowed=%v", i, got)
			}
		}
		if len(l.entries) != 8192 {
			t.Fatalf("map grew: %d", len(l.entries))
		}
		if !l.allow("2001:db8::2", now) {
			t.Fatal("overflow drained an existing subnet")
		}
		if !l.allow("203.0.113.1", now.Add(time.Minute)) {
			t.Fatal("window did not recover")
		}
	})
}

func TestDemoAdmissionFullCeilingPreservesBudget(t *testing.T) {
	s := demoTestServer(t)
	s.cfg.Demo.MaxLive = 1
	in := demoTestAdmission(t, s.cfg.Demo)
	if _, err := s.store.ReserveDemo(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	for i := range 120 {
		b := new(demoUnreadBody)
		r := httptest.NewRequest("POST", "/api/demo/apps", nil)
		r.RemoteAddr = fmt.Sprintf("192.0.2.%d:1234", i+1)
		r.Body = b
		w := newDemoRecorder()
		s.mux.ServeHTTP(w, r)
		retry, _ := strconv.Atoi(w.Header().Get("Retry-After"))
		if w.Code != 429 || retry < 300 || b.read || !strings.Contains(w.Body.String(), demoCopy["DEMO-LIVE-LIMIT"]) {
			t.Errorf("full ceiling: status=%d retry=%d read=%v body=%s", w.Code, retry, b.read, w.Body.String())
			break
		}
	}
	var n int
	if err := s.store.db.QueryRow(`SELECT count(*) FROM demo_admissions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("full ceiling spent %d attempts", n)
	}
	// Expired but unpurged demos still occupy the ceiling.
	if _, err := s.store.db.Exec(`UPDATE apps SET expires_at=1 WHERE demo_id=?`, in.Identity.ID); err != nil {
		t.Fatal(err)
	}
	if w := demoRequest(s, "", "203.0.113.1"); w.Code != 429 {
		t.Fatalf("unpurged ceiling=%d", w.Code)
	}
	if _, err := s.store.db.Exec(`UPDATE demo_apps SET purged_at=1,host=NULL WHERE demo_id=?`, in.Identity.ID); err != nil {
		t.Fatal(err)
	}
	if w := demoRequest(s, "", "203.0.113.1"); w.Code != 400 {
		t.Fatalf("purged ceiling=%d", w.Code)
	}
	if err := s.store.db.QueryRow(`SELECT count(*) FROM demo_admissions`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("recovered budget=%d: %v", n, err)
	}
}

func TestDemoConfigDynamicStateRefusesAdmission(t *testing.T) {
	for _, kind := range []string{"orphan objects", "fleet routes", "orphan list failure"} {
		t.Run(kind, func(t *testing.T) {
			st, _ := demoTestStore(t)
			cfg := demoTestDeploymentConfig(t)
			if _, err := NewServer(cfg, st); err != nil {
				t.Fatalf("first enablement: %v", err)
			}
			switch kind {
			case "orphan objects":
				if _, err := cfg.Releases.Put(t.Context(), "apps/shop/tmp-demo-bright-otter-42/manifest.json", []byte("orphan"), ""); err != nil {
					t.Fatal(err)
				}
			case "fleet routes":
				reg, err := registry.Open(cfg.Registry)
				if err != nil {
					t.Fatal(err)
				}
				defer reg.Close()
				if err := reg.Upsert(registry.Route{Host: "orphan.demo.example.com", Account: "shop", App: "tmp-demo-bright-otter-42", Region: "fleet/demo"}); err != nil {
					t.Fatal(err)
				}
			case "orphan list failure":
				cfg.Releases = demoFailAppListStore{cfg.Releases}
			}
			var logs bytes.Buffer
			previous := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(previous)
			srv, err := NewServer(cfg, st)
			if err != nil {
				t.Fatalf("restart blocked by dynamic state: %v", err)
			}
			demoTestWorker(t, srv)
			if !strings.Contains(logs.String(), "DEMO-CONFIG") || !strings.Contains(logs.String(), kind) {
				t.Errorf("startup log lacks check: %s", &logs)
			}
			logs.Reset()
			b := new(demoUnreadBody)
			r := httptest.NewRequest("POST", "/api/demo/apps", nil)
			r.RemoteAddr = "192.0.2.1:1234"
			r.Body = b
			w := newDemoRecorder()
			srv.mux.ServeHTTP(w, r)
			if w.Code != 503 || b.read || !strings.Contains(w.Body.String(), demoCopy["DEMO-CONFIG"]) {
				t.Fatalf("admission: %d read=%v %s", w.Code, b.read, w.Body.String())
			}
			if logs.Len() != 0 {
				t.Errorf("unchanged startup verdict logged again: %s", &logs)
			}
			var n int
			if err := st.db.QueryRow(`SELECT count(*) FROM demo_admissions`).Scan(&n); err != nil || n != 0 {
				t.Fatalf("refusal spent budget: %d %v", n, err)
			}
			// Repairing the dynamic state restores admission on this server.
			switch kind {
			case "orphan objects":
				if err := cfg.Releases.Delete(t.Context(), "apps/shop/tmp-demo-bright-otter-42/manifest.json"); err != nil {
					t.Fatal(err)
				}
			case "fleet routes":
				reg, err := registry.Open(cfg.Registry)
				if err != nil {
					t.Fatal(err)
				}
				defer reg.Close()
				if err := reg.Delete("orphan.demo.example.com"); err != nil {
					t.Fatal(err)
				}
			case "orphan list failure":
				srv.cfg.Releases = cfg.Releases.(demoFailAppListStore).Store
			}
			logs.Reset()
			w = demoRequest(srv, "", "192.0.2.1")
			if w.Code != 503 || !strings.Contains(w.Body.String(), demoCopy["DEMO-CONFIG"]) {
				t.Fatalf("cached failure before expiry: %d %s", w.Code, w.Body.String())
			}
			expireDemoAdmissionCache(srv)
			w = demoRequest(srv, "", "192.0.2.1")
			if w.Code != 400 || !strings.Contains(w.Body.String(), demoCopy["DEMO-SOURCE"]) {
				t.Fatalf("repaired admission: %d %s", w.Code, w.Body.String())
			}
			if strings.Contains(logs.String(), "DEMO-CONFIG") {
				t.Fatalf("repaired state still refused: %s", &logs)
			}
			if err := st.db.QueryRow(`SELECT count(*) FROM demo_admissions`).Scan(&n); err != nil || n != 1 {
				t.Fatalf("repaired admission budget: %d %v", n, err)
			}
		})
	}
}

type demoFailAppListStore struct{ release.Store }

func (s demoFailAppListStore) List(ctx context.Context, prefix string) ([]string, error) {
	if strings.HasPrefix(prefix, "apps/") {
		return nil, errors.New("injected app list error")
	}
	return s.Store.List(ctx, prefix)
}

func TestDemoConfigOperatorDiagnostics(t *testing.T) {
	st, _ := demoTestStore(t)
	cfg := demoTestDeploymentConfig(t)
	cfg.Demo.Fleet = "missing"
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	if srv, err := NewServer(cfg, st); err != nil || srv.demoAdmissionReady(t.Context()) == nil {
		t.Fatal("fleet failure must refuse admission without killing boot")
	}
	if !strings.Contains(logs.String(), "DEMO-CONFIG") || !strings.Contains(logs.String(), "fleet ownership") {
		t.Fatalf("missing check diagnostic: %s", &logs)
	}
	logs.Reset()
	cfg.Demo.Fleet = "demo"
	cfg.Releases = demoFailStore{}
	if err := validateDemoAdmissionState(t.Context(), cfg, st); err == nil {
		t.Fatal("unreadable claims accepted")
	}
	if !strings.Contains(logs.String(), "domain claims") || !strings.Contains(logs.String(), "injected") {
		t.Fatalf("lost list error: %s", &logs)
	}
}

// Count only the holding-account scan, not the separate domain-claims scan.
type demoCountingListStore struct {
	release.Store
	calls atomic.Int64
}

func (s *demoCountingListStore) List(ctx context.Context, prefix string) ([]string, error) {
	if strings.HasPrefix(prefix, "apps/") {
		s.calls.Add(1)
	}
	return s.Store.List(ctx, prefix)
}

func TestDemoAdmissionListBounded(t *testing.T) {
	for _, exhausted := range []bool{false, true} {
		t.Run(fmt.Sprintf("exhausted=%v", exhausted), func(t *testing.T) {
			s := demoTestServer(t)
			counted := &demoCountingListStore{Store: s.cfg.Releases}
			s.cfg.Releases = counted
			if exhausted {
				for range s.cfg.Demo.CreatePerIPDay {
					if err := s.store.SpendDemoCreate(t.Context(), "192.0.2.1", time.Now(), s.cfg.Demo); err != nil {
						t.Fatal(err)
					}
				}
			}
			var wg sync.WaitGroup
			for range 20 {
				wg.Go(func() {
					for range 5 {
						w := demoRequest(s, "", "192.0.2.1")
						if w.Code != 429 && (exhausted || w.Code != 400) {
							t.Errorf("response: %d %s", w.Code, w.Body.String())
						}
					}
				})
			}
			wg.Wait()
			want := int64(1)
			if exhausted {
				want = 0
			}
			if got := counted.calls.Load(); got != want {
				t.Fatalf("100 requests: holding LIST calls=%d, want %d", got, want)
			}
		})
	}
}

func expireDemoAdmissionCache(s *Server) {
	s.demoAdmission.mu.Lock()
	defer s.demoAdmission.mu.Unlock()
	s.demoAdmission.expiresAt = time.Now().Add(-time.Second)
}

type demoCancelDuringListStore struct {
	release.Store
	cancel context.CancelFunc
	calls  int
}

func (s *demoCancelDuringListStore) List(ctx context.Context, prefix string) ([]string, error) {
	if strings.HasPrefix(prefix, "apps/") {
		s.calls++
		s.cancel()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	return s.Store.List(ctx, prefix)
}

func TestDemoAdmissionCallerCancellation(t *testing.T) {
	s := demoTestServer(t)
	if err := s.demoAdmissionReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	expireDemoAdmissionCache(s)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store := &demoCancelDuringListStore{Store: s.cfg.Releases, cancel: cancel}
	s.cfg.Releases = store
	r := httptest.NewRequest("POST", "/api/demo/apps", strings.NewReader("archive")).WithContext(ctx)
	r.RemoteAddr = "192.0.2.1:1234"
	r.Header.Set("Content-Type", "application/gzip")
	s.mux.ServeHTTP(newDemoRecorder(), r)
	if !errors.Is(ctx.Err(), context.Canceled) || store.calls != 1 {
		t.Fatalf("request was not cancelled during refresh: context=%v, LIST calls=%d", ctx.Err(), store.calls)
	}
	// The invalid archive reaches source validation after admission passes.
	w := demoRequest(s, "", "192.0.2.2")
	if w.Code != 400 || !strings.Contains(w.Body.String(), demoCopy["DEMO-SOURCE"]) {
		t.Fatalf("fresh create refused after caller cancellation: %d %s", w.Code, w.Body.String())
	}
	if store.calls != 1 {
		t.Fatalf("fresh create did not reuse the healthy verdict: LIST calls=%d", store.calls)
	}
	var attempts int
	if err := s.store.db.QueryRow(`SELECT count(*) FROM demo_admissions`).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatalf("create attempts=%d, want only the fresh caller's attempt: %v", attempts, err)
	}
}

func TestDemoAdmissionCacheRefresh(t *testing.T) {
	s := demoTestServer(t)
	counted := &demoCountingListStore{Store: s.cfg.Releases}
	s.cfg.Releases = counted
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	wave := func(wantError bool, wantCalls int64) {
		t.Helper()
		var wg sync.WaitGroup
		for range 50 {
			wg.Go(func() {
				if err := s.demoAdmissionReady(t.Context()); (err != nil) != wantError {
					t.Errorf("admission error=%v, wantError=%v", err, wantError)
				}
			})
		}
		wg.Wait()
		if got := counted.calls.Load(); got != wantCalls {
			t.Fatalf("LIST calls=%d, want %d", got, wantCalls)
		}
	}
	wave(false, 1)
	if ttl := time.Until(s.demoAdmission.expiresAt); ttl < 30*time.Second || ttl > 60*time.Second {
		t.Fatalf("cache TTL=%s", ttl)
	}
	expireDemoAdmissionCache(s)
	wave(false, 2)
	if logs.Len() != 0 {
		t.Fatalf("unchanged healthy verdict logged: %s", &logs)
	}
	counted.Store = demoFailAppListStore{counted.Store}
	expireDemoAdmissionCache(s)
	wave(true, 3)
	if strings.Count(logs.String(), "orphan list failure") != 1 {
		t.Fatalf("failure log: %s", &logs)
	}
	logs.Reset()
	// Failed verdicts are cached too, including across unchanged refreshes.
	wave(true, 3)
	expireDemoAdmissionCache(s)
	wave(true, 4)
	if logs.Len() != 0 {
		t.Fatalf("unchanged failure logged: %s", &logs)
	}
	counted.Store = counted.Store.(demoFailAppListStore).Store
	wave(true, 4)
	expireDemoAdmissionCache(s)
	wave(false, 5)
	wave(false, 5)
	if strings.Count(logs.String(), "demo admission ready") != 1 {
		t.Fatalf("recovery log: %s", &logs)
	}
}

func TestDemoAdmissionStartupCache(t *testing.T) {
	st, _ := demoTestStore(t)
	cfg := demoTestDeploymentConfig(t)
	counted := &demoCountingListStore{Store: cfg.Releases}
	cfg.Releases = counted
	s, err := NewServer(cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	demoTestWorker(t, s)
	for range 20 {
		if w := demoRequest(s, "", "192.0.2.1"); w.Code != 400 {
			t.Fatalf("response=%d", w.Code)
		}
	}
	if got := counted.calls.Load(); got != 1 {
		t.Fatalf("startup plus requests: LIST calls=%d, want 1", got)
	}
	expireDemoAdmissionCache(s)
	if w := demoRequest(s, "", "192.0.2.1"); w.Code != 400 {
		t.Fatalf("response=%d", w.Code)
	}
	if got := counted.calls.Load(); got != 2 {
		t.Fatalf("expired cache: LIST calls=%d, want 2", got)
	}
}

func TestDemoAdmissionCheapRefusalsSkipList(t *testing.T) {
	for _, kind := range []string{"global", "ceiling", "update budget", "update busy"} {
		t.Run(kind, func(t *testing.T) {
			s := demoTestServer(t)
			counted := &demoCountingListStore{Store: s.cfg.Releases}
			s.cfg.Releases = counted
			token := ""
			want := 429
			if kind == "global" {
				s.cfg.Demo.CreateGlobalDay = 1
				if err := s.store.SpendDemoCreate(t.Context(), "198.51.100.1", time.Now(), s.cfg.Demo); err != nil {
					t.Fatal(err)
				}
			} else {
				in := demoTestAdmission(t, s.cfg.Demo)
				row, err := s.store.ReserveDemo(t.Context(), in)
				if err != nil {
					t.Fatal(err)
				}
				switch kind {
				case "ceiling":
					s.cfg.Demo.MaxLive = 1
				case "update budget":
					token = "Bearer " + in.Identity.Token
					_, err = s.store.db.Exec(`UPDATE demo_apps SET update_attempts=60 WHERE demo_id=?`, row.ID)
				case "update busy":
					token = "Bearer " + in.Identity.Token
					want = 409
					_, err = s.store.db.Exec(`UPDATE demo_apps SET active_job_id='job' WHERE demo_id=?`, row.ID)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			for range 100 {
				if w := demoRequest(s, token, "192.0.2.1"); w.Code != want {
					t.Fatalf("response=%d, want %d", w.Code, want)
				}
			}
			if got := counted.calls.Load(); got != 0 {
				t.Fatalf("refused requests: LIST calls=%d, want 0", got)
			}
		})
	}
}

func TestDemoAdmissionUpdateListBounded(t *testing.T) {
	s := demoTestServer(t)
	counted := &demoCountingListStore{Store: s.cfg.Releases}
	s.cfg.Releases = counted
	in := demoTestAdmission(t, s.cfg.Demo)
	if _, err := s.store.ReserveDemo(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	for i := range 61 {
		want := 400
		if i == 60 {
			want = 429
		}
		if w := demoRequest(s, "Bearer "+in.Identity.Token, "192.0.2.1"); w.Code != want {
			t.Fatalf("update %d: response=%d, want %d", i+1, w.Code, want)
		}
	}
	if got := counted.calls.Load(); got != 1 {
		t.Fatalf("updates: LIST calls=%d, want 1", got)
	}
}

func TestDemoTransientBootChecks(t *testing.T) {
	for _, kind := range []string{"claims", "registry"} {
		t.Run(kind, func(t *testing.T) {
			st, _ := demoTestStore(t)
			cfg := demoTestDeploymentConfig(t)
			if kind == "claims" {
				cfg.Releases = demoFailStore{cfg.Releases}
			} else {
				cfg.Registry = filepath.Join(t.TempDir(), "missing", "registry.db")
			}
			srv, err := NewServer(cfg, st)
			if err != nil {
				t.Fatalf("transient %s failure killed boot: %v", kind, err)
			}
			if err := srv.demoAdmissionReady(t.Context()); err == nil {
				t.Fatal("admission accepted unavailable state")
			}
		})
	}
}
func TestDemoWorkerOutagePreservesAttempts(t *testing.T) {
	for _, update := range []bool{false, true} {
		t.Run(fmt.Sprint(update), func(t *testing.T) {
			s, _ := demoJobServer(t)
			token := ""
			var id string
			if update {
				in := demoTestAdmission(t, s.cfg.Demo)
				d, err := s.store.ReserveDemo(t.Context(), in)
				if err != nil {
					t.Fatal(err)
				}
				id, token = d.ID, "Bearer "+in.Identity.Token
				if _, err := s.store.db.Exec(`UPDATE demo_apps SET assigned_box='offline' WHERE demo_id=?`, id); err != nil {
					t.Fatal(err)
				}
			} else {
				s.demoJobs.peers = nil
			}
			for range 3 {
				w := demoRequest(s, token, "192.0.2.1")
				if w.Code != 503 {
					t.Errorf("outage status=%d want 503", w.Code)
				}
			}
			var n int
			if err := s.store.db.QueryRow(`SELECT count(*) FROM demo_admissions`).Scan(&n); err != nil || n != 0 {
				t.Fatalf("create attempts=%d err=%v", n, err)
			}
			if update {
				if err := s.store.db.QueryRow(`SELECT update_attempts FROM demo_apps WHERE demo_id=?`, id).Scan(&n); err != nil || n != 0 {
					t.Fatalf("update attempts=%d err=%v", n, err)
				}
			}
		})
	}
}
