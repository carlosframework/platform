package console

// The relay, plan storage and the scan recovery doors for an app on a fleet
// (fleet secrets key spec §5.2, §5.2.1; plan Task 6b). What these pin, in
// the order they would hurt if lost: a relay key for a fleet app is sealed
// to its fleet's key, on enable, on a rotation, on the reconcile and in each
// owned environment, never to the deployment key; a relay enable on a
// keyless fleet writes nothing; the reconcile re-seals an envelope sealed to
// a key the app's boxes do not hold, and leaves a platform app's legacy
// envelope alone; plan storage denies a keyless fleet app's healthy store
// without minting, skips one whose regrant would mint and converges it once
// its key can be chosen; and an operator can always turn scanning or its
// enforcement off, keyless fleet or not, unless doing so would mint.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/relay"
	"github.com/carlosframework/platform/internal/release"
)

// fsrRelayWorld is fcmFleetShop (bab, home, shop placed on it, the
// deployment key) with the relay armed: one region, a staged master and the
// writer lease held. armRelay is not used: it replaces the deployment key.
func fsrRelayWorld(t *testing.T, code string, withKey bool) *fcmWorld {
	t.Helper()
	w := fcmFleetShop(t, code, withKey)
	w.fx.srv.cfg.RelayRegions = []string{"eu-west-1"}
	w.fx.srv.cfg.PlatformDomain = "oncarlos.com"
	t.Setenv(relayMastersEnv("eu-west-1"), "k1:"+relayTestMaster(1))
	if err := w.fx.srv.relayAcquire(context.Background()); err != nil {
		t.Fatalf("acquire the writer lease: %v", err)
	}
	return w
}

