package console

// The editable Environments section (console secrets, Task 7): the cards,
// the one form's staging round trip, and the rules that keep a secret's
// plaintext off the server and out of the page. Saving is envsave_test.go's;
// nothing here may write a bundle, and the store wrapper fails the test if
// anything tries.

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/release"
)

// envWriteSpy records every write under one app's prefix and refuses it:
// the staging doors write nothing, so any recorded key is a failure. With
// allow set (Save's tests, envsave_test.go) it records and lets the write
// through.
type envWriteSpy struct {
	release.Store
	prefix  string
	allow   bool
	failGet string
	mu      sync.Mutex
	writes  []string
}

func (s *envWriteSpy) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if s.prefix != "" && strings.HasPrefix(key, s.prefix) {
		s.mu.Lock()
		s.writes = append(s.writes, key)
		allow := s.allow
		s.mu.Unlock()
		if !allow {
			return "", os.ErrPermission
		}
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

// Get fails a read of failGet, when set (a bundle that will not read).
func (s *envWriteSpy) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	fail := s.failGet != "" && key == s.failGet
	s.mu.Unlock()
	if fail {
		return nil, "", errors.New("injected read failure")
	}
	return s.Store.Get(ctx, key)
}

func (s *envWriteSpy) Delete(ctx context.Context, key string) error {
	if s.prefix != "" && strings.HasPrefix(key, s.prefix) {
		s.mu.Lock()
		s.writes = append(s.writes, "delete "+key)
		allow := s.allow
		s.mu.Unlock()
		if !allow {
			return os.ErrPermission
		}
	}
	return s.Store.Delete(ctx, key)
}

func (s *envWriteSpy) none(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.writes) > 0 {
		t.Fatalf("the staging form wrote %v", s.writes)
	}
}

// envFx is a console with a deployment secrets key, the app shop with
// LOG_LEVEL=info and a sealed STRIPE_KEY in its default bundle, writes
// under shop refused, and paul signed in.
type envFx struct {
	fx       *consoleFixture
	c        *http.Client
	priv     string
	pub      string
	spy      *envWriteSpy
	envelope string // a valid envelope sealed to pub for bab/shop
}

func newEnvFx(t *testing.T) *envFx {
	t.Helper()
	spy := &envWriteSpy{}
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, WrapReleases: func(s release.Store) release.Store {
		spy.Store = s
		return spy
	}})
	priv, pub, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.SecretsPub = pub
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := appconfig.SetEnv(ctx, fx.rel, fx.sqid, "shop", map[string]string{"LOG_LEVEL": "info"}); err != nil {
		t.Fatal(err)
	}
	e := &envFx{fx: fx, priv: priv, pub: pub, spy: spy}
	e.envelope = e.seal(t, "stored-secret")
	if err := appconfig.SetSecret(ctx, fx.rel, fx.sqid, "shop", map[string]appconfig.Var{
		"STRIPE_KEY": {Kind: "secret", Envelope: e.envelope},
	}); err != nil {
		t.Fatal(err)
	}
	spy.prefix = release.AppPrefix(fx.sqid, "shop")
	e.c = signInPaul(t, fx)
	return e
}

func (e *envFx) seal(t *testing.T, plaintext string) string {
	t.Helper()
	pub, err := appconfig.ParsePublicKey(e.pub, "test")
	if err != nil {
		t.Fatal(err)
	}
	env, err := appconfig.SealUnbound(pub, []byte(plaintext))
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func (e *envFx) page(t *testing.T) string {
	t.Helper()
	status, _, body := get(t, e.c, e.fx.u("/apps/shop/settings/environments"))
	if status != http.StatusOK {
		t.Fatalf("environments page = %d:\n%s", status, body)
	}
	return body
}

// post sends fields with op to the form and returns the answer.
func (e *envFx) post(t *testing.T, fields url.Values, op string) (int, string) {
	t.Helper()
	f := url.Values{}
	for k, v := range fields {
		f[k] = append([]string(nil), v...)
	}
	f.Set("op", op)
	status, _, body := postForm(t, e.c, e.fx.u("/apps/shop/settings/environments"), f)
	return status, body
}

var (
	envFormRe  = regexp.MustCompile(`(?s)<form method="post" action="[^"]*/settings/environments#after-save" data-env-form.*?</form>`)
	envInputRe = regexp.MustCompile(`<input\b[^>]*>`)
	envAttrRe  = regexp.MustCompile(`([a-zA-Z_:][-a-zA-Z0-9_:.]*)(?:="([^"]*)")?`)
)

// envSection is the section's form markup.
func envSection(t *testing.T, body string) string {
	t.Helper()
	m := envFormRe.FindString(body)
	if m == "" {
		t.Fatalf("no environments form:\n%s", body)
	}
	return m
}

func envAttrs(tag string) map[string]string {
	out := map[string]string{}
	for _, m := range envAttrRe.FindAllStringSubmatch(strings.TrimSuffix(strings.TrimPrefix(tag, "<input"), ">"), -1) {
		out[m[1]] = html.UnescapeString(m[2])
	}
	return out
}

// envFields is what a browser would post from the section's form: every
// named, enabled input, checkboxes only when checked. Buttons are left to
// post's op.
func envFields(t *testing.T, body string) url.Values {
	t.Helper()
	out := url.Values{}
	for _, tag := range envInputRe.FindAllString(envSection(t, body), -1) {
		a := envAttrs(tag)
		_, disabled := a["disabled"]
		_, checked := a["checked"]
		if a["name"] == "" || disabled || (a["type"] == "checkbox" && !checked) {
			continue
		}
		out.Add(a["name"], a["value"])
	}
	return out
}

func mustContain(t *testing.T, body string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Fatalf("missing %q in:\n%s", w, body)
		}
	}
}

