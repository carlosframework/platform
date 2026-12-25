package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/pushsubmit"
	"github.com/carlosframework/platform/internal/release"
)

func opsAcct(t *testing.T, fx *consoleFixture) *Account {
	t.Helper()
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatal(err)
	}
	return acct
}

// convergeAt converges and wants the parts named to have failed, the others
// done, and the action to say so.
func convergeAt(t *testing.T, fx *consoleFixture, acct *Account, id int64, now time.Time, failed ...string) {
	t.Helper()
	err := fx.srv.at(now).convergeActions(context.Background(), acct, now)
	if (err != nil) != (len(failed) > 0) {
		t.Fatalf("converge: %v, want %v to fail", err, failed)
	}
	want := map[string]string{partApps: partDone, partEmail: partDone, partPush: partDone, partStorage: partDone}
	for _, f := range failed {
		want[f] = partFailed
	}
	a, err := fx.st.OperatorActionByID(context.Background(), id)
	if err != nil || !maps.Equal(a.Parts, want) {
		t.Fatalf("parts %v, %v; want %v", a.Parts, err, want)
	}
}

func appSender(t *testing.T, fx *consoleFixture, app string) *mail.Sender {
	t.Helper()
	sn, _, err := mail.GetSender(context.Background(), fx.rel, release.OpsAccount, app, mail.SenderAppID)
	if err != nil || sn == nil {
		t.Fatalf("sender %s: %v", app, err)
	}
	return sn
}

// TestSuspendHoldsEmail: a suspension holds every sender, the plan's and the
// cap's passes and a day roll leave it, and restoring puts back exactly the
// pause that was there.
func TestSuspendHoldsEmail(t *testing.T) {
	ctx := context.Background()
	for name, prior := range map[string]*mailwire.Pause{
		"sending":        nil,
		"daily cap":      {Kind: mail.PauseKindCap, At: planMailNow.Add(-time.Hour).UTC()},
		"bounce rate":    {Kind: mail.PauseKindRate, At: planMailNow.Add(-48 * time.Hour).UTC()},
		"by hand":        {At: planMailNow.Add(-72 * time.Hour).UTC()},
		"over instances": {Kind: mail.PauseKindPlan, At: planMailNow.Add(-time.Hour).UTC()},
	} {
		t.Run(name, func(t *testing.T) {
			fx := planMailFixture(t)
			acct := opsAcct(t, fx)
			each := name == "over instances"
			p := fx.srv.cfg.MailProvisioner.(*mail.MemProvisioner)
			if each {
				perInstanceShop(t, fx)
				if _, err := mail.SetInstancesPause(ctx, fx.rel, release.OpsAccount, "shop", prior); err != nil {
					t.Fatal(err)
				}
			} else if prior != nil {
				if _, err := mail.SetSenderPaused(ctx, fx.rel, p, release.OpsAccount, "shop", mail.SenderAppID, true, prior.Kind, prior.At); err != nil {
					t.Fatal(err)
				}
			}
			pause := func() *mailwire.Pause {
				if each {
					return appSender(t, fx, "shop").InstancesPause
				}
				return mail.EffectivePause(appSender(t, fx, "shop"))
			}
			id := holdAccount(t, fx, acct)
			convergeAt(t, fx, acct, id, planMailNow)
			held := func(when string) {
				t.Helper()
				if pz := pause(); pz == nil || pz.Kind != mailwire.PauseKindSuspended {
					t.Fatalf("%s: shop's pause = %+v, want the suspension's", when, pz)
				}
				if pz := mail.EffectivePause(appSender(t, fx, "blog")); pz == nil || pz.Kind != mailwire.PauseKindSuspended {
					t.Fatalf("%s: blog's pause = %+v, want the suspension's", when, pz)
				}
			}
			held("suspended")
			sends(t, fx, "blog", 100, planMailNow)
			for _, at := range []time.Time{planMailNow, planMailNow.Add(2 * time.Hour), planMailNow.Add(26 * time.Hour)} {
				srv := fx.srv.at(at)
				if _, err := srv.enforceAccountMail(ctx, acct.Sqid); err != nil {
					t.Fatal(err)
				}
				if err := srv.resumePlanMail(ctx, acct); err != nil {
					t.Fatal(err)
				}
				held(at.String())
			}
			convergeAt(t, fx, acct, id, planMailNow.Add(27*time.Hour)) // again: the pause saved is still the first
			undo(t, fx, id)
			convergeAt(t, fx, acct, id, planMailNow.Add(28*time.Hour))
			if got := pause(); !reflect.DeepEqual(got, prior) {
				t.Errorf("restored to %+v, want %+v", got, prior)
			}
			if !each && senderState(t, fx, "shop").Active != (prior == nil) {
				t.Errorf("the key's state does not match the pause %+v", prior)
			}
			if got := mail.EffectivePause(appSender(t, fx, "blog")); got != nil {
				t.Errorf("blog restored to %+v, want sending", got)
			}
			if h, err := fx.st.holdsOf(ctx, acct.Sqid); err != nil || len(h) != 0 {
				t.Errorf("holds left: %+v, %v", h, err)
			}
		})
	}
}

