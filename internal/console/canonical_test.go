package console

// Account subdomains, Task 6 (spec §4.8): wherever an account has a
// subdomain, every console page and API answer that shows an app URL gives
// <prefix>.<name>.<apps-domain>; the sqid URL stays the permanent address
// and the identity (detail paths, logs, form actions). Neutral names: bab is
// the fixture account, harbour its name, oncarlos.com the apps domain.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func TestCanonicalHost(t *testing.T) {
	v := namespaceView{byName: map[string]string{"harbour": "bdq"}, byAccount: map[string]string{"bdq": "harbour"}}
	for _, c := range []struct{ in, want string }{
		{"shop.bdq." + nsApps, "shop.harbour." + nsApps},
		{"c1.shop.bdq." + nsApps, "c1.shop.harbour." + nsApps},
		{"shop.example.com", "shop.example.com"},             // a custom domain
		{"shop.bcd." + nsApps, "shop.bcd." + nsApps},         // an account with no name
		{"bdq." + nsApps, "bdq." + nsApps},                   // the label itself
		{"shop.harbour." + nsApps, "shop.harbour." + nsApps}, // already the name
		{"shop.bdq.example.com", "shop.bdq.example.com"},     // another domain
		{nsApps, nsApps},
		{"", ""},
	} {
		if got := canonicalHostIn(v, nsApps, c.in); got != c.want {
			t.Errorf("canonicalHostIn(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := canonicalHostIn(v, "", "shop.bdq."+nsApps); got != "shop.bdq."+nsApps {
		t.Errorf("with no apps domain = %q, want the host unchanged", got)
	}
	if got := canonicalHostIn(namespaceView{}, nsApps, "shop.bdq."+nsApps); got != "shop.bdq."+nsApps {
		t.Errorf("with no names = %q, want the host unchanged", got)
	}
}

// canonFixture is the base console on the apps domain with app shop in bab,
// a route at shop.bab.<apps>, an instance at c1.shop.bab.<apps>, and bab
// holding harbour; paul (an owner of bab, the ops account) is signed in.
// The app-host client answers the instance-report contract in process
// (instancesOnlyTransport), so no page dials the apps domain for real.
func canonFixture(t *testing.T) (*consoleFixture, *http.Client) {
	t.Helper()
	fx := newConsoleFixture(t)
	fx.srv.instances = fx.srv.newInstanceFetcher(&http.Client{Transport: instancesOnlyTransport{}}, "http")
	fx.srv.cfg.AppsDomain = nsApps
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"shop.bab." + nsApps, "c1.shop.bab." + nsApps} {
		fx.addRoute(t, registry.Route{Host: h, App: "shop", Account: "bab", Kind: "instance", Status: "ready", Channel: "stable", Provisioned: true})
	}
	nsHold(t, fx, "harbour", fx.sqid)
	return fx, signInPaul(t, fx)
}

func canonHas(t *testing.T, what, body string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(body, w) {
			t.Errorf("%s does not contain %q", what, w)
		}
	}
}

func canonLacks(t *testing.T, what, body string, nots ...string) {
	t.Helper()
	for _, n := range nots {
		if strings.Contains(body, n) {
			t.Errorf("%s contains %q", what, n)
		}
	}
}

// TestAppsPageLinksToName: the app list links to the name URL; the app's
// own page leads with it and shows the sqid URL as the permanent address.
func TestAppsPageLinksToName(t *testing.T) {
	fx, c := canonFixture(t)
	_, _, body := get(t, c, fx.u("/"))
	canonHas(t, "the app list", body, `href="https://shop.harbour.`+nsApps+`"`)
	canonLacks(t, "the app list", body, `href="https://shop.bab.`+nsApps+`"`)
	_, _, body = get(t, c, fx.u("/apps/shop"))
	canonHas(t, "the app page", body, `href="https://shop.harbour.`+nsApps+`"`,
		appSqidURLLabelCopy, `href="https://shop.bab.`+nsApps+`"`)
}