func mustNotContain(t *testing.T, body string, bad ...string) {
	t.Helper()
	for _, b := range bad {
		if strings.Contains(body, b) {
			t.Fatalf("unexpected %q in:\n%s", b, body)
		}
	}
}

func TestEnvSectionDefaultFirst(t *testing.T) {
	fx := newConsoleFixture(t)
	freshApp(t, fx, "sprout")
	ctx := context.Background()
	// A named bundle and no default one: the default card is still drawn,
	// and first.
	if _, err := appconfig.ApplyEnvironment(ctx, fx.rel, release.OpsAccount, "sprout", "acme",
		map[string]appconfig.Var{"APP_ORIGIN": {Kind: "env", Value: "https://acme.example.com"}}, nil); err != nil {
		t.Fatal(err)
	}
	c := signInPaul(t, fx)
	check := func(wantDefaultVar bool) {
		t.Helper()
		_, _, body := get(t, c, fx.u("/apps/sprout/settings/environments"))
		form := envSection(t, body)
		heads := regexp.MustCompile(`<h3 class="envhead">([^<]*)</h3>`).FindAllStringSubmatch(form, -1)
		if len(heads) != 2 || heads[0][1] != "All environments" || heads[1][1] != "acme" {
			t.Fatalf("cards = %v, want All environments then acme", heads)
		}
		if got := strings.Contains(form, `name="val.default.PORT"`); got != wantDefaultVar {
			t.Fatalf("default card shows PORT = %v, want %v", got, wantDefaultVar)
		}
		if !wantDefaultVar {
			mustContain(t, form, `name="ver.default" value="absent"`)
		}
	}
	check(false)
	if err := appconfig.SetEnv(ctx, fx.rel, fx.sqid, "sprout", map[string]string{"PORT": "8080"}); err != nil {
		t.Fatal(err)
	}
	check(true)
}

// A console without a deployment bucket (Config.Releases nil) renders every
// app page through the real handlers (#720: they used to panic in the app
// frame's bucket reads). The overview and each settings section answer 200,
// the sections that need the bucket say so, the pipeline section shows no
// form, and the environments section is read-only; its POST door refuses
// with 409 and writes nothing. Every other app POST: TestNoBucketAppPostsRefuse.
func TestNoBucketAppPagesRender(t *testing.T) {
	fx := newConsoleFixture(t)
	freshApp(t, fx, "sprout")
	fx.srv.cfg.Releases = nil
	c := signInPaul(t, fx)

	banners := map[string]string{
		"environments": "no deployment bucket on this host — this console cannot read config",
		"storage":      "no deployment bucket on this host — this console cannot serve object storage",
		"email":        "no deployment bucket on this host — this console cannot serve email",
		"features":     "no deployment bucket on this host — this console cannot read features",
		"general":      "No deployment bucket on this host, so the never-shipped check cannot run.",
	}
	paths := map[string]string{"overview": "/apps/sprout", "releases": "/apps/sprout/releases", "instances": "/apps/sprout/instances"}
	for section := range appSettingsSections {
		paths[section] = "/apps/sprout/settings/" + section
	}
	// sprout has no routes; kass (the fixture's) has owned routes, so its
	// pages also reach the metrics reader.
	for _, app := range []string{"sprout", "kass"} {
		for name, path := range paths {
			path = strings.Replace(path, "/apps/sprout", "/apps/"+app, 1)
			status, _, body := get(t, c, fx.u(path))
			if status != http.StatusOK {
				t.Fatalf("%s %s on a bucketless console = %d:\n%s", app, name, status, body)
			}
			if want := banners[name]; want != "" {
				mustContain(t, body, want)
			}
		}
	}

	// General reads the HA status line from the manifest (G6 Task 6): with
	// no bucket there is none to read, so no line, and the page is the
	// pre-G6 page.
	for _, app := range []string{"sprout", "kass"} {
		_, _, body := get(t, c, fx.u("/apps/"+app+"/settings/general"))
		mustNotContain(t, body, strings.TrimSuffix(haCopyStatus, "%s"))
	}

	_, _, pipeBody := get(t, c, fx.u("/apps/sprout/settings/pipeline"))
	mustContain(t, pipeBody, banners["environments"])
	mustNotContain(t, pipeBody, `value="save"`, `/apps/sprout/pipeline"`, "template-edge-production")

	_, _, envBody := get(t, c, fx.u("/apps/sprout/settings/environments"))
	mustContain(t, envBody, "No named environments", "carlos env set --app sprout")
	mustNotContain(t, envBody, "/settings/environments#after-save", "data-env-form", "data-secret-input", `class="savebar"`)

	f := url.Values{"csrf": {sessionToken(t, fx, c)}, "op": {"add:default"},
		"add.default.name": {"MODE"}, "add.default.value": {"fast"}}
	status, _, body := postForm(t, c, fx.u("/apps/sprout/settings/environments"), f)
	if status != http.StatusConflict {
		t.Fatalf("env form POST on a bucketless console = %d, want 409:\n%s", status, body)
	}
	mustContain(t, body, banners["environments"])
	mustNotContain(t, body, "MODE", "fast", `class="savebar"`)
}

