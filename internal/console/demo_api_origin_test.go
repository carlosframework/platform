package console

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/edgeproof"
	"github.com/carlosframework/platform/internal/registry"
)

func TestDemoPublicAPIOrigin(t *testing.T) {
	for _, origin := range []string{"", "https://example.com"} {
		for _, forged := range []bool{false, true} {
			t.Run(origin+"/"+map[bool]string{false: "canonical", true: "forged"}[forged], func(t *testing.T) {
				s, _ := demoJobServer(t)
				s.cfg.Origin = "https://console.example.com"
				s.cfg.DemoAPIOrigin = origin
				r := httptest.NewRequest("POST", s.cfg.Origin+"/api/demo/apps", bytes.NewReader(demoHTTPSource(t)))
				r.RemoteAddr = "192.0.2.1:1234"
				r.Header.Set("Content-Type", "application/gzip")
				if forged {
					r.Host = "forged.example.com"
					r.Header.Set("X-Forwarded-Host", "forged.example.com")
				}
				w := newDemoRecorder()
				s.mux.ServeHTTP(w, r)
				if w.Code != 202 {
					t.Fatalf("publish status = %d", w.Code)
				}
				var got map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
					t.Fatal("invalid publish JSON")
				}
				want := origin
				if want == "" {
					want = s.cfg.Origin
				}
				job, _ := got["jobId"].(string)
				token, _ := got["claimToken"].(string)
				if len(got) != 7 || job == "" || got["statusUrl"] != want+"/api/demo/jobs/"+job {
					t.Error("wrong status URL or response shape")
				}
				link, _ := got["claimUrl"].(string)
				code, ok := strings.CutPrefix(link, s.cfg.Origin+"/demo/claim#")
				if token == "" || !ok || code == token {
					t.Error("browser claim origin or fragment changed")
				}
				if _, err := s.store.LookupDemoClaim(t.Context(), code); err != nil {
					t.Errorf("claim link fragment is not the claim code: %v", err)
				}
			})
		}
	}
	t.Run("construction", func(t *testing.T) {
		st, _ := demoTestStore(t)
		for _, raw := range []string{"", "https://example.com", "https://shop.example.com", "https://xn--bcher-kva.example.com"} {
			s, err := NewServer(Config{Origin: "https://console.example.com", DemoAPIOrigin: raw}, st)
			if err != nil {
				t.Fatalf("valid origin rejected: %v", err)
			}
			want := raw
			if want == "" {
				want = s.cfg.Origin
			}
			if s.demoAPIOrigin() != want {
				t.Error("origin fallback changed")
			}
		}
		for _, raw := range []string{"http://example.com", "//example.com", "https://example.com/", "https://example.com/path", "https://example.com?", "https://example.com?x=1", "https://example.com#", "https://example.com#x", "https://user:secret@example.com", "https://example.com:443", "https://example.com:", "https://example.com:8443", "https://*.example.com", "https://127.0.0.1", "https://127.1", "https://0x7f.1", "https://1.2.3", "https://1.2.3.4.5", "https://2130706433.0", "https://example.123", "https://example.0x7f", "https://[::1]", "https://EXAMPLE.com", "HTTPS://example.com", "https://example.com.", " https://example.com", "https://example.com\n", "https://-shop.example.com", "https://shop_.example.com", "https://localhost", "https://" + strings.Repeat("a", 64) + ".com"} {
			if _, err := NewServer(Config{Origin: "https://console.example.com", DemoAPIOrigin: raw}, st); err == nil {
				t.Error("invalid origin accepted")
			} else if strings.Contains(err.Error(), "secret") {
				t.Error("origin diagnostic leaked credentials")
			}
		}
	})
}

