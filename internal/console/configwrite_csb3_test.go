package console

// Before activation nothing writes CSB3 (PQ secrets spec decisions 8 and
// 12): every console writer refuses a CSB3 envelope for every placement,
// under the write lock and before anything is stored, and the fleet branch
// accepts exactly CSB2.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/secretseal"
)

// csb3For seals plain as a CSB3 envelope for acct/app to a fresh KEM key,
// returning the envelope and that key's fingerprint.
func csb3For(t *testing.T, acct, app, plain string) (envelope, kemFP string) {
	t.Helper()
	k, err := secretseal.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	env, err := secretseal.Seal(k.PublicKey(), secretseal.Binding{Account: acct, App: app}, []byte(plain))
	if err != nil {
		t.Fatal(err)
	}
	if v := appconfig.EnvelopeVersionOf(env); v != appconfig.EnvelopeCSB3 {
		t.Fatalf("secretseal.Seal wrote %v, want CSB3", v)
	}
	return env, k.PublicKey().Fingerprint()
}

// shopRaw is shop's default bundle exactly as stored, "" when absent.
func shopRaw(t *testing.T, fx *consoleFixture) string {
	t.Helper()
	raw, _, err := fx.rel.Get(context.Background(), appconfig.Key(fx.sqid, "shop"))
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestConfigWriteRefusesCSB3EveryPlacement(t *testing.T) {
	ctx := context.Background()
	type placement struct {
		name     string
		fx       *consoleFixture
		token    string
		sealedTo func(kemFP string) string
	}
	var ps []placement

	// Placed nowhere, on a console with a deployment key: an absent
	// sealed_to is today's accepted shape, and the deployment key's own.
	_, depFP := mustTestSecretsKey()
	for _, c := range []struct {
		name, code string
		sealedTo   func(string) string
	}{
		{"nowhere, deployment key, no sealed_to", "code-csb3-nowhere-bare", func(string) string { return "" }},
		{"nowhere, deployment key, sealed_to the deployment key", "code-csb3-nowhere-dep", func(string) string { return depFP }},
	} {
		fx, token, _ := fskFixture(t, c.code)
		if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
			t.Fatal(err)
		}
		ps = append(ps, placement{c.name, fx, token, c.sealedTo})
	}
	// Placed nowhere, on a console without one: today it accepts any
	// sealed_to, having nothing to compare.
	fx, token, _ := fskFixture(t, "code-csb3-nokey")
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.SecretsPub = ""
	ps = append(ps, placement{"nowhere, no deployment key", fx, token, func(kemFP string) string { return kemFP }})
	// A fleet app, with sealed_to the fleet's own P-256 fingerprint (the
	// carried Task 3 finding) and with the KEM key's.
	fx, token, k := skFleetShop(t, "code-csb3-fleetfp", true)
	ps = append(ps, placement{"fleet, sealed_to the fleet key", fx, token, func(string) string { return k.fp }})
	fx, token, _ = skFleetShop(t, "code-csb3-kemfp", true)
	ps = append(ps, placement{"fleet, sealed_to the KEM key", fx, token, func(kemFP string) string { return kemFP }})

	for _, p := range ps {
		t.Run(p.name, func(t *testing.T) {
			acct, err := p.fx.st.AccountBySqid(p.fx.sqid)
			if err != nil || acct == nil {
				t.Fatalf("account: %v %v", acct, err)
			}
			if status, out := putJSON(t, configURL(p.fx, "shop"), map[string]any{"set": map[string]any{"PORT": map[string]string{"kind": "env", "value": "8080"}}}, p.token); status != http.StatusOK {
				t.Fatalf("seed PUT = %d %v", status, out)
			}
			before := shopRaw(t, p.fx)
			env, kemFP := csb3For(t, p.fx.sqid, "shop", "value")
			sealedTo := p.sealedTo(kemFP)

			_, ref := p.fx.srv.writeConfig(ctx, acct, "shop", "", nil, cwSecret(env, sealedTo), nil)
			if ref == nil || ref.Code != configRefusalSealedFormat || ref.Var != "API_KEY" || ref.Status != http.StatusBadRequest {
				t.Fatalf("writeConfig refusal = %+v, want sealed-format 400 on API_KEY", ref)
			}
			if n := acctLockHolders(p.fx.srv, acct.Sqid); n != 0 {
				t.Fatalf("account lock held by %d after the refusal", n)
			}
			status, out := skPutSecret(t, p.fx, p.token, "API_KEY", env, sealedTo)
			want := envFill(copyWriteSealedFormatAPI, "name", "API_KEY")
			if status != http.StatusBadRequest || out["error"] != want {
				t.Fatalf("PUT = %d %v, want 400 %q", status, out, want)
			}
			if after := shopRaw(t, p.fx); after != before {
				t.Fatalf("a refused CSB3 write changed the bundle:\nbefore %s\nafter  %s", before, after)
			}
		})
	}
}

