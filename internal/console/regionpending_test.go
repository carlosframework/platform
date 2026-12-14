package console

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
)

// historyPending puts the console where a restart leaves it while the
// start-up check runs: the history active, app regions on, the check not
// passed.
func historyPending(t *testing.T, srv *Server) {
	t.Helper()
	srv.hosts.mu.Lock()
	srv.hosts.verified = false
	mode := srv.hosts.state.Mode
	srv.hosts.mu.Unlock()
	if !srv.cfg.AppRegions || mode != provision.HostsModeActive {
		t.Fatalf("the fixture's app regions switch is %v and its history %q, want on and active", srv.cfg.AppRegions, mode)
	}
}

func assertNoApp(t *testing.T, fx *consoleFixture, app string) {
	t.Helper()
	if has, err := fx.st.HasAppIn(OpsAccountID, app); err != nil || has {
		r, src, _ := fx.st.AppRegion(OpsAccountID, app)
		t.Errorf("%s was created in region %q (%s), err %v; want it refused", app, r, src, err)
	}
}

// TestCreateWhileRegionsPending: until the start-up check passes, the
// console does not know where a new app belongs, so every create path
// refuses and stores nothing, and the same request works once it passes.
func TestCreateWhileRegionsPending(t *testing.T) {
	fx, token := regionFixture(t)
	fx.srv.cfg.TemporaryApps = true
	c, csrf := signInAs(t, fx, "paul@keymail.dev", "code-pending")
	// Each create reports whether it made the app, and what it said if not.
	api := func(u string, body map[string]string) func() (bool, string) {
		return func() (bool, string) {
			status, res := postJSON(t, u, body, token)
			if status != http.StatusOK && status != http.StatusServiceUnavailable {
				t.Errorf("status %d, want 200 or 503", status)
			}
			return status == http.StatusOK, errOf(res)
		}
	}
	browser := func(form url.Values) func() (bool, string) {
		return func() (bool, string) {
			form.Set("csrf", csrf)
			status, loc, _ := postForm(t, c, fx.u("/apps/new"), form)
			if status == http.StatusSeeOther && loc != fx.path("/apps/new") {
				return true, ""
			}
			if _, _, body := get(t, c, fx.u("/apps/new")); has(body, sentenceCase(msgAppRegionsPending)) {
				return false, msgAppRegionsPending
			}
			return false, "no message on the form"
		}
	}
	paths := []struct {
		name, app, source string
		create            func() (bool, string)
	}{
		{"cli, chosen region", "cli-chosen", "chosen", api(newAppURL(fx), map[string]string{"name": "cli-chosen", "region": "uk"})},
		{"cli, nearest region", "cli-near", "timezone", api(newAppURL(fx), map[string]string{"name": "cli-near", "timezone": "Europe/London"})},
		{"temporary, chosen region", "tmp-chosen", "chosen", api(newTemporaryURL(fx), map[string]string{"name": "tmp-chosen", "region": "uk"})},
		{"temporary, nearest region", "tmp-near", "timezone", api(newTemporaryURL(fx), map[string]string{"name": "tmp-near", "timezone": "Europe/London"})},
		{"browser, chosen region", "web-chosen", "chosen", browser(url.Values{"name": {"web-chosen"}, "region": {"uk"}})},
		{"browser, nearest region", "web-near", "timezone", browser(url.Values{"name": {"web-near"}, "region": {"@auto"}, "tz": {"Europe/London"}})},
	}
	for _, p := range paths {
		t.Run(p.name, func(t *testing.T) {
			historyPending(t, fx.srv)
			if ok, msg := p.create(); ok || msg != msgAppRegionsPending {
				t.Errorf("create while the check was pending: created %v, said %q; want it refused with msgAppRegionsPending", ok, msg)
			}
			assertNoApp(t, fx, p.app)
			historyActive(fx.srv)
			if t.Failed() {
				return
			}
			if ok, msg := p.create(); !ok {
				t.Fatalf("the same create failed once the check had passed: %s", msg)
			}
			if r, src, _ := fx.st.AppRegion(OpsAccountID, p.app); r != "uk" || src != p.source {
				t.Fatalf("stored %q %q once the check had passed, want uk %s", r, src, p.source)
			}
		})
	}
}

