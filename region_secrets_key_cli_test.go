package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// Region secrets key spec (2026-12-17): the CLI half, and the whole path
// from a terminal through a console to the boxes that hold each key.

// rskPair is one secrets keypair and its fingerprint.
type rskPair struct{ priv, pub, fp string }

func rskNewPair(t *testing.T) rskPair {
	t.Helper()
	priv, pub, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	fp, err := appconfig.PublicFingerprint(pub)
	if err != nil {
		t.Fatal(err)
	}
	return rskPair{priv: priv, pub: pub, fp: fp}
}

// box is the keys a box holding this pair's private half loads at start,
// through the same LoadKeys the host binary uses on its environment.
func (p rskPair) box(t *testing.T) appconfig.Keys {
	t.Helper()
	keys, err := appconfig.LoadKeys(func(name string) string {
		if name == "CARLOS_SECRETS_KEY" {
			return p.priv
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

type rskCLI struct {
	rel         release.Store
	sess        *apiSession
	dep, uk, de rskPair
	account     string
}

// rskCLIFixture is a real console over a DirStore, signed in to, with app
// shop placed nowhere. regions is the console's
// CONSOLE_REGION_SECRETS_PUBKEYS, as the binary parses it; none is a
// deployment from before region keys.
func rskCLIFixture(t *testing.T, withRegionKeys bool) *rskCLI {
	t.Helper()
	useTempCredentials(t)
	clearDeploymentEnv(t)
	t.Setenv("CARLOS_SECRETS_PUBKEY", "")

	fx := &rskCLI{dep: rskNewPair(t), uk: rskNewPair(t), de: rskNewPair(t), account: release.OpsAccount}
	tmp := t.TempDir()
	fx.rel = release.NewDirStore(filepath.Join(tmp, "store"))
	seed, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := release.ParseSigningKey(seed, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := release.ParsePublicKey(pubB64, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	cst, err := console.Open(filepath.Join(tmp, "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cst.Close() })
	var srv *console.Server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	cfg := console.Config{
		Origin:     ts.URL,
		Keymail:    "http://keymail.invalid",
		Registry:   filepath.Join(tmp, "registry.db"),
		Releases:   fx.rel,
		ReleasePub: pub,
		Key:        priv,
		AppScheme:  "http",
		SecretsPub: fx.dep.pub,
	}
	if withRegionKeys {
		cfg.RegionSecretsPub, err = console.ParseRegionSecretsKeys("uk=" + fx.uk.pub + ",de=" + fx.de.pub)
		if err != nil {
			t.Fatal(err)
		}
	}
	srv, err = console.NewServer(cfg, cst)
	if err != nil {
		t.Fatal(err)
	}
	const addr = "paul@keymail.dev"
	if err := cst.AddMember(console.OpsAccountID, addr, console.RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := cst.CreateAppIn(console.OpsAccountID, "shop", addr, time.Now()); err != nil {
		t.Fatal(err)
	}
	token, expiresAt := e2eDeviceLogin(t, ts.URL, cst, addr, "rsk@laptop")
	creds, err := loadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	creds.put(credential{Console: ts.URL, Address: addr, Token: token, ExpiresAt: expiresAt})
	if err := creds.save(); err != nil {
		t.Fatal(err)
	}
	fx.sess = &apiSession{c: newConsoleClient(ts.URL, token), console: ts.URL, address: addr}
	return fx
}

// regions writes shop's instances manifest naming these regions, as
// carlos instances enable --regions does.
func (fx *rskCLI) regions(t *testing.T, regions ...string) {
	t.Helper()
	m := provision.Manifest{Schema: 1, App: "shop", Domain: "shop.example.com", Regions: regions}
	if err := provision.PutManifest(context.Background(), fx.rel, fx.account, "shop", m); err != nil {
		t.Fatal(err)
	}
}

// render is what a box holding p does for shop: the check before it takes
// an instance, then the env file it writes.
func (fx *rskCLI) render(t *testing.T, p rskPair) (string, error) {
	t.Helper()
	ctx := context.Background()
	keys := p.box(t)
	if err := appconfig.CanProvideConfig(ctx, fx.rel, keys, appconfig.KeyOK, fx.account, "shop", "", ""); err != nil {
		return "", err
	}
	m, err := appconfig.LoadMerged(ctx, fx.rel, fx.account, "shop", "")
	if err != nil {
		t.Fatal(err)
	}
	out, err := appconfig.RenderEnv(m, keys, appconfig.Binding{Account: fx.account, App: "shop"})
	return string(out), err
}

// wantRefused asserts that a box holding p cannot provide shop's config,
// and that the refusal says the config was sealed to another key.
func (fx *rskCLI) wantRefused(t *testing.T, name string, p rskPair) {
	t.Helper()
	out, err := fx.render(t, p)
	if err == nil {
		t.Fatalf("the %s box rendered shop's config: %q", name, out)
	}
	var refusal *appconfig.ConfigRefusal
	if !errors.As(err, &refusal) || refusal.Reason != appconfig.ReasonCannotOpen {
		t.Fatalf("the %s box: err = %v, want a cannot-open refusal", name, err)
	}
	var mismatch *appconfig.RecipientMismatchError
	if !errors.As(err, &mismatch) || mismatch.Held != p.fp || mismatch.Claimed != fx.dep.fp {
		t.Fatalf("the %s box: err = %v, want a mismatch naming its own key %s and the deployment key %s", name, err, p.fp, fx.dep.fp)
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("the %s box's refusal carries a value: %v", name, err)
	}
}

func (fx *rskCLI) stored(t *testing.T, name string) appconfig.Var {
	t.Helper()
	m, err := appconfig.Get(context.Background(), fx.rel, fx.account, "shop")
	if err != nil {
		t.Fatal(err)
	}
	v, ok := m.Vars[name]
	if !ok {
		t.Fatalf("no stored var %s", name)
	}
	return v
}

// TestRegionSecretsKeyE2E is the whole feature through real wiring: a
// terminal's carlos secrets set, the console's doors, the stored manifest,
// and the three boxes (the home region's, uk's and de's) rendering it with
// the key each one holds.
func TestRegionSecretsKeyE2E(t *testing.T) {
	fx := rskCLIFixture(t, true)
	const want = "API_KEY=hunter2-e2e\n"

	// 1. shop names no region: one envelope, to the deployment key, exactly
	// as before region keys. A region's box cannot open it.
	out := runCapturingRealStdout(t, func() {
		runSecretsSet([]string{"-account", "ops", "-app", "shop", "API_KEY=hunter2-e2e"})
	})
	if strings.Contains(out, "also sealed") {
		t.Fatalf("secrets set for an app that names no region = %q", out)
	}
	v := fx.stored(t, "API_KEY")
	if v.SealedTo != fx.dep.fp || len(v.SealedAlso) != 0 {
		t.Fatalf("stored = sealed_to %q, %d further envelopes; want the deployment key and none", v.SealedTo, len(v.SealedAlso))
	}
	if got, err := fx.render(t, fx.dep); err != nil || got != want {
		t.Fatalf("the home box: %q, %v", got, err)
	}
	fx.wantRefused(t, "uk", fx.uk)
	fx.wantRefused(t, "de", fx.de)

	// 2. shop starts naming uk. The secret set before that is short of a
	// uk envelope: the list says so, by region and name, and the uk box
	// still refuses.
	fx.regions(t, "uk")
	list := runCapturingRealStdout(t, func() {
		runSecretsList([]string{"-account", "ops", "-app", "shop"})
	})
	if wantLine := "! not sealed for region uk: API_KEY. set them again with carlos secrets set\n"; !strings.Contains(list, wantLine) {
		t.Fatalf("secrets list = %q, want it to contain %q", list, wantLine)
	}
	asJSON := runCapturingRealStdout(t, func() {
		runSecretsList([]string{"-account", "ops", "-app", "shop", "-json"})
	})
	var listing bundleListing
	if err := json.Unmarshal([]byte(asJSON), &listing); err != nil {
		t.Fatalf("secrets list --json = %q: %v", asJSON, err)
	}
	if len(listing.Vars) != 1 || len(listing.Vars[0].MissingRegions) != 1 || listing.Vars[0].MissingRegions[0] != "uk" {
		t.Fatalf("secrets list --json vars = %+v, want API_KEY missing uk", listing.Vars)
	}
	fx.wantRefused(t, "uk", fx.uk)

	// 3. Set again: sealed for uk as well, and only uk. The home box reads
	// it as before, the uk box now can, the de box still cannot.
	out = runCapturingRealStdout(t, func() {
		runSecretsSet([]string{"-account", "ops", "-app", "shop", "API_KEY=hunter2-e2e"})
	})
	if wantLine := "also sealed for region uk, which has its own secrets key\n"; !strings.Contains(out, wantLine) {
		t.Fatalf("secrets set = %q, want it to contain %q", out, wantLine)
	}
	v = fx.stored(t, "API_KEY")
	if v.SealedTo != fx.dep.fp {
		t.Fatalf("stored sealed_to = %q, want the deployment key still", v.SealedTo)
	}
	if len(v.SealedAlso) != 1 || v.SealedAlso[fx.uk.fp] == "" {
		t.Fatalf("stored further envelopes = %v, want one, under uk's fingerprint %s", sealedAlsoKeys(v), fx.uk.fp)
	}
	if v.SealedAlso[fx.uk.fp] == v.Envelope {
		t.Fatal("the uk envelope is the deployment envelope")
	}
	for name, p := range map[string]rskPair{"home": fx.dep, "uk": fx.uk} {
		if got, err := fx.render(t, p); err != nil || got != want {
			t.Fatalf("the %s box: %q, %v", name, got, err)
		}
	}
	fx.wantRefused(t, "de", fx.de)

	raw, _, err := fx.rel.Get(context.Background(), appconfig.Key(fx.account, "shop"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("hunter2-e2e")) {
		t.Fatalf("the stored manifest carries the plaintext:\n%s", raw)
	}
	list = runCapturingRealStdout(t, func() {
		runSecretsList([]string{"-account", "ops", "-app", "shop"})
	})
	if strings.Contains(list, "not sealed") {
		t.Fatalf("secrets list after the second set = %q", list)
	}

	// 4. The uk envelope is bound to shop: copied under another app's
	// config, the uk box refuses it.
	other := appconfig.Binding{Account: fx.account, App: "other"}
	if _, err := appconfig.OpenVar(fx.uk.box(t), other, v); err == nil {
		t.Fatal("the uk box opened shop's secret as another app's")
	}

	// 5. A terminal that names the deployment key itself still seals for
	// uk: the override replaces the first key only.
	t.Setenv("CARLOS_SECRETS_PUBKEY", fx.dep.pub)
	runCapturingRealStdout(t, func() {
		runSecretsSet([]string{"-account", "ops", "-app", "shop", "OTHER_KEY=hunter2-two"})
	})
	if v := fx.stored(t, "OTHER_KEY"); len(v.SealedAlso) != 1 || v.SealedAlso[fx.uk.fp] == "" {
		t.Fatalf("with CARLOS_SECRETS_PUBKEY set, further envelopes = %v, want uk's", sealedAlsoKeys(v))
	}
	if got, err := fx.render(t, fx.uk); err != nil || got != want+"OTHER_KEY=hunter2-two\n" {
		t.Fatalf("the uk box after a second secret: %q, %v", got, err)
	}
}

func sealedAlsoKeys(v appconfig.Var) []string {
	out := make([]string, 0, len(v.SealedAlso))
	for k := range v.SealedAlso {
		out = append(out, k)
	}
	return out
}

// TestNoRegionKeysIsUnchangedE2E: a console with no region keys serves
// none, seals one envelope, and the stored manifest has no sealed_also at
// all, whatever regions the app names. This is every deployment today.
func TestNoRegionKeysIsUnchangedE2E(t *testing.T) {
	fx := rskCLIFixture(t, false)
	fx.regions(t, "uk", "de")

	cfg, err := fx.sess.configGet(context.Background(), apiAcct{Seg: "ops"}, "shop", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.SecretsRegionKeys) != 0 {
		t.Fatalf("config GET names region keys on a console that has none: %+v", cfg.SecretsRegionKeys)
	}
	out := runCapturingRealStdout(t, func() {
		runSecretsSet([]string{"-account", "ops", "-app", "shop", "API_KEY=hunter2-e2e"})
	})
	if strings.Contains(out, "also sealed") {
		t.Fatalf("secrets set = %q", out)
	}
	raw, _, err := fx.rel.Get(context.Background(), appconfig.Key(fx.account, "shop"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("sealed_also")) {
		t.Fatalf("the stored manifest has a sealed_also field:\n%s", raw)
	}
	if got, err := fx.render(t, fx.dep); err != nil || got != "API_KEY=hunter2-e2e\n" {
		t.Fatalf("the home box: %q, %v", got, err)
	}
	list := runCapturingRealStdout(t, func() {
		runSecretsList([]string{"-account", "ops", "-app", "shop"})
	})
	if strings.Contains(list, "not sealed") {
		t.Fatalf("secrets list = %q", list)
	}
}

// TestRegionKeysFromConfig: the CLI computes each fingerprint from the key
// itself, and refuses a region key it cannot parse or cannot bind.
func TestRegionKeysFromConfig(t *testing.T) {
	uk := rskNewPair(t)
	got, err := regionKeysFromConfig(apiConfig{SecretsAccount: "bab", SecretsRegionKeys: []apiRegionKey{{Region: "uk", PubKey: uk.pub}}})
	if err != nil || len(got) != 1 || got[0].region != "uk" || got[0].fp != uk.fp {
		t.Fatalf("got %+v, %v", got, err)
	}
	if got, err := regionKeysFromConfig(apiConfig{SecretsAccount: "bab"}); err != nil || got != nil {
		t.Fatalf("no region keys: %+v, %v", got, err)
	}
	_, err = regionKeysFromConfig(apiConfig{SecretsRegionKeys: []apiRegionKey{{Region: "uk", PubKey: uk.pub}}})
	if want := "the console names region secrets keys but no account to bind them to, so nothing was sealed. upgrade the console"; err == nil || err.Error() != want {
		t.Fatalf("no account: err = %v, want %q", err, want)
	}
	_, err = regionKeysFromConfig(apiConfig{SecretsAccount: "bab", SecretsRegionKeys: []apiRegionKey{{Region: "uk", PubKey: "not-a-key"}}})
	if err == nil || !strings.Contains(err.Error(), "console secrets key for region uk") {
		t.Fatalf("bad key: err = %v", err)
	}
}

// TestSealVarAPI: one bound envelope per region key, filed under its
// fingerprint, each opening only with its own key; a region key that is the
// first key gets no second envelope.
func TestSealVarAPI(t *testing.T) {
	dep, uk, de := rskNewPair(t), rskNewPair(t), rskNewPair(t)
	regions, err := regionKeysFromConfig(apiConfig{SecretsAccount: "bab", SecretsRegionKeys: []apiRegionKey{
		{Region: "uk", PubKey: uk.pub}, {Region: "de", PubKey: de.pub}, {Region: "dup", PubKey: dep.pub},
	}})
	if err != nil {
		t.Fatal(err)
	}
	v, err := sealVarAPI(directPub(t, dep.pub), "bab", "shop", dep.fp, regions, []byte("hunter2"))
	if err != nil {
		t.Fatal(err)
	}
	if v.Kind != "secret" || v.SealedTo != dep.fp || len(v.SealedAlso) != 2 {
		t.Fatalf("var = kind %q sealed_to %q, %d further envelopes", v.Kind, v.SealedTo, len(v.SealedAlso))
	}
	if err := appconfig.CheckSealedAlso(v); err != nil {
		t.Fatalf("the console's check refuses what the CLI sealed: %v", err)
	}
	bind := appconfig.Binding{Account: "bab", App: "shop"}
	for name, p := range map[string]rskPair{"home": dep, "uk": uk, "de": de} {
		got, err := appconfig.OpenVar(p.box(t), bind, v)
		if err != nil || string(got) != "hunter2" {
			t.Fatalf("the %s key: %q, %v", name, got, err)
		}
	}
	if _, err := appconfig.OpenVar(rskNewPair(t).box(t), bind, v); err == nil {
		t.Fatal("a key it was not sealed for opened it")
	}

	// No region keys: the var is what it was before this feature.
	v, err = sealVarAPI(directPub(t, dep.pub), "bab", "shop", dep.fp, nil, []byte("hunter2"))
	if err != nil || v.SealedAlso != nil {
		t.Fatalf("no regions: %+v, %v", v.SealedAlso, err)
	}
}

func TestAlsoSealedLine(t *testing.T) {
	for _, tc := range []struct {
		regions []string
		want    string
	}{
		{nil, ""},
		{[]string{"uk"}, "also sealed for region uk, which has its own secrets key"},
		{[]string{"uk", "de"}, "also sealed for regions de, uk, which each have its own secrets key"},
	} {
		var rks []sealRegionKey
		for _, r := range tc.regions {
			rks = append(rks, sealRegionKey{region: r})
		}
		if got := alsoSealedLine(rks); got != tc.want {
			t.Errorf("%v: %q, want %q", tc.regions, got, tc.want)
		}
	}
}

func TestPrintMissingRegions(t *testing.T) {
	l := bundleListing{App: "shop", Vars: []listedVar{
		{Key: "A", Kind: "secret", MissingRegions: []string{"uk", "de"}},
		{Key: "B", Kind: "secret"},
		{Key: "C", Kind: "secret", MissingRegions: []string{"uk"}},
	}}
	var buf bytes.Buffer
	printMissingRegions(&buf, l)
	want := "! not sealed for region de: A. set them again with carlos secrets set\n" +
		"! not sealed for region uk: A, C. set them again with carlos secrets set\n"
	if buf.String() != want {
		t.Fatalf("got %q, want %q", buf.String(), want)
	}
	buf.Reset()
	printMissingRegions(&buf, bundleListing{App: "shop", Vars: []listedVar{{Key: "B", Kind: "secret"}}})
	if buf.Len() != 0 {
		t.Fatalf("nothing missing printed %q", buf.String())
	}
}

// rskConsoleRecord publishes the console record with these region key
// fingerprints, as a console start does.
func rskConsoleRecord(t *testing.T, st release.Store, depFP string, regions map[string]string) {
	t.Helper()
	body, err := json.Marshal(moves.ConsoleRecord{V: 1, Protocol: moves.ProtocolVersion, SecretsKeyFP: depFP, RegionSecretsKeyFPs: regions, At: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	rskPutOver(t, st, moves.ConsoleKey, body)
}

// rskPutOver writes key, replacing what is there.
func rskPutOver(t *testing.T, st release.Store, key string, body []byte) {
	t.Helper()
	_, etag, err := st.Get(context.Background(), key)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if _, err := st.Put(context.Background(), key, body, etag); err != nil {
		t.Fatal(err)
	}
}

// getFailStore is a store whose reads of one key fail.
type getFailStore struct {
	release.Store
	key string
}

func (s getFailStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key {
		return nil, "", errors.New("access denied")
	}
	return s.Store.Get(ctx, key)
}

// TestDirectRegionRefusal: a direct write seals to one key, so it refuses
// an app that names a region with a key of its own, and refuses when it
// cannot tell.
func TestDirectRegionRefusal(t *testing.T) {
	ctx := context.Background()
	dep, uk := rskNewPair(t), rskNewPair(t)
	manifest := func(st release.Store, regions ...string) {
		t.Helper()
		m := provision.Manifest{Schema: 1, App: "shop", Domain: "shop.example.com", Regions: regions}
		if err := provision.PutManifest(ctx, st, "bab", "shop", m); err != nil {
			t.Fatal(err)
		}
	}
	const refuseUK = "shop can run in region uk, which has its own secrets key, and a direct write cannot seal for it. unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR in your terminal and run carlos secrets set through a signed-in console"
	const refuseCheck = "cannot check this bucket for region secrets keys, so nothing was set. check your access to the bucket and run the command again"

	// No console record at all, and a record with no region keys: nothing
	// to refuse, whatever the manifest names.
	st := release.NewDirStore(t.TempDir())
	manifest(st, "uk")
	if err := directRegionRefusal(ctx, st, "bab", "shop"); err != nil {
		t.Fatalf("no console record: %v", err)
	}
	rskConsoleRecord(t, st, dep.fp, nil)
	if err := directRegionRefusal(ctx, st, "bab", "shop"); err != nil {
		t.Fatalf("a record with no region keys: %v", err)
	}

	// uk has a key and shop names uk.
	rskConsoleRecord(t, st, dep.fp, map[string]string{"uk": uk.fp})
	if err := directRegionRefusal(ctx, st, "bab", "shop"); err == nil || err.Error() != refuseUK {
		t.Fatalf("err = %v, want %q", err, refuseUK)
	}
	// shop names only a region with no key of its own.
	manifest(st, "de")
	if err := directRegionRefusal(ctx, st, "bab", "shop"); err != nil {
		t.Fatalf("an app that names only de: %v", err)
	}
	// An app with no instances manifest names no region.
	if err := directRegionRefusal(ctx, st, "bab", "other"); err != nil {
		t.Fatalf("an app with no manifest: %v", err)
	}

	// What cannot be read refuses.
	if err := directRegionRefusal(ctx, getFailStore{st, moves.ConsoleKey}, "bab", "shop"); err == nil || err.Error() != refuseCheck {
		t.Fatalf("unreadable record: err = %v, want %q", err, refuseCheck)
	}
	if err := directRegionRefusal(ctx, getFailStore{st, provision.ManifestKey("bab", "shop")}, "bab", "shop"); err == nil || err.Error() != refuseCheck {
		t.Fatalf("unreadable manifest: err = %v, want %q", err, refuseCheck)
	}
	rskPutOver(t, st, moves.ConsoleKey, []byte("{not json"))
	if err := directRegionRefusal(ctx, st, "bab", "shop"); err == nil || err.Error() != refuseCheck {
		t.Fatalf("garbled record: err = %v, want %q", err, refuseCheck)
	}
}

// TestSecretsFingerprintOfAPublicKey: --pubkey prints the fingerprint of
// the public half, the same one the box prints for the private half in its
// host.env. Comparing the two is how an operator checks a region's box
// against the key the console holds for that region.
func TestSecretsFingerprintOfAPublicKey(t *testing.T) {
	uk := rskNewPair(t)
	useTempCredentials(t)
	clearDeploymentEnv(t)

	buf := captureStdout(t)
	RunSecrets([]string{"fingerprint", "-pubkey", uk.pub})
	out := buf.String()
	if want := "that public key has fingerprint " + uk.fp + "\n"; out != want {
		t.Fatalf("output = %q, want %q", out, want)
	}

	env := filepath.Join(t.TempDir(), "host.env")
	if err := os.WriteFile(env, []byte("CARLOS_SECRETS_KEY="+uk.priv+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	onBox, err := secretsKeyFingerprint(env)
	if err != nil || onBox != uk.fp {
		t.Fatalf("the box's fingerprint = %q, %v; want %s", onBox, err, uk.fp)
	}
	if other := rskNewPair(t); other.fp == uk.fp {
		t.Fatal("two keys share a fingerprint")
	}
}

// TestDirectSecretsSetRefusesARegionKeyedApp runs the real direct-mode
// command: with the deployment key in the terminal, an app that names a
// region with a key of its own is refused and nothing is written; an app
// that names none is sealed as before.
func TestDirectSecretsSetRefusesARegionKeyedApp(t *testing.T) {
	if directChildSet() {
		return
	}
	dep, uk := rskNewPair(t), rskNewPair(t)
	dir := t.TempDir()
	st := release.NewDirStore(dir)
	rskConsoleRecord(t, st, dep.fp, map[string]string{"uk": uk.fp})

	// No instances manifest: sealed to the deployment key, one envelope.
	if got := directSealedTo(t, dir, dep.pub); got != dep.fp {
		t.Fatalf("sealed_to = %q, want the deployment key's %s", got, dep.fp)
	}

	// The app names uk: refused, in a fresh store so the check that
	// nothing was written means something.
	dir = t.TempDir()
	st = release.NewDirStore(dir)
	rskConsoleRecord(t, st, dep.fp, map[string]string{"uk": uk.fp})
	m := provision.Manifest{Schema: 1, App: "shop", Domain: "shop.example.com", Regions: []string{"uk"}}
	if err := provision.PutManifest(context.Background(), st, "bab", "shop", m); err != nil {
		t.Fatal(err)
	}
	out := directSetInChild(t, "TestDirectSecretsSetRefusesARegionKeyedApp", dir, dep.pub)
	if want := "shop can run in region uk, which has its own secrets key, and a direct write cannot seal for it."; !strings.Contains(out, want) {
		t.Fatalf("output = %q, want it to contain %q", out, want)
	}
	if strings.Contains(out, "hunter2") {
		t.Fatalf("the refusal carries the value: %q", out)
	}
}

// TestConsoleRefusesARegionKeyAFleetRegistered: the console itself, as its
// binary builds it, does not start when a region is given a key that a
// fleet's owner record lists, however long ago (R1: that key's private half
// is on a customer's boxes).
func TestConsoleRefusesARegionKeyAFleetRegistered(t *testing.T) {
	dep, fleetKey, own := rskNewPair(t), rskNewPair(t), rskNewPair(t)
	tmp := t.TempDir()
	rel := release.NewDirStore(filepath.Join(tmp, "store"))
	// The fleet registered fleetKey once and has replaced it since.
	directFleetRecord(t, rel, "xyz", "away", fleetKey.fp, rskNewPair(t).fp)
	seed, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := release.ParseSigningKey(seed, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := release.ParsePublicKey(pubB64, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	start := func(name, ukPub string) error {
		t.Helper()
		cst, err := console.Open(filepath.Join(tmp, name+".db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cst.Close() })
		_, err = console.NewServer(console.Config{
			Origin:           "http://127.0.0.1:1",
			Keymail:          "http://keymail.invalid",
			Registry:         filepath.Join(tmp, name+"-registry.db"),
			Releases:         rel,
			ReleasePub:       pub,
			Key:              priv,
			AppScheme:        "http",
			SecretsPub:       dep.pub,
			RegionSecretsPub: map[string]string{"uk": ukPub},
		}, cst)
		return err
	}
	err = start("clash", fleetKey.pub)
	if want := "region uk is given a key that fleet away of account xyz registered as its own"; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("NewServer err = %v, want it to contain %q", err, want)
	}
	if err := start("own", own.pub); err != nil {
		t.Fatalf("a region with a key of its own: %v", err)
	}
}
