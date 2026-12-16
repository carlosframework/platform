package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The purge with lifetimes, restore evidence and the judged materialisation
// (lifetimes_purge.go), through the real doors and passes of a claims-off
// console with lifetimes on (fixtures in lifetimes_create_test.go and
// lifetimes_retire_test.go).

// ---- the purge --------------------------------------------------------------

const ltFour = "four.shop.example.com"

// purgeWorld is shop with every shape of lifetime the purge meets: a
// numbered record (ltOne), a legacy record with no slot (ltOld), a pending
// allocation with its live slot and no record (ltFresh) and one that never
// wrote its slot (ltFour). Then shop is trashed.
func purgeWorld(t *testing.T, l ltOn) (fresh, four allocRow) {
	t.Helper()
	l.mustCreate(t, ltOne)
	legacyBody(t, l.fx.rel, ltApp, ltOld, "stable")
	fresh = l.pendingCreate(t, ltFresh, "record")
	four = l.pendingCreate(t, ltFour, "slot")
	trashShop(t, l)
	return fresh, four
}

// requirePurged: every lifetime of purgeWorld retired, the marker and the
// row gone.
func requirePurged(t *testing.T, l ltOn, rowGone bool) {
	t.Helper()
	requireRetired(t, l.fx.rel, ltApp, ltOne, 1)
	requireRetired(t, l.fx.rel, ltApp, ltOld, 1) // migrated at 1, then retired
	requireRetired(t, l.fx.rel, ltApp, ltFresh, 1)
	oneAlloc(t, l.fx.st, ltFresh, lifetimeVoid)
	oneAlloc(t, l.fx.st, ltFour, lifetimeVoid)
	if slot, _ := slotOf(t, l.fx.rel, ltFour); slot != nil {
		t.Fatalf("slot of %s = %+v, want none", ltFour, slot)
	}
	if tomb, err := release.ReadAppTombstone(context.Background(), l.fx.rel, "bab", ltApp); err != nil || tomb != nil {
		t.Fatalf("marker = %+v %v, want gone", tomb, err)
	}
	if keys := appKeys(t, l.fx, ltApp); len(keys) != 0 {
		t.Fatalf("the bucket still holds %v", keys)
	}
	if life, _ := l.fx.st.AppLife(OpsAccountID, ltApp); rowGone && life != nil {
		t.Fatalf("row = %+v, want it gone", life)
	}
}

// purgeCore is the purge as every caller runs it: under shop's app lock.
func purgeCore(t *testing.T, srv *Server, ctx context.Context, want time.Time) error {
	t.Helper()
	defer srv.lockApp("bab", ltApp)()
	return srv.purgeAppWithLifetimes(ctx, testSigninHold(srv), "bab", ltApp, want, time.Now())
}

