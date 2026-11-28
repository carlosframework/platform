package console

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func exhaustNewPersonBudget(t *testing.T, fx *consoleFixture, global bool) {
	t.Helper()
	// Frozen at the wall clock, as production's limits clock is: handleContinue
	// mints challenges on this clock while the link page checks expiry on
	// the wall clock, so a clock frozen in the past would hand the test an
	// already-expired link.
	c := &limitClock{t: time.Now()}
	fx.srv.limits.mu.Lock()
	fx.srv.limits.now = c.now
	fx.srv.limits.mu.Unlock()
	n := 10
	if global {
		n = 200
	}
	for i := 0; i < n; i++ {
		ip := "127.0.0.1"
		if global {
			ip = fmt.Sprintf("192.0.2.%d", i/10+1)
		}
		if !fx.srv.limits.newPerson(ip) {
			t.Fatalf("budget setup refused new person %d", i+1)
		}
	}
}

func assertNoNewPerson(t *testing.T, fx *consoleFixture, addr string) {
	t.Helper()
	if n := userRows(t, fx, addr); n != 0 {
		t.Errorf("refusal created %d user rows", n)
	}
	for _, table := range []string{"sign_in_methods", "sessions", "grants"} {
		var n int
		if err := fx.st.db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE address = ?`, addr).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("refusal created %d rows in %s", n, table)
		}
	}
	if accts, err := fx.st.AccountsFor(addr); err != nil || len(accts) != 0 {
		t.Errorf("accounts after refusal = %v, %v", accts, err)
	}
}

func TestNewPersonBudgetRefusalWritesNothing(t *testing.T) {
	for _, global := range []bool{false, true} {
		for _, path := range []string{"code", "link", "keymail"} {
			t.Run(fmt.Sprintf("%s/global=%v", path, global), func(t *testing.T) {
				fx, m := newEmailFixture(t, true)
				exhaustNewPersonBudget(t, fx, global)
				const addr = "newperson@example.com"
				c := newBrowser(t)
				var status int
				var body string
				if path == "keymail" {
					fx.setUser(addr)
					status, _ = keymailWalk(t, fx, c, "", "newperson-code")
				} else {
					lookupAnswers(fx, addr, http.StatusNotFound)
					code, link := askSignin(t, fx, m, c, addr, "")
					if path == "code" {
						status, _, body = postCode(t, fx, c, code)
					} else {
						_, _, nonce := openLink(t, fx, c, link)
						status, _, body = postLink(t, fx, c, link, nonce)
					}
				}
				if status != http.StatusTooManyRequests {
					t.Fatalf("sign-in = %d, want 429: %s", status, body)
				}
				if path != "keymail" && !strings.Contains(body, copyText("signup.busy")) {
					t.Errorf("refusal missing approved copy: %s", body)
				}
				assertNoNewPerson(t, fx, addr)
				if raw := browserCookie(t, fx, c, sessionCookie); raw != "" {
					t.Error("refusal set a session cookie")
				}
			})
		}
	}
}

func TestNewPersonBudgetSparesReturning(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%v", legacy), func(t *testing.T) {
			fx, m := newEmailFixture(t, true)
			const addr = "returning@example.com"
			if legacy {
				if _, err := fx.st.EnsureUser(addr, time.Now()); err != nil {
					t.Fatal(err)
				}
			} else if _, _, err := fx.st.ResolveSignIn(MethodEmail, addr, time.Now()); err != nil {
				t.Fatal(err)
			}
			exhaustNewPersonBudget(t, fx, true)
			lookupAnswers(fx, addr, http.StatusNotFound)
			c := newBrowser(t)
			code, _ := askSignin(t, fx, m, c, addr, "")
			status, _, body := postCode(t, fx, c, code)
			if status != http.StatusSeeOther {
				t.Fatalf("returning sign-in = %d: %s", status, body)
			}
			emailSession(t, fx, c, addr)
			// Even consulting the budget for a returning person is a failure.
			fx.srv.limits.mu.Lock()
			fx.srv.limits.now = func() time.Time { panic("returning person touched budget") }
			fx.srv.limits.mu.Unlock()
			w := httptest.NewRecorder()
			fx.srv.finishSignin(w, httptest.NewRequest(http.MethodGet, "/", nil), addr, "", MethodEmail, "")
			if w.Code != http.StatusSeeOther {
				t.Fatalf("returning finishSignin = %d", w.Code)
			}
		})
	}
}

func TestNewPersonBudgetLookupError(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.Close(); err != nil {
		t.Fatal(err)
	}
	fx.srv.limits.now = func() time.Time { panic("lookup error touched budget") }
	w := httptest.NewRecorder()
	fx.srv.finishSignin(w, httptest.NewRequest(http.MethodGet, "/", nil), "newperson@example.com", "", MethodEmail, "")
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "Could not record your account. Please try again.") {
		t.Fatalf("lookup error = %d: %s", w.Code, w.Body.String())
	}
	for _, ck := range w.Result().Cookies() {
		if ck.Name == sessionCookie {
			t.Error("lookup error set a session cookie")
		}
	}
}
