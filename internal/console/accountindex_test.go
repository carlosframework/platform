package console

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestAccountsIndexMembership(t *testing.T) {
	fx := newConsoleFixture(t)
	anon := newBrowser(t)
	if status, loc, _ := get(t, anon, fx.ts.URL+"/accounts"); status != http.StatusFound || loc != "/" {
		t.Fatalf("signed out accounts = %d -> %q", status, loc)
	}
	otherID := testAccountID()
	if err := fx.st.CreateAccount(otherID, accountSqid(otherID), "other-private", "sam@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	c := signInPaul(t, fx)
	status, _, body := get(t, c, fx.ts.URL+"/accounts")
	if status != http.StatusOK || !strings.Contains(body, `href="`+navPath("/index")+`"`) {
		t.Fatalf("accounts = %d, missing own account menu", status)
	}
	if strings.Contains(body, "other-private") || strings.Contains(body, accountSqid(otherID)) {
		t.Fatal("account list exposes a non-member account")
	}
	if err := fx.st.AddMember(otherID, "paul@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	_, _, body = get(t, c, fx.ts.URL+"/accounts")
	if !strings.Contains(body, `href="/a/other-private/index"`) {
		t.Fatal("new membership is missing from account list")
	}
	if err := fx.st.RemoveMember(otherID, "paul@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	_, _, body = get(t, c, fx.ts.URL+"/accounts")
	if strings.Contains(body, "other-private") {
		t.Fatal("removed membership remains in account list")
	}
}