// TestInstanceListLinksToName: the Running tab's open link is the name URL;
// the row's detail link keeps the sqid host. The instance page leads with
// the name host, shows the sqid host as the permanent address, and its logs
// link keeps the sqid host.
func TestInstanceListLinksToName(t *testing.T) {
	fx, c := canonFixture(t)
	_, _, body := get(t, c, fx.u("/apps/shop/instances"))
	canonHas(t, "the instance list", body, `href="https://c1.shop.harbour.`+nsApps+`"`,
		"/apps/shop/instances/c1.shop.bab."+nsApps)
	canonLacks(t, "the instance list", body, `href="https://c1.shop.bab.`+nsApps+`"`)
	// A hand-added route: no box derives a name for it, so it is shown as
	// it is.
	fx.addRoute(t, registry.Route{Host: "hand.shop.bab." + nsApps, App: "shop", Account: "bab", Kind: "instance", Status: "ready", Channel: "stable"})
	_, _, body = get(t, c, fx.u("/apps/shop/instances"))
	canonHas(t, "the instance list with a hand route", body, `href="https://hand.shop.bab.`+nsApps+`"`)
	canonLacks(t, "the instance list with a hand route", body, "hand.shop.harbour")
	// The box's derived name alias row and a custom alias: the page's
	// heading is the name host, so the derived row is not listed again
	// under Web addresses; the custom one is.
	reg := openTestReg(t, fx)
	for _, a := range []string{"c1.shop.harbour." + nsApps, "www.shop.example.com"} {
		if err := reg.UpsertAlias(registry.RouteAlias{Alias: a, Host: "c1.shop.bab." + nsApps, Account: "bab", App: "shop"}); err != nil {
			t.Fatal(err)
		}
	}
	reg.Close()
	_, _, body = get(t, c, fx.u("/apps/shop/instances/c1.shop.bab."+nsApps))
	canonHas(t, "the instance page", body, `href="https://c1.shop.harbour.`+nsApps+`"`,
		appSqidURLLabelCopy, `href="https://c1.shop.bab.`+nsApps+`"`, "logs?host=c1.shop.bab."+nsApps,
		`<div><a href="https://www.shop.example.com">`)
	canonLacks(t, "the instance page", body, `<div><a href="https://c1.shop.harbour.`+nsApps+`">`)
}

// TestCanaryLinksUseName: the canary create flash and the Canaries table
// both name the name URL for a route a box derives a name for; a
// hand-added route following the canary is named as it is.
func TestCanaryLinksUseName(t *testing.T) {
	for _, c := range []struct {
		name        string
		provisioned bool
		want        string
	}{
		{"provisioned", true, "rc.shop.harbour." + nsApps},
		{"hand-added", false, "rc.shop.bab." + nsApps},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx, b := canonFixture(t)
			shipVersion(t, fx, "shop", "v1")
			csrf := sessionToken(t, fx, b)
			fx.addRoute(t, registry.Route{Host: "rc.shop.bab." + nsApps, Kind: "instance", Status: "ready", App: "shop", Account: "bab",
				Channel: "canary/rc", Canary: true, Provisioned: c.provisioned})
			postForm(t, b, fx.u("/apps/shop/canary"), url.Values{"csrf": {csrf}, "name": {"rc"}, "version": {"v1"}})
			_, _, body := get(t, b, fx.u("/apps/shop"))
			canonHas(t, "the canary flash", body, "live at https://"+c.want+" ")
			_, _, body = get(t, b, fx.u("/apps/shop/releases"))
			canonHas(t, "the canaries table", body, `<a href="https://`+c.want+`">`+c.want+`</a>`)
		})
	}
}

