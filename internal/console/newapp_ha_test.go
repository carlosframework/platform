package console

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
)

// The web create's HA checkbox and Settings' HA status line (G6 Task 6).
// Every world is haRegionFixture's, so its own success control (a plain
// API create in the HA region) has passed first. The form's picker renders
// only with the region switch on and at least two eligible regions
// (newAppPicker); the default world publishes ie, uk and us.

// haBrowser signs paul (the owner of bab) in to w's console.
func haBrowser(t *testing.T, w *haRegionWorld) (*http.Client, string) {
	t.Helper()
	return signInAs(t, w.consoleFixture, "paul@keymail.dev", "code-"+strings.ReplaceAll(t.Name(), "/", "-"))
}

// haPickerAbsentWorld is dev's shape: the home ie is the HA region and the
// only published box, so the switch is on but the picker is absent.
func haPickerAbsentWorld(t *testing.T, accounts []string) *haRegionWorld {
	t.Helper()
	return haRegionFixture(t, haRegionOpts{Accounts: accounts, Region: "ie", Edges: map[string]string{"ie-box": homeBox}})
}

// usHAOption is the picker's us option with its HA mark.
const usHAOption = `<option value="us" data-ha>`

// hiddenInput matches a rendered hidden input's name and value.
var hiddenInput = regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`)

// renderedNewAppFields is what the create form as rendered for w posts
// with nothing ticked or typed: its hidden inputs (the CSRF value is
// replaced by postNewApp). Tests that must post what the page posts use
// it rather than a hand-written field set.
func renderedNewAppFields(t *testing.T, w *haRegionWorld, c *http.Client) url.Values {
	t.Helper()
	_, _, body := get(t, c, w.u("/apps/new"))
	form := url.Values{}
	for _, m := range hiddenInput.FindAllStringSubmatch(newAppForm(t, body), -1) {
		form.Add(html.UnescapeString(m[1]), html.UnescapeString(m[2]))
	}
	return form
}

// postNewApp posts the browser create form, refused or not, and reports
// the status and the redirect.
func postNewApp(t *testing.T, w *haRegionWorld, c *http.Client, csrf string, form url.Values) (int, string) {
	t.Helper()
	form.Set("csrf", csrf)
	status, loc, _ := postForm(t, c, w.u("/apps/new"), form)
	return status, loc
}

// browserRefused checks both the inline response and the untouched stores.
func browserRefused(t *testing.T, w *haRegionWorld, c *http.Client, csrf, name string, allow haAllow, form url.Values, msg string) {
	t.Helper()
	w.refused(t, name, allow, func() (int, map[string]any) {
		form.Set("csrf", csrf)
		status, loc, body := postForm(t, c, w.u("/apps/new"), form)
		if status != http.StatusUnprocessableEntity || loc != "" || !has(body, msg) || !strings.Contains(body, `value="`+name+`"`) {
			t.Errorf("%s: refused create = %d -> %q, want inline %q and retained name", name, status, loc, msg)
		}
		return status, nil
	})
}

// wantCreated wants a 303 to name's app page and a live row.
func wantCreated(t *testing.T, w *haRegionWorld, what, name string, status int, loc string) {
	t.Helper()
	if status != http.StatusSeeOther || loc != w.path("/apps/"+name) {
		t.Fatalf("%s: create = %d %q, want 303 to the app page", what, status, loc)
	}
	if has, err := w.st.HasAppIn(OpsAccountID, name); err != nil || !has {
		t.Fatalf("%s: HasAppIn = %v %v, want a row", what, has, err)
	}
}

func TestNewAppHACheckboxOnlyForListedAccounts(t *testing.T) {
	t.Run("listed, picker with us", func(t *testing.T) {
		w := haRegionFixture(t, haRegionOpts{Accounts: []string{"bab"}})
		c, _ := haBrowser(t, w)
		_, _, body := get(t, c, w.u("/apps/new"))
		form := newAppForm(t, body)
		// Control: the picker renders, with us.
		if !strings.Contains(form, `id="app-region"`) || !strings.Contains(form, `value="us"`) {
			t.Fatalf("control: no picker with us in\n%s", form)
		}
		if !strings.Contains(form, `name="ha"`) || !has(form, haCopyLabel) || !has(form, haCopyExplainer) ||
			!has(form, haCopyDocsLink) || !strings.Contains(form, haDocsURL) {
			t.Errorf("listed: no HA checkbox with its copy in\n%s", form)
		}
		if !strings.Contains(form, usHAOption) {
			t.Errorf("listed: the us option carries no data-ha in\n%s", form)
		}
		for _, o := range []string{`<option value="ie" data-ha>`, `<option value="uk" data-ha>`} {
			if strings.Contains(form, o) {
				t.Errorf("listed: a non-HA option is marked: %s", o)
			}
		}
		if strings.Contains(form, `name="ha_region"`) {
			t.Errorf("listed with a picker: a hidden HA region input in\n%s", form)
		}
	})

	t.Run("unlisted", func(t *testing.T) {
		w := haRegionFixture(t, haRegionOpts{Accounts: []string{"cdef"}})
		c, _ := haBrowser(t, w)
		_, _, body := get(t, c, w.u("/apps/new"))
		form := newAppForm(t, body)
		if !strings.Contains(form, `id="app-region"`) || !strings.Contains(form, `value="us"`) {
			t.Fatalf("control: no picker with us in\n%s", form)
		}
		if strings.Contains(form, `name="ha"`) || strings.Contains(form, "data-ha") || has(form, haCopyLabel) {
			t.Errorf("unlisted: the form offers HA:\n%s", form)
		}
	})

	t.Run("listed, no HA option and the home not HA", func(t *testing.T) {
		w := haRegionFixture(t, haRegionOpts{Accounts: []string{"bab"}})
		// After the world's control: us's box loses the secrets key, so us
		// is no longer eligible (as ukNoKey).
		setEdges(t, w.consoleFixture, map[string]string{"us-box": edgeJSON("us-box", "1.2.3.6", "us-east-1", "us",
			edgeOpts{hib: bp(true), shared: bp(true), inbound: bp(true)})})
		c, _ := haBrowser(t, w)
		_, _, body := get(t, c, w.u("/apps/new"))
		form := newAppForm(t, body)
		if !strings.Contains(form, `id="app-region"`) || !strings.Contains(form, `value="uk"`) || strings.Contains(form, `value="us"`) {
			t.Fatalf("control: want a picker with uk and no us in\n%s", form)
		}
		if strings.Contains(form, `name="ha"`) || strings.Contains(form, "data-ha") {
			t.Errorf("no HA region to pick: the form offers HA:\n%s", form)
		}
	})

	t.Run("picker absent, home HA", func(t *testing.T) {
		w := haPickerAbsentWorld(t, []string{"bab"})
		c, _ := haBrowser(t, w)
		_, _, body := get(t, c, w.u("/apps/new"))
		form := newAppForm(t, body)
		if strings.Contains(form, `id="app-region"`) {
			t.Fatalf("control: the picker rendered in\n%s", form)
		}
		if !strings.Contains(form, `name="ha"`) || !has(form, haCopyLabel) {
			t.Errorf("picker absent: no HA checkbox in\n%s", form)
		}
		if !strings.Contains(form, `<input type="hidden" name="ha_region" value="ie">`) {
			t.Errorf("picker absent: no hidden HA region ie in\n%s", form)
		}
		// The fallback is HA's own field: the form posts no region, as
		// before Task 6 (TestNewAppHAUncheckedKeepsRegionSource).
		if strings.Contains(form, `name="region"`) {
			t.Errorf("picker absent: the form posts a region in\n%s", form)
		}
	})

	t.Run("picker absent, home HA, unlisted", func(t *testing.T) {
		w := haPickerAbsentWorld(t, nil)
		c, _ := haBrowser(t, w)
		_, _, body := get(t, c, w.u("/apps/new"))
		form := newAppForm(t, body)
		if strings.Contains(form, `id="app-region"`) {
			t.Fatalf("control: the picker rendered in\n%s", form)
		}
		if strings.Contains(form, `name="ha"`) || strings.Contains(form, `name="region"`) || strings.Contains(form, `name="ha_region"`) {
			t.Errorf("unlisted: the form offers HA:\n%s", form)
		}
	})
}

func TestNewAppHAForgedByUnlistedRefused(t *testing.T) {
	w := haRegionFixture(t, haRegionOpts{Accounts: []string{"cdef"}})
	c, csrf := haBrowser(t, w)
	// The door validates the explicit region before the HA choice, so the
	// refusal makes exactly that check's reads.
	browserRefused(t, w, c, csrf, "forged", haAllow{Ops: haRegionCheckOps()},
		url.Values{"name": {"forged"}, "region": {"us"}, "ha": {"1"}}, sentenceCase(haCopyNotAllowed))
	// Control: the same POST without ha creates a plain app.
	status, loc := postNewApp(t, w, c, csrf, url.Values{"name": {"forged"}, "region": {"us"}})
	wantCreated(t, w, "unlisted plain", "forged", status, loc)
	if pool, _, _ := w.st.AppHAPool(context.Background(), OpsAccountID, "forged"); pool != "" {
		t.Fatalf("unlisted plain create stored pool %q", pool)
	}
}

func TestNewAppHANeedsRegion(t *testing.T) {
	w := haRegionFixture(t, haRegionOpts{Accounts: []string{"bab"}})
	c, csrf := haBrowser(t, w)
	for _, region := range []string{autoRegion, ""} {
		form := url.Values{"name": {"noregion"}, "ha": {"1"}}
		if region != "" {
			form.Set("region", region)
		}
		// Rebuilding the picker for the inline error reads the edges
		// and box reports once. An explicit region already read both.
		browserRefused(t, w, c, csrf, "noregion", haAllow{Ops: []string{"list control/edges/", "listmod status/boxes/"}}, form, sentenceCase(haCopyNeedsRegion))
	}
	// Control: the same POST naming us.
	status, loc := postNewApp(t, w, c, csrf, url.Values{"name": {"noregion"}, "region": {"us"}, "ha": {"1"}})
	wantCreated(t, w, "ha in us", "noregion", status, loc)
}

func TestNewAppHANonHARegion(t *testing.T) {
	w := haRegionFixture(t, haRegionOpts{Accounts: []string{"bab"}})
	c, csrf := haBrowser(t, w)
	browserRefused(t, w, c, csrf, "notha", haAllow{Ops: haRegionCheckOps()},
		url.Values{"name": {"notha"}, "region": {"uk"}, "ha": {"1"}}, sentenceCase(fmt.Sprintf(haCopyRegion, w.srv.offlinePlace("uk"))))
	// Control: the same POST in us.
	status, loc := postNewApp(t, w, c, csrf, url.Values{"name": {"notha"}, "region": {"us"}, "ha": {"1"}})
	wantCreated(t, w, "ha in us", "notha", status, loc)
}

// wantHAApp wants name's row bound to pool ha at region (record
// vocabulary) and its manifest written with that pool and region.
func wantHAApp(t *testing.T, w *haRegionWorld, name, region string) {
	t.Helper()
	if pool, at, err := w.st.AppHAPool(context.Background(), OpsAccountID, name); err != nil || pool != "ha" || at != region {
		t.Fatalf("%s: AppHAPool = %q %q %v, want ha %q", name, pool, at, err, region)
	}
	m, err := provision.GetManifest(context.Background(), w.rel, w.sqid, name)
	if err != nil {
		t.Fatalf("%s: manifest: %v", name, err)
	}
	if m.Pool != "ha" || !slices.Equal(m.Regions, []string{region}) {
		t.Fatalf("%s: manifest pool %q regions %q, want ha [%q]", name, m.Pool, m.Regions, region)
	}
}

func TestNewAppHACreatesAndEnables(t *testing.T) {
	t.Run("us", func(t *testing.T) {
		w := haRegionFixture(t, haRegionOpts{Accounts: []string{"bab"}})
		c, csrf := haBrowser(t, w)
		status, loc := postNewApp(t, w, c, csrf, url.Values{"name": {"shop"}, "region": {"us"}, "ha": {"1"}})
		wantCreated(t, w, "ha in us", "shop", status, loc)
		wantHAApp(t, w, "shop", "us")
		if _, _, body := get(t, c, w.u("/apps/shop")); !has(body, journeyCopy["unsigned"]) || has(body, "Created app shop") {
			t.Errorf("want the unsigned console notice without a success flash")
		}
	})

	t.Run("picker absent, the home", func(t *testing.T) {
		w := haPickerAbsentWorld(t, []string{"bab"})
		c, csrf := haBrowser(t, w)
		// What the page posts with the box ticked: its hidden fields (the
		// HA region among them), the name and ha.
		form := renderedNewAppFields(t, w, c)
		if form.Get("ha_region") != "ie" || form.Has("region") {
			t.Fatalf("fixture: the rendered form posts %v, want ha_region ie and no region", form)
		}
		form.Set("name", "shop")
		form.Set("ha", "1")
		status, loc := postNewApp(t, w, c, csrf, form)
		wantCreated(t, w, "ha at home", "shop", status, loc)
		wantHAApp(t, w, "shop", "")
		if r, src, _ := w.st.AppRegion(OpsAccountID, "shop"); r != "" || src != "chosen" {
			t.Errorf("ha at home: AppRegion = %q %q, want the home, chosen", r, src)
		}
	})

	t.Run("the enable refuses after the claim", func(t *testing.T) {
		w := haRegionFixture(t, haRegionOpts{Accounts: []string{"bab"}, Tweak: func(c *Config) { c.AppsDomain = "" }})
		ref := w.srv.instancesConfigured()
		if ref == nil {
			t.Fatal("fixture: instances are configured")
		}
		c, csrf := haBrowser(t, w)
		status, loc := postNewApp(t, w, c, csrf, url.Values{"name": {"shop"}, "region": {"us"}, "ha": {"1"}})
		// The app exists: the person lands on its page with the refusal.
		wantCreated(t, w, "ha, enable refused", "shop", status, loc)
		if pool, at, _ := w.st.AppHAPool(context.Background(), OpsAccountID, "shop"); pool != "ha" || at != "us" {
			t.Fatalf("AppHAPool = %q %q, want ha us", pool, at)
		}
		if _, _, body := get(t, c, w.u("/apps/shop")); !has(body, sentenceCase(ref.Msg)) || has(body, "Created app shop") {
			t.Errorf("the app page does not carry the enable's refusal alone")
		}
		// The refused enable wrote no manifest.
		if _, err := provision.GetManifest(context.Background(), w.rel, w.sqid, "shop"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("refused enable: manifest read = %v, want it absent", err)
		}
		// Control: with the fault removed, the same enable succeeds and
		// binds the row's pool and region.
		w.srv.cfg.AppsDomain = "apps.example.test"
		acct, err := w.st.AccountByID(OpsAccountID)
		if err != nil {
			t.Fatal(err)
		}
		if ref := w.srv.enableHAManifest(context.Background(), acct, "shop", "203.0.113.9"); ref != nil {
			t.Fatalf("control: enable with the apps domain set = %+v", ref)
		}
		wantHAApp(t, w, "shop", "us")
	})
}

// TestNewAppHAUncheckedKeepsRegionSource: with no picker and an HA home, a
// listed account's form carries the HA fallback region, and submitting it
// with the box unticked stores the region and source a plain create stored
// before Task 6 (the form then posted no region), never "chosen".
func TestNewAppHAUncheckedKeepsRegionSource(t *testing.T) {
	w := haPickerAbsentWorld(t, []string{"bab"})
	c, csrf := haBrowser(t, w)
	// Control: the pre-Task-6 form's post (no region field).
	status, loc := postNewApp(t, w, c, csrf, url.Values{"name": {"before"}})
	wantCreated(t, w, "pre-Task-6 form", "before", status, loc)
	wantRegion, wantSource, err := w.st.AppRegion(OpsAccountID, "before")
	if err != nil || wantSource == "chosen" {
		t.Fatalf("control: AppRegion = %q %q %v, want a source the person did not choose", wantRegion, wantSource, err)
	}
	// What the page posts now with the box unticked.
	form := renderedNewAppFields(t, w, c)
	if !form.Has("ha_region") {
		t.Fatalf("fixture: the rendered form carries no HA fallback: %v", form)
	}
	form.Set("name", "after")
	status, loc = postNewApp(t, w, c, csrf, form)
	wantCreated(t, w, "unticked HA form", "after", status, loc)
	if r, src, err := w.st.AppRegion(OpsAccountID, "after"); err != nil || r != wantRegion || src != wantSource {
		t.Errorf("unticked HA form: AppRegion = %q %q %v, want %q %q as before Task 6", r, src, err, wantRegion, wantSource)
	}
	if pool, _, _ := w.st.AppHAPool(context.Background(), OpsAccountID, "after"); pool != "" {
		t.Errorf("unticked HA form stored pool %q", pool)
	}
}

// TestAppSettingsHAStatusLine: Settings > General decides from the app's
// row (SQLite), so a plain app's view reads no manifest (the perf session's
// budget, TestPerfSessionS3Requests). A born-HA row hides the region
// control and shows the line its manifest scopes; a legacy row shows the
// region control and no line, whatever its manifest names.
func TestAppSettingsHAStatusLine(t *testing.T) {
	w := haRegionFixture(t, haRegionOpts{Accounts: []string{"bab"}})
	c, csrf := haBrowser(t, w)
	ctx := context.Background()
	for _, name := range []string{"legacy", "plain"} {
		status, loc := postNewApp(t, w, c, csrf, url.Values{"name": {name}, "region": {"us"}})
		wantCreated(t, w, "plain "+name, name, status, loc)
	}
	// bornha: the browser's HA create, enabled in the same request.
	status, loc := postNewApp(t, w, c, csrf, url.Values{"name": {"bornha"}, "region": {"us"}, "ha": {"1"}})
	wantCreated(t, w, "ha bornha", "bornha", status, loc)
	wantHAApp(t, w, "bornha", "us")
	// Born-HA rows with no manifest yet (API creates, no enable).
	for _, name := range []string{"unenabled", "noregions", "otherpool"} {
		status, res := postJSON(t, newAppURL(w.consoleFixture), map[string]any{"name": name, "region": "us", "ha": true}, w.token)
		if status != http.StatusOK || res["ha_pool"] != "ha" {
			t.Fatalf("API HA create %s = %d %v", name, status, res)
		}
	}
	// Store-mode manifests: legacy is a pre-G6 row whose manifest names the
	// scoped pool (the canaries' shape); noregions names the pool and no
	// region (us is the one HA region holding it); otherpool names a pool
	// that is no region's HA pool.
	for name, m := range map[string]provision.Manifest{
		"legacy":    {Pool: "ha", Regions: []string{"us"}},
		"noregions": {Pool: "ha"},
		"otherpool": {Pool: "shared", Regions: []string{"us"}},
	} {
		m.Schema, m.App, m.Domain = 1, name, w.sqid+".apps.example.test"
		if err := provision.PutManifest(ctx, w.rel, w.sqid, name, m); err != nil {
			t.Fatal(err)
		}
	}
	line := fmt.Sprintf(haCopyStatus, w.srv.offlinePlace("us"))
	settings := func(name string) string {
		t.Helper()
		status, _, body := get(t, c, w.u("/apps/"+name+"/settings/general"))
		if status != http.StatusOK {
			t.Fatalf("%s settings = %d", name, status)
		}
		return body
	}
	regionForm := func(name string) string { return `action="` + w.path("/apps/"+name+"/region") + `"` }

	// Control: a legacy row, with no manifest or an HA-pool one, shows the
	// region form to its owner, and no line.
	for _, name := range []string{"plain", "legacy"} {
		if body := settings(name); !strings.Contains(body, regionForm(name)) || has(body, line) {
			t.Errorf("%s: want the region form and no status line", name)
		}
	}
	// A born-HA row: no region form; the line when its manifest scopes it.
	for name, wantLine := range map[string]bool{"bornha": true, "noregions": true, "unenabled": false, "otherpool": false} {
		body := settings(name)
		if strings.Contains(body, regionForm(name)) {
			t.Errorf("%s: born-HA row: the region form still renders", name)
		}
		if has(body, line) != wantLine {
			t.Errorf("%s: born-HA row: status line shown = %v, want %v", name, has(body, line), wantLine)
		}
	}
}
