package console

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/edgeproof"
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
