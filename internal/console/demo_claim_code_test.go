package console

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// A demo carries two secrets. The update bearer (the create response's
// claimToken) only updates; the claim code (claimUrl's fragment) only starts
// a claim. These tests hold each door shut to the other's credential.

func demoClaimRefusal(t *testing.T, surface string, w *httptest.ResponseRecorder, code int, reason string) {
	t.Helper()
	var got map[string]string
	if w.Code != code || json.Unmarshal(w.Body.Bytes(), &got) != nil || (reason != "" && got["reason"] != reason) {
		t.Fatalf("%s: %d %s; want %d %s", surface, w.Code, w.Body, code, reason)
	}
}

func demoUpdateAttempts(t *testing.T, s *Server, id string) int {
	t.Helper()
	var n int
	if err := s.store.db.QueryRow(`SELECT update_attempts FROM demo_apps WHERE demo_id=?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDemoClaimCodeStoredAsHashOnly(t *testing.T) {
	st, _ := demoTestStore(t)
	in := demoTestAdmission(t, demoTestConfig(t))
	if _, err := st.ReserveDemo(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	want, _ := demoSecretHash(in.ClaimCode)
	var stored []byte
	var minted int
	if err := st.db.QueryRow(`SELECT claim_code_hash,claim_code_minted FROM demo_apps WHERE demo_id=?`, in.Identity.ID).Scan(&stored, &minted); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, want[:]) || minted != 1 || bytes.Equal(stored, in.Identity.TokenHash[:]) {
		t.Fatalf("claim code hash %x minted=%d", stored, minted)
	}

	// A create without a claim code, or with the bearer as its code, is refused:
	// nothing can mint a row whose link opens the update door.
	for name, code := range map[string]string{"none": "", "bearer": "", "short": in.ClaimCode[:20]} {
		bad := demoTestAdmission(t, demoTestConfig(t))
		bad.ClaimCode = code
		if name == "bearer" {
			bad.ClaimCode = bad.Identity.Token
		}
		if _, err := st.ReserveDemo(t.Context(), bad); err == nil {
			t.Fatalf("%s: reserved without a separate claim code", name)
		}
	}
}

func TestDemoClaimCodeDoors(t *testing.T) {
	s, _, in := claimTestDemo(t)
	bearer, code := in.Identity.Token, in.ClaimCode

	// The update endpoint refuses the claim code and spends no attempt.
	demoClaimRefusal(t, "update with claim code", demoRequest(s, "Bearer "+code, "192.0.2.1").ResponseRecorder, 401, "invalid")
	if n := demoUpdateAttempts(t, s, in.Identity.ID); n != 0 {
		t.Fatalf("claim code spent an update attempt: %d", n)
	}
	if _, err := s.store.LookupDemoUpdate(t.Context(), code); err != ErrDemoToken {
		t.Fatalf("update lookup of claim code: %v", err)
	}

	// Both claim entry points refuse the update bearer, under either field name.
	for _, field := range []string{"claimToken", "claimCode"} {
		demoClaimRefusal(t, "start with bearer as "+field, claimPost(s, "/api/demo/claims", map[string]string{field: bearer, "email": "shop@example.com"}), 401, "invalid")
	}
	b := &claimBrowser{t: t, s: s}
	b.request("GET", "/demo/claim", nil)
	demoClaimRefusal(t, "intent with bearer", b.post("/demo/claim/intent", url.Values{"claimToken": {bearer}}), 401, "invalid")
	if _, err := s.store.LookupDemoClaim(t.Context(), bearer); err != ErrDemoToken {
		t.Fatalf("claim lookup of bearer: %v", err)
	}
	if n := claimBrowserCount(t, s, "demo_claim_flows"); n != 0 {
		t.Fatalf("bearer created %d claim flows", n)
	}

	// Sending both names, or neither, is a bad request.
	demoClaimRefusal(t, "both fields", claimPost(s, "/api/demo/claims", map[string]string{"claimCode": code, "claimToken": code, "email": "shop@example.com"}), 400, "")
	demoClaimRefusal(t, "neither field", claimPost(s, "/api/demo/claims", map[string]string{"email": "shop@example.com"}), 400, "")

	// The claim code opens both claim entry points, under either field name.
	w := claimPost(s, "/api/demo/claims", map[string]string{"claimCode": code, "email": "shop@example.com"})
	var started struct{ State, FlowToken string }
	if w.Code != 202 || json.Unmarshal(w.Body.Bytes(), &started) != nil || started.State != "email_required" {
		t.Fatalf("start with claimCode: %d %s", w.Code, w.Body)
	}
	if w := claimPost(s, "/api/demo/claims", map[string]string{"claimToken": code, "email": "shop@example.com", "flowToken": started.FlowToken}); w.Code != 202 {
		t.Fatalf("resend with claimToken carrying the code: %d %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), bearer) {
		t.Fatal("claim start echoed the update bearer")
	}
	if w := b.post("/demo/claim/intent", url.Values{"claimToken": {code}}); w.Code != 303 {
		t.Fatalf("intent with claim code: %d %s", w.Code, w.Body)
	}

	// The bearer still updates.
	if w := demoRequest(s, "Bearer "+bearer, "192.0.2.1"); w.Code != 400 {
		t.Fatalf("update with bearer: %d %s", w.Code, w.Body)
	}
	if n := demoUpdateAttempts(t, s, in.Identity.ID); n != 1 {
		t.Fatalf("bearer update not admitted: attempts=%d", n)
	}
}

// demoMakeLegacy gives a row the shape the migration leaves on a demo created
// before claim codes: no code, never minted.
func demoMakeLegacy(t *testing.T, s *Server, id string) {
	t.Helper()
	if _, err := s.store.db.Exec(`UPDATE demo_apps SET claim_code_hash=NULL,claim_code_minted=0 WHERE demo_id=?`, id); err != nil {
		t.Fatal(err)
	}
}

func TestDemoClaimCodeLegacyLinks(t *testing.T) {
	t.Run("old link keeps working", func(t *testing.T) {
		s, _, in := claimTestDemo(t)
		demoMakeLegacy(t, s, in.Identity.ID)
		bearer := in.Identity.Token
		if _, w := claimStart(t, s, bearer, "shop@example.com", ""); w.Code != 202 {
			t.Fatalf("legacy start: %d %s", w.Code, w.Body)
		}
		b := &claimBrowser{t: t, s: s}
		b.request("GET", "/demo/claim", nil)
		if w := b.post("/demo/claim/intent", url.Values{"claimToken": {bearer}}); w.Code != 303 {
			t.Fatalf("legacy intent: %d %s", w.Code, w.Body)
		}
		if w := demoRequest(s, "Bearer "+bearer, "192.0.2.1"); w.Code != 400 || demoUpdateAttempts(t, s, in.Identity.ID) != 1 {
			t.Fatalf("legacy update: %d %s", w.Code, w.Body)
		}
		demoClaimRefusal(t, "stale code on legacy row", claimPost(s, "/api/demo/claims", map[string]string{"claimCode": in.ClaimCode, "email": "shop@example.com"}), 401, "invalid")
	})
	t.Run("gate is the minted flag, not a missing hash", func(t *testing.T) {
		s, _, in := claimTestDemo(t)
		if _, err := s.store.db.Exec(`UPDATE demo_apps SET claim_code_hash=NULL WHERE demo_id=?`, in.Identity.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.store.LookupDemoClaim(t.Context(), in.Identity.Token); err != ErrDemoToken {
			t.Fatalf("minted row accepted its bearer at claim: %v", err)
		}
		demoClaimRefusal(t, "start", claimPost(s, "/api/demo/claims", map[string]string{"claimToken": in.Identity.Token, "email": "shop@example.com"}), 401, "invalid")
	})
	t.Run("a code dies with its bearer", func(t *testing.T) {
		s, _, in := claimTestDemo(t)
		if _, err := s.store.db.Exec(`UPDATE demo_apps SET claim_token_hash=NULL WHERE demo_id=?`, in.Identity.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.store.LookupDemoClaim(t.Context(), in.ClaimCode); err != ErrDemoToken {
			t.Fatalf("claim code outlived the bearer: %v", err)
		}
	})
	for _, reason := range []string{"expired", "operator"} {
		t.Run("legacy spent on "+reason, func(t *testing.T) {
			s, _, in := claimTestDemo(t)
			demoMakeLegacy(t, s, in.Identity.ID)
			d, err := s.store.LookupDemoClaim(t.Context(), in.Identity.Token)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			if reason == "expired" {
				now = time.Unix(d.CreatedAt+86400, 0)
			}
			if err := s.retireDemoLocked(t.Context(), testSigninHold(s), d, now, reason); err != nil {
				t.Fatal(err)
			}
			var kind string
			var rows int
			if err := s.store.db.QueryRow(`SELECT (SELECT kind FROM demo_spent_tokens WHERE hash=?),(SELECT count(*) FROM demo_spent_tokens)`, in.Identity.TokenHash[:]).Scan(&kind, &rows); err != nil || kind != "token" || rows != 1 {
				t.Fatalf("legacy spend: kind=%q rows=%d %v", kind, rows, err)
			}
			want := map[string]error{"expired": ErrDemoExpired, "operator": ErrDemoTakenDown}[reason]
			if _, err := s.store.LookupDemoClaim(t.Context(), in.Identity.Token); !errors.Is(err, want) {
				t.Fatalf("legacy claim reason: %v", err)
			}
			if _, err := s.store.LookupDemoUpdate(t.Context(), in.Identity.Token); !errors.Is(err, want) {
				t.Fatalf("legacy update reason: %v", err)
			}
		})
	}
}

func TestDemoClaimCodeMigrationAddsColumnsOnly(t *testing.T) {
	st, _ := demoTestStore(t)
	in := demoTestAdmission(t, demoTestConfig(t))
	if _, err := st.ReserveDemo(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO demo_spent_tokens(hash,reason,spent_at) VALUES(?,'expired',?)`, bytes.Repeat([]byte{7}, 32), time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	// Recreate the shape a console before this change left behind.
	for _, q := range []string{
		`DROP INDEX demo_apps_claim_code`,
		`ALTER TABLE demo_apps DROP COLUMN claim_code_hash`,
		`ALTER TABLE demo_apps DROP COLUMN claim_code_minted`,
		`ALTER TABLE demo_spent_tokens DROP COLUMN kind`,
	} {
		if _, err := st.db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for range 2 {
		if err := st.migrateDemo(); err != nil {
			t.Fatal(err)
		}
	}
	var code []byte
	var minted int
	var live []byte
	if err := st.db.QueryRow(`SELECT claim_code_hash,claim_code_minted,claim_token_hash FROM demo_apps WHERE demo_id=?`, in.Identity.ID).Scan(&code, &minted, &live); err != nil {
		t.Fatal(err)
	}
	if code != nil || minted != 0 || !bytes.Equal(live, in.Identity.TokenHash[:]) {
		t.Fatalf("migrated row: code=%x minted=%d", code, minted)
	}
	var kind string
	if err := st.db.QueryRow(`SELECT kind FROM demo_spent_tokens`).Scan(&kind); err != nil || kind != "token" {
		t.Fatalf("migrated spent row kind %q %v", kind, err)
	}
	// The pre-release demo's link (its bearer) still claims, and still updates.
	if _, err := st.LookupDemoClaim(t.Context(), in.Identity.Token); err != nil {
		t.Fatalf("legacy claim after migration: %v", err)
	}
	if _, err := st.LookupDemoUpdate(t.Context(), in.Identity.Token); err != nil {
		t.Fatalf("legacy update after migration: %v", err)
	}
}

func TestDemoClaimCodeNeverLogged(t *testing.T) {
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })
	s, _, in := claimTestDemo(t)
	bearer, code := in.Identity.Token, in.ClaimCode
	claimPost(s, "/api/demo/claims", map[string]string{"claimToken": bearer, "email": "shop@example.com"})
	claimPost(s, "/api/demo/claims", map[string]string{"claimCode": code, "email": "shop@example.com"})
	demoRequest(s, "Bearer "+code, "192.0.2.1")
	demoRequest(s, "Bearer "+bearer, "192.0.2.1")
	d, err := s.store.LookupDemoUpdate(t.Context(), bearer)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.retireDemoLocked(t.Context(), testSigninHold(s), d, time.Now(), "operator"); err != nil {
		t.Fatal(err)
	}
	if out := logs.String(); strings.Contains(out, bearer) || strings.Contains(out, code) {
		t.Fatal("a demo secret reached the log")
	}
}
