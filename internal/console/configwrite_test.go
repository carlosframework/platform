package console

// The shared config write check (configwrite.go): every refusal it can make
// carries the JSON door's exact answer, and none carries content.

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/release"
)

// cwMarker is the content every refusal below must never echo.
const cwMarker = "cw-content-marker-7f3a"

// cwJSONBody is the body the JSON door writes for ref.
func cwJSONBody(ref *configRefusal) string {
	rec := httptest.NewRecorder()
	ref.writeJSONDoor(rec, httptest.NewRequest(http.MethodPut, "/", nil))
	return rec.Body.String()
}

func TestCheckConfigSetsCodes(t *testing.T) {
	fx, token := configFixture(t, "code-cw-codes")
	_, _, envelope := sealedFor(t, "irrelevant")

	type set = map[string]configVarIn
	cases := []struct {
		name string
		env  string
		set  set
		code configRefusalCode
		v    string
	}{
		{"environment default", "default", set{"A": {Kind: "env", Value: "1"}}, configRefusalEnvDefault, ""},
		{"environment name", "Staging Prod", set{"A": {Kind: "env", Value: "1"}}, configRefusalEnvName, ""},
		{"var name", "", set{"9BAD": {Kind: "env", Value: "1"}}, configRefusalVarName, "9BAD"},
		{"var value", "", set{"A": {Kind: "env", Value: "one\ntwo"}}, configRefusalVarValue, "A"},
		{"env envelope", "", set{"A": {Kind: "env", Value: "1", Envelope: envelope}}, configRefusalEnvEnvelope, "A"},
		{"secret envelope", "", set{"A": {Kind: "secret", Envelope: "not base64 at all!!"}}, configRefusalSecretEnvelope, "A"},
		{"secret plaintext", "", set{"A": {Kind: "secret", Envelope: envelope, Value: "hunter2"}}, configRefusalSecretPlaintext, "A"},
		{"var kind", "", set{"A": {Kind: "sekret", Value: "1"}}, configRefusalVarKind, "A"},
		// Order: sorted names, the name before the kind.
		{"sorted: first name refuses", "", set{"Z": {Kind: "sekret"}, "A": {Kind: "env", Envelope: envelope}}, configRefusalEnvEnvelope, "A"},
		{"name before kind", "", set{"9X": {Kind: "sekret"}}, configRefusalVarName, "9X"},
		// The environment is checked before any var.
		{"environment before vars", "default", set{"9X": {Kind: "sekret"}}, configRefusalEnvDefault, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ref := checkConfigEnvironment(c.env)
			if ref == nil {
				_, _, ref = checkConfigSets(c.set)
			}
			if ref == nil {
				t.Fatal("not refused")
			}
			if ref.Code != c.code || ref.Status != http.StatusBadRequest || ref.Var != c.v {
				t.Fatalf("refusal = %+v, want code %s, 400, var %q", ref, c.code, c.v)
			}
			wire := map[string]any{}
			for k, v := range c.set {
				wire[k] = map[string]string{"kind": v.Kind, "value": v.Value, "envelope": v.Envelope}
			}
			body := map[string]any{"set": wire}
			if c.env != "" {
				body["environment"] = c.env
			}
			status, got := putRaw(t, configURL(fx, "titogo"), body, token)
			if status != ref.Status || got != cwJSONBody(ref) {
				t.Fatalf("door = %d %q, shared check = %d %q", status, got, ref.Status, cwJSONBody(ref))
			}
		})
	}
	if _, found := storedManifest(t, fx, "titogo"); found {
		t.Fatal("a refused write stored a manifest")
	}
}

