package console

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/telemetry"
)

func TestJourneyCreate(t *testing.T) {
	fx, _ := regionFixture(t)
	fx.srv.LoadRegionNames(t.Context())
	fx.srv.cfg.AppsDomain = "example.com"
	c, csrf := signInAs(t, fx, "paul@keymail.dev", "journey-create")
	_, _, body := get(t, c, fx.u("/apps/new"))
	pageHas(t, "create", body, journeyCopy["start"], ".bab.example.com", `data-busy`, journeyCopy["next"], `pattern="[A-Za-z][A-Za-z0-9\-]{0,31}"`)
	pageLacks(t, "form", newAppForm(t, body), "<details", "formaction=")
	fx.addRoute(t, registry.Route{App: "kass", Account: fx.sqid, Host: "held.bab.example.com", Kind: "instance"})
	freshApp(t, fx, "retired")
	if err := fx.st.TrashAppRow(OpsAccountID, "retired", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, reason string }{
		{"", journeyCopy["empty"]}, {`bad"><b>`, journeyCopy["invalid"]}, {strings.Repeat("a", 33), journeyCopy["invalid"]},
		{"new", journeyCopy["reserved"]}, {"tmp-shop", journeyCopy["temporary"]}, {"kass", "is taken in this account"},
		{"retired", "in the Trash"}, {"held", "held.bab.example.com"},
	} {
		st, loc, body := postForm(t, c, fx.u("/apps/new"), url.Values{"csrf": {csrf}, "name": {tc.name}, "count": {"edge", "off"}, "region": {"uk"}})
		if st != 422 || loc != "" || !has(body, tc.reason) {
			t.Fatalf("claim %q: %d %q, want inline %q", tc.name, st, loc, tc.reason)
		}
		form := newAppForm(t, body)
		pageHas(t, "retained", form, `name="name" value="`+esc(tc.name)+`"`, `value="uk" selected`, `role="switch" checked`, `aria-invalid="true"`)
		pageLacks(t, "escaped", form, `bad"><b>`)
	}
	st, _, body := postForm(t, c, fx.u("/apps/new"), url.Values{"csrf": {csrf}, "name": {"shop"}, "count": {"invalid"}})
	if st != 422 || !has(body, journeyCopy["countError"]) {
		t.Fatalf("invalid analytics = %d", st)
	}
	assertNoApp(t, fx, "shop")
	st, loc, _ := postForm(t, c, fx.u("/apps/new"), url.Values{"csrf": {csrf}, "name": {" Shop "}, "region": {"uk"}, "count": {"edge", "off"}})
	if st != 303 || loc != fx.path("/apps/shop") {
		t.Fatalf("create = %d -> %s", st, loc)
	}
	_, _, body = get(t, c, fx.ts.URL+loc+"?app=wrong&account=wrong&console=wrong")
	cmd := "carlos deploy --console " + fx.srv.cfg.Origin + " --account-id bab --app shop"
	pageHas(t, "first release", body, esc(say("new", "app", "shop")), journeyCopy["agent"], journeyCopy["manual"], cmd+" --version 1 --kind static ./public", cmd+" --version 1 --kind binary ./app-linux-arm64", "carlos auth login --console "+fx.ts.URL+" --no-wait", "--wait", journeyCopy["skills"], stateCopy["new.line"])
	pageLacks(t, "first release", body, "--host ", "--console wrong", `href="https://shop.bab.example.com"`, "it&#39;s yours", `class="slots"`)
	_, _, body = get(t, c, fx.u("/apps/shop/releases"))
	pageHas(t, "releases", body, "/apps/shop?guide=1#deploy")
	pageLacks(t, "releases", body, "carlos ship --app shop")
	_, _, body = get(t, c, fx.u("/?q=missing"))
	pageHas(t, "repeat", body, "/apps/new?repeat=1")
	_, _, body = get(t, c, fx.u("/apps/new?repeat=1"))
	pageLacks(t, "repeat", body, journeyCopy["next"])
	st, loc, _ = postForm(t, c, fx.u("/apps/new"), url.Values{"csrf": {csrf}, "name": {"second"}, "repeat": {"1"}})
	if st != 303 || loc != fx.path("/apps/second?manual=1") {
		t.Fatalf("repeat = %d %s", st, loc)
	}
	_, _, body = get(t, c, fx.ts.URL+loc)
	pageHas(t, "repeat", body, `id="manual" type="radio" name="route" checked`)
}

