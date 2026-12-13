package console

// The Environments form door's admission and its reading of a post (Astra
// round 1 on Tasks 7 and 8): every op goes through the same gates and the
// same whole-request classification, staged changes survive round trips
// and concurrent writes, and an envelope keeps the key that sealed it.

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
)

// rawPost sends body to the form with contentType, as a browser on this
// session would, bypassing url.Values encoding.
func (e *envFx) rawPost(t *testing.T, contentType, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.fx.u("/apps/shop/settings/environments"), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := e.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	return resp.StatusCode, buf.String()
}

func (e *envFx) noWrites(t *testing.T) {
	t.Helper()
	if w := e.written(); len(w) != 0 {
		t.Fatalf("wrote %v", w)
	}
}

const envUnsealedLine = "without being sealed in your browser, so it was thrown away"

// An add row ticked Secret that still carries its value is refused on every
// op, Save included, and nothing is written or drawn back.
func TestEnvFormAddRowPlaintextRefusedOnEveryOp(t *testing.T) {
	const plain = "pl41n-on-save"
	for _, op := range []string{"save", "check", "remove:default.LOG_LEVEL", "undo:default.LOG_LEVEL", "discard", "stage", "add:default"} {
		t.Run(op, func(t *testing.T) {
			e := newEnvFx(t)
			e.saving()
			f := envFields(t, e.page(t))
			f.Set("val.default.LOG_LEVEL", "warn")
			f.Set("add.default.name", "API_TOKEN")
			f.Set("add.default.secret", "1")
			f.Set("add.default.value", plain)
			status, body := e.post(t, f, op)
			if status != http.StatusBadRequest {
				t.Fatalf("status = %d", status)
			}
			mustContain(t, body, envUnsealedLine)
			mustNotContain(t, body, plain, "API_TOKEN", `class="env-outcome"`, `value="warn"`)
			e.noWrites(t)
		})
	}
}

// Two Secret flags (the first empty) cannot make the server read the row
// as ordinary and stage the plaintext.
func TestEnvFormDuplicateSecretFlagRefused(t *testing.T) {
	const plain = "pl41n-dup-flag"
	e := newEnvFx(t)
	e.saving()
	f := envFields(t, e.page(t))
	f.Set("add.default.name", "API_TOKEN")
	f["add.default.secret"] = []string{"", "1"}
	f.Set("add.default.value", plain)
	status, body := e.post(t, f, "add:default")
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d", status)
	}
	mustContain(t, body, envUnsealedLine)
	mustNotContain(t, body, plain, `name="new.default.API_TOKEN"`)
	e.noWrites(t)

	// Nor can a flag that is neither "" nor "1", or any other repeated field.
	for name, edit := range map[string]func(url.Values){
		"odd flag":       func(f url.Values) { f.Set("add.default.secret", "yes") },
		"two values":     func(f url.Values) { f["add.default.value"] = []string{"", plain} },
		"two names":      func(f url.Values) { f["add.default.name"] = []string{"API_TOKEN", "OTHER"} },
		"two versions":   func(f url.Values) { f["ver.default"] = append(f["ver.default"], "absent") },
		"val, no orig":   func(f url.Values) { f.Del("orig.default.LOG_LEVEL") },
		"set two ways":   func(f url.Values) { f.Set("new.default.LOG_LEVEL", plain) },
		"carried, no fp": func(f url.Values) { f.Set("newenv.default.API_TOKEN", e.seal(t, plain)) },
	} {
		t.Run(name, func(t *testing.T) {
			f := envFields(t, e.page(t))
			f.Set("add.default.name", "API_TOKEN")
			f.Set("add.default.value", plain)
			edit(f)
			status, body := e.post(t, f, "save")
			if status != http.StatusBadRequest {
				t.Fatalf("status = %d", status)
			}
			mustContain(t, body, envUnsealedLine)
			mustNotContain(t, body, plain)
			e.noWrites(t)
		})
	}
}