func TestConfigWriteMixedCSB3RefusedWhole(t *testing.T) {
	fx, token, k := skFleetShop(t, "code-csb3-mixed", true)
	csb2 := skSeal(t, fx, k.pub, true)
	csb3, _ := csb3For(t, fx.sqid, "shop", "b")
	before := shopRaw(t, fx)
	status, out := putJSON(t, configURL(fx, "shop"), map[string]any{"set": map[string]any{
		"A": map[string]string{"kind": "secret", "envelope": csb2, "sealed_to": k.fp},
		"B": map[string]string{"kind": "secret", "envelope": csb3, "sealed_to": k.fp},
	}}, token)
	want := envFill(copyWriteSealedFormatAPI, "name", "B")
	if status != http.StatusBadRequest || out["error"] != want {
		t.Fatalf("PUT = %d %v, want 400 %q", status, out, want)
	}
	if after := shopRaw(t, fx); after != before {
		t.Fatalf("a refused mixed PUT stored something:\nbefore %s\nafter  %s", before, after)
	}
}

func TestConfigWriteFleetAcceptsExactlyCSB2(t *testing.T) {
	fx, token, k := skFleetShop(t, "code-csb3-exactly", true)
	// CSB2 to the fleet key: stored, as today.
	csb2 := skSeal(t, fx, k.pub, true)
	if status, out := skPutSecret(t, fx, token, "API_KEY", csb2, k.fp); status != http.StatusOK {
		t.Fatalf("CSB2 PUT = %d %v", status, out)
	}
	if got := skStored(t, fx).Vars["API_KEY"]; got.Envelope != csb2 || got.SealedTo != k.fp {
		t.Fatalf("stored = %+v", got)
	}
	// v1: sealed-old, its sentence unchanged.
	status, out := skPutSecret(t, fx, token, "OLD", skSeal(t, fx, k.pub, false), k.fp)
	want := "OLD was sealed in an older format that home's boxes do not accept. upgrade the carlos CLI and set OLD again"
	if status != http.StatusBadRequest || out["error"] != want {
		t.Fatalf("v1 PUT = %d %v, want 400 %q", status, out, want)
	}
	// CSB3: sealed-format.
	csb3, _ := csb3For(t, fx.sqid, "shop", "value")
	status, out = skPutSecret(t, fx, token, "NEW", csb3, k.fp)
	if want := envFill(copyWriteSealedFormatAPI, "name", "NEW"); status != http.StatusBadRequest || out["error"] != want {
		t.Fatalf("CSB3 PUT = %d %v, want 400 %q", status, out, want)
	}
	m := skStored(t, fx)
	if _, ok := m.Vars["OLD"]; ok {
		t.Fatal("stored OLD")
	}
	if _, ok := m.Vars["NEW"]; ok {
		t.Fatal("stored NEW")
	}
}

