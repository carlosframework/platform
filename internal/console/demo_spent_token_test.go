package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestDemoSpentTokenSurfaces(t *testing.T) {
	for _, state := range []string{"expired", "expired-live", "kept", "taken-down", "invalid", "malformed"} {
		t.Run(state, func(t *testing.T) {
			s, m, token := claimTestServer(t)
			d, err := s.store.LookupDemoToken(t.Context(), token)
			if err != nil {
				t.Fatal(err)
			}
			flow, w := claimStart(t, s, token, "spent@example.com", "")
			if w.Code != 202 {
				t.Fatalf("start: %d %s", w.Code, w.Body)
			}
			code, _ := claimMail(t, s, m)
			selectionToken, err := randomToken()
			if err != nil {
				t.Fatal(err)
			}
			life, err := s.store.AppLife(d.AccountID, d.App)
			if err != nil {
				t.Fatal(err)
			}
			selection, err := s.store.createDemoClaimFlow(t.Context(), selectionToken, "select@example.com", d, *life, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			selection, err = s.proveDemoClaim(t.Context(), selection, MethodEmail, selection.Address, "192.0.2.10", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			acct := claimAccount(t, s, 501, selection.Person, RoleOwner)
			reason := state
			switch state {
			case "expired", "taken-down":
				retirement := "operator"
				now := time.Now()
				if state == "expired" {
					retirement = "expired"
					now = time.Unix(d.CreatedAt+86400, 0)
				}
				if err := s.retireDemoLocked(t.Context(), d, now, retirement); err != nil {
					t.Fatal(err)
				}
			case "expired-live":
				reason = "expired"
				if _, err := s.store.db.Exec(`UPDATE apps SET expires_at=1 WHERE demo_id=?`, d.ID); err != nil {
					t.Fatal(err)
				}
			case "kept":
				if _, err := s.store.db.Exec(`INSERT INTO demo_spent_tokens(hash,reason,spent_at) SELECT claim_token_hash,'kept',? FROM demo_apps WHERE demo_id=?`, time.Now().Unix(), d.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := s.store.db.Exec(`UPDATE demo_apps SET claim_token_hash=NULL WHERE demo_id=?`, d.ID); err != nil {
					t.Fatal(err)
				}
			case "invalid":
				if token[0] == 'A' {
					token = "B" + token[1:]
				} else {
					token = "A" + token[1:]
				}
			case "malformed":
				reason = "invalid"
				token += "="
			}
			row, err := s.store.LookupDemoToken(t.Context(), token)
			typed := map[string]error{"expired": ErrDemoExpired, "kept": ErrDemoKept, "taken-down": ErrDemoTakenDown, "invalid": ErrDemoToken}
			if !errors.Is(err, typed[reason]) {
				t.Errorf("wrong typed error: %v", err)
			}
			if !errors.Is(err, ErrDemoToken) || row != (DemoRow{}) {
				t.Fatalf("lookup authorized: %+v %v", row, err)
			}
			check := func(surface string, w *httptest.ResponseRecorder) {
				t.Helper()
				var got map[string]string
				if w.Code != 401 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got["reason"] != reason {
					t.Errorf("%s: %d %s; want %s", surface, w.Code, w.Body, reason)
					return
				}
				if surface == "intent" {
					if len(got) != 1 {
						t.Errorf("intent exposed more than reason: %v", got)
					}
				} else {
					messages := map[string]string{"expired": demoClaimExpired, "kept": demoClaimAlreadyKept, "taken-down": demoClaimTakenDown, "invalid": demoCopy["DEMO-TOKEN"]}
					if got["error"] != messages[reason] {
						t.Errorf("%s message: %q", surface, got["error"])
					}
				}
			}
			b := &claimBrowser{t: t, s: s}
			b.request("GET", "/demo/claim", nil)
			check("intent", b.post("/demo/claim/intent", url.Values{"claimToken": {token}}))
			_, w = claimStart(t, s, token, "other@example.com", "")
			check("start", w)
			check("update", demoRequest(s, "Bearer "+token, "192.0.2.10").ResponseRecorder)
			if state != "invalid" && state != "malformed" {
				if w := claimVerify(s, flow, code); w.Code < 400 {
					t.Fatalf("old flow verified: %d", w.Code)
				}
				if _, err := s.store.demoClaimFlow(t.Context(), flow, time.Now()); !errors.Is(err, ErrDemoToken) {
					t.Fatalf("old flow accepted: %v", err)
				}
				if w := claimPost(s, "/api/demo/claims/select", map[string]string{"flowToken": selectionToken, "accountId": acct.Sqid}); w.Code != 401 {
					t.Fatalf("old proved flow selected: %d %s", w.Code, w.Body)
				}
				if state != "kept" {
					if err := s.store.SpendDemoUpdate(t.Context(), d.ID, time.Now()); !errors.Is(err, ErrDemoToken) {
						t.Fatalf("update gate accepted: %v", err)
					}
				}
			}
			if w := claimVerify(s, token, code); w.Code != 401 {
				t.Fatalf("spent token authorized verify: %d %s", w.Code, w.Body)
			}
			if w := claimPost(s, "/api/demo/claims/select", map[string]string{"flowToken": token, "accountId": acct.Sqid}); w.Code != 401 {
				t.Fatalf("spent token authorized select: %d %s", w.Code, w.Body)
			}
			r := httptest.NewRequest("GET", "/api/demo/claims/status", nil)
			r.Header.Set("Authorization", "Bearer "+token)
			status := httptest.NewRecorder()
			s.mux.ServeHTTP(status, r)
			if status.Code != 401 {
				t.Fatalf("spent token authorized status: %d", status.Code)
			}
		})
	}
}

func TestDemoSpentTokenClearingPaths(t *testing.T) {
	for _, reason := range []string{"expired", "operator", "claimed"} {
		t.Run(reason, func(t *testing.T) {
			var s *Server
			var d DemoRow
			var token string
			if reason == "claimed" {
				server, op, data := claimTransferFixture(t)
				s = server
				d, _ = s.store.demoByID(t.Context(), op.DemoID)
				token, _ = randomToken()
				raw, _ := base64.RawURLEncoding.DecodeString(token)
				hash := sha256.Sum256(raw)
				if _, err := s.store.db.Exec(`UPDATE demo_apps SET claim_token_hash=? WHERE demo_id=?`, hash[:], d.ID); err != nil {
					t.Fatal(err)
				}
				claimToVerify(t, s, op, data)
				claimAdvance(t, s, op)
			} else {
				s, _, token = claimTestServer(t)
				d, _ = s.store.LookupDemoToken(t.Context(), token)
				now := time.Now()
				if reason == "expired" {
					now = time.Unix(d.CreatedAt+86400, 0)
				}
				if err := s.retireDemoLocked(t.Context(), d, now, reason); err != nil {
					t.Fatal(err)
				}
			}
			raw, _ := base64.RawURLEncoding.DecodeString(token)
			hash := sha256.Sum256(raw)
			check := func() {
				t.Helper()
				var live, spent []byte
				if err := s.store.db.QueryRow(`SELECT claim_token_hash,(SELECT hash FROM demo_spent_tokens WHERE hash=?) FROM demo_apps WHERE demo_id=?`, hash[:], d.ID).Scan(&live, &spent); err != nil {
					t.Fatal(err)
				}
				if len(live) != 0 || !bytes.Equal(spent, hash[:]) {
					t.Fatal("spent hash lost or live token retained")
				}
				want := map[string]error{"expired": ErrDemoExpired, "operator": ErrDemoTakenDown, "claimed": ErrDemoKept}[reason]
				if _, err := s.store.LookupDemoToken(t.Context(), token); !errors.Is(err, want) || !errors.Is(err, ErrDemoToken) {
					t.Fatalf("spent token reason lost: %v", err)
				}
			}
			check()
			if reason == "claimed" {
				retirement, err := s.demoRetirement(t.Context(), d.ID)
				if err != nil {
					t.Fatal(err)
				}
				if err = s.completeDemoRetirement(t.Context(), d.Fleet+"/"+d.AssignedBox, retirement.Wire); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.retireDemoLocked(t.Context(), d, time.Now().Add(48*time.Hour), reason); err != nil {
				t.Fatal(err)
			}
			check()
			purged, err := s.store.demoByID(t.Context(), d.ID)
			if err != nil || purged.PurgedAt == 0 {
				t.Fatalf("purge did not complete: %+v %v", purged, err)
			}
			future := time.Now().Add(10 * 24 * time.Hour)
			if err := s.pruneDemoClaims(t.Context(), future); err != nil {
				t.Fatal(err)
			}
			if err := s.store.WipeDemoAbuse(t.Context(), future); err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.LookupDemoToken(t.Context(), token); !errors.Is(err, map[string]error{"expired": ErrDemoExpired, "operator": ErrDemoTakenDown, "claimed": ErrDemoKept}[reason]) {
				t.Fatalf("spent token reason lost after demo wipe: %v", err)
			}
			if _, err := s.store.demoByID(t.Context(), d.ID); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("purged demo row retained: %v", err)
			}
			if reason == "claimed" {
				var commits, ops int
				if err := s.store.db.QueryRow(`SELECT (SELECT count(*) FROM demo_claim_commits WHERE demo_id=?),(SELECT count(*) FROM demo_claim_ops WHERE demo_id=?)`, d.ID, d.ID).Scan(&commits, &ops); err != nil || commits != 0 || ops != 0 {
					t.Fatalf("durable commit or operation pruning: commits=%d ops=%d %v", commits, ops, err)
				}
			}
		})
	}
}

func TestDemoSpentTokenMigration(t *testing.T) {
	st, _ := demoTestStore(t)
	// Recreate the pre-migration shape while retaining an admitted demo.
	in := demoTestAdmission(t, demoTestConfig(t))
	if _, err := st.ReserveDemo(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`DROP TABLE demo_spent_tokens`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := st.migrateDemo(); err != nil {
			t.Fatal(err)
		}
	}
	var live []byte
	var spent int
	if err := st.db.QueryRow(`SELECT claim_token_hash,(SELECT count(*) FROM demo_spent_tokens) FROM demo_apps WHERE demo_id=?`, in.Identity.ID).Scan(&live, &spent); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(live, in.Identity.TokenHash[:]) || spent != 0 {
		t.Fatal("migration changed live credential")
	}
	if _, err := st.LookupDemoToken(t.Context(), in.Identity.Token); err != nil {
		t.Fatal(err)
	}
}

func TestDemoSpentTokenBrowserHeadless(t *testing.T) {
	chromium, err := exec.LookPath("chromium")
	if err != nil {
		t.Skip("no installed Chromium")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no installed node")
	}
	s, _, token := claimTestServer(t)
	d, err := s.store.LookupDemoToken(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.retireDemoLocked(t.Context(), d, time.Unix(d.CreatedAt+86400, 0), "expired"); err != nil {
		t.Fatal(err)
	}
	s.registerRoute(routeDecl{Pattern: "GET /static/{hash}/{file...}"}, s.handleStatic)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.String(), token) || strings.Contains(r.Header.Get("Referer"), token) {
			t.Error("token leaked in URL or referrer")
		}
		s.mux.ServeHTTP(w, r)
	}))
	defer ts.Close()
	s.cfg.Origin = ts.URL
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	expected := "This demo has expired and been deleted. Nothing can be recovered. Ask your agent to build it again. The new demo will have a new link."
	cmd := exec.CommandContext(ctx, node, "testdata/demo_claim_browser.mjs", chromium, t.TempDir(), ts.URL+"/demo/claim#"+token, "", expected)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("headless: %v %s", err, output)
	}
	t.Log(strings.TrimSpace(string(output)))
}