// A malformed escape in the body is a refused form, not a dropped field:
// the Secret flag it carried cannot vanish and leave the plaintext ordinary.
func TestEnvFormMalformedFormRefused(t *testing.T) {
	const plain = "pl41n-malformed"
	e := newEnvFx(t)
	e.saving()
	f := envFields(t, e.page(t))
	f.Set("add.default.name", "API_TOKEN")
	f.Set("add.default.value", plain)
	f.Set("op", "add:default")
	for _, body := range []string{f.Encode() + "&add.default.secret=%ZZ", f.Encode() + "&%ZZ=1"} {
		status, out := e.rawPost(t, "application/x-www-form-urlencoded", body)
		if status != http.StatusBadRequest {
			t.Fatalf("malformed form = %d", status)
		}
		mustNotContain(t, out, plain, "API_TOKEN")
	}
	e.noWrites(t)
}

// The page's key changes between the page that sealed a replacement and the
// stage that carries it on: the envelope keeps the old key's fingerprint
// through the round trip, and the Save is refused rather than stored
// labelled with the new key.
func TestEnvSaveKeyRotatedAcrossStage(t *testing.T) {
	e := newEnvFx(t)
	e.saving()
	oldFP, _ := appconfig.PublicFingerprint(e.pub)
	f := envFields(t, e.page(t))
	env := e.seal(t, "sealed-to-the-old-key")
	f.Set("env.default.STRIPE_KEY", env)
	status, body := e.post(t, f, "stage")
	if status != http.StatusOK {
		t.Fatalf("stage = %d", status)
	}
	// The key changes.
	_, newPub, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	e.fx.srv.cfg.SecretsPub = newPub
	status, body = e.post(t, envFields(t, body), "stage")
	if status != http.StatusOK {
		t.Fatalf("stage after the key change = %d", status)
	}
	newFP, _ := appconfig.PublicFingerprint(newPub)
	carried := envFields(t, body)
	if carried.Get("sealed_to") != newFP || carried.Get("fp.default.STRIPE_KEY") != oldFP || carried.Get("newenv.default.STRIPE_KEY") != env {
		t.Fatalf("carried sealed_to %q fp %q, want the page on %s and the envelope still on %s",
			carried.Get("sealed_to"), carried.Get("fp.default.STRIPE_KEY"), newFP, oldFP)
	}
	status, body = e.post(t, carried, "save")
	if status != http.StatusConflict {
		t.Fatalf("save = %d, want the key-changed refusal", status)
	}
	mustContain(t, envBanner(body), "This app&#39;s secrets key changed after you entered your secrets")
	mustNotContain(t, body, env)
	e.noWrites(t)
	if m := e.stored(t); m.Vars["STRIPE_KEY"].Envelope != e.envelope {
		t.Fatalf("stored STRIPE_KEY moved: %+v", m.Vars["STRIPE_KEY"])
	}
}

// An edit made straight on the page (nothing staged first) survives
// another writer's change: Save reaches the conflict path, the edit drawn
// back, and the next Save lands it.
func TestEnvSaveStaleDirectEdit(t *testing.T) {
	e := newEnvFx(t)
	e.saving()
	f := envFields(t, e.page(t))
	if f.Get("bundle") != "" {
		t.Fatalf("bundle = %q, want nothing staged", f.Get("bundle"))
	}
	f.Set("val.default.LOG_LEVEL", "warn")
	if err := appconfig.SetEnv(context.Background(), e.fx.rel, e.fx.sqid, "shop", map[string]string{"OTHER": "1"}); err != nil {
		t.Fatal(err)
	}
	e.saving()
	status, body := e.post(t, f, "save")
	if status != http.StatusConflict {
		t.Fatalf("save = %d, want the conflict path", status)
	}
	e.noWrites(t)
	mustContain(t, body, `name="val.default.LOG_LEVEL" value="warn"`, "1 change: LOG_LEVEL changed in All environments.")
	if status, body = e.post(t, envFields(t, body), "save"); status != http.StatusOK {
		t.Fatalf("re-save = %d:\n%s", status, envBanner(body))
	}
	if m := e.stored(t); m.Vars["LOG_LEVEL"].Value != "warn" || m.Vars["OTHER"].Value != "1" {
		t.Fatalf("stored = %+v", m.Vars)
	}
}

