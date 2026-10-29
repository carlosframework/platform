package console

// Console-minted credentials for an app on a fleet (fleet secrets key spec
// §5.2, §5.2.1; plan Task 6a). What these pin, in the order they would hurt
// if lost: a store or email credential minted for an app on a keyless fleet
// is refused before the first backend call (nothing minted, nothing billed,
// nothing sealed to a key the fleet's boxes lack); one minted for an app on a
// keyed fleet is sealed to that fleet's key and says so (SealedTo), never to
// the deployment key; the webhook rotation picks each app's own key; and the
// account lock these paths now take never deadlocks against a door that
// already holds it (planLock, the config PUT).

import (
	"context"
	"crypto/ecdh"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/dnsrec"
	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/provision"
)

// fcmWorld is bab with the fleet home, shop placed on it, and a deployment
// key whose private half the test holds (depPriv), so a test can prove a
// value does NOT open with it.
type fcmWorld struct {
	fx      *consoleFixture
	token   string // paul, the owner, on every operator list
	fleet   skFleetKey
	depPriv string
}

// fcmFleetShop builds the world; withKey registers home's key through the
// key door before shop is placed.
func fcmFleetShop(t *testing.T, code string, withKey bool) *fcmWorld {
	t.Helper()
	fx, token, _ := fskFixture(t, code)
	dep := skNewKey(t)
	fx.srv.cfg.SecretsPub = dep.pub
	k := skNewKey(t)
	if withKey {
		skRegister(t, fx, token, "home", k)
	}
	fskPlaceShop(t, fx, token, "home")
	appconfig.SetBoundSealing(false)
	t.Cleanup(func() { appconfig.SetBoundSealing(false) })
	return &fcmWorld{fx: fx, token: token, fleet: k, depPriv: dep.priv}
}

// armStore wires an in-memory store backend with paul as its operator and
// declares each app's store.
func (w *fcmWorld) armStore(t *testing.T, apps ...string) *objstore.MemProvisioner {
	t.Helper()
	fake := objstore.NewMemProvisioner("eu-west-1")
	w.fx.srv.cfg.StoreProvisioner = fake
	w.fx.srv.cfg.StoreDeployment = objstore.Deployment{Backend: "mem", Region: "eu-west-1", BucketPrefix: "carlos-"}
	w.fx.srv.cfg.StoreOperators = []string{"paul@keymail.dev"}
	for _, app := range apps {
		if status, out := postJSON(t, storeURL(w.fx, app), map[string]any{}, w.token); status != http.StatusOK {
			t.Fatalf("declare %s's store = %d %v", app, status, out)
		}
	}
	return fake
}

// open opens v for bab/app with a base64 private key.
func (w *fcmWorld) open(t *testing.T, priv, app string, v appconfig.Var) (string, error) {
	t.Helper()
	pk, err := appconfig.ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := appconfig.Open(pk, appconfig.Binding{Account: w.fx.sqid, App: app}, v.Envelope)
	return string(plain), err
}

// sealedToFleet asserts v is sealed to home's key: it says so, it is v2,
// home's private key opens it and the deployment's does not. Returns the
// plaintext.
func (w *fcmWorld) sealedToFleet(t *testing.T, name string, v appconfig.Var) string {
	t.Helper()
	if v.Kind != "secret" || v.Envelope == "" {
		t.Fatalf("%s = %+v, want a sealed secret", name, v)
	}
	if v.SealedTo != w.fleet.fp {
		t.Fatalf("%s sealed_to = %q, want home's %q", name, v.SealedTo, w.fleet.fp)
	}
	if !appconfig.EnvelopeBound(v.Envelope) {
		t.Fatalf("%s is a v1 envelope; fleet-key envelopes are always v2", name)
	}
	plain, err := w.open(t, w.fleet.priv, "shop", v)
	if err != nil {
		t.Fatalf("home's private key does not open %s: %v", name, err)
	}
	if _, err := w.open(t, w.depPriv, "shop", v); err == nil {
		t.Fatalf("the deployment's private key opens %s, which shop's boxes must hold alone", name)
	}
	return plain
}

func TestStoreGrantOnKeylessFleetRefusesBeforeBackend(t *testing.T) {
	w := fcmFleetShop(t, "code-fcm-store-keyless", false)
	fake := w.armStore(t, "shop")
	want := fmt.Sprintf("home has no secrets key, so the console cannot deliver a store credential to %s and will not mint one. run carlos fleets secrets-key home <pubkey>", "shop")

	for _, verb := range []string{"/grant", "/rotate"} {
		status, out := postJSON(t, storeURL(w.fx, "shop")+verb, map[string]any{}, w.token)
		if status != http.StatusConflict || out["error"] != want {
			t.Fatalf("store %s on a keyless fleet = %d %v, want 409 %q", verb, status, out, want)
		}
	}
	untouched(t, fake, "a grant on a keyless fleet")
	if rec := storedRecord(t, w.fx, "shop"); rec == nil || rec.Grant != nil || rec.Provisioned != nil {
		t.Fatalf("a refused grant wrote the record: %+v", rec)
	}
	if v, ok := appVars(t, w.fx, "shop")[objstore.DefaultEnvPrefix+"_SECRET_KEY"]; ok {
		t.Fatalf("a refused grant delivered a secret: %+v", v)
	}
}