func TestDemoSpentTokenDecode(t *testing.T) {
	s, _, token := claimTestServer(t)
	d, err := s.store.LookupDemoToken(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.retireDemoLocked(t.Context(), d, time.Now(), "operator"); err != nil {
		t.Fatal(err)
	}
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	noncanonical := token[:42] + string(alphabet[strings.IndexByte(alphabet, token[42])|1])
	for _, bad := range []string{"", token + "=", token[:42], "!" + token[1:], noncanonical, base64.RawURLEncoding.EncodeToString(make([]byte, 33)), d.ID, d.Name, d.Host} {
		row, err := s.store.LookupDemoToken(t.Context(), bad)
		if err != ErrDemoToken || row != (DemoRow{}) {
			t.Errorf("malformed or non-token lookup: %+v %v", row, err)
		}
	}
}

func TestDemoSpentTokenAtomicClearing(t *testing.T) {
	for _, reason := range []string{"expired", "operator", "claimed"} {
		t.Run(reason, func(t *testing.T) {
			var s *Server
			var d DemoRow
			var clear func() error
			if reason == "claimed" {
				server, op, data := claimTransferFixture(t)
				s = server
				d, _ = s.store.demoByID(t.Context(), op.DemoID)
				claimToVerify(t, s, op, data)
				if _, err := s.store.db.Exec(`CREATE TRIGGER fail_after_spend BEFORE INSERT ON demo_claim_outbox BEGIN SELECT RAISE(ABORT,'injected'); END`); err != nil {
					t.Fatal(err)
				}
				clear = func() error { return s.advanceDemoClaim(t.Context(), op.ID) }
			} else {
				server, _, token := claimTestServer(t)
				s = server
				d, _ = s.store.LookupDemoToken(t.Context(), token)
				if _, err := s.store.db.Exec(`CREATE TRIGGER fail_after_spend BEFORE UPDATE ON demo_serving BEGIN SELECT RAISE(ABORT,'injected'); END`); err != nil {
					t.Fatal(err)
				}
				now := time.Now()
				if reason == "expired" {
					now = time.Unix(d.CreatedAt+86400, 0)
				}
				clear = func() error { return s.retireDemoLocked(t.Context(), d, now, reason) }
			}
			var before []byte
			if err := s.store.db.QueryRow(`SELECT claim_token_hash FROM demo_apps WHERE demo_id=?`, d.ID).Scan(&before); err != nil {
				t.Fatal(err)
			}
			if err := clear(); err == nil {
				t.Fatal("missing injected failure")
			}
			var live []byte
			var spent, receipts int
			if err := s.store.db.QueryRow(`SELECT claim_token_hash,(SELECT count(*) FROM demo_spent_tokens),(SELECT count(*) FROM demo_claim_commits WHERE demo_id=d.demo_id) FROM demo_apps d WHERE demo_id=?`, d.ID).Scan(&live, &spent, &receipts); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(live, before) || spent != 0 || receipts != 0 {
				t.Fatal("partial credential spend survived rollback")
			}
		})
	}
}

func TestDemoSpentTokenRetention(t *testing.T) {
	st, _ := demoTestStore(t)
	now := time.Now().Truncate(time.Second)
	for _, tc := range []struct {
		name string
		age  time.Duration
		want error
	}{
		{"older", demoSpentTokenRetention + time.Second, ErrDemoToken},
		{"younger", demoSpentTokenRetention - time.Second, ErrDemoExpired},
		{"boundary", demoSpentTokenRetention, ErrDemoExpired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token, err := randomToken()
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := base64.RawURLEncoding.DecodeString(token)
			hash := sha256.Sum256(raw)
			if _, err := st.db.Exec(`INSERT INTO demo_spent_tokens(hash,reason,spent_at) VALUES(?,'expired',?)`, hash[:], now.Add(-tc.age).Unix()); err != nil {
				t.Fatal(err)
			}
			if err := st.WipeDemoAbuse(t.Context(), now); err != nil {
				t.Fatal(err)
			}
			if _, err := st.LookupDemoToken(t.Context(), token); err != tc.want {
				t.Fatalf("lookup: %v; want %v", err, tc.want)
			}
			var n int
			if err := st.db.QueryRow(`SELECT count(*) FROM demo_spent_tokens WHERE hash=?`, hash[:]).Scan(&n); err != nil {
				t.Fatal(err)
			}
			wantRows := 1
			if tc.want == ErrDemoToken {
				wantRows = 0
			}
			if n != wantRows {
				t.Fatalf("retained %d rows; want %d", n, wantRows)
			}
		})
	}
}

