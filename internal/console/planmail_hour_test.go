package console

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/release"
)

// hourMailFixture is planMailFixture under the #1076 draft: Free sends at
// most 5 emails an hour beside its 50 a day.
func hourMailFixture(t *testing.T) *consoleFixture {
	t.Helper()
	fx := planMailFixture(t)
	fx.srv.cfg.PlanCatalog = draftFreeStorageCatalog(t)
	return fx
}

func hourSends(t *testing.T, fx *consoleFixture, app string, n int, at time.Time) {
	t.Helper()
	sends(t, fx, app, n, at)
	for i := 0; i < n; i++ {
		if err := fx.st.RecordMailHourSend(context.Background(), release.OpsAccount, app, at); err != nil {
			t.Fatal(err)
		}
	}
}

// The account is held back once the hour's sends, over every app, reach
// the hourly limit, and not before.
func TestAccountMailPausesAtTheHourlyLimit(t *testing.T) {
	fx := hourMailFixture(t)
	ctx := context.Background()
	hourSends(t, fx, "blog", 3, planMailNow)
	hourSends(t, fx, "shop", 1, planMailNow)
	hourSends(t, fx, "shop", 10, planMailNow.Add(-time.Hour)) // last hour's do not count
	if paused, err := fx.srv.at(planMailNow).enforceAccountMail(ctx, release.OpsAccount); err != nil || paused {
		t.Fatalf("4 sends this hour: paused %v, %v; want no pause", paused, err)
	}
	hourSends(t, fx, "shop", 1, planMailNow)
	if paused, err := fx.srv.at(planMailNow).enforceAccountMail(ctx, release.OpsAccount); err != nil || !paused {
		t.Fatalf("5 sends this hour: paused %v, %v; want a pause", paused, err)
	}
	for _, app := range []string{"blog", "shop"} {
		if p := senderState(t, fx, app); p.Active || p.PauseKind != mail.PauseKindPlanHour {
			t.Errorf("%s sender = active %v kind %q, want held back for the hour", app, p.Active, p.PauseKind)
		}
	}
}

// The hourly pause lifts on the hour roll, not before; the day's pause
// still waits for the day.
func TestHourlyMailPauseResumesOnTheHourRoll(t *testing.T) {
	fx := hourMailFixture(t)
	ctx := context.Background()
	hourSends(t, fx, "blog", 5, planMailNow)
	fx.srv.at(planMailNow).enforceAccountMail(ctx, release.OpsAccount)
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	if err := fx.srv.at(planMailNow.Add(30*time.Minute)).resumePlanMail(ctx, acct); err != nil {
		t.Fatal(err)
	}
	if senderState(t, fx, "blog").Active {
		t.Fatal("resumed within the same hour")
	}
	if err := fx.srv.at(planMailNow.Add(time.Hour)).resumePlanMail(ctx, acct); err != nil {
		t.Fatal(err)
	}
	if !senderState(t, fx, "blog").Active || !senderState(t, fx, "shop").Active {
		t.Fatal("hourly pause not lifted on the UTC hour roll")
	}
}

// When the day's pause is due too, the account takes the day's: it is the
// one that holds longer, and an hour roll does not lift it.
func TestDailyPauseWinsOverHourly(t *testing.T) {
	fx := hourMailFixture(t)
	ctx := context.Background()
	sends(t, fx, "blog", 100, planMailNow)
	hourSends(t, fx, "blog", 5, planMailNow)
	fx.srv.at(planMailNow).enforceAccountMail(ctx, release.OpsAccount)
	if p := senderState(t, fx, "blog"); p.PauseKind != mail.PauseKindPlan {
		t.Fatalf("kind %q, want the day's", p.PauseKind)
	}
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	if err := fx.srv.at(planMailNow.Add(time.Hour)).resumePlanMail(ctx, acct); err != nil {
		t.Fatal(err)
	}
	if senderState(t, fx, "blog").Active {
		t.Fatal("an hour roll lifted the day's pause")
	}
}

// A plan with no hourly limit is never held back by the hour.
func TestNoHourlyLimitNoHourlyPause(t *testing.T) {
	fx := planMailFixture(t) // example catalog: no email_per_hour
	hourSends(t, fx, "blog", 40, planMailNow)
	if paused, err := fx.srv.at(planMailNow).enforceAccountMail(context.Background(), release.OpsAccount); err != nil || paused {
		t.Fatalf("paused %v, %v; want none", paused, err)
	}
}

// The hourly rows are pruned as new ones land, and travel with the app.
func TestMailHourSendsPrunesOldRows(t *testing.T) {
	fx := planMailFixture(t)
	ctx := context.Background()
	hourSends(t, fx, "blog", 2, planMailNow.Add(-72*time.Hour))
	hourSends(t, fx, "blog", 1, planMailNow)
	var n int
	if err := fx.st.db.QueryRow(`SELECT COUNT(*) FROM mail_hour_sends WHERE account = ? AND app = ?`, release.OpsAccount, "blog").Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d rows, %v; want only this hour's", n, err)
	}
	if got, err := fx.st.AccountHourSends(ctx, release.OpsAccount, planMailNow); err != nil || got != 1 {
		t.Fatalf("hour sends %d, %v", got, err)
	}
}

