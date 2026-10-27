package console

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// graceFixture turns plans on with the ops account at its running-things
// cap (warn), owners reachable by a fake console mailer.
func graceFixture(t *testing.T) (*consoleFixture, *Account, *fakeConsoleMail) {
	t.Helper()
	fx := newConsoleFixture(t)
	acct := atRunningCap(t, fx, 5)
	mailer := &fakeConsoleMail{ready: true}
	fx.srv.consoleMail = mailer
	fx.srv.sendFederated = nil
	return fx, acct, mailer
}

func capRow(t *testing.T, fx *consoleFixture, acct *Account, c capID) (capState, bool) {
	t.Helper()
	states, err := fx.st.CapStates(acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range states {
		if s.Cap == c {
			return s, true
		}
	}
	return capState{}, false
}

func goOver(t *testing.T, fx *consoleFixture, acct *Account) {
	t.Helper()
	capsApp(t, fx, acct, "overflow")
}

func TestGracePassOffWithoutACatalog(t *testing.T) {
	fx := newConsoleFixture(t)
	mailer := &fakeConsoleMail{ready: true}
	fx.srv.consoleMail = mailer
	fx.srv.planGracePass(context.Background(), planNow)
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	if states, _ := fx.st.CapStates(acct.ID); len(states) != 0 {
		t.Fatalf("rows with plans off: %v", states)
	}
	if len(mailer.sentCopy()) != 0 {
		t.Fatal("mail with plans off")
	}
}

func TestGracePassWarnsOnceAt80Percent(t *testing.T) {
	fx, acct, mailer := graceFixture(t)
	fx.srv.planGracePass(context.Background(), planNow)
	st, ok := capRow(t, fx, acct, capRunningThings)
	if !ok || st.Level != levelWarn || !st.WarnedAt.Equal(planNow.UTC().Truncate(time.Second)) {
		t.Fatalf("row = %+v, %v, want warn with WarnedAt", st, ok)
	}
	sent := mailer.sentCopy()
	if len(sent) != 1 || !strings.HasPrefix(sent[0], "paul@keymail.dev|") {
		t.Fatalf("sent = %v, want one email to the owner", sent)
	}
	fx.srv.planGracePass(context.Background(), planNow.Add(time.Hour))
	if n := len(mailer.sentCopy()); n != 1 {
		t.Fatalf("second pass sent %d emails in all, want still 1", n)
	}
}

func TestGracePassOverStartsGraceAndRecordsNotice(t *testing.T) {
	fx, acct, mailer := graceFixture(t)
	goOver(t, fx, acct)
	fx.srv.planGracePass(context.Background(), planNow)
	st, _ := capRow(t, fx, acct, capRunningThings)
	if st.Level != levelOver || !st.GraceEnds.Equal(planNow.Add(7*24*time.Hour).UTC().Truncate(time.Second)) {
		t.Fatalf("row = %+v, want over with 7 days of grace", st)
	}
	if !st.NoticeAt.Equal(planNow.UTC().Truncate(time.Second)) {
		t.Fatalf("NoticeAt = %v, want the delivered email's time", st.NoticeAt)
	}
	if len(mailer.sentCopy()) != 1 {
		t.Fatalf("sent = %v", mailer.sentCopy())
	}
}

func TestGracePassRemindsOncePerDay(t *testing.T) {
	fx, acct, mailer := graceFixture(t)
	goOver(t, fx, acct)
	ctx := context.Background()
	fx.srv.planGracePass(ctx, planNow)
	fx.srv.planGracePass(ctx, planNow.Add(time.Hour))
	if n := len(mailer.sentCopy()); n != 1 {
		t.Fatalf("after an hour: %d emails, want 1", n)
	}
	fx.srv.planGracePass(ctx, planNow.Add(24*time.Hour))
	if n := len(mailer.sentCopy()); n != 2 {
		t.Fatalf("after a day: %d emails, want 2", n)
	}
}

func TestGracePassWithoutMailRecordsNoNotice(t *testing.T) {
	fx, acct, mailer := graceFixture(t)
	mailer.err = errors.New("ses down")
	goOver(t, fx, acct)
	fx.srv.planGracePass(context.Background(), planNow)
	st, _ := capRow(t, fx, acct, capRunningThings)
	if !st.NoticeAt.IsZero() || !st.RemindedAt.IsZero() || !st.WarnedAt.IsZero() {
		t.Fatalf("row after failed delivery = %+v, want no notice and nothing marked sent", st)
	}
	if st.Level != levelOver || st.GraceEnds.IsZero() {
		t.Fatalf("grace clock did not start: %+v", st)
	}
}

func TestGracePassSkipsUnreadableMeasurements(t *testing.T) {
	fx, acct, _ := graceFixture(t)
	over := evaluateCap(nil, capStorage, 2<<30, 1<<30, planNow.Add(-48*time.Hour))
	over.AccountID, over.NoticeAt = acct.ID, planNow.Add(-24*time.Hour)
	if err := fx.st.PutCapState(over); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.SetAccountPlan(acct.ID, "personal", nil, 0, "operator", nil, "test", "ops@example.com", planNow); err != nil {
		t.Fatal(err)
	}
	fx.srv.planGracePass(context.Background(), planNow) // no storage sweep exists: storage is unknown
	st, ok := capRow(t, fx, acct, capStorage)
	if !ok || st.Level != levelOver || !st.FirstOver.Equal(over.FirstOver.Truncate(time.Second)) || st.NoticeAt.IsZero() {
		t.Fatalf("storage row after an unreadable sweep = %+v, %v, want it unchanged", st, ok)
	}
}

func TestGracePassMembersGetNoEmail(t *testing.T) {
	fx, acct, mailer := graceFixture(t)
	if err := fx.st.AddMember(acct.ID, "kim@keymail.dev", RoleMember, planNow); err != nil {
		t.Fatal(err)
	}
	fx.srv.planGracePass(context.Background(), planNow)
	for _, s := range mailer.sentCopy() {
		if strings.HasPrefix(s, "kim@keymail.dev|") {
			t.Fatalf("a member was emailed: %v", s)
		}
	}
}

func TestLapseOffRemindsWeekly(t *testing.T) {
	fx, acct, mailer := lapseFixture(t)
	sent := func() int {
		mailer.mu.Lock()
		defer mailer.mu.Unlock()
		return len(mailer.sent)
	}
	applyPlan(t, fx, acct, "free", nil, nil, planNow)
	if sent() != 1 {
		t.Fatalf("on the fall: %d emails, want 1", sent())
	}
	fx.srv.planGracePass(context.Background(), planNow.Add(week))
	if sent() != 2 {
		t.Fatalf("on turning off: %d emails, want 2", sent())
	}
	fx.srv.planGracePass(context.Background(), planNow.Add(week+24*time.Hour))
	if sent() != 2 {
		t.Fatalf("a day later: %d emails, want still 2", sent())
	}
	fx.srv.planGracePass(context.Background(), planNow.Add(2*week))
	if sent() != 3 {
		t.Fatalf("a week later: %d emails, want 3", sent())
	}
	lapseInstanceRec(t, fx, acct, "blog", "blog-2.example.com", at(10))
	fx.srv.planGracePass(context.Background(), planNow.Add(2*week+time.Hour))
	if sent() != 4 {
		t.Fatalf("another thing off: %d emails, want 4", sent())
	}
}

func TestLapseEmailNamesWhatIsOff(t *testing.T) {
	fx, acct, mailer := lapseFixture(t)
	fx.srv.cfg.Origin = "https://console.example.com"
	lapseAndTurnOff(t, fx, acct)
	mailer.mu.Lock()
	last := mailer.sent[len(mailer.sent)-1]
	mailer.mu.Unlock()
	for _, want := range []string{"blog-1.example.com", "shop-2.example.com", "https://console.example.com/a/" + acct.Sqid + "/plan/keep", "Turned off"} {
		if !strings.Contains(last, want) {
			t.Fatalf("email lacks %q:\n%s", want, last)
		}
	}
}
