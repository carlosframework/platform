package console

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgeproof"
	"github.com/carlosframework/platform/internal/registry"
)

func TestDemoAPIAliasBudgetIdentity(t *testing.T) {
	s := demoTestServer(t)
	s.cfg.DemoAPIOrigin = "https://example.com"
	s.cfg.Demo.CreatePerIPDay = 2
	key := []byte(strings.Repeat("k", 32))
	if _, err := s.cfg.Releases.Put(t.Context(), edgeproof.MeshKeyObject, []byte(hex.EncodeToString(key)), ""); err != nil {
		t.Fatal(err)
	}
	const client, other, peer, forged = "192.0.2.1", "192.0.2.2", "127.0.0.1", "203.0.113.9"
	send := func(ip, method string) int {
		path := "/api/demo/apps"
		if method == "GET" {
			path = "/api/demo/jobs/" + strings.Repeat("A", 43)
		}
		r := httptest.NewRequest(method, s.cfg.Origin+path, strings.NewReader("invalid archive"))
		r.RemoteAddr = peer + ":1234"
		r.Header.Set("Content-Type", "application/gzip")
		r.Header.Set("Forwarded", "for="+forged)
		r.Header.Set("X-Real-IP", forged)
		r.Header.Set("X-Forwarded-For", ip)
		r.Header.Set(edgeproof.Header, edgeproof.Sign(key, r.Host, ip, time.Now()))
		if s.clientIP(r) != ip {
			t.Fatal("signed client lost before admission")
		}
		w := newDemoRecorder()
		s.mux.ServeHTTP(w, r)
		return w.Code
	}
	for i, want := range []int{400, 400, 429} {
		if got := send(client, "POST"); got != want {
			t.Fatalf("create %d: status=%d want=%d", i, got, want)
		}
	}
	// A spent client is refused by the read-only check even when worker
	// readiness would otherwise refuse it. This distinguishes check from spend.
	peers := s.demoJobs.peers
	s.demoJobs.peers = nil
	if got := send(client, "POST"); got != 429 {
		t.Fatalf("check before readiness: %d", got)
	}
	s.demoJobs.peers = peers
	if got := send(other, "POST"); got != 400 {
		t.Fatalf("independent create: %d", got)
	}
	for _, ip := range []string{client, other} {
		if got := send(ip, "GET"); got != 404 {
			t.Fatalf("status: %d", got)
		}
	}
	var salt []byte
	if err := s.store.db.QueryRow(`SELECT ip_salt FROM demo_settings WHERE id=1`).Scan(&salt); err != nil {
		t.Fatal(err)
	}
	for ip, want := range map[string]int{client: 2, other: 1, peer: 0, forged: 0} {
		budget, err := demo.BudgetIP(ip)
		if err != nil {
			t.Fatal(err)
		}
		mac := hmac.New(sha256.New, salt)
		mac.Write([]byte(budget))
		var count int
		if err := s.store.db.QueryRow(`SELECT count(*) FROM demo_admissions WHERE ip_hash=?`, mac.Sum(nil)).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != want {
			t.Errorf("create budget %s: %d want %d", ip, count, want)
		}
		statusWant := 0
		if want > 0 {
			statusWant = 1
		}
		if s.demoStatus.entries[budget].count != statusWant {
			t.Errorf("status budget %s attributed incorrectly", ip)
		}
		err = s.store.CheckDemoCreateBudget(t.Context(), ip, time.Now(), s.cfg.Demo)
		if errors.Is(err, ErrDemoCreateLimit) != (ip == client) || err != nil && !errors.Is(err, ErrDemoCreateLimit) {
			t.Errorf("check budget %s: %v", ip, err)
		}
	}
	var apps int
	if err := s.store.db.QueryRow(`SELECT count(*) FROM demo_apps`).Scan(&apps); err != nil || apps != 0 {
		t.Fatal("invalid archives created an app")
	}
}

