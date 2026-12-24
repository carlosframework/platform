package console

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/release"
)

// An operator's resume holds: the bounces and complaints that paused the
// app, today's or an earlier day's, no longer count against it. New ones do.
func TestOperatorResumeHoldsUntilNewMailGoesWrong(t *testing.T) {
	for _, c := range []struct {
		name, event string
		old, bad    int
	}{{"bounces", mail.EventBounce, 25, MinBouncesForRate}, {"complaints", mail.EventComplaint, 5, MinComplaintsForRate}} {
		t.Run(c.name, func(t *testing.T) {
			fx, fake, _, token := emailArmed(t, "code-resume-holds")
			app, domain := "titogo", "titogo.bab.oncarlos.com"
			provisionEmail(t, fx, fake, token, app, domain, "hello@"+domain)
			ops := emailOperatorToken(t, fx, "code-resume-holds-ops")
			ctx := context.Background()
			now := time.Now()
			yesterday := now.Add(-24 * time.Hour)
			count := func(ev string, n int, at time.Time) {
				t.Helper()
				for i := 0; i < n; i++ {
					if err := fx.st.RecordMailEvent(ctx, release.OpsAccount, app, mail.SenderAppID, at.UTC().Format("2006-01-02"), ev); err != nil {
						t.Fatal(err)
					}
				}
			}
			pausedBy := func(at time.Time) bool {
				t.Helper()
				paused, _, err := fx.srv.at(now).enforceMailLimits(ctx, release.OpsAccount, app, mail.SenderAppID, at)
				if err != nil {
					t.Fatal(err)
				}
				return paused
			}
			door := func(body map[string]any) {
				t.Helper()
				if status, out := postJSON(t, emailURL(fx, app)+"/pause", body, ops); status != 200 {
					t.Fatalf("%v = %d %v", body, status, out)
				}
			}
			door(map[string]any{"daily_cap": 5000})
			// Enough earlier sends that the new rate is over the limit only
			// when they are left out.
			const sent = 300
			for _, day := range []time.Time{yesterday, now} {
				count(mail.EventSend, sent, day)
				count(c.event, c.old, day)
			}
			if !pausedBy(now) {
				t.Fatal("over the limit and not paused")
			}

			door(map[string]any{"paused": false})
			for _, day := range []time.Time{now, yesterday} {
				count(mail.EventSend, 1, day)
				count(c.event, 1, day)
				if pausedBy(day) {
					t.Fatalf("paused again by what the operator had already seen (%s)", day.Format("2006-01-02"))
				}
			}
			got, err := fx.st.MailCounts(ctx, release.OpsAccount, app, mail.SenderAppID, now.UTC().Format("2006-01-02"))
			if err != nil || got.Sends != sent+1 {
				t.Fatalf("the day's own counts changed: %+v, %v", got, err)
			}

			count(mail.EventSend, MinSendsForRates-1, now)
			count(c.event, c.bad-2, now)
			if pausedBy(now) {
				t.Fatal("paused below the floor of bad mail since the resume")
			}
			count(c.event, 1, now)
			if got, err := fx.st.mailRateCounts(ctx, release.OpsAccount, app, mail.SenderAppID, now.UTC().Format("2006-01-02")); err != nil ||
				got.Sends != MinSendsForRates || got.Bounces+got.Complaints != c.bad {
				t.Fatalf("since the resume = %+v, %v; want %d sent and %d bad", got, err, MinSendsForRates, c.bad)
			}
			if !pausedBy(now) {
				t.Fatal("new mail over the limit did not pause it")
			}
		})
	}
}