func TestStoreGrantOnFleetSealsToTheFleetKey(t *testing.T) {
	w := fcmFleetShop(t, "code-fcm-store-fleet", true)
	fake := w.armStore(t, "shop")
	if status, out := postJSON(t, storeURL(w.fx, "shop")+"/grant", map[string]any{}, w.token); status != http.StatusOK {
		t.Fatalf("grant = %d %v", status, out)
	}
	rec := storedRecord(t, w.fx, "shop")
	if rec == nil || rec.Provisioned == nil {
		t.Fatalf("store record = %+v, want provisioned", rec)
	}
	vars := appVars(t, w.fx, "shop")
	_, _, _, accessName, secretName := objstore.EnvNames(rec.Declared.EnvPrefix)
	secret := w.sealedToFleet(t, secretName, vars[secretName])
	keyID := w.sealedToFleet(t, accessName, vars[accessName])
	if keyID != rec.Provisioned.KeyID {
		t.Fatalf("delivered access key = %q, want the minted %q", keyID, rec.Provisioned.KeyID)
	}
	if u, ok := fake.Users[rec.Provisioned.IAMUser]; !ok || u.Keys[keyID] != secret {
		t.Fatalf("delivered secret is not the backend's minted secret for %s", keyID)
	}

	// A rotation reseals with the same key.
	if status, out := postJSON(t, storeURL(w.fx, "shop")+"/rotate", map[string]any{}, w.token); status != http.StatusOK {
		t.Fatalf("rotate = %d %v", status, out)
	}
	w.sealedToFleet(t, secretName+" after rotate", appVars(t, w.fx, "shop")[secretName])
}

// fcmArmMail wires an in-memory mail backend and walks shop to a verified
// platform domain, everything short of enable.
func (w *fcmWorld) fcmArmMail(t *testing.T) *mail.MemProvisioner {
	t.Helper()
	fake := mail.NewMemProvisioner("1")
	w.fx.srv.cfg.MailProvisioner = fake
	w.fx.srv.cfg.DNSWriter = dnsrec.NewMemWriter()
	w.fx.srv.cfg.MailDeployment = mail.Deployment{Region: "eu-west-1", PlatformSuffix: "oncarlos.com"}
	w.fx.srv.cfg.MailOperators = []string{"paul@keymail.dev"}
	domain := "shop." + w.fx.sqid + ".oncarlos.com"
	declareEmail(t, w.fx, w.token, "shop", "hello@"+domain)
	fake.StatusOnEnsure = mail.Status{DKIM: "SUCCESS", MailFrom: "SUCCESS", Sending: "SUCCESS"}
	ensureEmailDomain(t, w.fx, w.token, "shop", domain)
	verifyEmailDomain(t, w.fx, w.token, "shop", domain)
	return fake
}

func TestMailEnableOnFleetSealsToTheFleetKey(t *testing.T) {
	w := fcmFleetShop(t, "code-fcm-mail-fleet", true)
	w.fcmArmMail(t)
	enableEmail(t, w.fx, w.token, "shop")
	_, _, userName, passName, _ := mail.EnvNames(mail.DefaultEnvPrefix)
	vars := appVars(t, w.fx, "shop")
	if vars[userName].Value == "" {
		t.Fatalf("no %s delivered: %v", userName, vars)
	}
	w.sealedToFleet(t, passName, vars[passName])

	if status, out := postJSON(t, emailURL(w.fx, "shop")+"/rotate", map[string]any{}, w.token); status != http.StatusOK {
		t.Fatalf("rotate = %d %v", status, out)
	}
	w.sealedToFleet(t, passName+" after rotate", appVars(t, w.fx, "shop")[passName])
}