// TestNoBucketRoutedAppMetricsPages: the three app pages that read box
// metrics for an app's owned routes (Overview, Instances, one instance)
// render on a bucketless console with a cold metrics cache, LoadMetrics
// answering unavailable rather than listing a nil store (#720 round 2).
func TestNoBucketRoutedAppMetricsPages(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.Releases = nil
	c := signInPaul(t, fx)
	for name, path := range map[string]string{
		"overview":  "/apps/kass",
		"instances": "/apps/kass/instances",
		"instance":  "/apps/kass/instances/kass.carlosapp.dev",
	} {
		t.Run(name, func(t *testing.T) {
			status, _, body := get(t, c, fx.u(path))
			if status != http.StatusOK {
				t.Fatalf("%s = %d:\n%s", path, status, body)
			}
		})
	}
}

func TestEnvFormCSRF(t *testing.T) {
	e := newEnvFx(t)
	f := envFields(t, e.page(t))
	f.Set("csrf", "not-the-token")
	f.Set("add.default.name", "MODE")
	f.Set("add.default.value", "fast")
	status, body := e.post(t, f, "add:default")
	if status != http.StatusForbidden {
		t.Fatalf("bad CSRF = %d, want 403", status)
	}
	mustNotContain(t, body, "MODE", "fast", `class="savebar"`)
	e.spy.none(t)
}

func TestEnvFormNonMember404(t *testing.T) {
	e := newEnvFx(t)
	e.fx.setUser("bob@keymail.dev")
	bob := newBrowser(t)
	signUp(t, e.fx, bob, "code-env-bob")
	form := url.Values{"csrf": {sessionToken(t, e.fx, bob)}, "op": {"add:default"}, "add.default.name": {"X"}, "add.default.value": {"1"}}
	s1, _, real := postForm(t, bob, e.fx.u("/apps/shop/settings/environments"), form)
	s2, _, ghost := postForm(t, bob, e.fx.u("/apps/no-such-app/settings/environments"), form)
	if s1 != http.StatusNotFound || s1 != s2 || real != ghost {
		t.Fatalf("non-member: real app %d %q, unknown app %d %q; want identical 404s", s1, real, s2, ghost)
	}
	e.spy.none(t)
}