func TestJourneyReleaseObservations(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.AppsDomain = "example.com"
	freshApp(t, fx, "shop")
	c := signInPaul(t, fx)
	overview := func(query string) string {
		st, _, body := get(t, c, fx.u("/apps/shop"+query))
		if st != 200 {
			t.Fatalf("overview = %d", st)
		}
		return body
	}
	shipStaticRelease(t, fx, "shop", "1")
	body := overview("")
	pageHas(t, "awaiting promote", body, "/apps/shop/releases", journeyCopy["review"], journeyCopy["how"])
	pageLacks(t, "awaiting promote", body, "--version 1", `data-stage="`)
	seedChannel(t, fx, "shop", "edge", "1")
	pageLacks(t, "no route", overview(""), `data-stage="`)
	rt := registry.Route{Account: fx.sqid, Host: "shop.bab.example.com", Kind: "static", Channel: "edge", App: "shop", Status: "issuing", DNSStatus: "pointing"}
	fx.addRoute(t, rt)
	body = overview("")
	pageHas(t, "waiting", body, `data-stage="rising"`, journeyCopy["again"], journeyCopy["how"])
	hero, _, _ := strings.Cut(body, `<nav class="tabs"`)
	pageLacks(t, "waiting", hero, `href="https://shop.bab.example.com"`)
	pageLacks(t, "waiting", body, "--version 1")
	rt.Status = "failed"
	fx.addRoute(t, rt)
	pageLacks(t, "failure", overview(""), `data-stage="`)
	rt.Status = "ready"
	fx.addRoute(t, rt)
	body = overview("")
	pageHas(t, "live", body, `data-stage="live"`, `href="https://shop.bab.example.com"`, journeyCopy["how"], "--host shop.bab.example.com", `class="slots"`)
	pageLacks(t, "live", body, "--version 1")
	fx.srv.opNow = func() time.Time { return time.Now().Add(25 * time.Hour) }
	body = overview("?guide=1")
	pageHas(t, "settled", body, `id="deploy" open`, journeyCopy["how"], `class="slots"`)
	pageLacks(t, "settled", body, `data-stage="`, "--version 1")
	fx.srv.opNow = nil
	rt.Host = "second.example.com"
	fx.addRoute(t, rt)
	body = overview("")
	pageLacks(t, "several addresses", body, `data-stage="`, "--host shop.", "--host second.")
	pageHas(t, "several addresses", body, journeyCopy["chooseHost"])
	shipStaticRelease(t, fx, "shop", "2")
	pageLacks(t, "second release", overview(""), `data-stage="`, "--version 1")
}

type journeyListFailure struct {
	release.Store
	prefix string
}

func (s journeyListFailure) List(ctx context.Context, prefix string) ([]string, error) {
	if prefix == s.prefix {
		return nil, errors.New("listing unavailable")
	}
	return s.Store.List(ctx, prefix)
}

func TestJourneyIncompleteReads(t *testing.T) {
	fx := newConsoleFixture(t)
	freshApp(t, fx, "shop")
	c := signInPaul(t, fx)
	_, _, body := get(t, c, fx.u("/apps/new"))
	pageLacks(t, "no domain", body, `id="app-suffix"`, journeyCopy["address"])
	_, _, body = get(t, c, fx.u("/apps/shop"))
	pageHas(t, "no domain", body, esc(say("new", "app", "shop")), journeyCopy["noHost"])
	pageLacks(t, "no domain", body, "--kind static", "--kind binary")
	fx.srv.cfg.Releases = journeyListFailure{fx.rel, release.ReleasesPrefix(fx.sqid, "shop")}
	for _, path := range []string{"/apps/shop", "/apps/shop/releases"} {
		_, _, body = get(t, c, fx.u(path))
		pageHas(t, path, body, "Could not list")
		pageLacks(t, path, body, `data-stage="`, journeyCopy["first"], "--kind static", journeyCopy["shipped"])
	}
	fx.srv.cfg.Releases = journeyListFailure{fx.rel, release.ChannelsPrefix(fx.sqid, "shop")}
	fx.forgetFrame("shop")
	_, _, body = get(t, c, fx.u("/apps/shop"))
	pageLacks(t, "unknown channels", body, `data-stage="`, "--version 1")
	pageHas(t, "unknown channels", body, journeyCopy["unknown"])
	fx.srv.cfg.Releases = fx.rel
	fx.forgetFrame("shop")
	fx.srv.cfg.Key = nil
	_, _, body = get(t, c, fx.u("/apps/shop"))
	pageHas(t, "unsigned", body, journeyCopy["unsigned"])
	pageLacks(t, "unsigned", body, `data-stage="`, "carlos deploy")
	fx.srv.cfg.Releases = nil
	_, _, body = get(t, c, fx.u("/apps/shop"))
	pageHas(t, "no bucket", body, journeyCopy["unavailable"])
	pageLacks(t, "no bucket", body, `data-stage="`, "carlos deploy")
}