// A staged new setting whose name another writer then creates is kept, as
// a change to that setting, and saves.
func TestEnvSaveStaleNewName(t *testing.T) {
	e := newEnvFx(t)
	e.saving()
	f := envFields(t, e.page(t))
	f.Set("add.default.name", "MODE")
	f.Set("add.default.value", "fast")
	status, body := e.post(t, f, "add:default")
	if status != http.StatusOK {
		t.Fatalf("add = %d", status)
	}
	if err := appconfig.SetEnv(context.Background(), e.fx.rel, e.fx.sqid, "shop", map[string]string{"MODE": "slow"}); err != nil {
		t.Fatal(err)
	}
	e.saving()
	status, body = e.post(t, envFields(t, body), "save")
	if status != http.StatusConflict {
		t.Fatalf("save = %d, want the conflict path", status)
	}
	e.noWrites(t)
	mustContain(t, body, `name="val.default.MODE" value="fast"`, `name="orig.default.MODE" value="slow"`)
	if status, body = e.post(t, envFields(t, body), "save"); status != http.StatusOK {
		t.Fatalf("re-save = %d:\n%s", status, envBanner(body))
	}
	if got := e.stored(t).Vars["MODE"].Value; got != "fast" {
		t.Fatalf("stored MODE = %q", got)
	}
}

// Remove a secret, add the name back as an ordinary setting, Save: the
// replacement is an explicit ordinary set and lands.
func TestEnvSaveSecretToOrdinary(t *testing.T) {
	e := newEnvFx(t)
	e.saving()
	status, body := e.post(t, envFields(t, e.page(t)), "remove:default.STRIPE_KEY")
	if status != http.StatusOK {
		t.Fatalf("remove = %d", status)
	}
	f := envFields(t, body)
	f.Set("add.default.name", "STRIPE_KEY")
	f.Set("add.default.value", "now-ordinary")
	status, body = e.post(t, f, "add:default")
	if status != http.StatusOK {
		t.Fatalf("add back = %d:\n%s", status, envBanner(body))
	}
	mustContain(t, body, `name="new.default.STRIPE_KEY" value="now-ordinary"`, "1 change: STRIPE_KEY changed in All environments.")
	mustNotContain(t, body, `name="rm.default"`)
	if status, body = e.post(t, envFields(t, body), "save"); status != http.StatusOK {
		t.Fatalf("save = %d:\n%s", status, envBanner(body))
	}
	if v := e.stored(t).Vars["STRIPE_KEY"]; v.Kind != "env" || v.Value != "now-ordinary" || v.Envelope != "" {
		t.Fatalf("stored STRIPE_KEY = %+v", v)
	}
}

// Save accounts for every card's add row: another card's filled row
// refuses it; the saving card's own row is part of it.
func TestEnvSaveOtherCardAddRow(t *testing.T) {
	setup := func(t *testing.T) (*envFx, url.Values) {
		e := newEnvFx(t)
		e.saving()
		if _, err := appconfig.ApplyEnvironment(context.Background(), e.fx.rel, e.fx.sqid, "shop", "staging",
			map[string]appconfig.Var{"LOG_LEVEL": {Kind: "env", Value: "debug"}}, nil); err != nil {
			t.Fatal(err)
		}
		e.saving()
		f := envFields(t, e.page(t))
		f.Set("val.default.LOG_LEVEL", "warn")
		return e, f
	}
	t.Run("another card", func(t *testing.T) {
		e, f := setup(t)
		f.Set("add.staging.name", "EXTRA")
		f.Set("add.staging.value", "y")
		status, body := e.post(t, f, "save")
		if status != http.StatusBadRequest {
			t.Fatalf("save = %d, want 400", status)
		}
		mustContain(t, envBanner(body), "You can change one environment at a time.")
		e.noWrites(t)
	})
	t.Run("another card's sealed add", func(t *testing.T) {
		e, f := setup(t)
		f.Set("add.staging.name", "EXTRA")
		f.Set("add.staging.secret", "1")
		f.Del("add.staging.value")
		f.Set("addenv.staging", e.seal(t, "x"))
		if status, _ := e.post(t, f, "save"); status != http.StatusBadRequest {
			t.Fatalf("save = %d, want 400", status)
		}
		e.noWrites(t)
	})
	t.Run("the saving card", func(t *testing.T) {
		e, f := setup(t)
		f.Set("add.default.name", "MODE")
		f.Set("add.default.value", "fast")
		status, body := e.post(t, f, "save")
		if status != http.StatusOK {
			t.Fatalf("save = %d:\n%s", status, envBanner(body))
		}
		mustContain(t, body, "Saved 2 changes to All environments.")
		if m := e.stored(t); m.Vars["LOG_LEVEL"].Value != "warn" || m.Vars["MODE"].Value != "fast" {
			t.Fatalf("stored = %+v", m.Vars)
		}
	})
}

