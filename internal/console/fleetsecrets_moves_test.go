package console

// Moves (fleet secrets key spec §5.5, plan Task 7): `apps place` and
// `apps create --place` refuse an app whose sealed values were sealed to a
// different key than the target's, and `env fork` takes the account lock its
// mint needs. Run through the real doors.

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
)

// fsmRefusal is FSK-C47's text for app shop and the sorted vars.
func fsmRefusal(vars string) string {
	return "shop has sealed values that its new boxes cannot open: " + vars + ". unset each with carlos secrets unset --app shop <var>, run this command again, then set each again. afterwards run carlos store rotate --app shop or carlos email rotate --app shop for any credential the console minted"
}

// fsmPlacement reads shop's stored placement.
func fsmPlacement(t *testing.T, fx *consoleFixture) string {
	t.Helper()
	got, err := fx.st.AppPlacement(OpsAccountID, "shop")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// fsmShop is a fixture with a deployment key, fleet home (keyed when
// withKey) and an unplaced app shop.
func fsmShop(t *testing.T, code string, withKey bool) (*consoleFixture, string, skFleetKey) {
	t.Helper()
	fx, token, _ := fskFixture(t, code)
	k := skNewKey(t)
	if withKey {
		skRegister(t, fx, token, "home", k)
	}
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	return fx, token, k
}

func fsmPlace(t *testing.T, fx *consoleFixture, token, target string) (int, map[string]any) {
	t.Helper()
	return postJSON(t, placeURL(fx, "shop"), map[string]string{"target": target}, token)
}

func TestPlaceRefusesStaleSealedValues(t *testing.T) {
	deployFP := func(fx *consoleFixture) string { return fx.srv.expectedSecretsFP() }
	t.Run("a deployment-key secret onto a fleet", func(t *testing.T) {
		fx, token, _ := fsmShop(t, "code-fsm-dep", true)
		fskSetSecrets(t, fx, map[string]appconfig.Var{"API_KEY": fskSeal(t, fx, deployFP(fx))})
		status, body := fsmPlace(t, fx, token, "fleet/home")
		if status != http.StatusConflict || body["error"] != fsmRefusal("API_KEY") {
			t.Fatalf("place = %d %v, want 409 and FSK-C47 naming API_KEY", status, body)
		}
		if got := fsmPlacement(t, fx); got != "" {
			t.Fatalf("placement after a refusal = %q, want unchanged", got)
		}
	})
	t.Run("a value with no sealed_to, in an environment, listed sorted with the rest", func(t *testing.T) {
		fx, token, _ := fsmShop(t, "code-fsm-env", true)
		fskSetSecrets(t, fx, map[string]appconfig.Var{"ZED": fskSeal(t, fx, deployFP(fx))})
		if err := appconfig.SaveEnvironment(context.Background(), fx.rel, fx.sqid, "shop", "stage", map[string]appconfig.Var{
			"ALPHA": fskSeal(t, fx, ""), "PLAIN": {Kind: "env", Value: "1"},
		}, nil); err != nil {
			t.Fatal(err)
		}
		status, body := fsmPlace(t, fx, token, "fleet/home")
		if status != http.StatusConflict || body["error"] != fsmRefusal("ALPHA, ZED") {
			t.Fatalf("place = %d %v, want 409 naming ALPHA, ZED", status, body)
		}
	})
	t.Run("a keyless fleet refuses every sealed value", func(t *testing.T) {
		fx, token, _ := fsmShop(t, "code-fsm-keyless", false)
		fskSetSecrets(t, fx, map[string]appconfig.Var{"API_KEY": fskSeal(t, fx, deployFP(fx))})
		status, body := fsmPlace(t, fx, token, "fleet/home")
		if status != http.StatusConflict || body["error"] != fsmRefusal("API_KEY") {
			t.Fatalf("place = %d %v, want 409", status, body)
		}
	})
	t.Run("a value sealed to the fleet's key moves home, not on to the platform", func(t *testing.T) {
		fx, token, k := fsmShop(t, "code-fsm-back", true)
		fskSetSecrets(t, fx, map[string]appconfig.Var{"API_KEY": fskSeal(t, fx, k.fp)})
		if status, body := fsmPlace(t, fx, token, "fleet/home"); status != http.StatusOK {
			t.Fatalf("place a fleet-sealed app on its own fleet = %d %v, want 200", status, body)
		}
		status, body := fsmPlace(t, fx, token, "")
		if status != http.StatusConflict || body["error"] != fsmRefusal("API_KEY") {
			t.Fatalf("unplace = %d %v, want 409 (the platform's boxes hold the deployment key)", status, body)
		}
		if got := fsmPlacement(t, fx); got != "fleet/home" {
			t.Fatalf("placement after the refused unplace = %q", got)
		}
	})
	t.Run("the app page's form refuses with the same sentence", func(t *testing.T) {
		fx, _, _ := fsmShop(t, "code-fsm-browser", true)
		fskSetSecrets(t, fx, map[string]appconfig.Var{"API_KEY": fskSeal(t, fx, deployFP(fx))})
		c := newBrowser(t)
		signUp(t, fx, c, "code-fsm-browser-form")
		csrf := sessionToken(t, fx, c)
		if status, _, _ := postForm(t, c, fx.u("/apps/shop/place"), url.Values{"csrf": {csrf}, "target": {"fleet/home"}}); status != http.StatusSeeOther {
			t.Fatalf("app place page = %d, want 303", status)
		}
		if _, _, page := get(t, c, fx.u("/apps/shop/settings/placement")); !strings.Contains(page, html.EscapeString(fsmRefusal("API_KEY"))) {
			t.Fatalf("no refusal flash on the app page:\n%s", page)
		}
		if got := fsmPlacement(t, fx); got != "" {
			t.Fatalf("placement after the refused form = %q", got)
		}
	})
}

func TestPlaceAllowsAppWithNoSecrets(t *testing.T) {
	t.Run("no config at all", func(t *testing.T) {
		fx, token, _ := fsmShop(t, "code-fsm-none", true)
		if status, body := fsmPlace(t, fx, token, "fleet/home"); status != http.StatusOK {
			t.Fatalf("place = %d %v, want 200", status, body)
		}
		if got := fsmPlacement(t, fx); got != "fleet/home" {
			t.Fatalf("placement = %q", got)
		}
	})
	t.Run("plain variables only, on a keyless fleet", func(t *testing.T) {
		fx, token, _ := fsmShop(t, "code-fsm-plain", false)
		if err := appconfig.SetEnv(context.Background(), fx.rel, fx.sqid, "shop", map[string]string{"MODE": "live"}); err != nil {
			t.Fatal(err)
		}
		if status, body := fsmPlace(t, fx, token, "fleet/home"); status != http.StatusOK {
			t.Fatalf("place = %d %v, want 200", status, body)
		}
	})
	t.Run("values already sealed to the target's key", func(t *testing.T) {
		fx, token, k := fsmShop(t, "code-fsm-match", true)
		fskSetSecrets(t, fx, map[string]appconfig.Var{"API_KEY": fskSeal(t, fx, k.fp)})
		if status, body := fsmPlace(t, fx, token, "fleet/home"); status != http.StatusOK {
			t.Fatalf("place = %d %v, want 200", status, body)
		}
	})
}

func TestCreatePlaceAdoptingRefusesBeforeTheRow(t *testing.T) {
	fx, token, _ := fskFixture(t, "code-fsm-adopt")
	skRegister(t, fx, token, "home", skNewKey(t))
	// Objects already under bab/shop's prefix, sealed to the deployment key:
	// the create would adopt them onto a fleet whose boxes cannot open them.
	fskSetSecrets(t, fx, map[string]appconfig.Var{"API_KEY": fskSeal(t, fx, fx.srv.expectedSecretsFP())})
	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/new", map[string]string{"name": "shop", "place": "fleet/home"}, token)
	if status != http.StatusConflict || out["error"] != fsmRefusal("API_KEY") {
		t.Fatalf("adopting create = %d %v, want 409 and FSK-C47", status, out)
	}
	if has, err := fx.st.HasAppIn(OpsAccountID, "shop"); err != nil || has {
		t.Fatalf("app row after the refusal: has=%v err=%v, want none", has, err)
	}
	// Without --place the same adoption goes through: the check is the
	// move's, not the create's.
	status, out = postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/new", map[string]string{"name": "shop"}, token)
	if status != http.StatusOK && status != http.StatusCreated {
		t.Fatalf("adopting create without --place = %d %v", status, out)
	}
}

func TestAppCreatePlaceDoesNotDeadlock(t *testing.T) {
	for _, plansOn := range []bool{false, true} {
		for _, adopt := range []bool{false, true} {
			t.Run(fmt.Sprintf("plans=%v,adopt=%v", plansOn, adopt), func(t *testing.T) {
				fx, token, _ := fskFixture(t, fmt.Sprintf("code-fsm-lock-%v-%v", plansOn, adopt))
				k := skNewKey(t)
				skRegister(t, fx, token, "home", k)
				fcmPlans(t, fx, plansOn)
				if adopt {
					fskSetSecrets(t, fx, map[string]appconfig.Var{"API_KEY": fskSeal(t, fx, k.fp)})
				}
				status, body := fcmWithin(t, "app create --place", func() (int, string) {
					s, _, b := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/new", token, `{"name":"shop","place":"fleet/home"}`)
					return s, b
				})
				if status != http.StatusOK && status != http.StatusCreated {
					t.Fatalf("create = %d %s", status, body)
				}
				if got := fsmPlacement(t, fx); got != "fleet/home" {
					t.Fatalf("placement = %q, want fleet/home", got)
				}
			})
		}
	}
}

func TestPlaceDoesNotDeadlock(t *testing.T) {
	for _, plansOn := range []bool{false, true} {
		t.Run(fmt.Sprintf("plans=%v", plansOn), func(t *testing.T) {
			fx, token, _ := fsmShop(t, fmt.Sprintf("code-fsm-place-%v", plansOn), true)
			fcmPlans(t, fx, plansOn)
			status, body := fcmWithin(t, "apps place", func() (int, string) {
				s, _, b := rawReq(t, http.MethodPost, placeURL(fx, "shop"), token, `{"target":"fleet/home"}`)
				return s, b
			})
			if status != http.StatusOK {
				t.Fatalf("place = %d %s", status, body)
			}
		})
	}
}

// TestForkWaitsForTheAccountLock: env fork mints a credential for the new
// environment, sealed to the app's key, so it holds the account lock a key
// replacement holds (§5.2.1). With the lock held elsewhere the fork waits;
// when it is released the fork completes.
func TestForkWaitsForTheAccountLock(t *testing.T) {
	fx, _ := instanceFixture(t, "code-fsm-fork")
	owner := cliToken(t, fx, "paul@keymail.dev", "code-fsm-fork-owner")
	ctx := context.Background()
	enableInstances(t, fx, "titogo", titoManifest())
	if err := appconfig.SaveEnvironment(ctx, fx.rel, "bab", "titogo", "lagged", map[string]appconfig.Var{
		"OWN": {Kind: "env", Value: "1"},
	}, nil); err != nil {
		t.Fatal(err)
	}
	release := fx.srv.lockAccount("bab")
	type answer struct {
		status int
		body   string
	}
	done := make(chan answer, 1)
	go func() {
		s, _, b := rawReq(t, http.MethodPost, envDoorURL(fx, "/fork"), owner, `{"from":"lagged","to":"lagged-team","scope":"alta"}`)
		done <- answer{s, b}
	}()
	select {
	case a := <-done:
		release()
		t.Fatalf("fork answered %d %s while the account lock was held elsewhere", a.status, a.body)
	case <-time.After(400 * time.Millisecond):
	}
	if _, _, found, err := appconfig.GetEnvironment(ctx, fx.rel, "bab", "titogo", "lagged-team"); err != nil || found {
		release()
		t.Fatalf("fork wrote the environment before the lock was free: found=%v err=%v", found, err)
	}
	release()
	select {
	case a := <-done:
		if a.status != http.StatusOK {
			t.Fatalf("fork after the lock was released = %d %s", a.status, a.body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("fork did not finish after the account lock was released")
	}
}

// fsmWaitsForAccountLock holds the account lock, starts do, and checks it
// has not answered after a beat, then releases the lock and checks it
// completes with want.
func fsmWaitsForAccountLock(t *testing.T, fx *consoleFixture, what string, want int, do func() (int, string)) {
	t.Helper()
	release := fx.srv.lockAccount(fx.sqid)
	type answer struct {
		status int
		body   string
	}
	done := make(chan answer, 1)
	go func() {
		s, b := do()
		done <- answer{s, b}
	}()
	select {
	case a := <-done:
		release()
		t.Fatalf("%s answered %d %s while the account lock was held elsewhere", what, a.status, a.body)
	case <-time.After(400 * time.Millisecond):
	}
	release()
	select {
	case a := <-done:
		if a.status != want {
			t.Fatalf("%s after the lock was released = %d %s, want %d", what, a.status, a.body, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not finish after the account lock was released", what)
	}
}

// TestPlaceWaitsForTheAccountLock: the stale read and the placement write
// are one step under the account lock, so a seal that holds it (a config
// PUT, a key replacement) is never overtaken by a move.
func TestPlaceWaitsForTheAccountLock(t *testing.T) {
	fx, token, _ := fsmShop(t, "code-fsm-place-lock", true)
	fsmWaitsForAccountLock(t, fx, "apps place", http.StatusOK, func() (int, string) {
		s, _, b := rawReq(t, http.MethodPost, placeURL(fx, "shop"), token, `{"target":"fleet/home"}`)
		return s, b
	})
}

// TestCreatePlaceHoldsTheAccountLockWithPlansOff: with no plan catalog the
// create door took no account lock, so a placed create takes it itself for
// the adoption check; with plans on planLock does.
func TestCreatePlaceHoldsTheAccountLock(t *testing.T) {
	for _, plansOn := range []bool{false, true} {
		t.Run(fmt.Sprintf("plans=%v", plansOn), func(t *testing.T) {
			fx, token, _ := fskFixture(t, fmt.Sprintf("code-fsm-create-lock-%v", plansOn))
			skRegister(t, fx, token, "home", skNewKey(t))
			fcmPlans(t, fx, plansOn)
			fsmWaitsForAccountLock(t, fx, "app create --place", http.StatusOK, func() (int, string) {
				s, _, b := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/new", token, `{"name":"shop","place":"fleet/home"}`)
				return s, b
			})
		})
	}
}

// TestPlaceBackToPlatformAcceptsLegacyValues: a value with no sealed_to was
// sealed before the field existed, to the deployment key. Moving the app to
// the platform does not list it; moving it to a fleet does.
func TestPlaceBackToPlatformAcceptsLegacyValues(t *testing.T) {
	fx, token, _ := fsmShop(t, "code-fsm-legacy", true)
	if status, body := fsmPlace(t, fx, token, "fleet/home"); status != http.StatusOK {
		t.Fatalf("place = %d %v", status, body)
	}
	fskSetSecrets(t, fx, map[string]appconfig.Var{"LEGACY": fskSeal(t, fx, "")})
	stale, err := fx.srv.staleForTarget(context.Background(), &Account{ID: OpsAccountID, Sqid: fx.sqid}, "shop", "")
	if err != nil || len(stale) != 0 {
		t.Fatalf("stale for the platform = %v, %v, want none", stale, err)
	}
	stale, err = fx.srv.staleForTarget(context.Background(), &Account{ID: OpsAccountID, Sqid: fx.sqid}, "shop", "fleet/home")
	if err != nil || len(stale) != 1 || stale[0] != "LEGACY" {
		t.Fatalf("stale for a fleet = %v, %v, want LEGACY", stale, err)
	}
	if status, body := fsmPlace(t, fx, token, ""); status != http.StatusOK {
		t.Fatalf("unplace with a legacy value = %d %v, want 200", status, body)
	}
	if got := fsmPlacement(t, fx); got != "" {
		t.Fatalf("placement = %q, want the platform", got)
	}
	status, body := fsmPlace(t, fx, token, "fleet/home")
	if status != http.StatusConflict || body["error"] != fsmRefusal("LEGACY") {
		t.Fatalf("place the legacy value onto a fleet = %d %v, want 409 naming LEGACY", status, body)
	}
}