// fsrCart adds cart, an app placed nowhere, to bab.
func fsrCart(t *testing.T, w *fcmWorld) {
	t.Helper()
	if _, err := w.fx.st.CreateAppIn(OpsAccountID, "cart", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
}

// fsrEnableRelay is `carlos relay enable` for app, through the door.
func fsrEnableRelay(t *testing.T, w *fcmWorld, app string) {
	t.Helper()
	if status, out := postJSON(t, relayURL(w.fx, app), map[string]any{}, w.token); status != http.StatusOK {
		t.Fatalf("relay enable %s = %d %v", app, status, out)
	}
}

// fsrOwnedEnv makes env an environment of shop owned by the team scope
// alta, the state a team's first write leaves.
func fsrOwnedEnv(t *testing.T, w *fcmWorld, app, env string) {
	t.Helper()
	if _, err := appconfig.ApplyEnvironmentOwned(context.Background(), w.fx.rel, w.fx.sqid, app, env, "alta",
		map[string]appconfig.Var{"TEAM_ONLY": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
}

// fsrEnvVars is env's bundle of app.
func fsrEnvVars(t *testing.T, w *fcmWorld, app, env string) map[string]appconfig.Var {
	t.Helper()
	m, err := appconfig.LoadEnvironment(context.Background(), w.fx.rel, w.fx.sqid, app, env)
	if err != nil {
		t.Fatal(err)
	}
	return m.Vars
}

// sealedToDeployment asserts v is sealed to the deployment key and opens
// with it alone, for bab/app. Returns the plaintext.
func (w *fcmWorld) sealedToDeployment(t *testing.T, app, name string, v appconfig.Var) string {
	t.Helper()
	depFP, err := appconfig.PublicFingerprint(w.fx.srv.cfg.SecretsPub)
	if err != nil {
		t.Fatal(err)
	}
	if v.SealedTo != depFP {
		t.Fatalf("%s sealed_to = %q, want the deployment's %q", name, v.SealedTo, depFP)
	}
	plain, err := w.open(t, w.depPriv, app, v)
	if err != nil {
		t.Fatalf("the deployment key does not open %s: %v", name, err)
	}
	if _, err := w.open(t, w.fleet.priv, app, v); err == nil {
		t.Fatalf("home's key opens %s", name)
	}
	return plain
}

// TestRelayApplyOnFleet: enabling the relay for shop, on home with its key
// registered, seals the app's CARLOS_RELAY and each owned environment's to
// home's key; the record's digest is the envelope's.
func TestRelayApplyOnFleet(t *testing.T) {
	w := fsrRelayWorld(t, "code-fsr-apply", true)
	fsrOwnedEnv(t, w, "shop", "crew")
	fsrEnableRelay(t, w, "shop")

	v := appVars(t, w.fx, "shop")[relayVar]
	app := w.sealedToFleet(t, "shop's "+relayVar, v)
	env := w.sealedToFleet(t, "crew's "+relayVar, fsrEnvVars(t, w, "shop", "crew")[relayVar])
	if app == env {
		t.Fatal("the environment's relay config is the app's")
	}
	rec := relayRecord(t, w.fx, "shop")
	if rec == nil || rec.IssuedDigest != relayEnvelopeDigest(v.Envelope) || rec.Environments["crew"] == nil {
		t.Fatalf("relay record = %+v, want the delivered envelope's digest and crew's identity", rec)
	}
}

// TestRelayEnableOnFleetWithNoDeploymentKey: a console with no
// CARLOS_SECRETS_PUBKEY still serves a fleet app whose fleet has a key, and
// still refuses a platform app with the relay's own answer.
func TestRelayEnableOnFleetWithNoDeploymentKey(t *testing.T) {
	w := fsrRelayWorld(t, "code-fsr-nodep", true)
	fsrCart(t, w)
	w.fx.srv.cfg.SecretsPub = ""

	fsrEnableRelay(t, w, "shop")
	w.sealedToFleet(t, "shop's "+relayVar, appVars(t, w.fx, "shop")[relayVar])

	status, out := postJSON(t, relayURL(w.fx, "cart"), map[string]any{}, w.token)
	if status != http.StatusServiceUnavailable || out["error"] != errRelayNoSealKey.Error() {
		t.Fatalf("relay enable for a platform app with no deployment key = %d %v, want 503 %q", status, out, errRelayNoSealKey)
	}
	if rec := relayRecord(t, w.fx, "cart"); rec != nil {
		t.Fatalf("a refused enable wrote cart's record: %+v", rec)
	}
}

// TestRelayEnableOnKeylessFleetRefusesBeforeMutation: home has no key, so
// the enable answers FSK-C46 and writes no record, no config and no
// aggregate entry.
func TestRelayEnableOnKeylessFleetRefusesBeforeMutation(t *testing.T) {
	w := fsrRelayWorld(t, "code-fsr-keyless", false)
	want := fmt.Sprintf("%s has no secrets key, so the console cannot deliver a relay key to %s and will not issue one. run carlos fleets secrets-key %s <pubkey>", "home", "shop", "home")

	status, out := postJSON(t, relayURL(w.fx, "shop"), map[string]any{}, w.token)
	if status != http.StatusConflict || out["error"] != want {
		t.Fatalf("relay enable on a keyless fleet = %d %v, want 409 %q", status, out, want)
	}
	if rec := relayRecord(t, w.fx, "shop"); rec != nil {
		t.Fatalf("a refused enable wrote the relay record: %+v", rec)
	}
	if v, ok := appVars(t, w.fx, "shop")[relayVar]; ok {
		t.Fatalf("a refused enable delivered %s: %+v", relayVar, v)
	}
	if _, ok := relayAuthority(t, w.fx).Lookup(w.fx.sqid, "shop"); ok {
		t.Fatal("a refused enable published shop in the aggregate")
	}
}

// TestRelayRotateUsesEachAppsKey: one rotation through the operator's door
// re-issues a platform app (cart) and a fleet app (shop); each new value is
// sealed to its own boxes' key.
func TestRelayRotateUsesEachAppsKey(t *testing.T) {
	w := fsrRelayWorld(t, "code-fsr-rotate", true)
	fsrCart(t, w)
	fsrEnableRelay(t, w, "shop")
	fsrEnableRelay(t, w, "cart")
	before := map[string]string{
		"shop": w.sealedToFleet(t, "shop's "+relayVar, appVars(t, w.fx, "shop")[relayVar]),
		"cart": w.sealedToDeployment(t, "cart", "cart's "+relayVar, appVars(t, w.fx, "cart")[relayVar]),
	}

	w.fx.srv.cfg.RelayOperators = []string{"paul@keymail.dev"}
	t.Setenv(relayMastersEnv("eu-west-1"), "k1:"+relayTestMaster(1)+",k2:"+relayTestMaster(2))
	seedHeartbeat(t, w.fx, "box1", "eu-west-1", time.Minute, "k1", "k2")
	status, out := postJSON(t, w.fx.ts.URL+"/api/cli/relay/rotate", map[string]any{"region": "eu-west-1"}, w.token)
	if status != http.StatusOK || out["apps"] != float64(2) {
		t.Fatalf("rotate = %d %v, want both apps re-issued", status, out)
	}
	after := map[string]string{
		"shop": w.sealedToFleet(t, "shop's "+relayVar+" after rotate", appVars(t, w.fx, "shop")[relayVar]),
		"cart": w.sealedToDeployment(t, "cart", "cart's "+relayVar+" after rotate", appVars(t, w.fx, "cart")[relayVar]),
	}
	for app := range before {
		if before[app] == after[app] {
			t.Fatalf("%s's relay config did not change on a rotation", app)
		}
	}
}

// TestRelayReconcileUsesEachAppsKey: one reconcile pass re-delivers a
// platform app's and a fleet app's missing CARLOS_RELAY, each to its own key.
func TestRelayReconcileUsesEachAppsKey(t *testing.T) {
	w := fsrRelayWorld(t, "code-fsr-reconcile", true)
	fsrCart(t, w)
	fsrEnableRelay(t, w, "shop")
	fsrEnableRelay(t, w, "cart")
	ctx := context.Background()
	for _, app := range []string{"shop", "cart"} {
		if _, err := appconfig.Apply(ctx, w.fx.rel, w.fx.sqid, app, nil, []string{relayVar}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.fx.srv.relayReconcile(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	w.sealedToFleet(t, "shop's reconciled "+relayVar, appVars(t, w.fx, "shop")[relayVar])
	w.sealedToDeployment(t, "cart", "cart's reconciled "+relayVar, appVars(t, w.fx, "cart")[relayVar])
}

// TestRelayReconcileResealsAStaleEnvelope: an envelope sealed to the
// deployment key with no sealed_to, which is what a console before fleet
// keys wrote for every app, is re-sealed to home's key for shop (app and
// owned environment), with the same plaintext. The same legacy envelope on
// cart, a platform app, is current and left alone: the rollout re-seals
// nothing that was right.
func TestRelayReconcileResealsAStaleEnvelope(t *testing.T) {
	w := fsrRelayWorld(t, "code-fsr-stale", true)
	fsrCart(t, w)
	fsrOwnedEnv(t, w, "shop", "crew")
	fsrEnableRelay(t, w, "shop")
	fsrEnableRelay(t, w, "cart")
	ctx := context.Background()
	dep, err := appconfig.ParsePublicKey(w.fx.srv.cfg.SecretsPub, "test")
	if err != nil {
		t.Fatal(err)
	}
	// legacy rewrites a delivered value as the old console wrote it: the
	// same plaintext sealed to the deployment key, no sealed_to, and the
	// record's digest moved to match, so only sealed_to tells it apart.
	legacy := func(app, env string, plain string) string {
		t.Helper()
		envelope, err := appconfig.Seal(dep, appconfig.Binding{Account: w.fx.sqid, App: app}, []byte(plain))
		if err != nil {
			t.Fatal(err)
		}
		set := map[string]appconfig.Var{relayVar: {Kind: "secret", Envelope: envelope}}
		if env == "" {
			_, err = appconfig.Apply(ctx, w.fx.rel, w.fx.sqid, app, set, nil)
		} else {
			_, err = appconfig.ApplyEnvironment(ctx, w.fx.rel, w.fx.sqid, app, env, set, nil)
		}
		if err != nil {
			t.Fatal(err)
		}
		rec, etag, err := relay.GetRecord(ctx, w.fx.rel, w.fx.sqid, app)
		if err != nil || rec == nil {
			t.Fatalf("relay record %s: %+v %v", app, rec, err)
		}
		if env == "" {
			rec.IssuedDigest = relayEnvelopeDigest(envelope)
		} else {
			rec.Environments[env].IssuedDigest = relayEnvelopeDigest(envelope)
		}
		if _, err := relay.PutRecord(ctx, w.fx.rel, w.fx.sqid, app, rec, etag); err != nil {
			t.Fatal(err)
		}
		return envelope
	}
	shopPlain := w.sealedToFleet(t, "shop's "+relayVar, appVars(t, w.fx, "shop")[relayVar])
	crewPlain := w.sealedToFleet(t, "crew's "+relayVar, fsrEnvVars(t, w, "shop", "crew")[relayVar])
	cartPlain := w.sealedToDeployment(t, "cart", "cart's "+relayVar, appVars(t, w.fx, "cart")[relayVar])
	legacy("shop", "", shopPlain)
	legacy("shop", "crew", crewPlain)
	cartLegacy := legacy("cart", "", cartPlain)

	if err := w.fx.srv.relayReconcile(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if got := w.sealedToFleet(t, "shop's resealed "+relayVar, appVars(t, w.fx, "shop")[relayVar]); got != shopPlain {
		t.Fatalf("shop's resealed relay config = %q, want the same value %q", got, shopPlain)
	}
	if got := w.sealedToFleet(t, "crew's resealed "+relayVar, fsrEnvVars(t, w, "shop", "crew")[relayVar]); got != crewPlain {
		t.Fatalf("crew's resealed relay config = %q, want the same value %q", got, crewPlain)
	}
	if v := appVars(t, w.fx, "cart")[relayVar]; v.Envelope != cartLegacy || v.SealedTo != "" {
		t.Fatalf("cart's legacy relay envelope was rewritten (%+v); it was sealed to cart's own key", v)
	}
}

// fsrLegacyShop is bab with home (its key registered when withKey), the
// deployment key, and shop's store granted while shop was placed nowhere.
// shop is then placed on home by writing the column, as an app placed
// before fleets had keys. The place door is not used: §5.5 has it refuse a
// move of an app whose sealed values home's boxes cannot open.
func fsrLegacyShop(t *testing.T, code string, withKey bool) (*fcmWorld, *objstore.MemProvisioner) {
	t.Helper()
	fx, token, _ := fskFixture(t, code)
	dep := skNewKey(t)
	fx.srv.cfg.SecretsPub = dep.pub
	k := skNewKey(t)
	if withKey {
		skRegister(t, fx, token, "home", k)
	}
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	appconfig.SetBoundSealing(false)
	t.Cleanup(func() { appconfig.SetBoundSealing(false) })
	w := &fcmWorld{fx: fx, token: token, fleet: k, depPriv: dep.priv}
	fake := w.armStore(t, "shop")
	if status, out := postJSON(t, storeURL(fx, "shop")+"/grant", map[string]any{}, token); status != http.StatusOK {
		t.Fatalf("grant shop = %d %v", status, out)
	}
	return w, fake
}

// fsrPlaceByColumn writes shop's placement as an app placed before fleets
// had keys.
func fsrPlaceByColumn(t *testing.T, w *fcmWorld, fleet string) {
	t.Helper()
	if err := w.fx.st.SetAppPlacement(OpsAccountID, "shop", "fleet/"+fleet); err != nil {
		t.Fatal(err)
	}
}

// TestPlanStorageSkipsKeylessFleet: the storage stage over shop (on a
// keyless fleet, its store's delivery broken, so its regrant would mint) and
// cart (on the platform). cart is denied; shop is left exactly as it was,
// nothing sealed or written; once home has a key, the next pass converges
// shop too.
func TestPlanStorageSkipsKeylessFleet(t *testing.T) {
	w, fake := fsrLegacyShop(t, "code-fsr-plan", false)
	fsrBreakDelivery(t, w)
	fsrCart(t, w)
	if status, out := postJSON(t, storeURL(w.fx, "cart"), map[string]any{}, w.token); status != http.StatusOK {
		t.Fatalf("declare cart's store = %d %v", status, out)
	}
	if status, out := postJSON(t, storeURL(w.fx, "cart")+"/grant", map[string]any{}, w.token); status != http.StatusOK {
		t.Fatalf("grant cart = %d %v", status, out)
	}
	fsrPlaceByColumn(t, w, "home")
	w.fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := w.fx.account(t)
	st := storageRow(acct, 2_000_000_000, 1_500_000_000, planNow.Add(-10*24*time.Hour))
	st.NoticeAt = planNow.Add(-9 * 24 * time.Hour)
	ctx := context.Background()

	if err := w.fx.srv.convergeStorageDeny(ctx, acct, st, true, planNow); err != nil {
		t.Fatalf("storage stage: %v", err)
	}
	cart := storedRecord(t, w.fx, "cart")
	if cart.WritesDenied == nil || !hasWriteDeny(t, fake.PolicyFor(cart.Provisioned.IAMUser)) {
		t.Fatalf("cart, a platform app, was not denied: %+v", cart)
	}
	shop := storedRecord(t, w.fx, "shop")
	if shop.WritesDenied != nil || shop.WritesDenyApplied != nil || hasWriteDeny(t, fake.PolicyFor(shop.Provisioned.IAMUser)) {
		t.Fatalf("shop, on a keyless fleet, was converged: %+v", shop)
	}

	skRegister(t, w.fx, w.token, "home", w.fleet)
	if err := w.fx.srv.convergeStorageDeny(ctx, acct, st, true, planNow.Add(time.Hour)); err != nil {
		t.Fatalf("storage stage after the key: %v", err)
	}
	shop = storedRecord(t, w.fx, "shop")
	if shop.WritesDenied == nil || shop.WritesDenyApplied == nil || !*shop.WritesDenyApplied || !hasWriteDeny(t, fake.PolicyFor(shop.Provisioned.IAMUser)) {
		t.Fatalf("shop was not converged on the pass after its fleet got a key: %+v", shop)
	}
}

// TestPlanStorageDeniesKeylessFleetStoreWithoutMinting: shop's store was
// granted before shop was placed on keyless home, and its delivery is
// whole, so the regrant that writes the deny mints and seals nothing and
// needs no key: the storage stage denies it, and lifts the deny once usage
// is back under, with the delivered credential untouched both times. A
// store that existed before its fleet escapes enforcement no longer.
func TestPlanStorageDeniesKeylessFleetStoreWithoutMinting(t *testing.T) {
	w, fake := fsrLegacyShop(t, "code-fsr-plan-healthy", false)
	fsrPlaceByColumn(t, w, "home")
	w.fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := w.fx.account(t)
	_, _, _, accessName, secretName := objstore.EnvNames(objstore.DefaultEnvPrefix)
	before := appVars(t, w.fx, "shop")
	keyID := storedRecord(t, w.fx, "shop").Provisioned.KeyID
	untouched := func(when string) {
		t.Helper()
		after := appVars(t, w.fx, "shop")
		if after[secretName].Envelope != before[secretName].Envelope || after[accessName] != before[accessName] {
			t.Fatalf("%s: shop's delivered credential changed, so the regrant minted", when)
		}
		if id := storedRecord(t, w.fx, "shop").Provisioned.KeyID; id != keyID {
			t.Fatalf("%s: shop's access key is %q, was %q", when, id, keyID)
		}
	}
	ctx := context.Background()
	st := storageRow(acct, 2_000_000_000, 1_500_000_000, planNow.Add(-10*24*time.Hour))
	st.NoticeAt = planNow.Add(-9 * 24 * time.Hour)
	if err := w.fx.srv.convergeStorageDeny(ctx, acct, st, true, planNow); err != nil {
		t.Fatalf("storage stage: %v", err)
	}
	shop := storedRecord(t, w.fx, "shop")
	if shop.WritesDenied == nil || shop.WritesDenyApplied == nil || !*shop.WritesDenyApplied || !hasWriteDeny(t, fake.PolicyFor(shop.Provisioned.IAMUser)) {
		t.Fatalf("shop, on a keyless fleet with a healthy store, was not denied: %+v", shop)
	}
	untouched("the deny")

	under := storageRow(acct, 500_000_000, 1_500_000_000, planNow)
	if err := w.fx.srv.convergeStorageDeny(ctx, acct, under, true, planNow.Add(time.Hour)); err != nil {
		t.Fatalf("storage stage, back under: %v", err)
	}
	shop = storedRecord(t, w.fx, "shop")
	if shop.WritesDenied != nil || hasWriteDeny(t, fake.PolicyFor(shop.Provisioned.IAMUser)) {
		t.Fatalf("shop's deny was not lifted: %+v", shop)
	}
	untouched("the lift")
}

// fsrScanEnforcing is fsrLegacyShop with scanning granted and enforcing on
// shop's store, and shop then placed on keyless home.
func fsrScanEnforcing(t *testing.T, code string) (*fcmWorld, *objstore.MemProvisioner) {
	t.Helper()
	w, fake := fsrLegacyShop(t, code, false)
	w.fx.srv.cfg.CallbackSigner = callbackTestSigner(t, testWebhookMaster, "")
	w.fx.srv.cfg.StoreScanner = objstore.NewMemScanner()
	enableDeploymentScanning(t, w.fx)
	grantScanning(t, w.fx, w.token, "shop")
	if status, out := postJSON(t, scanURL(w.fx, "shop")+"/enforce", map[string]any{"on": true}, w.token); status != http.StatusOK {
		t.Fatalf("enforce on = %d %v", status, out)
	}
	fsrPlaceByColumn(t, w, "home")
	return w, fake
}

const fsrEnforcementDeny = "s3:ExistingObjectTag"

// fsrBreakDelivery removes shop's delivered store secret, so the next grant
// has to mint and seal a new key.
func fsrBreakDelivery(t *testing.T, w *fcmWorld) {
	t.Helper()
	_, _, _, _, secretName := objstore.EnvNames(objstore.DefaultEnvPrefix)
	if _, err := appconfig.Apply(context.Background(), w.fx.rel, w.fx.sqid, "shop", nil, []string{secretName}); err != nil {
		t.Fatal(err)
	}
}

// TestScanRevokeOnKeylessFleet: revoking scanning re-mints nothing on a
// healthy store, so it needs no key and works on a keyless fleet: the
// record is cleared and the policy's Deny comes out. With the store's
// delivery broken the regrant would mint, so the door refuses with FSK-C44
// before it clears anything.
func TestScanRevokeOnKeylessFleet(t *testing.T) {
	w, fake := fsrScanEnforcing(t, "code-fsr-scan-revoke")
	user := storedRecord(t, w.fx, "shop").Provisioned.IAMUser

	broken, _ := fsrScanEnforcing(t, "code-fsr-scan-revoke-broken")
	fsrBreakDelivery(t, broken)
	want := "home has no secrets key, so the console cannot deliver a store credential to shop and will not mint one. run carlos fleets secrets-key home <pubkey>"
	status, out := postJSON(t, scanURL(broken.fx, "shop")+"/revoke", map[string]any{}, broken.token)
	if status != http.StatusConflict || out["error"] != want {
		t.Fatalf("revoke that would mint, on a keyless fleet = %d %v, want 409 %q", status, out, want)
	}
	if rec := storedRecord(t, broken.fx, "shop"); rec.Scanning == nil || rec.Scanning.Enabled == nil || rec.Scanning.Enforce == nil {
		t.Fatalf("a refused revoke cleared the record: %+v", rec.Scanning)
	}

	status, out = postJSON(t, scanURL(w.fx, "shop")+"/revoke", map[string]any{}, w.token)
	if status != http.StatusOK {
		t.Fatalf("revoke on a keyless fleet = %d %v, want 200", status, out)
	}
	if rec := storedRecord(t, w.fx, "shop"); rec.Scanning != nil && (rec.Scanning.Enabled != nil || rec.Scanning.Enforce != nil) {
		t.Fatalf("revoke left scanning recorded: %+v", rec.Scanning)
	}
	if strings.Contains(fake.PolicyFor(user), fsrEnforcementDeny) {
		t.Fatalf("revoke left the enforcement deny in the policy:\n%s", fake.PolicyFor(user))
	}
}

// TestScanEnforceOffOnKeylessFleet: the same for `scan enforce off`.
func TestScanEnforceOffOnKeylessFleet(t *testing.T) {
	w, fake := fsrScanEnforcing(t, "code-fsr-scan-enforce")
	user := storedRecord(t, w.fx, "shop").Provisioned.IAMUser

	broken, _ := fsrScanEnforcing(t, "code-fsr-scan-enforce-broken")
	fsrBreakDelivery(t, broken)
	want := "home has no secrets key, so the console cannot deliver a store credential to shop and will not mint one. run carlos fleets secrets-key home <pubkey>"
	status, out := postJSON(t, scanURL(broken.fx, "shop")+"/enforce", map[string]any{"on": false}, broken.token)
	if status != http.StatusConflict || out["error"] != want {
		t.Fatalf("enforce off that would mint, on a keyless fleet = %d %v, want 409 %q", status, out, want)
	}
	if rec := storedRecord(t, broken.fx, "shop"); rec.Scanning == nil || rec.Scanning.Enforce == nil {
		t.Fatalf("a refused enforce off cleared the record: %+v", rec.Scanning)
	}

	status, out = postJSON(t, scanURL(w.fx, "shop")+"/enforce", map[string]any{"on": false}, w.token)
	if status != http.StatusOK {
		t.Fatalf("enforce off on a keyless fleet = %d %v, want 200", status, out)
	}
	if rec := storedRecord(t, w.fx, "shop"); rec.Scanning == nil || rec.Scanning.Enforce != nil {
		t.Fatalf("enforce off left the deny on the record: %+v", rec.Scanning)
	}
	if strings.Contains(fake.PolicyFor(user), fsrEnforcementDeny) {
		t.Fatalf("enforce off left the enforcement deny in the policy:\n%s", fake.PolicyFor(user))
	}
}

// TestTeamEnvironmentRelayOnFleetDoesNotDeadlock: a team's first write into
// a new environment of shop, with the relay enabled, runs the relay's
// environment hook under the config PUT's account lock. The hook takes no
// lock of its own, so the PUT answers, and the environment's identity is
// sealed to home's key.
func TestTeamEnvironmentRelayOnFleetDoesNotDeadlock(t *testing.T) {
	for _, plansOn := range []bool{false, true} {
		t.Run(fmt.Sprintf("plans=%v", plansOn), func(t *testing.T) {
			w := fsrRelayWorld(t, fmt.Sprintf("code-fsr-team-relay-%v", plansOn), true)
			fsrEnableRelay(t, w, "shop")
			fcmPlans(t, w.fx, plansOn)
			team := teamToken(t, w.fx.st, OpsAccountID, "alta-shop", "shop", "alta")
			set := map[string]any{"TEAM_ONLY": map[string]string{"kind": "env", "value": "1"}}
			status, body := fcmWithin(t, "team environment create", func() (int, string) {
				s, _, b := rawReq(t, http.MethodPut, configURL(w.fx, "shop"), team, string(mustJSON(t, map[string]any{"environment": "crew", "set": set})))
				return s, b
			})
			if status != http.StatusOK {
				t.Fatalf("team PUT into a new environment = %d %s", status, body)
			}
			w.sealedToFleet(t, "crew's "+relayVar, fsrEnvVars(t, w, "shop", "crew")[relayVar])
		})
	}
}

// fsrRunJob runs pass as a job named name and returns its recorded status:
// what the job page, and so monitoring, sees of the pass.
func fsrRunJob(t *testing.T, fx *consoleFixture, name string, pass func(context.Context) error) JobStatus {
	t.Helper()
	_ = fx.srv.jobs.Run(context.Background(), name, pass)
	st, ok := jobStatusOf(fx.srv, name)
	if !ok {
		t.Fatalf("no status recorded for %s", name)
	}
	return st
}

// fsrSealKeyBreaks are the ways a background walk can fail to choose shop's
// key, other than the expected states: a registry it cannot open (a read
// error) and a placement naming a fleet that is not the account's
// (errFleetNotOwned, a tenancy anomaly). Each runs on a world whose shop is
// placed on home, keyed.
var fsrSealKeyBreaks = []struct {
	name    string
	breakIt func(t *testing.T, w *fcmWorld)
}{
	{"registry read error", func(t *testing.T, w *fcmWorld) {
		w.fx.srv.cfg.Registry = filepath.Join(t.TempDir(), "missing", "registry.db")
	}},
	{"fleet not owned", func(t *testing.T, w *fcmWorld) { fsrPlaceByColumn(t, w, "nowhere") }},
}

// TestPlanStorageReportsSealKeyFailures: the storage stage skips quietly
// only for an app whose key is absent by design (here a keyless fleet); a
// read error or a placement on a fleet not the account's fails the job, as
// it did before fleet keys, and still writes nothing for the app.
func TestPlanStorageReportsSealKeyFailures(t *testing.T) {
	run := func(t *testing.T, w *fcmWorld) JobStatus {
		t.Helper()
		w.fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
		acct := w.fx.account(t)
		st := storageRow(acct, 2_000_000_000, 1_500_000_000, planNow.Add(-10*24*time.Hour))
		st.NoticeAt = planNow.Add(-9 * 24 * time.Hour)
		return fsrRunJob(t, w.fx, "plan-storage-test", func(ctx context.Context) error {
			return w.fx.srv.convergeStorageDeny(ctx, acct, st, true, planNow)
		})
	}
	t.Run("keyless fleet is skipped quietly", func(t *testing.T) {
		w, _ := fsrLegacyShop(t, "code-fsr-plan-quiet", false)
		fsrPlaceByColumn(t, w, "home")
		if st := run(t, w); st.State == JobFailed {
			t.Fatalf("a keyless fleet failed the job: %+v", st)
		}
	})
	for _, b := range fsrSealKeyBreaks {
		t.Run(b.name, func(t *testing.T) {
			w, _ := fsrLegacyShop(t, "code-fsr-plan-"+strings.ReplaceAll(b.name, " ", "-"), true)
			fsrPlaceByColumn(t, w, "home")
			b.breakIt(t, w)
			st := run(t, w)
			if st.State != JobFailed || !strings.Contains(st.Err, "shop") {
				t.Fatalf("job after %s = %+v, want Failed naming shop", b.name, st)
			}
			if rec := storedRecord(t, w.fx, "shop"); rec.WritesDenied != nil {
				t.Fatalf("shop was converged without a key: %+v", rec)
			}
		})
	}
}

// fsrRelayPlatformShop is bab with home (keyless unless withKey), the
// deployment key and the relay armed, and shop's relay enabled while shop
// was placed nowhere. The caller then places shop by the column.
func fsrRelayPlatformShop(t *testing.T, code string, withKey bool) *fcmWorld {
	t.Helper()
	fx, token, _ := fskFixture(t, code)
	dep := skNewKey(t)
	fx.srv.cfg.SecretsPub = dep.pub
	k := skNewKey(t)
	if withKey {
		skRegister(t, fx, token, "home", k)
	}
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	appconfig.SetBoundSealing(false)
	t.Cleanup(func() { appconfig.SetBoundSealing(false) })
	fx.srv.cfg.RelayRegions = []string{"eu-west-1"}
	fx.srv.cfg.PlatformDomain = "oncarlos.com"
	t.Setenv(relayMastersEnv("eu-west-1"), "k1:"+relayTestMaster(1))
	if err := fx.srv.relayAcquire(context.Background()); err != nil {
		t.Fatalf("acquire the writer lease: %v", err)
	}
	w := &fcmWorld{fx: fx, token: token, fleet: k, depPriv: dep.priv}
	fsrEnableRelay(t, w, "shop")
	return w
}

// TestRelayReconcileReportsSealKeyFailures: the reconcile skips quietly only
// for an app whose key is absent by design (a keyless fleet: nothing
// written, the job OK); a read error or a placement on a fleet not the
// account's fails the job, and the app's envelope is left as it was.
func TestRelayReconcileReportsSealKeyFailures(t *testing.T) {
	reconcile := func(t *testing.T, w *fcmWorld) JobStatus {
		t.Helper()
		return fsrRunJob(t, w.fx, "relay-reconcile-test", w.fx.srv.relayReconcile)
	}
	t.Run("keyless fleet is skipped quietly", func(t *testing.T) {
		w := fsrRelayPlatformShop(t, "code-fsr-relay-quiet", false)
		before := appVars(t, w.fx, "shop")[relayVar]
		fsrPlaceByColumn(t, w, "home")
		if st := reconcile(t, w); st.State == JobFailed {
			t.Fatalf("a keyless fleet failed the reconcile: %+v", st)
		}
		if v := appVars(t, w.fx, "shop")[relayVar]; v.Envelope != before.Envelope {
			t.Fatal("the reconcile rewrote a keyless fleet app's relay config")
		}
	})
	for _, b := range fsrSealKeyBreaks {
		t.Run(b.name, func(t *testing.T) {
			w := fsrRelayPlatformShop(t, "code-fsr-relay-"+strings.ReplaceAll(b.name, " ", "-"), true)
			before := appVars(t, w.fx, "shop")[relayVar]
			fsrPlaceByColumn(t, w, "home")
			b.breakIt(t, w)
			st := reconcile(t, w)
			if st.State != JobFailed || !strings.Contains(st.Err, "shop") {
				t.Fatalf("reconcile after %s = %+v, want Failed naming shop", b.name, st)
			}
			if v := appVars(t, w.fx, "shop")[relayVar]; v.Envelope != before.Envelope {
				t.Fatal("the reconcile rewrote shop's relay config without a key")
			}
		})
	}
}

// TestRelayStatusReadsFleetCornerAcks (#966): a door box writes its config
// ack under fleets/<its fleet>/, the only keyspace the store door lets it
// write. relay status for shop, placed on home, reads an ack there for a
// host placed on home as adopted. The fleet corner is any home box's to
// write, so it is trusted only for home's own hosts: an ack under home for
// a host placed on away, one under away for a host placed on home, and one
// keyed for a home host whose body names an away host, are all ignored.
func TestRelayStatusReadsFleetCornerAcks(t *testing.T) {
	w := fsrRelayWorld(t, "code-fsr-acks", true)
	w.fx.srv.cfg.Releases = optInPages{w.fx.rel}
	ctx := context.Background()
	if status, body := postJSON(t, fleetsURL(w.fx, w.fx.sqid)+"/new", map[string]string{"name": "away", "bucket": "away-data"}, w.token); status != http.StatusOK {
		t.Fatalf("create away = %d %v", status, body)
	}
	for _, rt := range []registry.Route{
		{Host: "a.shop.example.com", Region: "fleet/home"},
		{Host: "b.shop.example.com", Region: "fleet/away"},
		{Host: "c.shop.example.com", Region: "fleet/home"},
	} {
		rt.Account, rt.App, rt.Kind, rt.Status = w.fx.sqid, "shop", "service", "ready"
		rt.Unit = "shop-" + rt.Host[:1] + ".service"
		w.fx.addRoute(t, rt)
	}
	fsrEnableRelay(t, w, "shop")
	issued := relayRecord(t, w.fx, "shop").IssuedSuffixes
	if issued["eu-west-1"] == "" {
		t.Fatalf("enable issued nothing for eu-west-1: %v", issued)
	}

	home := release.NewPrefixStore(w.fx.rel, "fleets/home/")
	away := release.NewPrefixStore(w.fx.rel, "fleets/away/")
	for _, c := range []struct {
		store release.Store
		host  string
	}{
		{home, "a.shop.example.com"},
		{home, "b.shop.example.com"},
		{away, "c.shop.example.com"},
	} {
		if err := appconfig.WriteConfigAck(ctx, c.store, appconfig.ConfigAck{
			Box: "box-1", Host: c.host, Shape: "unit", At: time.Now(),
			Restarted: true, RelaySuffixes: maps.Clone(issued),
		}); err != nil {
			t.Fatalf("seed ack %s: %v", c.host, err)
		}
	}

	// A home box forging b's ack under a key naming c, a home host: the
	// body's Host never carries an ack across to another host.
	forged, err := json.Marshal(appconfig.ConfigAck{
		Box: "box-9", Host: "b.shop.example.com", Shape: "unit", At: time.Now(),
		Restarted: true, RelaySuffixes: maps.Clone(issued),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := home.Put(ctx, appconfig.ConfigAckKey("box-9", "c.shop.example.com"), forged, ""); err != nil {
		t.Fatal(err)
	}

	_, out := getJSON(t, relayURL(w.fx, "shop"), w.token)
	rows := relayRouteRows(t, out)
	wantRoute(t, rows, "a.shop.example.com", "unit", "adopted at", "restarted")
	for _, host := range []string{"b.shop.example.com", "c.shop.example.com"} {
		if got := str(t, rows[host], "delivery"); got != "written, awaiting delivery" {
			t.Fatalf("%s delivery = %q, want an ack from a fleet the host is not placed on ignored", host, got)
		}
	}
}

// TestRelayFleetAckNeedsTheRegistryPlacement (#966 fix round 1): a host's
// fleet for a fleet-corner ack comes from the console's registry row alone,
// and only a row of this account and app. An instance record is a bucket
// object, not a tenancy boundary: a record that names home cannot make a
// host home's when the registry places it elsewhere, places it nowhere, or
// belongs to another account or app, and a record and registry row that disagree
// fail closed. Each such host reads awaiting delivery even with an ack in
// home's corner.
func TestRelayFleetAckNeedsTheRegistryPlacement(t *testing.T) {
	w := fsrRelayWorld(t, "code-fsr-acks-reg", true)
	w.fx.srv.cfg.Releases = optInPages{w.fx.rel}
	ctx := context.Background()
	fskAway(t, w.fx) // cdef owns the fleet away
	if status, body := postJSON(t, fleetsURL(w.fx, w.fx.sqid)+"/new", map[string]string{"name": "spare", "bucket": "spare-data"}, w.token); status != http.StatusOK {
		t.Fatalf("create spare = %d %v", status, body)
	}
	for _, c := range []struct {
		host      string
		recRegion string // "" = no record
		reg       *registry.Route
	}{
		// control: record and registry agree on home
		{"a.shop.example.com", "fleet/home", &registry.Route{Account: w.fx.sqid, Region: "fleet/home"}},
		// the record says home, the registry says spare
		{"e.shop.example.com", "fleet/home", &registry.Route{Account: w.fx.sqid, Region: "fleet/spare"}},
		// the record says home, the registry has no row
		{"f.shop.example.com", "fleet/home", nil},
		// the record says home, the registry row is another account's
		{"g.shop.example.com", "fleet/home", &registry.Route{Account: "cdef", Region: "fleet/home"}},
		// the registry says home, the record says spare: they disagree
		{"i.shop.example.com", "fleet/spare", &registry.Route{Account: w.fx.sqid, Region: "fleet/home"}},
		// the registry row is another app's
		{"j.shop.example.com", "fleet/home", &registry.Route{Account: w.fx.sqid, App: "cart", Region: "fleet/home"}},
		// the registry places it on another account's fleet
		{"h.shop.example.com", "", &registry.Route{Account: w.fx.sqid, Region: "fleet/away"}},
	} {
		unit := "shop-" + c.host[:1] + ".service"
		if c.recRegion != "" {
			if err := provision.CreateRecord(ctx, w.fx.rel, provision.Record{
				Schema: 1, Host: c.host, Slug: c.host[:1], App: "shop", Account: w.fx.sqid,
				Kind: "service", Unit: unit, Channel: "stable", Region: c.recRegion,
				CreatedAt: time.Now().UTC(),
			}); err != nil {
				t.Fatalf("record %s: %v", c.host, err)
			}
		}
		if c.reg != nil {
			rt := *c.reg
			if rt.App == "" {
				rt.App = "shop"
			}
			rt.Host, rt.Kind, rt.Unit, rt.Status = c.host, "service", unit, "ready"
			w.fx.addRoute(t, rt)
		}
	}
	fsrEnableRelay(t, w, "shop")
	issued := relayRecord(t, w.fx, "shop").IssuedSuffixes

	home := release.NewPrefixStore(w.fx.rel, "fleets/home/")
	for _, host := range []string{"a", "e", "f", "g", "h", "i", "j"} {
		if err := appconfig.WriteConfigAck(ctx, home, appconfig.ConfigAck{
			Box: "box-1", Host: host + ".shop.example.com", Shape: "unit", At: time.Now(),
			Restarted: true, RelaySuffixes: maps.Clone(issued),
		}); err != nil {
			t.Fatalf("seed ack %s: %v", host, err)
		}
	}

	_, out := getJSON(t, relayURL(w.fx, "shop"), w.token)
	rows := relayRouteRows(t, out)
	wantRoute(t, rows, "a.shop.example.com", "unit", "adopted at")
	for _, host := range []string{"e", "f", "g", "h", "i", "j"} {
		h := host + ".shop.example.com"
		if got := str(t, rows[h], "delivery"); got != "written, awaiting delivery" {
			t.Fatalf("%s delivery = %q, want a fleet-corner ack ignored without the registry's own placement", h, got)
		}
	}
}

// TestRelayStatusSkipsFleetCornerOnADirStore (Astra final re-review): a
// console whose store has a ListPage but not a truly bounded one (a
// DirStore enumerates the prefix for each page) never lists the fleet
// corner, which any fleet box can fill with keys.
// An ack there is ignored and its route reads awaiting delivery, as
// before #966.
func TestRelayStatusSkipsFleetCornerOnADirStore(t *testing.T) {
	w := fsrRelayWorld(t, "code-fsr-acks-dir", true)
	ctx := context.Background()
	rec := &listRecorder{Store: w.fx.rel}
	w.fx.srv.cfg.Releases = rec
	rt := registry.Route{Host: "a.shop.example.com", Region: "fleet/home", Account: w.fx.sqid, App: "shop", Kind: "service", Status: "ready", Unit: "shop-a.service"}
	w.fx.addRoute(t, rt)
	fsrEnableRelay(t, w, "shop")
	issued := relayRecord(t, w.fx, "shop").IssuedSuffixes
	home := release.NewPrefixStore(w.fx.rel, "fleets/home/")
	if err := appconfig.WriteConfigAck(ctx, home, appconfig.ConfigAck{
		Box: "box-1", Host: rt.Host, Shape: "unit", At: time.Now(),
		Restarted: true, RelaySuffixes: maps.Clone(issued),
	}); err != nil {
		t.Fatalf("seed ack: %v", err)
	}
	rec.mu.Lock()
	rec.prefixes = nil
	rec.mu.Unlock()

	_, out := getJSON(t, relayURL(w.fx, "shop"), w.token)
	rows := relayRouteRows(t, out)
	if got := str(t, rows[rt.Host], "delivery"); got != "written, awaiting delivery" {
		t.Fatalf("delivery = %q, want the fleet-corner ack unread on an unbounded store", got)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, p := range rec.prefixes {
		if strings.HasPrefix(p, "fleets/") {
			t.Fatalf("listed %q: a console without bounded pages listed the fleet corner", p)
		}
	}
}
