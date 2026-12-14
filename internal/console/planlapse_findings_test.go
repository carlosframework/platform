package console

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/provision"
)

// Astra plans-4d findings (docs/superpowers/specs/CODEX-FINDINGS-PLANS-4D1-CODE.md).

// Finding 1: a grace pass that read the overdue free plan, then paused,
// must not turn things off after an upgrade landed meanwhile. The upgrade
// is started from inside the pass, just before it converges.
func TestStaleGracePassCannotUndoAnUpgrade(t *testing.T) {
	fx, acct, _ := lapseFixture(t)
	applyPlan(t, fx, acct, "free", nil, nil, planNow)
	var once sync.Once
	done := make(chan error, 1)
	fx.srv.lapseBeforeConverge = func() {
		once.Do(func() {
			go func() {
				done <- fx.srv.applyAccountPlan(context.Background(), acct, "personal", nil, PlanSourceOperator, nil, "r", "ops@example.com", planNow.Add(week+time.Minute))
			}()
			select {
			case err := <-done:
				done <- err // the upgrade finished inside the pass
			case <-time.After(500 * time.Millisecond):
			}
		})
	}
	fx.srv.planGracePass(context.Background(), planNow.Add(week))
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := disabledOf(t, fx, acct); got != nil {
		t.Fatalf("after the upgrade: disabled = %v, want nothing off", got)
	}
	if got := publishedDisabled(t, fx, acct); got != nil {
		t.Fatalf("after the upgrade: published Disabled = %v", got)
	}
}

