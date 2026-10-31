package console

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/svcrole"
)

// addMembers gives the account n more members, m0@example.com onwards
// after skip.
func addMembers(t *testing.T, fx *consoleFixture, accountID int64, skip, n int) {
	t.Helper()
	for i := skip; i < skip+n; i++ {
		if err := fx.st.AddMember(accountID, fmt.Sprintf("m%d@example.com", i), RoleMember, planNow); err != nil {
			t.Fatal(err)
		}
	}
}

func memberCount(t *testing.T, fx *consoleFixture, accountID int64) int {
	t.Helper()
	n, err := fx.st.MemberCount(accountID)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// fillMembers adds members until the account has n.
func fillMembers(t *testing.T, fx *consoleFixture, accountID int64, n int) {
	t.Helper()
	have := memberCount(t, fx, accountID)
	if have > n {
		t.Fatalf("account %d already has %d members, want %d", accountID, have, n)
	}
	addMembers(t, fx, accountID, 100, n-have)
}

func planRow(t *testing.T, fx *consoleFixture, accountID int64) *AccountPlanRow {
	t.Helper()
	row, err := fx.st.AccountPlan(accountID)
	if err != nil || row == nil {
		t.Fatalf("plan row: %+v, %v", row, err)
	}
	return row
}

func runningLimit(t *testing.T, fx *consoleFixture, acct *Account) int {
	t.Helper()
	l, err := fx.srv.EffectiveLimits(acct)
	if err != nil || l == nil {
		t.Fatalf("EffectiveLimits: %+v, %v", l, err)
	}
	return l.RunningThings
}

// removeMembers is a membership transition removing each address.
func removeMembers(t *testing.T, fx *consoleFixture, acct *Account, now time.Time, addrs ...string) {
	t.Helper()
	err := fx.srv.membershipTransition(context.Background(), acct, now, func(tx *sql.Tx) error {
		for _, a := range addrs {
			if err := removeMemberTx(tx, acct.ID, a); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("membershipTransition: %v", err)
	}
}

func addMembersTransition(t *testing.T, fx *consoleFixture, acct *Account, now time.Time, addrs ...string) {
	t.Helper()
	err := fx.srv.membershipTransition(context.Background(), acct, now, func(tx *sql.Tx) error {
		for _, a := range addrs {
			if err := addMemberTx(tx, acct.ID, a, RoleMember, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("membershipTransition: %v", err)
	}
}

func TestTeamLimitsFollowMembers(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := planAccount(t, fx, 501)
	fillMembers(t, fx, acct.ID, 12)
	applyPlan(t, fx, acct, "community", nil, nil, planNow)
	if row := planRow(t, fx, acct.ID); row.Seats != 0 {
		t.Fatalf("operator row seats = %d, want 0", row.Seats)
	}
	if got := runningLimit(t, fx, acct); got != 60 {
		t.Fatalf("12 members: running things %d, want 60", got)
	}
	removeMembers(t, fx, acct, planNow.Add(time.Minute), "m100@example.com", "m101@example.com")
	if got := runningLimit(t, fx, acct); got != 50 {
		t.Fatalf("10 members: running things %d, want 50", got)
	}
	// The minimum: fewer than 10 members is still limited at 10.
	removeMembers(t, fx, acct, planNow.Add(2*time.Minute), "m102@example.com")
	if got := runningLimit(t, fx, acct); got != 50 {
		t.Fatalf("9 members: running things %d, want 50 (minimum 10)", got)
	}
}

func TestSeatsPinTeamLimits(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := planAccount(t, fx, 501)
	fillMembers(t, fx, acct.ID, 3)
	if err := fx.srv.applyAccountPlan(context.Background(), acct, "community", nil, 14, PlanSourceOperator, nil, "r", "ops@example.com", planNow); err != nil {
		t.Fatal(err)
	}
	if row := planRow(t, fx, acct.ID); row.Seats != 14 {
		t.Fatalf("seats = %d, want 14", row.Seats)
	}
	if got := runningLimit(t, fx, acct); got != 70 {
		t.Fatalf("seats 14 with 3 members: running things %d, want 70", got)
	}
	// A pinned row does not follow the count.
	rev := planRow(t, fx, acct.ID).Revision
	addMembersTransition(t, fx, acct, planNow.Add(time.Minute), "x@example.com")
	if row := planRow(t, fx, acct.ID); row.Revision != rev {
		t.Fatalf("a pinned row's revision moved on a join: %d -> %d", rev, row.Revision)
	}
	if got := runningLimit(t, fx, acct); got != 70 {
		t.Fatalf("seats 14 with 4 members: running things %d, want 70", got)
	}
}

// A join on a live-counted community account, through the accept door.
func TestMembershipRiseReconvergesAndPublishes(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.setUser("sam@keymail.dev")
	sam := newBrowser(t)
	signUp(t, fx, sam, "code-sam")
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	governOps(fx) // the fixture account is ops
	acct := opsAccount(t, fx)
	fillMembers(t, fx, acct.ID, 10)
	applyPlan(t, fx, acct, "community", nil, nil, planNow)
	before := planRow(t, fx, acct.ID)
	tok, err := fx.st.CreateInvite(acct.ID, "sam@keymail.dev", "paul@keymail.dev", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	st, _, _ := postForm(t, sam, fx.ts.URL+"/invite/"+tok, url.Values{"csrf": {sessionToken(t, fx, sam)}})
	if st != http.StatusSeeOther {
		t.Fatalf("accept = %d, want 303", st)
	}
	if n := memberCount(t, fx, acct.ID); n != 11 {
		t.Fatalf("members = %d, want 11", n)
	}
	after := planRow(t, fx, acct.ID)
	if after.Revision != before.Revision+1 {
		t.Fatalf("revision %d -> %d, want +1", before.Revision, after.Revision)
	}
	if after.PublishedRevision != after.Revision {
		t.Fatalf("published_revision %d, want %d", after.PublishedRevision, after.Revision)
	}
	rec, _ := readLimits(t, fx, acct.Sqid)
	if rec == nil || rec.Revision != after.Revision || rec.Limits.RunningThings != 55 {
		t.Fatalf("record = %+v, want revision %d with 55 running things", rec, after.Revision)
	}
	// The grace pass ran on the new limits.
	states, err := fx.st.CapStates(acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	ran := false
	for _, s := range states {
		if s.Cap == capRunningThings && s.Limit == 55 {
			ran = true
		}
	}
	if !ran {
		t.Fatalf("no running-things state at the new limit: %+v", states)
	}
}

func TestMembershipFallStartsLapse(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := planAccount(t, fx, 501)
	fillMembers(t, fx, acct.ID, 14)
	applyPlan(t, fx, acct, "community", nil, nil, planNow.Add(-time.Hour))
	// More running things than 11 members cover (55), so the lapse
	// outlives the call's own re-converge.
	for i := 0; i < 60; i++ {
		lapseApp_(t, fx, acct, fmt.Sprintf("app%02d", i), at(-200+i))
	}
	old := planNow.Add(-30 * 24 * time.Hour)
	if err := fx.st.PutCapState(capState{AccountID: acct.ID, Cap: capRunningThings, Level: levelOver, Used: 99, Limit: 70,
		FirstOver: old, GraceEnds: old.Add(week), UpdatedAt: old}); err != nil {
		t.Fatal(err)
	}
	removeMembers(t, fx, acct, planNow, "m100@example.com", "m101@example.com", "m102@example.com")
	if got := lapseSince(t, fx, acct); !got.Equal(planNow) {
		t.Fatalf("14 -> 11: lapse_since = %v, want %v", got, planNow)
	}
	states, err := fx.st.CapStates(acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range states {
		if s.Cap == capRunningThings && s.FirstOver.Equal(old) {
			t.Fatalf("the running-things grace clock kept its old start: %+v", s)
		}
	}
}

func TestMembershipNoLimitChangeWritesNothing(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := planAccount(t, fx, 501)
	fillMembers(t, fx, acct.ID, 4)
	applyPlan(t, fx, acct, "community", nil, nil, planNow)
	before := planRow(t, fx, acct.ID)
	recBefore, etag := readLimits(t, fx, acct.Sqid)
	addMembersTransition(t, fx, acct, planNow.Add(time.Minute), "fifth@example.com")
	if n := memberCount(t, fx, acct.ID); n != 5 {
		t.Fatalf("members = %d, want 5", n)
	}
	after := planRow(t, fx, acct.ID)
	if after.Revision != before.Revision || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("4 -> 5 (billed 10 both) bumped the row: %+v -> %+v", before, after)
	}
	recAfter, etag2 := readLimits(t, fx, acct.Sqid)
	if etag2 != etag || recAfter.Revision != recBefore.Revision {
		t.Fatalf("4 -> 5 republished: %+v (%s) -> %+v (%s)", recBefore, etag, recAfter, etag2)
	}
}

func TestMembershipPublishFailureRetried(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := planAccount(t, fx, 501)
	fillMembers(t, fx, acct.ID, 10)
	applyPlan(t, fx, acct, "community", nil, nil, planNow)
	fp := &planFailingPuts{Store: fx.rel}
	fx.srv.cfg.Releases = fp
	fp.n.Store(1000)
	addMembersTransition(t, fx, acct, planNow.Add(time.Minute), "eleventh@example.com")
	row := planRow(t, fx, acct.ID)
	if row.PublishedRevision >= row.Revision {
		t.Fatalf("published_revision %d not behind revision %d after a failed publish", row.PublishedRevision, row.Revision)
	}
	fp.n.Store(0)
	fx.srv.planLimitsPass(context.Background(), planNow.Add(2*time.Minute))
	row = planRow(t, fx, acct.ID)
	if row.PublishedRevision != row.Revision {
		t.Fatalf("the limits pass left published_revision %d, revision %d", row.PublishedRevision, row.Revision)
	}
	if rec, _ := readLimits(t, fx, acct.Sqid); rec == nil || rec.Limits.RunningThings != 55 {
		t.Fatalf("record after the pass = %+v, want 55 running things", rec)
	}
}

// memberLockWaits counts waiters on the member lock for sqid.
func memberLockWaits(t *testing.T, sqid string) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	h := func(kind, key, event string) {
		if kind == "member" && key == sqid && event == lockWaiting {
			n.Add(1)
		}
	}
	lifetimeLockHook.Store(&h)
	t.Cleanup(func() { lifetimeLockHook.Store(nil) })
	return &n
}

func waitMemberWaiters(t *testing.T, n *atomic.Int32, want int32, what string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for n.Load() < want {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestConcurrentInvitesRespectCap(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := newBrowser(t)
	signUp(t, fx, owner, "code-owner")
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	governOps(fx) // the fixture account is ops
	acct := opsAccount(t, fx)
	fillMembers(t, fx, acct.ID, 2)
	applyPlan(t, fx, acct, "personal", nil, nil, planNow)
	inviteAttempts(fx)
	csrf := sessionToken(t, fx, owner)
	waits := memberLockWaits(t, acct.Sqid)
	// Hold the lock so both invites queue on it, then let them race.
	unlock := fx.srv.lockMembers(acct.Sqid)
	var wg sync.WaitGroup
	for _, to := range []string{"kim@keymail.dev", "lee@keymail.dev"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			postForm(t, owner, fx.u("/invite"), url.Values{"csrf": {csrf}, "address": {to}})
		}()
	}
	waitMemberWaiters(t, waits, 3, "both invites to queue on the member lock")
	unlock()
	wg.Wait()
	pending, err := fx.st.PendingInvites(acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 {
		t.Fatalf("pending invites = %+v, want exactly one", pending)
	}
}

// acceptInvitees signs up each address and gives it a pending invite to
// the ops account made directly in the store (before the cap applied).
func acceptInvitees(t *testing.T, fx *consoleFixture, addrs ...string) (browsers []*http.Client, tokens []string) {
	t.Helper()
	for i, a := range addrs {
		fx.setUser(a)
		b := newBrowser(t)
		signUp(t, fx, b, fmt.Sprintf("code-invitee-%d", i))
		tok, err := fx.st.CreateInvite(OpsAccountID, a, "paul@keymail.dev", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		browsers, tokens = append(browsers, b), append(tokens, tok)
	}
	return browsers, tokens
}

func TestConcurrentAcceptsRespectCap(t *testing.T) {
	fx := newConsoleFixture(t)
	browsers, tokens := acceptInvitees(t, fx, "kim@keymail.dev", "lee@keymail.dev")
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	governOps(fx) // the fixture account is ops
	acct := opsAccount(t, fx)
	fillMembers(t, fx, acct.ID, 2)
	applyPlan(t, fx, acct, "personal", nil, nil, planNow)
	waits := memberLockWaits(t, acct.Sqid)
	unlock := fx.srv.lockMembers(acct.Sqid)
	codes := make([]int, 2)
	var wg sync.WaitGroup
	for i := range browsers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i], _, _ = postForm(t, browsers[i], fx.ts.URL+"/invite/"+tokens[i], url.Values{"csrf": {sessionToken(t, fx, browsers[i])}})
		}()
	}
	waitMemberWaiters(t, waits, 3, "both accepts to queue on the member lock")
	unlock()
	wg.Wait()
	if n := memberCount(t, fx, acct.ID); n != 3 {
		t.Fatalf("members = %d, want 3", n)
	}
	joined, refused := 0, -1
	for i, c := range codes {
		switch c {
		case http.StatusSeeOther:
			joined++
		case http.StatusConflict:
			refused = i
		default:
			t.Fatalf("accept %d = %d", i, c)
		}
	}
	if joined != 1 || refused < 0 {
		t.Fatalf("codes = %v, want one 303 and one 409", codes)
	}
	pending, err := fx.st.PendingInvites(acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Token != tokens[refused] {
		t.Fatalf("pending = %+v, want the refused invite still pending", pending)
	}
}

func TestAcceptRechecksInsideLock(t *testing.T) {
	fx := newConsoleFixture(t)
	browsers, tokens := acceptInvitees(t, fx, "kim@keymail.dev")
	acct := opsAccount(t, fx)
	waits := memberLockWaits(t, acct.Sqid)
	unlock := fx.srv.lockMembers(acct.Sqid)
	code := make(chan int, 1)
	go func() {
		c, _, _ := postForm(t, browsers[0], fx.ts.URL+"/invite/"+tokens[0], url.Values{"csrf": {sessionToken(t, fx, browsers[0])}})
		code <- c
	}()
	waitMemberWaiters(t, waits, 2, "the accept to queue on the member lock")
	// The revoke lands while the accept waits.
	if err := fx.st.RevokeInvite(tokens[0]); err != nil {
		t.Fatal(err)
	}
	unlock()
	select {
	case c := <-code:
		if c != http.StatusGone {
			t.Fatalf("accept after revoke = %d, want 410", c)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("accept never answered")
	}
	if role, _ := fx.st.Role(acct.ID, "kim@keymail.dev"); role != "" {
		t.Fatalf("a revoked invite joined (role %q)", role)
	}
}

func TestMemberCapAtInvite(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := newBrowser(t)
	signUp(t, fx, owner, "code-owner")
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	governOps(fx) // the fixture account is ops
	acct := opsAccount(t, fx)
	fillMembers(t, fx, acct.ID, 2)
	if _, err := fx.st.CreateInvite(acct.ID, "waiting@keymail.dev", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	inviteAttempts(fx)
	csrf := sessionToken(t, fx, owner)
	invite := func(to string) (string, string) {
		postForm(t, owner, fx.u("/invite"), url.Values{"csrf": {csrf}, "address": {to}})
		return inviteFlashAfter(t, owner, fx.ts.URL)
	}
	applyPlan(t, fx, acct, "personal", nil, nil, planNow)
	if kind, msg := invite("kim@keymail.dev"); kind != "err" || msg != capMessage("browser.cap.members", 3) {
		t.Fatalf("personal, 2 members + 1 pending: flash %q %q, want err %q", kind, msg, capMessage("browser.cap.members", 3))
	}
	if pending, _ := fx.st.PendingInvites(acct.ID); len(pending) != 1 {
		t.Fatalf("a refused invite was created: %+v", pending)
	}
	applyPlan(t, fx, acct, "community", nil, nil, planNow.Add(time.Minute))
	if kind, msg := invite("lee@keymail.dev"); kind != "ok" {
		t.Fatalf("community: flash %q %q, want ok", kind, msg)
	}
	applyPlan(t, fx, acct, "personal", nil, &plans.Limits{RunningThings: 30}, planNow.Add(2*time.Minute))
	if kind, msg := invite("max@keymail.dev"); kind != "ok" {
		t.Fatalf("sponsored: flash %q %q, want ok", kind, msg)
	}
}

func TestMemberCountExcludesInvitesAndServices(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	addMembers(t, fx, acct.ID, 0, 1)
	if _, err := fx.st.CreateInvite(acct.ID, "invited@example.com", "owner@example.com", planNow); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.NewServicePrincipal(acct.ID, "svc", "", svcrole.Publish, "owner@example.com", planNow); err != nil {
		t.Fatal(err)
	}
	if n := memberCount(t, fx, acct.ID); n != 2 {
		t.Fatalf("MemberCount = %d, want 2", n)
	}
}

// Billing's guarded plan write compares seats too: a changed seat count is
// a write (and a revision), an unchanged one is not.
func TestSaveBillingSyncComparesSeats(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	save := func(seats int, now time.Time) bool {
		t.Helper()
		written, _, err := fx.st.SaveBillingSync(nil, acct.ID, &planChange{Plan: "community", Seats: seats, Reason: "subscription sub_1 active"}, false, nil, now)
		if err != nil {
			t.Fatal(err)
		}
		return written
	}
	if !save(10, planNow) {
		t.Fatal("first billing write not written")
	}
	rev := planRow(t, fx, acct.ID).Revision
	if save(10, planNow.Add(time.Minute)) {
		t.Fatal("unchanged seats written")
	}
	if !save(11, planNow.Add(2*time.Minute)) {
		t.Fatal("changed seats not written")
	}
	if row := planRow(t, fx, acct.ID); row.Seats != 11 || row.Revision != rev+1 {
		t.Fatalf("row after a seat change = seats %d revision %d, want 11 and %d", row.Seats, row.Revision, rev+1)
	}
}

// The browser remove door waits on the member lock and goes through the
// membership transition: on a live-counted community row the revision
// moves once the removal lands.
func TestMembershipRemoveDoorUnderLock(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := newBrowser(t)
	signUp(t, fx, owner, "code-owner")
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	governOps(fx) // the fixture account is ops
	acct := opsAccount(t, fx)
	fillMembers(t, fx, acct.ID, 11)
	applyPlan(t, fx, acct, "community", nil, nil, planNow)
	csrf := sessionToken(t, fx, owner)
	if err := fx.st.RecordStepUp(csrf, "paul@keymail.dev", time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	rev := planRow(t, fx, acct.ID).Revision
	waits := memberLockWaits(t, acct.Sqid)
	unlock := fx.srv.lockMembers(acct.Sqid)
	code := make(chan int, 1)
	go func() {
		c, _, _ := postForm(t, owner, fx.u("/members/remove"), url.Values{"csrf": {csrf}, "address": {"m100@example.com"}})
		code <- c
	}()
	waitMemberWaiters(t, waits, 2, "the remove door to queue on the member lock")
	if role, _ := fx.st.Role(acct.ID, "m100@example.com"); role == "" {
		t.Fatal("the remove door removed without the member lock")
	}
	unlock()
	select {
	case c := <-code:
		if c != http.StatusSeeOther {
			t.Fatalf("remove = %d, want 303", c)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("remove never answered")
	}
	if role, _ := fx.st.Role(acct.ID, "m100@example.com"); role != "" {
		t.Fatalf("member still holds %q", role)
	}
	if got := planRow(t, fx, acct.ID).Revision; got != rev+1 {
		t.Fatalf("revision %d -> %d, want +1 (11 -> 10 members on community)", rev, got)
	}
}

// The browser revoke door waits on the member lock.
func TestMembershipRevokeDoorUnderLock(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := newBrowser(t)
	signUp(t, fx, owner, "code-owner")
	acct := opsAccount(t, fx)
	tok, err := fx.st.CreateInvite(acct.ID, "kim@keymail.dev", "paul@keymail.dev", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	csrf := sessionToken(t, fx, owner)
	waits := memberLockWaits(t, acct.Sqid)
	unlock := fx.srv.lockMembers(acct.Sqid)
	code := make(chan int, 1)
	go func() {
		c, _, _ := postForm(t, owner, fx.u("/invite/revoke"), url.Values{"csrf": {csrf}, "token": {tok}})
		code <- c
	}()
	waitMemberWaiters(t, waits, 2, "the revoke door to queue on the member lock")
	if pending, _ := fx.st.PendingInvites(acct.ID); len(pending) != 1 {
		t.Fatalf("the revoke door revoked without the member lock: %+v", pending)
	}
	unlock()
	select {
	case c := <-code:
		if c != http.StatusSeeOther {
			t.Fatalf("revoke = %d, want 303", c)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("revoke never answered")
	}
	if pending, _ := fx.st.PendingInvites(acct.ID); len(pending) != 0 {
		t.Fatalf("invite not revoked: %+v", pending)
	}
}