func TestEnvFormStageAddRemoveUndoDiscard(t *testing.T) {
	e := newEnvFx(t)
	body := e.page(t)
	mustContain(t, body, `<div class="savebar" hidden>`)
	mustContain(t, body, `<span class="envvar-value">info</span>`, `<span class="envvar-value small">Sealed</span>`)

	// Add an ordinary setting.
	f := envFields(t, body)
	f.Set("add.default.name", "MODE")
	f.Set("add.default.value", "fast")
	status, body := e.post(t, f, "add:default")
	if status != http.StatusOK {
		t.Fatalf("add = %d:\n%s", status, body)
	}
	mustContain(t, body, `<div class="savebar">`, "1 change: new setting MODE in All environments.",
		`name="new.default.MODE" value="fast"`, `name="bundle" value="default"`)

	// Add a secret, as the sealing script posts it: the box ticked, the
	// envelope, and no value field.
	f = envFields(t, body)
	added := e.seal(t, "whsec-plaintext")
	f.Set("add.default.name", "WEBHOOK_SECRET")
	f.Set("add.default.secret", "1")
	f.Del("add.default.value")
	f.Set("addenv.default", added)
	status, body = e.post(t, f, "add:default")
	if status != http.StatusOK {
		t.Fatalf("add secret = %d:\n%s", status, body)
	}
	mustContain(t, body, "2 changes in All environments: new setting MODE, new secret WEBHOOK_SECRET.", ">New secret<")
	if got := envFields(t, body).Get("newenv.default.WEBHOOK_SECRET"); got != added {
		t.Fatalf("carried envelope = %q, want the posted one", got)
	}

	// Remove an existing setting, then take it back.
	status, body = e.post(t, envFields(t, body), "remove:default.LOG_LEVEL")
	if status != http.StatusOK {
		t.Fatalf("remove = %d:\n%s", status, body)
	}
	mustContain(t, body, `name="rm.default" value="LOG_LEVEL"`, ">Removed<", "LOG_LEVEL removed")
	status, body = e.post(t, envFields(t, body), "undo:default.LOG_LEVEL")
	if status != http.StatusOK {
		t.Fatalf("undo = %d", status)
	}
	mustNotContain(t, body, `name="rm.default"`, "LOG_LEVEL removed")
	mustContain(t, body, "2 changes")

	// Undo the new setting: one change left.
	status, body = e.post(t, envFields(t, body), "undo:default.MODE")
	if status != http.StatusOK {
		t.Fatalf("undo new = %d", status)
	}
	mustContain(t, body, "1 change: new secret WEBHOOK_SECRET in All environments.")
	mustNotContain(t, body, `name="new.default.MODE"`)

	// Replace the stored secret and change a value through the Edit panels
	// (the hidden default button, Enter).
	f = envFields(t, body)
	replaced := e.seal(t, "new-stripe")
	f.Set("env.default.STRIPE_KEY", replaced)
	f.Set("val.default.LOG_LEVEL", "debug")
	status, body = e.post(t, f, "stage")
	if status != http.StatusOK {
		t.Fatalf("stage = %d:\n%s", status, body)
	}
	mustContain(t, body, "3 changes in All environments: LOG_LEVEL changed, new value for secret STRIPE_KEY, new secret WEBHOOK_SECRET.",
		`name="val.default.LOG_LEVEL" value="debug"`)
	if got := envFields(t, body).Get("newenv.default.STRIPE_KEY"); got != replaced {
		t.Fatalf("carried replacement = %q, want the posted one", got)
	}

	// Undo the value change: the field goes back to the stored value.
	status, body = e.post(t, envFields(t, body), "undo:default.LOG_LEVEL")
	if status != http.StatusOK {
		t.Fatalf("undo value = %d", status)
	}
	mustContain(t, body, `name="val.default.LOG_LEVEL" value="info"`, "2 changes")

	// Discard: nothing staged, no bar.
	status, body = e.post(t, envFields(t, body), "discard")
	if status != http.StatusOK {
		t.Fatalf("discard = %d", status)
	}
	mustNotContain(t, body, `<div class="savebar">`, "newenv.", `name="new.`, `name="bundle" value="default"`)
	mustContain(t, body, `<div class="savebar" hidden>`, "<noscript><style>form[data-env-form] .savebar[hidden] { display: flex !important; }")

	// Save is envsave_test.go's.
	e.spy.none(t)
	m, err := appconfig.Get(context.Background(), e.fx.rel, e.fx.sqid, "shop")
	if err != nil || m.Vars["LOG_LEVEL"].Value != "info" || m.Vars["STRIPE_KEY"].Envelope != e.envelope || len(m.Vars) != 2 {
		t.Fatalf("stored bundle moved: %+v %v", m, err)
	}
}

func TestEnvFormOneBundleAtATime(t *testing.T) {
	e := newEnvFx(t)
	if _, err := appconfig.ApplyEnvironment(context.Background(), e.fx.rel, e.fx.sqid, "shop", "staging",
		map[string]appconfig.Var{"LOG_LEVEL": {Kind: "env", Value: "debug"}}, nil); err != nil {
		t.Fatal(err)
	}
	f := envFields(t, e.page(t))
	f.Set("add.default.name", "MODE")
	f.Set("add.default.value", "fast")
	status, body := e.post(t, f, "add:default")
	if status != http.StatusOK {
		t.Fatalf("add = %d", status)
	}

	// Staging into staging while All environments has changes is refused,
	// and the default card's draft is kept as it was.
	f = envFields(t, body)
	f.Set("add.staging.name", "OTHER")
	f.Set("add.staging.value", "x")
	status, body = e.post(t, f, "add:staging")
	if status != http.StatusBadRequest {
		t.Fatalf("second bundle = %d, want 400", status)
	}
	mustContain(t, body, "You can change one environment at a time. Save or discard your changes to All environments first.",
		`name="new.default.MODE" value="fast"`, `name="bundle" value="default"`)
	mustNotContain(t, body, `name="new.staging.OTHER"`)

	// So is an edit in another card's panel.
	f = envFields(t, body)
	f.Set("val.staging.LOG_LEVEL", "warn")
	status, body = e.post(t, f, "stage")
	if status != http.StatusBadRequest {
		t.Fatalf("edit in a second bundle = %d, want 400", status)
	}
	mustContain(t, body, `name="val.staging.LOG_LEVEL" value="debug"`, `name="new.default.MODE"`)

	// Discarding frees the page for the other card.
	_, body = e.post(t, envFields(t, body), "discard")
	f = envFields(t, body)
	f.Set("add.staging.name", "OTHER")
	f.Set("add.staging.value", "x")
	status, body = e.post(t, f, "add:staging")
	if status != http.StatusOK {
		t.Fatalf("add to staging = %d:\n%s", status, body)
	}
	mustContain(t, body, "1 change: new setting OTHER in staging.", `name="bundle" value="staging"`)
	e.spy.none(t)
}