// TestCanaryFlashFromRecords: a host following the canary with no row on
// the console box comes from the app's instance record. A replica record
// gets no derived name on any box, so the flash keeps its sqid host; an
// ordinary record is provisioned and the flash names its name host.
func TestCanaryFlashFromRecords(t *testing.T) {
	for _, c := range []struct {
		name, role, want string
	}{
		{"replica record", "replica", "rc.shop.bab." + nsApps},
		{"record", "", "rc.shop.harbour." + nsApps},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx, b := canonFixture(t)
			shipVersion(t, fx, "shop", "v1")
			csrf := sessionToken(t, fx, b)
			if err := provision.CreateRecord(context.Background(), fx.rel, provision.Record{Schema: 1, Host: "rc.shop.bab." + nsApps,
				Slug: "rc", App: "shop", Account: "bab", Channel: "canary/rc", Role: c.role, Region: "ie",
				CreatedAt: time.Now().UTC()}); err != nil {
				t.Fatal(err)
			}
			postForm(t, b, fx.u("/apps/shop/canary"), url.Values{"csrf": {csrf}, "name": {"rc"}, "version": {"v1"}})
			_, _, body := get(t, b, fx.u("/apps/shop"))
			canonHas(t, "the canary flash", body, "live at https://"+c.want+" ")
		})
	}
}

// TestReplicaRoutesKeepTheirHost: no box derives a name for a replica
// route (an edge-checkout shard), so neither the Running tab nor the routes
// read names one.
func TestReplicaRoutesKeepTheirHost(t *testing.T) {
	fx, c := canonFixture(t)
	host := "r1.shop.bab." + nsApps
	fx.addRoute(t, registry.Route{Host: host, App: "shop", Account: "bab", Kind: "instance", Status: "ready", Channel: "stable",
		Provisioned: true, Replica: true})
	_, _, body := get(t, c, fx.u("/apps/shop/instances"))
	canonHas(t, "the instance list", body, `href="https://`+host+`"`)
	canonLacks(t, "the instance list", body, "r1.shop.harbour")
	op := cliToken(t, fx, "paul@keymail.dev", "code-canon-replica-cli")
	code, _, out := rawReq(t, http.MethodGet, fx.ts.URL+"/api/cli/apps/bab/shop/routes", op, "")
	var routes struct {
		Routes []struct {
			Host       string `json:"host"`
			PublicHost string `json:"public_host"`
		} `json:"routes"`
	}
	if err := json.Unmarshal([]byte(out), &routes); code != http.StatusOK || err != nil {
		t.Fatalf("routes = %d %s", code, out)
	}
	for _, rt := range routes.Routes {
		want := ""
		if rt.Host != host {
			want = strings.Replace(rt.Host, ".bab.", ".harbour.", 1)
		}
		if rt.PublicHost != want {
			t.Errorf("routes: %s public_host %q, want %q", rt.Host, rt.PublicHost, want)
		}
	}
}

// nsCountStore counts the claim listings. It embeds release.Store only, so
// the claim cache takes its plain List path, one List per listing.
type nsCountStore struct {
	release.Store
	mu    sync.Mutex
	lists int
}

func (s *nsCountStore) List(ctx context.Context, prefix string) ([]string, error) {
	if prefix == "domains/" {
		s.mu.Lock()
		s.lists++
		s.mu.Unlock()
	}
	return s.Store.List(ctx, prefix)
}

func (s *nsCountStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lists
}

// TestCanonicalPageLoadsNamespacesOnce: a page that shows many app URLs
// lists the claims once, not once per URL. The display memo is dropped
// before each page, so each starts cold (TestCanonicalDisplayMemo covers
// the memo).
func TestCanonicalPageLoadsNamespacesOnce(t *testing.T) {
	fx, c := canonFixture(t)
	for _, h := range []string{"c2.shop.bab." + nsApps, "c3.shop.bab." + nsApps} {
		fx.addRoute(t, registry.Route{Host: h, App: "shop", Account: "bab", Kind: "instance", Status: "ready", Channel: "stable", Provisioned: true})
	}
	counter := &nsCountStore{Store: fx.rel}
	fx.srv.cfg.Releases = counter
	for p, want := range map[string]string{"/": "shop.harbour." + nsApps, "/apps/shop/instances": "c3.shop.harbour." + nsApps} {
		fx.srv.resetDisplayNamespaces()
		before := counter.count()
		_, _, body := get(t, c, fx.u(p))
		canonHas(t, p, body, want)
		if got := counter.count() - before; got != 1 {
			t.Errorf("GET %s listed the claims %d times, want 1", p, got)
		}
	}
}