func TestMailEnableOnKeylessFleetRefusesBeforeBackend(t *testing.T) {
	w := fcmFleetShop(t, "code-fcm-mail-keyless", false)
	fake := w.fcmArmMail(t)
	want := fmt.Sprintf("home has no secrets key, so the console cannot deliver an email credential to %s and will not enable sending. run carlos fleets secrets-key home <pubkey>", "shop")
	for _, verb := range []string{"/enable", "/rotate"} {
		status, out := postJSON(t, emailURL(w.fx, "shop")+verb, map[string]any{}, w.token)
		if status != http.StatusConflict || out["error"] != want {
			t.Fatalf("email %s on a keyless fleet = %d %v, want 409 %q", verb, status, out, want)
		}
	}
	if len(fake.Users) != 0 {
		t.Fatalf("a refused enable touched the backend: users %v", fake.Users)
	}
	rec, _, err := mail.Get(context.Background(), w.fx.rel, w.fx.sqid, "shop")
	if err != nil || rec == nil || rec.Provisioned != nil || rec.Grant != nil {
		t.Fatalf("a refused enable wrote the record: %+v %v", rec, err)
	}
}

// TestWebhookRotateUsesEachAppsKey: one rotation pass over a platform app
// (cart) and a fleet app (shop). Its targets carry the account's sqid only;
// each app's callback secret must be sealed to its own boxes' key.
func TestWebhookRotateUsesEachAppsKey(t *testing.T) {
	w := fcmFleetShop(t, "code-fcm-webhook", true)
	if _, err := w.fx.st.CreateAppIn(OpsAccountID, "cart", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	w.armStore(t, "shop", "cart")
	w.fx.srv.cfg.CallbackSigner = callbackTestSigner(t, testWebhookMaster, "")
	w.fx.srv.cfg.StoreScanner = objstore.NewMemScanner()
	enableDeploymentScanning(t, w.fx)
	for _, app := range []string{"shop", "cart"} {
		if status, out := postJSON(t, storeURL(w.fx, app)+"/grant", map[string]any{}, w.token); status != http.StatusOK {
			t.Fatalf("grant %s = %d %v", app, status, out)
		}
		grantScanning(t, w.fx, w.token, app)
	}

	w.fx.srv.cfg.CallbackSigner = callbackTestSigner(t, "replacement-master", testWebhookMaster)
	status, out := postJSON(t, w.fx.ts.URL+"/api/cli/system/antivirus/rotate-webhook-key", map[string]any{}, w.token)
	if status != http.StatusOK || out["rotated"] != float64(2) || out["remaining"] != float64(0) {
		t.Fatalf("rotate = %d %v, want both apps rotated", status, out)
	}
	name := objstore.DefaultEnvPrefix + "_SCAN_CALLBACK_SECRET"
	depFP, err := appconfig.PublicFingerprint(w.fx.srv.cfg.SecretsPub)
	if err != nil {
		t.Fatal(err)
	}
	for _, app := range []string{"shop", "cart"} {
		rec := storedRecord(t, w.fx, app)
		want := string(w.fx.srv.cfg.CallbackSigner.DerivedKey(w.fx.sqid, app, rec.Scanning.WebhookGen))
		v := appVars(t, w.fx, app)[name]
		var got string
		if app == "shop" {
			got = w.sealedToFleet(t, "shop's "+name, v)
		} else {
			dep, err := w.open(t, w.depPriv, "cart", v)
			if err != nil {
				t.Fatalf("the deployment key does not open cart's %s: %v", name, err)
			}
			if _, err := w.open(t, w.fleet.priv, "cart", v); err == nil {
				t.Fatalf("home's key opens cart's %s", name)
			}
			if v.SealedTo != depFP {
				t.Fatalf("cart's sealed_to = %q, want the deployment's %q", v.SealedTo, depFP)
			}
			got = dep
		}
		if got != want {
			t.Fatalf("%s's callback secret = %q, want the replacement master's %q", app, got, want)
		}
	}
}

// fcmWithin runs do and fails the test if it has not returned within five
// seconds: a door that takes the account lock twice never returns. It
// prints and exits the test binary rather than calling t.Fatal or
// panicking: either runs the fixture's cleanup, which closes a server
// whose handler is stuck forever, and the run would hang until the package
// timeout with the message never printed.
func fcmWithin(t *testing.T, what string, do func() (int, string)) (int, string) {
	t.Helper()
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
		return a.status, a.body
	case <-time.After(5 * time.Second):
		fmt.Fprintf(os.Stderr, "--- FAIL: %s: %s did not answer within 5s: the account lock is taken twice\n", t.Name(), what)
		os.Exit(1)
		return 0, ""
	}
}

// fcmPlans turns the plan catalog on or off: on, the create doors hold the
// account lock (planLock) through what they seal.
func fcmPlans(t *testing.T, fx *consoleFixture, on bool) {
	t.Helper()
	if on {
		fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	} else {
		fx.srv.cfg.PlanCatalog = nil
	}
}

