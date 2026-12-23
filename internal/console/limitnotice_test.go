package console

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/plans"
)

// fakeHTMLMail is fakeConsoleMail that also takes HTML.
type fakeHTMLMail struct {
	fakeConsoleMail
	html []string
	// during runs as each email goes, to see what is already saved.
	during func()
}

func (f *fakeHTMLMail) SendHTML(ctx context.Context, to, subject, text, html string) error {
	if err := f.Send(ctx, to, subject, text); err != nil {
		return err
	}
	f.html = append(f.html, html)
	if f.during != nil {
		f.during()
	}
	return nil
}

// told is who was emailed, sorted, each once per email.
func (f *fakeHTMLMail) told() []string {
	var out []string
	for _, m := range f.sentCopy() {
		to, _, _ := strings.Cut(m, "|")
		out = append(out, to)
	}
	slices.Sort(out)
	return out
}

// auditDetails is the account's audit rows for action, newest first.
func auditDetails(t *testing.T, fx *consoleFixture, accountID int64, action string) []string {
	t.Helper()
	rows, err := fx.st.ActivityFeed(ActivityFilter{AccountID: accountID, Actions: []string{action}}, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		out = append(out, r.Detail)
	}
	return out
}

// planNoticeFixture is an account on the free plan with one owner, an
// operator's token and a mailer.
func planNoticeFixture(t *testing.T, code string) (*consoleFixture, *Account, *fakeHTMLMail, string) {
	t.Helper()
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	fx.srv.sendFederated = nil
	m := &fakeHTMLMail{fakeConsoleMail: fakeConsoleMail{ready: true}}
	fx.srv.consoleMail = m
	return fx, planAccount(t, fx, 501), m, planOperatorToken(t, fx, "ops@keymail.dev", code)
}

func TestOperatorPlanRaiseEmailsTheOwners(t *testing.T) {
	fx, acct, m, token := planNoticeFixture(t, "code-notice-plan")
	owner, second := "owner"+acct.Sqid+"@example.com", "second@example.com"
	for addr, role := range map[string]string{second: RoleOwner, "member@example.com": RoleMember} {
		if err := fx.st.AddMember(acct.ID, addr, role, planNow); err != nil {
			t.Fatal(err)
		}
	}
	m.during = func() {
		if row, _ := fx.st.AccountPlan(acct.ID); row == nil || row.Plan != "personal" {
			t.Errorf("an email went before the plan was saved: %+v", row)
		}
	}
	status, out := postJSON(t, accountPlanURL(fx, acct.Sqid), map[string]any{"plan": "personal", "reason": "r"}, token)
	if status != http.StatusOK {
		t.Fatalf("set = %d %v", status, out)
	}
	notice, _ := out["notice"].(map[string]any)
	if got, _ := notice["emailed"].([]any); len(got) != 2 {
		t.Fatalf("notice = %v, want both owners emailed", out["notice"])
	}
	if got := m.told(); !slices.Equal(got, []string{owner, second}) || len(m.html) != 2 {
		t.Fatalf("emailed %v (%d HTML), want each owner once and no member", got, len(m.html))
	}
	for _, want := range []string{"Emails a day", "50", "1,000", "/a/" + acct.Sqid + "/"} {
		if !strings.Contains(m.sent[0], want) || !strings.Contains(m.html[0], want) {
			t.Errorf("%q is missing from the text or the HTML", want)
		}
	}
	// The same plan again raises nothing, and a fall is not good news.
	for _, plan := range []string{"personal", "free"} {
		if _, out := postJSON(t, accountPlanURL(fx, acct.Sqid), map[string]any{"plan": plan, "reason": "r"}, token); out["notice"] != nil {
			t.Errorf("%s: notice = %v, want none", plan, out["notice"])
		}
	}
	if len(m.sent) != 2 {
		t.Errorf("%d emails, want only the raise's", len(m.sent))
	}
}

// Another change that lands first, while this one waits for the account,
// is not this one's raise.
func TestOperatorPlanRaiseCountsOnlyItsOwnChange(t *testing.T) {
	fx, acct, m, token := planNoticeFixture(t, "code-notice-race")
	unlock := sync.OnceFunc(fx.srv.lapseLock(acct.ID))
	defer unlock()
	waiting := make(chan struct{})
	fx.srv.planChangeHook = func() { close(waiting) }
	type reply struct {
		status int
		out    map[string]any
	}
	done := make(chan reply, 1)
	go func() {
		defer close(done) // a request that dies is status 0 below
		status, out := postJSON(t, accountPlanURL(fx, acct.Sqid), map[string]any{"plan": "personal", "reason": "r"}, token)
		done <- reply{status, out}
	}()
	select {
	case <-waiting: // past anything read before the lock
	case r := <-done:
		t.Fatalf("the change ended before it reached the lock: %d %v", r.status, r.out)
	}
	if _, err := fx.st.SetAccountPlan(acct.ID, "personal", nil, PlanSourceOperator, nil, "first", "other@example.com", planNow); err != nil {
		t.Fatal(err)
	}
	unlock()
	if r := <-done; r.status != http.StatusOK || r.out["notice"] != nil || len(m.sentCopy()) != 0 {
		t.Fatalf("= %d, notice %v, %d sent, want 200 and none: the account was already on the plan", r.status, r.out["notice"], len(m.sentCopy()))
	}
}