// addShopKey gives shop's email user a key that can sign.
func addShopKey(t *testing.T, fx *consoleFixture) {
	t.Helper()
	at := senderState(t, fx, "shop")
	fx.srv.cfg.MailProvisioner.(*mail.MemProvisioner).Users[at.IAMUser] = &mail.MemUser{Keys: map[string]mail.MemKey{at.KeyID: {Active: true}}}
}

// keysActive is whether every key of shop's email user can sign.
func keysActive(t *testing.T, fx *consoleFixture) bool {
	t.Helper()
	keys := fx.srv.cfg.MailProvisioner.(*mail.MemProvisioner).Users[senderState(t, fx, "shop").IAMUser].Keys
	if len(keys) == 0 {
		t.Fatal("shop's email user has no keys")
	}
	for _, k := range keys {
		if !k.Active {
			return false
		}
	}
	return true
}

// TestSuspendWithNoMailProvisioner: a console that can't switch an email
// key off says the email part failed, and finishes it once it can.
func TestSuspendWithNoMailProvisioner(t *testing.T) {
	fx := planMailFixture(t)
	addShopKey(t, fx)
	acct, p := opsAcct(t, fx), fx.srv.cfg.MailProvisioner
	fx.srv.cfg.MailProvisioner = nil
	id := holdAccount(t, fx, acct)
	convergeAt(t, fx, acct, id, planMailNow, partEmail)
	fx.srv.cfg.MailProvisioner = p
	convergeAt(t, fx, acct, id, planMailNow)
	if keysActive(t, fx) {
		t.Fatal("shop's key still works")
	}
	fx.srv.cfg.MailProvisioner = nil
	undo(t, fx, id)
	convergeAt(t, fx, acct, id, planMailNow, partEmail)
	fx.srv.cfg.MailProvisioner = p
	convergeAt(t, fx, acct, id, planMailNow)
	if !keysActive(t, fx) {
		t.Error("shop's key does not work after the restore")
	}
}

// TestRestoreAfterAStoppedHold: a console that stopped after it switched
// the keys off, and before it recorded the pause, has them back on after a
// restore.
func TestRestoreAfterAStoppedHold(t *testing.T) {
	ctx := context.Background()
	fx := planMailFixture(t)
	addShopKey(t, fx)
	acct := opsAcct(t, fx)
	id := holdAccount(t, fx, acct)
	if err := fx.srv.savePause(ctx, operatorHold{Account: acct.Sqid, App: "shop", Kind: holdSender, Ref: mail.SenderAppID}, nil); err != nil {
		t.Fatal(err)
	}
	at := senderState(t, fx, "shop")
	if err := fx.srv.cfg.MailProvisioner.SetKeyActive(ctx, at.IAMUser, at.KeyID, false); err != nil {
		t.Fatal(err)
	}
	undo(t, fx, id)
	convergeAt(t, fx, acct, id, planMailNow)
	if !keysActive(t, fx) {
		t.Error("shop's key is off, and its record says it is sending")
	}
}