// An hourly pause that the day's sends overtake becomes the day's, and no
// resume path lifts it at the hour roll (Astra #1076 R1 finding 2): not
// the hourly pass, and not `carlos email status`, whose resume is
// resumeStaleCapPause.
func TestHourlyPauseOvertakenByTheDay(t *testing.T) {
	fx := hourMailFixture(t)
	ctx := context.Background()
	hourSends(t, fx, "blog", 5, planMailNow)
	fx.srv.at(planMailNow).enforceAccountMail(ctx, release.OpsAccount)
	if p := senderState(t, fx, "blog"); p.PauseKind != mail.PauseKindPlanHour {
		t.Fatalf("kind %q, want the hour's", p.PauseKind)
	}
	sends(t, fx, "shop", 100, planMailNow) // delayed events cross the day's
	later := planMailNow.Add(time.Hour)
	sn, _, err := mail.GetSender(ctx, fx.rel, release.OpsAccount, "blog", mail.SenderAppID)
	if err != nil {
		t.Fatal(err)
	}
	if _, resumed, err := fx.srv.at(later).resumeStaleCapPause(ctx, release.OpsAccount, "blog", mail.SenderAppID, sn); err != nil || resumed {
		t.Fatalf("status-path resume = %v, %v; want no resume with the day spent", resumed, err)
	}
	if p := senderState(t, fx, "blog"); p.Active || p.PauseKind != mail.PauseKindPlan {
		t.Fatalf("blog = active %v kind %q, want the day's pause", p.Active, p.PauseKind)
	}
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	if err := fx.srv.at(later.Add(time.Hour)).resumePlanMail(ctx, acct); err != nil {
		t.Fatal(err)
	}
	if senderState(t, fx, "blog").Active || senderState(t, fx, "shop").Active {
		t.Fatal("an hour roll lifted the day's pause")
	}
}

// The one resume rule (Paul, #1086 decision 6; Astra #1076 R2 finding 2),
// driven through every resume path: the status path and the SES path
// (both resumeStaleCapPause) and the hourly pass (resumePlanMail). Both
// apps are held in hour H. In H+1 blog is resumed and sends the hour's 5.
// shop's stale H hold must then not lift on any path until the hour is
// free again.
func TestPlanHoldsLiftOnlyUnderTheOneResumeRule(t *testing.T) {
	fx := hourMailFixture(t)
	ctx := context.Background()
	hourSends(t, fx, "blog", 5, planMailNow)
	fx.srv.at(planMailNow).enforceAccountMail(ctx, release.OpsAccount)
	h1 := planMailNow.Add(time.Hour)
	blog, _, _ := mail.GetSender(ctx, fx.rel, release.OpsAccount, "blog", mail.SenderAppID)
	if _, resumed, err := fx.srv.at(h1).resumeStaleCapPause(ctx, release.OpsAccount, "blog", mail.SenderAppID, blog); err != nil || !resumed {
		t.Fatalf("blog in a free hour: resumed %v, %v; want resumed", resumed, err)
	}
	hourSends(t, fx, "blog", 5, h1)
	shopHeld := func(path string) {
		t.Helper()
		if p := senderState(t, fx, "shop"); p.Active {
			t.Fatalf("%s lifted shop's hold with hour H+1 spent", path)
		}
	}
	shop, _, _ := mail.GetSender(ctx, fx.rel, release.OpsAccount, "shop", mail.SenderAppID)
	if _, resumed, err := fx.srv.at(h1.Add(time.Minute)).resumeStaleCapPause(ctx, release.OpsAccount, "shop", mail.SenderAppID, shop); err != nil || resumed {
		t.Fatalf("status path: resumed %v, %v", resumed, err)
	}
	shopHeld("the status path")
	if _, _, err := fx.srv.at(h1.Add(2*time.Minute)).enforceMailLimits(ctx, release.OpsAccount, "shop", mail.SenderAppID, h1.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	shopHeld("the SES path")
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	if err := fx.srv.at(h1.Add(3*time.Minute)).resumePlanMail(ctx, acct); err != nil {
		t.Fatal(err)
	}
	shopHeld("the hourly pass")
	// H+2 is a free hour: the pass lifts every plan hold.
	if err := fx.srv.at(h1.Add(time.Hour)).resumePlanMail(ctx, acct); err != nil {
		t.Fatal(err)
	}
	if !senderState(t, fx, "shop").Active || !senderState(t, fx, "blog").Active {
		t.Fatal("a free hour did not lift the plan holds")
	}
}

func TestLaunchSponsorshipMailAcrossApps(t *testing.T) {
	fx := planMailFixture(t)
	sponsorFixtureAccount(t, fx)
	cat := draftFreeStorageCatalog(t)
	cat.Ceilings.EmailPerDay = 6
	fx.srv.cfg.PlanCatalog = cat
	ctx := t.Context()
	at := time.Now().UTC()
	for i := range 5 {
		id := fmt.Sprintf("send-%d", i)
		ev := sentBy("shop", mail.Event{Type: mail.EventSend, MessageID: id, SentAt: at, At: at})
		fx.srv.recordAndEnforceMail(ctx, ev, id)
	}
	if n, err := fx.st.AccountHourSends(ctx, release.OpsAccount, at); err != nil || n != 5 {
		t.Fatalf("hourly sends = %d, %v, want 5", n, err)
	}
	for _, app := range []string{"shop", "blog"} {
		if !senderState(t, fx, app).Active {
			t.Errorf("%s paused after five sends by shop", app)
		}
	}

	// The catalog's daily safety ceiling still holds both senders.
	hourSends(t, fx, "shop", 1, at)
	if paused, err := fx.srv.at(at).enforceAccountMail(ctx, release.OpsAccount); err != nil || !paused {
		t.Fatalf("at the daily ceiling: paused %v, %v", paused, err)
	}
	for _, app := range []string{"shop", "blog"} {
		if p := senderState(t, fx, app); p.Active || p.PauseKind != mail.PauseKindPlan {
			t.Errorf("%s at the daily ceiling: active %v, kind %q", app, p.Active, p.PauseKind)
		}
	}
}