// A linked account's raise goes to its platform's owners alone, with no
// link into the account, which they cannot open.
func TestLinkedPlanRaiseEmailsThePlatformsOwners(t *testing.T) {
	fx, studio, shop, _ := noticeWorld(t)
	fx.srv.sendFederated = nil
	m := &fakeHTMLMail{fakeConsoleMail: fakeConsoleMail{ready: true}}
	fx.srv.consoleMail = m
	if err := fx.st.AddMember(shop.ID, "claimer@example.com", RoleOwner, planNow); err != nil {
		t.Fatal(err)
	}
	free, personal := plans.Limits{EmailPerDay: 50}, plans.Limits{EmailPerDay: 1000}
	fx.srv.noticePlanRaise(context.Background(), shop, &free, &personal)
	if got := m.told(); !slices.Equal(got, []string{"owner" + studio.Sqid + "@example.com"}) {
		t.Fatalf("emailed %v, want the platform's owner alone", got)
	}
	for _, body := range []string{m.sent[0], m.html[0]} {
		if strings.Contains(body, "/a/"+shop.Sqid) || !strings.Contains(body, "studio") {
			t.Errorf("want the platform named and no link to the account:\n%s", body)
		}
	}
}

func TestOperatorPlanRaiseCanStayQuiet(t *testing.T) {
	fx, acct, m, token := planNoticeFixture(t, "code-notice-quiet")
	status, out := postJSON(t, accountPlanURL(fx, acct.Sqid)+"?notify=false", map[string]any{"plan": "personal", "reason": "r"}, token)
	if status != http.StatusOK || out["notice"] != nil || len(m.sent) != 0 {
		t.Fatalf("= %d, notice %v, %d sent, want a quiet raise", status, out["notice"], len(m.sent))
	}
}

func TestAFailedNoticeKeepsTheRaise(t *testing.T) {
	fx, acct, m, token := planNoticeFixture(t, "code-notice-fail")
	m.setErr(errors.New("ses is down"))
	status, out := postJSON(t, accountPlanURL(fx, acct.Sqid), map[string]any{"plan": "personal", "reason": "r"}, token)
	notice, _ := out["notice"].(map[string]any)
	if failed, _ := notice["failed"].([]any); status != http.StatusOK || len(failed) != 1 {
		t.Fatalf("= %d %v, want 200 naming who was not told", status, out["notice"])
	}
	if row, _ := fx.st.AccountPlan(acct.ID); row == nil || row.Plan != "personal" {
		t.Fatalf("plan row = %+v", row)
	}
}

func TestOperatorCapRaiseEmailsTheOwners(t *testing.T) {
	fx, fake, _, token := emailArmed(t, "code-notice-cap")
	app, domain := "titogo", "titogo.bab.oncarlos.com"
	provisionEmail(t, fx, fake, token, app, domain, "hello@"+domain)
	fx.srv.sendFederated = nil
	m := &fakeHTMLMail{fakeConsoleMail: fakeConsoleMail{ready: true}}
	fx.srv.consoleMail = m
	ops := emailOperatorToken(t, fx, "code-notice-cap-ops")

	owners, _, err := fx.srv.planNoticeRecipients(context.Background(), &Account{ID: OpsAccountID, Sqid: "bab"})
	if err != nil || len(owners) == 0 {
		t.Fatal(owners, err)
	}
	slices.Sort(owners)
	m.during = func() {
		if g := emailRecord(t, fx, app).Grant; g.DailyCap != 2000 {
			t.Errorf("an email went before the cap was saved: %+v", g)
		}
	}
	raise := func(body map[string]any, query ...string) map[string]any {
		t.Helper()
		status, out := postJSON(t, emailURL(fx, app)+"/pause"+strings.Join(query, ""), body, ops)
		if status != http.StatusOK {
			t.Fatalf("%v = %d %v", body, status, out)
		}
		return out
	}
	if out := raise(map[string]any{"daily_cap": 2000}); out["notice"] == nil {
		t.Fatal("no notice in the reply")
	}
	if got := m.told(); !slices.Equal(got, owners) {
		t.Fatalf("emailed %v, want each of %v once", got, owners)
	}
	if !slices.ContainsFunc(m.subjects, func(s string) bool { return strings.Contains(s, "titogo") && strings.Contains(s, "2,000") }) {
		t.Fatalf("subjects = %v", m.subjects)
	}
	if !strings.Contains(m.html[0], "/a/bab/apps/titogo") {
		t.Error("the HTML does not link to the app")
	}
	n := len(m.sent)
	raise(map[string]any{"daily_cap": 2000})                  // the same
	raise(map[string]any{"daily_cap": 100})                   // lower
	raise(map[string]any{"daily_cap": 3000}, "?notify=false") // quiet
	raise(map[string]any{"paused": false})                    // no cap at all
	if len(m.sent) != n {
		t.Fatalf("%d emails, want still %d", len(m.sent), n)
	}

	// The cap lands and the pause after it fails: the raise is still
	// audited and its owners told.
	m.during = nil
	fake.FailNext["SetKeyActive"] = errors.New("iam is down")
	if status, _ := postJSON(t, emailURL(fx, app)+"/pause", map[string]any{"daily_cap": 4000, "paused": true}, ops); status == http.StatusOK {
		t.Fatal("the pause did not fail")
	}
	if len(m.sent) != n+len(owners) {
		t.Errorf("%d emails after a raise whose pause failed, want %d", len(m.sent), n+len(owners))
	}
	if got := auditDetails(t, fx, OpsAccountID, "email-pause"); len(got) == 0 || got[0] != "daily cap set to 4000 (cli)" {
		t.Errorf("audit = %q, want the raise recorded", got)
	}
}