// TestRemovedNameFlipsDisplayBack (Review Focus 5): once the name is
// removed through the door, the next read of every page and answer shows
// the sqid host again.
func TestRemovedNameFlipsDisplayBack(t *testing.T) {
	fx, c := canonFixture(t)
	op := cliToken(t, fx, "paul@keymail.dev", "code-canon-flip-cli")
	_, _, body := get(t, c, fx.u("/apps/shop/instances"))
	canonHas(t, "the instance list before", body, `href="https://c1.shop.harbour.`+nsApps+`"`)
	if code, _, out := sdReq(t, fx, http.MethodDelete, fx.sqid, op, ""); code != http.StatusOK {
		t.Fatalf("remove = %d %s", code, out)
	}
	_, _, body = get(t, c, fx.u("/apps/shop/instances"))
	canonHas(t, "the instance list after", body, `href="https://c1.shop.bab.`+nsApps+`"`)
	canonLacks(t, "the instance list after", body, "harbour")
	_, _, body = get(t, c, fx.u("/"))
	canonHas(t, "the app list after", body, `href="https://shop.bab.`+nsApps+`"`)
	_, _, body = get(t, c, fx.u("/apps/shop"))
	canonLacks(t, "the app page after", body, appSqidURLLabelCopy)
}

// TestInstanceAnswersCarryPublicHost: the create, list and get answers and
// the routes read carry public_host, the name host, beside host, which
// stays the sqid host.
func TestInstanceAnswersCarryPublicHost(t *testing.T) {
	fx, member, _ := nsShopFixture(t, "code-canon-api")
	enableInstances(t, fx, "shop", nsShopManifest("shop.bab."+nsApps))
	nsHold(t, fx, "harbour", fx.sqid)
	host, public := "c1.shop.bab."+nsApps, "c1.shop.harbour."+nsApps
	type rec struct {
		Host       string `json:"host"`
		PublicHost string `json:"public_host"`
	}
	check := func(what string, r rec) {
		t.Helper()
		if r.Host != host || r.PublicHost != public {
			t.Errorf("%s = host %q public_host %q, want %q %q", what, r.Host, r.PublicHost, host, public)
		}
	}
	code, _, out := rawReq(t, http.MethodPost, instancesURL(fx, "bab", "shop"), member, `{"host":"`+host+`","region":"ie"}`)
	var created rec
	if err := json.Unmarshal([]byte(out), &created); code != http.StatusCreated || err != nil {
		t.Fatalf("create = %d %s", code, out)
	}
	check("the create answer", created)
	code, _, out = rawReq(t, http.MethodGet, instancesURL(fx, "bab", "shop"), member, "")
	var list struct {
		Instances []rec `json:"instances"`
	}
	if err := json.Unmarshal([]byte(out), &list); code != http.StatusOK || err != nil || len(list.Instances) != 1 {
		t.Fatalf("list = %d %s", code, out)
	}
	check("the list answer", list.Instances[0])
	code, _, out = rawReq(t, http.MethodGet, instancesURL(fx, "bab", "shop")+"/"+host, member, "")
	var one rec
	if err := json.Unmarshal([]byte(out), &one); code != http.StatusOK || err != nil {
		t.Fatalf("get = %d %s", code, out)
	}
	check("the get answer", one)

	fx.addRoute(t, registry.Route{Host: host, App: "shop", Account: "bab", Kind: "instance", Status: "ready", Channel: "stable", Provisioned: true})
	code, _, out = rawReq(t, http.MethodGet, fx.ts.URL+"/api/cli/apps/bab/shop/routes", member, "")
	var routes struct {
		Routes []rec `json:"routes"`
	}
	if err := json.Unmarshal([]byte(out), &routes); code != http.StatusOK || err != nil || len(routes.Routes) != 1 {
		t.Fatalf("routes = %d %s", code, out)
	}
	check("the routes answer", routes.Routes[0])
}