// Only a URL-encoded form within the body cap and the field cap is read.
func TestEnvFormBoundedInput(t *testing.T) {
	e := newEnvFx(t)
	e.saving()
	f := envFields(t, e.page(t))
	f.Set("val.default.LOG_LEVEL", "warn")
	f.Set("op", "save")

	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	for k, vs := range f {
		for _, v := range vs {
			_ = mw.WriteField(k, v)
		}
	}
	part, _ := mw.CreateFormFile("upload", "x.bin")
	_, _ = part.Write([]byte("unexpected file"))
	_ = mw.Close()
	if status, _ := e.rawPost(t, mw.FormDataContentType(), mp.String()); status != http.StatusUnsupportedMediaType {
		t.Fatalf("multipart = %d, want 415", status)
	}
	if status, _ := e.rawPost(t, "text/plain", f.Encode()); status != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain = %d, want 415", status)
	}
	big := f.Encode() + "&new.default.PAD=" + strings.Repeat("a", configPutMaxBytes)
	if status, _ := e.rawPost(t, "application/x-www-form-urlencoded", big); status != http.StatusRequestEntityTooLarge {
		t.Fatalf("over the body cap = %d, want 413", status)
	}
	many := f.Encode() + strings.Repeat("&rm.default=X", envFormMaxFields)
	if status, _ := e.rawPost(t, "application/x-www-form-urlencoded", many); status != http.StatusRequestEntityTooLarge {
		t.Fatalf("over the field cap = %d, want 413", status)
	}
	e.noWrites(t)
	if got := e.stored(t).Vars["LOG_LEVEL"].Value; got != "info" {
		t.Fatalf("stored LOG_LEVEL = %q", got)
	}
}

// The settings form takes a post of exactly 1 MiB and refuses one byte
// more as too large, with nothing written. Built from the literal, like
// TestAPIConfigPutAtCap, so the bodies are the contract and not whatever
// the constant says.
func TestEnvFormAtCap(t *testing.T) {
	const limit = 1 << 20
	e := newEnvFx(t)
	e.saving()
	f := envFields(t, e.page(t))
	f.Set("op", "save")
	f.Set("val.default.LOG_LEVEL", "")
	pad := limit - len(f.Encode())
	// encoded is the whole form with LOG_LEVEL padded to n bytes of 'a',
	// which URL-encodes as itself.
	encoded := func(n int) string {
		f.Set("val.default.LOG_LEVEL", strings.Repeat("a", n))
		return f.Encode()
	}

	over := encoded(pad + 1)
	if len(over) != limit+1 {
		t.Fatalf("over-cap form is %d bytes, want %d", len(over), limit+1)
	}
	status, body := e.rawPost(t, "application/x-www-form-urlencoded", over)
	if status != http.StatusRequestEntityTooLarge || !strings.Contains(body, "This form is too large.") {
		t.Fatalf("form of %d bytes = %d, want 413 and the too-large line:\n%s", limit+1, status, envBanner(body))
	}
	e.noWrites(t)

	at := encoded(pad)
	if len(at) != limit {
		t.Fatalf("at-cap form is %d bytes, want %d", len(at), limit)
	}
	status, body = e.rawPost(t, "application/x-www-form-urlencoded", at)
	if status == http.StatusRequestEntityTooLarge || strings.Contains(body, "This form is too large.") {
		t.Fatalf("form of exactly %d bytes refused as too large (%d)", limit, status)
	}
	if status != http.StatusOK {
		t.Fatalf("form of exactly %d bytes = %d, want 200:\n%s", limit, status, envBanner(body))
	}
	if got := e.stored(t).Vars["LOG_LEVEL"].Value; len(got) != pad {
		t.Fatalf("stored LOG_LEVEL is %d bytes, want %d", len(got), pad)
	}
}

// failRead makes key fail every read ("" heals it).
func (e *envFx) failRead(key string) {
	e.spy.mu.Lock()
	e.spy.failGet = key
	e.spy.mu.Unlock()
}

// envUnreadLine is the section's line when a bundle did not read.
const envUnreadLine = "Couldn&#39;t read this app&#39;s settings just now. Try again in a moment."

