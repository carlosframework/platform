package console

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// overRow puts the ops account over its storage cap under the example
// catalog.
func overRow(t *testing.T, fx *consoleFixture) *Account {
	t.Helper()
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	governOps(fx) // the fixture account is ops
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	// The real clock: page views and CLI requests record notice at
	// time.Now(), which must not fall before the first over.
	st := evaluateCap(nil, capStorage, 1_500_000_000, 1_000_000_000, time.Now().Add(-time.Hour))
	st.AccountID = acct.ID
	if err := fx.st.PutCapState(st); err != nil {
		t.Fatal(err)
	}
	return acct
}

func TestBannerShowsPlanNotices(t *testing.T) {
	fx := newConsoleFixture(t)
	overRow(t, fx)
	c := signInPaul(t, fx)
	_, _, body := get(t, c, fx.u("/"))
	if !strings.Contains(body, "This account is over its plan: 1.5 GB of 1 GB object storage") {
		t.Fatalf("account page has no plan banner:\n%s", body)
	}
}

func TestBannerRecordsNoticeForOwnersOnly(t *testing.T) {
	fx, _, _ := memberFixture(t)
	acct := overRow(t, fx)
	kim := newBrowser(t)
	fx.setUser("kim@keymail.dev")
	signUp(t, fx, kim, "code-kim-banner")
	if _, _, body := get(t, kim, fx.u("/")); !strings.Contains(body, "over its plan") {
		t.Fatal("a member sees no banner")
	}
	if st, _ := capRow(t, fx, acct, capStorage); !st.NoticeAt.IsZero() {
		t.Fatalf("a member's page view recorded notice: %v", st.NoticeAt)
	}
	fx.setUser("paul@keymail.dev")
	owner := signInPaul(t, fx)
	get(t, owner, fx.u("/"))
	if st, _ := capRow(t, fx, acct, capStorage); st.NoticeAt.IsZero() {
		t.Fatal("an owner's page view recorded no notice")
	}
}

func TestBannerWithoutACatalogUnchanged(t *testing.T) {
	fx := newConsoleFixture(t)
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	st := evaluateCap(nil, capStorage, 2_000_000_000, 1_000_000_000, planNow)
	st.AccountID = acct.ID
	if err := fx.st.PutCapState(st); err != nil { // a row left from when plans were on
		t.Fatal(err)
	}
	c := signInPaul(t, fx)
	if _, _, body := get(t, c, fx.u("/")); strings.Contains(body, "over its plan") {
		t.Fatal("plan banner with no catalog")
	}
}

// Finding 3: notice is the banner actually served, not the page data built.
func TestBannerNoticeOnlyWhenRendered(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := overRow(t, fx)
	req := httptest.NewRequest(http.MethodGet, fx.u("/"), nil)
	rec := httptest.NewRecorder()
	p := fx.srv.accountPage(rec, req, "paul@keymail.dev", "csrf", acct, RoleOwner)
	if st, _ := capRow(t, fx, acct, capStorage); !st.NoticeAt.IsZero() {
		t.Fatal("building page data recorded notice")
	}
	fx.srv.renderMessage(rec, req, http.StatusInternalServerError, "Error", "boom") // an error page instead
	if st, _ := capRow(t, fx, acct, capStorage); !st.NoticeAt.IsZero() {
		t.Fatal("an error page recorded notice")
	}
	p.Title, p.Msg = "Apps", "ok"
	fx.srv.render(httptest.NewRecorder(), http.StatusOK, "message", p)
	if st, _ := capRow(t, fx, acct, capStorage); st.NoticeAt.IsZero() {
		t.Fatal("a rendered banner recorded no notice")
	}
}

// Plans 4b: while a stage is active the banner says what is refused.
func TestBannerSaysEmailPaused(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	governOps(fx) // the fixture account is ops
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	st := evaluateCap(nil, capEmail, 100, 50, time.Now()) // free: 50 a day, paused at 100
	st.AccountID = acct.ID
	if err := fx.st.PutCapState(st); err != nil {
		t.Fatal(err)
	}
	c := signInPaul(t, fx)
	if _, _, body := get(t, c, fx.u("/")); !strings.Contains(body, "Email is paused until midnight UTC") {
		t.Fatalf("no email-paused banner:\n%s", body)
	}
}