func TestEnvFormRefusesSecretPlaintext(t *testing.T) {
	const plain = "pl41ntext-s3cret"
	e := newEnvFx(t)
	base := envFields(t, e.page(t))
	for _, c := range []struct {
		name string
		edit func(url.Values)
		op   string
	}{
		{"replace field", func(f url.Values) { f.Set("sec.default.STRIPE_KEY", plain) }, "stage"},
		{"secret add with its value", func(f url.Values) {
			f.Set("add.default.name", "API_TOKEN")
			f.Set("add.default.secret", "1")
			f.Set("add.default.value", plain)
		}, "add:default"},
		{"secret add with value and envelope", func(f url.Values) {
			f.Set("add.default.name", "API_TOKEN")
			f.Set("add.default.secret", "1")
			f.Set("add.default.value", plain)
			f.Set("addenv.default", e.seal(t, plain))
		}, "add:default"},
		{"a field the form doesn't have", func(f url.Values) { f.Set("secret.default.API_TOKEN", plain) }, "stage"},
		{"an odd field on discard", func(f url.Values) { f.Set("value", plain) }, "discard"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := url.Values{}
			for k, v := range base {
				f[k] = append([]string(nil), v...)
			}
			c.edit(f)
			status, body := e.post(t, f, c.op)
			if status != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", status)
			}
			mustContain(t, body, "without being sealed in your browser, so it was thrown away")
			mustNotContain(t, body, plain, "API_TOKEN", `<div class="savebar">`)
		})
	}
	e.spy.none(t)
}

func TestEnvSecretControlsDisabledWithoutScript(t *testing.T) {
	e := newEnvFx(t)
	form := envSection(t, e.page(t))
	controls := 0
	for _, tag := range regexp.MustCompile(`<input\b[^>]*data-secret-(?:input|toggle)[^>]*>`).FindAllString(form, -1) {
		controls++
		a := envAttrs(tag)
		if _, ok := a["disabled"]; !ok {
			t.Errorf("secret control not disabled: %s", tag)
		}
		if _, ok := a["data-secret-input"]; ok {
			if _, has := a["value"]; has {
				t.Errorf("secret input carries a value: %s", tag)
			}
		}
	}
	if controls != 2 { // STRIPE_KEY's Replace, the add row's Secret box
		t.Fatalf("found %d secret controls, want 2:\n%s", controls, form)
	}
	mustContain(t, form, "<noscript>", "You need JavaScript to set a secret here.")
	mustNotContain(t, form, e.envelope)
}