// mustRefuseUnread: the post was refused up front because a bundle did not
// read. Nothing was written (not the bundle, not the generation), no form
// is drawn, nothing posted comes back, and Try again is a plain reload.
func (e *envFx) mustRefuseUnread(t *testing.T, status int, body string, posted ...string) {
	t.Helper()
	if status != http.StatusConflict {
		t.Fatalf("status = %d, want 409:\n%s", status, envBanner(body))
	}
	e.noWrites(t)
	mustShowUnread(t, body, posted...)
}

// mustShowUnread: the section is drawn unavailable, with no form and
// nothing posted drawn back, and Try again is a plain reload.
func mustShowUnread(t *testing.T, body string, posted ...string) {
	t.Helper()
	mustContain(t, body, envUnreadLine, `/apps/shop/settings/environments">Try again</a>`)
	mustNotContain(t, body, "data-env-form", `name="newenv.`, `name="fp.`, `name="env.`, `name="new.`, `name="val.`,
		`name="op" value="save"`, `class="env-outcome"`)
	mustNotContain(t, body, posted...)
}

// Paul's ruling on R2: any bundle read failure on a post refuses it up
// front. The default bundle failing, with plaintext in each envelope field
// (Astra R2 P1-1's reproductions), is refused and nothing posted is echoed;
// so is a well-formed draft, envelope and fingerprint included.
func TestEnvFormUnreadDefaultRefusesAndEchoesNothing(t *testing.T) {
	const plain = "review-r2-unsealed-credential"
	cases := map[string]func(f url.Values){
		"env": func(f url.Values) { f.Set("env.default.STRIPE_KEY", plain) },
		"newenv": func(f url.Values) {
			f.Set("newenv.default.NEW_SECRET", plain)
			f.Set("fp.default.NEW_SECRET", f.Get("sealed_to"))
		},
		"addenv": func(f url.Values) {
			f.Set("add.default.name", "API_TOKEN")
			f.Set("add.default.secret", "1")
			f.Del("add.default.value")
			f.Set("addenv.default", plain)
		},
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnvFx(t)
			e.saving()
			f := envFields(t, e.page(t))
			edit(f)
			e.failRead(appconfig.Key(e.fx.sqid, "shop"))
			status, body := e.post(t, f, "save")
			if status != http.StatusBadRequest && status != http.StatusConflict {
				t.Fatalf("status = %d", status)
			}
			e.noWrites(t)
			mustNotContain(t, body, plain, "API_TOKEN", "NEW_SECRET", `name="newenv.`, `name="fp.`, `class="env-outcome"`)
		})
	}
	t.Run("valid draft", func(t *testing.T) {
		e := newEnvFx(t)
		e.saving()
		f := envFields(t, e.page(t))
		env := e.seal(t, "carried")
		f.Set("new.default.MODE", "fast-r2")
		f.Set("newenv.default.WEBHOOK_SECRET", env)
		f.Set("fp.default.WEBHOOK_SECRET", f.Get("sealed_to"))
		f.Set("bundle", "default")
		e.failRead(appconfig.Key(e.fx.sqid, "shop"))
		for _, op := range []string{"save", "stage", "add:default", "check"} {
			status, body := e.post(t, f, op)
			e.mustRefuseUnread(t, status, body, "fast-r2", "MODE", "WEBHOOK_SECRET", env, f.Get("sealed_to"))
		}
		// Healed, a fresh page saves as usual: nothing was kept to carry.
		e.failRead("")
		f = envFields(t, e.page(t))
		f.Set("val.default.LOG_LEVEL", "warn")
		if status, body := e.post(t, f, "save"); status != http.StatusOK {
			t.Fatalf("save once it reads = %d: %s", status, envBanner(body))
		}
		if got := e.stored(t).Vars["LOG_LEVEL"].Value; got != "warn" {
			t.Fatalf("stored LOG_LEVEL = %q", got)
		}
	})
}

