package console

import (
	"fmt"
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

// Both account lists, the switcher and the phone's Accounts page, are in name
// order, ignoring case, whatever order the accounts were created in.
func TestAccountListsSortByName(t *testing.T) {
	fx := newConsoleFixture(t)
	c := newBrowser(t)
	signUp(t, fx, c, "code-1")
	for _, name := range []string{"zeta", "alpha", "Mike"} {
		id := testAccountID()
		if err := fx.st.CreateAccount(id, accountSqid(id), name, "paul@keymail.dev", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	inOrder := func(where, s string) {
		t.Helper()
		a, m, z := strings.Index(s, ">alpha"), strings.Index(s, ">Mike"), strings.Index(s, ">zeta")
		if a < 0 || m < 0 || z < 0 || !(a < m && m < z) {
			t.Errorf("%s: want alpha, Mike, zeta in that order (at %d, %d, %d):\n%s", where, a, m, z, s)
		}
	}
	_, _, body := get(t, c, fx.u("/"))
	inOrder("switcher", header(t, body))
	_, _, body = get(t, c, fx.ts.URL+"/accounts")
	_, nav, _ := strings.Cut(body, `class="index-nav"`)
	inOrder("accounts page", nav)
}

// The phone's Accounts page offers the switcher's find box once the list is
// long enough to need it, hidden until the script can make it work.
func TestAccountsIndexFindOnlyForLongLists(t *testing.T) {
	fx := newConsoleFixture(t)
	c := newBrowser(t)
	signUp(t, fx, c, "code-1")
	accts, err := fx.st.AccountsFor("paul@keymail.dev")
	if err != nil {
		t.Fatal(err)
	}
	for n := len(accts); n < 7; n++ {
		id := testAccountID()
		if err := fx.st.CreateAccount(id, accountSqid(id), fmt.Sprintf("short%d", n), "paul@keymail.dev", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	_, _, body := get(t, c, fx.ts.URL+"/accounts")
	if strings.Contains(body, `class="index-find"`) {
		t.Errorf("seven accounts rendered the find box")
	}
	// This one's id encodes to "new", the New account link's key: the find
	// box must still treat it as an account.
	const id = 5401
	if accountSqid(id) != "new" {
		t.Fatalf("account %d is %q, want the id that reads new", id, accountSqid(id))
	}
	if err := fx.st.CreateAccount(id, accountSqid(id), "eighth", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	_, _, body = get(t, c, fx.ts.URL+"/accounts")
	if !strings.Contains(body, `class="index-find" placeholder="Find an account" aria-label="Find an account" autocomplete="off" spellcheck="false" hidden`) ||
		!strings.Contains(body, `class="index-none" role="status" hidden>No account matches that.`) {
		t.Errorf("eight accounts rendered no find box:\n%s", body)
	}
	if !strings.Contains(body, `querySelectorAll(".index-nav a[href^='/a/']")`) ||
		!strings.Contains(body, `href="/a/eighth/index"`) || !strings.Contains(body, `href="/accounts/new"`) {
		t.Errorf("the find box does not pick the accounts, and only them, by href:\n%s", body)
	}
}