func TestEnvSealAttributes(t *testing.T) {
	formTag := func(t *testing.T, body string) map[string]string {
		t.Helper()
		tag := regexp.MustCompile(`<form method="post" action="[^"]*/settings/environments#after-save"[^>]*>`).FindString(body)
		if tag == "" {
			t.Fatalf("no form:\n%s", body)
		}
		return envAttrs(strings.Replace(tag, "<form", "<input", 1))
	}
	sealedTo := func(t *testing.T, body string) string {
		t.Helper()
		return envFields(t, body).Get("sealed_to")
	}

	t.Run("platform app v1", func(t *testing.T) {
		appconfig.SetBoundSealing(false)
		e := newEnvFx(t)
		body := e.page(t)
		a := formTag(t, body)
		fp, _ := appconfig.PublicFingerprint(e.pub)
		if a["data-seal-pub"] != e.pub || a["data-seal-version"] != "1" || sealedTo(t, body) != fp {
			t.Fatalf("form = %v sealed_to %q, want v1 to the deployment key %s", a, sealedTo(t, body), fp)
		}
		if _, ok := a["data-account"]; ok {
			t.Fatalf("v1 form carries data-account: %v", a)
		}
		if a["data-msg-chars"] != envCopyDraft.MsgChars || a["data-msg-changed"] != envCopyDraft.MsgChanged {
			t.Fatalf("the script's refusals are not the copy's: %v", a)
		}
	})
	t.Run("platform app v2", func(t *testing.T) {
		appconfig.SetBoundSealing(true)
		t.Cleanup(func() { appconfig.SetBoundSealing(false) })
		e := newEnvFx(t)
		a := formTag(t, e.page(t))
		if a["data-seal-version"] != "2" || a["data-account"] != e.fx.sqid || a["data-app"] != "shop" {
			t.Fatalf("form = %v, want v2 bound to %s/shop", a, e.fx.sqid)
		}
	})
	t.Run("fleet app", func(t *testing.T) {
		appconfig.SetBoundSealing(false)
		fx, _, k := skFleetShop(t, "code-env-fleet", true)
		c := signInPaul(t, fx)
		_, _, body := get(t, c, fx.u("/apps/shop/settings/environments"))
		a := formTag(t, body)
		if a["data-seal-pub"] != k.pub || a["data-seal-version"] != "2" || a["data-account"] != fx.sqid || a["data-app"] != "shop" || sealedTo(t, body) != k.fp {
			t.Fatalf("form = %v sealed_to %q, want v2 to home's key %s", a, sealedTo(t, body), k.fp)
		}
	})
	t.Run("keyless fleet", func(t *testing.T) {
		fx, _, _ := skFleetShop(t, "code-env-keyless", false)
		c := signInPaul(t, fx)
		_, _, body := get(t, c, fx.u("/apps/shop/settings/environments"))
		a := formTag(t, body)
		if _, ok := a["data-seal-pub"]; ok {
			t.Fatalf("keyless fleet form carries a key: %v", a)
		}
		form := envSection(t, body)
		mustContain(t, form, "home has not set up a secrets key yet, so you cannot set secrets for this app.",
			`<input type="checkbox" id="add.default.secret" name="add.default.secret" value="1" disabled>`)
		mustNotContain(t, form, "data-secret-", `name="sealed_to"`)
		mustNotContain(t, body, "carlosConfigSeal")
	})
	t.Run("no deployment key", func(t *testing.T) {
		e := newEnvFx(t)
		e.fx.srv.cfg.SecretsPub = ""
		form := envSection(t, e.page(t))
		mustContain(t, form, "has not set up a secrets key, so you cannot set secrets here.")
		mustNotContain(t, form, "data-secret-", "data-seal-pub")
	})
}

func TestEnvCopyNoDashes(t *testing.T) {
	rv := reflect.ValueOf(envCopyFor("Example Cloud"))
	for i := 0; i < rv.NumField(); i++ {
		f, name := rv.Field(i).String(), rv.Type().Field(i).Name
		if f == "" {
			t.Errorf("%s is empty", name)
		}
		if strings.ContainsAny(f, "\u2014\u2013") {
			t.Errorf("%s has an em or en dash: %q", name, f)
		}
		if strings.Contains(f, "{console}") {
			t.Errorf("%s still has {console}: %q", name, f)
		}
	}
	// Every config refusal has a line of its own.
	c := envCopyFor("Example Cloud")
	for _, code := range []configRefusalCode{
		configRefusalEnvName, configRefusalEnvDefault, configRefusalVarName, configRefusalVarValue,
		configRefusalEnvEnvelope, configRefusalSecretEnvelope, configRefusalSecretPlaintext, configRefusalVarKind,
		configRefusalKeylessFleet, configRefusalSealedWrongKey, configRefusalSealedUnchecked, configRefusalSealedOld,
		configRefusalNotFound, configRefusalConflict, configRefusalNothingToRemove, configRefusalStore, configRefusalSealKey,
	} {
		line := c.refusal(&configRefusal{Code: code, Var: "API_KEY"}, "home")
		if line == "" || strings.Contains(line, "{") {
			t.Errorf("%s: %q", code, line)
		}
		if code != configRefusalStore && line == c.RefStore {
			t.Errorf("%s has no line of its own", code)
		}
	}
}

// writeInput is the draft as Task 8's save hands it to writeConfig.
func TestEnvDraftWriteInput(t *testing.T) {
	d := &envDraft{Bundle: "default", Values: map[string]string{"A": "1"}, New: map[string]string{"B": "2"},
		Secrets: map[string]envSecret{"C": {Envelope: "env", FP: "fp"}}, Unset: []string{"D"}}
	in, unset := d.writeInput()
	want := map[string]configVarIn{"A": {Kind: "env", Value: "1"}, "B": {Kind: "env", Value: "2"}, "C": {Kind: "secret", Envelope: "env", SealedTo: "fp"}}
	if !reflect.DeepEqual(in, want) || !reflect.DeepEqual(unset, []string{"D"}) || d.envName() != "" {
		t.Fatalf("writeInput = %v %v %q", in, unset, d.envName())
	}
}