// TestHomeLinkOmitsURLWhenServingStatusFails: the home console shows the
// URL the serving console gives. When it cannot ask, it shows no URL rather
// than one it derives itself, which could be the wrong one (the serving
// deployment's names are not the home's to know), and says why.
func TestHomeLinkOmitsURLWhenServingStatusFails(t *testing.T) {
	home := newHomeFixture(t)
	home.srv.cfg.AppsDomain = "apps.test"
	op := cliToken(t, home, "paul@keymail.dev", "code-home-omit")
	f := newFakeServing(t)
	linkHomeTo(t, home, f)
	if err := homeRegistry(t, home).PutHomeLinkApp(registry.HomeLinkApp{Name: "demo", HomeAccount: home.sqid, HomeApp: "shop",
		HomeHost: "shop." + home.sqid + ".apps.test"}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.pubs["demo"] = true
	f.mu.Unlock()
	if st := homeStatus(t, home, op); len(st.Apps) != 1 || st.Apps[0].URL != "https://demo.bab.apps.example.com" {
		t.Fatalf("status apps with the serving console up = %+v", st.Apps)
	}
	f.mu.Lock()
	f.handle = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && r.URL.Path == "/api/link" {
			jsonError(w, http.StatusServiceUnavailable, "down")
			return true
		}
		return false
	}
	f.mu.Unlock()
	st := homeStatus(t, home, op)
	if st.ServingError == "" || len(st.Apps) != 1 || st.Apps[0].URL != "" {
		t.Errorf("status with the serving console down = error %q apps %+v, want an error and no URL", st.ServingError, st.Apps)
	}
}

// TestSigninAppKeepsItsRecordHost (sign-in gate spec §3; branch review P2
// #2): the edge answers a sign-in app's namespace alias with 401 and no
// sign-in link, so the console advertises the record host
// <app>.<sqid>.<apps-domain> for it everywhere it would show the name host:
// the app list and page, the instance list, the routes and instance
// answers, and the canary flash.
func TestSigninAppKeepsItsRecordHost(t *testing.T) {
	fx, c := canonFixture(t)
	host := "shop.bab." + nsApps
	fx.addRoute(t, registry.Route{Host: host, App: "shop", Account: "bab", Kind: "instance", Status: "ready", Channel: "stable",
		Provisioned: true, Gate: "$2a$10$x", SignIn: "https://console.test 0123456789abcdef0123456789abcdef"})
	for _, p := range []string{"/", "/apps/shop", "/apps/shop/instances"} {
		_, _, body := get(t, c, fx.u(p))
		canonHas(t, p, body, `href="https://`+host+`"`)
		canonLacks(t, p, body, `href="https://shop.harbour.`+nsApps+`"`)
	}
	op := cliToken(t, fx, "paul@keymail.dev", "code-canon-signin-cli")
	code, _, out := rawReq(t, http.MethodGet, fx.ts.URL+"/api/cli/apps/bab/shop/routes", op, "")
	var routes struct {
		Routes []struct {
			Host       string `json:"host"`
			PublicHost string `json:"public_host"`
		} `json:"routes"`
	}
	if err := json.Unmarshal([]byte(out), &routes); code != http.StatusOK || err != nil {
		t.Fatalf("routes = %d %s", code, out)
	}
	for _, rt := range routes.Routes {
		if rt.Host == host && rt.PublicHost != "" {
			t.Errorf("routes: the sign-in host's public_host = %q, want none", rt.PublicHost)
		}
	}
	canon := fx.srv.canon(context.Background())
	rec := provision.Record{Host: host, App: "shop", Account: "bab", Gate: "$2a$10$x",
		SignIn: &provision.SignInGate{Console: "https://console.test", Gen: 1, GID: "0123456789abcdef0123456789abcdef"}}
	if got := recordPublicHost(canon, rec); got != "" {
		t.Errorf("a sign-in record's public_host = %q, want none", got)
	}
	rec.SignIn, rec.Gate = nil, ""
	if got := recordPublicHost(canon, rec); got != "shop.harbour."+nsApps {
		t.Errorf("the same record without the gate: public_host = %q, want the name host", got)
	}
	if got := fx.srv.channelFlashHost(context.Background(), canon, "bab", "shop", host); got != host {
		t.Errorf("the canary flash for the sign-in host = %q, want %q", got, host)
	}
}