// TestConfigFleetBranchRequiresCSB2 pins the fleet branch on its own (the
// carried Task 3 finding): EnvelopeBound covers CSB3 too, so the branch
// names CSB2. A CSB3 envelope with the fleet's fingerprint, reaching the
// branch past the sealed-format check, is still refused there.
func TestConfigFleetBranchRequiresCSB2(t *testing.T) {
	fx, _, k := skFleetShop(t, "code-csb3-branch", true)
	csb3, _ := csb3For(t, fx.sqid, "shop", "value")
	ref := configCheckFleetVar("API_KEY", "shop", "home", k.fp, appconfig.Var{Kind: "secret", Envelope: csb3, SealedTo: k.fp})
	if ref == nil || ref.Code != configRefusalSealedOld || ref.Var != "API_KEY" {
		t.Fatalf("fleet branch on CSB3 = %+v, want sealed-old on API_KEY", ref)
	}
	if ref := configCheckFleetVar("API_KEY", "shop", "home", k.fp, appconfig.Var{Kind: "secret", Envelope: skSeal(t, fx, k.pub, true), SealedTo: k.fp}); ref != nil {
		t.Fatalf("fleet branch on CSB2 = %+v, want accepted", ref)
	}
}

func TestEnvFormRefusesCSB3(t *testing.T) {
	e := newEnvFx(t)
	e.saving()
	f := envFields(t, e.page(t))
	csb3, _ := csb3For(t, e.fx.sqid, "shop", "value")
	replaced := e.seal(t, "new-stripe")
	f.Set("env.default.STRIPE_KEY", replaced)
	f.Set("newenv.default.API_KEY", csb3)
	f.Set("fp.default.API_KEY", f.Get("sealed_to"))
	f.Set("val.default.LOG_LEVEL", "warn")
	status, body := e.post(t, f, "save")
	if status != http.StatusBadRequest {
		t.Fatalf("save = %d:\n%s", status, envBanner(body))
	}
	want := strings.ReplaceAll(envFill(copyWriteSealedFormatForm, "name", "API_KEY"), "'", "&#39;")
	if got := envBanner(body); got != want {
		t.Fatalf("banner = %q, want %q", got, want)
	}
	// Every secret on the page is dropped from the draft, the ordinary edit
	// kept.
	mustNotContain(t, body, csb3, replaced, `name="newenv.`, `class="env-outcome"`)
	mustContain(t, envSection(t, body), `value="warn"`)
	if w := e.written(); len(w) != 0 {
		t.Fatalf("a refused save wrote %v", w)
	}
	if m := e.stored(t); m.Vars["STRIPE_KEY"].Envelope != e.envelope || m.Vars["LOG_LEVEL"].Value != "info" || len(m.Vars) != 2 {
		t.Fatalf("stored moved: %+v", m.Vars)
	}
}

// forkCSB3Source writes titogo's environment src raw, with the given vars.
func forkCSB3Source(t *testing.T, fx *consoleFixture, vars map[string]appconfig.Var) {
	t.Helper()
	raw, err := json.Marshal(appconfig.Manifest{Schema: 1, App: "titogo", Vars: vars})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), appconfig.EnvironmentKey("bab", "titogo", "src"), raw, ""); err != nil {
		t.Fatal(err)
	}
}

func forkTargetMissing(t *testing.T, fx *consoleFixture) {
	t.Helper()
	if _, _, found, err := appconfig.GetEnvironment(context.Background(), fx.rel, "bab", "titogo", "crew"); err != nil || found {
		t.Fatalf("destination after a refused fork: found %v, err %v", found, err)
	}
}