func TestDemoClaimAPIOrigin(t *testing.T) {
	s, _, _ := claimTestServer(t)
	s.cfg.DemoAPIOrigin = "https://example.com"
	key := []byte(strings.Repeat("k", 32))
	if _, err := s.cfg.Releases.Put(t.Context(), edgeproof.MeshKeyObject, []byte(hex.EncodeToString(key)), ""); err != nil {
		t.Fatal(err)
	}
	for _, peer := range []string{"192.0.2.1:1234", "127.0.0.1:1234"} {
		for _, path := range []string{"/api/demo/claims", "/api/demo/claims/verify", "/api/demo/claims/select", "/api/demo/claims/status"} {
			for _, origin := range []string{"", s.cfg.Origin, s.cfg.DemoAPIOrigin, "https://other.example.com", "https://example.com/", "null"} {
				method := "POST"
				if strings.HasSuffix(path, "/status") {
					method = "GET"
				}
				r := httptest.NewRequest(method, s.cfg.Origin+path, strings.NewReader(`{}`))
				r.RemoteAddr = peer
				r.Header.Set("X-Forwarded-For", "192.0.2.1")
				r.Header.Set(edgeproof.Header, edgeproof.Sign(key, r.Host, "192.0.2.1", time.Now()))
				r.Header.Set("Origin", origin)
				w := httptest.NewRecorder()
				s.mux.ServeHTTP(w, r)
				want := 403
				if origin == "" || origin == s.cfg.Origin || origin == s.cfg.DemoAPIOrigin {
					want = 401
					if path == "/api/demo/claims" {
						want = 400
					}
				}
				if w.Code != want || w.Header().Get("Cache-Control") != "no-store" || len(w.Result().Cookies()) != 0 {
					t.Errorf("%s origin %q: status=%d want=%d", path, origin, w.Code, want)
				}
				r.Header.Set("Origin", s.cfg.DemoAPIOrigin)
				r.Header.Set("Sec-Fetch-Site", "cross-site")
				if s.demoClaimOrigin(r) {
					t.Errorf("%s accepted cross-site fetch", path)
				}
			}
		}
	}
	for _, path := range []string{"/demo/claim", "/demo/claim/kept", "/demo/claim/intent", "/demo/claim/prove", "/demo/claim/select"} {
		r := httptest.NewRequest("POST", s.cfg.Origin+path, nil)
		r.Header.Set("Origin", s.cfg.DemoAPIOrigin)
		if s.demoClaimOrigin(r) {
			t.Errorf("browser claim accepted site origin: %s", path)
		}
	}
}

func TestDemoClaimAliasDispatch(t *testing.T) {
	t.Setenv("CARLOS_DEMO_API_ORIGIN", "https://example.com")
	t.Setenv("CARLOS_DEMO_API_CONSOLE_ORIGIN", "https://console.example.com")
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	e, err := edge.New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	// An allowed alias reaches the missing-key refusal. Unknown operations
	// must stop at the namespace's 404, before any proxy is selected.
	for _, host := range []string{"example.com", "console.example.com"} {
		for _, route := range []struct{ method, path string }{
			{"POST", "/api/demo/apps"}, {"GET", "/api/demo/jobs/unknown"},
			{"POST", "/api/demo/claims"}, {"POST", "/api/demo/claims/verify"},
			{"POST", "/api/demo/claims/select"}, {"GET", "/api/demo/claims/status"},
		} {
			r := httptest.NewRequest(route.method, route.path, nil)
			r.Host = host
			w := httptest.NewRecorder()
			e.ServeHTTP(w, r)
			if w.Code != 503 || w.Header().Get("Retry-After") != "2" || w.Header().Get("Cache-Control") != "no-store, private" {
				t.Errorf("%s %s on %s: status=%d headers=%v", route.method, route.path, host, w.Code, w.Header())
			}
		}
	}
	for _, path := range []string{"/api/demo/claims/unknown", "/api/demo/claims/", "/api/demo/claims?token=secret", "/api/demo/%63laims"} {
		r := httptest.NewRequest("POST", path, nil)
		r.Host = "example.com"
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		if w.Code != 404 || w.Body.Len() != 0 {
			t.Errorf("noncanonical claim route %s: status=%d", path, w.Code)
		}
	}
}