// submittedShop has shop send by submission alone, which is what an app must
// do before it can send per instance.
func submittedShop(t *testing.T, fx *consoleFixture) {
	t.Helper()
	perInstanceShop(t, fx)
	if _, err := mail.SetPerInstance(context.Background(), fx.rel, release.OpsAccount, "shop", false, "op", planMailNow); err != nil {
		t.Fatal(err)
	}
}

// TestRestoreAfterThePurge: an app purged before its email was given back
// has nothing to give back, and the restore finishes.
func TestRestoreAfterThePurge(t *testing.T) {
	ctx := context.Background()
	fx := planMailFixture(t)
	acct := opsAcct(t, fx)
	id := holdAccount(t, fx, acct)
	convergeAt(t, fx, acct, id, planMailNow)
	undo(t, fx, id)
	keys, err := fx.rel.List(ctx, "apps/"+release.OpsAccount+"/shop/")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if err := fx.rel.Delete(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	if sn, _, err := mail.GetSender(ctx, fx.rel, release.OpsAccount, "shop", mail.SenderAppID); sn != nil || err != nil {
		t.Fatalf("shop still has a sender: %+v, %v", sn, err)
	}
	convergeAt(t, fx, acct, id, planMailNow)
	if h, err := fx.st.holdsOf(ctx, acct.Sqid); err != nil || len(h) != 0 {
		t.Errorf("holds left: %+v, %v", h, err)
	}
}

// TestRestoreWhileTheModeChanges: an app that starts to send per instance at
// any moment of a restore is not left held by one that says it finished.
func TestRestoreWhileTheModeChanges(t *testing.T) {
	ctx := context.Background()
	for at := 1; at <= 5; at++ {
		t.Run(fmt.Sprint("read ", at), func(t *testing.T) {
			fx := planMailFixture(t)
			submittedShop(t, fx)
			acct := opsAcct(t, fx)
			id := holdAccount(t, fx, acct)
			convergeAt(t, fx, acct, id, planMailNow)
			undo(t, fx, id)
			key, n := mail.SenderKey(release.OpsAccount, "shop", mail.SenderAppID), 0
			fx.srv.cfg.Releases = &hookStore{Store: fx.rel, onGet: func(k string) {
				if k != key {
					return
				}
				// As mail.SetPerInstance writes it, by hand: the restore may
				// hold the lock it takes.
				if n++; n != at {
					return
				}
				sn, etag, err := mail.GetSender(ctx, fx.rel, release.OpsAccount, "shop", mail.SenderAppID)
				if err != nil {
					t.Error(err)
					return
				}
				sn.PerInstance, sn.InstancesPause = true, sn.Pause
				sn.Pause = &mailwire.Pause{Kind: mail.PauseKindPerInstance, At: planMailNow}
				if _, err := mail.PutSender(ctx, fx.rel, release.OpsAccount, "shop", sn, etag); err != nil {
					t.Error(err)
				}
			}}
			for range 3 {
				if fx.srv.convergeActions(ctx, acct, planMailNow) == nil {
					break
				}
			}
			sn := appSender(t, fx, "shop")
			if suspendedPause(sn.Pause) || suspendedPause(sn.InstancesPause) {
				t.Errorf("restored after %d reads, and still held: %+v, %+v", n, sn.Pause, sn.InstancesPause)
			}
		})
	}
}

// TestRestoreDropsTheAppsOwnCap: the app sender's daily cap is not put on
// its instances, where nothing would lift it.
func TestRestoreDropsTheAppsOwnCap(t *testing.T) {
	ctx := context.Background()
	fx := planMailFixture(t)
	submittedShop(t, fx)
	acct := opsAcct(t, fx)
	if _, err := mail.SetSenderPaused(ctx, fx.rel, fx.srv.cfg.MailProvisioner, release.OpsAccount, "shop", mail.SenderAppID, true, mail.PauseKindCap, planMailNow); err != nil {
		t.Fatal(err)
	}
	id := holdAccount(t, fx, acct)
	convergeAt(t, fx, acct, id, planMailNow)
	if _, err := mail.SetPerInstance(ctx, fx.rel, release.OpsAccount, "shop", true, "op", planMailNow); err != nil {
		t.Fatal(err)
	}
	if !suspendedPause(instancesHold(t, fx)) {
		t.Fatalf("the instances are not held: %+v", instancesHold(t, fx))
	}
	undo(t, fx, id)
	convergeAt(t, fx, acct, id, planMailNow)
	if pz := instancesHold(t, fx); pz != nil {
		t.Errorf("restored to %+v, want sending", pz)
	}
}

// TestTakedownHoldsOneApp: a takedown holds its own app's email and push
// and leaves a sibling's.
func TestTakedownHoldsOneApp(t *testing.T) {
	fx := planMailFixture(t)
	acct := opsAcct(t, fx)
	id := holdApp(t, fx, acct, "shop")
	convergeAt(t, fx, acct, id, planMailNow)
	if pz := mail.EffectivePause(appSender(t, fx, "shop")); pz == nil || pz.Kind != mailwire.PauseKindSuspended {
		t.Errorf("shop = %+v", pz)
	}
	if pz := mail.EffectivePause(appSender(t, fx, "blog")); pz != nil {
		t.Errorf("blog = %+v, want sending", pz)
	}
	if p, _ := fx.srv.pushPause(context.Background(), acct.Sqid, "blog"); p != nil {
		t.Errorf("blog's push = %+v, want untouched", p)
	}
}

// TestSuspendReportsAnUnreadableSender: one that can't be read is a failed
// part, and holds the others back from nothing.
func TestSuspendReportsAnUnreadableSender(t *testing.T) {
	fx := planMailFixture(t)
	acct := opsAcct(t, fx)
	if _, err := fx.rel.Put(context.Background(), mail.SenderKey(release.OpsAccount, "shop", "news"), []byte("{broken"), ""); err != nil {
		t.Fatal(err)
	}
	id := holdAccount(t, fx, acct)
	convergeAt(t, fx, acct, id, planMailNow, partEmail)
	for _, app := range []string{"shop", "blog"} {
		if pz := mail.EffectivePause(appSender(t, fx, app)); pz == nil || pz.Kind != mailwire.PauseKindSuspended {
			t.Errorf("%s = %+v, want held", app, pz)
		}
	}
}

func TestSuspendHoldsPush(t *testing.T) {
	ctx := context.Background()
	for name, prior := range map[string]*pushsubmit.Pause{
		"never paused": nil,
		"by hand":      {Paused: true, By: "ops@example.com", At: "2026-12-01T00:00:00Z"},
		"resumed":      {Paused: false, By: "ops@example.com", At: "2026-12-01T00:00:00Z"},
	} {
		t.Run(name, func(t *testing.T) {
			fx, acct := opHeldFixture(t)
			if prior != nil {
				if err := fx.srv.swapPushPause(ctx, acct.Sqid, "shop", func([]byte) (*pushsubmit.Pause, error) { return prior, nil }); err != nil {
					t.Fatal(err)
				}
			}
			id := holdApp(t, fx, acct, "shop")
			convergeAt(t, fx, acct, id, planNow)
			convergeAt(t, fx, acct, id, planNow.Add(time.Hour))
			if p, err := fx.srv.pushPause(ctx, acct.Sqid, "shop"); err != nil || p == nil || !p.Paused || p.By != pushHeldBy {
				t.Fatalf("held push = %+v, %v", p, err)
			}
			undo(t, fx, id)
			convergeAt(t, fx, acct, id, planNow.Add(2*time.Hour))
			got, err := fx.srv.pushPause(ctx, acct.Sqid, "shop")
			if err != nil {
				t.Fatal(err)
			}
			if prior == nil {
				if got.Paused || got.By != "" {
					t.Errorf("restored to %+v, want not paused", got)
				}
			} else if *got != *prior {
				t.Errorf("restored to %+v, want %+v", got, prior)
			}
		})
	}
}

// pushRaceStore writes the push pause another request made, once, just before
// this one's own write of it.
type pushRaceStore struct {
	release.Store
	key  string
	race func()
}

func (r *pushRaceStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if race := r.race; key == r.key && race != nil {
		r.race = nil
		race()
	}
	return r.Store.Put(ctx, key, body, ifMatch)
}

// TestPushHoldRaces: somebody else's pause or resume, written while a hold
// or a restore is working, is what the restore leaves.
func TestPushHoldRaces(t *testing.T) {
	ctx := context.Background()
	hand := pushsubmit.Pause{Paused: true, By: "ops@example.com", At: "2026-12-01T00:00:00Z"}
	for _, restoring := range []bool{false, true} {
		fx, acct := opHeldFixture(t)
		plain := fx.srv.cfg.Releases
		raced := &pushRaceStore{Store: plain, key: pushsubmit.PauseKey(acct.Sqid, "shop"), race: func() {
			body, _ := json.Marshal(hand)
			_, etag, _ := plain.Get(ctx, pushsubmit.PauseKey(acct.Sqid, "shop"))
			if _, err := plain.Put(ctx, pushsubmit.PauseKey(acct.Sqid, "shop"), body, etag); err != nil {
				t.Error(err)
			}
		}}
		id := holdApp(t, fx, acct, "shop")
		if !restoring {
			fx.srv.cfg.Releases = raced
		}
		convergeAt(t, fx, acct, id, planNow)
		if p, err := fx.srv.pushPause(ctx, acct.Sqid, "shop"); err != nil || p == nil || p.By != pushHeldBy {
			t.Fatalf("restoring %v: held push = %+v, %v", restoring, p, err)
		}
		fx.srv.cfg.Releases = raced
		undo(t, fx, id)
		convergeAt(t, fx, acct, id, planNow)
		if raced.race != nil {
			t.Fatalf("restoring %v: nothing raced", restoring)
		}
		if p, err := fx.srv.pushPause(ctx, acct.Sqid, "shop"); err != nil || p == nil || *p != hand {
			t.Errorf("restoring %v: left %+v, %v; want %+v", restoring, p, err, hand)
		}
	}
}

// TestHeldResumeRace: a resume that was let through just before the hold
// went in does not undo it.
func TestHeldResumeRace(t *testing.T) {
	ctx := context.Background()
	w := newPushWorld(t, "code-held-race")
	acct := opsAcct(t, w.fx)
	plain := w.fx.srv.cfg.Releases
	var id int64
	w.fx.srv.cfg.Releases = &pushRaceStore{Store: plain, key: pushsubmit.PauseKey(acct.Sqid, "titogo"), race: func() {
		id = holdApp(t, w.fx, acct, "titogo")
		body, _ := json.Marshal(pushsubmit.Pause{Paused: true, By: pushHeldBy})
		if _, err := plain.Put(ctx, pushsubmit.PauseKey(acct.Sqid, "titogo"), body, ""); err != nil {
			t.Error(err)
		}
	}}
	st, out := w.pause(t, w.paul, false)
	if want := strings.ReplaceAll(operatorCopy["err.held"], "{id}", fmt.Sprint(id)); st != http.StatusConflict || linkJSONErr(out) != want {
		t.Errorf("resume = %d %s, want 409 naming action %d", st, out, id)
	}
	if p, err := w.fx.srv.pushPause(ctx, acct.Sqid, "titogo"); err != nil || p == nil || p.By != pushHeldBy {
		t.Errorf("left %+v, %v; want it held", p, err)
	}
}

// TestHeldResumeIsRefused: while an action holds them, an operator's resume
// of email, of one instance's email, and of push says which action to
// restore. A pause is not refused.
func TestHeldResumeIsRefused(t *testing.T) {
	w := newPushWorld(t, "code-held-resume")
	fx := w.fx
	fx.srv.cfg.MailOperators = []string{"ops@keymail.dev"}
	fx.srv.cfg.MailProvisioner = mail.NewMemProvisioner("1")
	fx.srv.cfg.MailDeployment = mail.Deployment{Region: "eu-west-1", PlatformSuffix: "oncarlos.com"}
	pub, _, _ := sealedFor(t, "irrelevant")
	fx.srv.cfg.SecretsPub = pub
	ops := emailOperatorToken(t, fx, "code-held-resume-ops")
	id := holdApp(t, fx, opsAcct(t, fx), "titogo")
	for _, c := range []struct{ path, bearer, body string }{
		{"/email/pause", ops, `{"paused":false}`},
		{"/email/pause", ops, `{"paused":false,"daily_cap":500}`},
		{"/email/pause", ops, `{"paused":false,"host":"` + pushHost + `"}`},
		{"/push/pause", w.paul, `{"paused":false}`},
	} {
		st, _, out := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/bab/titogo"+c.path, c.bearer, c.body)
		var m struct{ Error, Code string }
		_ = json.Unmarshal([]byte(out), &m)
		if want := strings.ReplaceAll(operatorCopy["err.held"], "{id}", fmt.Sprint(id)); st != http.StatusConflict || m.Code != "suspended" || m.Error != want {
			t.Errorf("%s %s = %d %s, want 409 naming action %d", c.path, c.body, st, out, id)
		}
	}
	if st, out := w.pause(t, w.paul, true); st != http.StatusOK {
		t.Errorf("push pause = %d %s", st, out)
	}
	undo(t, fx, id)
	if st, out := w.pause(t, w.paul, false); st != http.StatusOK {
		t.Errorf("push resume after the restore = %d %s", st, out)
	}
}

func deniesAll(policy string) bool { return strings.Contains(policy, `"Action":["s3:*"]`) }

// TestSuspendHoldsStorage: everything is denied while the account is
// suspended, whatever the plan pass does meanwhile, and restoring returns
// to what the plan says now.
func TestSuspendHoldsStorage(t *testing.T) {
	ctx := context.Background()
	fx, fake, acct := deniedStoreFixture(t, "code-suspend-store")
	user := titogoStore(t, fx).Provisioned.IAMUser
	keys := len(fake.Users[user].Keys)
	over := storageRow(acct, 3_000_000_000, 1_000_000_000, planNow)
	under := storageRow(acct, 1, 1_000_000_000, planNow)
	plan := func(st capState) {
		t.Helper()
		if err := fx.srv.convergeStorageDeny(ctx, acct, st, true, planNow); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name          string
		before, while capState
		writes        bool
	}{{"still over", over, over, true}, {"back under meanwhile", over, under, false}, {"over meanwhile", under, over, true}, {"never over", under, under, false}} {
		plan(c.before)
		id := holdAccount(t, fx, acct)
		convergeAt(t, fx, acct, id, planNow)
		if !deniesAll(fake.PolicyFor(user)) || titogoStore(t, fx).Suspended == nil {
			t.Fatalf("%s: suspended, and the policy is\n%s", c.name, fake.PolicyFor(user))
		}
		plan(c.while)
		if !deniesAll(fake.PolicyFor(user)) {
			t.Fatalf("%s: the plan pass loosened a suspended store", c.name)
		}
		undo(t, fx, id)
		convergeAt(t, fx, acct, id, planNow)
		if deniesAll(fake.PolicyFor(user)) || hasWriteDeny(t, fake.PolicyFor(user)) != c.writes {
			t.Errorf("%s: restored, writes denied wanted %v:\n%s", c.name, c.writes, fake.PolicyFor(user))
		}
	}
	if got := len(fake.Users[user].Keys); got != keys {
		t.Errorf("%d keys, want the %d there were", got, keys)
	}
}

// TestSuspendRetriesAPart: a part that failed is tried again by the pass,
// and an undone action keeps its place there until it is taken back.
func TestSuspendRetriesAPart(t *testing.T) {
	ctx := context.Background()
	fx, fake, acct := deniedStoreFixture(t, "code-suspend-retry")
	user := titogoStore(t, fx).Provisioned.IAMUser
	due := func(now time.Time, want bool) {
		t.Helper()
		ids, err := fx.st.ActionAccounts(ctx, now)
		if err != nil || (len(ids) == 1) != want {
			t.Fatalf("due %v, %v; want %v", ids, err, want)
		}
	}
	fake.FailNext = map[string]error{"EnsureUser": errors.New("iam is down")}
	id := holdAccount(t, fx, acct)
	convergeAt(t, fx, acct, id, planNow, partStorage)
	due(planNow, true)
	fx.srv.operatorActionsPass(ctx, planNow.Add(time.Minute))
	if !deniesAll(fake.PolicyFor(user)) {
		t.Fatal("the pass did not finish the storage part")
	}
	due(planNow.Add(2*time.Minute), false)
	due(planNow.Add(time.Minute+actionRecheck), true)

	undo(t, fx, id)
	fake.FailNext = map[string]error{"EnsureUser": errors.New("iam is down")}
	convergeAt(t, fx, acct, id, planNow.Add(time.Hour), partStorage)
	due(planNow.Add(time.Hour), true)
	fx.srv.operatorActionsPass(ctx, planNow.Add(2*time.Hour))
	if deniesAll(fake.PolicyFor(user)) || titogoStore(t, fx).Suspended != nil {
		t.Fatal("the pass did not take back the storage part")
	}
	due(planNow.Add(999*time.Hour), false)
}

// TestSuspendAndRestoreStorageBothFail: a suspension and then its restore
// that both failed to write the policy are not taken for a store that was
// never held.
func TestSuspendAndRestoreStorageBothFail(t *testing.T) {
	fx, fake, acct := deniedStoreFixture(t, "code-suspend-both")
	id := holdAccount(t, fx, acct)
	fake.FailNext = map[string]error{"EnsureUser": errors.New("iam is down")}
	convergeAt(t, fx, acct, id, planNow, partStorage)
	undo(t, fx, id)
	fake.FailNext = map[string]error{"EnsureUser": errors.New("iam is down")}
	convergeAt(t, fx, acct, id, planNow, partStorage)
	if !titogoStore(t, fx).SuspendPending {
		t.Fatal("the record says the policy is written")
	}
	fx.srv.operatorActionsPass(context.Background(), planNow.Add(time.Minute))
	if rec := titogoStore(t, fx); rec.SuspendPending || rec.Suspended != nil {
		t.Errorf("after the pass: pending %v, suspended %v", rec.SuspendPending, rec.Suspended)
	}
}

// TestSuspendWithNoStoreProvisioner: a console that can't change a store's
// policy says so, and finishes once it can.
func TestSuspendWithNoStoreProvisioner(t *testing.T) {
	fx, fake, acct := deniedStoreFixture(t, "code-suspend-noprov")
	user, p := titogoStore(t, fx).Provisioned.IAMUser, fx.srv.cfg.StoreProvisioner
	fx.srv.cfg.StoreProvisioner = nil
	id := holdAccount(t, fx, acct)
	convergeAt(t, fx, acct, id, planNow, partStorage)
	fx.srv.cfg.StoreProvisioner = p
	convergeAt(t, fx, acct, id, planNow)
	fx.srv.cfg.StoreProvisioner = nil
	convergeAt(t, fx, acct, id, planNow) // held already
	undo(t, fx, id)
	convergeAt(t, fx, acct, id, planNow, partStorage)
	fx.srv.cfg.StoreProvisioner = p
	fx.srv.operatorActionsPass(context.Background(), planNow.Add(time.Minute))
	if deniesAll(fake.PolicyFor(user)) || titogoStore(t, fx).Suspended != nil {
		t.Error("the store is still held")
	}
}

// trashApp moves an app of the ops account to the trash at at.
func trashApp(t *testing.T, fx *consoleFixture, app string, at time.Time) {
	t.Helper()
	if err := release.TrashApp(context.Background(), fx.rel, fx.sqid, app, "test", at); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.TrashAppRow(OpsAccountID, app, at); err != nil {
		t.Fatal(err)
	}
}

// TestSuspendHoldsTrashedApps: an app in the trash keeps its storage keys and
// its senders, so a suspension holds those too.
func TestSuspendHoldsTrashedApps(t *testing.T) {
	t.Run("storage", func(t *testing.T) {
		fx, fake, acct := deniedStoreFixture(t, "code-suspend-trash")
		user := titogoStore(t, fx).Provisioned.IAMUser
		trashApp(t, fx, "titogo", planNow)
		id := holdAccount(t, fx, acct)
		convergeAt(t, fx, acct, id, planNow)
		if !deniesAll(fake.PolicyFor(user)) {
			t.Errorf("suspended, and the policy is\n%s", fake.PolicyFor(user))
		}
		undo(t, fx, id)
		convergeAt(t, fx, acct, id, planNow)
		if deniesAll(fake.PolicyFor(user)) {
			t.Errorf("restored, and the policy is\n%s", fake.PolicyFor(user))
		}
	})
	t.Run("email", func(t *testing.T) {
		fx := planMailFixture(t)
		acct := opsAcct(t, fx)
		trashApp(t, fx, "shop", planMailNow)
		id := holdAccount(t, fx, acct)
		convergeAt(t, fx, acct, id, planMailNow)
		if pz := mail.EffectivePause(appSender(t, fx, "shop")); !suspendedPause(pz) {
			t.Errorf("suspended, and the pause is %+v", pz)
		}
		undo(t, fx, id)
		convergeAt(t, fx, acct, id, planMailNow)
		if pz := mail.EffectivePause(appSender(t, fx, "shop")); pz != nil {
			t.Errorf("restored, and the pause is %+v", pz)
		}
	})
}

// TestSuspendKeepsTheTrash: nothing of a stopped account or app is purged,
// since it may be evidence; once it is restored the purge goes on, and a
// console that can't read what is stopped purges nothing.
func TestSuspendKeepsTheTrash(t *testing.T) {
	ctx, now := context.Background(), time.Now().Truncate(time.Second)
	kept := func(fx *consoleFixture) bool {
		keys, err := fx.rel.List(ctx, "apps/"+fx.sqid+"/tmp-a/")
		if err != nil {
			t.Fatal(err)
		}
		return len(keys) > 1
	}
	for name, purge := range map[string]func(fx *consoleFixture){
		"the trash sweep": func(fx *consoleFixture) { fx.srv.trashSweptAt = time.Time{}; fx.srv.trashSweep(ctx, now) },
		"the expiry pass": func(fx *consoleFixture) { fx.srv.expiryPass(ctx, now) },
	} {
		for what, hold := range map[string]func(t *testing.T, fx *consoleFixture) int64{
			"account": func(t *testing.T, fx *consoleFixture) int64 { return holdAccount(t, fx, opsAcct(t, fx)) },
			"app":     func(t *testing.T, fx *consoleFixture) int64 { return holdApp(t, fx, opsAcct(t, fx), "tmp-a") },
		} {
			t.Run(name+"/"+what, func(t *testing.T) {
				fx := newConsoleFixture(t)
				at := now.Add(-72 * time.Hour)
				if name == "the trash sweep" {
					at = now.Add(-release.TrashCooloff - time.Hour)
				}
				trashedTemp(t, fx, "tmp-a", at)
				id := hold(t, fx)
				if purge(fx); !kept(fx) {
					t.Fatal("purged while stopped")
				}
				if _, err := fx.st.db.Exec(`ALTER TABLE operator_actions RENAME COLUMN evidence TO gone`); err != nil {
					t.Fatal(err)
				}
				if purge(fx); !kept(fx) {
					t.Fatal("purged with what is stopped unreadable")
				}
				if _, err := fx.st.db.Exec(`ALTER TABLE operator_actions RENAME COLUMN gone TO evidence`); err != nil {
					t.Fatal(err)
				}
				undo(t, fx, id)
				if purge(fx); kept(fx) {
					t.Error("not purged after the restore")
				}
			})
		}
	}
}
