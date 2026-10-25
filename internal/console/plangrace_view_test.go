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