func TestDemoAPIProofRequiredClaimExpiry(t *testing.T) {
	s, mail, token := claimTestServer(t)
	s.cfg.DemoAPIOrigin = "https://example.com"
	key := []byte(strings.Repeat("k", 32))
	if _, err := s.cfg.Releases.Put(t.Context(), edgeproof.MeshKeyObject, []byte(hex.EncodeToString(key)), ""); err != nil {
		t.Fatal(err)
	}
	s.markEdgeProofSeen()
	now, expire := demoAPIProofClock(s)
	const client, peer, forged = "192.0.2.1", "127.0.0.1", "203.0.113.9"
	send := func(path string, fields map[string]string) *httptest.ResponseRecorder {
		b, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", s.cfg.Origin+path, &demoAPIExpiryBody{Reader: strings.NewReader(string(b)), expire: expire})
		r.RemoteAddr = peer + ":1234"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Forwarded", "for="+forged)
		r.Header.Set("X-Real-IP", forged)
		r.Header.Set("X-Forwarded-For", client)
		r.Header.Set(edgeproof.Header, edgeproof.Sign(key, r.Host, client, now()))
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		if w.Body.Len() == 0 {
			// requireDemoAPIProof's refusal is an empty 503 by design.
			t.Fatalf("%s: empty reply: status = %d, headers = %v", path, w.Code, w.Header())
		}
		if edgeproof.Verify(key, nil, r.Host, client, r.Header.Get(edgeproof.Header), now()) {
			t.Fatal("proof did not expire during body read")
		}
		var response map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if raw, ok := response["kept_url"]; ok {
			// This browser-only handoff is the sole console-origin exception.
			var link string
			prefix := s.cfg.Origin + "/demo/claim/kept#k="
			if json.Unmarshal(raw, &link) != nil || path != "/api/demo/claims/verify" || w.Code != 202 || !strings.HasPrefix(link, prefix) || len(link) != len(prefix)+43 {
				t.Fatal("invalid browser handoff")
			}
			delete(response, "kept_url")
		}
		rest, err := json.Marshal(response)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(rest), "console.example.com") {
			t.Fatal("ordinary agent reply names console host")
		}
		return w
	}
	check := func(name string, window *keyedWindow, want int) {
		t.Helper()
		s.limits.mu.Lock()
		defer s.limits.mu.Unlock()
		for _, ip := range []string{client, peer, forged} {
			n := 0
			if ip == client {
				n = want
			}
			if got := window.count(ip, time.Now().Add(-time.Hour)); got != n {
				t.Errorf("%s for %s = %d, want %d", name, ip, got, n)
			}
		}
	}
	w := send("/api/demo/claims", map[string]string{"claimToken": token, "email": "shop@example.com"})
	if w.Code != 202 {
		t.Fatalf("start status = %d", w.Code)
	}
	var start struct {
		Flow string `json:"flowToken"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &start); err != nil || start.Flow == "" {
		t.Fatal("missing claim flow")
	}
	code, _ := claimMail(t, s, mail)
	check("submit", &s.limits.submits, 1)
	check("send", &s.limits.ipSends, 1)
	w = send("/api/demo/claims/verify", map[string]string{"flowToken": start.Flow, "code": "wrong"})
	if w.Code != 401 {
		t.Fatalf("wrong-code status = %d", w.Code)
	}
	check("guess", &s.limits.ipWrong, 1)
	w = send("/api/demo/claims/verify", map[string]string{"flowToken": start.Flow, "code": code})
	if w.Code != 202 {
		t.Fatalf("verify status = %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"kept_url":`) {
		t.Fatal("creation omitted browser handoff")
	}
	check("signup", &s.limits.ipNewPeople, 1)
	check("guess", &s.limits.ipWrong, 1)
	op, err := s.store.demoClaimOpForFlow(t.Context(), hashToken(start.Flow))
	if err != nil {
		t.Fatal(err)
	}
	// The proved flow can poll and select without a browser Origin.
	for _, path := range []string{"/api/demo/claims/status", "/api/demo/claims/select"} {
		method, body := "GET", ""
		if strings.HasSuffix(path, "/select") {
			method = "POST"
			b, _ := json.Marshal(map[string]string{"flowToken": start.Flow, "accountId": op.Target.Sqid})
			body = string(b)
		}
		r := httptest.NewRequest(method, s.cfg.Origin+path, strings.NewReader(body))
		r.RemoteAddr = peer + ":1234"
		r.Header.Set("Authorization", "Bearer "+start.Flow)
		r.Header.Set("X-Forwarded-For", client)
		r.Header.Set(edgeproof.Header, edgeproof.Sign(key, r.Host, client, now()))
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		want := http.StatusAccepted
		if w.Code != want {
			t.Fatalf("%s status = %d", path, w.Code)
		}
		if strings.Contains(w.Body.String(), "console.example.com") {
			t.Fatal("agent reply names console host")
		}
	}
}