// The same malformed envelope fields with storage healthy are refused by
// classification, on every op, and nothing is written or echoed.
func TestEnvFormMalformedEnvelopeRefused(t *testing.T) {
	const plain = "review-r2-healthy-plaintext"
	cases := map[string]func(f url.Values){
		"env": func(f url.Values) { f.Set("env.default.STRIPE_KEY", plain) },
		"newenv": func(f url.Values) {
			f.Set("newenv.default.NEW_SECRET", plain)
			f.Set("fp.default.NEW_SECRET", f.Get("sealed_to"))
		},
		"addenv": func(f url.Values) {
			f.Set("add.default.name", "API_TOKEN")
			f.Set("add.default.secret", "1")
			f.Del("add.default.value")
			f.Set("addenv.default", plain)
		},
	}
	for name, edit := range cases {
		for _, op := range []string{"save", "stage", "add:default", "discard"} {
			t.Run(name+"/"+op, func(t *testing.T) {
				e := newEnvFx(t)
				e.saving()
				f := envFields(t, e.page(t))
				f.Set("val.default.LOG_LEVEL", "warn")
				edit(f)
				status, body := e.post(t, f, op)
				if status != http.StatusBadRequest {
					t.Fatalf("status = %d", status)
				}
				mustContain(t, body, envUnsealedLine)
				mustNotContain(t, body, plain, "API_TOKEN", "NEW_SECRET", `value="warn"`, `class="env-outcome"`)
				e.noWrites(t)
			})
		}
	}
}

// A named bundle that will not read makes the whole section unavailable
// for a post, never a card silently skipped (Astra R2 P1-2): a named-only
// edit is refused and not echoed, and edits in the default and named cards
// together are refused with nothing written.
func TestEnvFormUnreadNamedBundleRefused(t *testing.T) {
	setup := func(t *testing.T) (*envFx, url.Values) {
		e := newEnvFx(t)
		if _, err := appconfig.ApplyEnvironment(context.Background(), e.fx.rel, e.fx.sqid, "shop", "staging",
			map[string]appconfig.Var{"LOG_LEVEL": {Kind: "env", Value: "debug"}}, nil); err != nil {
			t.Fatal(err)
		}
		e.saving()
		f := envFields(t, e.page(t))
		if f.Get("orig.staging.LOG_LEVEL") != "debug" {
			t.Fatalf("no staging card: %v", f)
		}
		return e, f
	}
	t.Run("named only", func(t *testing.T) {
		e, f := setup(t)
		f.Set("val.staging.LOG_LEVEL", "error-r2")
		f.Set("bundle", "staging")
		e.failRead(appconfig.EnvironmentKey(e.fx.sqid, "shop", "staging"))
		status, body := e.post(t, f, "save")
		e.mustRefuseUnread(t, status, body, "error-r2", "There's nothing to save")
	})
	t.Run("default and named", func(t *testing.T) {
		e, f := setup(t)
		f.Set("val.staging.LOG_LEVEL", "error-r2")
		f.Set("val.default.LOG_LEVEL", "warn-r2")
		f.Set("bundle", "default")
		e.failRead(appconfig.EnvironmentKey(e.fx.sqid, "shop", "staging"))
		status, body := e.post(t, f, "save")
		e.mustRefuseUnread(t, status, body, "error-r2", "warn-r2")
		if got := e.stored(t).Vars["LOG_LEVEL"].Value; got != "info" {
			t.Fatalf("default LOG_LEVEL = %q, want untouched", got)
		}
	})
	t.Run("get", func(t *testing.T) {
		e, _ := setup(t)
		e.failRead(appconfig.EnvironmentKey(e.fx.sqid, "shop", "staging"))
		status, _, body := get(t, e.c, e.fx.u("/apps/shop/settings/environments"))
		if status != http.StatusOK {
			t.Fatalf("GET = %d", status)
		}
		mustContain(t, body, envUnreadLine)
		mustNotContain(t, body, "data-env-form")
	})
}

// CSRF comes before membership and the app (a bad token reads the same for
// a real app and an unknown one), and every op spends the write budget.
func TestEnvFormGateOrderAndBudget(t *testing.T) {
	e := newEnvFx(t)
	form := url.Values{"csrf": {"not-the-token"}, "op": {"stage"}}
	s1, _, real := postForm(t, e.c, e.fx.u("/apps/shop/settings/environments"), form)
	s2, _, ghost := postForm(t, e.c, e.fx.u("/apps/no-such-app/settings/environments"), form)
	if s1 != http.StatusForbidden || s2 != s1 || real != ghost {
		t.Fatalf("bad CSRF: real %d, unknown %d; want identical 403s", s1, s2)
	}
	f := envFields(t, e.page(t))
	for i := 0; i < cliWriteBurst+3; i++ {
		status, body := e.post(t, f, "stage")
		if status == http.StatusOK {
			continue
		}
		if status != http.StatusTooManyRequests || i == 0 {
			t.Fatalf("stage %d = %d", i, status)
		}
		mustNotContain(t, body, "data-env-form")
		e.spy.none(t)
		return
	}
	t.Fatalf("staging was never rate-limited in %d posts", cliWriteBurst+3)
}

