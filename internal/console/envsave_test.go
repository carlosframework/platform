package console

// Save on the Environments form (console secrets, Task 8): one conditional
// config write, no restart requested, then "After you save" from the
// shared classifier; Retry re-classifies and writes nothing.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// saving lets the fixture's writes through, still recording them, and
// forgets what setup wrote.
func (e *envFx) saving() {
	e.spy.mu.Lock()
	e.spy.allow, e.spy.writes = true, nil
	e.spy.mu.Unlock()
}

func (e *envFx) written() []string {
	e.spy.mu.Lock()
	defer e.spy.mu.Unlock()
	return append([]string(nil), e.spy.writes...)
}

func (e *envFx) stored(t *testing.T) *appconfig.Manifest {
	t.Helper()
	m, err := appconfig.Get(context.Background(), e.fx.rel, e.fx.sqid, "shop")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// envOutcomeRe is the "After you save" section.
var envOutcomeRe = regexp.MustCompile(`(?s)<section class="env-outcome".*?</section>`)

func envOutcomeHTML(t *testing.T, body string) string {
	t.Helper()
	m := envOutcomeRe.FindString(body)
	if m == "" {
		t.Fatalf("no outcome section:\n%s", body)
	}
	return m
}

// envBanner is the refusal banner's text, "" when none.
func envBanner(body string) string {
	m := regexp.MustCompile(`<p class="banner error" role="alert">([^<]*)</p>`).FindStringSubmatch(body)
	if m == nil {
		return ""
	}
	return m[1]
}

func TestEnvSaveWritesOnceNoRestart(t *testing.T) {
	e := newEnvFx(t)
	e.saving()
	if _, err := appconfig.ApplyEnvironment(context.Background(), e.fx.rel, e.fx.sqid, "shop", "staging",
		map[string]appconfig.Var{"LOG_LEVEL": {Kind: "env", Value: "debug"}}, nil); err != nil {
		t.Fatal(err)
	}
	e.saving()
	f := envFields(t, e.page(t))
	replaced := e.seal(t, "new-stripe")
	f.Set("val.default.LOG_LEVEL", "warn")
	f.Set("env.default.STRIPE_KEY", replaced)
	f.Set("bundle", "default")
	status, body := e.post(t, f, "save")
	if status != http.StatusOK {
		t.Fatalf("save = %d:\n%s", status, body)
	}

	// Exactly one manifest write and the generation touch; never a restart.
	cfgKey, genKey := appconfig.Key(e.fx.sqid, "shop"), appconfig.GenKey(e.fx.sqid, "shop")
	var manifests, gens int
	for _, k := range e.written() {
		switch {
		case strings.HasSuffix(k, "restart-gen.json"), strings.HasSuffix(k, "restart-scope.json"),
			k == release.RestartGenKey(e.fx.sqid, "shop"), k == release.RestartScopeKey(e.fx.sqid, "shop"):
			t.Fatalf("Save requested a restart: wrote %s", k)
		case k == cfgKey:
			manifests++
		case k == genKey:
			gens++
		default:
			t.Errorf("Save wrote %s", k)
		}
	}
	if manifests != 1 || gens != 1 {
		t.Fatalf("writes = %v, want one manifest and one generation touch", e.written())
	}
	m := e.stored(t)
	if m.Vars["LOG_LEVEL"].Value != "warn" || m.Vars["STRIPE_KEY"].Envelope != replaced || len(m.Vars) != 2 {
		t.Fatalf("stored = %+v", m.Vars)
	}
	if sm, _, err := appconfig.GetBundle(context.Background(), e.fx.rel, e.fx.sqid, "shop", "staging"); err != nil || sm.Vars["LOG_LEVEL"].Value != "debug" {
		t.Fatalf("staging moved: %+v %v", sm, err)
	}

	// The page is drawn fresh: the new version, nothing staged, the outcome.
	_, ver, _ := appconfig.GetBundle(context.Background(), e.fx.rel, e.fx.sqid, "shop", "")
	mustContain(t, body, `name="ver.default" value="`+ver.String()+`"`, `<div class="savebar" hidden>`,
		`name="val.default.LOG_LEVEL" value="warn"`)
	mustNotContain(t, body, replaced, "newenv.", `name="bundle" value="default"`)
	out := envOutcomeHTML(t, body)
	mustContain(t, out, "After you save", "Saved 2 changes to All environments.",
		"Nothing on this box uses these settings.", "Copies on other boxes may not all be listed here.",
		`href="/a/`+e.fx.srv.mustAccountName(t)+`/apps/shop/instances">See what&#39;s running</a>`)
	mustNotContain(t, out, "unused", "Unused", "<button")
	// The browser lands on the outcome: the form's action names it, and it
	// comes after the form, as in the mockup.
	mustContain(t, body, `/apps/shop/settings/environments#after-save" data-env-form`, `<h2 id="after-save">After you save</h2>`)
	if strings.Index(body, `id="after-save"`) < strings.Index(body, "data-env-form") {
		t.Fatal("the outcome is drawn before the form")
	}

	// The audit row: counts and the bundle, naming this door; no content.
	events, err := e.fx.st.Events(OpsAccountID, "shop", 20)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range events {
		if strings.Contains(ev.Detail, replaced) || strings.Contains(ev.Detail, "warn") || strings.Contains(ev.Detail, "LOG_LEVEL") {
			t.Fatalf("audit row carries content: %q", ev.Detail)
		}
		if ev.Action == "config" && ev.Detail == "config: 2 set, 0 unset (default) (console)" && ev.TargetType == "environment" && ev.Target == "default" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no console config audit row in %+v", events)
	}
}

// mustAccountName is the Nav segment the fixture's pages use.
func (s *Server) mustAccountName(t *testing.T) string {
	t.Helper()
	a, err := s.store.AccountBySqid(release.OpsAccount)
	if err != nil || a == nil {
		t.Fatalf("ops account: %v", err)
	}
	return a.Name
}

func TestEnvSaveConflictKeepsOrdinaryDropsSecrets(t *testing.T) {
	e := newEnvFx(t)
	e.saving()
	f := envFields(t, e.page(t))
	replaced := e.seal(t, "new-stripe")
	f.Set("val.default.LOG_LEVEL", "warn")
	f.Set("new.default.MODE", "fast")
	f.Set("env.default.STRIPE_KEY", replaced)
	f.Set("bundle", "default")
	// Someone else saves first.
	if err := appconfig.SetEnv(context.Background(), e.fx.rel, e.fx.sqid, "shop", map[string]string{"OTHER": "1"}); err != nil {
		t.Fatal(err)
	}
	before := e.stored(t)
	e.saving()
	status, body := e.post(t, f, "save")
	if status != http.StatusConflict {
		t.Fatalf("save over a moved bundle = %d:\n%s", status, body)
	}
	if w := e.written(); len(w) != 0 {
		t.Fatalf("a conflicted save wrote %v", w)
	}
	if after := e.stored(t); !reflect.DeepEqual(after, before) {
		t.Fatalf("stored moved: %+v, was %+v", after, before)
	}
	_, ver, _ := appconfig.GetBundle(context.Background(), e.fx.rel, e.fx.sqid, "shop", "")
	mustContain(t, body, "Someone else saved these settings first. Your other changes are still here. Enter your secrets again.",
		`name="val.default.LOG_LEVEL" value="warn"`, `name="new.default.MODE" value="fast"`,
		`name="ver.default" value="`+ver.String()+`"`, `name="val.default.OTHER" value="1"`,
		"2 changes in All environments: LOG_LEVEL changed, new setting MODE.")
	mustNotContain(t, body, replaced, "newenv.", `class="env-outcome"`)

	// What the page drew saves at the fresh version.
	status, body = e.post(t, envFields(t, body), "save")
	if status != http.StatusOK {
		t.Fatalf("re-save = %d:\n%s", status, body)
	}
	m := e.stored(t)
	if m.Vars["LOG_LEVEL"].Value != "warn" || m.Vars["MODE"].Value != "fast" || m.Vars["OTHER"].Value != "1" || m.Vars["STRIPE_KEY"].Envelope != e.envelope {
		t.Fatalf("stored after re-save = %+v", m.Vars)
	}
	mustContain(t, body, "Saved 2 changes to All environments.")
}

func TestEnvSaveRefusalsPersonCopy(t *testing.T) {
	const marker = `x\bad-value-marker`
	t.Run("var-value", func(t *testing.T) {
		e := newEnvFx(t)
		e.saving()
		f := envFields(t, e.page(t))
		f.Set("val.default.LOG_LEVEL", marker)
		f.Set("new.default.MODE", "fast")
		status, body := e.post(t, f, "save")
		if status != http.StatusBadRequest {
			t.Fatalf("status = %d", status)
		}
		mustContain(t, body, "The value of LOG_LEVEL can&#39;t contain a backslash, a quote, a line break or a NUL character.",
			`name="new.default.MODE" value="fast"`, `<details class="envvar" open><summary><code class="envvar-name">LOG_LEVEL</code>`)
		mustNotContain(t, body, "bad-value-marker")
		if w := e.written(); len(w) != 0 {
			t.Fatalf("wrote %v", w)
		}
	})
	t.Run("key-changed", func(t *testing.T) {
		// An envelope that says it was sealed to a key other than the app's
		// now: refused at this door, every envelope dropped.
		e := newEnvFx(t)
		e.saving()
		f := envFields(t, e.page(t))
		env := e.seal(t, "replacement")
		f.Set("env.default.STRIPE_KEY", env)
		f.Set("sealed_to", strings.Repeat("0", 64))
		status, body := e.post(t, f, "save")
		if status != http.StatusConflict {
			t.Fatalf("status = %d", status)
		}
		mustContain(t, envBanner(body), "This app&#39;s secrets key changed after you entered your secrets, so they were not saved. Enter your secrets again.")
		mustNotContain(t, body, env)
		if w := e.written(); len(w) != 0 {
			t.Fatalf("wrote %v", w)
		}
	})
	t.Run("store", func(t *testing.T) {
		e := newEnvFx(t) // writes under shop refused: the store fails
		env := e.seal(t, "replacement")
		f := envFields(t, e.page(t))
		f.Set("env.default.STRIPE_KEY", env)
		f.Set("new.default.MODE", "fast")
		status, body := e.post(t, f, "save")
		if status != http.StatusBadGateway {
			t.Fatalf("status = %d:\n%s", status, body)
		}
		// Controller ruling: a storage failure on Save draws the section
		// unavailable and nothing posted back, the draft included.
		mustShowUnread(t, body, env, `name="new.default.MODE"`, "2 changes in All environments")
		if m := e.stored(t); m.Vars["LOG_LEVEL"].Value != "info" || m.Vars["STRIPE_KEY"].Envelope != e.envelope || len(m.Vars) != 2 {
			t.Fatalf("stored moved: %+v", m.Vars)
		}
	})

	// The fleet rules: a fleet app's secret must name the fleet's key and be
	// sealed bound; a keyless fleet takes none.
	fleet := func(t *testing.T, code string, withKey bool, edit func(url.Values, skFleetKey, *consoleFixture)) (int, string, *consoleFixture) {
		t.Helper()
		appconfig.SetBoundSealing(false)
		fx, _, k := skFleetShop(t, code, withKey)
		c := signInPaul(t, fx)
		_, _, page := get(t, c, fx.u("/apps/shop/settings/environments"))
		f := envFields(t, page)
		edit(f, k, fx)
		f.Set("op", "save")
		status, _, body := postForm(t, c, fx.u("/apps/shop/settings/environments"), f)
		if m := skStored(t, fx); m != nil {
			if _, ok := m.Vars["API_KEY"]; ok {
				t.Fatalf("a refused save stored API_KEY")
			}
		}
		return status, body, fx
	}
	for _, c := range []struct {
		name, want string
		withKey    bool
		edit       func(url.Values, skFleetKey, *consoleFixture) string
	}{
		// No key named for the envelope: this door cannot say it is the
		// fleet's, so it is refused as sealed to another key.
		{"unchecked", "This app&#39;s secrets key changed after you entered your secrets", true, func(f url.Values, k skFleetKey, fx *consoleFixture) string {
			env := skSeal(t, fx, k.pub, true)
			f.Set("newenv.default.API_KEY", env)
			f.Set("fp.default.API_KEY", "")
			return env
		}},
		{"sealed-old", "API_KEY was sealed in an older format this app&#39;s servers don&#39;t accept.", true, func(f url.Values, k skFleetKey, fx *consoleFixture) string {
			env := skSeal(t, fx, k.pub, false)
			f.Set("newenv.default.API_KEY", env)
			f.Set("fp.default.API_KEY", k.fp)
			return env
		}},
		{"keyless-fleet", "home has no secrets key yet, so secrets can&#39;t be set for this app.", false, func(f url.Values, k skFleetKey, fx *consoleFixture) string {
			env := skSeal(t, fx, k.pub, true)
			f.Set("newenv.default.API_KEY", env)
			f.Set("fp.default.API_KEY", k.fp)
			return env
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var env string
			status, body, fx := fleet(t, "code-envsave-"+c.name, c.withKey, func(f url.Values, k skFleetKey, fx *consoleFixture) { env = c.edit(f, k, fx) })
			if status < 400 {
				t.Fatalf("status = %d", status)
			}
			want := strings.ReplaceAll(c.want, "Example Cloud", fx.srv.consoleName())
			mustContain(t, envBanner(body), want)
			mustNotContain(t, body, env, `class="env-outcome"`)
		})
	}
}

func TestEnvSaveSealedToChecked(t *testing.T) {
	appconfig.SetBoundSealing(false)
	fx, _, k := skFleetShop(t, "code-envsave-sealedto", true)
	c := signInPaul(t, fx)
	_, _, page := get(t, c, fx.u("/apps/shop/settings/environments"))
	f := envFields(t, page)
	if f.Get("sealed_to") != k.fp {
		t.Fatalf("page sealed_to = %q, want the fleet key %s", f.Get("sealed_to"), k.fp)
	}
	other := skNewKey(t)
	env := skSeal(t, fx, k.pub, true)
	f.Set("newenv.default.API_KEY", env)
	f.Set("fp.default.API_KEY", other.fp)
	f.Set("op", "save")
	status, _, body := postForm(t, c, fx.u("/apps/shop/settings/environments"), f)
	if status != http.StatusConflict {
		t.Fatalf("wrong key = %d:\n%s", status, body)
	}
	mustContain(t, envBanner(body), "This app&#39;s secrets key changed after you entered your secrets, so they were not saved.")
	mustNotContain(t, body, env, "newenv.")
	if m := skStored(t, fx); m != nil {
		if _, ok := m.Vars["API_KEY"]; ok {
			t.Fatal("stored API_KEY")
		}
	}
	// The right key lands.
	f.Set("fp.default.API_KEY", k.fp)
	if status, _, body = postForm(t, c, fx.u("/apps/shop/settings/environments"), f); status != http.StatusOK {
		t.Fatalf("right sealed_to = %d:\n%s", status, envBanner(body))
	}
	if m := skStored(t, fx); m == nil || m.Vars["API_KEY"].Envelope != env || m.Vars["API_KEY"].SealedTo != k.fp {
		t.Fatalf("stored = %+v", m)
	}
}

// envBucketsFx is shop with, on this box, a socket route, an opted-in addr
// route and a sidecar no report says is managed, plus a provision record
// for a host on another box.
func envBucketsFx(t *testing.T) *envFx {
	t.Helper()
	e := newEnvFx(t)
	e.saving()
	ctx := context.Background()
	reg, err := registry.Open(e.fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, rt := range []registry.Route{
		{Host: "sock.shop.example.com", Kind: "instance", Status: "ready", App: "shop", Account: e.fx.sqid, Socket: "/run/carlos/sock.sock"},
		{Host: "addr.shop.example.com", Kind: "instance", Status: "ready", App: "shop", Account: e.fx.sqid, Addr: "127.0.0.1:9001"},
		{Host: "worker.shop.example.com", Kind: "sidecar", Status: "ready", App: "shop", Account: e.fx.sqid},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	if err := provision.CreateRecord(ctx, e.fx.rel, provision.Record{Schema: 1, Host: "remote.shop.example.com", Slug: "remote",
		App: "shop", Account: e.fx.sqid, Channel: "stable", CreatedAt: time.Now().UTC(), CreatedBy: "paul@keymail.dev"}); err != nil {
		t.Fatal(err)
	}
	optIn(t, e.fx, "shop")
	e.saving()
	return e
}

func TestEnvSaveOutcomeBuckets(t *testing.T) {
	e := envBucketsFx(t)
	f := envFields(t, e.page(t))
	f.Set("val.default.LOG_LEVEL", "warn")
	status, body := e.post(t, f, "save")
	if status != http.StatusOK {
		t.Fatalf("save = %d:\n%s", status, envBanner(body))
	}
	out := envOutcomeHTML(t, body)
	row := func(host, chip string) string {
		return `<span class="envvar-name">` + host + `</span><span class="envvar-value"><span class="chip ` + chip
	}
	mustContain(t, out, "Saved 1 change to All environments.",
		row("sock.shop.example.com", "chip-health-ok\">Updates itself"),
		row("addr.shop.example.com", "chip-canary\">Restart it yourself"),
		row("worker.shop.example.com", "chip-canary\">Restart it yourself"),
		row("remote.shop.example.com", "chip-health-unknown\">Can&#39;t see"),
		"addr.shop.example.com: your app runs this one itself. Restart it the way you started it.",
		`worker.shop.example.com: a background worker. <a href="/a/`+e.fx.srv.mustAccountName(t)+`/apps/shop/instances">Check Running</a> and restart the app if it hasn&#39;t picked this up.`,
		e.fx.srv.consoleName()+" can&#39;t check this copy from here. See Running to check it.",
		"Copies on other boxes may not all be listed here.")
	mustNotContain(t, out, "Nothing on this box uses", "unused", `name="op" value="check"`)
	// Restart it yourself: each row its How sentence, and no control.
	yours := regexp.MustCompile(`(?s)<li data-outcome="yours">.*?</li>`).FindAllString(out, -1)
	if len(yours) != 4 { // two chip rows, two How sentences
		t.Fatalf("yours rows = %d:\n%s", len(yours), out)
	}
	for _, y := range yours {
		if strings.Contains(y, "<button") || strings.Contains(y, "<form") {
			t.Fatalf("a Restart it yourself row has a control: %s", y)
		}
	}
	if strings.Contains(out, "<button") && !strings.Contains(out, `value="check"`) {
		t.Fatalf("the outcome has a button:\n%s", out)
	}
	for _, k := range e.written() {
		if strings.Contains(k, "restart-") {
			t.Fatalf("Save requested a restart: %s", k)
		}
	}
}

func TestEnvSaveNoRegistryUnknown(t *testing.T) {
	e := newEnvFx(t)
	e.saving()
	// The page itself reads the registry, so it goes away only once the
	// write is under way: from there on this console has not looked.
	reg := e.fx.srv.cfg.Registry
	configPutBeforeApply = func() { e.fx.srv.cfg.Registry = "" }
	t.Cleanup(func() { configPutBeforeApply, e.fx.srv.cfg.Registry = nil, reg })
	f := envFields(t, e.page(t))
	f.Set("val.default.LOG_LEVEL", "warn")
	f.Set("new.default.MODE", "fast")
	status, body := e.post(t, f, "save")
	if status != http.StatusOK {
		t.Fatalf("save = %d:\n%s", status, envBanner(body))
	}
	out := envOutcomeHTML(t, body)
	mustContain(t, out, "Saved 2 changes to All environments.",
		"Saved, but "+e.fx.srv.consoleName()+" couldn&#39;t check what uses these settings just now.",
		`name="check_bundle" value="default"`, `name="check_key" value="LOG_LEVEL"`, `name="check_key" value="MODE"`,
		`<button type="submit" class="btn-sm btn-secondary" name="op" value="check">Retry</button>`,
		"Copies on other boxes may not all be listed here.")
	mustNotContain(t, out, "Nothing on this box uses")
}

func TestEnvSaveCheckRerunsWithoutWrite(t *testing.T) {
	e := envBucketsFx(t)
	e.spy.mu.Lock()
	e.spy.allow, e.spy.writes = false, nil // any write now fails and is recorded
	e.spy.mu.Unlock()
	csrf := envFields(t, e.page(t)).Get("csrf")
	check := func(fields url.Values) (int, string) {
		t.Helper()
		fields.Set("csrf", csrf)
		status, _, body := postForm(t, e.c, e.fx.u("/apps/shop/settings/environments"), fields)
		return status, body
	}
	status, body := check(url.Values{"op": {"check"}, "check_bundle": {"default"}, "check_key": {"LOG_LEVEL"}})
	if status != http.StatusOK {
		t.Fatalf("check = %d:\n%s", status, envBanner(body))
	}
	out := envOutcomeHTML(t, body)
	mustContain(t, out, "Updates itself", "Restart it yourself", "Can&#39;t see", "Copies on other boxes may not all be listed here.")
	mustNotContain(t, out, "Saved ")
	e.spy.none(t)

	for name, fields := range map[string]url.Values{
		"unknown bundle": {"op": {"check"}, "check_bundle": {"nope"}, "check_key": {"LOG_LEVEL"}},
		"bad key":        {"op": {"check"}, "check_bundle": {"default"}, "check_key": {"not a name"}},
	} {
		status, body := check(fields)
		if status != http.StatusBadRequest {
			t.Fatalf("%s: check = %d", name, status)
		}
		mustContain(t, envBanner(body), "Couldn&#39;t check the save again. Reload the page.")
		mustNotContain(t, body, `class="env-outcome"`)
	}
	e.spy.none(t)
}

// TestEnvOutcomeMatchesCLIWire: one WriteReach, through the CLI's wire
// (reachWire, over restartWire) and through the page's builder, names the
// same hosts in each bucket.
func TestEnvOutcomeMatchesCLIWire(t *testing.T) {
	hostsOf := func(l []apiConfigReachHost) []string {
		var out []string
		for _, h := range l {
			out = append(out, h.Host)
		}
		return out
	}
	rowHosts := func(l []envOutcomeRow) []string {
		var out []string
		for _, r := range l {
			out = append(out, r.Host)
		}
		return out
	}
	compare := func(t *testing.T, reach appconfig.WriteReach) {
		t.Helper()
		wire := reachWire(reach)
		o := envOutcomeOf(envCopyFor("Example Cloud"), "default", "All environments", 1, []string{"LOG_LEVEL"}, reach, true)
		for name, pair := range map[string][2][]string{
			"self":     {hostsOf(wire.Self), rowHosts(o.Self)},
			"yours":    {hostsOf(wire.Yours), rowHosts(o.Yours)},
			"starting": {hostsOf(wire.Starting), rowHosts(o.Starting)},
			"unseen":   {wire.Unseen, o.Unseen},
			// Branch review P2-1: every classifier Unresolved host survives
			// the wire, not only the legacy predicates' subset.
			"unresolved": {hostsOf(wire.UnresolvedRoutes), o.Unresolved},
		} {
			if !reflect.DeepEqual(pair[0], pair[1]) {
				t.Errorf("%s: CLI %v, page %v", name, pair[0], pair[1])
			}
		}
		// The how agrees too: the wire's sidecar is the page's Running link.
		for i, h := range wire.Yours {
			if (h.How == string(appconfig.ReachHowSidecar)) != (o.Yours[i].Link != "") {
				t.Errorf("yours %s: CLI how %q, page link %q", h.Host, h.How, o.Yours[i].Link)
			}
		}
		for i, h := range wire.Starting {
			if (h.Why == string(appconfig.ReachWhyAsleep)) != o.Starting[i].Asleep() {
				t.Errorf("starting %s: CLI why %q, page chip %q", h.Host, h.Why, o.Starting[i].Chip)
			}
		}
	}
	t.Run("classified", func(t *testing.T) {
		e := envBucketsFx(t)
		reach, ok := e.fx.srv.classifyConfigWrite(context.Background(), e.fx.sqid, "shop", "", []string{"LOG_LEVEL"})
		if !ok || len(reach.Self) == 0 || len(reach.Yours) != 2 || len(reach.Unseen) != 1 {
			t.Fatalf("classification = %+v %v, want every bucket the fixture builds", reach, ok)
		}
		compare(t, reach)
	})
	t.Run("every bucket", func(t *testing.T) {
		compare(t, appconfig.WriteReach{
			Self:       []appconfig.ReachHost{{Host: "a.example.com", Shape: appconfig.ReachShapeUnit}},
			Yours:      []appconfig.ReachHost{{Host: "b.example.com", How: appconfig.ReachHowAddr}, {Host: "c.example.com", How: appconfig.ReachHowSidecar}},
			Starting:   []appconfig.ReachHost{{Host: "d.example.com", Why: appconfig.ReachWhyAsleep}, {Host: "e.example.com", Why: appconfig.ReachWhyNotRunning}},
			Unseen:     []string{"f.example.com"},
			Unresolved: []appconfig.ReachHost{{Host: "g.example.com"}},
		})
	})
	// The classifier's Unresolved shapes the legacy notice does not name:
	// a route bound to a bundle that does not exist, and an exec route
	// whose config file name another route owns. Each reaches the wire's
	// unresolved_routes (and so the CLI) as it reaches the page.
	for name, rt := range map[string][]registry.Route{
		"missing bound bundle": {{Host: "bound.shop.example.com", Kind: "instance", Status: "ready", App: "shop", Socket: "/run/carlos/bound.sock", Environment: "gone"}},
		"config-name collision": {
			{Host: "clash.shop.example.com", Kind: "instance", Status: "ready", App: "shop", Socket: "/run/carlos/clash.sock"},
			{Host: "clash.shop.example.com.config", Kind: "instance", Status: "ready", App: "other", Socket: "/run/carlos/other.sock"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := envBucketsFx(t)
			reg, err := registry.Open(e.fx.regPath)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rt {
				r.Account = e.fx.sqid
				if err := reg.Upsert(r); err != nil {
					t.Fatal(err)
				}
			}
			reach, ok := e.fx.srv.classifyConfigWrite(context.Background(), e.fx.sqid, "shop", "", []string{"LOG_LEVEL"})
			if !ok || len(reach.Unresolved) != 1 || reach.Unresolved[0].Host != rt[0].Host {
				t.Fatalf("classification = %+v %v, want %s unresolved", reach, ok, rt[0].Host)
			}
			compare(t, reach)
			raw, err := json.Marshal(reachWire(reach))
			if err != nil {
				t.Fatal(err)
			}
			if want := `"unresolved_routes":[{"host":"` + rt[0].Host + `"}]`; !strings.Contains(string(raw), want) {
				t.Fatalf("wire = %s, want %s", raw, want)
			}
		})
	}
}

// Asleep reports whether the row is an asleep one (TestEnvOutcomeMatchesCLIWire).
func (r envOutcomeRow) Asleep() bool { return r.why == appconfig.ReachWhyAsleep }

func TestEnvSaveRateLimited(t *testing.T) {
	e := newEnvFx(t)
	e.saving()
	body := e.page(t)
	for i := 0; i < cliWriteBurst+3; i++ {
		f := envFields(t, body)
		f.Set("val.default.LOG_LEVEL", fmt.Sprintf("v%d", i))
		var status int
		status, body = e.post(t, f, "save")
		if status == http.StatusOK {
			continue
		}
		if status != http.StatusTooManyRequests {
			t.Fatalf("save %d = %d:\n%s", i, status, envBanner(body))
		}
		if i == 0 {
			t.Fatal("the first save was refused")
		}
		// Refused at the door, before the page or a bundle is read: a
		// message, no form drawn, nothing written.
		mustContain(t, body, "Too many changes at once. Nothing was saved. Try again in a minute.")
		mustNotContain(t, body, "data-env-form", fmt.Sprintf("v%d", i))
		if got := e.stored(t).Vars["LOG_LEVEL"].Value; got != fmt.Sprintf("v%d", i-1) {
			t.Fatalf("stored LOG_LEVEL = %q after a refused save, want v%d", got, i-1)
		}
		return
	}
	t.Fatalf("Save was never rate-limited in %d attempts", cliWriteBurst+3)
}

// TestEnvSaveRefusesOtherBundleEdits: an edit or a staged field in a card
// other than the one being saved is never dropped silently. The Save is
// refused with the one-at-a-time copy, nothing is written, the draft stays.
func TestEnvSaveRefusesOtherBundleEdits(t *testing.T) {
	for name, edit := range map[string]func(url.Values){
		"edited value": func(f url.Values) { f.Set("val.staging.LOG_LEVEL", "trace") },
		"staged field": func(f url.Values) { f.Set("new.staging.OTHER", "x") },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnvFx(t)
			e.saving()
			if _, err := appconfig.ApplyEnvironment(context.Background(), e.fx.rel, e.fx.sqid, "shop", "staging",
				map[string]appconfig.Var{"LOG_LEVEL": {Kind: "env", Value: "debug"}}, nil); err != nil {
				t.Fatal(err)
			}
			e.saving()
			f := envFields(t, e.page(t))
			f.Set("val.default.LOG_LEVEL", "warn")
			f.Set("bundle", "default")
			edit(f)
			status, body := e.post(t, f, "save")
			if status != http.StatusBadRequest {
				t.Fatalf("save = %d, want 400", status)
			}
			mustContain(t, envBanner(body), "You can change one environment at a time. Save or discard your changes to All environments first.")
			mustContain(t, body, `name="val.default.LOG_LEVEL" value="warn"`, `name="bundle" value="default"`)
			mustNotContain(t, body, `class="env-outcome"`)
			if w := e.written(); len(w) != 0 {
				t.Fatalf("wrote %v", w)
			}
			if m := e.stored(t); m.Vars["LOG_LEVEL"].Value != "info" {
				t.Fatalf("default moved: %+v", m.Vars)
			}
		})
	}
}

// TestEnvSaveCheckRateLimited: Retry spends Save's budget.
func TestEnvSaveCheckRateLimited(t *testing.T) {
	e := newEnvFx(t)
	csrf := envFields(t, e.page(t)).Get("csrf")
	for i := 0; i < cliWriteBurst+3; i++ {
		status, _, body := postForm(t, e.c, e.fx.u("/apps/shop/settings/environments"),
			url.Values{"csrf": {csrf}, "op": {"check"}, "check_bundle": {"default"}, "check_key": {"LOG_LEVEL"}})
		if status == http.StatusOK {
			continue
		}
		if status != http.StatusTooManyRequests || i == 0 {
			t.Fatalf("check %d = %d", i, status)
		}
		mustContain(t, body, "Too many checks at once. Try again in a minute.")
		mustNotContain(t, body, `class="env-outcome"`)
		// The same budget: a Save now is refused too.
		f := envFields(t, e.page(t))
		f.Set("val.default.LOG_LEVEL", "warn")
		if status, _ := e.post(t, f, "save"); status != http.StatusTooManyRequests {
			t.Fatalf("save after the checks = %d, want 429", status)
		}
		e.spy.none(t)
		return
	}
	t.Fatalf("check was never rate-limited in %d attempts", cliWriteBurst+3)
}