// TestHACreateWhileRegionsPending: a high availability create meets the
// same refusal at both doors, for another region and for the home.
func TestHACreateWhileRegionsPending(t *testing.T) {
	for _, region := range []string{"us", "ie"} {
		w := haRegionFixture(t, haRegionOpts{Accounts: []string{"bab"}, Region: region})
		c, csrf := signInAs(t, w.consoleFixture, "paul@keymail.dev", "code-ha-pending")
		historyPending(t, w.srv)
		if status, res := postJSON(t, newAppURL(w.consoleFixture), map[string]any{"name": "hacli", "region": region, "ha": true}, w.token); status != http.StatusServiceUnavailable || errOf(res) != msgAppRegionsPending {
			t.Errorf("%s: cli = %d %v, want 503 msgAppRegionsPending", region, status, res)
		}
		if _, loc, _ := postForm(t, c, w.u("/apps/new"), url.Values{"csrf": {csrf}, "name": {"haweb"}, "region": {region}, "ha": {"1"}}); loc != w.path("/apps/new") {
			t.Errorf("%s: browser went to %q, want back to the form", region, loc)
		}
		if _, _, body := get(t, c, w.u("/apps/new")); !has(body, sentenceCase(msgAppRegionsPending)) {
			t.Errorf("%s: the form does not say why", region)
		}
		assertNoApp(t, w.consoleFixture, "hacli")
		assertNoApp(t, w.consoleFixture, "haweb")
		// A name already taken still says so.
		if status, res := postJSON(t, newAppURL(w.consoleFixture), map[string]any{"name": "control", "region": region, "ha": true}, w.token); status != http.StatusConflict {
			t.Errorf("%s: a taken name = %d %v, want 409", region, status, res)
		}
		historyActive(w.srv)
		if status, res := postJSON(t, newAppURL(w.consoleFixture), map[string]any{"name": "hacli", "region": region, "ha": true}, w.token); status != http.StatusOK || res["region"] != region {
			t.Errorf("%s: once the check had passed = %d %v", region, status, res)
		}
	}
}

// TestDemoClaimWhileRegionsPending: claiming a demo site makes an app too.
func TestDemoClaimWhileRegionsPending(t *testing.T) {
	s, _, code := claimTestServer(t)
	f, _ := claimProved(t, s, code, "shop@example.com")
	a := claimAccount(t, s, 501, f.Person, RoleOwner)
	claimActivationFixture(t, s)
	s.demoClaimTestEnabled = true
	s.cfg.AppRegions, s.cfg.HomeRegion = true, "ie"
	historyActive(s)
	historyPending(t, s)
	if _, err := s.reserveDemoClaim(t.Context(), f, a, regionReq{}); !errors.Is(err, errAppRegionsPending) {
		t.Fatalf("claim while the check was pending: %v, want errAppRegionsPending", err)
	}
	if apps, err := s.store.AppsIn(a.ID); err != nil || len(apps) != 0 {
		t.Fatalf("the refused claim made %v, %v", apps, err)
	}
	historyActive(s)
	if _, err := s.reserveDemoClaim(t.Context(), f, a, regionReq{}); err != nil {
		t.Fatalf("the same claim once the check had passed: %v", err)
	}
}

// TestSetRegionWhileRegionsPending: until the check passes the set door
// cannot tell a region the history covers from one it will refuse.
func TestSetRegionWhileRegionsPending(t *testing.T) {
	fx := newAppRegionFx(t)
	fx.srv.cfg.AppRegions = true
	historyActive(fx.srv)
	owner := cliToken(t, fx.consoleFixture, arOwner, "code-ar-pending")
	c, csrf := signInAs(t, fx.consoleFixture, arOwner, "code-ar-pending-web")
	historyPending(t, fx.srv)
	if st, out := fx.put(t, owner, "shop", "uk"); st != http.StatusServiceUnavailable || !strings.Contains(out, "restarted") {
		t.Errorf("set while pending = %d %s, want 503 msgAppRegionsPending", st, out)
	}
	postForm(t, c, fx.ts.URL+"/a/"+arSqid+"/apps/shop/region", url.Values{"csrf": {csrf}, "region": {"uk"}})
	if _, _, body := get(t, c, fx.ts.URL+"/a/"+arSqid+"/apps/shop/settings"); !has(body, sentenceCase(msgAppRegionsPending)) {
		t.Error("the settings page does not say why")
	}
	if r, _ := fx.stored(t, "shop"); r != "" {
		t.Fatalf("stored %q while pending", r)
	}
	historyActive(fx.srv)
	if st, out := fx.put(t, owner, "shop", "uk"); st != http.StatusOK {
		t.Fatalf("set once the check had passed = %d %s", st, out)
	}
}

