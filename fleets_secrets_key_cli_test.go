// Tests for `carlos fleets secrets-key`, the SECRETS KEY and STALE columns of
// `carlos fleets ls`, and `carlos secrets fingerprint` (fleet secrets key
// plan Task 4). The first two run the real verbs in-process against a REAL
// console.Server (DirStore, registry, owner record), the shape
// config_e2e_test.go uses, so the CLI's request, the console's answer and
// the printed text are all the production ones.
package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/release"
)

// fskCLI is a real console with the ops account (sqid bab), a logged-in
// credential, a fleet home, and an app shop placed on it.
type fskCLI struct {
	rel     release.Store
	st      *console.Store
	sess    *apiSession
	depPub  string // the deployment's own public key
	account string
}

func fskCLIFixture(t *testing.T) *fskCLI {
	t.Helper()
	useTempCredentials(t)
	clearDeploymentEnv(t)
	t.Setenv("CARLOS_SECRETS_PUBKEY", "")

	tmp := t.TempDir()
	rel := release.NewDirStore(filepath.Join(tmp, "store"))
	_, depPub, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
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
	srv, err = console.NewServer(console.Config{
		Origin:     ts.URL,
		Keymail:    "http://keymail.invalid",
		Registry:   filepath.Join(tmp, "registry.db"),
		Releases:   rel,
		ReleasePub: pub,
		Key:        priv,
		AppScheme:  "http",
		SecretsPub: depPub,
	}, cst)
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
	token, expiresAt := e2eDeviceLogin(t, ts.URL, cst, addr, "fsk@laptop")
	creds, err := loadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	creds.put(credential{Console: ts.URL, Address: addr, Token: token, ExpiresAt: expiresAt})
	if err := creds.save(); err != nil {
		t.Fatal(err)
	}
	fx := &fskCLI{
		rel:     rel,
		st:      cst,
		sess:    &apiSession{c: newConsoleClient(ts.URL, token), console: ts.URL, address: addr},
		depPub:  depPub,
		account: release.OpsAccount,
	}
	buf := captureStdout(t)
	RunFleets([]string{"create", "-bucket", "home-data", "-account", "ops", "home"})
	if err := fx.sess.place(context.Background(), apiAcct{Seg: "ops"}, "shop", "fleet/home"); err != nil {
		t.Fatalf("place shop on home: %v", err)
	}
	buf.Reset()
	return fx
}

