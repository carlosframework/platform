package console

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/svcrole"
	"github.com/carlosframework/platform/internal/telemetry"
)

// teamBody is the Team page as c sees it now (which also consumes a flash).
func teamBody(t *testing.T, fx *consoleFixture, c *http.Client) string {
	t.Helper()
	status, _, body := get(t, c, fx.u("/team"))
	if status != http.StatusOK {
		t.Fatalf("GET team = %d", status)
	}
	return html.UnescapeString(body)
}

// TestMemberRolePromoteAndDemote: an owner makes a member an owner (two
// owners, no hand-over), then makes them a member again. Each change waits
// for the step-up and says what happened.
func TestMemberRolePromoteAndDemote(t *testing.T) {
	fx, c, csrf := memberFixture(t)
	const kim = "kim@keymail.dev"

	status, loc, body := postGated(t, fx, c, fx.u("/members/role"),
		url.Values{"csrf": {csrf}, "address": {kim}, "role": {RoleOwner}})
	if status != http.StatusSeeOther || loc != fx.path("/team") {
		t.Fatalf("promote = %d -> %q:\n%s", status, loc, body)
	}
	if role, _ := fx.st.Role(OpsAccountID, kim); role != RoleOwner {
		t.Fatalf("kim is %q after promotion, want owner", role)
	}
	if role, _ := fx.st.Role(OpsAccountID, "paul@keymail.dev"); role != RoleOwner {
		t.Fatalf("the promoting owner is %q, want still owner", role)
	}
	if page := teamBody(t, fx, c); !strings.Contains(page, teamRoleText("team.role_owner_ok", "address", kim)) {
		t.Errorf("no promotion notice on the team page:\n%s", page)
	}

	status, loc, body = postGated(t, fx, c, fx.u("/members/role"),
		url.Values{"csrf": {csrf}, "address": {kim}, "role": {RoleMember}})
	if status != http.StatusSeeOther || loc != fx.path("/team") {
		t.Fatalf("demote = %d -> %q:\n%s", status, loc, body)
	}
	if role, _ := fx.st.Role(OpsAccountID, kim); role != RoleMember {
		t.Fatalf("kim is %q after demotion, want member", role)
	}
	if page := teamBody(t, fx, c); !strings.Contains(page, teamRoleText("team.role_member_ok", "address", kim)) {
		t.Errorf("no demotion notice on the team page:\n%s", page)
	}
}

// TestMemberRoleNeedsStepUp: a good CSRF token alone changes nothing; the
// POST is sent to confirm it's you first.
func TestMemberRoleNeedsStepUp(t *testing.T) {
	fx, c, csrf := memberFixture(t)
	status, loc, _ := postForm(t, c, fx.u("/members/role"),
		url.Values{"csrf": {csrf}, "address": {"kim@keymail.dev"}, "role": {RoleOwner}})
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, fx.fk.srv.URL) {
		t.Fatalf("un-stepped-up promote = %d -> %q, want a redirect to confirm", status, loc)
	}
	if role, _ := fx.st.Role(OpsAccountID, "kim@keymail.dev"); role != RoleMember {
		t.Fatalf("role changed before the step-up (%q)", role)
	}
}