// An email goes only for the cap the app's mail runs under, and names what
// may send more: the app, or in per-instance mode the one instance.
func TestCapRaiseEmailsOnlyForTheCapInUse(t *testing.T) {
	fx, tok, u := instanceSenderFixture(t)
	fx.srv.cfg.MailOperators = []string{"ops@keymail.dev"}
	op := emailOperatorToken(t, fx, "code-notice-inst-op")
	if status, _, out := rawReq(t, http.MethodPost, u+"/"+isHost+"/email", tok, `{"addresses":["paul@go.tito.io"]}`); status != http.StatusOK {
		t.Fatalf("create = %d %s", status, out)
	}
	fx.srv.sendFederated = nil
	ctx := context.Background()
	cap := 1000
	for _, c := range []struct {
		name        string
		perInstance bool
		host        string
		want        string // who the subject names, "" for no email
	}{
		{"app cap, app sender", false, "", "titogo"},
		{"instance cap, app sender", false, isHost, ""},
		{"app cap, per-instance", true, "", ""},
		{"instance cap, per-instance", true, isHost, isHost},
	} {
		sn, etag, err := mail.GetSender(ctx, fx.rel, "bab", "titogo", mail.SenderAppID)
		if err != nil {
			t.Fatal(err)
		}
		sn.Declared = &mail.Declared{EnvPrefix: mail.DefaultEnvPrefix, From: "noreply@" + isDomain}
		sn.PerInstance = c.perInstance
		if _, err := mail.PutSender(ctx, fx.rel, "bab", "titogo", sn, etag); err != nil {
			t.Fatal(err)
		}
		m := &fakeHTMLMail{fakeConsoleMail: fakeConsoleMail{ready: true}}
		fx.srv.consoleMail = m
		cap += 1000 // always a raise
		body := fmt.Sprintf(`{"host":%q,"daily_cap":%d}`, c.host, cap)
		if status, _, out := rawReq(t, http.MethodPost, strings.TrimSuffix(u, "/instances")+"/email/pause", op, body); status != http.StatusOK {
			t.Fatalf("%s = %d %s", c.name, status, out)
		}
		var want []string
		if c.want != "" {
			want = []string{fmt.Sprintf("%s can now send %d,000 emails a day", c.want, cap/1000)}
		}
		if got := m.subjectsCopy(); !slices.Equal(got, want) {
			t.Errorf("%s: subjects = %q, want %q", c.name, got, want)
		}
	}
}

// The cap is in place, so a request that has run out of time still tells
// the owners.
func TestCapRaiseOutlivesItsRequest(t *testing.T) {
	fx, _, _ := instanceSenderFixture(t)
	fx.srv.sendFederated = nil
	m := &fakeHTMLMail{fakeConsoleMail: fakeConsoleMail{ready: true}}
	fx.srv.consoleMail = m
	fx.srv.cfg.Releases = ctxStore{fx.srv.cfg.Releases}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	n := fx.srv.noticeEmailCap(ctx, &Account{ID: OpsAccountID, Sqid: "bab", Name: "ops"}, "titogo", "", 50, 1000)
	if n == nil || len(n.Emailed) == 0 || len(n.Failed) != 0 {
		t.Fatalf("notice = %+v, want the owners emailed", n)
	}
}