// An instance's sender restarts alone: its sibling's counts still stand.
func TestOperatorResumeOfOneInstanceRestartsOnlyIt(t *testing.T) {
	fx, _, u := instanceSenderFixture(t)
	ctx := context.Background()
	fx.srv.cfg.MailOperators = []string{"ops@keymail.dev"}
	op := emailOperatorToken(t, fx, "code-inst-resume-op")
	day := time.Now().UTC().Format("2006-01-02")
	const sibling = "b.go.tito.io"
	for _, h := range []string{isHost, sibling} {
		if _, err := mail.CreateInstanceSender(ctx, fx.rel, "bab", "titogo", h, nil, "t", time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := fx.st.RecordMailEvent(ctx, "bab", "titogo", h, day, mail.EventBounce); err != nil {
			t.Fatal(err)
		}
	}
	pauseURL := u[:len(u)-len("/instances")] + "/email/pause"
	if status, _, out := rawReq(t, "POST", pauseURL, op, `{"paused":false,"host":"`+isHost+`"}`); status != 200 {
		t.Fatalf("resume = %d %s", status, out)
	}
	for h, want := range map[string]int{isHost: 0, sibling: 1} {
		c, err := fx.st.mailRateCounts(ctx, "bab", "titogo", h, day)
		if err != nil || c.Bounces != want {
			t.Errorf("%s: %d bounces still count, %v; want %d", h, c.Bounces, err, want)
		}
	}
}

// The last of the allowance goes while a resume is deciding. A send counted
// before the decision keeps the pause, whatever kind it is, and no key is
// switched on; the event path's own pause then finds nothing to do.
func TestResumeSeesAnAllowanceSpentMeanwhile(t *testing.T) {
	ctx := context.Background()
	tomorrow := planMailNow.Add(24 * time.Hour)
	for _, c := range []struct {
		name, kind string
		spend      int // 100 spends the day, 5 only the hour
	}{
		{"plan, day spent", mail.PauseKindPlan, 100}, {"plan, hour spent", mail.PauseKindPlan, 5},
		{"cap, day spent", mail.PauseKindCap, 100}, {"cap, hour spent", mail.PauseKindCap, 5},
		{"hour, day spent", mail.PauseKindPlanHour, 100}, {"hour, hour spent", mail.PauseKindPlanHour, 5},
	} {
		t.Run(c.name, func(t *testing.T) {
			kind := c.kind
			fx := hourMailFixture(t)
			if _, err := mail.SetSenderPaused(ctx, fx.rel, fx.srv.cfg.MailProvisioner, release.OpsAccount, "blog", mail.SenderAppID, true, kind, planMailNow); err != nil {
				t.Fatal(err)
			}
			sn, _, err := mail.GetSender(ctx, fx.rel, release.OpsAccount, "blog", mail.SenderAppID)
			if err != nil {
				t.Fatal(err)
			}
			keys := &activations{Provisioner: fx.srv.cfg.MailProvisioner}
			fx.srv.cfg.MailProvisioner = keys
			// The lock attempt is after every check made outside it.
			spent := false
			defer mail.SetLockAttemptHook(func(key string) {
				if !spent && key == release.OpsAccount+"/blog" {
					spent = true
					hourSends(t, fx, "shop", c.spend, tomorrow)
				}
			})()
			_, resumed, err := fx.srv.at(tomorrow).resumeStaleCapPause(ctx, release.OpsAccount, "blog", mail.SenderAppID, sn)
			if err != nil {
				t.Fatal(err)
			}
			if !spent {
				t.Fatal("the allowance was never spent")
			}
			if resumed || senderState(t, fx, "blog").Active || keys.on != 0 {
				t.Fatalf("resumed %v, active %v, %d keys switched on, with the day's allowance spent", resumed, senderState(t, fx, "blog").Active, keys.on)
			}
		})
	}
}

// A resume that waits past the hour is decided in the hour it is made in.
func TestResumeIsDecidedInTheHourItIsMade(t *testing.T) {
	fx := hourMailFixture(t)
	ctx := context.Background()
	if _, err := mail.SetSenderPaused(ctx, fx.rel, fx.srv.cfg.MailProvisioner, release.OpsAccount, "blog", mail.SenderAppID, true, mail.PauseKindCap, planMailNow.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	sn, _, err := mail.GetSender(ctx, fx.rel, release.OpsAccount, "blog", mail.SenderAppID)
	if err != nil {
		t.Fatal(err)
	}
	hourSends(t, fx, "shop", 5, planMailNow.Add(time.Hour))
	hour := func(h int) func() time.Time {
		return func() time.Time { return planMailNow.Add(time.Duration(h) * time.Hour) }
	}
	// The hour rolls while the resume waits for the app.
	fx.srv.opNow = hour(0)
	restore := mail.SetLockAttemptHook(func(string) { fx.srv.opNow = hour(1) })
	_, resumed, err := fx.srv.resumeStaleCapPause(ctx, release.OpsAccount, "blog", mail.SenderAppID, sn)
	restore()
	if err != nil || resumed {
		t.Fatalf("resumed %v, %v, with the hour it was made in spent", resumed, err)
	}
	// A pass, and a plan change, that began in the hour before.
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	fx.srv.planGracePass(ctx, planMailNow)
	if err := fx.srv.planGraceAccount(ctx, acct, planMailNow); err != nil {
		t.Fatal(err)
	}
	if senderState(t, fx, "blog").Active {
		t.Fatal("a pass resumed on the hour it started in")
	}
	fx.srv.opNow = hour(2)
	fx.srv.planGracePass(ctx, planMailNow)
	if !senderState(t, fx, "blog").Active {
		t.Fatal("the pass never resumes, so the check above proves nothing")
	}
}

// An account pause measured in one hour or day and written in the next would
// stop mail that has a fresh allowance.
func TestAccountPauseIsNotWrittenAfterItsTime(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		spend int
		wait  time.Duration
		want  bool
	}{{"hour over", 5, time.Hour, false}, {"hour not over", 5, time.Minute, true},
		{"day over", 100, 24 * time.Hour, false}, {"day not over", 100, time.Hour, true}} {
		t.Run(c.name, func(t *testing.T) {
			fx := hourMailFixture(t)
			perInstanceShop(t, fx)
			hourSends(t, fx, "blog", c.spend, planMailNow)
			fx.srv.at(planMailNow)
			restore := mail.SetLockAttemptHook(func(string) { fx.srv.at(planMailNow.Add(c.wait)) })
			_, err := fx.srv.enforceAccountMail(ctx, release.OpsAccount)
			restore()
			if err != nil {
				t.Fatal(err)
			}
			if got := !senderState(t, fx, "blog").Active; got != c.want {
				t.Errorf("sender paused = %v, want %v", got, c.want)
			}
			if got := instancesHold(t, fx) != nil; got != c.want {
				t.Errorf("instances held = %v, want %v", got, c.want)
			}
		})
	}
}

// Whatever weighs an account's email allowance reads the clock itself. A
// time handed in could be from an hour that is over by the time it decides.
func TestMailDecisionsTakeNoTime(t *testing.T) {
	want := map[string]bool{"planMailSpent": true, "enforceAccountMail": true, "resumePlanMail": true,
		"resumePlanInstancesPause": true, "resumeStaleCapPause": true}
	spends := map[string]bool{"planMailSpent": true, "AccountSends": true, "AccountHourSends": true}
	files, _ := filepath.Glob("*mail*.go")
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			decides := want[fn.Name.Name]
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok {
					if sel, ok := c.Fun.(*ast.SelectorExpr); ok && spends[sel.Sel.Name] {
						decides = true
					}
				}
				return true
			})
			if !decides {
				continue
			}
			delete(want, fn.Name.Name)
			ast.Inspect(fn.Type.Params, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "Time" {
					t.Errorf("%s: %s weighs the email allowance and is handed a time; read s.now() where it decides", name, fn.Name.Name)
				}
				return true
			})
		}
	}
	if len(want) != 0 {
		t.Errorf("not found, so not checked: %v", want)
	}
}