func TestDemoWipeDeletesPurgedRows(t *testing.T) {
	for _, spent := range []bool{false, true} {
		t.Run(map[bool]string{false: "unspent", true: "spent"}[spent], func(t *testing.T) {
			st, _ := demoTestStore(t)
			in := demoTestAdmission(t, demoTestConfig(t))
			d, err := st.ReserveDemo(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			purged := now.Add(-8 * 24 * time.Hour).Unix()
			if spent {
				if _, err := st.db.Exec(`INSERT INTO demo_spent_tokens(hash,reason,spent_at) SELECT claim_token_hash,'operator',? FROM demo_apps WHERE demo_id=?`, purged, d.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := st.db.Exec(`UPDATE demo_apps SET claim_token_hash=NULL WHERE demo_id=?`, d.ID); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := st.db.Exec(`UPDATE demo_apps SET state='retired',purged_at=? WHERE demo_id=?`, purged, d.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := st.db.Exec(`INSERT INTO demo_host_tombstones(host,demo_id,purged_at) VALUES(?,?,?)`, d.Host, d.ID, purged); err != nil {
				t.Fatal(err)
			}
			if err := st.WipeDemoAbuse(t.Context(), now); err != nil {
				t.Fatal(err)
			}
			if _, err := st.demoByID(t.Context(), d.ID); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("purged row retained: %v", err)
			}
			var n int
			if err := st.db.QueryRow(`SELECT count(*) FROM demo_host_tombstones WHERE demo_id=?`, d.ID).Scan(&n); err != nil || n != 1 {
				t.Fatalf("tombstone lost: %d %v", n, err)
			}
		})
	}
}

func TestDemoSpentTokenFirstReasonWins(t *testing.T) {
	for _, retirement := range []string{"expired", "operator", "claimed"} {
		t.Run(retirement, func(t *testing.T) {
			s, op, data := claimTransferFixture(t)
			var hash []byte
			if err := s.store.db.QueryRow(`SELECT claim_token_hash FROM demo_apps WHERE demo_id=?`, op.DemoID).Scan(&hash); err != nil {
				t.Fatal(err)
			}
			claimToVerify(t, s, op, data)
			// Leave retirement pending so the first retirement follows a committed claim.
			if _, err := s.store.db.Exec(`CREATE TRIGGER defer_retirement BEFORE INSERT ON demo_retirements BEGIN SELECT RAISE(ABORT,'injected'); END`); err != nil {
				t.Fatal(err)
			}
			if err := s.advanceDemoClaim(t.Context(), op.ID); err == nil {
				t.Fatal("missing retirement failure")
			}
			var before int64
			var reason string
			if err := s.store.db.QueryRow(`SELECT reason,spent_at FROM demo_spent_tokens WHERE hash=?`, hash).Scan(&reason, &before); err != nil || reason != "kept" {
				t.Fatalf("commit reason: %q %v", reason, err)
			}
			if _, err := s.store.db.Exec(`DROP TRIGGER defer_retirement`); err != nil {
				t.Fatal(err)
			}
			d, err := s.store.demoByID(t.Context(), op.DemoID)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.retireDemoLocked(t.Context(), d, time.Unix(op.SourceExpiresAt+1, 0), retirement); err != nil {
				t.Fatal(err)
			}
			var after int64
			if err := s.store.db.QueryRow(`SELECT reason,spent_at FROM demo_spent_tokens WHERE hash=?`, hash).Scan(&reason, &after); err != nil || reason != "kept" || after != before {
				t.Fatalf("first reason overwritten: %q %d -> %d %v", reason, before, after, err)
			}
		})
	}
}
