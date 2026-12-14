package console

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/plans"
)

// The first instance comes with its app (amadan #1936): a plan sold as
// "3 apps" holds three deployed apps, and only an app's extra instances take
// places of their own.
func TestFreePlanHoldsThreeDeployedApps(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := planAccount(t, fx, 501)
	ctx := context.Background()
	for i, app := range []string{"one", "two", "three"} {
		if err := fx.srv.checkCreateApp(ctx, acct, app); err != nil {
			t.Fatalf("app %d of 3 refused: %v", i+1, err)
		}
		capsApp(t, fx, acct, app)
		if err := fx.srv.checkRunningThings(ctx, acct, addsInstance(app, app+".example.com")); err != nil {
			t.Fatalf("the address of app %d of 3 refused: %v", i+1, err)
		}
		capsInstance(t, fx, acct, app, app+".example.com")
	}
	if n, err := fx.srv.runningThings(ctx, acct); err != nil || n != 3 {
		t.Fatalf("three deployed apps = %d, %v; want 3", n, err)
	}
	if err := fx.srv.checkCreateApp(ctx, acct, "four"); !isCap(err) {
		t.Fatalf("a fourth app: %v, want a plan cap", err)
	}
	if err := fx.srv.checkRunningThings(ctx, acct, addsInstance("one", "more.example.com")); !isCap(err) {
		t.Fatalf("a second instance at 3 of 3: %v, want a plan cap", err)
	}
}

// Through the HTTP door: at the cap, an app's first instance is let in and
// its second is refused.
func TestFirstInstanceIsAllowedAtTheCapAndTheSecondIsNot(t *testing.T) {
	fx, token := instanceFixture(t, "code-cap-first-instance")
	enableInstances(t, fx, "titogo", titoManifest())
	atRunningCap(t, fx, 3)
	create := func(host string) (int, string) {
		status, _, out := rawReq(t, http.MethodPost, instancesURL(fx, "bab", "titogo"), token, `{"host":"`+host+`","region":"ie"}`)
		return status, out
	}
	if status, out := create("first.go.tito.io"); status != http.StatusCreated {
		t.Fatalf("first instance at the cap = %d %s, want 201", status, out)
	}
	if status, out := create("second.go.tito.io"); status != http.StatusConflict || !strings.Contains(out, `"code":"cap"`) {
		t.Fatalf("second instance at the cap = %d %s, want 409 cap", status, out)
	}
}

// An account already over its cap gains nothing, not even a first instance.
func TestOverTheCapEvenAFirstInstanceIsRefused(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := planAccount(t, fx, 501)
	for i := range 4 {
		capsApp(t, fx, acct, fmt.Sprintf("app%d", i))
	}
	if err := fx.srv.checkRunningThings(context.Background(), acct, addsInstance("app0", "app0.example.com")); !isCap(err) {
		t.Fatalf("first instance at 4 of 3: %v, want a plan cap", err)
	}
}

func TestPlacesUsed(t *testing.T) {
	for _, tc := range []struct {
		apps appHosts
		want int
	}{
		{nil, 0},
		{appHosts{"a": nil}, 1},
		{appHosts{"a": {"1": true}}, 1},
		{appHosts{"a": {"1": true, "2": true, "3": true}}, 3},
		{appHosts{"a": nil, "b": {"1": true}, "c": {"1": true, "2": true}}, 4},
	} {
		if got := placesUsed(tc.apps); got != tc.want {
			t.Errorf("placesUsed(%v) = %d, want %d", tc.apps, got, tc.want)
		}
	}
}

// Turning off counts as the cap does: three apps with an instance each fill
// a limit of three, so nothing goes; a fourth app goes with its instance.
func TestChooseOffCountsAnAppAndItsFirstInstanceOnce(t *testing.T) {
	var things []lapseThing
	for i, app := range []string{"a", "b", "c"} {
		things = append(things, th(lapseApp, app, app, 2*i+1), th(lapseInstance, app, app+"1.example.com", 2*i+2))
	}
	if got := chooseOff(things, 3); got != nil {
		t.Fatalf("three deployed apps at a limit of 3: off = %v, want none", refsOf(got))
	}
	things = append(things, th(lapseApp, "d", "d", 10), th(lapseInstance, "d", "d1.example.com", 11))
	if got, want := refsOf(chooseOff(things, 3)), []string{"d", "d1.example.com"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("off = %v, want %v", got, want)
	}
}

