package console

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestHunt_H4_M5_GlobalBudgetCannotBlockUnrelatedSignin(t *testing.T) {
	fx, mail := newEmailFixture(t, true)
	submit := func(address, ip string) {
		t.Helper()
		lookupAnswers(fx, address, http.StatusNotFound)
		req := httptest.NewRequest(http.MethodPost, fx.ts.URL+"/auth/continue", strings.NewReader(url.Values{"address": {address}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", fx.ts.URL)
		req.RemoteAddr = ip
		w := httptest.NewRecorder()
		fx.srv.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("continue: status=%d", w.Code)
		}
	}
	victim := "victim@example.com"
	if err := fx.st.CreateAccount(42, "cdef", "victim", victim, time.Now()); err != nil {
		t.Fatal(err)
	}
	for ip := 1; ip <= 20; ip++ {
		for n := 0; n < 10; n++ {
			submit(fmt.Sprintf("attacker-%d-%d@example.com", ip, n), fmt.Sprintf("[2001:db8:1::%x]:12345", ip))
			waitChallengeSent(t, fx, 1)
		}
	}
	if sent := len(mail.sentCopy()); sent != 200 {
		t.Fatalf("setup sent=%d; want 200", sent)
	}
	submit(victim, "[2001:db8:2::1]:12345")
	// Give the asynchronous sender its normal completion hook; no hook means
	// the production send gate never scheduled a message.
	select {
	case <-fx.srv.challengeSent:
	case <-time.After(250 * time.Millisecond):
	}
	victimSent := false
	for _, msg := range mail.sentCopy() {
		if strings.HasPrefix(msg, victim+"|") {
			victimSent = true
		}
	}
	if !victimSent {
		t.Errorf("unrelated existing user's sign-in email suppressed after 200 unauthenticated sends from 20 IPv6 addresses in one /64: victim_delivered=false total_sent=%d; want victim delivery", len(mail.sentCopy()))
	}
}