// seal is a real envelope for shop sealed to sealedTo's public half ("" for
// the deployment key with no sealed_to, a value from before keys existed).
func (fx *fskCLI) setSecrets(t *testing.T, pubB64 string, names ...string) {
	t.Helper()
	pub, err := appconfig.ParsePublicKey(pubB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	b := appconfig.Binding{Account: fx.account, App: "shop"}
	vars := map[string]appconfig.Var{}
	for _, n := range names {
		if pubB64 == fx.depPub {
			env, err := appconfig.Seal(pub, b, []byte("value"))
			if err != nil {
				t.Fatal(err)
			}
			vars[n] = appconfig.Var{Kind: "secret", Envelope: env}
			continue
		}
		v, err := appconfig.NewSealer(pub, b, true).Seal(b, []byte("value"))
		if err != nil {
			t.Fatal(err)
		}
		vars[n] = v
	}
	if err := appconfig.SetSecret(context.Background(), fx.rel, fx.account, "shop", vars); err != nil {
		t.Fatal(err)
	}
}

func TestFleetsSecretsKeyCLI(t *testing.T) {
	fx := fskCLIFixture(t)

	// A bare key as the argument registers, and the fingerprint is printed.
	priv1, pub1, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	fp1, err := appconfig.PublicFingerprint(pub1)
	if err != nil {
		t.Fatal(err)
	}
	buf := captureStdout(t)
	RunFleets([]string{"secrets-key", "-account", "ops", "home", pub1})
	if want := "registered the secrets key for home. fingerprint " + fp1 + "\n"; !strings.Contains(buf.String(), want) {
		t.Fatalf("output = %q, want it to contain %q", buf.String(), want)
	}

	// The same key again is the no-op row.
	buf.Reset()
	RunFleets([]string{"secrets-key", "-account", "ops", "home", pub1})
	if want := "home already has this secrets key. fingerprint " + fp1 + ". nothing changed\n"; !strings.Contains(buf.String(), want) {
		t.Fatalf("output = %q, want it to contain %q", buf.String(), want)
	}

	// --file with `carlos secrets genkey`'s own output (both lines) registers
	// the PUBKEY line on a second fleet, and never reads the KEY line out.
	fskMakeFleet(t, "away")
	_ = priv1
	priv2, pub2, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	fp2, _ := appconfig.PublicFingerprint(pub2)
	keyFile := filepath.Join(t.TempDir(), "genkey.out")
	if err := os.WriteFile(keyFile, []byte("CARLOS_SECRETS_KEY="+priv2+"\nCARLOS_SECRETS_PUBKEY="+pub2+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	RunFleets([]string{"secrets-key", "-account", "ops", "-file", keyFile, "away"})
	if want := "registered the secrets key for away. fingerprint " + fp2 + "\n"; !strings.Contains(buf.String(), want) {
		t.Fatalf("output = %q, want it to contain %q", buf.String(), want)
	}
	if strings.Contains(buf.String(), priv2) {
		t.Fatalf("output carries the private key: %q", buf.String())
	}

	// The registry holds what was registered.
	fleets, err := fx.sess.listFleets(context.Background(), apiAcct{Seg: "ops"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range fleets {
		got[f.Name] = f.SecretsKeyFP
	}
	if got["home"] != fp1 || got["away"] != fp2 {
		t.Fatalf("listed fingerprints = %v, want home %s away %s", got, fp1, fp2)
	}
}

// fskMakeFleet creates one more fleet through the verb.
func fskMakeFleet(t *testing.T, name string) {
	t.Helper()
	RunFleets([]string{"create", "-bucket", name + "-data", "-account", "ops", name})
}

func TestFleetsSecretsKeyCLIPrintsStaleValues(t *testing.T) {
	fx := fskCLIFixture(t)
	fx.setSecrets(t, fx.depPub, "API_KEY", "CARLOS_STORE_SECRET_KEY")
	_, pub, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	buf := captureStdout(t)
	RunFleets([]string{"secrets-key", "-account", "ops", "home", pub})
	out := buf.String()
	for _, want := range []string{
		"these apps on home hold values its boxes cannot open yet:\n",
		"shop: API_KEY\n",
		"shop: CARLOS_STORE_SECRET_KEY (minted by the console)\n",
		"set each secret again with carlos secrets set --app <app> <var>=<value>. for a credential the console minted, run carlos store rotate --app <app> or carlos email rotate --app <app>\n",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
}

// TestFleetsSecretsKeyCLINamesTheInferenceStep: the console files
// CARLOS_INFERENCE with its minted credentials, and the verb follows the fix
// line with the approved c.fleet_stale_key line, read from the copy note so
// the text is pinned verbatim. An app without it gets no such line.
func TestFleetsSecretsKeyCLINamesTheInferenceStep(t *testing.T) {
	raw, err := os.ReadFile("docs/superpowers/notes/inference-console-copy.md")
	if err != nil {
		t.Fatal(err)
	}
	approved := ""
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "| `c.fleet_stale_key` |") {
			cells := strings.Split(strings.TrimSuffix(strings.TrimSpace(line), " |"), " | ")
			approved = cells[len(cells)-1]
		}
	}
	if approved == "" || approved != fleetKeyStaleInference {
		t.Fatalf("fleetKeyStaleInference = %q, want the approved c.fleet_stale_key %q", fleetKeyStaleInference, approved)
	}

	run := func(t *testing.T, names ...string) string {
		fx := fskCLIFixture(t)
		fx.setSecrets(t, fx.depPub, names...)
		_, pub, err := appconfig.GenerateKey()
		if err != nil {
			t.Fatal(err)
		}
		buf := captureStdout(t)
		RunFleets([]string{"secrets-key", "-account", "ops", "home", pub})
		return buf.String()
	}
	out := run(t, "API_KEY", "CARLOS_INFERENCE")
	for _, want := range []string{
		"shop: API_KEY\n",
		"shop: CARLOS_INFERENCE (minted by the console)\n",
		"for a credential the console minted, run carlos store rotate --app <app> or carlos email rotate --app <app>\n" + approved + "\n",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
	if out := run(t, "API_KEY"); strings.Contains(out, "CARLOS_INFERENCE") {
		t.Fatalf("an app without the inference key got the inference line:\n%s", out)
	}
}

func TestFleetsLsShowsSecretsKey(t *testing.T) {
	fx := fskCLIFixture(t)
	fx.setSecrets(t, fx.depPub, "API_KEY", "DB_PASSWORD")
	ls := func() string {
		buf := captureStdout(t)
		RunFleets([]string{"ls", "-account", "ops"})
		return buf.String()
	}
	row := func(out, fleet string) []string {
		t.Helper()
		for _, line := range strings.Split(out, "\n") {
			if f := strings.Fields(line); len(f) > 0 && f[0] == fleet {
				return f
			}
		}
		t.Fatalf("no row for %s in:\n%s", fleet, out)
		return nil
	}

	out := ls()
	if h := strings.Fields(out[strings.Index(out, "FLEET"):strings.Index(out, "\n"+row(out, "home")[0])]); strings.Join(h, " ") != "FLEET BUCKET SECRETS KEY STALE LABELS PAUSED BOX STATUS TAGS" {
		t.Fatalf("header = %q", h)
	}
	// No key: both columns read "-".
	if f := row(out, "home"); f[2] != "-" || f[3] != "-" {
		t.Fatalf("keyless row = %v, want - and - in the key and stale columns", f)
	}

	priv, pub, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	fp, _ := appconfig.PublicFingerprint(pub)
	buf := captureStdout(t)
	RunFleets([]string{"secrets-key", "-account", "ops", "home", pub})
	buf.Reset()
	out = ls()
	short := strings.TrimPrefix(fp, "sha256:")[:12]
	if f := row(out, "home"); f[2] != short || f[3] != "2" {
		t.Fatalf("keyed row = %v, want %s and 2", f, short)
	}
	if strings.Contains(out, fp) || strings.Contains(out, priv) {
		t.Fatalf("ls prints more than the short fingerprint:\n%s", out)
	}

	// The two secrets set again, sealed to the fleet's key, clear the count.
	fx.setSecrets(t, pub, "API_KEY", "DB_PASSWORD")
	if f := row(ls(), "home"); f[2] != short || f[3] != "-" {
		t.Fatalf("after re-sealing, row = %v, want %s and -", f, short)
	}
}

func TestFleetsSecretsKeyFromFileGrammar(t *testing.T) {
	priv, pub, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for name, body := range map[string]string{
		"bare":        pub + "\n",
		"line":        "CARLOS_SECRETS_PUBKEY=" + pub + "\n",
		"genkey":      "CARLOS_SECRETS_KEY=" + priv + "\nCARLOS_SECRETS_PUBKEY=" + pub + "\n",
		"quoted":      "export CARLOS_SECRETS_PUBKEY=\"" + pub + "\"\n",
		"commented":   "# the fleet key\n\nCARLOS_SECRETS_PUBKEY=" + pub + "\n",
		"no newline":  pub,
		"crlf":        "CARLOS_SECRETS_PUBKEY=" + pub + "\r\n",
		"blank first": "\n  " + pub + "  \n",
	} {
		got, err := readFleetPubKeyFile(write(strings.ReplaceAll(name, " ", "_"), body))
		if err != nil || got != pub {
			t.Errorf("%s: got %q, %v, want the key", name, got, err)
		}
	}
	// A file holding only the private key is not a public key.
	got, err := readFleetPubKeyFile(write("privonly", "CARLOS_SECRETS_KEY="+priv+"\n"))
	if err == nil && got != "" {
		if _, perr := appconfig.ParsePublicKey(got, "x"); perr == nil {
			t.Errorf("a private-key-only file yielded a parseable public key")
		}
	}
	if _, err := readFleetPubKeyFile(filepath.Join(dir, "missing")); err == nil {
		t.Error("a missing file read without error")
	}
}

func TestSecretsFingerprintReadsHostEnv(t *testing.T) {
	priv, pub, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	fp, err := appconfig.PublicFingerprint(pub)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	env := filepath.Join(dir, "host.env")
	body := "CARLOS_EDGE=1\n# the fleet key\nexport CARLOS_SECRETS_KEY=\"" + priv + "\"\nOTHER=x\n"
	if err := os.WriteFile(env, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	// No network: the credential file points nowhere and no console exists.
	useTempCredentials(t)
	clearDeploymentEnv(t)

	buf := captureStdout(t)
	RunSecrets([]string{"fingerprint", "-file", env})
	out := buf.String()
	if want := "the secrets key in " + env + " has fingerprint " + fp + "\n"; !strings.Contains(out, want) {
		t.Fatalf("output = %q, want it to contain %q", out, want)
	}
	if want := "carlos fleets ls shows the first 12 characters after sha256:\n"; !strings.Contains(out, want) {
		t.Fatalf("output = %q, want it to contain %q", out, want)
	}
	if strings.Contains(out, priv) || strings.Contains(out, pub) {
		t.Fatalf("output carries key material: %q", out)
	}

	// The errors name the file and never the key.
	if _, err := secretsKeyFingerprint(filepath.Join(dir, "missing.env")); err == nil || !strings.Contains(err.Error(), "cannot read "+filepath.Join(dir, "missing.env")+". run this as a user who can read it") {
		t.Errorf("missing file error = %v", err)
	}
	empty := filepath.Join(dir, "empty.env")
	os.WriteFile(empty, []byte("OTHER=x\n"), 0o600)
	if _, err := secretsKeyFingerprint(empty); err == nil || !strings.Contains(err.Error(), empty+" has no CARLOS_SECRETS_KEY. add the fleet's private key there") {
		t.Errorf("no-key error = %v", err)
	}
	bad := filepath.Join(dir, "bad.env")
	os.WriteFile(bad, []byte("CARLOS_SECRETS_KEY=not-a-key-SECRETVALUE\n"), 0o600)
	err = nil
	if _, err = secretsKeyFingerprint(bad); err == nil || !strings.Contains(err.Error(), "the CARLOS_SECRETS_KEY in "+bad+" is not a valid secrets key. make a new pair with carlos secrets genkey") {
		t.Errorf("bad-key error = %v", err)
	}
	if err != nil && strings.Contains(err.Error(), "SECRETVALUE") {
		t.Errorf("bad-key error echoes the key: %v", err)
	}
}

// TestSecretsSetSendsSealedTo: API-mode `secrets set` seals to the key the
// console serves and sends that key's fingerprint as sealed_to, which the
// console stores with the value: the fleet's own key, v2, for an app on a
// fleet, and the deployment key for an app placed nowhere.
func TestSecretsSetSendsSealedTo(t *testing.T) {
	fx := fskCLIFixture(t)
	privB64, pub, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	fp, _ := appconfig.PublicFingerprint(pub)
	captureStdout(t)
	RunFleets([]string{"secrets-key", "-account", "ops", "home", pub})

	runCapturingRealStdout(t, func() {
		runSecretsSet([]string{"-account", "ops", "-app", "shop", "API_KEY=hunter2"})
	})
	m, err := appconfig.Get(context.Background(), fx.rel, fx.account, "shop")
	if err != nil {
		t.Fatal(err)
	}
	v := m.Vars["API_KEY"]
	if v.SealedTo != fp {
		t.Fatalf("stored sealed_to = %q, want home's %s", v.SealedTo, fp)
	}
	if !appconfig.EnvelopeBound(v.Envelope) {
		t.Fatal("a fleet app's secret was sealed v1")
	}
	priv, _ := appconfig.ParsePrivateKey(privB64, "test")
	if got, err := appconfigtest.Open(t, priv, appconfig.Binding{Account: fx.account, App: "shop"}, v.Envelope); err != nil || string(got) != "hunter2" {
		t.Fatalf("home's private key does not open the value: %q %v", got, err)
	}

	// An app placed nowhere: the deployment key, and its fingerprint.
	if _, err := fx.st.CreateAppIn(console.OpsAccountID, "other", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	runCapturingRealStdout(t, func() {
		runSecretsSet([]string{"-account", "ops", "-app", "other", "API_KEY=hunter2"})
	})
	m, err = appconfig.Get(context.Background(), fx.rel, fx.account, "other")
	if err != nil {
		t.Fatal(err)
	}
	depFP, _ := appconfig.PublicFingerprint(fx.depPub)
	if got := m.Vars["API_KEY"].SealedTo; got != depFP {
		t.Fatalf("platform app sealed_to = %q, want the deployment key %s", got, depFP)
	}
}

// TestSecretsSetOnKeylessFleetNamesTheFleet: a console that serves no key
// because the app's fleet has none says which fleet, and the CLI names it in
// the fix; with no fleet named, the fleet stays a placeholder.
func TestSecretsSetOnKeylessFleetNamesTheFleet(t *testing.T) {
	fx := fskCLIFixture(t)
	cfg, err := fx.sess.configGet(context.Background(), apiAcct{Seg: "ops"}, "shop", "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SecretsKeylessFleet != "home" || cfg.SecretsPubkey != "" {
		t.Fatalf("config GET = keyless %q pubkey %q, want home and none", cfg.SecretsKeylessFleet, cfg.SecretsPubkey)
	}
	_, err = secretsKeyFromConfig(cfg, "shop")
	want := "the console serves no secrets key for shop. if shop is placed on a fleet, run carlos fleets secrets-key home <pubkey>. otherwise set CARLOS_SECRETS_PUBKEY in your terminal"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
	_, err = secretsKeyFromConfig(apiConfig{}, "shop")
	want = "the console serves no secrets key for shop. if shop is placed on a fleet, run carlos fleets secrets-key <fleet> <pubkey>. otherwise set CARLOS_SECRETS_PUBKEY in your terminal"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
}