// randomThings is a small account and a limit, the same for the same seed.
// An instance may be older than its app, and any of it may be kept.
func randomThings(seed int) (things []lapseThing, limit int) {
	x := uint32(seed)*2654435761 + 1
	next := func(n uint32) int { x = x*1664525 + 1013904223; return int((x >> 16) % n) }
	hour := 0
	for a := range 1 + next(5) {
		app := string(rune('a' + a))
		parent := th(lapseApp, app, app, hour)
		parent.Keep = next(5) == 0
		things = append(things, parent)
		for i := range next(4) {
			inst := th(lapseInstance, app, fmt.Sprintf("%s%d.example.com", app, i), next(40))
			inst.Keep = next(4) == 0
			things = append(things, inst)
		}
		hour += next(9)
	}
	return things, 1 + next(7)
}

// What stays on after a turn-off never counts as more than the limit, and
// nothing that would still fit is turned off.
func TestChooseOffAgreesWithTheCount(t *testing.T) {
	for seed := range 20000 {
		things, limit := randomThings(seed)
		off := map[string]bool{}
		for _, o := range chooseOff(things, limit) {
			off[o.Kind+o.Ref] = true
		}
		var on []lapseThing
		for _, o := range things {
			if !off[o.Kind+o.Ref] {
				on = append(on, o)
			}
		}
		if n := placesUsed(lapseApps(on)); n > limit {
			t.Fatalf("seed %d: %d places stay on past %d", seed, n, limit)
		}
		for _, o := range things {
			if off[o.Kind+o.Ref] && placesUsed(lapseApps(append(on[:len(on):len(on)], o))) <= limit {
				t.Fatalf("seed %d: %s is off though it fits in %d", seed, o.Ref, limit)
			}
			if o.Kind == lapseInstance && !off[o.Kind+o.Ref] && off[lapseApp+o.App] {
				t.Fatalf("seed %d: %s is on and its app is off", seed, o.Ref)
			}
		}
	}
}

// The hourly measure is the same count the doors use.
func TestMeasureCountsDeployedAppsOnce(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	for _, app := range []string{"one", "two"} {
		capsApp(t, fx, acct, app)
		capsInstance(t, fx, acct, app, app+".example.com")
	}
	got, errs := fx.srv.measureCaps(context.Background(), acct, &plans.Limits{RunningThings: 3}, planNow)
	if len(errs) != 0 || got[capRunningThings].Used != 2 {
		t.Fatalf("measured %+v, %v; want 2 used", got[capRunningThings], errs)
	}
}

// An app whose restore finishes while the account is being counted is
// counted: whichever state the count finds it in, it takes its place.
func TestCountNeverMissesAnAppBeingRestored(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	capsApp(t, fx, acct, "shop")
	stop, done := make(chan struct{}), make(chan error, 1)
	go func() {
		for {
			for _, set := range []string{`deleted_at = 1, restoring = 1`, `deleted_at = 0, restoring = 0`} {
				if _, err := fx.st.db.Exec(`UPDATE apps SET `+set+` WHERE account_id = ? AND app = 'shop'`, acct.ID); err != nil {
					done <- err
					return
				}
			}
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
		}
	}()
	missed := 0
	for range 500 {
		n, err := fx.srv.runningThings(context.Background(), acct)
		if err != nil {
			t.Error(err)
			break
		}
		if n != 1 {
			missed++
		}
	}
	close(stop)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if missed > 0 {
		t.Fatalf("%d of 500 counts missed the app being restored", missed)
	}
}