// TestMemberRoleIsOwnerOnly: a member promoting themselves meets the same
// byte-identical 404 as a stranger, and nothing changes.
func TestMemberRoleIsOwnerOnly(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.AddMember(OpsAccountID, "sam@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	fx.setUser("sam@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-sam-memberrole")
	form := url.Values{"csrf": {sessionToken(t, fx, c)}, "address": {"sam@keymail.dev"}, "role": {RoleOwner}}
	status, _, memberBody := postForm(t, c, fx.u("/members/role"), form)
	if status != http.StatusNotFound {
		t.Fatalf("member promoting themselves = %d, want 404", status)
	}
	strangerBody := strangerRefusal(t, fx, "code-zoe-memberrole", fx.u("/members/role"),
		url.Values{"address": {"sam@keymail.dev"}, "role": {RoleOwner}})
	if memberBody != strangerBody {
		t.Fatalf("refusals differ:\n(member) %q\n(stranger) %q", memberBody, strangerBody)
	}
	if role, _ := fx.st.Role(OpsAccountID, "sam@keymail.dev"); role != RoleMember {
		t.Fatalf("sam is %q, want member", role)
	}
}

// TestMemberRoleNeverAddsAnyone: promoting an address with no membership is
// refused and adds nobody; a role outside owner/member is a 400.
func TestMemberRoleNeverAddsAnyone(t *testing.T) {
	fx, c, csrf := memberFixture(t)
	const stranger = "nobody@keymail.dev"
	status, _, body := postGated(t, fx, c, fx.u("/members/role"),
		url.Values{"csrf": {csrf}, "address": {stranger}, "role": {RoleOwner}})
	if status != http.StatusSeeOther {
		t.Fatalf("promote a non-member = %d:\n%s", status, body)
	}
	if role, _ := fx.st.Role(OpsAccountID, stranger); role != "" {
		t.Fatalf("a non-member became %q", role)
	}
	if page := teamBody(t, fx, c); !strings.Contains(page, teamRoleText("team.role_not_member", "address", stranger)) {
		t.Errorf("no not-a-member notice:\n%s", page)
	}
	if status, _, _ := postForm(t, c, fx.u("/members/role"),
		url.Values{"csrf": {csrf}, "address": {"kim@keymail.dev"}, "role": {"admin"}}); status != http.StatusBadRequest {
		t.Fatalf("role admin = %d, want 400", status)
	}
}

// TestSetMemberRoleWriteKeepsAnOwner: the store write refuses to demote the
// last owner, refuses a non-member, and a same-role write is a no-op.
func TestSetMemberRoleWriteKeepsAnOwner(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	err := fx.st.MembershipTransition(SetMemberRoleWrite(context.Background(), OpsAccountID, "paul@keymail.dev", "paul@keymail.dev", RoleMember, now))
	if err == nil || !strings.Contains(err.Error(), "last owner") {
		t.Fatalf("demoting the last owner: %v, want the last-owner refusal", err)
	}
	if got := memberRoleAdvice(err, "paul@keymail.dev"); got != teamRoleText("team.role_last_owner", "address", "paul@keymail.dev") {
		t.Errorf("advice = %q", got)
	}
	if err := fx.st.MembershipTransition(SetMemberRoleWrite(context.Background(), OpsAccountID, "paul@keymail.dev", "nobody@keymail.dev", RoleOwner, now)); err != errNotAMember {
		t.Fatalf("non-member: %v, want errNotAMember", err)
	}
	if err := fx.st.MembershipTransition(SetMemberRoleWrite(context.Background(), OpsAccountID, "paul@keymail.dev", "paul@keymail.dev", RoleOwner, now)); err != nil {
		t.Fatalf("same-role write: %v", err)
	}
}

// TestTeamPageRoleControls: an owner sees Make owner on a member's row and
// Make member on another owner's row; hand-over on every other row (so an
// owner can step down to a co-owner); nothing on their own row; a member
// sees no role controls.
func TestTeamPageRoleControls(t *testing.T) {
	fx, c, _ := memberFixture(t)
	if err := fx.st.AddMember(OpsAccountID, "sam@keymail.dev", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	page := teamBody(t, fx, c)
	row := func(addr string) string {
		i := strings.Index(page, "<td>"+addr+"</td>")
		if i < 0 {
			t.Fatalf("no row for %s:\n%s", addr, page)
		}
		end := strings.Index(page[i:], "</tr>")
		return page[i : i+end]
	}
	kim, sam, paul := row("kim@keymail.dev"), row("sam@keymail.dev"), row("paul@keymail.dev")
	if !strings.Contains(kim, teamRoleCopy["team.make_owner"]) || !strings.Contains(kim, "Hand over ownership") {
		t.Errorf("member row lacks Make owner or hand-over:\n%s", kim)
	}
	if !strings.Contains(sam, teamRoleCopy["team.make_member"]) || !strings.Contains(sam, "Hand over ownership") {
		t.Errorf("owner row: want Make member and hand-over:\n%s", sam)
	}
	if strings.Contains(paul, "/members/role") {
		t.Errorf("own row carries a role control:\n%s", paul)
	}

	fx.setUser("kim@keymail.dev")
	mc := newBrowser(t)
	signUp(t, fx, mc, "code-kim-teamrole")
	if mp := teamBody(t, fx, mc); strings.Contains(mp, "/members/role") {
		t.Errorf("a member's team page carries role controls")
	}
}

// TestMemberRoleActorMustStillOwn: the write re-checks the acting owner
// inside its own transaction, so a request that waited while another owner
// demoted its sender changes nothing. Removal and transfer do the same.
func TestMemberRoleActorMustStillOwn(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	for _, m := range []struct{ addr, role string }{{"sam@keymail.dev", RoleMember}, {"kim@keymail.dev", RoleMember}, {"zed@keymail.dev", RoleOwner}} {
		if err := fx.st.AddMember(OpsAccountID, m.addr, m.role, now); err != nil {
			t.Fatal(err)
		}
	}
	// sam is a member now: as if demoted after the handler's check.
	err := fx.st.MembershipTransition(SetMemberRoleWrite(context.Background(), OpsAccountID, "sam@keymail.dev", "kim@keymail.dev", RoleOwner, now))
	if !errors.Is(err, errActorNotOwner) {
		t.Fatalf("stale actor's promote: %v, want errActorNotOwner", err)
	}
	if role, _ := fx.st.Role(OpsAccountID, "kim@keymail.dev"); role != RoleMember {
		t.Fatalf("kim is %q after a stale promote, want member", role)
	}
	if err := fx.st.TransferOwnership(OpsAccountID, "sam@keymail.dev", "kim@keymail.dev", now); !errors.Is(err, errActorNotOwner) {
		t.Fatalf("stale actor's transfer: %v, want errActorNotOwner", err)
	}
	if role, _ := fx.st.Role(OpsAccountID, "kim@keymail.dev"); role != RoleMember {
		t.Fatalf("kim is %q after a stale transfer, want member", role)
	}
	// A co-owner can hand over to another co-owner: both owned before, the
	// sender is a member after.
	if err := fx.st.TransferOwnership(OpsAccountID, "paul@keymail.dev", "zed@keymail.dev", now); err != nil {
		t.Fatalf("transfer to a co-owner: %v", err)
	}
	if role, _ := fx.st.Role(OpsAccountID, "paul@keymail.dev"); role != RoleMember {
		t.Fatalf("paul is %q after handing over, want member", role)
	}
}

// TestMemberDoorsNeedTheExactSqid: the three member doors refuse an account
// named by anything but its sqid, so a parked step-up cannot replay onto
// another account that shares the name.
func TestMemberDoorsNeedTheExactSqid(t *testing.T) {
	fx, c, csrf := memberFixture(t)
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatalf("account: %v", err)
	}
	for _, door := range []string{"/members/role", "/members/remove", "/members/transfer"} {
		u := fx.ts.URL + "/a/" + url.PathEscape(acct.Name) + door
		status, _, _ := postGated(t, fx, c, u,
			url.Values{"csrf": {csrf}, "address": {"kim@keymail.dev"}, "role": {RoleOwner}})
		if status != http.StatusNotFound {
			t.Errorf("%s by name = %d, want 404", door, status)
		}
	}
	if role, _ := fx.st.Role(OpsAccountID, "kim@keymail.dev"); role != RoleMember {
		t.Fatalf("kim is %q, want member", role)
	}
}

// TestTelemetryHoldsServiceToMinter: an Operate credential reaches the
// owner-only telemetry door only while its minter owns the account; making
// the minter a member takes that reach away.
func TestTelemetryHoldsServiceToMinter(t *testing.T) {
	fx, _ := instanceFixture(t, "code-telemetry-minter")
	op := serviceToken(t, fx.st, OpsAccountID, "ops", "titogo", svcrole.Operate)
	makeOwner(t, fx, "paul@example.test")
	u := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/titogo/telemetry"
	const body = `{"errors":{"log_level":"warn"}}`
	if status, _, out := rawReq(t, http.MethodPut, u, op, body); status != http.StatusOK {
		t.Fatalf("owner-minted PUT = %d %s", status, out)
	}
	if err := fx.st.MembershipTransition(SetMemberRoleWrite(context.Background(), OpsAccountID, "paul@keymail.dev", "paul@example.test", RoleMember, time.Now())); err != nil {
		t.Fatal(err)
	}
	if status, _, out := rawReq(t, http.MethodPut, u, op, body); status != http.StatusForbidden {
		t.Fatalf("demoted minter's PUT = %d %s, want 403", status, out)
	}
	if err := telemetry.Update(context.Background(), fx.rel, telemetry.AppKey(fx.sqid, "titogo"), func(st *telemetry.Settings) {
		st.Protection = &telemetry.Protection{Mode: telemetry.ProtectRecordOnly}
	}); err != nil {
		t.Fatal(err)
	}
	if status, _, out := rawReq(t, http.MethodGet, u, op, ""); status != http.StatusOK || strings.TrimSpace(out) != `{"protection":{"mode":"record"}}` {
		t.Fatalf("demoted minter's GET = %d %s, want 200 with protection only", status, out)
	}
}

// TestOwnerDoorsRecheckAfterTheLock: each owner-only membership door checks
// the role before it queues on the member lock. Here every request queues
// while paul is demoted, and none of them may then act: no promotion, no
// removal, no new invitation, no revoked one.
func TestOwnerDoorsRecheckAfterTheLock(t *testing.T) {
	fx, c, csrf := memberFixture(t)
	acct := opsAccount(t, fx)
	if err := fx.st.AddMember(OpsAccountID, "zed@keymail.dev", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	pending, err := fx.st.CreateInvite(OpsAccountID, "old@keymail.dev", "paul@keymail.dev", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// One gated no-op first, so the step-up is fresh and the racing posts
	// below go straight to the lock.
	if status, _, body := postGated(t, fx, c, fx.u("/members/role"),
		url.Values{"csrf": {csrf}, "address": {"kim@keymail.dev"}, "role": {RoleMember}}); status != http.StatusSeeOther {
		t.Fatalf("warm-up = %d %s", status, body)
	}
	// Count waiters only after taking the lock ourselves, so the four
	// counted are the four posts; a failure releases the lock before the
	// fixture's cleanup waits on in-flight requests.
	release := fx.srv.lockMembers(acct.Sqid)
	var once sync.Once
	unlock := func() { once.Do(release) }
	t.Cleanup(unlock)
	waits := memberLockWaits(t, acct.Sqid)
	posts := []struct {
		path string
		form url.Values
	}{
		{"/members/role", url.Values{"address": {"kim@keymail.dev"}, "role": {RoleOwner}}},
		{"/members/remove", url.Values{"address": {"kim@keymail.dev"}}},
		{"/invite", url.Values{"address": {"new@keymail.dev"}}},
		{"/invite/revoke", url.Values{"token": {pending}}},
	}
	done := make(chan struct{}, len(posts))
	for _, p := range posts {
		p.form.Set("csrf", csrf)
		go func() {
			defer func() { done <- struct{}{} }()
			postForm(t, c, fx.u(p.path), p.form)
		}()
	}
	waitMemberWaiters(t, waits, int32(len(posts)), "the four owner posts to queue")
	// Demote paul while they wait (zed stays owner).
	if _, err := fx.st.db.Exec(`UPDATE memberships SET role = ? WHERE account_id = ? AND address = ?`,
		RoleMember, OpsAccountID, "paul@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	unlock()
	for range posts {
		<-done
	}
	if role, _ := fx.st.Role(OpsAccountID, "kim@keymail.dev"); role != RoleMember {
		t.Errorf("kim is %q, want member (neither promoted nor removed)", role)
	}
	invites, err := fx.st.PendingInvites(OpsAccountID)
	if err != nil {
		t.Fatal(err)
	}
	var sawOld bool
	for _, inv := range invites {
		if inv.Address == "new@keymail.dev" {
			t.Error("a demoted owner's queued invitation was created")
		}
		sawOld = sawOld || inv.Token == pending
	}
	if !sawOld {
		t.Error("a demoted owner's queued revoke removed the invitation")
	}
}

// TestNonCanonicalPrincipalCannotBecomeOwner: a legacy mixed-case member
// cannot sign in, so neither the role door nor a hand-over may make it an
// owner (it would satisfy the last-owner guard with nobody able to use it).
func TestNonCanonicalPrincipalCannotBecomeOwner(t *testing.T) {
	fx := newConsoleFixture(t)
	if _, err := fx.st.db.Exec(`INSERT INTO memberships (account_id, address, role, added_at) VALUES (?, ?, ?, ?)`,
		OpsAccountID, "Sam@keymail.dev", RoleMember, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	err := fx.st.MembershipTransition(SetMemberRoleWrite(context.Background(), OpsAccountID, "paul@keymail.dev", "Sam@keymail.dev", RoleOwner, time.Now()))
	if !errors.Is(err, errNonCanonicalOwner) {
		t.Fatalf("promote Sam@: %v, want errNonCanonicalOwner", err)
	}
	if err := fx.st.TransferOwnership(OpsAccountID, "paul@keymail.dev", "Sam@keymail.dev", time.Now()); !errors.Is(err, errNonCanonicalOwner) {
		t.Fatalf("hand over to Sam@: %v, want errNonCanonicalOwner", err)
	}
	if role, _ := fx.st.Role(OpsAccountID, "paul@keymail.dev"); role != RoleOwner {
		t.Fatalf("paul is %q, want still owner", role)
	}
}

// TestMemberRoleReadsOnlyThePostBody: a role in the query string is not the
// one the step-up would replay, so it is ignored (here: no role -> 400).
func TestMemberRoleReadsOnlyThePostBody(t *testing.T) {
	fx, c, csrf := memberFixture(t)
	status, _, _ := postForm(t, c, fx.u("/members/role?role=owner&address=kim@keymail.dev"),
		url.Values{"csrf": {csrf}})
	if status != http.StatusBadRequest {
		t.Fatalf("query-only role = %d, want 400", status)
	}
	if role, _ := fx.st.Role(OpsAccountID, "kim@keymail.dev"); role != RoleMember {
		t.Fatalf("kim is %q, want member", role)
	}
}
