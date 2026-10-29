package console

// sealKeyFor and the config doors that use it (fleet secrets key spec §5.2,
// §5.2.1, §5.3; plan Task 5). The properties, in the order they would hurt
// if lost: a value for an app on a fleet is never sealed to the deployment
// key nor to another account's fleet key (I1), the config GET serves the key
// the app's boxes hold, the PUT refuses a value it can see is sealed to the
// wrong key or in the wrong format, and a key replacement cannot slip
// between the PUT's check and its write.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/registry"
)

// skFleetKey is a fresh fleet keypair: the private key (standing in for the
// box's CARLOS_SECRETS_KEY), the public half as registered, its fingerprint.
type skFleetKey struct {
	priv string
	pub  string
	fp   string
}

func skNewKey(t *testing.T) skFleetKey {
	t.Helper()
	priv, pub, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	fp, err := appconfig.PublicFingerprint(pub)
	if err != nil {
		t.Fatal(err)
	}
	return skFleetKey{priv, pub, fp}
}

// skRegister registers k as fleet's key through the key door.
func skRegister(t *testing.T, fx *consoleFixture, token, fleet string, k skFleetKey) {
	t.Helper()
	if status, body := putJSON(t, fskURL(fx, fx.sqid, fleet), map[string]string{"pubkey": k.pub}, token); status != http.StatusOK {
		t.Fatalf("register %s's key = %d %v", fleet, status, body)
	}
}

// skFleetShop is fskFixture with shop placed on home, and, when withKey,
// home's key registered.
func skFleetShop(t *testing.T, code string, withKey bool) (*consoleFixture, string, skFleetKey) {
	t.Helper()
	fx, token, _ := fskFixture(t, code)
	k := skNewKey(t)
	if withKey {
		skRegister(t, fx, token, "home", k)
	}
	fskPlaceShop(t, fx, token, "home")
	return fx, token, k
}