func TestAPIEnvForkRefusesRetainedCSB3(t *testing.T) {
	fx, _ := instanceFixture(t, "code-csb3-fork")
	owner := cliToken(t, fx, "paul@keymail.dev", "code-csb3-fork-owner")
	csb3, _ := csb3For(t, "bab", "titogo", "value")
	_, _, csb2 := sealedFor(t, "s")
	forkCSB3Source(t, fx, map[string]appconfig.Var{
		"OWN": {Kind: "env", Value: "1"}, "S2": {Kind: "secret", Envelope: csb2}, "PQ": {Kind: "secret", Envelope: csb3},
	})
	status, _, out := rawReq(t, http.MethodPost, envDoorURL(fx, "/fork"), owner, `{"from":"src","to":"crew","scope":"alta"}`)
	want := envFill(copyForkSealedFormat, "env", "src", "names", "PQ")
	var got struct{ Error string }
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("fork body %q: %v", out, err)
	}
	if status != http.StatusConflict || got.Error != want {
		t.Fatalf("fork = %d %s, want 409 %q", status, out, want)
	}
	if strings.Contains(out, csb3) {
		t.Fatal("the refusal echoes the envelope")
	}
	forkTargetMissing(t, fx)
}

// When no retained CSB3 var has a valid stored name, the refusal is the
// approved fork.sealedformat.allbadnames sentence, word for word: a count,
// no list, and nothing opening on "and".
func TestAPIEnvForkRefusalAllBadNames(t *testing.T) {
	fx, _ := instanceFixture(t, "code-csb3-fork-allbad")
	owner := cliToken(t, fx, "paul@keymail.dev", "code-csb3-fork-allbad-owner")
	one, _ := csb3For(t, "bab", "titogo", "1")
	two, _ := csb3For(t, "bab", "titogo", "2")
	forkCSB3Source(t, fx, map[string]appconfig.Var{
		"A\nB": {Kind: "secret", Envelope: one}, "x y": {Kind: "secret", Envelope: two},
	})
	status, _, out := rawReq(t, http.MethodPost, envDoorURL(fx, "/fork"), owner, `{"from":"src","to":"crew","scope":"alta"}`)
	var got struct{ Error string }
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("fork body %q: %v", out, err)
	}
	const want = "Environment src holds 2 secrets sealed with the post-quantum format (CSB3), which this deployment doesn't accept yet. Their stored names aren't valid variable names, so they aren't listed. Nothing was forked."
	if status != http.StatusConflict || got.Error != want {
		t.Fatalf("fork = %d %q, want 409 %q", status, got.Error, want)
	}
	forkTargetMissing(t, fx)
}

func TestAPIEnvForkRefusalNeverEchoesBadNames(t *testing.T) {
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })

	fx, _ := instanceFixture(t, "code-csb3-fork-bad")
	owner := cliToken(t, fx, "paul@keymail.dev", "code-csb3-fork-bad-owner")
	good, _ := csb3For(t, "bab", "titogo", "g")
	bad, _ := csb3For(t, "bab", "titogo", "b")
	forkCSB3Source(t, fx, map[string]appconfig.Var{
		"GOOD": {Kind: "secret", Envelope: good}, "A\nB\x1b[2J": {Kind: "secret", Envelope: bad},
	})
	status, _, out := rawReq(t, http.MethodPost, envDoorURL(fx, "/fork"), owner, `{"from":"src","to":"crew","scope":"alta"}`)
	var got struct{ Error string }
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("fork body %q: %v", out, err)
	}
	phrase := strings.ReplaceAll(appconfig.ForkFormatBadNames, "{count}", "1")
	if status != http.StatusConflict || !strings.Contains(got.Error, "GOOD") || !strings.Contains(got.Error, phrase) {
		t.Fatalf("fork = %d %q, want 409 naming GOOD with %q", status, got.Error, phrase)
	}
	for _, s := range []string{"A\nB", "\x1b", `A\nB`, `\u001b`, good, bad} {
		if strings.Contains(out, s) || strings.Contains(got.Error, s) {
			t.Errorf("the refusal carries %q: %s", s, out)
		}
		if strings.Contains(logs.String(), s) {
			t.Errorf("the log carries %q: %s", s, logs.String())
		}
	}
	forkTargetMissing(t, fx)
}
