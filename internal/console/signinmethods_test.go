package console

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"
)

func TestKeymailSigninRecordsMethod(t *testing.T) {
	fx := newConsoleFixture(t)
	const addr = "newcomer@keymail.dev"
	fx.setUser(addr)
	c := newBrowser(t)
	before := time.Now().Truncate(time.Second)
	if status, loc := keymailWalk(t, fx, c, "", "code-method"); status != http.StatusSeeOther {
		t.Fatalf("callback = %d -> %q", status, loc)
	}
	methods, err := fx.st.SignInMethodsFor(addr)
	if err != nil || len(methods) != 1 {
		t.Fatalf("methods = %v, %v; want one", methods, err)
	}
	m := methods[0]
	if m.Kind != MethodKeymail || m.Subject != addr || m.LastUsedAt.Before(before) || m.LastUsedAt.After(time.Now()) {
		t.Fatalf("method = %+v", m)
	}
	if id, ok := fx.st.SessionMethodID(sessionToken(t, fx, c), time.Now()); !ok || id != m.ID {
		t.Fatalf("session method = %d, %v; want %d, true", id, ok, m.ID)
	}
}

func TestEmailSigninRecordsMethod(t *testing.T) {
	for _, door := range []string{"code", "link"} {
		t.Run(door, func(t *testing.T) {
			fx, mail := newEmailFixture(t, true)
			const addr = "pat@example.test"
			lookupAnswers(fx, addr, http.StatusNotFound)
			c := newBrowser(t)
			if status, _, body := postContinue(t, fx, c, url.Values{"address": {addr}}); status != http.StatusOK {
				t.Fatalf("continue = %d: %s", status, body)
			}
			waitChallengeSent(t, fx, 1)
			to, code, link := sentSignin(t, mail)
			if to != addr {
				t.Fatalf("recipient = %q, want %q", to, addr)
			}
			before := time.Now().Truncate(time.Second)
			var status int
			if door == "code" {
				status, _, _ = postCode(t, fx, c, code)
			} else {
				pageStatus, _, nonce := openLink(t, fx, c, link)
				if pageStatus != http.StatusOK || nonce == "" {
					t.Fatalf("link page = %d, nonce %q", pageStatus, nonce)
				}
				status, _, _ = postLink(t, fx, c, link, nonce)
			}
			if status != http.StatusSeeOther {
				t.Fatalf("sign-in = %d", status)
			}
			raw := emailSession(t, fx, c, addr)
			methods, err := fx.st.SignInMethodsFor(addr)
			if err != nil || len(methods) != 1 {
				t.Fatalf("methods = %v, %v; want one", methods, err)
			}
			m := methods[0]
			if m.Kind != MethodEmail || m.Subject != addr || m.LastUsedAt.Before(before) || m.LastUsedAt.After(time.Now()) {
				t.Fatalf("method = %+v", m)
			}
			if id, ok := fx.st.SessionMethodID(raw, time.Now()); !ok || id != m.ID {
				t.Fatalf("session method = %d, %v; want %d, true", id, ok, m.ID)
			}
		})
	}
}