// Finding 2: a custom domain claim that cannot be read is not a deleted
// domain: nothing turned off comes back on, and the lapse does not end.
func TestUnreadableClaimKeepsTheDomainOff(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	fx.srv.cfg.AppsDomain = "oncarlos.test"
	fx.srv.consoleMail = &fakeConsoleMail{ready: true}
	fx.srv.sendFederated = nil
	acct := planAccount(t, fx, 501)
	lapseApp_(t, fx, acct, "shop", at(-100))
	lapseInstanceRec(t, fx, acct, "shop", "shop-1.example.com", at(-99))
	lapseClaim(t, fx, acct, "shop", "shop.example.com", true, at(-98))
	applyPlan(t, fx, acct, "personal", nil, nil, planNow.Add(-time.Hour))
	applyPlan(t, fx, acct, "free", nil, nil, planNow)
	fx.srv.planGracePass(context.Background(), planNow.Add(week))
	want := []string{"*.shop.example.com", "shop.example.com"}
	if got := disabledOf(t, fx, acct); !slices.Equal(got, want) {
		t.Fatalf("fixture: disabled = %v, want %v", got, want)
	}
	_, etag, err := fx.rel.Get(context.Background(), domains.ClaimKey("shop.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), domains.ClaimKey("shop.example.com"), []byte(`{not json`), etag); err != nil {
		t.Fatal(err)
	}
	fx.srv.planGracePass(context.Background(), planNow.Add(week+time.Hour))
	if got := disabledOf(t, fx, acct); !slices.Equal(got, want) {
		t.Fatalf("unreadable claim: disabled = %v, want %v kept", got, want)
	}
	if got := offItems(t, fx, acct); !slices.Equal(got, []string{"shop.example.com"}) {
		t.Fatalf("unreadable claim: items off = %v", got)
	}
	if lapseSince(t, fx, acct).IsZero() {
		t.Fatal("unreadable claim ended the lapse")
	}
}

// Finding 3: sponsorship ends a lapse for good. Paid, lapsed, sponsored,
// then unsponsored: nothing is turned off on the old lapse.
func TestSponsorshipEndsTheLapse(t *testing.T) {
	fx, acct, _ := lapseFixture(t)
	lapseAndTurnOff(t, fx, acct)
	applyPlan(t, fx, acct, "free", nil, &plans.Limits{RunningThings: 3}, planNow.Add(week+time.Hour))
	if got := lapseSince(t, fx, acct); !got.IsZero() {
		t.Fatalf("sponsored: lapse_since = %v, want cleared", got)
	}
	applyPlan(t, fx, acct, "free", nil, nil, planNow.Add(week+2*time.Hour))
	fx.srv.planGracePass(context.Background(), planNow.Add(3*week))
	if got := disabledOf(t, fx, acct); got != nil {
		t.Fatalf("unsponsored: the old lapse turned off %v", got)
	}
}

// Finding 6: purging an app removes its lapse bookkeeping in the same
// transaction.
func TestPurgeRemovesTheAppsLapseItems(t *testing.T) {
	st, ids := planStore(t, "bab")
	id := ids["bab"]
	if _, err := st.CreateAppIn(id, "shop", "o@example.com", planNow); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLapseItem(context.Background(), lapseItem{AccountID: id, App: "shop", Kind: lapseApp, Ref: "shop",
		ThingCreated: planNow, Keep: true, UpdatedAt: planNow}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`UPDATE apps SET deleted_at = ? WHERE app = 'shop'`, planNow.Unix()); err != nil {
		t.Fatal(err)
	}
	if err := st.PurgeAppRow(id, "shop"); err != nil {
		t.Fatal(err)
	}
	if items, _ := st.LapseItems(id); items != nil {
		t.Fatalf("purged app's lapse items survive: %+v", items)
	}
}

// Finding 6: a lapse item whose app no longer exists (no admission can be
// had for it) does not stop the rest of the account's convergence.
func TestConvergenceSkipsAnItemOfAPurgedApp(t *testing.T) {
	cx := newClaimCase(t)
	claimWorldLapse(t, cx)
	scope := claimSQLScope{AccountID: OpsAccountID, App: "ghost", AppID: "app-ghost", Mode: claimModeEffect}
	if err := cx.st.withClaimSQL(gateCtx(t), []claimSQLScope{scope}, allowAllClaimSQL, func(v *Store) error {
		_, err := v.db.Exec(`INSERT INTO plan_lapse_items (account_id, app, kind, ref, thing_created, keep, updated_at)
 VALUES (?, 'ghost', 'app', 'ghost', 1, 1, 1)`, OpsAccountID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := cx.st.SetAccountDisabled(OpsAccountID, []string{"stale.example.com"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	acct, err := cx.st.AccountByID(OpsAccountID)
	if err != nil || acct == nil {
		t.Fatalf("ops account: %v", err)
	}
	if err := cx.srv.planGraceAccount(context.Background(), acct, time.Now()); err != nil {
		t.Logf("pass: %v", err)
	}
	row, _ := cx.st.AccountPlan(OpsAccountID)
	if row.Disabled != nil {
		t.Fatalf("an unadmittable item stopped convergence: disabled = %v", row.Disabled)
	}
}

// Finding 7: a keep form names the incarnation it showed; a thing deleted
// and recreated under the same name since is refused as stale.
func TestKeepSaveRefusesAReplacedIncarnation(t *testing.T) {
	fx, acct, c, csrf := keepFixture(t, false)
	shown := keepValue(lapseInstance, "blog-1.example.com", at(-97))
	if err := fx.rel.Delete(context.Background(), provision.RecordKey(acct.Sqid, "blog", "blog-1.example.com")); err != nil {
		t.Fatal(err)
	}
	lapseInstanceRec(t, fx, acct, "blog", "blog-1.example.com", at(5)) // recreated
	postForm(t, c, keepURL(fx, acct), url.Values{"csrf": {csrf}, "keep": {shown}})
	if got := keptRefs(t, fx, acct); got != nil {
		t.Fatalf("a stale form kept the replacement: %v", got)
	}
	if _, _, body := get(t, c, keepURL(fx, acct)); !strings.Contains(body, planKeepCopy["keep.stale"]) {
		t.Fatalf("no stale message:\n%s", body)
	}
}

// Finding 8: a worker within its per-app cap whose app is turned off shows
// as turned off on the keep page.
func TestKeepPageShowsAnOffAppsWorkerOff(t *testing.T) {
	fx, acct, c, _ := keepFixture(t, false)
	worker := lapseSidecarRec(t, fx, acct, "blog", "mailer", at(-95))
	// Free covers 3: keeping shop-1 and shop-2 leaves one place, which
	// shop-0 takes, so the blog app itself goes off with its worker.
	for _, ref := range []string{"shop-2.example.com", "shop-1.example.com"} {
		if err := fx.st.PutLapseItem(context.Background(), lapseItem{AccountID: acct.ID, App: "shop", Kind: lapseInstance, Ref: ref,
			ThingCreated: thingCreated(ref), Keep: true, UpdatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	fx.srv.planGracePass(context.Background(), time.Now())
	if got := disabledOf(t, fx, acct); !slices.Contains(got, worker) {
		t.Fatalf("fixture: worker %s not turned off: %v", worker, got)
	}
	_, _, body := get(t, c, keepURL(fx, acct))
	i := strings.Index(body, worker)
	if i < 0 {
		t.Fatalf("worker not listed:\n%s", body)
	}
	row := body[i:]
	if j := strings.Index(row, "</tr>"); j > 0 {
		row = row[:j]
	}
	if !strings.Contains(row, planKeepCopy["keep.off"]) {
		t.Fatalf("worker of an off app shows as on: %s", row)
	}
}

func keepValue(kind, ref string, created time.Time) string {
	return kind + ":" + ref + "@" + strconv.FormatInt(created.Unix(), 10)
}

// thingCreated is the lapseFixture's creation time of an instance.
func thingCreated(ref string) time.Time {
	return map[string]time.Time{"shop-1.example.com": at(-99), "blog-1.example.com": at(-97), "shop-2.example.com": at(-96)}[ref]
}