func TestAppCreateAdoptingFleetAppDoesNotDeadlock(t *testing.T) {
	for _, plansOn := range []bool{false, true} {
		t.Run(fmt.Sprintf("plans=%v", plansOn), func(t *testing.T) {
			fx, token, _ := fskFixture(t, fmt.Sprintf("code-fcm-adopt-%v", plansOn))
			k := skNewKey(t)
			skRegister(t, fx, token, "home", k)
			fcmPlans(t, fx, plansOn)
			// Objects already under bab/shop's prefix, with a value sealed to
			// the fleet's key: the create adopts them (a value sealed to any
			// other key is refused, §5.5).
			fskSetSecrets(t, fx, map[string]appconfig.Var{"API_KEY": fskSeal(t, fx, k.fp)})
			status, body := fcmWithin(t, "app create", func() (int, string) {
				s, _, b := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/new", token, `{"name":"shop","place":"fleet/home"}`)
				return s, b
			})
			if status != http.StatusOK && status != http.StatusCreated {
				t.Fatalf("adopting create = %d %s", status, body)
			}
		})
	}
}

func TestInstanceCreatePrivateStoreOnFleetDoesNotDeadlock(t *testing.T) {
	for _, plansOn := range []bool{false, true} {
		t.Run(fmt.Sprintf("plans=%v", plansOn), func(t *testing.T) {
			w := fcmFleetShop(t, fmt.Sprintf("code-fcm-instance-%v", plansOn), true)
			w.armStore(t)
			approveStoreAccount(t, w.fx, "operator@keymail.dev")
			enableInstances(t, w.fx, "shop", provision.Manifest{Schema: 1, App: "shop", Domain: "shop.example.com",
				Pool: "shop", Channel: "stable", Regions: []string{"ie"}, Seed: []string{"seed"}, PrivateStorage: true})
			fcmPlans(t, w.fx, plansOn)
			status, body := fcmWithin(t, "instance create", func() (int, string) {
				s, _, b := rawReq(t, http.MethodPost, instancesURL(w.fx, w.fx.sqid, "shop"), w.token, `{"host":"a.shop.example.com","region":"ie"}`)
				return s, b
			})
			if status != http.StatusCreated {
				t.Fatalf("instance create = %d %s", status, body)
			}
			_, _, _, _, secretName := objstore.EnvNames(objstore.DefaultEnvPrefix)
			m, err := appconfig.LoadEnvironment(context.Background(), w.fx.rel, w.fx.sqid, "shop", "a")
			if err != nil {
				t.Fatal(err)
			}
			w.sealedToFleet(t, "the instance store's "+secretName, m.Vars[secretName])
		})
	}
}

func TestTeamEnvironmentCreateOnFleetDoesNotDeadlock(t *testing.T) {
	for _, plansOn := range []bool{false, true} {
		for _, withSecret := range []bool{false, true} {
			t.Run(fmt.Sprintf("plans=%v,secret=%v", plansOn, withSecret), func(t *testing.T) {
				w := fcmFleetShop(t, fmt.Sprintf("code-fcm-team-%v-%v", plansOn, withSecret), true)
				w.fcmArmMail(t)
				enableEmail(t, w.fx, w.token, "shop")
				fcmPlans(t, w.fx, plansOn)
				team := teamToken(t, w.fx.st, OpsAccountID, "alta-shop", "shop", "alta")
				set := map[string]any{"TEAM_ONLY": map[string]string{"kind": "env", "value": "1"}}
				if withSecret {
					set["TEAM_SECRET"] = map[string]string{"kind": "secret", "envelope": skSeal(t, w.fx, w.fleet.pub, true), "sealed_to": w.fleet.fp}
				}
				status, body := fcmWithin(t, "team environment create", func() (int, string) {
					s, _, b := rawReq(t, http.MethodPut, configURL(w.fx, "shop"), team, string(mustJSON(t, map[string]any{"environment": "crew", "set": set})))
					return s, b
				})
				if status != http.StatusOK {
					t.Fatalf("team PUT into a new environment = %d %s", status, body)
				}
				m, err := appconfig.LoadEnvironment(context.Background(), w.fx.rel, w.fx.sqid, "shop", "crew")
				if err != nil {
					t.Fatal(err)
				}
				_, _, _, passName, _ := mail.EnvNames(mail.DefaultEnvPrefix)
				w.sealedToFleet(t, "the environment's "+passName, m.Vars[passName])
			})
		}
	}
}

// consoleTestSealer is the sealer a test hands a walk or a delivery helper
// directly: pub for acct/app, bound as the deployment switch says, which
// is what those took before they took a sealer.
func consoleTestSealer(pub *ecdh.PublicKey, acct, app string) appconfig.Sealer {
	return appconfig.NewSealer(pub, appconfig.Binding{Account: acct, App: app}, appconfig.BoundSealing())
}
