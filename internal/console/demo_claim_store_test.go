package console

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"testing"
	"time"
)

func TestDemoClaimCodeRestart(t *testing.T) {
	s, m, token := claimTestServer(t)
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	flow, _ := claimStart(t, s, token, "shop@example.com", "")
	code, _ := claimMail(t, s, m)
	var hash, mac, link string
	if err := s.store.db.QueryRow(`SELECT hash FROM demo_claim_flows`).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if err := s.store.db.QueryRow(`SELECT code_mac,link_hash FROM email_challenges WHERE purpose=?`, ChallengeDemoClaim).Scan(&mac, &link); err != nil {
		t.Fatal(err)
	}
	if hash != hashToken(flow) || mac == code || link == token {
		t.Fatal("plaintext credential in SQL")
	}
	path := claimDatabasePath(t, s.store)
	if err := s.store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	s.store = reopened
	for _, table := range []string{"demo_claim_flows", "demo_apps", "email_challenges"} {
		rows, err := s.store.db.Query(`SELECT * FROM ` + table)
		if err != nil {
			t.Fatal(err)
		}
		columns, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			vals := make([]any, len(columns))
			ptrs := make([]any, len(columns))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for _, v := range vals {
				text := fmt.Sprint(v)
				if b, ok := v.([]byte); ok {
					text = string(b)
				}
				for _, secret := range []string{token, flow, code} {
					if text == secret {
						t.Errorf("plaintext credential in %s", table)
					}
				}
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
	}
	if claimVerify(s, flow, code).Code == 200 {
		t.Fatal("old code survived process restart")
	}
	claimNoProof(t, s, flow)
	s.limits.now = func() time.Time { return time.Now().Add(61 * time.Second) }
	claimStart(t, s, token, "shop@example.com", flow)
	fresh, _ := claimMail(t, s, m)
	w := claimVerify(s, flow, fresh)
	if w.Code != 202 {
		t.Fatalf("fresh resend %d %s", w.Code, w.Body)
	}
	if len(w.Result().Cookies()) != 0 {
		t.Fatal("claim set a cookie")
	}
	for _, table := range []string{"sessions", "cli_tokens"} {
		var n int
		if err := s.store.db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("issued %s", table)
		}
	}
	for _, secret := range []string{token, flow, code, fresh} {
		if strings.Contains(logs.String(), secret) {
			t.Fatal("secret in logs")
		}
	}
}