func TestDemoAPIProofRequired(t *testing.T) {
	current := []byte(strings.Repeat("a", 32))
	next := []byte(strings.Repeat("b", 32))
	for _, seen := range []bool{false, true} {
		t.Run(map[bool]string{false: "before-latch", true: "after-latch"}[seen], func(t *testing.T) {
			s := demoTestServer(t)
			s.cfg.DemoAPIOrigin = "https://example.com"
			s.cfg.Origin = "https://console.example.com"
			s.cfg.EdgeIPs = []string{"198.51.100.9"}
			s.edgeProof.loaded.Store(true)
			s.edgeProof.seen.Store(seen)
			for object, key := range map[string][]byte{edgeproof.MeshKeyObject: current, edgeproof.NextMeshKeyObject: next} {
				if _, err := s.cfg.Releases.Put(t.Context(), object, []byte(hex.EncodeToString(key)), ""); err != nil {
					t.Fatal(err)
				}
			}
			for _, peer := range []string{"127.0.0.1:1234", "[::1]:1234", "198.51.100.9:1234"} {
				for _, bad := range []string{"missing", "duplicate", "invalid", "rotation-mismatch", "wrong-host", "replayed-app-host", "expired", "missing-xff", "duplicate-xff", "chain", "whitespace", "noncanonical", "zone"} {
					for _, path := range []string{"/api/demo/apps", "/api/demo/jobs/" + strings.Repeat("A", 43), "/api/demo/claims", "/api/demo/claims/verify", "/api/demo/claims/select", "/api/demo/claims/status"} {
						body := &demoUnreadBody{}
						method := "GET"
						if path == "/api/demo/apps" || path == "/api/demo/claims" || path == "/api/demo/claims/verify" || path == "/api/demo/claims/select" {
							method = "POST"
						}
						r := httptest.NewRequest(method, "https://console.example.com"+path, body)
						r.RemoteAddr = peer
						xff := "192.0.2.1"
						switch bad {
						case "missing-xff":
							xff = ""
						case "chain":
							xff = "192.0.2.2, 192.0.2.1"
						case "whitespace":
							xff = " 192.0.2.1"
						case "noncanonical":
							xff = "2001:0db8::1"
						case "zone":
							xff = "fe80::1%eth0"
						}
						r.Header.Set("X-Forwarded-For", xff)
						proof := edgeproof.Sign(current, r.Host, xff, time.Now())
						switch bad {
						case "missing":
							proof = ""
						case "invalid":
							proof = "invalid"
						case "rotation-mismatch":
							proof = edgeproof.Sign([]byte(strings.Repeat("c", 32)), r.Host, xff, time.Now())
						case "wrong-host":
							proof = edgeproof.Sign(current, "shop.example.com", xff, time.Now())
						case "replayed-app-host":
							r.Host = "shop.example.com"
							proof = edgeproof.Sign(current, r.Host, xff, time.Now())
						case "expired":
							proof = edgeproof.Sign(current, r.Host, xff, time.Now().Add(-2*edgeproof.Skew))
						}
						if proof != "" {
							r.Header.Set(edgeproof.Header, proof)
						}
						if bad == "duplicate" {
							r.Header.Add(edgeproof.Header, proof)
						}
						if bad == "duplicate-xff" {
							r.Header.Add("X-Forwarded-For", xff)
						}
						w := newDemoRecorder()
						s.mux.ServeHTTP(w, r)
						if w.Code != 503 || w.Body.Len() != 0 || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Retry-After") != "2" || body.read {
							t.Errorf("%s %s %s: status=%d body-read=%v", peer, bad, path, w.Code, body.read)
						}
					}
				}
			}
			var attempts int
			if err := s.store.db.QueryRow(`SELECT count(*) FROM demo_admissions`).Scan(&attempts); err != nil {
				t.Fatal(err)
			}
			if attempts != 0 || len(s.demoStatus.entries) != 0 || s.demoStatus.overflow.count != 0 {
				t.Fatal("proof refusal spent budget")
			}
			if s.edgeProof.seen.Load() != seen {
				t.Fatal("refused proof changed latch")
			}
			for _, peer := range []string{"127.0.0.1:1234", "198.51.100.9:1234"} {
				for _, key := range [][]byte{current, next} {
					for _, ip := range []string{"192.0.2.1", "2001:db8::1"} {
						r := httptest.NewRequest("GET", "https://console.example.com/api/demo/jobs/"+strings.Repeat("A", 43), nil)
						r.RemoteAddr = peer
						r.Header.Set("X-Forwarded-For", ip)
						r.Header.Set(edgeproof.Header, edgeproof.Sign(key, r.Host, ip, time.Now()))
						w := newDemoRecorder()
						s.mux.ServeHTTP(w, r)
						if w.Code != 404 || s.clientIP(r) != ip {
							t.Errorf("valid proof status=%d or wrong client IP", w.Code)
						}
						budget, err := demo.BudgetIP(ip)
						if err != nil {
							t.Fatal(err)
						}
						if s.demoStatus.entries[budget].count == 0 {
							t.Fatal("status did not debit verified client")
						}
						r.Method = "POST"
						r.URL.Path = "/api/demo/apps"
						r.Body = http.NoBody
						r.Header.Set("Authorization", "invalid")
						w = newDemoRecorder()
						s.mux.ServeHTTP(w, r)
						if w.Code != 401 {
							t.Errorf("valid publish proof status=%d, want 401", w.Code)
						}
					}
				}
			}
		})
	}
	for _, origin := range []string{"", "https://example.com"} {
		t.Run("peer-"+origin, func(t *testing.T) {
			s := demoTestServer(t)
			s.cfg.DemoAPIOrigin = origin
			r := httptest.NewRequest("GET", "https://console.example.com/api/demo/jobs/"+strings.Repeat("A", 43), nil)
			r.RemoteAddr = "192.0.2.9:1234"
			r.Header.Set("X-Forwarded-For", "192.0.2.100")
			r.Header.Set(edgeproof.Header, "forged")
			w := newDemoRecorder()
			s.mux.ServeHTTP(w, r)
			if w.Code != 404 || s.clientIP(r) != "192.0.2.9" {
				t.Fatal("untrusted peer used forwarding headers")
			}
			if origin == "" {
				r.RemoteAddr = "127.0.0.1:1234"
				w = newDemoRecorder()
				s.mux.ServeHTTP(w, r)
				if w.Code != 404 || s.clientIP(r) != "192.0.2.100" {
					t.Fatal("unconfigured legacy forwarding changed")
				}
			}
		})
	}
}