// An instance whose create is not finished yet (its allocation is pending,
// and recovery writes its record later without asking a door) holds its
// place, and stops holding a second one once its record is there.
func TestUnfinishedInstanceCreateHoldsItsPlace(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := planAccount(t, fx, 501)
	ctx := context.Background()
	for _, app := range []string{"one", "two", "three"} {
		capsApp(t, fx, acct, app)
	}
	if err := fx.st.BeginAllocation(Allocation{OpID: "op-1", Account: acct.Sqid, App: "one", Host: "a.example.com",
		Incarnation: 1, Body: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.checkRunningThings(ctx, acct, addsInstance("one", "b.example.com")); !isCap(err) {
		t.Fatalf("a second address while the first is still being made, at 3 of 3: %v, want a plan cap", err)
	}
	// Trying the unfinished one again adds nothing.
	if err := fx.srv.checkRunningThings(ctx, acct, addsInstance("one", "a.example.com")); err != nil {
		t.Fatalf("the unfinished address again: %v", err)
	}
	capsInstance(t, fx, acct, "one", "a.example.com")
	if n, err := fx.srv.runningThings(ctx, acct); err != nil || n != 3 {
		t.Fatalf("the same instance pending and written = %d, %v; want 3", n, err)
	}
}

// "channels" and "releases" are app names like any other.
func TestInstancesOfAppsNamedLikeTheReleasePlaneAreCounted(t *testing.T) {
	for _, app := range []string{"channels", "releases"} {
		t.Run(app, func(t *testing.T) {
			fx := newConsoleFixture(t)
			acct := planAccount(t, fx, 501)
			capsApp(t, fx, acct, app)
			for _, h := range []string{"a", "b", "c"} {
				capsInstance(t, fx, acct, app, h+".example.com")
			}
			if n, err := fx.srv.runningThings(context.Background(), acct); err != nil || n != 3 {
				t.Fatalf("three instances of %s = %d, %v; want 3", app, n, err)
			}
		})
	}
}

// chooseOffBefore1936 is the turn-off walk as it was while an app and its
// first instance took a place each.
func chooseOffBefore1936(things []lapseThing, limit int) []lapseThing {
	if limit <= 0 || len(things) <= limit {
		return nil
	}
	appStays, stays, n := map[string]bool{}, map[string]bool{}, 0
	for _, x := range lapseOrder(things) {
		key := lapseKey(x.Kind, x.Ref)
		if x.Kind == lapseApp && appStays[x.App] {
			stays[key] = true
			continue
		}
		cost := 1
		if x.Kind == lapseInstance && !appStays[x.App] {
			cost++
		}
		if n+cost > limit {
			continue
		}
		n += cost
		stays[key] = true
		appStays[x.App] = true
	}
	var off []lapseThing
	for _, x := range lapseOrder(things) {
		if !stays[lapseKey(x.Kind, x.Ref)] {
			off = append(off, x)
		}
	}
	return off
}

// An account already past its grace has things turned off with no further
// warning, so the new count may only turn things back on, whatever the
// account holds and whatever its stored choices say: a save of them can have
// stopped half way, and its limits can have fallen since. The cases that
// need care have an instance older than its app (an adopted app).
func TestCountingOnceNeverTurnsOffWhatWasOn(t *testing.T) {
	for _, keep := range []bool{false, true} {
		// Keeping d1 in place of a, b and c, saved as far as d1 itself.
		things := []lapseThing{th(lapseApp, "a", "a", 1), th(lapseApp, "b", "b", 2), th(lapseInstance, "d", "d1.example.com", 3),
			th(lapseApp, "c", "c", 4), th(lapseApp, "d", "d", 5)}
		for i := range 4 {
			things[i].Keep = keep
		}
		if got, want := refsOf(chooseOff(things, 3)), []string{"d", "d1.example.com"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("kept %v: off = %v, want %v as before", keep, got, want)
		}
	}
	for seed := range 20000 {
		things, limit := randomThings(seed)
		was := map[string]bool{}
		for _, o := range chooseOffBefore1936(things, limit) {
			was[lapseKey(o.Kind, o.Ref)] = true
		}
		for _, o := range chooseOff(things, limit) {
			if !was[lapseKey(o.Kind, o.Ref)] {
				t.Fatalf("seed %d: %s was on at a limit of %d and is now off", seed, o.Ref, limit)
			}
		}
	}
}

// A choice the keep page saves (within the limit, each instance with its
// app) stays on whole.
func TestChooseOffKeepsWhatTheKeepPageSaved(t *testing.T) {
	tried := 0
	for seed := range 20000 {
		things, limit := randomThings(seed)
		apps := map[string]bool{}
		for _, x := range things {
			if x.Keep {
				apps[x.App] = true
			}
		}
		var kept []lapseThing
		for i := range things {
			if things[i].Kind == lapseApp {
				things[i].Keep = apps[things[i].App]
			}
			if things[i].Keep {
				kept = append(kept, things[i])
			}
		}
		if len(kept) == 0 || placesUsed(lapseApps(kept)) > limit {
			continue
		}
		tried++
		for _, o := range chooseOff(things, limit) {
			if o.Keep {
				t.Fatalf("seed %d: %s is kept and off at a limit of %d", seed, o.Ref, limit)
			}
		}
	}
	if tried < 1000 {
		t.Fatalf("only %d accounts tried", tried)
	}
}