// TestChosenRegionSurvivesTheCheckPassingMidCreate: the door could not
// judge the choice, and the check passes before the region is resolved. The
// choice is not dropped for a guess or the home: the create is refused.
func TestChosenRegionSurvivesTheCheckPassingMidCreate(t *testing.T) {
	fx, token := regionFixture(t)
	historyPending(t, fx.srv)
	fx.srv.beforeClaimRegion = func() { historyActive(fx.srv) }
	if status, res := postJSON(t, newAppURL(fx), map[string]string{"name": "midway", "region": "uk"}, token); status != http.StatusServiceUnavailable || errOf(res) != msgAppRegionsPending {
		t.Fatalf("create = %d %v, want 503 msgAppRegionsPending", status, res)
	}
	assertNoApp(t, fx, "midway")
}

// TestWhatRegionsPendingLeavesAlone: a name already taken still says so, an
// adoption that chose no region is the home either way, and a console whose
// history is not active, or that has no app regions, never waits.
func TestWhatRegionsPendingLeavesAlone(t *testing.T) {
	fx, token := regionFixture(t)
	if status, _ := postJSON(t, newAppURL(fx), map[string]string{"name": "taken"}, token); status != http.StatusOK {
		t.Fatalf("create = %d", status)
	}
	seedBucketApp(t, fx, "bab", "adopted")
	historyPending(t, fx.srv)
	if status, res := postJSON(t, newAppURL(fx), map[string]string{"name": "taken", "region": "uk"}, token); status != http.StatusConflict {
		t.Errorf("a taken name = %d %v, want 409", status, res)
	}
	acct := &Account{ID: OpsAccountID, Sqid: "bab"}
	if out, _, _ := fx.srv.claimApp(context.Background(), acct, "adopted", "paul@keymail.dev", "", true, regionReq{tz: "Europe/London"}); out != claimOK {
		t.Errorf("adoption = %v, want claimOK", out)
	}
	pendingNow := func() bool { _, pending := fx.srv.appRegionsNow(context.Background()); return pending }
	for _, mode := range []string{provision.HostsModeIncomplete, provision.HostsModeInvalidated} {
		fx.srv.hosts.mu.Lock()
		fx.srv.hosts.state.Mode = mode
		fx.srv.hosts.mu.Unlock()
		if pendingNow() {
			t.Errorf("pending with the history %s", mode)
		}
	}
	historyActive(fx.srv)
	historyPending(t, fx.srv)
	if !pendingNow() {
		t.Error("not pending: the next check proves nothing")
	}
	fx.srv.cfg.AppRegions = false
	if pendingNow() {
		t.Error("pending with app regions off")
	}
}