func TestConsolePurgeRetiresEveryLifetime(t *testing.T) {
	ctx := context.Background()
	t.Run("the browser purge", func(t *testing.T) {
		l := newLtOn(t)
		purgeWorld(t, l)
		c := newBrowser(t)
		signUp(t, l.fx, c, "code-lt-purge")
		csrf := sessionToken(t, l.fx, c)
		status, loc, _ := postForm(t, c, l.fx.u("/trash/delete"), urlValues("csrf", csrf, "app", ltApp, "confirm", ltApp))
		if status != http.StatusSeeOther {
			t.Fatalf("purge = %d", status)
		}
		if status, _, body := completeStepUp(t, l.fx, c, loc); status != http.StatusSeeOther {
			t.Fatalf("resumed purge = %d %s", status, body)
		}
		requirePurged(t, l, true)
	})
	t.Run("the expiry pass's row purge", func(t *testing.T) {
		l := newLtOn(t)
		purgeWorld(t, l)
		tomb, _ := release.ReadAppTombstone(ctx, l.fx.rel, "bab", ltApp)
		if _, err := l.fx.st.db.Exec(`UPDATE apps SET purge_for = ?, purge_after = ? WHERE app = ?`, tomb.DeletedAt.Unix(), tomb.DeletedAt.Unix()+1, ltApp); err != nil {
			t.Fatal(err)
		}
		now := tomb.DeletedAt.Add(time.Hour)
		if !l.fx.srv.lifetimesIteration(ctx, "expiry pass", true, false, func(ctx context.Context) { l.fx.srv.expiryPass(ctx, now) }) {
			t.Fatal("the expiry pass did not run")
		}
		requirePurged(t, l, true)
	})
	for _, estate := range []string{"none", "email", "unreadable"} {
		t.Run("the hourly store sweep of an app with no console row, email estate "+estate, func(t *testing.T) {
			l := newLtOn(t)
			l.mustCreate(t, ltOne)
			old := time.Now().Add(-31 * 24 * time.Hour)
			if err := release.TrashApp(ctx, l.fx.rel, "bab", ltApp, "paul@keymail.dev", old); err != nil {
				t.Fatal(err)
			}
			if err := l.fx.st.TrashAppRow(OpsAccountID, ltApp, old); err != nil {
				t.Fatal(err)
			}
			if err := l.fx.st.PurgeAppRow(OpsAccountID, ltApp); err != nil {
				t.Fatal(err)
			}
			switch estate {
			case "email":
				now := time.Now()
				putMailRecord(t, l.fx, ltApp, &mail.Record{
					Declared:    &mail.Declared{EnvPrefix: "CARLOS_SMTP", From: "hi@example.com", At: now},
					Provisioned: &mail.Provisioned{KeyID: "AKIA1", Active: true, At: now},
				})
			case "unreadable":
				l.bucket.setHook(failNth("get", mail.SenderKey("bab", ltApp, mail.SenderAppID), 1, true))
			}
			if !l.fx.srv.lifetimesIteration(ctx, "expiry pass", true, false, func(ctx context.Context) { l.fx.srv.expiryPass(ctx, time.Now()) }) {
				t.Fatal("the expiry pass did not run")
			}
			l.bucket.setHook(nil)
			if estate == "none" {
				requireRetired(t, l.fx.rel, ltApp, ltOne, 1)
				if keys := appKeys(t, l.fx, ltApp); len(keys) != 0 {
					t.Fatalf("the bucket still holds %v", keys)
				}
				return
			}
			// Refused before any purge step: the marker, the record and its
			// live slot all stand, and no retirement was begun.
			if tomb, err := release.ReadAppTombstone(ctx, l.fx.rel, "bab", ltApp); err != nil || tomb == nil {
				t.Fatalf("marker = %+v %v, want it untouched", tomb, err)
			}
			if raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne); raw == nil {
				t.Fatal("the sweep removed a record of an app it must refuse")
			}
			if slot, _ := slotOf(t, l.fx.rel, ltOne); slot == nil || slot.State != provision.SlotLive {
				t.Fatalf("slot = %+v, want it live", slot)
			}
			if rows := retireRows(t, l.fx.st, ltOne); len(rows) != 0 {
				t.Fatalf("retirements = %+v, want none", rows)
			}
		})
	}
	t.Run("the guards run first and a refused purge retires nothing", func(t *testing.T) {
		l := newLtOn(t)
		purgeWorld(t, l)
		err := purgeCore(t, l.fx.srv, onCtx(t, l.fx.srv), time.Unix(1, 0))
		if !errors.Is(err, release.ErrTrashClockMismatch) {
			t.Fatalf("purge = %v, want the clock refusal", err)
		}
		for _, host := range []string{ltOne, ltOld, ltFresh, ltFour} {
			if rows := retireRows(t, l.fx.st, host); len(rows) != 0 {
				t.Fatalf("%s: retirements %+v after a refused purge", host, rows)
			}
		}
		oneAlloc(t, l.fx.st, ltFresh, lifetimePending)
		if raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne); raw == nil {
			t.Fatal("a refused purge removed a record")
		}
	})
	t.Run("a pending step stops the purge, which the re-run completes", func(t *testing.T) {
		l := newLtOn(t)
		purgeWorld(t, l)
		l.bucket.setHook(failNth("put", recKey(ltApp, ltOne), 1, false)) // ltOne's tombstone
		if err := purgeCore(t, l.fx.srv, onCtx(t, l.fx.srv), time.Time{}); !errors.Is(err, errLifetimePending) {
			t.Fatalf("purge = %v, want pending", err)
		}
		l.bucket.setHook(nil)
		if tomb, _ := release.ReadAppTombstone(ctx, l.fx.rel, "bab", ltApp); tomb == nil {
			t.Fatal("the marker went with a lifetime still pending")
		}
		if err := purgeCore(t, l.fx.srv, onCtx(t, l.fx.srv), time.Time{}); err != nil {
			t.Fatalf("the re-run = %v", err)
		}
		if err := l.fx.st.PurgeAppRow(OpsAccountID, ltApp); err != nil {
			t.Fatal(err)
		}
		requirePurged(t, l, true)
	})
	t.Run("a create blocked on the app lock during the purge refuses", func(t *testing.T) {
		l := newLtOn(t)
		l.mustCreate(t, ltOne)
		// The create's door read the app's lifetime while it was live.
		life, _ := l.fx.st.AppLife(OpsAccountID, ltApp)
		trashShop(t, l)
		gate, hook := pauseNth(t, "put", recKey(ltApp, ltOne), 1) // the purge's tombstone
		l.bucket.setHook(hook)
		var appWaits atomic.Int32
		h := func(kind, key, event string) {
			if kind == "app" && key == "bab/"+ltApp && event == lockWaiting {
				appWaits.Add(1)
			}
		}
		lifetimeLockHook.Store(&h)
		t.Cleanup(func() { lifetimeLockHook.Store(nil) })
		purged := make(chan error, 1)
		go func() {
			purged <- func() error {
				defer l.fx.srv.lockApp("bab", ltApp)()
				if err := l.fx.srv.purgeAppWithLifetimes(onCtx(t, l.fx.srv), testSigninHold(l.fx.srv), "bab", ltApp, time.Time{}, time.Now()); err != nil {
					return err
				}
				return l.fx.st.PurgeAppRow(OpsAccountID, ltApp)
			}()
		}()
		waitForSignal(t, gate.entered, "the purge's tombstone")
		created := make(chan error, 1)
		go func() {
			rec := provision.Record{Schema: 1, Host: ltFresh, App: ltApp, Account: "bab", Channel: "stable", CreatedAt: time.Now().UTC()}
			_, err := l.fx.srv.createRecordWithLifetime(onCtx(t, l.fx.srv), testSigninHold(l.fx.srv), rec, life.Lifetime)
			created <- err
		}()
		waitCount(t, &appWaits, 2, "the create to wait on the app lock")
		gate.open()
		if err := <-purged; err != nil {
			t.Fatalf("purge = %v", err)
		}
		err := <-created
		if ref, ok := lifetimeCreateRefusal(ltFresh, err, msgLifetimeCreatePending); !ok || ref.Status != http.StatusNotFound {
			t.Fatalf("the blocked create = %v, want the app gone", err)
		}
		if rows := allocRows(t, l.fx.st, ltFresh); len(rows) != 0 {
			t.Fatalf("allocations = %+v, want none", rows)
		}
	})
	t.Run("a recovery blocked on the app lock voids the allocation", func(t *testing.T) {
		l := newLtOn(t)
		l.pendingCreate(t, ltFresh, "record")
		second := l.restart(t)
		// The app lock is in-process, per Server: it is the restarted
		// console's that its recovery waits on. Taking the first console's
		// held nothing back, so on a loaded runner the recovery could run
		// before the trash and commit the allocation (CI 2026-10-26).
		var appWaits atomic.Int32
		h := func(kind, key, event string) {
			if kind == "app" && key == "bab/"+ltApp && event == lockWaiting {
				appWaits.Add(1)
			}
		}
		lifetimeLockHook.Store(&h)
		t.Cleanup(func() { lifetimeLockHook.Store(nil) })
		unlock := second.lockApp("bab", ltApp)
		done := make(chan struct{})
		go func() { recoverOn(t, second); close(done) }()
		waitCount(t, &appWaits, 2, "the recovery to wait on the app lock")
		trashShop(t, l)
		unlock()
		<-done
		oneAlloc(t, l.fx.st, ltFresh, lifetimeVoid)
	})
	t.Run("the hostname is then created by another app at N+1", func(t *testing.T) {
		l := newLtOn(t)
		l.mustCreate(t, ltOne)
		trashShop(t, l)
		if err := purgeCore(t, l.fx.srv, onCtx(t, l.fx.srv), time.Time{}); err != nil {
			t.Fatal(err)
		}
		if _, err := l.fx.st.CreateAppIn(OpsAccountID, "web", "paul@keymail.dev", time.Now()); err != nil {
			t.Fatal(err)
		}
		enableInstances(t, l.fx, "web", provision.Manifest{Schema: 1, App: "web", Domain: "shop.example.com", Channel: "stable"})
		code, _, body := rawReq(t, http.MethodPost, instancesURL(l.fx, "bab", "web"), l.member, `{"host":"`+ltOne+`"}`)
		if code != http.StatusCreated {
			t.Fatalf("web's create = %d %s", code, body)
		}
		requireServing(t, l.fx.rel, "web", ltOne, 2, "")
	})
}