// The reply describes one change throughout: the app sender's entry says
// the cap the change wrote, not one that landed after it.
func TestEmailReplyAgreesOnTheAppCap(t *testing.T) {
	fx, fake, _, token := emailArmed(t, "code-reply-agrees")
	app, domain := "titogo", "titogo.bab.oncarlos.com"
	provisionEmail(t, fx, fake, token, app, domain, "hello@"+domain)
	ctx := context.Background()
	set := func(n int) *mail.Record {
		t.Helper()
		rec, err := mail.ApplyGrant(ctx, fx.rel, "bab", app, []string{domain}, n, "operator", "ops@example.com", planNow)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	mine := set(1000)
	set(2000)
	out, err := fx.srv.emailReply(ctx, &Account{ID: OpsAccountID, Sqid: "bab"}, app, mine)
	if err != nil {
		t.Fatal(err)
	}
	senders := out["senders"].([]map[string]any)
	if out["daily_cap"] != 1000 || len(senders) != 1 || senders[0]["daily_cap"] != 1000 {
		t.Errorf("daily_cap = %v, senders = %v, want 1000 in both", out["daily_cap"], senders)
	}
}

func TestLimitRises(t *testing.T) {
	was := plans.Limits{RunningThings: 5, EmailPerDay: 1000, DiskBytes: 1 << 30, StorageBytes: 10 << 30, AwakeHoursMonth: 0}
	now := plans.Limits{RunningThings: 5, EmailPerDay: 1<<61 - 1, DiskBytes: 1 << 29, StorageBytes: 100 << 30, AwakeHoursMonth: 700}
	got := limitRises(was, now)
	want := []limitRise{
		{limitNoticeCopy["row.storage"], "10 GB", "100 GB"},
		{limitNoticeCopy["row.email"], "1,000", limitNoticeCopy["value.unlimited"]},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("rises = %+v, want %+v", got, want)
	}
}

// Every allowance the email lists tells on its own: a pack that adds only
// media minutes is still a raise.
func TestLimitRisesCoversEachAllowance(t *testing.T) {
	low := plans.Limits{RunningThings: 1, SidecarsPerApp: 1, DiskBytes: 1 << 30, StorageBytes: 1 << 30, EmailPerDay: 1,
		EmailPerHour: 1, PDFRendersMonth: 1, MediaMinutesMonth: 1, BandwidthBytesMonth: 1 << 30, AwakeHoursMonth: 1}
	for key, set := range map[string]func(*plans.Limits, int){
		"row.apps":       func(l *plans.Limits, n int) { l.RunningThings = n },
		"row.workers":    func(l *plans.Limits, n int) { l.SidecarsPerApp = n },
		"row.disk":       func(l *plans.Limits, n int) { l.DiskBytes = int64(n) << 30 },
		"row.storage":    func(l *plans.Limits, n int) { l.StorageBytes = int64(n) << 30 },
		"row.email":      func(l *plans.Limits, n int) { l.EmailPerDay = n },
		"row.email_hour": func(l *plans.Limits, n int) { l.EmailPerHour = n },
		"row.pdf":        func(l *plans.Limits, n int) { l.PDFRendersMonth = n },
		"row.media":      func(l *plans.Limits, n int) { l.MediaMinutesMonth = n },
		"row.bandwidth":  func(l *plans.Limits, n int) { l.BandwidthBytesMonth = int64(n) << 30 },
		"row.awake":      func(l *plans.Limits, n int) { l.AwakeHoursMonth = n },
	} {
		for _, n := range []int{2, 0} { // 0 is no limit
			now := low
			set(&now, n)
			got := limitRises(low, now)
			if len(got) != 1 || got[0].Label != limitNoticeCopy[key] || got[0].Label == "" {
				t.Errorf("%s to %d: rises = %+v, want its row alone", key, n, got)
			}
			if n == 0 && len(got) == 1 && got[0].Now != limitNoticeCopy["value.unlimited"] {
				t.Errorf("%s: now = %q, want no limit", key, got[0].Now)
			}
		}
	}
}

// Names reach the HTML escaped, and a platform's owners get no link into an
// account they cannot open.
func TestLimitNoticeRendering(t *testing.T) {
	fx := newConsoleFixture(t)
	text, html, err := fx.srv.renderLimitNotice(limitNotice{Heading: "<b>x</b>", Intro: "i"}, "foot")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(html, "<b>x</b>") || !strings.Contains(html, "&lt;b&gt;x&lt;/b&gt;") || strings.Contains(html, "href=") {
		t.Errorf("html = %s", html)
	}
	if !strings.HasPrefix(text, "<b>x</b>\n") {
		t.Errorf("text = %q", text)
	}
}