// at sets the clock the email limits read, for a test's next call.
func (s *Server) at(now time.Time) *Server {
	s.opNow = func() time.Time { return now }
	return s
}

// Two events judge the same counts. The first pauses the sender, an
// operator resumes it, and the second must not pause it on those counts.
func TestPendingRateDecisionDoesNotUndoAResume(t *testing.T) {
	fx, now := mailFixture(t)
	ctx := context.Background()
	if _, err := mail.ApplyGrant(ctx, fx.rel, release.OpsAccount, "harbourmail", []string{"x.com"}, 5000, "operator", "ops", now); err != nil {
		t.Fatal(err)
	}
	seedCounts(t, fx, now.UTC().Format("2006-01-02"), MailCounts{Sends: MinSendsForRates, Bounces: MinBouncesForRate})
	ran := false
	restore := mail.SetLockAttemptHook(func(string) {
		if !ran {
			ran = true
			if err := fx.st.RestartMailRates(ctx, release.OpsAccount, "harbourmail", mail.SenderAppID); err != nil {
				t.Error(err)
			}
		}
	})
	defer restore()
	paused, reason, err := fx.srv.at(now).enforceMailLimits(ctx, release.OpsAccount, "harbourmail", mail.SenderAppID, now)
	if err != nil || paused || !ran {
		t.Fatalf("paused %v (%s), %v, ran %v; want the resume kept", paused, reason, err, ran)
	}
}