// skSeal seals plaintext for bab/shop to pubB64: v2 when bound, else v1.
func skSeal(t *testing.T, fx *consoleFixture, pubB64 string, bound bool) string {
	t.Helper()
	pub, err := appconfig.ParsePublicKey(pubB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	var env string
	if bound {
		env, err = appconfig.SealBound(pub, appconfig.Binding{Account: fx.sqid, App: "shop"}, []byte("value"))
	} else {
		env, err = appconfig.SealUnbound(pub, []byte("value"))
	}
	if err != nil {
		t.Fatal(err)
	}
	return env
}

// skPutSecret sends one sealed var to shop's config door.
func skPutSecret(t *testing.T, fx *consoleFixture, token, name, env, sealedTo string) (int, map[string]any) {
	t.Helper()
	v := map[string]string{"kind": "secret", "envelope": env}
	if sealedTo != "" {
		v["sealed_to"] = sealedTo
	}
	return putJSON(t, configURL(fx, "shop"), map[string]any{"set": map[string]any{name: v}}, token)
}

// skStored is shop's default bundle as stored.
func skStored(t *testing.T, fx *consoleFixture) *appconfig.Manifest {
	t.Helper()
	m, err := appconfig.Get(context.Background(), fx.rel, fx.sqid, "shop")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestSealKeyForFleetApp(t *testing.T) {
	fx, _, k := skFleetShop(t, "code-sk-fleet", true)
	appconfig.SetBoundSealing(false)
	t.Cleanup(func() { appconfig.SetBoundSealing(false) })

	sl, err := fx.srv.sealKeyFor(context.Background(), fx.sqid, "shop")
	if err != nil {
		t.Fatalf("sealKeyFor = %v", err)
	}
	if sl.Fingerprint() != k.fp || sl.PublicKeyB64() != k.pub {
		t.Fatalf("sealer key = %s, want home's %s", sl.Fingerprint(), k.fp)
	}
	// Fleet-key envelopes are always v2, whatever the deployment switch says.
	if !sl.Bound() {
		t.Fatal("a fleet sealer is unbound with the deployment switch off")
	}
	b := appconfig.Binding{Account: fx.sqid, App: "shop"}
	if sl.Binding() != b {
		t.Fatalf("binding = %+v, want %+v", sl.Binding(), b)
	}
	v, err := sl.Seal(b, []byte("hunter2"))
	if err != nil {
		t.Fatal(err)
	}
	priv, _ := appconfig.ParsePrivateKey(k.priv, "test")
	if got, err := appconfig.Open(priv, b, v.Envelope); err != nil || string(got) != "hunter2" {
		t.Fatalf("the fleet's private key does not open the value: %q %v", got, err)
	}
	if v.SealedTo != k.fp {
		t.Fatalf("SealedTo = %q, want %q", v.SealedTo, k.fp)
	}
}

func TestSealKeyForPlatformApp(t *testing.T) {
	fx, _, _ := fskFixture(t, "code-sk-platform")
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	depPub, depFP := mustTestSecretsKey()
	t.Cleanup(func() { appconfig.SetBoundSealing(false) })
	for _, on := range []bool{false, true} {
		appconfig.SetBoundSealing(on)
		sl, err := fx.srv.sealKeyFor(context.Background(), fx.sqid, "shop")
		if err != nil {
			t.Fatalf("switch %v: sealKeyFor = %v", on, err)
		}
		if sl.Fingerprint() != depFP || sl.PublicKeyB64() != depPub {
			t.Fatalf("switch %v: sealer = %s, want the deployment key %s", on, sl.Fingerprint(), depFP)
		}
		if sl.Bound() != on {
			t.Fatalf("switch %v: Bound = %v, want the deployment switch", on, sl.Bound())
		}
	}

	// Today's refusals: no deployment key, and one that does not parse.
	fx.srv.cfg.SecretsPub = ""
	if _, err := fx.srv.sealKeyFor(context.Background(), fx.sqid, "shop"); !errors.Is(err, errNoDeploymentKey) {
		t.Fatalf("no deployment key: err = %v, want errNoDeploymentKey", err)
	}
	fx.srv.cfg.SecretsPub = "not a key"
	if _, err := fx.srv.sealKeyFor(context.Background(), fx.sqid, "shop"); !errors.Is(err, errDeploymentKeyUnreadable) {
		t.Fatalf("unreadable deployment key: err = %v, want errDeploymentKeyUnreadable", err)
	}
}

func TestSealKeyForKeylessFleetRefuses(t *testing.T) {
	fx, _, _ := skFleetShop(t, "code-sk-keyless", false)
	_, depFP := mustTestSecretsKey()

	sl, err := fx.srv.sealKeyFor(context.Background(), fx.sqid, "shop")
	var keyless errFleetNoSecretsKey
	if !errors.As(err, &keyless) || keyless.Fleet != "home" {
		t.Fatalf("sealKeyFor = %v, want errFleetNoSecretsKey{home}", err)
	}
	if sl.Fingerprint() == depFP {
		t.Fatal("a keyless fleet's app got the deployment key")
	}
	if sl.Fingerprint() != "" {
		t.Fatalf("a refusal carried a sealer for %s", sl.Fingerprint())
	}
	want := "home has no secrets key, so apps placed on it cannot hold secrets. run carlos fleets secrets-key home <pubkey> with a key from carlos secrets genkey"
	if err.Error() != want {
		t.Fatalf("message = %q, want %q", err.Error(), want)
	}
}

func TestSealKeyForSqidOnlyAccount(t *testing.T) {
	fx, _, k := skFleetShop(t, "code-sk-sqid", true)

	// The caller hands over the sqid alone, as rotateWebhookBudget does; the
	// function resolves the account itself.
	sl, err := fx.srv.sealKeyFor(context.Background(), fx.sqid, "shop")
	if err != nil || sl.Fingerprint() != k.fp {
		t.Fatalf("sealKeyFor(sqid) = %s %v, want home's key %s", sl.Fingerprint(), err, k.fp)
	}
	if _, err := fx.srv.sealKeyFor(context.Background(), "zzzz", "shop"); !errors.Is(err, errUnknownAccount) {
		t.Fatalf("unknown sqid: err = %v, want errUnknownAccount", err)
	}
	// A missing app row is a refusal, never "not placed".
	_, err = fx.srv.sealKeyFor(context.Background(), fx.sqid, "ghost")
	var unknown errUnknownApp
	if !errors.As(err, &unknown) {
		t.Fatalf("unknown app: err = %v, want errUnknownApp", err)
	}
	if want := "no app called ghost in this account. check the name with carlos apps list"; err.Error() != want {
		t.Fatalf("message = %q, want %q", err.Error(), want)
	}
}

func TestSealKeyForOtherAccountsFleetRefuses(t *testing.T) {
	fx, _, _ := fskFixture(t, "code-sk-other")
	bob := fskAway(t, fx)
	away := skNewKey(t)
	if status, body := putJSON(t, fskURL(fx, "cdef", "away"), map[string]string{"pubkey": away.pub}, bob); status != http.StatusOK {
		t.Fatalf("register away's key = %d %v", status, body)
	}
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	// A placement row naming another account's fleet: no door writes one
	// (placeAppTarget refuses), so it is written straight into the store.
	if err := fx.st.SetAppPlacement(OpsAccountID, "shop", "fleet/away"); err != nil {
		t.Fatal(err)
	}
	_, depFP := mustTestSecretsKey()

	sl, err := fx.srv.sealKeyFor(context.Background(), fx.sqid, "shop")
	if err == nil {
		t.Fatalf("sealKeyFor sealed bab's shop to %s, want a refusal", sl.Fingerprint())
	}
	if sl.Fingerprint() == away.fp {
		t.Fatal("bab's app got cdef's fleet key (I1)")
	}
	if sl.Fingerprint() == depFP {
		t.Fatal("a refusal fell back to the deployment key")
	}
	var keyless errFleetNoSecretsKey
	if errors.As(err, &keyless) {
		t.Fatalf("err = %v names the fleet as keyless; another account's fleet must not be described", err)
	}
}

func TestConfigGetServesTheFleetKey(t *testing.T) {
	fx, token, k := skFleetShop(t, "code-sk-get", true)
	appconfig.SetBoundSealing(false)
	t.Cleanup(func() { appconfig.SetBoundSealing(false) })

	status, out := getJSON(t, configURL(fx, "shop"), token)
	if status != http.StatusOK {
		t.Fatalf("GET = %d %v", status, out)
	}
	if out["secrets_pubkey"] != k.pub {
		t.Fatalf("secrets_pubkey = %v, want home's %s", out["secrets_pubkey"], k.pub)
	}
	// Always for a fleet app: its envelopes are always v2.
	if out["secrets_account"] != fx.sqid {
		t.Fatalf("secrets_account = %v, want %s with the switch off", out["secrets_account"], fx.sqid)
	}
	if _, ok := out["secrets_keyless_fleet"]; ok {
		t.Fatalf("secrets_keyless_fleet = %v on a fleet with a key", out["secrets_keyless_fleet"])
	}

	// A platform app in the same account still gets the deployment key.
	depPub, _ := mustTestSecretsKey()
	status, out = getJSON(t, configURL(fx, "kass"), token)
	if status != http.StatusOK || out["secrets_pubkey"] != depPub {
		t.Fatalf("platform GET = %d %v, want the deployment key", status, out)
	}
	if _, ok := out["secrets_account"]; ok {
		t.Fatalf("platform secrets_account = %v with the switch off", out["secrets_account"])
	}
}

func TestConfigGetOmitsKeyOnKeylessFleet(t *testing.T) {
	fx, token, _ := skFleetShop(t, "code-sk-get-keyless", false)
	appconfig.SetBoundSealing(true)
	t.Cleanup(func() { appconfig.SetBoundSealing(false) })
	if err := appconfig.SetEnv(context.Background(), fx.rel, fx.sqid, "shop", map[string]string{"PORT": "8080"}); err != nil {
		t.Fatal(err)
	}

	status, out := getJSON(t, configURL(fx, "shop"), token)
	if status != http.StatusOK {
		t.Fatalf("GET = %d %v, want 200: the same GET serves env list", status, out)
	}
	for _, k := range []string{"secrets_pubkey", "secrets_account"} {
		if _, ok := out[k]; ok {
			t.Fatalf("%s = %v on a keyless fleet, want it absent", k, out[k])
		}
	}
	if out["secrets_keyless_fleet"] != "home" {
		t.Fatalf("secrets_keyless_fleet = %v, want home", out["secrets_keyless_fleet"])
	}
	if vars, _ := out["vars"].([]any); len(vars) != 1 {
		t.Fatalf("vars = %v, want PORT", out["vars"])
	}
}

func TestConfigPutRefusesMissingSealedToOnFleetApp(t *testing.T) {
	fx, token, k := skFleetShop(t, "code-sk-put-missing", true)
	status, out := skPutSecret(t, fx, token, "API_KEY", skSeal(t, fx, k.pub, true), "")
	want := "API_KEY cannot be checked, because the carlos CLI that sealed it did not say which key it used, and shop is placed on home. upgrade the carlos CLI and set API_KEY again"
	if status != http.StatusBadRequest || out["error"] != want {
		t.Fatalf("PUT = %d %v, want 400 %q", status, out, want)
	}
	if m := skStored(t, fx); len(m.Vars) != 0 {
		t.Fatalf("a refused PUT stored %v", m.Vars)
	}
}

func TestConfigPutRefusesWrongKeyOnFleetApp(t *testing.T) {
	fx, token, _ := skFleetShop(t, "code-sk-put-wrong", true)
	// A terminal with CARLOS_SECRETS_PUBKEY set to the deployment key.
	depPub, depFP := mustTestSecretsKey()
	status, out := skPutSecret(t, fx, token, "API_KEY", skSeal(t, fx, depPub, true), depFP)
	want := "API_KEY was sealed to a key that home's boxes do not hold. unset CARLOS_SECRETS_PUBKEY in your terminal and set API_KEY again"
	if status != http.StatusBadRequest || out["error"] != want {
		t.Fatalf("PUT = %d %v, want 400 %q", status, out, want)
	}
	if m := skStored(t, fx); len(m.Vars) != 0 {
		t.Fatalf("a refused PUT stored %v", m.Vars)
	}
}

func TestConfigPutRefusesV1OnFleetApp(t *testing.T) {
	fx, token, k := skFleetShop(t, "code-sk-put-v1", true)
	status, out := skPutSecret(t, fx, token, "API_KEY", skSeal(t, fx, k.pub, false), k.fp)
	want := "API_KEY was sealed in an older format that home's boxes do not accept. upgrade the carlos CLI and set API_KEY again"
	if status != http.StatusBadRequest || out["error"] != want {
		t.Fatalf("PUT = %d %v, want 400 %q", status, out, want)
	}
	if m := skStored(t, fx); len(m.Vars) != 0 {
		t.Fatalf("a refused PUT stored %v", m.Vars)
	}
}

func TestConfigPutStoresSealedToOnFleetApp(t *testing.T) {
	fx, token, k := skFleetShop(t, "code-sk-put-ok", true)
	env := skSeal(t, fx, k.pub, true)
	if status, out := skPutSecret(t, fx, token, "API_KEY", env, k.fp); status != http.StatusOK {
		t.Fatalf("PUT = %d %v", status, out)
	}
	got := skStored(t, fx).Vars["API_KEY"]
	if got.Kind != "secret" || got.Envelope != env || got.SealedTo != k.fp {
		t.Fatalf("stored = %+v, want the envelope verbatim, sealed to %s", got, k.fp)
	}
}

func TestConfigPutOnKeylessFleetRefuses(t *testing.T) {
	fx, token, _ := skFleetShop(t, "code-sk-put-keyless", false)
	depPub, depFP := mustTestSecretsKey()
	status, out := skPutSecret(t, fx, token, "API_KEY", skSeal(t, fx, depPub, true), depFP)
	want := "home has no secrets key, so apps placed on it cannot hold secrets. run carlos fleets secrets-key home <pubkey> with a key from carlos secrets genkey"
	if status != http.StatusConflict || out["error"] != want {
		t.Fatalf("PUT = %d %v, want 409 %q", status, out, want)
	}
	if m := skStored(t, fx); len(m.Vars) != 0 {
		t.Fatalf("a refused PUT stored %v", m.Vars)
	}
	// A plain env var on the same app is not a seal and is not refused.
	if status, out := putJSON(t, configURL(fx, "shop"), map[string]any{"set": map[string]any{"PORT": map[string]string{"kind": "env", "value": "8080"}}}, token); status != http.StatusOK {
		t.Fatalf("env PUT = %d %v", status, out)
	}
}

func TestConfigPutAcceptsOldCLIOnPlatformApp(t *testing.T) {
	fx, token, _ := fskFixture(t, "code-sk-put-platform")
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	depPub, depFP := mustTestSecretsKey()

	// An older CLI: no sealed_to. Accepted, and stored without one.
	if status, out := skPutSecret(t, fx, token, "OLD", skSeal(t, fx, depPub, false), ""); status != http.StatusOK {
		t.Fatalf("old CLI PUT = %d %v", status, out)
	}
	// This CLI: sealed_to the deployment key. Accepted and kept.
	if status, out := skPutSecret(t, fx, token, "NEW", skSeal(t, fx, depPub, false), depFP); status != http.StatusOK {
		t.Fatalf("new CLI PUT = %d %v", status, out)
	}
	m := skStored(t, fx)
	if m.Vars["OLD"].SealedTo != "" || m.Vars["NEW"].SealedTo != depFP {
		t.Fatalf("stored sealed_to = %q, %q; want \"\" and %s", m.Vars["OLD"].SealedTo, m.Vars["NEW"].SealedTo, depFP)
	}
	// Present and not the deployment key: refused.
	other := skNewKey(t)
	status, out := skPutSecret(t, fx, token, "WRONG", skSeal(t, fx, other.pub, false), other.fp)
	want := "WRONG was sealed to a key that this app's boxes do not hold. unset CARLOS_SECRETS_PUBKEY in your terminal and set WRONG again"
	if status != http.StatusBadRequest || out["error"] != want {
		t.Fatalf("PUT = %d %v, want 400 %q", status, out, want)
	}
	if _, ok := skStored(t, fx).Vars["WRONG"]; ok {
		t.Fatal("a refused PUT stored WRONG")
	}

	// A console with no deployment key has nothing to compare: accepted, as
	// today (the terminal's own key is the only one there is).
	fx.srv.cfg.SecretsPub = ""
	if status, out := skPutSecret(t, fx, token, "TERMINAL", skSeal(t, fx, other.pub, false), other.fp); status != http.StatusOK {
		t.Fatalf("no deployment key PUT = %d %v", status, out)
	}
}

// acctLockHolders is how many requests hold or wait on sqid's account lock.
func acctLockHolders(s *Server, sqid string) int {
	s.acctLocks.mu.Lock()
	defer s.acctLocks.mu.Unlock()
	if e := s.acctLocks.m[sqid]; e != nil {
		return e.refs
	}
	return 0
}

// TestConfigPutRacesReplacement: a key replacement that arrives between the
// PUT's key check and its write waits on the account lock, then sees the new
// sealed value and refuses (spec §5.2.1). Deterministic: the hook runs inside
// the PUT's critical section and returns only once the replacement is
// waiting on the lock (or, if the lock were missing, has finished).
func TestConfigPutRacesReplacement(t *testing.T) {
	fx, token, k := skFleetShop(t, "code-sk-race", true)
	k2 := skNewKey(t)
	replaced := make(chan skAnswer, 1)
	configPutBeforeApply = func() {
		go func() {
			replaced <- skPutAsync(fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": k2.pub}, token)
		}()
		deadline := time.Now().Add(5 * time.Second)
		for acctLockHolders(fx.srv, fx.sqid) < 2 && len(replaced) == 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
	}
	t.Cleanup(func() { configPutBeforeApply = nil })

	if status, out := skPutSecret(t, fx, token, "API_KEY", skSeal(t, fx, k.pub, true), k.fp); status != http.StatusOK {
		t.Fatalf("PUT = %d %v", status, out)
	}
	var got skAnswer
	select {
	case got = <-replaced:
	case <-time.After(5 * time.Second):
		t.Fatal("the replacement never answered")
	}
	want := "home already has a different secrets key, and these apps hold sealed values: shop. replacing the key would leave them unreadable. unset each app's secrets with carlos secrets unset --app <app> <var>, then run this again"
	if got.status != http.StatusConflict || got.body["error"] != want {
		t.Fatalf("replacement = %d %v, want 409 %q", got.status, got.body, want)
	}
	if row := fskFleetRow(t, fx, "home"); row.SecretsKeyFP != k.fp {
		t.Fatalf("home's key = %s, want it unchanged at %s", row.SecretsKeyFP, k.fp)
	}
}

// TestConfigPutWithPlansDoesNotDeadlock: with plans on, planLock is the
// account lock too; the PUT takes the account lock and nothing it calls
// takes it again.
func TestConfigPutWithPlansDoesNotDeadlock(t *testing.T) {
	fx, token, k := skFleetShop(t, "code-sk-plans", true)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	secret := func() map[string]string {
		return map[string]string{"kind": "secret", "envelope": skSeal(t, fx, k.pub, true), "sealed_to": k.fp}
	}
	bodies := []map[string]any{
		{"set": map[string]any{"API_KEY": secret()}},
		{"environment": "staging", "set": map[string]any{"API_KEY": secret()}},
	}
	done := make(chan skAnswer, len(bodies))
	for _, b := range bodies {
		go func() { done <- skPutAsync(configURL(fx, "shop"), b, token) }()
	}
	for range bodies {
		select {
		case got := <-done:
			if got.err != nil || got.status != http.StatusOK {
				t.Fatalf("PUT = %d %v %v, want 200", got.status, got.body, got.err)
			}
		case <-time.After(5 * time.Second):
			// Not t.Fatal, nor a panic: either runs the fixture's cleanup,
			// which closes the listener and waits for the deadlocked
			// handler, so the run would hang until the test timeout.
			fmt.Fprintln(os.Stderr, "TestConfigPutWithPlansDoesNotDeadlock: a config PUT with plans on did not answer within 5 s: the account lock is taken twice")
			os.Exit(1)
		}
	}
}

// skAnswer is one request's answer from a goroutine, which must not call
// t.Fatal.
type skAnswer struct {
	status int
	body   map[string]any
	err    error
}

// skPutAsync is putJSON for a goroutine: its failures are returned.
func skPutAsync(u string, body any, bearer string) skAnswer {
	raw, err := json.Marshal(body)
	if err != nil {
		return skAnswer{err: err}
	}
	req, err := http.NewRequest(http.MethodPut, u, bytes.NewReader(raw))
	if err != nil {
		return skAnswer{err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return skAnswer{err: err}
	}
	defer res.Body.Close()
	out := map[string]any{}
	err = json.NewDecoder(res.Body).Decode(&out)
	return skAnswer{status: res.StatusCode, body: out, err: err}
}

func TestBackfillAppPlacementsFromRoutes(t *testing.T) {
	fx := newConsoleFixture(t)
	for _, app := range []string{"shop", "other", "placed"} {
		if _, err := fx.st.CreateAppIn(OpsAccountID, app, "paul@keymail.dev", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if err := fx.st.SetAppPlacement(OpsAccountID, "placed", "fleet/away"); err != nil {
		t.Fatal(err)
	}
	reg := openTestReg(t, fx)
	for _, rt := range []registry.Route{
		{Host: "shop.example.com", Kind: "instance", App: "shop", Account: fx.sqid, Region: "fleet/home"},
		{Host: "other.example.com", Kind: "instance", App: "other", Account: fx.sqid},
		{Host: "placed.example.com", Kind: "instance", App: "placed", Account: fx.sqid, Region: "fleet/home"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	if err := fx.srv.backfillAppPlacements(context.Background()); err != nil {
		t.Fatal(err)
	}
	for app, want := range map[string]string{"shop": "fleet/home", "other": "", "placed": "fleet/away"} {
		got, err := fx.st.AppPlacement(OpsAccountID, app)
		if err != nil || got != want {
			t.Fatalf("%s placement = %q %v, want %q", app, got, err, want)
		}
	}
}

// TestBackfillAppPlacementsKeepsAConcurrentPlace: a place or an unplace that
// commits after the backfill listed the routes, and before it writes, is not
// overwritten. The hook runs the place through its door at that point.
func TestBackfillAppPlacementsKeepsAConcurrentPlace(t *testing.T) {
	for _, c := range []struct {
		name, target, want string
	}{
		{"a place onto another fleet", "fleet/away", "fleet/away"},
		{"an unplace", "", ""},
		// A place whose column landed and whose route stamping did not
		// (placeAppTarget writes the column first): the column wins.
		{"a column written without its routes", "column:fleet/away", "fleet/away"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx, token, _ := fskFixture(t, "code-sk-backfill-race")
			if status, body := postJSON(t, fleetsURL(fx, fx.sqid)+"/new", map[string]string{"name": "away", "bucket": "away-data"}, token); status != http.StatusOK {
				t.Fatalf("create away = %d %v", status, body)
			}
			if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
				t.Fatal(err)
			}
			// A legacy app: placed on home in its routes only, column empty.
			reg := openTestReg(t, fx)
			if err := reg.Upsert(registry.Route{Host: "shop.example.com", Kind: "instance", App: "shop", Account: fx.sqid, Region: "fleet/home"}); err != nil {
				t.Fatal(err)
			}
			placed := false
			backfillPlacementBeforeWrite = func(sqid, app string) {
				if app != "shop" || placed {
					return
				}
				placed = true
				if col, ok := strings.CutPrefix(c.target, "column:"); ok {
					if err := fx.st.SetAppPlacement(OpsAccountID, "shop", col); err != nil {
						t.Fatal(err)
					}
					return
				}
				if status, body := postJSON(t, placeURL(fx, "shop"), map[string]string{"target": c.target}, token); status != http.StatusOK {
					t.Fatalf("place shop on %q = %d %v", c.target, status, body)
				}
			}
			t.Cleanup(func() { backfillPlacementBeforeWrite = nil })

			if err := fx.srv.backfillAppPlacements(context.Background()); err != nil {
				t.Fatal(err)
			}
			if !placed {
				t.Fatal("the hook never ran: shop was not a backfill candidate")
			}
			if got, err := fx.st.AppPlacement(OpsAccountID, "shop"); err != nil || got != c.want {
				t.Fatalf("shop placement = %q %v, want %q: the backfill overwrote the place", got, err, c.want)
			}
		})
	}
}

// skAppLockHolders is how many requests hold or wait on sqid/app's app lock.
func skAppLockHolders(s *Server, sqid, app string) int {
	s.appLocks.mu.Lock()
	defer s.appLocks.mu.Unlock()
	if e := s.appLocks.m[sqid+"/"+app]; e != nil {
		return e.refs
	}
	return 0
}

// TestBackfillAppPlacementsHoldsTheAppLock: a place that arrives while the
// backfill is deciding shop waits on the app lock, and lands after the
// backfill's write, so the place wins. Deterministic: the hook inside the
// backfill's locks, after its reads and before its write, starts the place
// and returns only once it is waiting on the app lock (or, were the lock
// missing, has finished, and the backfill would then write its stale read
// over it).
func TestBackfillAppPlacementsHoldsTheAppLock(t *testing.T) {
	fx, token, _ := fskFixture(t, "code-sk-backfill-lock")
	if status, body := postJSON(t, fleetsURL(fx, fx.sqid)+"/new", map[string]string{"name": "away", "bucket": "away-data"}, token); status != http.StatusOK {
		t.Fatalf("create away = %d %v", status, body)
	}
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	reg := openTestReg(t, fx)
	if err := reg.Upsert(registry.Route{Host: "shop.example.com", Kind: "instance", App: "shop", Account: fx.sqid, Region: "fleet/home"}); err != nil {
		t.Fatal(err)
	}
	place := make(chan skAnswer, 1)
	backfillPlacementLocked = func(sqid, app string) {
		go func() {
			place <- skPostAsync(placeURL(fx, "shop"), map[string]string{"target": "fleet/away"}, token)
		}()
		deadline := time.Now().Add(5 * time.Second)
		for skAppLockHolders(fx.srv, sqid, app) < 2 && len(place) == 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
	}
	t.Cleanup(func() { backfillPlacementLocked = nil })

	if err := fx.srv.backfillAppPlacements(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-place:
		if got.err != nil || got.status != http.StatusOK {
			t.Fatalf("place = %d %v %v", got.status, got.body, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the place never answered")
	}
	if got, err := fx.st.AppPlacement(OpsAccountID, "shop"); err != nil || got != "fleet/away" {
		t.Fatalf("shop placement = %q %v, want fleet/away: the backfill wrote over a place that had already committed", got, err)
	}
}

// skPostAsync is skPutAsync for a POST.
func skPostAsync(u string, body any, bearer string) skAnswer {
	raw, err := json.Marshal(body)
	if err != nil {
		return skAnswer{err: err}
	}
	req, err := http.NewRequest(http.MethodPost, u, bytes.NewReader(raw))
	if err != nil {
		return skAnswer{err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return skAnswer{err: err}
	}
	defer res.Body.Close()
	out := map[string]any{}
	err = json.NewDecoder(res.Body).Decode(&out)
	return skAnswer{status: res.StatusCode, body: out, err: err}
}