func TestDemoClaimProofSQLGate(t *testing.T) {
	s, _, token := claimTestServer(t)
	flow, _ := claimStart(t, s, token, "shop@example.com", "")
	// Wait for the only asynchronous send before closing its fixture.
	select {
	case <-s.challengeSent:
	case <-time.After(10 * time.Second):
		t.Fatal("send did not finish")
	}
	path := claimDatabasePath(t, s.store)
	gated, err := OpenGated(path)
	if err != nil {
		t.Fatal(err)
	}
	defer gated.Close()
	seedGateApp(t, gated)
	err = gated.withClaimSQL(t.Context(), []claimSQLScope{gateScope}, allowAllClaimSQL, func(v *Store) error {
		for _, q := range []string{
			`INSERT INTO demo_claim_flows(hash,demo_id,lifetime,generation,address,expires_at) VALUES('other','demo','life',1,'shop@example.com',1)`,
			`UPDATE demo_claim_flows SET person='other@example.com'`,
			`DELETE FROM demo_claim_flows`,
		} {
			_, err := v.db.Exec(q)
			requireDenied(t, q, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = gated.demoClaimFlow(t.Context(), flow, time.Now()); err == nil {
		t.Fatal("gated flow readable")
	}
	rule := claimSQLTables["demo_claim_flows"]
	if rule.App != "demo_id" || rule.Refuse == "" {
		t.Fatal("missing refusal inventory")
	}
	if claimWriterReasons["sql/demo_claim_flows"] == "" {
		t.Fatal("missing mutation invariant inventory")
	}
}

func claimDatabasePath(t *testing.T, s *Store) string {
	t.Helper()
	var seq int
	var name, path string
	if err := s.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDemoClaimProofIdentity(t *testing.T) {
	t.Run("resolvedPerson", func(t *testing.T) {
		s, m, token := claimTestServer(t)
		if _, _, err := s.store.ResolveSignIn(MethodEmail, "person@example.com", time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := s.store.db.Exec(`INSERT INTO sign_in_methods(kind,subject,address,added_at) VALUES('email','shop@example.com','person@example.com',?)`, time.Now().Unix()); err != nil {
			t.Fatal(err)
		}
		flow, _ := claimStart(t, s, token, " Shop@Example.COM ", "")
		code, _ := claimMail(t, s, m)
		if w := claimVerify(s, flow, code); w.Code != 202 {
			t.Fatalf("verify %d %s", w.Code, w.Body)
		}
		f, err := s.store.demoClaimFlow(t.Context(), flow, time.Now())
		if err != nil || f.Person != "person@example.com" || f.Address != "shop@example.com" {
			t.Fatalf("resolved person %+v %v", f, err)
		}
		accounts, err := s.store.AccountsFor(f.Person)
		if err != nil || len(accounts) != 1 {
			t.Fatalf("personal account: %+v %v", accounts, err)
		}
	})
	t.Run("newPersonCap", func(t *testing.T) {
		s, m, token := claimTestServer(t)
		for i := 0; i < 10; i++ {
			if !s.limits.newPerson("192.0.2.10") {
				t.Fatal("early new-person cap")
			}
		}
		flow, _ := claimStart(t, s, token, "shop@example.com", "")
		code, _ := claimMail(t, s, m)
		if w := claimVerify(s, flow, code); w.Code != 429 || !strings.Contains(w.Body.String(), demoClaimSignupBusy) {
			t.Fatalf("new-person cap: %d %s", w.Code, w.Body)
		}
		claimNoProof(t, s, flow)
		fresh, err := s.store.PersonWouldBeNew(MethodEmail, "shop@example.com")
		if err != nil || !fresh {
			t.Fatalf("created capped person: %v %v", fresh, err)
		}
	})
	t.Run("staleLifetimeAndGeneration", func(t *testing.T) {
		for _, query := range []string{`UPDATE apps SET lifetime='replacement' WHERE demo_id<>''`, `UPDATE demo_apps SET generation=generation+1`, `UPDATE demo_apps SET state='retiring'`, `UPDATE apps SET expires_at=1 WHERE demo_id<>''`, `UPDATE demo_apps SET claim_token_hash=NULL`} {
			s, m, token := claimTestServer(t)
			flow, _ := claimStart(t, s, token, "shop@example.com", "")
			code, _ := claimMail(t, s, m)
			bound, err := s.store.demoClaimFlow(t.Context(), flow, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.db.Exec(query); err != nil {
				t.Fatal(err)
			}
			if w := claimVerify(s, flow, code); w.Code != 401 {
				t.Fatalf("stale binding: %s: got %d %s, want 401", query, w.Code, w.Body)
			}
			claimNoProof(t, s, flow)
			// Also exercise a binding read before the source changed, as can
			// happen between the handler's first read and proof consumption.
			if _, err := s.proveDemoClaim(t.Context(), bound, MethodEmail, bound.Address, "192.0.2.10", time.Now()); !errors.Is(err, ErrDemoToken) {
				t.Fatalf("stale proof recheck: %s: got %v, want ErrDemoToken", query, err)
			}
			claimNoProof(t, s, flow)
		}
	})
}

type claimEchoMailer struct{ body chan string }

func (m *claimEchoMailer) Ready(context.Context) bool { return true }
func (m *claimEchoMailer) Send(_ context.Context, _, _, body string) error {
	m.body <- body
	return errors.New(body)
}

func TestDemoClaimCodeLogs(t *testing.T) {
	s, _, token := claimTestServer(t)
	m := &claimEchoMailer{body: make(chan string, 1)}
	s.consoleMail = m
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	flow, w := claimStart(t, s, token, "shop@example.com", "")
	if w.Code != 202 {
		t.Fatalf("start %d", w.Code)
	}
	select {
	case <-s.challengeSent:
	case <-time.After(10 * time.Second):
		t.Fatal("send did not finish")
	}
	body := <-m.body
	code := claimCodeRE.FindString(body)
	link := signinLinkRe.FindStringSubmatch(body)
	if code == "" || len(link) != 2 {
		t.Fatal("missing code/link")
	}
	for _, secret := range []string{token, flow, code, link[1]} {
		if strings.Contains(logs.String(), secret) {
			t.Error("mailer error exposed a credential in logs")
		}
	}
}