// TestEnvFormChromium renders the section from a fixture console and drives
// it in a real browser: a secret Add posts only an envelope (no plaintext,
// no value field, the empty Replace field neither blocks nor posts), a
// Replace posts only its envelope, and the console stages what the browser
// sent; a Save with a replaced secret and an edit posts once, envelope
// only, and saves on the console. With ENV_FORM_SHOTS set to a directory it
// also writes 390 px and 1280 px screenshots there.
func TestEnvFormChromium(t *testing.T) {
	chromium, err := exec.LookPath("chromium")
	if err != nil {
		t.Skip("no installed headless browser")
	}
	node := nodeOrSkip(t)
	appconfig.SetBoundSealing(true)
	t.Cleanup(func() { appconfig.SetBoundSealing(false) })
	e := newEnvFx(t)
	if _, err := appconfig.ApplyEnvironment(context.Background(), e.fx.rel, e.fx.sqid, "shop", "staging",
		map[string]appconfig.Var{"LOG_LEVEL": {Kind: "env", Value: "debug"}}, nil); err != nil {
		t.Fatal(err)
	}
	page := e.page(t)
	action := html.UnescapeString(regexp.MustCompile(`<form method="post" action="([^"]*/settings/environments)#after-save"`).FindStringSubmatch(page)[1])

	var mu sync.Mutex
	var posts []url.Values
	mux := http.NewServeMux()
	mux.HandleFunc("GET /page", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(page))
	})
	mux.HandleFunc("POST "+action, func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		mu.Lock()
		posts = append(posts, r.PostForm)
		mu.Unlock()
		http.Redirect(w, r, "/posted", http.StatusSeeOther)
	})
	mux.HandleFunc("GET /posted", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("posted")) })
	ts := httptest.NewServer(mux) // 127.0.0.1
	defer ts.Close()

	const secret, replaced, saved = "whsec_0123456789abcdef", "sk_live_replaced", "sk_live_saved"
	type scene struct {
		URL   string            `json:"url"`
		Fill  map[string]string `json:"fill"`
		Tick  []string          `json:"tick"`
		Click string            `json:"click"`
		Input bool              `json:"input,omitempty"`
		Check string            `json:"check,omitempty"`
		// NoScript loads and drives the page with its scripts disabled.
		NoScript bool `json:"noscript,omitempty"`
	}
	scenes := []scene{
		{ts.URL + "/page", map[string]string{"add.default.name": "WEBHOOK_SECRET", "add.default.value": secret}, []string{"add.default.secret"}, "add:default", false,
			`document.querySelector(".savebar").hidden === true`, false},
		{ts.URL + "/page", map[string]string{"sec.default.STRIPE_KEY": replaced}, nil, "stage", false, "", false},
		// An edit in a panel shows the hidden save bar; its Discard posts.
		{ts.URL + "/page", map[string]string{"val.default.LOG_LEVEL": "warn"}, nil, "discard", true,
			`document.querySelector(".savebar").hidden === false && getComputedStyle(document.querySelector(".savebar")).display !== "none"`, false},
		// Save with a replaced secret and an ordinary edit: one post, the
		// secret as its envelope only.
		{ts.URL + "/page", map[string]string{"val.default.LOG_LEVEL": "warn", "sec.default.STRIPE_KEY": saved}, nil, "save", true, "", false},
		// JavaScript off (branch review P2-4): the save bar is shown, over
		// the console's global [hidden] rule, and an ordinary edit saves
		// through its visible Save button.
		{ts.URL + "/page", map[string]string{"val.default.LOG_LEVEL": "error"}, nil, "save", false,
			`(() => { const bar = document.querySelector(".savebar"), save = bar.querySelector('button[value="save"]');
			  const r = save.getBoundingClientRect();
			  return bar.hidden === true && getComputedStyle(bar).display === "flex" && r.width > 0 && r.height > 0; })()`, true},
	}
	payload, _ := json.Marshal(scenes)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "testdata/configseal_browser.mjs", chromium, t.TempDir(), string(payload))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("browser: %v\n%s", err, out)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(posts) != 5 {
		t.Fatalf("%d posts, want 5: %v", len(posts), posts)
	}
	if d := posts[2]; d.Get("op") != "discard" || d.Get("val.default.LOG_LEVEL") != "warn" {
		t.Errorf("discard posted %v", d)
	}
	for i, f := range posts {
		for k, vs := range f {
			if strings.HasPrefix(k, "sec.") {
				t.Errorf("post %d: a Replace field was posted: %s", i, k)
			}
			for _, v := range vs {
				if strings.Contains(v, secret) || strings.Contains(v, replaced) || strings.Contains(v, saved) {
					t.Errorf("post %d: field %s carries plaintext", i, k)
				}
			}
		}
	}
	add, rep := posts[0], posts[1]
	if _, ok := add["add.default.value"]; ok {
		t.Error("add: the value field was posted")
	}
	if add.Get("op") != "add:default" || add.Get("add.default.secret") != "1" || add.Get("env.default.STRIPE_KEY") != "" {
		t.Errorf("add posted %v", add)
	}
	if rep.Get("op") != "stage" || rep.Get("addenv.default") != "" {
		t.Errorf("replace posted %v", rep)
	}
	checkBrowserEnvelope(t, e.priv, sealVector{Version: "2", Account: "bab", App: "shop", Plaintext: secret, Envelope: add.Get("addenv.default")})
	checkBrowserEnvelope(t, e.priv, sealVector{Version: "2", Account: "bab", App: "shop", Plaintext: replaced, Envelope: rep.Get("env.default.STRIPE_KEY")})
	sv := posts[3]
	if sv.Get("op") != "save" || sv.Get("val.default.LOG_LEVEL") != "warn" || sv.Get("addenv.default") != "" {
		t.Errorf("save posted %v", sv)
	}
	checkBrowserEnvelope(t, e.priv, sealVector{Version: "2", Account: "bab", App: "shop", Plaintext: saved, Envelope: sv.Get("env.default.STRIPE_KEY")})

	// What the browser sent stages on the real console.
	status, _, body := postForm(t, e.c, e.fx.u("/apps/shop/settings/environments"), add)
	if status != http.StatusOK {
		t.Fatalf("console staging the browser's add = %d:\n%s", status, body)
	}
	mustContain(t, body, "1 change: new secret WEBHOOK_SECRET in All environments.")
	mustNotContain(t, body, secret)
	status, _, dbody := postForm(t, e.c, e.fx.u("/apps/shop/settings/environments"), posts[2])
	if status != http.StatusOK {
		t.Fatalf("console discarding the browser's edit = %d", status)
	}
	mustContain(t, dbody, `<div class="savebar" hidden>`, `name="val.default.LOG_LEVEL" value="info"`)
	e.spy.none(t)

	// The browser's Save, on the real console: one write, and the outcome.
	e.spy.mu.Lock()
	e.spy.allow = true
	e.spy.mu.Unlock()
	status, _, sbody := postForm(t, e.c, e.fx.u("/apps/shop/settings/environments"), sv)
	if status != http.StatusOK {
		t.Fatalf("console saving the browser's post = %d:\n%s", status, sbody)
	}
	mustContain(t, sbody, `<section class="env-outcome"`, "Saved 2 changes to All environments.")
	mustNotContain(t, sbody, saved)
	if m, err := appconfig.Get(context.Background(), e.fx.rel, e.fx.sqid, "shop"); err != nil || m.Vars["LOG_LEVEL"].Value != "warn" || m.Vars["STRIPE_KEY"].Envelope != sv.Get("env.default.STRIPE_KEY") {
		t.Fatalf("stored after the browser's save: %+v %v", m, err)
	}

	// The no-script Save, on the real console: the ordinary edit saves.
	ns := posts[4]
	if ns.Get("op") != "save" || ns.Get("val.default.LOG_LEVEL") != "error" {
		t.Errorf("no-script save posted %v", ns)
	}
	// It was posted from the page before the Save above moved the bundle:
	// its versions are brought up to now, or it is (rightly) a conflict.
	fresh := envFields(t, e.page(t))
	for k := range ns {
		if strings.HasPrefix(k, "ver.") {
			ns.Set(k, fresh.Get(k))
		}
	}
	status, _, nbody := postForm(t, e.c, e.fx.u("/apps/shop/settings/environments"), ns)
	if status != http.StatusOK {
		t.Fatalf("console saving the no-script post = %d:\n%s", status, nbody)
	}
	if m, err := appconfig.Get(context.Background(), e.fx.rel, e.fx.sqid, "shop"); err != nil || m.Vars["LOG_LEVEL"].Value != "error" {
		t.Fatalf("stored after the no-script save: %+v %v", m, err)
	}

	if dir := os.Getenv("ENV_FORM_SHOTS"); dir != "" {
		// The staged page, so the save bar shows too.
		page = body
		for _, w := range []string{"390", "1280"} {
			shot := filepath.Join(dir, "env-"+w+".png")
			out, err := exec.CommandContext(ctx, chromium, "--headless=new", "--disable-gpu", "--hide-scrollbars", "--no-sandbox",
				"--virtual-time-budget=2000", "--user-data-dir="+t.TempDir(), "--window-size="+w+",2400",
				"--screenshot="+shot, ts.URL+"/page").CombinedOutput()
			if err != nil {
				t.Fatalf("screenshot %s: %v\n%s", w, err, out)
			}
		}
	}
}
