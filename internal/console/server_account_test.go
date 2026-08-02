package console

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// Account existence must not be probeable: a signed-in non-member asking for
// an account URL gets the BYTE-IDENTICAL response a nonexistent page gets.
// Same assertion shape as TestFleetOperatorOnly — compare the full body
// against a genuinely unrouted path.
func TestNonMemberGetsIdenticalNotFound(t *testing.T) {
	fx := newConsoleFixture(t)
	// paul owns the fixture account; bob is signed in but is not a member.
	fx.setUser("bob@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-bob")

	memberStatus, _, memberBody := get(t, c, fx.u("/"))
	ghostStatus, _, ghostBody := get(t, c, fx.ts.URL+"/definitely-not-a-page")
	if memberStatus != http.StatusNotFound || memberStatus != ghostStatus {
		t.Fatalf("non-member account URL = %d, nonexistent page = %d; want both 404", memberStatus, ghostStatus)
	}
	if memberBody != ghostBody {
		t.Fatalf("non-member 404 body differs from a nonexistent page's:\n%q\n%q", memberBody, ghostBody)
	}
	// An account that does not exist AT ALL answers identically, so you cannot
	// tell "not yours" from "not real".
	if _, _, body := get(t, c, fx.ts.URL+"/a/zzzz/"); body != ghostBody {
		t.Fatalf("nonexistent account body differs: %q", body)
	}
	// And the mutation routes are gated the same way.
	st, _, _ := postForm(t, c, fx.u("/apps/kass/promote"), url.Values{"channel": {"stable"}, "version": {"v1"}})
	if st != http.StatusNotFound {
		t.Errorf("non-member promote = %d, want 404", st)
	}
}