func TestJourneyPlan(t *testing.T) {
	pf := newBillingPageFixture(t)
	id := pf.acct.Sqid
	endpoint := pf.ts.URL + "/a/" + id + "/apps/new"
	for _, name := range []string{"one", "two"} {
		capsApp(t, pf.consoleFixture, pf.acct, name)
	}
	capsInstance(t, pf.consoleFixture, pf.acct, "shop", "first.example.com")
	capsInstance(t, pf.consoleFixture, pf.acct, "shop", "second.example.com")
	post := func(c *http.Client, csrf string) string {
		st, _, body := postForm(t, c, endpoint, url.Values{"csrf": {csrf}, "name": {"shop"}})
		if st != 409 {
			t.Fatalf("limit = %d", st)
		}
		pageLacks(t, "plan", body, `name="name"`)
		return body
	}
	body := post(pf.owner, pf.csrf)
	pageHas(t, "adoption", body, journeyCopy["adoption"], "2 of 3 apps", journeyCopy["upgrade"], "/billing")
	capsApp(t, pf.consoleFixture, pf.acct, "three")
	pageHas(t, "owner", post(pf.owner, pf.csrf), journeyCopy["full"], "3 of 3 apps")
	if err := pf.st.AddMember(pf.acct.ID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	member, token := signInAs(t, pf.consoleFixture, "member@example.com", "journey-plan")
	pageHas(t, "member", post(member, token), journeyCopy["member"])
	pf.payFor(t, "business", nil, nil)
	limits, err := pf.srv.EffectiveLimits(pf.acct)
	if err != nil {
		t.Fatal(err)
	}
	for i := 3; i < limits.RunningThings; i++ {
		capsApp(t, pf.consoleFixture, pf.acct, fmt.Sprintf("shop%d", i))
	}
	pageHas(t, "packs", post(pf.owner, pf.csrf), journeyCopy["billing"])
}

func TestJourneyHostClaim(t *testing.T) {
	w := newPolicyCreateWorld(t, true)
	st, loc, _ := postForm(t, w.browser, w.u("/apps/new"), url.Values{"csrf": {w.csrf}, "name": {"newshop"}})
	if st != http.StatusSeeOther || loc != w.path("/apps/newshop") || !w.hasApp(t, "newshop") {
		t.Fatalf("host claim = %d -> %s", st, loc)
	}
	_, _, body := get(t, w.browser, w.ts.URL+loc)
	pageHas(t, "host claim", body, esc(say("new", "app", "newshop")))
}

func TestJourneyAnalyticsUnread(t *testing.T) {
	fx := newConsoleFixture(t)
	if _, err := fx.rel.Put(t.Context(), telemetry.AccountKey(fx.sqid), []byte("invalid"), ""); err != nil {
		t.Fatal(err)
	}
	_, _, body := get(t, signInPaul(t, fx), fx.u("/apps/new"))
	pageLacks(t, "unknown default", newAppForm(t, body), `name="count"`, "/settings#analytics")
}

func TestJourneyResumeAndMember(t *testing.T) {
	s := newShopFixture(t)
	_, _, body := get(t, s.c, s.u("/"))
	pageHas(t, "checklist", body, "Continue with web", `/apps/web"`)
	pageLacks(t, "checklist", body, "gs-prompt-connect", "gs-cli-connect")
	_, _, body = get(t, s.c, s.u("/?q=preview"))
	pageLacks(t, "filtered", body, "Continue with web")
	if err := s.fx.st.AddMember(4242, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	c, csrf := signInAs(t, s.fx, "member@example.com", "journey-member")
	s.fx.srv.cfg.AppsDomain = "example.com"
	st, loc, _ := postForm(t, c, s.u("/apps/new"), url.Values{"csrf": {csrf}, "name": {"shop"}})
	if st != 303 {
		t.Fatalf("member create = %d", st)
	}
	_, _, body = get(t, c, s.fx.ts.URL+loc)
	pageHas(t, "member", body, esc(say("new", "app", "shop")), "in account “shop”", "--account-id "+s.sqid+" --app shop", journeyCopy["approval"])
}

func TestJourneyRefusedReadsAndRace(t *testing.T) {
	fx := newConsoleFixture(t)
	c, csrf := signInAs(t, fx, "paul@keymail.dev", "journey-refusals")
	refused := func(name string, status int, want string) {
		t.Helper()
		st, _, body := postForm(t, c, fx.u("/apps/new"), url.Values{"csrf": {csrf}, "name": {name}})
		if st != status || !has(body, want) || !strings.Contains(body, `name="name" value="`+name+`"`) {
			t.Fatalf("claim %s = %d, want %d with %q", name, st, status, want)
		}
		pageLacks(t, "refused", body, journeyCopy["full"])
	}
	fx.srv.cfg.Releases = journeyListFailure{fx.rel, release.AppPrefix(fx.sqid, "shop")}
	refused("shop", 503, journeyCopy["store"])
	assertNoApp(t, fx, "shop")
	fx.srv.cfg.Releases = fx.rel
	fx.srv.beforeClaimInsert = func() {
		_, err := fx.st.CreateAppIn(OpsAccountID, "shop", "rival@example.com", time.Now())
		if err != nil {
			t.Error(err)
		}
	}
	refused("shop", 422, fmt.Sprintf(journeyCopy["taken"], "shop"))
	fx.srv.beforeClaimInsert = nil
	atRunningCap(t, fx, 3)
	fx.srv.cfg.Releases = journeyListFailure{fx.rel, provision.RecordsPrefix(fx.sqid, "more")}
	refused("more", 503, journeyCopy["failed"])
	assertNoApp(t, fx, "more")
}

func TestJourneyBinaryAndAliases(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.AppsDomain = nsApps
	nsHold(t, fx, "shopteam", fx.sqid)
	freshApp(t, fx, "shop")
	shipVersion(t, fx, "shop", "build")
	seedChannel(t, fx, "shop", "edge", "build")
	c := signInPaul(t, fx)
	rt := registry.Route{App: "shop", Account: fx.sqid, Host: "shop.bab." + nsApps, Kind: "instance", Provisioned: true, DNSStatus: "pointing", Status: "ready", Hibernate: true, Channel: "edge"}
	getPage := func() string {
		fx.addRoute(t, rt)
		_, _, page := get(t, c, fx.u("/apps/shop"))
		return page
	}
	pageLacks(t, "no observation", getPage(), `data-stage="`)
	rt.Version = "older"
	pageLacks(t, "wrong observation", getPage(), `data-stage="`)
	rt.Version = "build"
	pageLacks(t, "installed, not seen serving", getPage(), `data-stage="`)
	rt.ServingVersion = "build"
	alias := "shop.shopteam." + nsApps
	body := getPage()
	pageHas(t, "alias", body, `data-stage="live"`, `href="https://`+alias+`"`, appSqidURLLabelCopy, "--host "+rt.Host)
	pageLacks(t, "alias command", body, "--host "+alias)
	rt.Gate, rt.SignIn = "$2a$10$x", "https://console.test 0123456789abcdef0123456789abcdef"
	body = getPage()
	pageHas(t, "sign-in gate", body, `data-stage="live"`, `href="https://`+rt.Host+`"`)
	pageLacks(t, "sign-in gate", body, alias)
	rt.Host = "other.example.com"
	rt.Version = "older"
	pageLacks(t, "mixed", getPage(), `data-stage="`)
}