// TestChosenRegionSurvivesAForgottenMode: a fleet's failed first add-box
// makes the console forget the history's mode until the next read
// (addFleetBoxRecorded). A choice made then is honoured by reading it
// again, and one the door judged is never dropped for the home if the
// history stops being active before the region is resolved.
func TestChosenRegionSurvivesAForgottenMode(t *testing.T) {
	fx, token := regionFixture(t)
	st, _ := fx.srv.hostsCached()
	if _, err := provision.WriteHostsState(context.Background(), fx.srv.cfg.Releases, st, ""); err != nil {
		t.Fatal(err)
	}
	set := func(to provision.HostsState) {
		fx.srv.hosts.mu.Lock()
		fx.srv.hosts.state, fx.srv.hosts.etag = to, ""
		fx.srv.hosts.mu.Unlock()
	}
	forget := func() { set(provision.HostsState{}) }
	create := func(app string) (int, map[string]any) {
		return postJSON(t, newAppURL(fx), map[string]string{"name": app, "region": "uk"}, token)
	}
	forget()
	fx.srv.beforeClaimRegion = forget
	if status, res := create("forgotten"); status != http.StatusOK || res["region"] != "uk" {
		t.Fatalf("create with the mode forgotten twice = %d %v, want uk", status, res)
	}
	fx.srv.beforeClaimRegion = func() { set(provision.HostsState{Mode: provision.HostsModeInvalidated}) }
	if status, res := create("dropped"); status != http.StatusServiceUnavailable || errOf(res) != msgAppRegionsPending {
		t.Fatalf("create as the history is invalidated = %d %v, want 503 msgAppRegionsPending", status, res)
	}
	assertNoApp(t, fx, "dropped")
}

// TestRegionsPendingWithTheModeUnreadable: not knowing whether app regions
// are in effect is pending, not off.
func TestRegionsPendingWithTheModeUnreadable(t *testing.T) {
	fx, token := regionFixture(t)
	held := newHoldStore(fx.srv.cfg.Releases, func(op, key string) bool { return op == "get" && key == provision.HostsModeKey })
	fx.srv.cfg.Releases = held
	fx.srv.hosts.reset()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, pending := fx.srv.appRegionsNow(ctx); !pending {
		t.Fatal("not pending with the mode unreadable")
	}
	close(held.release) // the bucket answers: no history, so the switch is off
	if status, res := postJSON(t, newAppURL(fx), map[string]string{"name": "later"}, token); status != http.StatusOK {
		t.Fatalf("create once the mode read = %d %v", status, res)
	}
}

// TestEveryAppRowWriterIsKnown: each function that can store an app's
// region, and why it cannot store a wrong one while app regions are
// pending. A new one belongs here, with its reason, and in the tests above.
func TestEveryAppRowWriterIsKnown(t *testing.T) {
	want := map[string]string{
		"Server.claimAppWith":              "resolveNewAppRegion: the cli, temporary, browser and HA creates",
		"Server.setAppRegion":              "appRegionsNow",
		"Store.CreateApp":                  "names no region: the home",
		"Store.CreateAppIn":                "names no region: the home",
		"Store.CreateAppInRegion":          "its caller's region",
		"Store.CreateTemporaryAppIn":       "names no region: the home",
		"Store.CreateTemporaryAppInRegion": "its caller's region",
		"Store.CreateHAAppInRegion":        "its caller's region",
		"Store.CreateLinkedApp":            "names no region: the home",
		"Server.handleLinkPublish":         "CreateLinkedApp",
		"Store.reserveDemoClaimRows":       "its op's target: resolveNewAppRegion in reserveDemoClaimWithKept",
		"Store.ReserveDemo":                "names no region: the home",
		"Store.BackfillOpsMemberships":     "names no region: the home",
	}
	writers := map[string]bool{"insertAppRow": true, "CreateApp": true, "CreateAppIn": true, "CreateAppInRegion": true, "CreateTemporaryAppIn": true,
		"CreateTemporaryAppInRegion": true, "CreateHAAppInRegion": true, "CreateLinkedApp": true, "SetAppRegion": true}
	got := map[string]bool{}
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			unit := fn.Name.Name
			if fn.Recv != nil {
				recv := fn.Recv.List[0].Type
				if star, ok := recv.(*ast.StarExpr); ok {
					recv = star.X
				}
				unit = recv.(*ast.Ident).Name + "." + unit
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				switch f := call.Fun.(type) {
				case *ast.Ident:
					got[unit] = got[unit] || writers[f.Name]
				case *ast.SelectorExpr:
					got[unit] = got[unit] || writers[f.Sel.Name]
				}
				return true
			})
		}
	}
	maps.DeleteFunc(got, func(_ string, writes bool) bool { return !writes })
	if g, w := slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)); !slices.Equal(g, w) {
		t.Fatalf("functions that store an app's region:\n%s\nwant:\n%s", strings.Join(g, "\n"), strings.Join(w, "\n"))
	}
}
