package console

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/registry"
)

// Linked deployments, Task 6 (spec §5.3, §5.4): the Linked deployments
// section on the account's Fleet tab, the person-side unlink, and the CLI
// list.

// pageHas fails when body lacks any of wants.
func pageHas(t *testing.T, what, body string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(body, w) {
			t.Fatalf("%s lacks %q:\n%s", what, w, body)
		}
	}
}

// pageLacks fails when body holds any of unwanted.
func pageLacks(t *testing.T, what, body string, unwanted ...string) {
	t.Helper()
	for _, w := range unwanted {
		if strings.Contains(body, w) {
			t.Fatalf("%s still holds %q:\n%s", what, w, body)
		}
	}
}

func TestFleetTabShowsLinkedDeployments(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	browser := signInPaul(t, fx)

	// Empty state: the heading, the intro and how to link one.
	_, _, page := get(t, browser, fx.u("/fleet"))
	pageHas(t, "the Fleet tab with no links", page,
		esc(copyLD14), esc(copyLD15), esc(linkCopy(copyLD16, "console", fx.ts.URL)))

	before, _, _, _, _ := fx.srv.assembleAccountFleet(context.Background(), fixtureAccount(fx))

	l := mintLink(t, fx, browser, "shop-home")
	for _, app := range []string{"shop", "blog"} {
		if status, out := publish(t, fx, l.token, app); status != http.StatusCreated {
			t.Fatalf("publish %s = %d %v", app, status, out)
		}
	}
	reg := linkRegistryOf(t, fx)
	if err := reg.SetLinkSeen(l.id, 1, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	link, err := fx.st.LinkByID(l.id)
	if err != nil || link == nil {
		t.Fatal(link, err)
	}

	_, _, page = get(t, browser, fx.u("/fleet"))
	pageHas(t, "the Fleet tab with a reachable link", page,
		esc(copyLD14), "shop-home",
		esc(linkCopy(copyLD17, "date", link.CreatedAt.UTC().Format("2 Jan 2006"), "person", link.CreatedBy)),
		esc(copyLD18), esc(copyLD23), esc(copyLD25), esc(copyLD26),
		`href="https://`+linkHost(fx, "shop")+`"`, `href="https://`+linkHost(fx, "blog")+`"`,
		`action="/a/`+fx.sqid+`/links/`+l.id+`/unlink"`)
	pageLacks(t, "the Fleet tab with a link", page, esc(linkCopy(copyLD16, "console", fx.ts.URL)), esc(copyLD19))

	// Not connected, seen a while ago.
	if err := reg.SetLinkSeen(l.id, 1, false, time.Now().Add(-3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	_, _, page = get(t, browser, fx.u("/fleet"))
	pageHas(t, "the Fleet tab with an unreachable link", page,
		esc(copyLD19), esc(linkCopy(copyLD20, "ago", "3h0m")))
	pageLacks(t, "the Fleet tab with an unreachable link", page, ">"+esc(copyLD18)+"<")

	// The apps list marks both linked apps as served from the link.
	_, _, apps := get(t, browser, fx.u("/"))
	if n := strings.Count(apps, esc(linkCopy(copyLD31, "home", "shop-home"))); n != 2 {
		t.Fatalf("apps list carries the linked label %d times, want 2:\n%s", n, apps)
	}

	// Linked apps are neither platform apps nor a region.
	after, _, _, links, _ := fx.srv.assembleAccountFleet(context.Background(), fixtureAccount(fx))
	if after.PlatformApps != before.PlatformApps {
		t.Fatalf("platform apps %d after publishing two linked apps, %d before", after.PlatformApps, before.PlatformApps)
	}
	if !links.Known || len(links.Cards) != 1 || len(links.Cards[0].Apps) != 2 || links.Cards[0].Reachable {
		t.Fatalf("links = %+v", links)
	}
	rt := registry.Route{Kind: registry.KindForward, Host: linkHost(fx, "shop"), App: "shop", Account: fx.sqid,
		Region: registry.LinkPlacementPrefix + l.id}
	if lab := regionlabel.ForRoute(rt, "ie", regionlabel.Names{}); lab.Link != l.id || lab.Text != "" || lab.Code == "ie" {
		t.Fatalf("ForRoute(a link row) = %+v, want the link and no region", lab)
	}

	// A never-seen link says so.
	l2 := mintLink(t, fx, browser, "blog-home")
	_ = l2
	_, _, page = get(t, browser, fx.u("/fleet"))
	pageHas(t, "the Fleet tab with a new link", page, "blog-home", esc(copyLD21), esc(copyLD24))
}

// unlinkForm is the Fleet tab's Unlink form for linkID, confirmed or not.
func unlinkForm(t *testing.T, fx *consoleFixture, c *http.Client, linkID string, confirm bool) (int, string, string) {
	t.Helper()
	form := url.Values{"csrf": {sessionToken(t, fx, c)}}
	if confirm {
		form.Set("confirmed", "1")
	}
	return postForm(t, c, fx.u("/links/"+linkID+"/unlink"), form)
}

func TestUnlinkFromConsole(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	browser := signInPaul(t, fx)
	l := mintLink(t, fx, browser, "shop-home")
	acct := linkOpsAccount(t, fx)
	for _, app := range []string{"shop", "blog"} {
		if status, out := publish(t, fx, l.token, app); status != http.StatusCreated {
			t.Fatalf("publish %s = %d %v", app, status, out)
		}
	}

	// No CSRF token: refused, nothing changes.
	if status, _, _ := postForm(t, browser, fx.u("/links/"+l.id+"/unlink"), url.Values{"confirmed": {"1"}}); status != http.StatusForbidden {
		t.Fatalf("unlink without csrf = %d, want 403", status)
	}
	// Unconfirmed: the confirm card, nothing changes.
	status, _, card := unlinkForm(t, fx, browser, l.id, false)
	if status != http.StatusOK {
		t.Fatalf("unconfirmed unlink = %d:\n%s", status, card)
	}
	pageHas(t, "the unlink confirm card", card,
		esc(linkCopy(copyLD27, "home", "shop-home")), esc(linkCopy(copyLD28, "home", "shop-home")), `name="confirmed" value="1"`)
	if hosts := linkForwardHosts(t, fx, l.id); len(hosts) != 2 {
		t.Fatalf("forward rows after the confirm card = %v, want both", hosts)
	}
	// Unknown and malformed IDs are the owner gate's 404.
	for _, id := range []string{"0123456789ab", "nope"} {
		if status, _, _ := unlinkForm(t, fx, browser, id, true); status != http.StatusNotFound {
			t.Fatalf("unlink %s = %d, want 404", id, status)
		}
	}

	// Confirmed: everything goes, and the flash says so.
	status, loc, _ := unlinkForm(t, fx, browser, l.id, true)
	if status != http.StatusSeeOther || loc != "/a/"+fx.sqid+"/fleet" {
		t.Fatalf("unlink = %d -> %q, want 303 to the Fleet tab", status, loc)
	}
	_, _, page := get(t, browser, fx.ts.URL+loc)
	pageHas(t, "the Fleet tab after unlink", page, esc(linkCopy(copyLD29, "home", "shop-home")),
		esc(linkCopy(copyLD16, "console", fx.ts.URL)))
	pageLacks(t, "the Fleet tab after unlink", page, `/links/`+l.id+`/unlink`)
	if hosts := linkForwardHosts(t, fx, l.id); len(hosts) != 0 {
		t.Fatalf("forward rows after unlink: %v", hosts)
	}
	if apps, err := fx.st.LinkedApps(l.id); err != nil || len(apps) != 0 {
		t.Fatalf("linked apps after unlink = %v %v", apps, err)
	}
	for _, app := range []string{"shop", "blog"} {
		if has, _ := fx.st.HasAppIn(acct.ID, app); has {
			t.Fatalf("%s outlived unlink", app)
		}
	}
	if _, ok := fx.st.CLIPrincipal(l.token, time.Now()); ok {
		t.Fatal("the link token still resolves after unlink")
	}
	auth, err := linkRegistryOf(t, fx).LinkChannelAuth()
	if err != nil {
		t.Fatal(err)
	}
	if _, has := auth[registry.LinkChannelName(l.id)]; has {
		t.Fatal("LinkChannelAuth still holds the link")
	}

	// Pending: the registry refuses the revocation. The card stays, marked
	// removing, with Unlink still offered; once the registry recovers, the
	// same Unlink finishes it and the card goes.
	l2 := mintLink(t, fx, browser, "blog-home")
	if status, out := publish(t, fx, l2.token, "notes"); status != http.StatusCreated {
		t.Fatalf("publish notes = %d %v", status, out)
	}
	real := linkRegistryOf(t, fx)
	fault := &linkGenFault{consoleRegistry: real, gen: 1 << 62, revFail: 1 << 30}
	fx.srv.linkRegistry = func() (consoleRegistry, error) { return fault, nil }
	status, loc, _ = unlinkForm(t, fx, browser, l2.id, true)
	if status != http.StatusSeeOther {
		t.Fatalf("pending unlink = %d", status)
	}
	_, _, page = get(t, browser, fx.ts.URL+loc)
	// The pending card still lists the app it may still be serving.
	pageHas(t, "the Fleet tab with the unlink pending", page,
		esc(linkCopy(copyLinkUnlinkPending, "home", "blog-home")), "blog-home", esc(copyLinkRemovingPending),
		`action="/a/`+fx.sqid+`/links/`+l2.id+`/unlink"`,
		esc(copyLD23), `>notes</a>`, `href="https://`+linkHost(fx, "notes")+`"`)
	if hosts := linkForwardHosts(t, fx, l2.id); len(hosts) != 1 {
		t.Fatalf("forward rows while pending = %v", hosts)
	}
	fault.mu.Lock()
	fault.revFail = 0
	fault.mu.Unlock()
	status, loc, _ = unlinkForm(t, fx, browser, l2.id, true)
	if status != http.StatusSeeOther {
		t.Fatalf("unlink again = %d", status)
	}
	_, _, page = get(t, browser, fx.ts.URL+loc)
	pageHas(t, "the Fleet tab after the second unlink", page, esc(linkCopy(copyLD29, "home", "blog-home")))
	pageLacks(t, "the Fleet tab after the second unlink", page, `/links/`+l2.id+`/unlink`)
	if hosts := linkForwardHosts(t, fx, l2.id); len(hosts) != 0 {
		t.Fatalf("forward rows after the second unlink: %v", hosts)
	}

	// Revoked in the registry but an apps row left: still removing (LD-C22).
	l3 := mintLink(t, fx, browser, "docs-home")
	if _, err := fx.st.CreateLinkedApp(acct.ID, "docs", "test", l3.id, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.RevokeLink(l3.id, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.syncLinkChannel(context.Background(), l3.id); err != nil {
		t.Fatal(err)
	}
	_, _, page = get(t, browser, fx.u("/fleet"))
	pageHas(t, "the Fleet tab with an apps row left", page, "docs-home", esc(copyLD22))

	// A member sees the section but not the Unlink form, and the door is
	// the owner gate's 404 for them.
	if err := fx.st.AddMember(OpsAccountID, "sam@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	fx.setUser("sam@keymail.dev")
	member := newBrowser(t)
	signUp(t, fx, member, "code-links-member")
	_, _, page = get(t, member, fx.u("/fleet"))
	pageHas(t, "the member's Fleet tab", page, "docs-home")
	pageLacks(t, "the member's Fleet tab", page, `/unlink"`)
	if status, _, _ := unlinkForm(t, fx, member, l3.id, true); status != http.StatusNotFound {
		t.Fatalf("member unlink = %d, want 404", status)
	}
}

func TestLinksListCLI(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	browser := signInPaul(t, fx)
	token := cliToken(t, fx, "paul@keymail.dev", "code-links-cli")
	listURL := fx.ts.URL + "/api/cli/links/" + fx.sqid

	status, body := getJSON(t, listURL, token)
	if links, ok := body["links"].([]any); status != http.StatusOK || !ok || len(links) != 0 {
		t.Fatalf("empty list = %d %v, want 200 with an empty links array", status, body)
	}

	l := mintLink(t, fx, browser, "shop-home")
	if status, out := publish(t, fx, l.token, "shop"); status != http.StatusCreated {
		t.Fatalf("publish = %d %v", status, out)
	}
	seen := time.Now().Add(-time.Minute).Truncate(time.Second)
	if err := linkRegistryOf(t, fx).SetLinkSeen(l.id, 1, true, seen); err != nil {
		t.Fatal(err)
	}
	status, body = getJSON(t, listURL, token)
	links, _ := body["links"].([]any)
	if status != http.StatusOK || len(links) != 1 {
		t.Fatalf("list = %d %v", status, body)
	}
	got := links[0].(map[string]any)
	if got["id"] != l.id || got["name"] != "shop-home" || got["reachable"] != true || got["removing"] != false ||
		got["last_seen"] != seen.UTC().Format(time.RFC3339) || got["created_by"] == "" || got["created_at"] == "" {
		t.Fatalf("listed link = %v", got)
	}
	apps, _ := got["apps"].([]any)
	if len(apps) != 1 || apps[0].(map[string]any)["app"] != "shop" ||
		apps[0].(map[string]any)["url"] != "https://"+linkHost(fx, "shop") {
		t.Fatalf("listed apps = %v", got["apps"])
	}

	// Another account's segment is the account gate's 404.
	if status, _, _ := rawReq(t, http.MethodGet, fx.ts.URL+"/api/cli/links/nosuchacct", token, ""); status != http.StatusNotFound {
		t.Fatalf("list of a stranger's account = %d, want 404", status)
	}

	// The person CLI's unlink: pending while the registry refuses, then
	// done; the list shows the link removing, then not at all.
	del := func() (int, string) {
		status, _, out := rawReq(t, http.MethodDelete, listURL+"/"+l.id, token, "")
		return status, out
	}
	real := linkRegistryOf(t, fx)
	fault := &linkGenFault{consoleRegistry: real, gen: 1 << 62, revFail: 1 << 30}
	fx.srv.linkRegistry = func() (consoleRegistry, error) { return fault, nil }
	status, out := del()
	if status != http.StatusAccepted || !strings.Contains(out, `"revocation":"pending"`) ||
		!strings.Contains(out, jsonEsc(linkCopy(copyLinkUnlinkPendingCLI, "home", "shop-home"))) {
		t.Fatalf("CLI unlink with the registry failing = %d %s, want 202 pending", status, out)
	}
	_, body = getJSON(t, listURL, token)
	links, _ = body["links"].([]any)
	if len(links) != 1 || links[0].(map[string]any)["removing"] != true || links[0].(map[string]any)["revocation"] != "pending" {
		t.Fatalf("list while pending = %v", body)
	}
	fault.mu.Lock()
	fault.revFail = 0
	fault.mu.Unlock()
	if status, out := del(); status != http.StatusNoContent {
		t.Fatalf("CLI unlink again = %d %s, want 204", status, out)
	}
	_, body = getJSON(t, listURL, token)
	if links, _ := body["links"].([]any); len(links) != 0 {
		t.Fatalf("list after unlink = %v, want none", body)
	}
	if hosts := linkForwardHosts(t, fx, l.id); len(hosts) != 0 {
		t.Fatalf("forward rows after the CLI unlink: %v", hosts)
	}
	// An ID the account never had is a 404.
	if status, _, _ := rawReq(t, http.MethodDelete, listURL+"/0123456789ab", token, ""); status != http.StatusNotFound {
		t.Fatalf("CLI unlink of an unknown link = %d, want 404", status)
	}
	// A member may list but not unlink.
	if err := fx.st.AddMember(OpsAccountID, "sam@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	l2 := mintLink(t, fx, browser, "blog-home")
	samToken := cliToken(t, fx, "sam@keymail.dev", "code-links-cli-sam")
	if status, _ := getJSON(t, listURL, samToken); status != http.StatusOK {
		t.Fatalf("member list = %d, want 200", status)
	}
	if status, _, _ := rawReq(t, http.MethodDelete, listURL+"/"+l2.id, samToken, ""); status != http.StatusForbidden {
		t.Fatalf("member CLI unlink = %d, want 403", status)
	}
}

// jsonEsc is s as encoding/json writes it inside a string (HTML-escaped).
func jsonEsc(s string) string {
	return strings.NewReplacer("<", `\u003c`, ">", `\u003e`, "&", `\u0026`).Replace(s)
}

// claimLinkUnlinked is the claim invariant's effect check for a person's
// unlink: the link's token no longer resolves and its channel is gone.
func claimLinkUnlinked(t *testing.T, cx *claimCase, _ claimReply) string {
	if _, ok := cx.st.CLIPrincipal(cx.vars["linktoken"], time.Now()); ok {
		return "the link token still resolves after unlink"
	}
	return claimLinkChannelIs(t, cx, "")
}

// TestLinkedDeploymentsAppsReadFailure: a link's apps that cannot be read
// are said to be unreadable on the Fleet tab, never "No apps published
// yet", and the CLI list refuses rather than answer an empty apps array.
func TestLinkedDeploymentsAppsReadFailure(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	browser := signInPaul(t, fx)
	token := cliToken(t, fx, "paul@keymail.dev", "code-links-apps-fail")
	l := mintLink(t, fx, browser, "shop-home")
	if status, out := publish(t, fx, l.token, "shop"); status != http.StatusCreated {
		t.Fatalf("publish = %d %v", status, out)
	}
	fx.srv.linkedAppsRead = func(string) ([]linkedApp, error) { return nil, errors.New("injected apps read failure") }

	_, _, page := get(t, browser, fx.u("/fleet"))
	pageHas(t, "the Fleet tab with the apps read failing", page, "shop-home", esc(copyLD23), esc(copyLinksReadFailed))
	pageLacks(t, "the Fleet tab with the apps read failing", page, esc(copyLD24))

	status, _, out := rawReq(t, http.MethodGet, fx.ts.URL+"/api/cli/links/"+fx.sqid, token, "")
	if status != http.StatusServiceUnavailable || linkJSONErr(out) != copyLinksReadFailed {
		t.Fatalf("CLI list with the apps read failing = %d %s, want 503 %q", status, out, copyLinksReadFailed)
	}
}

// TestLinkedDeploymentsRegistryUnknown: a revoked link whose registry state
// cannot be read keeps its card and Unlink, said as unknown, not as an
// observed pending revocation; the CLI says "unknown".
func TestLinkedDeploymentsRegistryUnknown(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	browser := signInPaul(t, fx)
	token := cliToken(t, fx, "paul@keymail.dev", "code-links-unknown")
	l := mintLink(t, fx, browser, "shop-home")
	if status, out := publish(t, fx, l.token, "shop"); status != http.StatusCreated {
		t.Fatalf("publish = %d %v", status, out)
	}
	// Revoked on the console only: the registry still holds the channel.
	if err := fx.st.RevokeLink(l.id, time.Now()); err != nil {
		t.Fatal(err)
	}
	// Observed: the registry is read and holds it, so pending.
	_, _, page := get(t, browser, fx.u("/fleet"))
	pageHas(t, "the Fleet tab with the revocation observed pending", page, esc(copyLinkRemovingPending))

	fx.srv.linkRegistry = func() (consoleRegistry, error) { return nil, errors.New("injected registry outage") }
	_, _, page = get(t, browser, fx.u("/fleet"))
	pageHas(t, "the Fleet tab with the registry unreadable", page,
		"shop-home", esc(copyLinkRemovingUnknown), `action="/a/`+fx.sqid+`/links/`+l.id+`/unlink"`,
		`href="https://`+linkHost(fx, "shop")+`"`)
	pageLacks(t, "the Fleet tab with the registry unreadable", page, esc(copyLinkRemovingPending), esc(copyLD22))

	status, body := getJSON(t, fx.ts.URL+"/api/cli/links/"+fx.sqid, token)
	links, _ := body["links"].([]any)
	if status != http.StatusOK || len(links) != 1 {
		t.Fatalf("CLI list with the registry unreadable = %d %v", status, body)
	}
	if got := links[0].(map[string]any); got["removing"] != true || got["revocation"] != "unknown" || got["reachable"] != nil {
		t.Fatalf("listed link with the registry unreadable = %v, want removing, revocation unknown, reachable null", got)
	}
}

// TestPersonUnlinkRefusesAnotherAccountsLink: an account the caller owns
// in the path with another account's real link ID is a 404 at both person
// doors, and the other link is untouched.
func TestPersonUnlinkRefusesAnotherAccountsLink(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	paul := signInPaul(t, fx)
	paulToken := cliToken(t, fx, "paul@keymail.dev", "code-links-cross-paul")

	fx.setUser("bob@keymail.dev")
	bob := newBrowser(t)
	signUp(t, fx, bob, "code-links-cross-bob")
	accts, err := fx.st.AccountsFor("bob@keymail.dev")
	if err != nil || len(accts) == 0 {
		t.Fatal(accts, err)
	}
	bobSqid := accts[0].Sqid
	poll := linkCeremony(t, fx, bob, "blog-home", bobSqid)
	bobToken, bobLink := str(t, poll, "token"), str(t, poll, "link_id")
	if status, out := publish(t, fx, bobToken, "blog"); status != http.StatusCreated {
		t.Fatalf("bob's publish = %d %v", status, out)
	}
	fx.setUser("paul@keymail.dev")

	if status, _, _ := unlinkForm(t, fx, paul, bobLink, true); status != http.StatusNotFound {
		t.Fatalf("browser unlink of another account's link = %d, want 404", status)
	}
	if status, _, _ := unlinkForm(t, fx, paul, bobLink, false); status != http.StatusNotFound {
		t.Fatalf("browser confirm card for another account's link = %d, want 404", status)
	}
	if status, _, out := rawReq(t, http.MethodDelete, fx.ts.URL+"/api/cli/links/"+fx.sqid+"/"+bobLink, paulToken, ""); status != http.StatusNotFound {
		t.Fatalf("CLI unlink of another account's link = %d %s, want 404", status, out)
	}
	// Paul's own list does not show bob's link either.
	_, body := getJSON(t, fx.ts.URL+"/api/cli/links/"+fx.sqid, paulToken)
	if links, _ := body["links"].([]any); len(links) != 0 {
		t.Fatalf("paul's list = %v, want none", body)
	}

	// Bob's link is unchanged: live, its credential resolves, its channel
	// and its forward row are in the registry.
	if l, err := fx.st.LinkByID(bobLink); err != nil || l == nil || !l.RevokedAt.IsZero() {
		t.Fatalf("bob's link after the refused unlinks = %+v %v", l, err)
	}
	if _, ok := fx.st.CLIPrincipal(bobToken, time.Now()); !ok {
		t.Fatal("bob's link token no longer resolves")
	}
	auth, err := linkRegistryOf(t, fx).LinkChannelAuth()
	if err != nil {
		t.Fatal(err)
	}
	if auth[registry.LinkChannelName(bobLink)] != hashToken(bobToken) {
		t.Fatal("bob's channel changed")
	}
	if hosts := linkForwardHosts(t, fx, bobLink); len(hosts) != 1 {
		t.Fatalf("bob's forward rows = %v, want one", hosts)
	}
}

// TestLinkedAppOverview: a linked app's own page on Carloku is the linked
// overview (Fable final review, Important 3; spec §5.4). It says what the
// app is and where it answers, with its home's reachability, and shows no
// deploy, instance, domain, region or safety-delay card; the app nav, on
// every page Carloku keeps for it and on the phone index, offers only
// Overview, Analytics and Protection, never a tab that answers 409. An
// ordinary app's overview is unchanged.
func TestLinkedAppOverview(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	browser := signInPaul(t, fx)
	l := mintLink(t, fx, browser, "shop-home")
	if status, out := publish(t, fx, l.token, "shop"); status != http.StatusCreated {
		t.Fatalf("publish = %d %v", status, out)
	}
	if err := linkRegistryOf(t, fx).SetLinkSeen(l.id, 1, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	// The nav's hrefs start with the account's own segment; each is matched
	// by its app path and closing quote.
	const base = "/apps/shop"
	refused := []string{
		base + `/instances"`, base + `/releases"`, base + `/logs"`,
		base + `/errors"`, base + `/availability"`, base + `/activity"`,
		base + `/settings"`, base + `/settings/domains"`, base + `/settings/index"`,
		journeyCopy["how"], stateCopy["new.line"], "carlos deploy --console", "Safety delay", "Web addresses", "Resources", esc(regionCopy.PickerLabel), esc(deploymentsCopy.Title),
	}
	status, _, page := get(t, browser, fx.u("/apps/shop"))
	if status != http.StatusOK {
		t.Fatalf("linked overview = %d", status)
	}
	pageHas(t, "the linked overview", page,
		esc(linkCopy(copyLD31, "home", "shop-home")),
		esc(linkCopy(copyLinkedOverviewManaged, "app", "shop", "home", "shop-home")),
		esc(copyLinkedOverviewAddress), `href="https://`+linkHost(fx, "shop")+`"`, esc(copyLD18),
		base+`/analytics"`, base+`/protection"`, `id="an-overview-head"`)
	pageLacks(t, "the linked overview", page, refused...)
	for _, tab := range []string{"/apps/shop/analytics", "/apps/shop/protection", "/apps/shop/index"} {
		status, _, page := get(t, browser, fx.u(tab))
		if status != http.StatusOK {
			t.Fatalf("%s = %d", tab, status)
		}
		pageHas(t, tab, page, base+`/analytics"`, base+`/protection"`)
		pageLacks(t, tab, page, refused[:9]...)
	}

	// Not reachable, seen a while ago: the card's words.
	if err := linkRegistryOf(t, fx).SetLinkSeen(l.id, 1, false, time.Now().Add(-3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	_, _, page = get(t, browser, fx.u("/apps/shop"))
	pageHas(t, "the linked overview, home not reachable", page, esc(copyLD19), esc(linkCopy(copyLD20, "ago", "3h0m")))

	// An ordinary app keeps its ordinary overview and nav.
	if _, err := fx.st.CreateAppIn(linkOpsAccount(t, fx).ID, "blog", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	_, _, page = get(t, browser, fx.u("/apps/blog"))
	pageHas(t, "an ordinary overview", page, `/apps/blog/releases"`, `/apps/blog/settings"`, stateCopy["new.line"])
	pageLacks(t, "an ordinary overview", page, esc(copyLinkedOverviewAddress))
}