func TestSigninLandsOnMappedPerson(t *testing.T) {
	fx, mail := newEmailFixture(t, true)
	const alias, person = "alias@example.test", "person@example.test"
	now := time.Now()
	if _, err := fx.st.EnsureUser(person, now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.db.Exec(`INSERT INTO sign_in_methods (kind, subject, address, added_at) VALUES (?, ?, ?, ?)`, MethodEmail, alias, person, now.Unix()); err != nil {
		t.Fatal(err)
	}
	acctID := testAccountID()
	if err := fx.st.CreateAccount(acctID, "cdef", "Demo", person, now); err != nil {
		t.Fatal(err)
	}
	lookupAnswers(fx, alias, http.StatusNotFound)
	c := newBrowser(t)
	code, _ := askSignin(t, fx, mail, c, alias, "")
	if status, loc, _ := postCode(t, fx, c, code); status != http.StatusSeeOther || loc != "/a/cdef/" {
		t.Fatalf("sign-in = %d -> %q, want 303 -> /a/cdef/", status, loc)
	}
	raw := emailSession(t, fx, c, person)
	m, found, err := fx.st.LookupSignIn(MethodEmail, alias)
	if err != nil || !found {
		t.Fatalf("method = %+v, %v, %v", m, found, err)
	}
	if id, ok := fx.st.SessionMethodID(raw, time.Now()); !ok || id != m.ID {
		t.Fatalf("session method = %d, %v; want %d, true", id, ok, m.ID)
	}
	if userRows(t, fx, alias) != 0 {
		t.Fatal("sign-in created an alias user")
	}
	if browserCookie(t, fx, c, welcomeCookie) != "" {
		t.Fatal("existing person got a welcome cookie")
	}
	var seen int64
	if err := fx.st.db.QueryRow(`SELECT last_seen FROM users WHERE address = ?`, person).Scan(&seen); err != nil || seen < now.Unix() {
		t.Fatalf("person last seen = %d, %v", seen, err)
	}
	var auditAddr, action string
	if err := fx.st.db.QueryRow(`SELECT address, action FROM audit WHERE action IN (?, ?)`, auditSignin, auditFirstSignin).Scan(&auditAddr, &action); err != nil || auditAddr != person || action != auditSignin {
		t.Fatalf("sign-in audit = %q, %q, %v", auditAddr, action, err)
	}
}

func TestSigninExistingUserNoMethodNotWelcomed(t *testing.T) {
	fx, mail := newEmailFixture(t, true)
	const addr = "inv@example.test"
	acctID := testAccountID()
	if err := fx.st.CreateAccount(acctID, "cdef", "Demo", addr, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.SetLastAccount(context.Background(), addr, acctID); err != nil {
		t.Fatal(err)
	}
	if methods, err := fx.st.SignInMethodsFor(addr); err != nil || len(methods) != 0 {
		t.Fatalf("methods before sign-in = %v, %v; want none", methods, err)
	}
	lookupAnswers(fx, addr, http.StatusNotFound)
	c := newBrowser(t)
	code, _ := askSignin(t, fx, mail, c, addr, "")
	if status, loc, _ := postCode(t, fx, c, code); status != http.StatusSeeOther || loc != "/a/cdef/" {
		t.Fatalf("sign-in = %d -> %q, want 303 -> /a/cdef/", status, loc)
	}
	emailSession(t, fx, c, addr)
	if browserCookie(t, fx, c, welcomeCookie) != "" {
		t.Fatal("existing user got a welcome cookie")
	}
	if methods, err := fx.st.SignInMethodsFor(addr); err != nil || len(methods) != 1 {
		t.Fatalf("methods after sign-in = %v, %v; want one", methods, err)
	}
	if id, err := fx.st.LastAccount(context.Background(), addr); err != nil || id != acctID {
		t.Fatalf("last account = %d, %v; want %d", id, err, acctID)
	}
}

func TestSessionMethodID(t *testing.T) {
	s := openTestStore(t)
	now := time.Now().Truncate(time.Second)
	for _, methodID := range []int64{0, 42} {
		var raw string
		var err error
		if methodID == 0 {
			raw, err = s.CreateSessionMethod("pat@example.test", "", MethodEmail, now)
		} else {
			raw, err = s.CreateSessionVia("pat@example.test", "", MethodEmail, methodID, now)
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, at := range []time.Time{now, now.Add(SessionTTL)} {
			if id, ok := s.SessionMethodID(raw, at); !ok || id != methodID {
				t.Fatalf("session method = %d, %v; want %d, true", id, ok, methodID)
			}
		}
		if id, ok := s.SessionMethodID(raw, now.Add(SessionTTL+time.Second)); ok || id != 0 {
			t.Fatalf("expired session method = %d, %v", id, ok)
		}
		if err := s.DeleteSession(raw); err != nil {
			t.Fatal(err)
		}
		if id, ok := s.SessionMethodID(raw, now); ok || id != 0 {
			t.Fatalf("deleted session method = %d, %v", id, ok)
		}
	}
	if id, ok := s.SessionMethodID("unknown", now); ok || id != 0 {
		t.Fatalf("unknown session method = %d, %v", id, ok)
	}
}

func TestSessionMethodIDMigration(t *testing.T) {
	s := openTestStore(t)
	now := time.Now().Truncate(time.Second)
	raw, err := s.CreateSession("pat@example.test", "keymail-grant", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`ALTER TABLE sessions DROP COLUMN method_id`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := s.migrate(); err != nil {
			t.Fatal(err)
		}
		if id, ok := s.SessionMethodID(raw, now); !ok || id != 0 {
			t.Fatalf("legacy session method = %d, %v; want 0, true", id, ok)
		}
		if addr, method, ok := s.SessionInfo(raw, now); !ok || addr != "pat@example.test" || method != MethodKeymail {
			t.Fatalf("legacy session = %q, %q, %v", addr, method, ok)
		}
	}
}