func TestBannerSaysStorageWritesDenied(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	governOps(fx) // the fixture account is ops
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	st := evaluateCap(nil, capStorage, 3_000_000_000, 1_000_000_000, time.Now().Add(-time.Hour)) // 3x: the hard ceiling
	st.AccountID = acct.ID
	if err := fx.st.PutCapState(st); err != nil {
		t.Fatal(err)
	}
	c := signInPaul(t, fx)
	if _, _, body := get(t, c, fx.u("/")); !strings.Contains(body, "New uploads to this account&#39;s storage are refused") {
		t.Fatalf("no storage-denied banner:\n%s", body)
	}
}

func TestBannerSaysBandwidthThrottled(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	governOps(fx) // the fixture account is ops
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	st := evaluateCap(nil, capBandwidth, 25_000_000_000, 10_737_418_240, time.Now()) // free: 10 GiB a month, 2x and over
	st.AccountID = acct.ID
	if err := fx.st.PutCapState(st); err != nil {
		t.Fatal(err)
	}
	c := signInPaul(t, fx)
	if _, _, body := get(t, c, fx.u("/")); !strings.Contains(body, "This account&#39;s apps are served more slowly until the month ends") {
		t.Fatalf("no bandwidth-throttled banner:\n%s", body)
	}
}

// lapsedOps puts the ops account on a lapse: free from a paid plan, over
// its running-things cap in grace on the real clock.
func lapsedOps(t *testing.T, fx *consoleFixture) (*Account, capState) {
	t.Helper()
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	governOps(fx) // the fixture account is ops
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	if _, err := fx.st.SetAccountPlan(acct.ID, "free", nil, 0, PlanSourceOperator, nil, "r", "ops@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.MarkLapse(acct.ID, time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	st := evaluateCap(nil, capRunningThings, 5, 3, time.Now().Add(-time.Hour))
	st.AccountID = acct.ID
	if err := fx.st.PutCapState(st); err != nil {
		t.Fatal(err)
	}
	return acct, st
}

func turnOffOne(t *testing.T, fx *consoleFixture, acct *Account, app, host string) {
	t.Helper()
	if err := fx.st.PutLapseItem(t.Context(), lapseItem{AccountID: acct.ID, App: app, Kind: lapseInstance, Ref: host,
		ThingCreated: planNow, DisabledAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
}

func TestBannerSaysLapseGrace(t *testing.T) {
	fx := newConsoleFixture(t)
	_, st := lapsedOps(t, fx)
	c := signInPaul(t, fx)
	_, _, body := get(t, c, fx.u("/"))
	if !strings.Contains(body, "plan no longer covers 5 of 3 apps and instances") || !strings.Contains(body, st.GraceEnds.UTC().Format("2 January 2006")) {
		t.Fatalf("no lapse-grace banner with the date:\n%s", body)
	}
}

func TestBannerSaysLapseOff(t *testing.T) {
	fx := newConsoleFixture(t)
	acct, _ := lapsedOps(t, fx)
	turnOffOne(t, fx, acct, "blog", "blog-1.example.com")
	c := signInPaul(t, fx)
	if _, _, body := get(t, c, fx.u("/")); !strings.Contains(body, "Turned off because this account&#39;s plan no longer covers them") {
		t.Fatalf("no lapse-off banner:\n%s", body)
	}
}

func TestNonEligibleBannerUnchanged(t *testing.T) {
	fx := newConsoleFixture(t)
	acct, _ := lapsedOps(t, fx)
	if err := fx.st.ClearLapse(acct.ID); err != nil {
		t.Fatal(err)
	}
	c := signInPaul(t, fx)
	_, _, body := get(t, c, fx.u("/"))
	if !strings.Contains(body, "This account is over its plan: 5 of 3 apps and instances") || strings.Contains(body, "no longer covers") {
		t.Fatalf("never-lapsed account's banner changed:\n%s", body)
	}
}