func TestLandingRedirectsToLastAccount(t *testing.T) {
	fx := newConsoleFixture(t)
	c := newBrowser(t)
	signUp(t, fx, c, "code-1")

	// Signing up lands somewhere; visiting the fixture account sets the MRU.
	if st, _, _ := get(t, c, fx.u("/")); st != http.StatusOK {
		t.Fatalf("account home = %d", st)
	}
	// A second account, visited after, becomes the MRU.
	id := NewAccountID()
	sqid := accountSqid(id)
	if err := fx.st.CreateAccount(id, sqid, "Second", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if st, _, _ := get(t, c, fx.ts.URL+"/a/"+sqid+"/"); st != http.StatusOK {
		t.Fatalf("second account home = %d", st)
	}
	st, loc, _ := get(t, c, fx.ts.URL+"/")
	if st != http.StatusFound || loc != "/a/"+sqid+"/" {
		t.Fatalf("landing = %d -> %q, want 302 -> /a/%s/", st, loc, sqid)
	}
}

// A user with no memberships at all gets a personal account minted on the
// spot — with a bucket manifest, so every box materializes the same identity.
func TestLandingMintsPersonalAccountWhenNoMemberships(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.setUser("newbie@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-new")

	st, loc, _ := get(t, c, fx.ts.URL+"/")
	if st != http.StatusFound || !strings.HasPrefix(loc, "/a/") {
		t.Fatalf("landing = %d -> %q, want 302 into an account", st, loc)
	}
	accts, err := fx.st.AccountsFor("newbie@keymail.dev")
	if err != nil || len(accts) != 1 {
		t.Fatalf("AccountsFor = %+v %v, want one minted account", accts, err)
	}
	if accts[0].Role != RoleOwner {
		t.Errorf("minted account role = %q, want owner", accts[0].Role)
	}
	if loc != "/a/"+accts[0].Sqid+"/" {
		t.Errorf("landed at %q, want /a/%s/", loc, accts[0].Sqid)
	}
	// The manifest is in the bucket, and its sqid is the frozen encoding.
	if _, _, err := fx.rel.Get(t.Context(), AccountManifestKey(accts[0].Sqid)); err != nil {
		t.Fatalf("no account manifest in the bucket: %v", err)
	}
	if accountSqid(accts[0].ID) != accts[0].Sqid {
		t.Errorf("minted sqid %q is not Sqid(%d)", accts[0].Sqid, accts[0].ID)
	}
	// Landing again does NOT mint a second one.
	get(t, c, fx.ts.URL+"/")
	if accts, _ := fx.st.AccountsFor("newbie@keymail.dev"); len(accts) != 1 {
		t.Errorf("a second landing minted another account: %+v", accts)
	}
}

func TestOwnerOnlyActionsRefuseMembers(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.AddMember(OpsAccountID, "sam@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	fx.setUser("sam@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-sam")
	csrf := sessionToken(t, fx, c)

	// A member CAN deploy...
	if st, _, _ := get(t, c, fx.u("/apps/kass")); st != http.StatusOK {
		t.Fatalf("member app page = %d, want 200", st)
	}
	// ...but cannot invite or revoke: owner-only actions answer with the same
	// 404 a non-member gets, so a member cannot even probe them.
	st, _, _ := postForm(t, c, fx.u("/invite"),
		url.Values{"csrf": {csrf}, "address": {"kim@keymail.dev"}})
	if st != http.StatusNotFound {
		t.Errorf("member invite = %d, want 404", st)
	}
	if pending, _ := fx.st.PendingInvites(OpsAccountID); len(pending) != 0 {
		t.Errorf("a member's refused invite still created one: %+v", pending)
	}
	st, _, _ = postForm(t, c, fx.u("/invite/revoke"), url.Values{"csrf": {csrf}, "token": {"whatever"}})
	if st != http.StatusNotFound {
		t.Errorf("member revoke = %d, want 404", st)
	}
}

func TestInviteAcceptCreatesMembership(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := newBrowser(t)
	signUp(t, fx, owner, "code-owner")
	csrf := sessionToken(t, fx, owner)

	st, loc, _ := postForm(t, owner, fx.u("/invite"),
		url.Values{"csrf": {csrf}, "address": {"sam@keymail.dev"}})
	if st != http.StatusSeeOther || loc != fx.path("/") {
		t.Fatalf("invite = %d -> %q", st, loc)
	}
	pending, _ := fx.st.PendingInvites(OpsAccountID)
	if len(pending) != 1 || pending[0].Address != "sam@keymail.dev" {
		t.Fatalf("PendingInvites = %+v", pending)
	}
	// The link went into sam's Keymail inbox, not an email.
	sent := fx.fk.sentBodies()
	if len(sent) == 0 || !strings.Contains(strings.Join(sent, "\n"), "/invite/"+pending[0].Token) {
		t.Fatalf("invite link not delivered through keymail: %v", sent)
	}

	// Sam signs in and accepts.
	fx.setUser("sam@keymail.dev")
	sam := newBrowser(t)
	signUp(t, fx, sam, "code-sam")
	st, loc, _ = get(t, sam, fx.ts.URL+"/invite/"+pending[0].Token)
	if st != http.StatusSeeOther || loc != fx.path("/") {
		t.Fatalf("accept = %d -> %q, want 303 -> the account", st, loc)
	}
	if role, _ := fx.st.Role(OpsAccountID, "sam@keymail.dev"); role != RoleMember {
		t.Fatalf("role after accept = %q, want member", role)
	}
	if st, _, _ := get(t, sam, fx.u("/")); st != http.StatusOK {
		t.Errorf("accepted member cannot see the account: %d", st)
	}
	// Single use.
	if st, _, _ := get(t, sam, fx.ts.URL+"/invite/"+pending[0].Token); st == http.StatusSeeOther {
		t.Error("invite link worked twice")
	}
}

func TestSwitcherListsOnlyMyAccounts(t *testing.T) {
	fx := newConsoleFixture(t)
	// An account paul is not a member of.
	otherID := NewAccountID()
	if err := fx.st.CreateAccount(otherID, accountSqid(otherID), "Someone Else", "sam@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	mineID := NewAccountID()
	if err := fx.st.CreateAccount(mineID, accountSqid(mineID), "Mine", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	c := newBrowser(t)
	signUp(t, fx, c, "code-1")
	_, _, body := get(t, c, fx.u("/"))
	if !strings.Contains(body, "Mine") {
		t.Error("switcher is missing an account the user belongs to")
	}
	if strings.Contains(body, "Someone Else") {
		t.Errorf("switcher lists an account the user is not a member of:\n%s", body)
	}
	if !strings.Contains(body, "/a/"+accountSqid(mineID)+"/") {
		t.Error("switcher has no link to the user's other account")
	}
}

// Creating an account from the console: minted id, bucket manifest, owner
// membership, and you land in it.
func TestCreateAccountFromConsole(t *testing.T) {
	fx := newConsoleFixture(t)
	c := newBrowser(t)
	signUp(t, fx, c, "code-1")
	csrf := sessionToken(t, fx, c)

	st, loc, _ := postForm(t, c, fx.ts.URL+"/accounts/new",
		url.Values{"csrf": {csrf}, "name": {"Kass"}})
	if st != http.StatusSeeOther || !strings.HasPrefix(loc, "/a/") {
		t.Fatalf("create account = %d -> %q", st, loc)
	}
	accts, _ := fx.st.AccountsFor("paul@keymail.dev")
	var made *Account
	for i := range accts {
		if accts[i].Name == "Kass" {
			made = &accts[i]
		}
	}
	if made == nil || made.Role != RoleOwner {
		t.Fatalf("AccountsFor = %+v, want an owned Kass", accts)
	}
	if _, _, err := fx.rel.Get(t.Context(), AccountManifestKey(made.Sqid)); err != nil {
		t.Errorf("no manifest for the new account: %v", err)
	}
	if loc != "/a/"+made.Sqid+"/" {
		t.Errorf("landed at %q, want the new account", loc)
	}
}

// App names are unique per ACCOUNT: the same name in two accounts is two
// different apps, with two different bucket prefixes.
func TestSameAppNameInTwoAccounts(t *testing.T) {
	fx := newConsoleFixture(t)
	c := newBrowser(t)
	signUp(t, fx, c, "code-1")
	csrf := sessionToken(t, fx, c)

	id := NewAccountID()
	sqid := accountSqid(id)
	if err := fx.st.CreateAccount(id, sqid, "Second", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, base := range []string{fx.path(""), "/a/" + sqid} {
		st, _, _ := postForm(t, c, fx.ts.URL+base+"/apps/new",
			url.Values{"csrf": {csrf}, "name": {"blog"}})
		if st != http.StatusSeeOther {
			t.Fatalf("claim blog under %s = %d", base, st)
		}
	}
	for _, acct := range []int64{OpsAccountID, id} {
		apps, err := fx.st.AppsIn(acct)
		if err != nil || len(apps) == 0 {
			t.Fatalf("AppsIn(%d) = %v %v", acct, apps, err)
		}
		found := false
		for _, a := range apps {
			if a == "blog" {
				found = true
			}
		}
		if !found {
			t.Errorf("account %d has no blog: %v", acct, apps)
		}
	}
}