func urlValues(kv ...string) map[string][]string {
	out := map[string][]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i]] = []string{kv[i+1]}
	}
	return out
}

// ---- restore evidence -------------------------------------------------------

// onlyInstanceKeys removes every object of shop that is not an instance
// record key, so the evidence is the records alone.
func onlyInstanceKeys(t *testing.T, l ltOn) {
	t.Helper()
	for _, k := range appKeys(t, l.fx, ltApp) {
		if !provision.IsInstanceRecordKeyOf(k, "bab", ltApp) {
			if err := l.fx.rel.Delete(context.Background(), k); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// restoreFailed is a restore whose SQLite update failed: the marker gone,
// the row still trashed.
func restoreFailed(t *testing.T, l ltOn) {
	t.Helper()
	trashShop(t, l)
	if err := l.fx.rel.Delete(context.Background(), release.AppTombstoneKey("bab", ltApp)); err != nil {
		t.Fatal(err)
	}
}

func settleShop(t *testing.T, l ltOn) *AppLife {
	t.Helper()
	ctx := onCtx(t, l.fx.srv)
	defer l.fx.srv.lockApp("bab", ltApp)()
	if err := l.fx.srv.settleApp(ctx, testSigninHold(l.fx.srv), OpsAccountID, "bab", ltApp, time.Now(), func(context.Context) bool { return true }); err != nil {
		t.Fatalf("settle = %v", err)
	}
	life, err := l.fx.st.AppLife(OpsAccountID, ltApp)
	if err != nil {
		t.Fatal(err)
	}
	return life
}

func TestRestoreEvidenceKeepsOrdinaryObjects(t *testing.T) {
	t.Run("releases and channels, no instance records", func(t *testing.T) {
		l := newLtOn(t)
		for _, k := range []string{"apps/bab/shop/channels/stable.json", "apps/bab/shop/releases/1.0.0/manifest.json"} {
			if _, err := l.fx.rel.Put(context.Background(), k, []byte(`{}`), ""); err != nil {
				t.Fatal(err)
			}
		}
		restoreFailed(t, l)
		if life := settleShop(t, l); life == nil || life.Trashed() {
			t.Fatalf("row = %+v, want restored", life)
		}
	})
	t.Run("only a stale instance body", func(t *testing.T) {
		l := newLtOn(t)
		retiredSlot(t, l.fx.rel, ltOne)
		legacyBody(t, l.fx.rel, ltApp, ltOne, "stable")
		onlyInstanceKeys(t, l)
		restoreFailed(t, l)
		if life := settleShop(t, l); life != nil {
			t.Fatalf("row = %+v, want the name released", life)
		}
	})
}

func TestRestoreEvidenceIsThreeValued(t *testing.T) {
	t.Run("a valid record is evidence", func(t *testing.T) {
		l := newLtOn(t)
		l.mustCreate(t, ltOne)
		onlyInstanceKeys(t, l)
		restoreFailed(t, l)
		if life := settleShop(t, l); life == nil || life.Trashed() {
			t.Fatalf("row = %+v, want restored", life)
		}
	})
	t.Run("a corrupt body is unknown", func(t *testing.T) {
		l := newLtOn(t)
		if _, err := l.fx.rel.Put(context.Background(), recKey(ltApp, ltOne), []byte(`{`), ""); err != nil {
			t.Fatal(err)
		}
		onlyInstanceKeys(t, l)
		restoreFailed(t, l)
		if life := settleShop(t, l); life == nil || !life.Trashed() {
			t.Fatalf("row = %+v, want it kept trashed", life)
		}
	})
	t.Run("an unreadable key is unknown", func(t *testing.T) {
		l := newLtOn(t)
		l.mustCreate(t, ltOne)
		onlyInstanceKeys(t, l)
		restoreFailed(t, l)
		l.bucket.setHook(failNth("get", recKey(ltApp, ltOne), 1, true))
		life := settleShop(t, l)
		l.bucket.setHook(nil)
		if life == nil || !life.Trashed() {
			t.Fatalf("row = %+v, want it kept trashed", life)
		}
	})
}

func TestStaleBodyIsNotRestoreEvidence(t *testing.T) {
	l := newLtOn(t)
	l.mustCreate(t, ltOne)
	trashShop(t, l)
	// The purge ran; its PurgeAppRow write failed.
	if err := purgeCore(t, l.fx.srv, onCtx(t, l.fx.srv), time.Time{}); err != nil {
		t.Fatal(err)
	}
	// A late write lands a body under the retired slot.
	late, _ := json.Marshal(provision.Record{Schema: 1, Host: ltOne, App: ltApp, Account: "bab", Channel: "stable", Incarnation: 1, CreatedAt: time.Now().UTC()})
	if _, err := l.fx.rel.Put(context.Background(), recKey(ltApp, ltOne), late, ""); err != nil {
		t.Fatal(err)
	}
	if life := settleShop(t, l); life != nil {
		t.Fatalf("row = %+v, want the name released, not restored", life)
	}
}

func TestMaterializationHoldsTheAppLock(t *testing.T) {
	run := func(t *testing.T, l ltOn, meanwhile func()) {
		t.Helper()
		var appWaits atomic.Int32
		h := func(kind, key, event string) {
			if kind == "app" && key == "bab/"+ltApp && event == lockWaiting {
				appWaits.Add(1)
			}
		}
		lifetimeLockHook.Store(&h)
		t.Cleanup(func() { lifetimeLockHook.Store(nil) })
		unlock := l.fx.srv.lockApp("bab", ltApp)
		done := make(chan error, 1)
		go func() { done <- l.fx.srv.materializeAppsJudged(onCtx(t, l.fx.srv)) }()
		waitCount(t, &appWaits, 2, "materialisation to wait on the app lock")
		meanwhile()
		unlock()
		if err := <-done; err != nil {
			t.Fatalf("materialise = %v", err)
		}
	}
	t.Run("settled and recreated as a new lifetime", func(t *testing.T) {
		l := newLtOn(t)
		onlyInstanceKeys(t, l)
		restoreFailed(t, l) // trashed, no marker, no keys: a purge to finish
		var lifetime string
		run(t, l, func() {
			if err := l.fx.st.PurgeAppRow(OpsAccountID, ltApp); err != nil {
				t.Fatal(err)
			}
			if _, err := l.fx.st.CreateAppIn(OpsAccountID, ltApp, "paul@keymail.dev", time.Now()); err != nil {
				t.Fatal(err)
			}
			life, _ := l.fx.st.AppLife(OpsAccountID, ltApp)
			lifetime = life.Lifetime
		})
		if life, _ := l.fx.st.AppLife(OpsAccountID, ltApp); life == nil || life.Trashed() || life.Lifetime != lifetime {
			t.Fatalf("row = %+v, want the new lifetime untouched", life)
		}
	})
	t.Run("re-trashed while it waited", func(t *testing.T) {
		l := newLtOn(t)
		restoreFailed(t, l) // trashed, no marker, objects: a restore to finish
		run(t, l, func() {
			if err := release.TrashApp(context.Background(), l.fx.rel, "bab", ltApp, "paul@keymail.dev", time.Now()); err != nil {
				t.Fatal(err)
			}
		})
		if life, _ := l.fx.st.AppLife(OpsAccountID, ltApp); life == nil || !life.Trashed() {
			t.Fatalf("row = %+v, want it still in the trash", life)
		}
	})
}

// ---- the purge keeps the app's custom-domain claims ---------------------------

// putPurgeClaim writes host's claim for sqid/app straight into the bucket: an
// alias of route r, or (catchall) an instance catch-all "*.<parent>".
func putPurgeClaim(t *testing.T, s release.Store, sqid, app, host string, catchall bool) {
	t.Helper()
	c := domains.Claim{Schema: 1, Host: host, Account: sqid, App: app, Route: "r." + app,
		CreatedAt: time.Now().UTC().Format(time.RFC3339)}
	if catchall {
		c.Route, c.Instances = "", true
	}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(context.Background(), domains.ClaimKey(host), b, ""); err != nil {
		t.Fatal(err)
	}
}

// claimHeld reports whether host's claim is still in the bucket.
func claimHeld(t *testing.T, s release.Store, host string) bool {
	t.Helper()
	_, err := domains.GetClaim(context.Background(), s, host)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return true
}

// wantClaimsKept: each host is still claimed by sqid/app. A purge leaves
// every claim where it was (Paul's ruling 2026-11-19, spec §11.7): the
// owner takes a purged app's addresses over by pointing the domain again.
func wantClaimsKept(t *testing.T, s release.Store, sqid, app string, hosts ...string) {
	t.Helper()
	for _, host := range hosts {
		c, err := domains.GetClaim(context.Background(), s, host)
		if err != nil {
			t.Errorf("%s: %v; the purge must keep the claim", host, err)
			continue
		}
		if c.Account != sqid || c.App != app {
			t.Errorf("%s is claimed by %s/%s, want %s/%s", host, c.Account, c.App, sqid, app)
		}
	}
}

// TestPurgeKeepsDomainClaims: every purge branch (lifetimes on, and with
// lifetimes off the purge door, the hourly trash sweep, the expiry pass's
// early purge, and demo retirement) finishes the purge and leaves the app's
// custom-domain claims in place.
func TestPurgeKeepsDomainClaims(t *testing.T) {
	ctx := context.Background()
	t.Run("lifetimes on", func(t *testing.T) {
		l := newLtOn(t)
		l.fx.srv.cfg.AppsDomain = "oncarlos.test"
		l.mustCreate(t, ltOne)
		putPurgeClaim(t, l.fx.rel, "bab", ltApp, "shop.example", false)
		putPurgeClaim(t, l.fx.rel, "bab", ltApp, "www.shop.example", false)
		putPurgeClaim(t, l.fx.rel, "bab", ltApp, "*.shop.example", true)
		trashShop(t, l)
		if err := purgeCore(t, l.fx.srv, onCtx(t, l.fx.srv), time.Time{}); err != nil {
			t.Fatalf("purge = %v", err)
		}
		if tomb, err := release.ReadAppTombstone(ctx, l.fx.rel, "bab", ltApp); err != nil || tomb != nil {
			t.Fatalf("marker = %+v %v, want gone", tomb, err)
		}
		wantClaimsKept(t, l.fx.rel, "bab", ltApp, "shop.example", "www.shop.example", "*.shop.example")
	})
	setup := func(t *testing.T, fx *consoleFixture, app string) {
		t.Helper()
		fx.srv.cfg.AppsDomain = "oncarlos.test"
		putPurgeClaim(t, fx.rel, fx.sqid, app, "shop.example", false)
		putPurgeClaim(t, fx.rel, fx.sqid, app, "www.shop.example", false)
	}
	check := func(t *testing.T, fx *consoleFixture, app string) {
		t.Helper()
		if markerOf(t, fx, app) != nil {
			t.Fatal("the marker is still there: the purge did not finish")
		}
		if lifeOf(t, fx, app) != nil {
			t.Fatal("the row is still there: the purge did not finish")
		}
		wantClaimsKept(t, fx.rel, fx.sqid, app, "shop.example", "www.shop.example")
	}
	t.Run("the purge door", func(t *testing.T) {
		fx, c, csrf := trashPageFixture(t)
		setup(t, fx, "kass")
		status, _, body := postGated(t, fx, c, fx.u("/trash/delete"), url.Values{"csrf": {csrf}, "app": {"kass"}, "confirm": {"kass"}})
		if status != http.StatusSeeOther {
			t.Fatalf("purge = %d:\n%s", status, body)
		}
		check(t, fx, "kass")
	})
	t.Run("the hourly trash sweep", func(t *testing.T) {
		fx := newConsoleFixture(t)
		trashKass(t, fx, "paul@keymail.dev", time.Now().Add(-31*24*time.Hour))
		setup(t, fx, "kass")
		fx.srv.trashSweep(ctx, time.Now())
		check(t, fx, "kass")
	})
	t.Run("the expiry pass", func(t *testing.T) {
		fx := newConsoleFixture(t)
		now := time.Now().Truncate(time.Second)
		trashedTemp(t, fx, "tmp-a", now.Add(-72*time.Hour))
		setup(t, fx, "tmp-a")
		fx.srv.expiryPass(ctx, now)
		check(t, fx, "tmp-a")
	})
	t.Run("demo retirement", func(t *testing.T) {
		s, d, _, _ := demoPublishFixture(t)
		putPurgeClaim(t, s.cfg.Releases, d.AccountSqid, d.App, "shop.example", false)
		putPurgeClaim(t, s.cfg.Releases, d.AccountSqid, d.App, "www.shop.example", false)
		now := time.Now()
		retire := func(at time.Time) {
			t.Helper()
			unlock := s.lockApp(d.AccountSqid, d.App)
			err := s.retireDemoLocked(t.Context(), testSigninHold(s), d, at, "operator")
			unlock()
			if err != nil {
				t.Fatal(err)
			}
		}
		retire(now)
		r, err := s.demoRetirement(t.Context(), d.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.completeDemoRetirement(t.Context(), d.Fleet+"/"+d.AssignedBox, r.Wire); err != nil {
			t.Fatal(err)
		}
		retire(now.Add(time.Second))
		if got, err := s.store.demoByID(t.Context(), d.ID); err != nil || got.PurgedAt == 0 {
			t.Fatalf("demo %+v %v: want it purged", got, err)
		}
		wantClaimsKept(t, s.cfg.Releases, d.AccountSqid, d.App, "shop.example", "www.shop.example")
	})
}

// ---- the hourly trash sweep over the record view (s3-polling-5 §3.4) ---------

// trashedViewApp writes a headless app in acct holding the given keys and a
// trash marker past release.TrashCooloff, then settles the bucket.
func trashedViewApp(t *testing.T, w *witnessWorld, acct, app string, keys ...string) {
	t.Helper()
	ctx := context.Background()
	for _, k := range keys {
		if _, err := w.s.Put(ctx, "apps/"+acct+"/"+app+"/"+k, []byte("x"), ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := release.TrashApp(ctx, w.s, acct, app, "paul@keymail.dev", w.now.Add(-release.TrashCooloff-time.Hour)); err != nil {
		t.Fatal(err)
	}
	settleObjects(t, w.root, w.now.Add(-time.Hour))
}

// An app holding nothing but its marker and logs/ has no record-family state
// save the marker, and the view keeps it for that marker: the sweep over the
// view nominates and purges it, without listing apps/.
func TestTrashSweepViewMarkerAndLogsOnly(t *testing.T) {
	w := newWitnessWorld(t)
	ctx := context.Background()
	acct := w.accts[2]
	trashedViewApp(t, w, acct, "bare", "logs/2026-11-30/00.log")
	st, ok := w.fx.srv.recordWalkStore(ctx, w.fx.srv.cfg.Releases)
	if !ok {
		t.Fatal("fixture: the record view did not vouch")
	}
	got, err := release.ExpiredTrashAppsByDirs(ctx, st, w.now)
	if err != nil || len(got) != 1 || got[0].Account != acct || got[0].App != "bare" {
		t.Fatalf("nominated %+v, %v; want %s/bare alone", got, err, acct)
	}
	w.s.wit.Reset()
	w.fx.srv.trashSweep(ctx, w.now)
	if n := w.s.wit.Counts()["ListObjectsV2 apps-flat"]; n != 0 {
		t.Fatalf("the sweep listed apps/ flat %d times; want the view's nomination", n)
	}
	if tomb, err := release.ReadAppTombstone(ctx, w.s, acct, "bare"); err != nil || tomb != nil {
		t.Fatalf("marker after the sweep = %+v, %v; want it purged", tomb, err)
	}
}

// A snapshot that is not Complete (a malformed account manifest) does not
// vouch: the sweep lists apps/ flat, as it did before the view, and still
// purges what is due.
func TestTrashSweepViewIncompleteFallsBack(t *testing.T) {
	w := newWitnessWorld(t)
	ctx := context.Background()
	acct := w.accts[2]
	trashedViewApp(t, w, acct, "bare", "logs/2026-11-30/00.log")
	mkey := domains.AccountManifestKey(w.accts[3])
	_, etag, err := w.s.Get(ctx, mkey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.Put(ctx, mkey, []byte("{not json"), etag); err != nil {
		t.Fatal(err)
	}
	settleObjects(t, w.root, w.now.Add(-time.Hour))
	w.s.wit.Reset()
	w.fx.srv.trashSweep(ctx, w.now)
	if got := w.fx.srv.viewUse.Load(); got != viewUseWalk {
		t.Fatalf("view use = %d; want the walk (%d)", got, viewUseWalk)
	}
	if n := w.s.wit.Counts()["ListObjectsV2 apps-flat"]; n == 0 {
		t.Fatal("the sweep did not list apps/ flat over an incomplete view")
	}
	if tomb, err := release.ReadAppTombstone(ctx, w.s, acct, "bare"); err != nil || tomb != nil {
		t.Fatalf("marker after the sweep = %+v, %v; want it purged", tomb, err)
	}
}

// The view only nominates. A snapshot still holding a marker that was
// deleted live (a restore since the refresh) nominates the app, and the
// purge's live re-read under the app lock refuses: nothing is deleted.
func TestTrashSweepStaleViewRefusedLive(t *testing.T) {
	w := newWitnessWorld(t)
	ctx := context.Background()
	acct := w.accts[2]
	keep := "apps/" + acct + "/stale/channels/edge.json"
	trashedViewApp(t, w, acct, "stale", "channels/edge.json")
	st, ok := w.fx.srv.recordWalkStore(ctx, w.fx.srv.cfg.Releases)
	if !ok {
		t.Fatal("fixture: the record view did not vouch")
	}
	if err := w.s.Delete(ctx, release.AppTombstoneKey(acct, "stale")); err != nil {
		t.Fatal(err)
	}
	got, err := release.ExpiredTrashAppsByDirs(ctx, st, w.now)
	if err != nil || len(got) != 1 || got[0].Account != acct || got[0].App != "stale" {
		t.Fatalf("nominated %+v, %v; want the stale %s/stale alone", got, err, acct)
	}
	w.fx.srv.sweepTrashedApp(ctx, got[0], w.now)
	if _, _, err := w.s.Get(ctx, keep); err != nil {
		t.Fatalf("%s after the refused purge: %v; want it kept", keep, err)
	}
}