func TestCheckConfigSetsBuildsFieldByField(t *testing.T) {
	_, _, envelope := sealedFor(t, "irrelevant")
	keys, sets, ref := checkConfigSets(map[string]configVarIn{
		"B": {Kind: "env", Value: "1", SealedTo: "fp"},
		"A": {Kind: "secret", Envelope: envelope, SealedTo: "fp"},
	})
	if ref != nil {
		t.Fatal(ref.Msg)
	}
	if strings.Join(keys, ",") != "A,B" {
		t.Fatalf("keys = %v, want sorted", keys)
	}
	if !sets["B"].Equal(appconfig.Var{Kind: "env", Value: "1"}) || !sets["A"].Equal(appconfig.Var{Kind: "secret", Envelope: envelope, SealedTo: "fp"}) {
		t.Fatalf("sets = %+v", sets)
	}
}

// cwFailStore fails every write.
type cwFailStore struct{ release.Store }

func (cwFailStore) Put(context.Context, string, []byte, string) (string, error) {
	return "", errors.New("store down")
}

func TestWriteConfigNeverEchoesContent(t *testing.T) {
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })

	type outcome struct {
		name    string
		ref     *configRefusal
		code    configRefusalCode
		content []string
	}
	var got []outcome

	// The shared checks, each fed content it must not repeat.
	_, _, envelope := sealedFor(t, cwMarker)
	for _, c := range []struct {
		name string
		v    configVarIn
		code configRefusalCode
	}{
		{"var value", configVarIn{Kind: "env", Value: cwMarker + "\nx"}, configRefusalVarValue},
		{"env envelope", configVarIn{Kind: "env", Value: cwMarker, Envelope: envelope}, configRefusalEnvEnvelope},
		{"secret envelope", configVarIn{Kind: "secret", Envelope: cwMarker + "!!"}, configRefusalSecretEnvelope},
		{"secret plaintext", configVarIn{Kind: "secret", Envelope: envelope, Value: cwMarker}, configRefusalSecretPlaintext},
		{"var kind", configVarIn{Kind: "sekret", Value: cwMarker, Envelope: envelope}, configRefusalVarKind},
	} {
		_, _, ref := checkConfigSets(map[string]configVarIn{"A": c.v})
		got = append(got, outcome{c.name, ref, c.code, []string{cwMarker, envelope}})
	}

	// writeConfig's own refusals: a fleet app.
	fx, _, k := skFleetShop(t, "code-cw-fleet", true)
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatalf("account: %v %v", acct, err)
	}
	ctx := context.Background()
	write := func(app, envName string, want *appconfig.BundleVersion, in map[string]configVarIn, unset []string) *configRefusal {
		t.Helper()
		_, ref := fx.srv.writeConfig(ctx, acct, app, envName, want, in, unset)
		if n := acctLockHolders(fx.srv, acct.Sqid); n != 0 {
			t.Fatalf("account lock held by %d after writeConfig", n)
		}
		return ref
	}
	v2 := skSeal(t, fx, k.pub, true)
	v1 := skSeal(t, fx, k.pub, false)
	depPub, depFP := mustTestSecretsKey()
	wrong := skSeal(t, fx, depPub, true)
	csb3, kemFP := csb3For(t, fx.sqid, "shop", cwMarker)
	secret := cwSecret
	got = append(got,
		outcome{"sealed unchecked", write("shop", "", nil, secret(v2, ""), nil), configRefusalSealedUnchecked, []string{v2}},
		outcome{"sealed wrong key (fleet)", write("shop", "", nil, secret(wrong, depFP), nil), configRefusalSealedWrongKey, []string{wrong}},
		outcome{"sealed old", write("shop", "", nil, secret(v1, k.fp), nil), configRefusalSealedOld, []string{v1}},
		outcome{"sealed format", write("shop", "", nil, secret(csb3, kemFP), nil), configRefusalSealedFormat, []string{csb3}},
		outcome{"not found", write("ghost", "", nil, secret(v2, k.fp), nil), configRefusalNotFound, []string{v2}},
		outcome{"seal key", func() *configRefusal {
			_, ref := fx.srv.writeConfig(ctx, &Account{Sqid: "zzzz"}, "shop", "", nil, secret(v2, k.fp), nil)
			return ref
		}(), configRefusalSealKey, []string{v2}},
		outcome{"nothing to remove", write("shop", "", nil, nil, []string{"GONE"}), configRefusalNothingToRemove, nil},
	)
	// A landed write, then one at a version the bundle has left.
	if ref := write("shop", "", nil, secret(v2, k.fp), nil); ref != nil {
		t.Fatalf("good write refused: %+v", ref)
	}
	_, ver, err := appconfig.GetBundle(ctx, fx.rel, fx.sqid, "shop", "")
	if err != nil {
		t.Fatal(err)
	}
	stale := appconfig.BundleVersion{}
	plain := map[string]configVarIn{"PORT": {Kind: "env", Value: cwMarker}}
	got = append(got, outcome{"conflict", write("shop", "", &stale, plain, nil), configRefusalConflict, []string{cwMarker}})
	if ref := write("shop", "", &ver, plain, nil); ref != nil {
		t.Fatalf("write at the current version refused: %+v", ref)
	}
	if m := skStored(t, fx); m.Vars["PORT"].Value != cwMarker || m.Vars["API_KEY"].Envelope != v2 {
		t.Fatalf("stored = %+v", m.Vars)
	}
	// A store that will not write.
	fx.srv.cfg.Releases = cwFailStore{fx.srv.cfg.Releases}
	got = append(got, outcome{"store", write("shop", "", nil, plain, nil), configRefusalStore, []string{cwMarker}})

	// A keyless fleet, and a platform app's wrong key.
	fx2, _, _ := skFleetShop(t, "code-cw-keyless", false)
	acct2, err := fx2.st.AccountBySqid(fx2.sqid)
	if err != nil || acct2 == nil {
		t.Fatalf("account: %v %v", acct2, err)
	}
	if _, err := fx2.st.CreateAppIn(OpsAccountID, "plat", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	wrong2 := skSeal(t, fx2, skNewKey(t).pub, true)
	_, ref := fx2.srv.writeConfig(ctx, acct2, "shop", "", nil, secret(wrong2, depFP), nil)
	got = append(got, outcome{"keyless fleet", ref, configRefusalKeylessFleet, []string{wrong2}})
	_, ref = fx2.srv.writeConfig(ctx, acct2, "plat", "", nil, secret(wrong2, "not-the-deployment-key"), nil)
	got = append(got, outcome{"sealed wrong key (platform)", ref, configRefusalSealedWrongKey, []string{wrong2}})

	seen := map[configRefusalCode]bool{}
	for _, o := range got {
		if o.ref == nil {
			t.Fatalf("%s: not refused", o.name)
		}
		if o.ref.Code != o.code {
			t.Fatalf("%s: code = %s (%q), want %s", o.name, o.ref.Code, o.ref.Msg, o.code)
		}
		seen[o.code] = true
		for _, c := range o.content {
			if strings.Contains(o.ref.Msg, c) {
				t.Errorf("%s: Msg %q echoes content", o.name, o.ref.Msg)
			}
			if strings.Contains(logs.String(), c) {
				t.Errorf("%s: the log echoes content: %s", o.name, logs.String())
			}
		}
	}
	// Every code but the environment's (no content to echo) was exercised.
	for _, c := range []configRefusalCode{
		configRefusalVarValue, configRefusalEnvEnvelope, configRefusalSecretEnvelope,
		configRefusalSecretPlaintext, configRefusalVarKind, configRefusalKeylessFleet,
		configRefusalSealedWrongKey, configRefusalSealedUnchecked, configRefusalSealedOld,
		configRefusalSealedFormat, configRefusalNotFound, configRefusalConflict,
		configRefusalNothingToRemove, configRefusalStore, configRefusalSealKey,
	} {
		if !seen[c] {
			t.Errorf("code %s not exercised", c)
		}
	}
}