func TestDemoAPIHostOwnership(t *testing.T) {
	t.Run("catchall parent", func(t *testing.T) {
		s := &Server{cfg: Config{Origin: "https://console.example.net", DemoAPIOrigin: "https://www.example.com"}}
		if !s.catchallParentRefused(namespaceView{}, "example.com", "shop") {
			t.Error("catch-all could cover configured public API host")
		}
		if s.catchallParentRefused(namespaceView{}, "other.example.net", "shop") {
			t.Error("configured public API host reserved unrelated catch-all")
		}
	})
	fx := newConsoleFixture(t)
	s := fx.srv
	s.cfg.DemoAPIOrigin = "https://example.com"
	now := time.Now()
	if err := fx.st.CreateAccount(42, "shop", "shop", "owner@example.com", now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(42, "shop", "owner@example.com", now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(42, "member@example.com", RoleMember, now); err != nil {
		t.Fatal(err)
	}
	s.cfg.SystemOperators = []string{"owner@example.com", "outside@example.com"}
	owner := cliToken(t, fx, "owner@example.com", "demo-owner")
	member := cliToken(t, fx, "member@example.com", "demo-member")
	outsider := cliToken(t, fx, "outside@example.com", "demo-outside")
	service, err := fx.st.NewAppToken(42, "shop", "owner@example.com", "signup", now)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"shop.example.net", "two.example.net"} {
		if err := reg.Upsert(registry.Route{Host: host, Account: "shop", App: "shop", Channel: "stable", Addr: "127.0.0.1:12345"}); err != nil {
			t.Fatal(err)
		}
	}
	reg.Close()
	base := domainsURL(fx, "shop", "shop")
	for _, token := range []string{member, service} {
		for _, body := range []string{attachBody("example.com", "shop.example.net"), platformAttachBody("example.com", "shop.example.net")} {
			code, _, _ := rawReq(t, "POST", base, token, body)
			if code != 400 && code != 403 {
				t.Errorf("member/service attach status=%d", code)
			}
		}
	}
	claimAbsent(t, fx, "example.com")
	for _, host := range []string{"console.example.com", "hub.example.com"} {
		s.cfg.Origin = "https://console.example.com"
		s.cfg.TunnelHost = "hub.example.com"
		s.cfg.DemoAPIOrigin = "https://" + host
		if s.domainHostPolicy(namespaceView{}, host, "shop") != hostReserved {
			t.Error("public origin overrode reserved host")
		}
	}
	s.cfg.DemoAPIOrigin = "https://example.com"
	if s.domainHostPolicy(namespaceView{}, "child.example.com", "shop") != hostOpen {
		t.Error("public host reserved unrelated child")
	}
	if code, _, _ := rawReq(t, "POST", base, outsider, platformAttachBody("example.com", "shop.example.net")); code != 404 {
		t.Errorf("nonmember operator status=%d", code)
	}
	if code, _, _ := rawReq(t, "POST", base, owner, platformAttachBody("example.com", "shop.example.net")); code != 200 {
		t.Fatalf("operator attach status=%d", code)
	}
	operations := []struct{ method, url, body string }{
		{"POST", base, platformAttachBody("example.com", "two.example.net")},
		{"PUT", pathsURL(fx, "shop", "shop", "example.com"), `{"paths":{"admin":"shop.example.net"}}`},
		{"DELETE", base + "/example.com", ""},
	}
	for _, op := range operations {
		for _, token := range []string{member, service, outsider} {
			code, _, _ := rawReq(t, op.method, op.url, token, op.body)
			want := 403
			if token == outsider {
				want = 404
			}
			if code != want {
				t.Errorf("unauthorized %s status=%d want=%d", op.method, code, want)
			}
		}
	}
	c := claimOf(t, fx, "example.com")
	if c.Route != "shop.example.net" || len(c.Paths) != 0 {
		t.Fatal("refused write changed claim")
	}
	for _, op := range operations {
		if code, _, _ := rawReq(t, op.method, op.url, owner, op.body); code != 200 {
			t.Errorf("operator %s status=%d", op.method, code)
		}
	}
	claimAbsent(t, fx, "example.com")
	// The owner and an owner-minted app token: the attach door is
	// owner-only (H4-M7), so the member meets its 403 here.
	for _, token := range []string{owner, service} {
		if code, _, _ := rawReq(t, "POST", base, token, attachBody("other.example.com", "shop.example.net")); code != 200 {
			t.Errorf("unrelated host status=%d", code)
		}
	}
	s.cfg.DemoAPIOrigin = ""
	if s.domainHostPolicy(namespaceView{}, "example.com", "shop") != hostOpen {
		t.Error("unset retained reservation")
	}
}

// demoAPIExpiryBody runs expire at the first body read, so a proof admitted
// at the door has expired by the time the handler has the body.
type demoAPIExpiryBody struct {
	io.Reader
	expire func()
}

func (b *demoAPIExpiryBody) Read(p []byte) (int, error) {
	if b.expire != nil {
		b.expire()
		b.expire = nil
	}
	return b.Reader.Read(p)
}

// demoAPIProofClock gives s a proof clock that moves only when expire is
// called, past edgeproof.Skew. A proof signed at now() is therefore valid at
// the door however slowly the machine runs. Signing 29 s in the past on the
// real clock left at most a second, and less the later in a second it was
// signed: a stall there got the door's empty 503 (#1247).
func demoAPIProofClock(s *Server) (now func() time.Time, expire func()) {
	var at atomic.Int64
	at.Store(time.Now().UnixNano())
	now = func() time.Time { return time.Unix(0, at.Load()) }
	s.edgeProof.now = now
	return now, func() { at.Add(int64(edgeproof.Skew + time.Second)) }
}

func TestDemoAPIProofRequiredPublishExpiry(t *testing.T) {
	s, _ := demoJobServer(t)
	s.cfg.Origin = "https://console.example.com"
	s.cfg.DemoAPIOrigin = "https://example.com"
	key := []byte(strings.Repeat("a", 32))
	if _, err := s.cfg.Releases.Put(t.Context(), edgeproof.MeshKeyObject, []byte(hex.EncodeToString(key)), ""); err != nil {
		t.Fatal(err)
	}
	now, expire := demoAPIProofClock(s)
	r := httptest.NewRequest("POST", s.cfg.Origin+"/api/demo/apps", &demoAPIExpiryBody{Reader: bytes.NewReader(demoHTTPSource(t)), expire: expire})
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Set("Content-Type", "application/gzip")
	r.Header.Set("X-Forwarded-For", "192.0.2.1")
	r.Header.Set(edgeproof.Header, edgeproof.Sign(key, r.Host, "192.0.2.1", now()))
	w := newDemoRecorder()
	s.mux.ServeHTTP(w, r)
	if w.Code != 202 {
		t.Fatalf("publish status = %d, headers = %v", w.Code, w.Header())
	}
	if edgeproof.Verify(key, nil, r.Host, "192.0.2.1", r.Header.Get(edgeproof.Header), now()) {
		t.Fatal("proof did not expire during upload")
	}
	var ip string
	if err := s.store.db.QueryRow(`SELECT creating_ip FROM demo_apps`).Scan(&ip); err != nil {
		t.Fatal(err)
	}
	if ip != "192.0.2.1" {
		t.Errorf("creating_ip = %s, want verified client", ip)
	}
}

func TestDemoAPIProofRequiredRefusesStalledBody(t *testing.T) {
	s := demoTestServer(t)
	s.cfg.Origin = "https://console.example.com"
	s.cfg.DemoAPIOrigin = "https://example.com"
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: s.mux}}
	srv.Start()
	defer srv.Close()
	for _, path := range []string{"/api/demo/apps", "/api/demo/claims", "/api/demo/claims/verify", "/api/demo/claims/select"} {
		t.Run(path, func(t *testing.T) {
			resp, body := demoStalledReply(t, ln.Addr().String(), path)
			if resp.StatusCode != 503 || len(body) != 0 || !resp.Close || resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Retry-After") != "2" {
				t.Fatal("stalled upload did not receive empty no-store 503 and connection close")
			}
		})
	}
}

func demoStalledReply(t *testing.T, addr, path string) (*http.Response, []byte) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "POST "+path+" HTTP/1.1\r\nHost: console.example.com\r\nContent-Length: 10\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("refusal waited for request body: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, body
}

func TestDemoPublishEarlyRefusesStalledBody(t *testing.T) {
	for _, mode := range []string{"off", "config"} {
		t.Run(mode, func(t *testing.T) {
			s := demoTestServer(t)
			want := 503
			if mode == "off" {
				s.cfg.Demo.Enabled = false
				want = 404
			} else {
				s.cfg.Demo.EdgeProtections = false
			}
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			srv := &httptest.Server{Listener: ln, Config: NewHTTPServer(s.mux)}
			srv.Start()
			defer srv.Close()
			resp, body := demoStalledReply(t, ln.Addr().String(), "/api/demo/apps")
			if resp.StatusCode != want || !resp.Close || len(body) == 0 || resp.Header.Get("Cache-Control") != "no-store" {
				t.Fatal("early refusal changed or failed to close connection")
			}
		})
	}
}
