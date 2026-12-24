package console

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/release"
)

// Instance senders decision 16 (a): the plan pause holds a per-instance app
// by one write on its app sender, never by listing its instance senders, so
// an unreadable instance sender cannot escape it; the day roll lifts it.
func TestPlanPausePerInstanceApp(t *testing.T) {
	fx := planMailFixture(t)
	ctx := context.Background()
	// shop: switched to submission, app-level user reaped, per-instance on.
	sn, etag, err := mail.GetSender(ctx, fx.rel, release.OpsAccount, "shop", mail.SenderAppID)
	if err != nil || sn == nil {
		t.Fatalf("sender: %v", err)
	}
	reapedAt := planMailNow.Add(-time.Hour)
	sn.Provisioned = nil
	sn.Submission = &mailwire.Submission{On: true, At: planMailNow.Add(-8 * 24 * time.Hour), AppUserReapedAt: &reapedAt}
	if _, err := mail.PutSender(ctx, fx.rel, release.OpsAccount, "shop", sn, etag); err != nil {
		t.Fatal(err)
	}
	if _, err := mail.SetPerInstance(ctx, fx.rel, release.OpsAccount, "shop", true, "op", planMailNow); err != nil {
		t.Fatal(err)
	}
	// One readable instance sender, and one whose record cannot be decoded.
	good := &mail.Sender{ID: "a.shop.example", Scope: mail.ScopeInstance, Host: "a.shop.example", Source: mail.SourceDomain}
	if _, err := mail.PutSender(ctx, fx.rel, release.OpsAccount, "shop", good, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(ctx, mail.SenderKey(release.OpsAccount, "shop", "b.shop.example"), []byte("{broken"), ""); err != nil {
		t.Fatal(err)
	}
	_, goodEtag, _ := fx.rel.Get(ctx, mail.SenderKey(release.OpsAccount, "shop", "a.shop.example"))

	sends(t, fx, "blog", 100, planMailNow)
	if paused, err := fx.srv.at(planMailNow).enforceAccountMail(ctx, release.OpsAccount); err != nil || !paused {
		t.Fatalf("enforceAccountMail = %v, %v", paused, err)
	}
	app, _, err := mail.GetSender(ctx, fx.rel, release.OpsAccount, "shop", mail.SenderAppID)
	if err != nil {
		t.Fatal(err)
	}
	if app.InstancesPause == nil || app.InstancesPause.Kind != mail.PauseKindPlan {
		t.Fatalf("InstancesPause = %+v, want the plan pause", app.InstancesPause)
	}
	if app.Pause == nil || app.Pause.Kind != mail.PauseKindPerInstance {
		t.Fatalf("the per-instance pause was replaced: %+v", app.Pause)
	}
	if _, now, _ := fx.rel.Get(ctx, mail.SenderKey(release.OpsAccount, "shop", "a.shop.example")); now != goodEtag {
		t.Fatal("the plan pause wrote an instance sender")
	}

	acct, _ := fx.st.AccountBySqid(fx.sqid)
	if err := fx.srv.at(planMailNow.Add(time.Hour)).resumePlanMail(ctx, acct); err != nil {
		t.Logf("resume (same day): %v", err)
	}
	if app, _, _ := mail.GetSender(ctx, fx.rel, release.OpsAccount, "shop", mail.SenderAppID); app.InstancesPause == nil {
		t.Fatal("lifted the same day")
	}
	if err := fx.srv.at(planMailNow.Add(13*time.Hour)).resumePlanMail(ctx, acct); err != nil {
		t.Logf("resume (next day): %v", err)
	}
	if app, _, _ := mail.GetSender(ctx, fx.rel, release.OpsAccount, "shop", mail.SenderAppID); app.InstancesPause != nil {
		t.Fatalf("not lifted on the day roll: %+v", app.InstancesPause)
	}
}

// perInstanceShop puts the fixture's shop app in per-instance mode.
func perInstanceShop(t *testing.T, fx *consoleFixture) {
	t.Helper()
	ctx := context.Background()
	sn, etag, err := mail.GetSender(ctx, fx.rel, release.OpsAccount, "shop", mail.SenderAppID)
	if err != nil || sn == nil {
		t.Fatalf("sender: %v", err)
	}
	reapedAt := planMailNow.Add(-time.Hour)
	sn.Provisioned = nil
	sn.Submission = &mailwire.Submission{On: true, At: planMailNow.Add(-8 * 24 * time.Hour), AppUserReapedAt: &reapedAt}
	if _, err := mail.PutSender(ctx, fx.rel, release.OpsAccount, "shop", sn, etag); err != nil {
		t.Fatal(err)
	}
	if _, err := mail.SetPerInstance(ctx, fx.rel, release.OpsAccount, "shop", true, "op", planMailNow); err != nil {
		t.Fatal(err)
	}
}

func instancesHold(t *testing.T, fx *consoleFixture) *mailwire.Pause {
	t.Helper()
	sn, _, err := mail.GetSender(context.Background(), fx.rel, release.OpsAccount, "shop", mail.SenderAppID)
	if err != nil {
		t.Fatal(err)
	}
	return sn.InstancesPause
}

// A rate hold over every instance survives the day's plan enforcement and
// the next day's resume (Task 4 review P1-2); a day's hold survives an
// hour's enforcement (P1-1).
func TestPlanPausePreservesStrongerHolds(t *testing.T) {
	ctx := context.Background()
	fx := planMailFixture(t)
	perInstanceShop(t, fx)
	rate := &mailwire.Pause{Kind: mail.PauseKindRate, At: planMailNow.Add(-time.Hour)}
	if _, err := mail.SetInstancesPause(ctx, fx.rel, release.OpsAccount, "shop", rate); err != nil {
		t.Fatal(err)
	}
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	if _, err := fx.srv.at(planMailNow).planPausePerInstanceApp(ctx, acct, "shop", mail.PauseKindPlan, "test", planMailNow); err != nil {
		t.Fatal(err)
	}
	if h := instancesHold(t, fx); h == nil || h.Kind != mail.PauseKindRate {
		t.Fatalf("the rate hold was replaced: %+v", h)
	}
	if err := fx.srv.at(planMailNow.Add(24*time.Hour)).resumePlanInstancesPause(ctx, acct, "shop"); err != nil {
		t.Fatal(err)
	}
	if h := instancesHold(t, fx); h == nil || h.Kind != mail.PauseKindRate {
		t.Fatalf("the rate hold lifted on the day roll: %+v", h)
	}

	fx2 := planMailFixture(t)
	perInstanceShop(t, fx2)
	acct2, _ := fx2.st.AccountBySqid(fx2.sqid)
	if _, err := fx2.srv.at(planMailNow).planPausePerInstanceApp(ctx, acct2, "shop", mail.PauseKindPlan, "day", planMailNow); err != nil {
		t.Fatal(err)
	}
	if _, err := fx2.srv.at(planMailNow.Add(time.Minute)).planPausePerInstanceApp(ctx, acct2, "shop", mail.PauseKindPlanHour, "hour", planMailNow.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if h := instancesHold(t, fx2); h == nil || h.Kind != mail.PauseKindPlan {
		t.Fatalf("an hour's enforcement replaced the day's hold: %+v", h)
	}
	// And an hour's hold is upgraded to the day's.
	fx3 := planMailFixture(t)
	perInstanceShop(t, fx3)
	acct3, _ := fx3.st.AccountBySqid(fx3.sqid)
	for _, k := range []string{mail.PauseKindPlanHour, mail.PauseKindPlan} {
		if _, err := fx3.srv.at(planMailNow).planPausePerInstanceApp(ctx, acct3, "shop", k, k, planMailNow); err != nil {
			t.Fatal(err)
		}
	}
	if h := instancesHold(t, fx3); h == nil || h.Kind != mail.PauseKindPlan {
		t.Fatalf("hour not upgraded to day: %+v", h)
	}
}

// holdHookStore runs fn once, the first time op hits key, before passing the
// call through. It stands in for a concurrent writer at an exact point.
type holdHookStore struct {
	release.Store
	op, key string
	skip    int // matching calls to let through first
	fn      func()
	done    bool
}

func (h *holdHookStore) fire(op, key string) {
	if h.done || op != h.op || key != h.key {
		return
	}
	if h.skip > 0 {
		h.skip--
		return
	}
	h.done = true
	h.fn()
}

func (h *holdHookStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	b, e, err := h.Store.Get(ctx, key)
	h.fire("Get-after", key)
	return b, e, err
}

func (h *holdHookStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	h.fire("Put-before", key)
	return h.Store.Put(ctx, key, body, ifMatch)
}

// Task 4 review R2 P2: the races, through the production console helpers.
// (a) A newer hold written right after resume's first read survives.
// (b) A day's hold written right after an hour's enforcement first reads
// survives. (c) A replacement that makes the clear's own CAS conflict is
// re-checked on the retry and survives.
func TestPerInstanceHoldRacesThroughConsoleHelpers(t *testing.T) {
	ctx := context.Background()
	appKey := mail.SenderKey(release.OpsAccount, "shop", mail.SenderAppID)
	stale := &mailwire.Pause{Kind: mail.PauseKindPlan, At: planMailNow.Add(-24 * time.Hour)}
	today := &mailwire.Pause{Kind: mail.PauseKindPlan, At: planMailNow}
	cases := []struct {
		name  string
		start *mailwire.Pause
		hook  func(base release.Store) *holdHookStore
		run   func(fx *consoleFixture, acct *Account) error
		want  *mailwire.Pause
	}{
		{"newer hold after resume's read", stale, func(base release.Store) *holdHookStore {
			return &holdHookStore{Store: base, op: "Get-after", key: appKey}
		}, func(fx *consoleFixture, acct *Account) error {
			return fx.srv.at(planMailNow).resumePlanInstancesPause(ctx, acct, "shop")
		}, today},
		{"day's hold after the hour's read", nil, func(base release.Store) *holdHookStore {
			return &holdHookStore{Store: base, op: "Get-after", key: appKey}
		}, func(fx *consoleFixture, acct *Account) error {
			_, err := fx.srv.at(planMailNow).planPausePerInstanceApp(ctx, acct, "shop", mail.PauseKindPlanHour, "hour", planMailNow)
			return err
		}, today},
		{"replacement makes the clear's CAS conflict", stale, func(base release.Store) *holdHookStore {
			return &holdHookStore{Store: base, op: "Put-before", key: appKey}
		}, func(fx *consoleFixture, acct *Account) error {
			return fx.srv.at(planMailNow).resumePlanInstancesPause(ctx, acct, "shop")
		}, today},
	}
	for _, c := range cases {
		fx := planMailFixture(t)
		perInstanceShop(t, fx)
		if c.start != nil {
			if _, err := mail.SetInstancesPause(ctx, fx.rel, release.OpsAccount, "shop", c.start); err != nil {
				t.Fatal(err)
			}
		}
		base := fx.srv.cfg.Releases
		h := c.hook(base)
		// The concurrent writer writes the record directly (another console
		// handler's CAS, below the process lock this helper may hold).
		h.fn = func() {
			raw, etag, err := base.Get(ctx, appKey)
			if err != nil {
				t.Errorf("%s: concurrent writer: %v", c.name, err)
				return
			}
			var rec map[string]any
			if err := json.Unmarshal(raw, &rec); err != nil {
				t.Errorf("%s: %v", c.name, err)
				return
			}
			rec["instances_pause"] = today
			body, _ := json.Marshal(rec)
			if _, err := base.Put(ctx, appKey, body, etag); err != nil {
				t.Errorf("%s: concurrent writer: %v", c.name, err)
			}
		}
		fx.srv.cfg.Releases = h
		acct, _ := fx.st.AccountBySqid(fx.sqid)
		if err := c.run(fx, acct); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		fx.srv.cfg.Releases = base
		if !h.done {
			t.Fatalf("%s: the concurrent write never ran", c.name)
		}
		got := instancesHold(t, fx)
		if got == nil || got.Kind != c.want.Kind || !got.At.Equal(c.want.At) {
			t.Fatalf("%s: hold = %+v, want %+v", c.name, got, c.want)
		}
	}
}