// cwSecret is one sealed var, API_KEY, in the wire shape.
func cwSecret(env, fp string) map[string]configVarIn {
	return map[string]configVarIn{"API_KEY": {Kind: "secret", Envelope: env, SealedTo: fp}}
}

// TestWriteConfigValidatesItsInput: the shared writer runs the checks
// itself, so a caller that never called checkConfigSets still cannot store
// plaintext on a secret, a malformed envelope, an envelope on an ordinary
// var, or a secret sealed to the wrong key. Each refusal leaves the bundle
// and the generation object exactly as they were, at want nil and at the
// bundle's current version.
func TestWriteConfigValidatesItsInput(t *testing.T) {
	fx, _, k := skFleetShop(t, "code-cw-validates", true)
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatalf("account: %v %v", acct, err)
	}
	ctx := context.Background()
	good := skSeal(t, fx, k.pub, true)
	if _, ref := fx.srv.writeConfig(ctx, acct, "shop", "", nil, cwSecret(good, k.fp), nil); ref != nil {
		t.Fatalf("seed write refused: %+v", ref)
	}
	depPub, depFP := mustTestSecretsKey()
	wrong := skSeal(t, fx, depPub, true)
	etags := func() (bundle, gen string) {
		t.Helper()
		_, ver, err := appconfig.GetBundle(ctx, fx.rel, fx.sqid, "shop", "")
		if err != nil || !ver.Found {
			t.Fatalf("bundle: %+v %v", ver, err)
		}
		_, gen, err = fx.rel.Get(ctx, appconfig.GenKey(fx.sqid, "shop"))
		if err != nil {
			t.Fatalf("generation: %v", err)
		}
		return ver.ETag, gen
	}
	cases := []struct {
		name string
		in   map[string]configVarIn
		code configRefusalCode
	}{
		{"plaintext on a secret", map[string]configVarIn{"API_KEY": {Kind: "secret", Envelope: good, SealedTo: k.fp, Value: "hunter2"}}, configRefusalSecretPlaintext},
		{"malformed envelope", cwSecret("not base64 at all!!", k.fp), configRefusalSecretEnvelope},
		{"envelope on an ordinary var", map[string]configVarIn{"PORT": {Kind: "env", Value: "8080", Envelope: good}}, configRefusalEnvEnvelope},
		{"secret sealed to the wrong key", cwSecret(wrong, depFP), configRefusalSealedWrongKey},
	}
	for _, c := range cases {
		for _, atVersion := range []bool{false, true} {
			bundle0, gen0 := etags()
			var want *appconfig.BundleVersion
			if atVersion {
				want = &appconfig.BundleVersion{Found: true, ETag: bundle0}
			}
			_, ref := fx.srv.writeConfig(ctx, acct, "shop", "", want, c.in, nil)
			if ref == nil || ref.Code != c.code {
				t.Fatalf("%s (at version %v): refusal = %+v, want %s", c.name, atVersion, ref, c.code)
			}
			if bundle, gen := etags(); bundle != bundle0 || gen != gen0 {
				t.Fatalf("%s (at version %v): bundle %s -> %s, generation %s -> %s; a refusal wrote", c.name, atVersion, bundle0, bundle, gen0, gen)
			}
		}
	}
	m := skStored(t, fx)
	if len(m.Vars) != 1 || !m.Vars["API_KEY"].Equal(appconfig.Var{Kind: "secret", Envelope: good, SealedTo: k.fp}) {
		t.Fatalf("stored = %+v, want only the seed", m.Vars)
	}
	// A valid write at the version just read lands: the refusals above are
	// the checks, not a writer that never writes.
	bundle0, _ := etags()
	if _, ref := fx.srv.writeConfig(ctx, acct, "shop", "", &appconfig.BundleVersion{Found: true, ETag: bundle0}, map[string]configVarIn{"PORT": {Kind: "env", Value: "8080"}}, nil); ref != nil {
		t.Fatalf("valid write at version refused: %+v", ref)
	}
}
