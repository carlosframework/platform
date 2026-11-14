package console

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// Flat plans (#1033): on every plan, people cost nothing. An invite, a join
// and a removal never reach the billing provider, whatever the plan.

// ---- fixture -----------------------------------------------------------------

// newTeamsFixture is an ops fixture whose account is on a Teams (community)
// subscription at quantity 1, with members people in the account (the
// owner included), synced, the owner signed in with no fresh sign-in
// proof, counters reset.
func newTeamsFixture(t *testing.T, members int) *opsFixture {
	t.Helper()
	bf := newBillingFixture(t)
	bf.srv.billing.ready.Store(true)
	o := &opsFixture{billingFixture: bf}
	o.wire()
	fillMembers(t, bf.consoleFixture, bf.acct.ID, members)
	bf.put(bf.flatSub("sub_1", "community", "active"))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", time.Now()); err != nil {
		t.Fatal(err)
	}
	o.signInOwner(t)
	if err := o.st.ClearStepUp(o.csrf); err != nil {
		t.Fatal(err)
	}
	o.reset()
	return o
}

func (o *opsFixture) ownerAddr() string { return "owner" + o.acct.Sqid + "@example.com" }

// planQty is the plan item's quantity at the provider.
func (o *opsFixture) planQty(t *testing.T) int64 {
	t.Helper()
	price := testPriceID("example-v1/community/usd")
	for _, it := range o.sub("sub_1").Items {
		if it.PriceID == price {
			return it.Quantity
		}
	}
	t.Fatal("no plan item")
	return 0
}

func (o *opsFixture) members(t *testing.T) int { return memberCount(t, o.consoleFixture, o.acct.ID) }

type invitee struct {
	c          *http.Client
	csrf, addr string
}

// invitee signs addr in with a browser of its own.
func (o *opsFixture) invitee(t *testing.T, addr string) invitee {
	t.Helper()
	o.setUser(addr)
	c := newBrowser(t)
	signUp(t, o.consoleFixture, c, "code-"+addr)
	in := invitee{c: c, csrf: sessionToken(t, o.consoleFixture, c), addr: addr}
	o.setUser(o.ownerAddr())
	return in
}

// plainInvite is an invite to addr from the owner.
func (o *opsFixture) plainInvite(t *testing.T, addr string) string {
	t.Helper()
	tok, err := o.st.CreateInvite(o.acct.ID, addr, o.ownerAddr(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// accept is in's Join button for tok, served by the current server.
func (o *opsFixture) accept(in invitee, tok string) billingReply {
	form := url.Values{"csrf": {in.csrf}}
	req := httptest.NewRequest(http.MethodPost, o.ts.URL+"/invite/"+url.PathEscape(tok), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	u, _ := url.Parse(o.ts.URL)
	for _, ck := range in.c.Jar.Cookies(u) {
		if ck.Name != flashCookie {
			req.AddCookie(ck)
		}
	}
	rr := httptest.NewRecorder()
	o.srv.ServeHTTP(rr, req)
	return billingReply{Status: rr.Code, Loc: rr.Header().Get("Location"), Body: rr.Body.String()}
}

func (o *opsFixture) wantJoined(t *testing.T, r billingReply) {
	t.Helper()
	if r.Status != http.StatusSeeOther || r.Loc != "/a/"+o.acct.Sqid+"/" {
		t.Fatalf("accept = %d %q, want joined\n%s", r.Status, r.Loc, r.Body)
	}
}

func (o *opsFixture) teamPath(op string) string { return "/a/" + o.acct.Sqid + op }

func (o *opsFixture) removeMember(t *testing.T, addr string) billingReply {
	t.Helper()
	o.stepUp(t)
	return o.request(t, http.MethodPost, o.teamPath("/members/remove"), url.Values{"address": {addr}})
}

func (o *opsFixture) pendingInvite(t *testing.T, tok string) bool {
	t.Helper()
	_, ok := o.st.PendingInviteAddress(tok, time.Now())
	return ok
}

// ---- tests -------------------------------------------------------------------

// TestTeamsInviteAndJoinCostNothing: on Teams with 15 people, an owner's
// invite goes straight to the team page (no confirm page, no seat
// authorisation), and the join writes nothing at the provider: the plan
// item stays at 1.
func TestTeamsInviteAndJoinCostNothing(t *testing.T) {
	o := newTeamsFixture(t, 15)
	r := o.request(t, http.MethodPost, o.teamPath("/invite"), url.Values{"address": {"kim@example.com"}})
	// The fixture has no mailer, so the flash may say the link needs
	// sending by hand; either way the invite is made, with no confirm page.
	if r.Status != http.StatusSeeOther || r.Loc != o.teamPath("/team") {
		t.Fatalf("invite = %d %q flash %s:%q, want the team page", r.Status, r.Loc, r.Flash, r.FlashMsg)
	}
	pending, err := o.st.PendingInvites(o.acct.ID)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending invites = %+v, %v", pending, err)
	}
	tok := pending[0].Token
	var seatPlan string
	if err := o.st.db.QueryRow(`SELECT seat_plan FROM invites WHERE token = ?`, tok).Scan(&seatPlan); err != nil || seatPlan != "" {
		t.Fatalf("seat authorisation %q, %v; want none", seatPlan, err)
	}
	in := o.invitee(t, "kim@example.com")
	o.wantJoined(t, o.accept(in, tok))
	if o.members(t) != 16 || o.planQty(t) != 1 || o.pendingInvite(t, tok) {
		t.Fatalf("members %d plan qty %d pending %v; want 16, 1, false", o.members(t), o.planQty(t), o.pendingInvite(t, tok))
	}
	if n := o.counts()["Send"]; n != 0 || len(o.sent()) != 0 {
		t.Fatalf("%d provider writes for an invite and a join, want 0", n)
	}
	if ops := o.ops(t); len(ops) != 0 {
		t.Fatalf("billing operations = %+v, want none", ops)
	}
}

// TestTeamsRemovalSendsNothing: a removal on Teams removes and writes
// nothing at the provider.
func TestTeamsRemovalSendsNothing(t *testing.T) {
	o := newTeamsFixture(t, 15)
	if r := o.removeMember(t, "m100@example.com"); r.Status != http.StatusSeeOther || r.Flash != "ok" {
		t.Fatalf("remove = %+v", r)
	}
	if o.members(t) != 14 || o.planQty(t) != 1 {
		t.Fatalf("members %d plan qty %d; want 14 and 1", o.members(t), o.planQty(t))
	}
	if n := o.counts()["Send"]; n != 0 || len(o.ops(t)) != 0 {
		t.Fatalf("%d provider writes and %d operations for a removal, want 0", n, len(o.ops(t)))
	}
}
