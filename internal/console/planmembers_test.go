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
			if _, err := removeMemberRevokingTx(tx, acct.ID, a, fx.st.gate != nil); err != nil {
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

// TestMembershipNeverChangesLimits: on Teams, adding people changes
// neither the plan row nor the published limits (#1033): 4 people or 24,
// 50 apps and instances.
func TestMembershipNeverChangesLimits(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := planAccount(t, fx, 501)
	fillMembers(t, fx, acct.ID, 4)
	applyPlan(t, fx, acct, "community", nil, nil, planNow)
	before := planRow(t, fx, acct.ID)
	recBefore, etag := readLimits(t, fx, acct.Sqid)
	var more []string
	for i := 0; i < 20; i++ {
		more = append(more, fmt.Sprintf("more%d@example.com", i))
	}
	addMembersTransition(t, fx, acct, planNow.Add(time.Minute), more...)
	if n := memberCount(t, fx, acct.ID); n != 24 {
		t.Fatalf("members = %d, want 24", n)
	}
	after := planRow(t, fx, acct.ID)
	if after.Revision != before.Revision || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("4 -> 24 people bumped the row: %+v -> %+v", before, after)
	}
	recAfter, etag2 := readLimits(t, fx, acct.Sqid)
	if etag2 != etag || recAfter.Revision != recBefore.Revision {
		t.Fatalf("4 -> 24 people republished: %+v (%s) -> %+v (%s)", recBefore, etag, recAfter, etag2)
	}
	if got := runningLimit(t, fx, acct); got != 50 {
		t.Fatalf("24 people on Teams: running things %d, want 50", got)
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
	applyPlan(t, fx, acct, "free", nil, nil, planNow)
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
	applyPlan(t, fx, acct, "free", nil, nil, planNow)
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
	applyPlan(t, fx, acct, "free", nil, nil, planNow)
	if kind, msg := invite("kim@keymail.dev"); kind != "err" || msg != capMessage("browser.cap.members", 3) {
		t.Fatalf("free, 2 members + 1 pending: flash %q %q, want err %q", kind, msg, capMessage("browser.cap.members", 3))
	}
	if pending, _ := fx.st.PendingInvites(acct.ID); len(pending) != 1 {
		t.Fatalf("a refused invite was created: %+v", pending)
	}
	// Every paid plan has unlimited people (#1033).
	applyPlan(t, fx, acct, "personal", nil, nil, planNow.Add(time.Minute))
	if kind, msg := invite("lee@keymail.dev"); kind != "ok" {
		t.Fatalf("personal: flash %q %q, want ok", kind, msg)
	}
	applyPlan(t, fx, acct, "free", nil, &plans.Limits{RunningThings: 30}, planNow.Add(2*time.Minute))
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
	if _, err := fx.st.NewServicePrincipal(acct.ID, "svc", "", svcrole.Publish, "owner"+acct.Sqid+"@example.com", planNow); err != nil {
		t.Fatal(err)
	}
	if n := memberCount(t, fx, acct.ID); n != 2 {
		t.Fatalf("MemberCount = %d, want 2", n)
	}
}

// The browser remove door waits on the member lock, and the removal moves
// nothing on the plan row (#1033).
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
	if got := planRow(t, fx, acct.ID).Revision; got != rev {
		t.Fatalf("revision %d -> %d, want unchanged (11 -> 10 people on Teams)", rev, got)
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