// activations counts the keys a provisioner switches on.
type activations struct {
	mail.Provisioner
	on int
}

func (a *activations) SetKeyActive(ctx context.Context, user, id string, active bool) error {
	if active {
		a.on++
	}
	return a.Provisioner.SetKeyActive(ctx, user, id, active)
}

// The other order: the account's pause lists a sender as still paused, and
// a resume that decided first lifts that before the pause reaches it.
func TestAccountPauseCatchesASenderResumedMeanwhile(t *testing.T) {
	fx := planMailFixture(t)
	ctx := context.Background()
	if _, err := mail.SetSenderPaused(ctx, fx.rel, fx.srv.cfg.MailProvisioner, release.OpsAccount, "blog", mail.SenderAppID, true, mail.PauseKindCap, planMailNow); err != nil {
		t.Fatal(err)
	}
	sends(t, fx, "shop", 100, planMailNow)
	base := fx.srv.cfg.Releases
	h := &holdHookStore{Store: base, op: "Get-after", key: mail.SenderKey(release.OpsAccount, "blog", mail.SenderAppID), skip: 1}
	h.fn = func() {
		if _, err := mail.SetSenderPaused(ctx, base, fx.srv.cfg.MailProvisioner, release.OpsAccount, "blog", mail.SenderAppID, false, "", planMailNow); err != nil {
			t.Error(err)
		}
	}
	fx.srv.cfg.Releases = h
	if _, err := fx.srv.at(planMailNow).enforceAccountMail(ctx, release.OpsAccount); err != nil {
		t.Fatal(err)
	}
	if !h.done {
		t.Fatal("the resume never ran")
	}
	if p := senderState(t, fx, "blog"); p.Active || p.PauseKind != mail.PauseKindPlan {
		t.Fatalf("active %v kind %q, want the account's pause", p.Active, p.PauseKind)
	}
}

// A per-instance app's hold follows the same rule.
func TestInstancesResumeSeesAnAllowanceSpentMeanwhile(t *testing.T) {
	fx := planMailFixture(t)
	perInstanceShop(t, fx)
	ctx := context.Background()
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	if _, err := fx.srv.at(planMailNow).planPausePerInstanceApp(ctx, acct, "shop", mail.PauseKindPlan, "day", planMailNow); err != nil {
		t.Fatal(err)
	}
	tomorrow := planMailNow.Add(24 * time.Hour)
	spent := false
	defer mail.SetLockAttemptHook(func(string) {
		if !spent {
			spent = true
			sends(t, fx, "blog", 100, tomorrow)
		}
	})()
	if err := fx.srv.at(tomorrow).resumePlanInstancesPause(ctx, acct, "shop"); err != nil {
		t.Fatal(err)
	}
	if !spent || instancesHold(t, fx) == nil {
		t.Fatalf("spent %v, hold %+v; want the hold kept", spent, instancesHold(t, fx))
	}
}

// A late event is judged with its own day and lifts nothing now.
func TestLateEventLiftsNoPause(t *testing.T) {
	fx := planMailFixture(t)
	ctx := context.Background()
	if _, err := mail.SetSenderPaused(ctx, fx.rel, fx.srv.cfg.MailProvisioner, release.OpsAccount, "blog", mail.SenderAppID, true, mail.PauseKindCap, planMailNow.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fx.srv.at(planMailNow.Add(2*time.Hour)).enforceMailLimits(ctx, release.OpsAccount, "blog", mail.SenderAppID, planMailNow); err != nil {
		t.Fatal(err)
	}
	if senderState(t, fx, "blog").Active {
		t.Fatal("a late event lifted the pause")
	}
	if _, _, err := fx.srv.at(planMailNow).enforceMailLimits(ctx, release.OpsAccount, "blog", mail.SenderAppID, planMailNow); err != nil {
		t.Fatal(err)
	}
	if !senderState(t, fx, "blog").Active {
		t.Fatal("an event sent now did not lift yesterday's cap pause")
	}
}