// Controller ruling on the branch review: any storage failure during
// Save (a read inside the write that fails or does not decode, or the
// write itself) draws the section unavailable, with nothing posted drawn
// back: no draft, no values, no envelopes, no fingerprints. Nothing was
// written past a failed read.
func TestEnvSaveLateBundleReadRefused(t *testing.T) {
	late := map[string]func(e *envFx, key string){
		"read fails": func(e *envFx, key string) { e.failRead(key) },
		"malformed json": func(e *envFx, key string) {
			// Straight to the store underneath the spy: not a write the
			// form made.
			ctx := context.Background()
			_, etag, err := e.spy.Store.Get(ctx, key)
			if err == nil {
				_, err = e.spy.Store.Put(ctx, key, []byte("{not json"), etag)
			}
			if err != nil {
				panic(err)
			}
		},
	}
	for name, spoil := range late {
		for _, target := range []string{"default", "staging"} {
			t.Run(name+"/"+target, func(t *testing.T) {
				e := newEnvFx(t)
				if _, err := appconfig.ApplyEnvironment(context.Background(), e.fx.rel, e.fx.sqid, "shop", "staging",
					map[string]appconfig.Var{"LOG_LEVEL": {Kind: "env", Value: "debug"}}, nil); err != nil {
					t.Fatal(err)
				}
				e.saving()
				key := appconfig.Key(e.fx.sqid, "shop")
				if target != "default" {
					key = appconfig.EnvironmentKey(e.fx.sqid, "shop", target)
				}
				f := envFields(t, e.page(t))
				env := e.seal(t, "late-read")
				f.Set("new."+target+".MODE", "fast-r3")
				f.Set("newenv."+target+".NEW_SECRET", env)
				f.Set("fp."+target+".NEW_SECRET", f.Get("sealed_to"))
				f.Set("bundle", target)
				configPutBeforeApply = func() { spoil(e, key) }
				t.Cleanup(func() { configPutBeforeApply = nil })
				status, body := e.post(t, f, "save")
				if status != http.StatusBadGateway {
					t.Fatalf("status = %d, want 502:\n%s", status, envBanner(body))
				}
				e.noWrites(t)
				mustShowUnread(t, body, "fast-r3", "MODE", "NEW_SECRET", env, f.Get("sealed_to"))
			})
		}
	}
	t.Run("write failure draws nothing back", func(t *testing.T) {
		e := newEnvFx(t) // writes refused by the spy
		f := envFields(t, e.page(t))
		env := e.seal(t, "late-write")
		f.Set("new.default.MODE", "fast-r3")
		f.Set("newenv.default.NEW_SECRET", env)
		f.Set("fp.default.NEW_SECRET", f.Get("sealed_to"))
		f.Set("bundle", "default")
		status, body := e.post(t, f, "save")
		if status != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502: %s", status, envBanner(body))
		}
		mustShowUnread(t, body, "fast-r3", "MODE", "NEW_SECRET", env, f.Get("sealed_to"))
	})
}

// Branch fix check P2-F1: the seal check's key read is storage too. With
// the console's database gone just before the writer, a Save carrying a
// sealed secret writes nothing and draws the section unavailable, with
// nothing posted drawn back.
func TestEnvSaveSealKeyStorageFailureRefused(t *testing.T) {
	e := newEnvFx(t)
	e.saving()
	f := envFields(t, e.page(t))
	env := e.seal(t, "late-seal")
	f.Set("new.default.MODE", "fast-seal")
	f.Set("newenv.default.NEW_SECRET", env)
	f.Set("fp.default.NEW_SECRET", f.Get("sealed_to"))
	f.Set("bundle", "default")
	envSaveBeforeWrite = func() { _ = e.fx.st.Close() }
	t.Cleanup(func() { envSaveBeforeWrite = nil })
	status, body := e.post(t, f, "save")
	if status != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502:\n%s", status, envBanner(body))
	}
	e.noWrites(t)
	mustShowUnread(t, body, "fast-seal", "MODE", "NEW_SECRET", env, f.Get("sealed_to"))
}
