package console

// Plan 2a Task 7: pointing a bought domain at an app. The door is the
// attach door's gate plus domainBuyReady; it writes the zone's canonical
// pointed set and then attaches the apex and www with attachDomain, so every
// claim refusal, pending proof and retry is the attach door's.

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
	"github.com/carlosframework/platform/internal/zonehost"
)

const pointOwnerDomain = "shop.com"

func pointOwner(f *purchaseFixture) string { return "owner" + f.acct.Sqid + "@example.com" }

// boughtUnpointed buys shop.com with no app: registered, zone unpointed,
// no claims.
func (f *purchaseFixture) boughtUnpointed(t *testing.T) *DomainPurchase {
	t.Helper()
	p := f.startWith(t, "", purchaseContactSelection{New: newContact()})
	f.authorise(t, p)
	p = f.until(t, p.ID, PurchaseDone)
	f.assertUnpointed(t, p.Domain)
	f.assertNoClaims(t, p.Domain)
	return p
}

// ownerBrowser is the account owner signed in, with the session's CSRF token.
func (f *purchaseFixture) ownerBrowser(t *testing.T) (*http.Client, string) {
	t.Helper()
	c := newBrowser(t)
	f.setUser(pointOwner(f))
	signUp(t, f.consoleFixture, c, "point-owner")
	return c, sessionToken(t, f.consoleFixture, c)
}

func (f *purchaseFixture) appURL(app, path string) string {
	return f.ts.URL + "/a/" + f.acct.Sqid + "/apps/" + app + path
}

// wantPointed: the zone holds exactly the canonical pointed set.
func (f *purchaseFixture) wantPointed(t *testing.T, domain string) {
	t.Helper()
	var proof func(string) zonehost.TXT
	if f.srv.cfg.DomainProof {
		proof = func(host string) zonehost.TXT {
			c := f.srv.domainChallenge(host, f.acct.Sqid)
			return zonehost.TXT{Name: c.Name, Value: c.Value}
		}
	}
	want := zonehost.ManagedFor(domain, []zonehost.ApexTarget{{IP: "192.0.2.10"}}, proof)
	if got := f.zone.Managed[domain]; !reflect.DeepEqual(got, want) {
		t.Fatalf("managed set:\n got %+v\nwant %+v", got, want)
	}
}

func (f *purchaseFixture) claim(t *testing.T, host string) domains.Claim {
	t.Helper()
	c, err := domains.GetClaim(context.Background(), f.rel, host)
	if err != nil {
		t.Fatalf("claim %s: %v", host, err)
	}
	return *c
}

func (f *purchaseFixture) wantClaimedBy(t *testing.T, domain, app string) {
	t.Helper()
	for _, host := range []string{domain, "www." + domain} {
		if c := f.claim(t, host); c.Account != f.acct.Sqid || c.App != app {
			t.Fatalf("claim %s: %+v, want %s/%s", host, c, f.acct.Sqid, app)
		}
	}
}

func setCalls(f *purchaseFixture, domain string) int {
	return purchaseCalls(f.zone.Calls, "set:"+domain)
}

func TestPointUnpointedDomainWritesApexAndAttaches(t *testing.T) {
	f := newPurchaseFixture(t)
	f.srv.cfg.DomainProof = true
	p := f.boughtUnpointed(t)
	f.srv.lookupTXT = txtForPoint(f, p.Domain, "www."+p.Domain)
	c, csrf := f.ownerBrowser(t)
	before := setCalls(f, p.Domain)
	status, loc, body := postForm(t, c, f.appURL("kass", "/domains/point"), url.Values{"csrf": {csrf}, "domain": {" SHOP.com "}})
	if status != http.StatusSeeOther || loc != appSettingsURL(f.acct.Sqid, "kass", "domains") {
		t.Fatalf("point = %d %q:\n%s", status, loc, body)
	}
	if n := setCalls(f, p.Domain) - before; n != 1 {
		t.Fatalf("SetManaged calls = %d, want 1", n)
	}
	if got, want := flashOf(t, f, c), "ok|"+pointMessage(domainPointCopy.Pointed, p.Domain, "kass"); got != want {
		t.Fatalf("flash %q, want %q", got, want)
	}
	f.wantPointed(t, p.Domain)
	f.wantClaimedBy(t, p.Domain, "kass")
	if c := f.claim(t, p.Domain); c.CreatedBy != pointOwner(f) {
		t.Fatalf("claim principal: %+v", c)
	}
	// A repeat is the same canonical set and a re-attach.
	if pending, ref := f.srv.pointBoughtDomain(context.Background(), testSigninHold(f.srv), f.acct, "kass", p.Domain, pointOwner(f)); ref != nil || pending {
		t.Fatalf("repeat: pending %v, %+v", pending, ref)
	}
	f.wantPointed(t, p.Domain)
	f.wantClaimedBy(t, p.Domain, "kass")
}

func TestPointOtherAppsClaimRefusedNothingDetached(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.boughtUnpointed(t)
	if _, err := f.st.CreateAppIn(f.acct.ID, "b", "buyer@example.test", time.Now()); err != nil {
		t.Fatal(err)
	}
	putPurgeClaim(t, f.rel, f.acct.Sqid, "b", p.Domain, false)
	putPurgeClaim(t, f.rel, "zzz", "theirs", "www."+p.Domain, false)
	apex, www := f.claim(t, p.Domain), f.claim(t, "www."+p.Domain)

	ctx := context.Background()
	_, ref := f.srv.pointBoughtDomain(ctx, testSigninHold(f.srv), f.acct, "kass", p.Domain, pointOwner(f))
	_, attachRef := f.srv.attachDomain(ctx, testSigninHold(f.srv), f.acct, "kass", p.Domain, "", "", pointOwner(f))
	if ref == nil || attachRef == nil || *ref != *attachRef {
		t.Fatalf("point refusal %+v, attach door's %+v", ref, attachRef)
	}
	if got := f.claim(t, p.Domain); !reflect.DeepEqual(got, apex) {
		t.Fatalf("apex claim changed: %+v -> %+v", apex, got)
	}
	if got := f.claim(t, "www."+p.Domain); !reflect.DeepEqual(got, www) {
		t.Fatalf("www claim changed: %+v -> %+v", www, got)
	}
}

func TestPointRetryCompletesPartialAttach(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.boughtUnpointed(t)
	ctx := context.Background()
	putPurgeClaim(t, f.rel, "zzz", "theirs", "www."+p.Domain, false)

	before := setCalls(f, p.Domain)
	_, ref := f.srv.pointBoughtDomain(ctx, testSigninHold(f.srv), f.acct, "kass", p.Domain, pointOwner(f))
	if ref == nil {
		t.Fatal("the www attach was refused, but the point succeeded")
	}
	if n := setCalls(f, p.Domain) - before; n != 1 {
		t.Fatalf("first call: SetManaged calls = %d, want 1", n)
	}
	f.wantPointed(t, p.Domain)
	apex := f.claim(t, p.Domain)
	if apex.App != "kass" {
		t.Fatalf("apex not attached by the first call: %+v", apex)
	}

	// The foreign holder lets go; the same call again completes the attach.
	if err := f.rel.Delete(ctx, domains.ClaimKey("www."+p.Domain)); err != nil {
		t.Fatal(err)
	}
	if _, ref := f.srv.pointBoughtDomain(ctx, testSigninHold(f.srv), f.acct, "kass", p.Domain, pointOwner(f)); ref != nil {
		t.Fatalf("retry: %+v", ref)
	}
	if n := setCalls(f, p.Domain) - before; n != 2 {
		t.Fatalf("after retry: SetManaged calls = %d, want 2", n)
	}
	f.wantPointed(t, p.Domain)
	f.wantClaimedBy(t, p.Domain, "kass")
	if got := f.claim(t, p.Domain); !reflect.DeepEqual(got, apex) {
		t.Fatalf("apex claim changed on retry: %+v -> %+v", apex, got)
	}
}

func TestPointRefusedWhilePurchaseLive(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.startWith(t, "", purchaseContactSelection{New: newContact()})
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseRegistered)
	if r, err := f.st.DomainRegistrationFor(context.Background(), f.acct.ID, p.Domain); err != nil || r == nil {
		t.Fatalf("registration while registered: %+v %v", r, err)
	}
	before := setCalls(f, p.Domain)
	_, ref := f.srv.pointBoughtDomain(context.Background(), testSigninHold(f.srv), f.acct, "kass", p.Domain, pointOwner(f))
	if ref == nil || ref.Status != http.StatusConflict || ref.Msg != domainPointCopy.Buying {
		t.Fatalf("refusal: %+v", ref)
	}
	if setCalls(f, p.Domain) != before {
		t.Fatal("a refused point wrote the zone")
	}
	f.assertNoClaims(t, p.Domain)
}

// boughtIntoKassThenWeb buys shop.com into kass (apex and www claimed by
// kass) and creates web, a second live app of the account with a route.
func (f *purchaseFixture) boughtIntoKassThenWeb(t *testing.T) *DomainPurchase {
	t.Helper()
	p := f.start(t)
	f.authorise(t, p)
	p = f.until(t, p.ID, PurchaseDone)
	f.wantClaimedBy(t, p.Domain, "kass")
	if _, err := f.st.CreateAppIn(f.acct.ID, "web", "buyer@example.test", time.Now()); err != nil {
		t.Fatal(err)
	}
	f.srv.cfg.Registry = attachRegistry(t,
		registry.Route{Host: "app.example.test", Account: f.acct.Sqid, App: "kass", Kind: "static", Status: "ready", Channel: "canary/live"},
		registry.Route{Host: "web.example.test", Account: f.acct.Sqid, App: "web", Kind: "static", Status: "ready", Channel: "canary/live"})
	return p
}

// trashKassAt moves kass to Trash at when (row and marker).
func (f *purchaseFixture) trashKassAt(t *testing.T, when time.Time) {
	t.Helper()
	if err := release.TrashApp(context.Background(), f.rel, f.acct.Sqid, "kass", pointOwner(f), when); err != nil {
		t.Fatal(err)
	}
	if err := f.st.TrashAppRow(f.acct.ID, "kass", when); err != nil {
		t.Fatal(err)
	}
}

// TestPointAfterPurgeTakesOverOwnStaleClaim: a purge keeps the purged app's
// claims (spec §11.7); pointing the domain at another app of the same
// account releases each claim whose app no longer exists and attaches.
// A stale first-route claim (Route "") is taken over the same way.
func TestPointAfterPurgeTakesOverOwnStaleClaim(t *testing.T) {
	f := newPurchaseFixture(t)
	ctx := context.Background()
	p := f.boughtIntoKassThenWeb(t)
	// kass is trashed long enough ago that the hourly sweep purges it.
	f.trashKassAt(t, time.Now().Add(-31*24*time.Hour))
	f.srv.trashSweep(ctx, time.Now())
	if apps, _ := f.st.AppsIncludingTrashIn(f.acct.ID); slices.Contains(apps, "kass") {
		t.Fatalf("kass was not purged: %v", apps)
	}
	f.wantClaimedBy(t, p.Domain, "kass") // the purge kept them
	// www's stale claim is a first-route one of an app that never existed
	// here any more.
	if err := f.rel.Delete(ctx, domains.ClaimKey("www."+p.Domain)); err != nil {
		t.Fatal(err)
	}
	putFirstRouteClaim(t, f.rel, f.acct.Sqid, "gone", "www."+p.Domain)

	if _, ref := f.srv.pointBoughtDomain(ctx, testSigninHold(f.srv), f.acct, "web", p.Domain, pointOwner(f)); ref != nil {
		t.Fatalf("point after purge: %+v", ref)
	}
	f.wantPointed(t, p.Domain)
	f.wantClaimedBy(t, p.Domain, "web")
}

// TestPointTakeoverWithLifetimesOn: admitted on, the takeover's release
// (releaseDomainHost under the app and hostname locks) frees a purged
// app's first-route and alias claims, and leaves a live app's.
func TestPointTakeoverWithLifetimesOn(t *testing.T) {
	l := newLtOn(t)
	l.mustCreate(t, ltOne)
	trashShop(t, l)
	if err := purgeCore(t, l.fx.srv, onCtx(t, l.fx.srv), time.Time{}); err != nil {
		t.Fatalf("purge = %v", err)
	}
	if err := l.fx.st.PurgeAppRow(OpsAccountID, ltApp); err != nil {
		t.Fatal(err)
	}
	if _, err := l.fx.st.CreateAppIn(OpsAccountID, "web", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	putFirstRouteClaim(t, l.fx.rel, "bab", ltApp, "shop.example")
	putPurgeClaim(t, l.fx.rel, "bab", ltApp, "www.shop.example", false)
	putPurgeClaim(t, l.fx.rel, "bab", "web", "blog.example", false)
	acct, err := l.fx.st.AccountBySqid("bab")
	if err != nil || acct == nil {
		t.Fatalf("account: %+v %v", acct, err)
	}
	retained, err := l.fx.st.AppsIncludingTrashIn(acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := onCtx(t, l.fx.srv)
	for _, host := range []string{"shop.example", "www.shop.example", "blog.example"} {
		if ref := l.fx.srv.takeOverPurgedClaim(ctx, testSigninHold(l.fx.srv), acct, retained, host, "paul@keymail.dev"); ref != nil {
			t.Fatalf("%s: %+v", host, ref)
		}
	}
	for _, host := range []string{"shop.example", "www.shop.example"} {
		if claimHeld(t, l.fx.rel, host) {
			t.Errorf("%s: the purged app's claim was not taken over", host)
		}
	}
	wantClaimsKept(t, l.fx.rel, "bab", "web", "blog.example")
}

// putFirstRouteClaim writes host's first-route claim (Route "") for
// sqid/app straight into the bucket.
func putFirstRouteClaim(t *testing.T, s release.Store, sqid, app, host string) {
	t.Helper()
	b, err := json.Marshal(domains.Claim{Schema: 1, Host: host, Account: sqid, App: app,
		CreatedAt: time.Now().UTC().Format(time.RFC3339)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(context.Background(), domains.ClaimKey(host), b, ""); err != nil {
		t.Fatal(err)
	}
}

// TestPointLeavesTrashedAppsClaim: an app in Trash still exists, so
// pointing elsewhere is attachDomain's refusal and its claims stay.
func TestPointLeavesTrashedAppsClaim(t *testing.T) {
	f := newPurchaseFixture(t)
	ctx := context.Background()
	p := f.boughtIntoKassThenWeb(t)
	f.trashKassAt(t, time.Now().Add(-time.Hour))
	apex, www := f.claim(t, p.Domain), f.claim(t, "www."+p.Domain)

	_, ref := f.srv.pointBoughtDomain(ctx, testSigninHold(f.srv), f.acct, "web", p.Domain, pointOwner(f))
	_, attachRef := f.srv.attachDomain(ctx, testSigninHold(f.srv), f.acct, "web", p.Domain, "", "", pointOwner(f))
	if ref == nil || attachRef == nil || *ref != *attachRef {
		t.Fatalf("point refusal %+v, attach door's %+v", ref, attachRef)
	}
	if got := f.claim(t, p.Domain); !reflect.DeepEqual(got, apex) {
		t.Fatalf("apex claim changed: %+v -> %+v", apex, got)
	}
	if got := f.claim(t, "www."+p.Domain); !reflect.DeepEqual(got, www) {
		t.Fatalf("www claim changed: %+v -> %+v", www, got)
	}
}

// TestPointNeverTouchesForeignClaim: another account's claim on the apex
// or www, even one naming an app this account does not have, is
// attachDomain's refusal and is left as it was.
func TestPointNeverTouchesForeignClaim(t *testing.T) {
	f := newPurchaseFixture(t)
	ctx := context.Background()
	p := f.boughtUnpointed(t)
	putPurgeClaim(t, f.rel, "zzz", "gone", p.Domain, false)
	putFirstRouteClaim(t, f.rel, "zzz", "gone", "www."+p.Domain)
	apex, www := f.claim(t, p.Domain), f.claim(t, "www."+p.Domain)

	_, ref := f.srv.pointBoughtDomain(ctx, testSigninHold(f.srv), f.acct, "kass", p.Domain, pointOwner(f))
	_, attachRef := f.srv.attachDomain(ctx, testSigninHold(f.srv), f.acct, "kass", p.Domain, "", "", pointOwner(f))
	if ref == nil || attachRef == nil || *ref != *attachRef {
		t.Fatalf("point refusal %+v, attach door's %+v", ref, attachRef)
	}
	if got := f.claim(t, p.Domain); !reflect.DeepEqual(got, apex) {
		t.Fatalf("apex claim changed: %+v -> %+v", apex, got)
	}
	// www is never reached (the apex refused first); a direct check that
	// the takeover leaves it too: point with the apex free.
	if err := f.rel.Delete(ctx, domains.ClaimKey(p.Domain)); err != nil {
		t.Fatal(err)
	}
	_, ref = f.srv.pointBoughtDomain(ctx, testSigninHold(f.srv), f.acct, "kass", p.Domain, pointOwner(f))
	if ref == nil {
		t.Fatal("point succeeded over another account's www claim")
	}
	if got := f.claim(t, "www."+p.Domain); !reflect.DeepEqual(got, www) {
		t.Fatalf("www claim changed: %+v -> %+v", www, got)
	}
}

func TestPointNotOwnedDomainIsNeutralNotFound(t *testing.T) {
	f := newPurchaseFixture(t)
	other := planAccount(t, f.consoleFixture, 502)
	if _, err := f.st.db.Exec(`INSERT INTO domain_registrations (domain, account_id, registrar_id, zone_id, expires_at, created_at) VALUES ('other.com', ?, 'r', 'zone-x', 0, 0)`, other.ID); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, domain := range []string{"other.com", "never.com", ""} {
		_, ref := f.srv.pointBoughtDomain(ctx, testSigninHold(f.srv), f.acct, "kass", domain, pointOwner(f))
		if ref == nil || ref.Status != http.StatusNotFound {
			t.Fatalf("%q: %+v", domain, ref)
		}
	}
	c, csrf := f.ownerBrowser(t)
	var bodies []string
	for _, domain := range []string{"other.com", "never.com"} {
		status, _, body := postForm(t, c, f.appURL("kass", "/domains/point"), url.Values{"csrf": {csrf}, "domain": {domain}})
		if status != http.StatusNotFound {
			t.Fatalf("%s: %d %s", domain, status, body)
		}
		bodies = append(bodies, body)
	}
	if bodies[0] != bodies[1] {
		t.Fatalf("another account's domain answers differently: %q vs %q", bodies[0], bodies[1])
	}
	if len(f.zone.Calls) != 0 {
		t.Fatalf("zone calls: %v", f.zone.Calls)
	}
	for _, host := range []string{"other.com", "www.other.com"} {
		if _, err := domains.GetClaim(ctx, f.rel, host); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s claimed: %v", host, err)
		}
	}
}

// doorAnswer is one browser POST's whole answer.
type doorAnswer struct {
	Status         int
	Location, Body string
}

func rawPost(t *testing.T, c *http.Client, u string, form url.Values, bearer string) doorAnswer {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, u, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return doorAnswer{res.StatusCode, res.Header.Get("Location"), string(b)}
}

// TestPointGateMatchesAttachDoor: every gate refusal of the point door is
// the attach door's answer, byte for byte, and nothing is written.
func TestPointGateMatchesAttachDoor(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.boughtUnpointed(t)
	if err := f.st.AddMember(f.acct.ID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.CreateLinkedApp(f.acct.ID, "blog", "link:0123456789ab", "0123456789ab", time.Now()); err != nil {
		t.Fatal(err)
	}
	owner, csrf := f.ownerBrowser(t)
	member := newBrowser(t)
	f.setUser("member@example.com")
	signUp(t, f.consoleFixture, member, "point-member")
	memberCSRF := sessionToken(t, f.consoleFixture, member)
	service := serviceToken(t, f.st, f.acct.ID, "pub", "kass", svcrole.Publish)
	anon := newBrowser(t)

	both := func(t *testing.T, c *http.Client, app string, form url.Values, bearer string) doorAnswer {
		t.Helper()
		attachForm, pointForm := url.Values{}, url.Values{}
		for k, v := range form {
			attachForm[k], pointForm[k] = v, v
		}
		attachForm.Set("host", p.Domain)
		pointForm.Set("domain", p.Domain)
		a := rawPost(t, c, f.appURL(app, "/domains/attach"), attachForm, bearer)
		pt := rawPost(t, c, f.appURL(app, "/domains/point"), pointForm, bearer)
		if a != pt {
			t.Fatalf("attach answered %+v\npoint answered %+v", a, pt)
		}
		return pt
	}
	cases := []struct {
		name   string
		c      *http.Client
		app    string
		form   url.Values
		bearer string
		status int
	}{
		{"member", member, "kass", url.Values{"csrf": {memberCSRF}}, "", http.StatusNotFound},
		{"service token", anon, "kass", url.Values{}, service, 0},
		{"missing app", owner, "nope", url.Values{"csrf": {csrf}}, "", http.StatusNotFound},
		{"linked app", owner, "blog", url.Values{"csrf": {csrf}}, "", 0},
		{"no csrf", owner, "kass", url.Values{}, "", http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := both(t, tc.c, tc.app, tc.form, tc.bearer)
			if got.Status < 300 || (tc.status != 0 && got.Status != tc.status) {
				t.Fatalf("answer %+v, want status %d", got, tc.status)
			}
		})
	}
	f.assertUnpointed(t, p.Domain)
	f.assertNoClaims(t, p.Domain)

	// Beyond the attach door's gate: not where buying is off.
	f.srv.cfg.DomainCatalog = nil
	got := rawPost(t, owner, f.appURL("kass", "/domains/point"), url.Values{"csrf": {csrf}, "domain": {p.Domain}}, "")
	if got.Status != http.StatusNotFound || got.Body != "404 page not found\n" {
		t.Fatalf("buying off: %+v", got)
	}
	f.assertUnpointed(t, p.Domain)
	f.assertNoClaims(t, p.Domain)
}

func TestPointAPIPersonOwnerOnly(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.boughtUnpointed(t)
	if err := f.st.AddMember(f.acct.ID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	path := "/api/cli/apps/" + f.acct.Sqid + "/kass/domains/point"
	body := `{"domain":"shop.com"}`
	refused := map[string]string{
		"publish":  serviceToken(t, f.st, f.acct.ID, "pub", "kass", svcrole.Publish),
		"instance": serviceToken(t, f.st, f.acct.ID, "inst", "kass", svcrole.Instance),
		"member":   cliToken(t, f.consoleFixture, "member@example.com", "point-member"),
	}
	for name, tok := range refused {
		status, b := buyRequest(t, f, http.MethodPost, path, tok, body)
		want := http.StatusForbidden // the closed-door refusal
		if name == "member" {
			want = http.StatusNotFound
		}
		if status != want {
			t.Fatalf("%s: %d %s", name, status, b)
		}
	}
	f.assertUnpointed(t, p.Domain)
	f.assertNoClaims(t, p.Domain)

	owner := cliToken(t, f.consoleFixture, pointOwner(f), "point-owner")
	// Not where buying is off, and not for an app outside the account.
	catalog := f.srv.cfg.DomainCatalog
	f.srv.cfg.DomainCatalog = nil
	if status, b := buyRequest(t, f, http.MethodPost, path, owner, body); status != http.StatusNotFound {
		t.Fatalf("buying off: %d %s", status, b)
	}
	f.srv.cfg.DomainCatalog = catalog
	if status, b := buyRequest(t, f, http.MethodPost, "/api/cli/apps/"+f.acct.Sqid+"/nope/domains/point", owner, body); status != http.StatusNotFound {
		t.Fatalf("missing app: %d %s", status, b)
	}
	if status, b := buyRequest(t, f, http.MethodPost, path, owner, `{"domain":"never.com"}`); status != http.StatusNotFound {
		t.Fatalf("not this account's: %d %s", status, b)
	}
	f.assertNoClaims(t, p.Domain)

	status, b := buyRequest(t, f, http.MethodPost, path, owner, body)
	if status != http.StatusOK || !strings.Contains(b, `"domain":"shop.com"`) || !strings.Contains(b, `"app":"kass"`) {
		t.Fatalf("owner: %d %s", status, b)
	}
	f.wantPointed(t, p.Domain)
	f.wantClaimedBy(t, p.Domain, "kass")
}

// txtForPoint is a resolver that sees this account's proof at each of
// hosts and nothing anywhere else.
func txtForPoint(f *purchaseFixture, hosts ...string) func(context.Context, string) ([]string, error) {
	return func(_ context.Context, name string) ([]string, error) {
		for _, host := range hosts {
			if c := f.srv.domainChallenge(host, f.acct.Sqid); c.Name == name {
				return []string{c.Value}, nil
			}
		}
		return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
	}
}

// flashOf is the notice the console set on c, unescaped ("kind|message").
func flashOf(t *testing.T, f *purchaseFixture, c *http.Client) string {
	t.Helper()
	u, _ := url.Parse(f.ts.URL)
	for _, ck := range c.Jar.Cookies(u) {
		if ck.Name == flashCookie {
			v, err := url.QueryUnescape(ck.Value)
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
	}
	return ""
}

// TestPointPendingProofSaysWaiting: while either attach leaves its claim
// pending (its proof is not visible yet), neither door says the domain
// points at the app. Pointing again once the proofs show finishes it.
func TestPointPendingProofSaysWaiting(t *testing.T) {
	f := newPurchaseFixture(t)
	f.srv.cfg.DomainProof = true
	p := f.boughtUnpointed(t)
	// The apex proof is visible, www's is not yet.
	f.srv.lookupTXT = txtForPoint(f, p.Domain)
	ctx := context.Background()

	pending, ref := f.srv.pointBoughtDomain(ctx, testSigninHold(f.srv), f.acct, "kass", p.Domain, pointOwner(f))
	if ref != nil || !pending {
		t.Fatalf("direct: pending %v, %+v", pending, ref)
	}
	f.wantPointed(t, p.Domain)

	c, csrf := f.ownerBrowser(t)
	status, loc, body := postForm(t, c, f.appURL("kass", "/domains/point"), url.Values{"csrf": {csrf}, "domain": {p.Domain}})
	if status != http.StatusSeeOther || loc != appSettingsURL(f.acct.Sqid, "kass", "domains") {
		t.Fatalf("point = %d %q:\n%s", status, loc, body)
	}
	if got, want := flashOf(t, f, c), "ok|"+pointMessage(domainPointCopy.Waiting, p.Domain, "kass"); got != want {
		t.Fatalf("flash %q, want %q", got, want)
	}

	owner := cliToken(t, f.consoleFixture, pointOwner(f), "point-owner-api")
	path := "/api/cli/apps/" + f.acct.Sqid + "/kass/domains/point"
	status, b := buyRequest(t, f, http.MethodPost, path, owner, `{"domain":"shop.com"}`)
	if status != http.StatusOK || !strings.Contains(b, `"pending":true`) {
		t.Fatalf("api while pending: %d %s", status, b)
	}

	// Both proofs visible: the same call finishes it.
	f.srv.lookupTXT = txtForPoint(f, p.Domain, "www."+p.Domain)
	status, b = buyRequest(t, f, http.MethodPost, path, owner, `{"domain":"shop.com"}`)
	if status != http.StatusOK || !strings.Contains(b, `"pending":false`) {
		t.Fatalf("api once proven: %d %s", status, b)
	}
	status, _, body = postForm(t, c, f.appURL("kass", "/domains/point"), url.Values{"csrf": {csrf}, "domain": {p.Domain}})
	if status != http.StatusSeeOther {
		t.Fatalf("point once proven = %d:\n%s", status, body)
	}
	if got, want := flashOf(t, f, c), "ok|"+pointMessage(domainPointCopy.Pointed, p.Domain, "kass"); got != want {
		t.Fatalf("flash once proven %q, want %q", got, want)
	}
	f.wantClaimedBy(t, p.Domain, "kass")
}

// TestPointRefusesDomainWithoutZone: a transferred domain (ZoneID "") has
// its DNS hosted elsewhere, so Point refuses it before any write: no zone
// call, no claim, and the refusal says to attach its addresses instead.
func TestPointRefusesDomainWithoutZone(t *testing.T) {
	f := newPurchaseFixture(t)
	if err := f.st.AddDomainRegistration(DomainRegistration{Domain: pointOwnerDomain, AccountID: f.acct.ID, RegistrarID: "reg-shop",
		ZoneID: "", Expires: time.Now().AddDate(1, 0, 0), Registrant: purchaseContact()}); err != nil {
		t.Fatal(err)
	}
	_, ref := f.srv.pointBoughtDomain(context.Background(), testSigninHold(f.srv), f.acct, "kass", pointOwnerDomain, pointOwner(f))
	if ref == nil || ref.Status != http.StatusUnprocessableEntity || ref.Msg != domainDNSElsewhereCopy.PointRefused {
		t.Fatalf("refusal: %+v", ref)
	}
	c, csrf := f.ownerBrowser(t)
	status, _, body := postForm(t, c, f.appURL("kass", "/domains/point"), url.Values{"csrf": {csrf}, "domain": {pointOwnerDomain}})
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, html.EscapeString(domainDNSElsewhereCopy.PointRefused)) {
		t.Fatalf("door = %d:\n%s", status, body)
	}
	if len(f.zone.Calls) != 0 {
		t.Fatalf("zone calls (no SetManaged on a domain without a zone): %v", f.zone.Calls)
	}
	f.assertNoClaims(t, pointOwnerDomain)
}

// TestPointShippedButUnpromotedSaysDeploy is #2012 through the CLI door: an
// app with a shipped release and no channel is refused with the next step,
// not told nothing was shipped.
func TestPointShippedButUnpromotedSaysDeploy(t *testing.T) {
	f := newPurchaseFixture(t)
	f.boughtUnpointed(t)
	if _, err := f.st.CreateAppIn(f.acct.ID, "fresh", pointOwner(f), time.Now()); err != nil {
		t.Fatal(err)
	}
	m := release.Manifest{Schema: 1, App: "fresh", Version: "redirect1", Kind: "binary",
		BuiltAt: "2026-12-17T10:00:00Z", Artifacts: map[string]release.Artifact{"linux-amd64": {File: "fresh"}}}
	if err := release.Ship(context.Background(), f.rel, f.acct.Sqid, m,
		map[string][]byte{"linux-amd64": []byte("binary redirect1")}); err != nil {
		t.Fatal(err)
	}
	owner := cliToken(t, f.consoleFixture, pointOwner(f), "point-owner")
	status, b := buyRequest(t, f, http.MethodPost, "/api/cli/apps/"+f.acct.Sqid+"/fresh/domains/point", owner, `{"domain":"shop.com"}`)
	if status != http.StatusUnprocessableEntity || !strings.Contains(b, attachNothingDeployed) {
		t.Fatalf("point = %d %s, want 422 %q", status, b, attachNothingDeployed)
	}
}

// TestDomainListHostedZoneHasNothingToCreate is #2012: a domain bought here,
// its zone hosted here and pointed at an app, lists its apex and www with
// no records to create and a detail that says the platform set them, through
// the CLI's list door. A domain whose DNS is the member's keeps its records.
func TestDomainListHostedZoneHasNothingToCreate(t *testing.T) {
	type item struct {
		Host     string            `json:"host"`
		State    string            `json:"state"`
		Detail   string            `json:"detail"`
		Guidance string            `json:"guidance"`
		CNAME    string            `json:"cname_target"`
		Records  []json.RawMessage `json:"records"`
	}
	list := func(t *testing.T, f *purchaseFixture, owner string) map[string]item {
		t.Helper()
		status, b := buyRequest(t, f, http.MethodGet, "/api/cli/apps/"+f.acct.Sqid+"/kass/domains", owner, "")
		if status != http.StatusOK {
			t.Fatalf("list: %d %s", status, b)
		}
		var res struct {
			Domains []item `json:"domains"`
		}
		if err := json.Unmarshal([]byte(b), &res); err != nil {
			t.Fatal(err)
		}
		out := map[string]item{}
		for _, d := range res.Domains {
			out[d.Host] = d
		}
		return out
	}
	for _, tc := range []struct {
		name   string
		proof  bool
		state  string
		detail string
	}{
		{"pointed", false, StateChecking, hostedStateDetail(StateChecking, "shop.com", "kass")},
		{"proof not visible yet", true, StateUnverified, hostedStateDetail(StateUnverified, "shop.com", "kass")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPurchaseFixture(t)
			f.srv.cfg.DomainProof = tc.proof
			f.srv.lookupTXT = txtForPoint(f)
			p := f.boughtUnpointed(t)
			owner := cliToken(t, f.consoleFixture, pointOwner(f), "point-owner")
			status, b := buyRequest(t, f, http.MethodPost, "/api/cli/apps/"+f.acct.Sqid+"/kass/domains/point", owner, `{"domain":"shop.com"}`)
			if status != http.StatusOK {
				t.Fatalf("point: %d %s", status, b)
			}
			// The member's own domain, on the same app.
			if _, ref := f.srv.attachDomain(context.Background(), testSigninHold(f.srv), f.acct, "kass", "other.org", "", "", pointOwner(f)); ref != nil {
				t.Fatalf("attach other.org: %+v", ref)
			}
			got := list(t, f, owner)
			for _, host := range []string{p.Domain, "www." + p.Domain} {
				d, ok := got[host]
				if !ok {
					t.Fatalf("%s missing from %+v", host, got)
				}
				if !strings.Contains(d.Detail, "carlos domains point shop.com --app kass sets") {
					t.Errorf("%s: the point command must name the claim's app: %q", host, d.Detail)
				}
				if d.State != tc.state || d.Detail != tc.detail {
					t.Errorf("%s: state %q detail %q, want %q %q", host, d.State, d.Detail, tc.state, tc.detail)
				}
				if d.Guidance != "" || d.CNAME != "" || len(d.Records) != 0 {
					t.Errorf("%s: a zone hosted here has nothing to create, got guidance %q cname %q records %s", host, d.Guidance, d.CNAME, d.Records)
				}
			}
			mine := got["other.org"]
			if mine.Guidance == "" || len(mine.Records) == 0 || strings.Contains(mine.Detail, "We host the DNS") {
				t.Errorf("other.org: the member's own DNS keeps its advice, got %+v", mine)
			}
		})
	}
}

// TestDomainListHostedZoneNotPointedNamesPoint is Astra round 1's P1b: a
// domain bought with no app has a zone here with no records in it, and an
// address attached to it directly (not pointed) must not be told its
// records, or its proof, were set. It is told the point command that sets
// them.
func TestDomainListHostedZoneNotPointedNamesPoint(t *testing.T) {
	f := newPurchaseFixture(t)
	f.srv.cfg.DomainProof = true
	f.srv.lookupTXT = txtForPoint(f)
	p := f.boughtUnpointed(t)
	if _, ref := f.srv.attachDomain(context.Background(), testSigninHold(f.srv), f.acct, "kass", p.Domain, "", "", pointOwner(f)); ref != nil {
		t.Fatalf("attach: %+v", ref)
	}
	f.assertUnpointed(t, p.Domain) // the platform wrote nothing
	owner := cliToken(t, f.consoleFixture, pointOwner(f), "point-owner")
	status, b := buyRequest(t, f, http.MethodGet, "/api/cli/apps/"+f.acct.Sqid+"/kass/domains", owner, "")
	if status != http.StatusOK {
		t.Fatalf("list: %d %s", status, b)
	}
	var res struct {
		Domains []struct {
			Host, State, Detail, Guidance string
			Records                       []json.RawMessage
		} `json:"domains"`
	}
	if err := json.Unmarshal([]byte(b), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Domains) != 1 || res.Domains[0].Host != p.Domain {
		t.Fatalf("domains: %+v", res.Domains)
	}
	d := res.Domains[0]
	if d.State != StateUnverified || !strings.Contains(d.Detail, "carlos domains point shop.com --app kass ") ||
		strings.Contains(d.Detail, "set the") || strings.Contains(d.Detail, "we set") {
		t.Fatalf("detail must name the point command, never say the records were set: %+v", d)
	}
	if d.Guidance != "" || len(d.Records) != 0 {
		t.Fatalf("nothing to create in a zone hosted here: %+v", d)
	}
}

// TestZoneHostedHereOnlyForThisAccountsZoneApexAndWWW is Astra round 1's
// P2b and P2c: only the apex and www of a domain this claim's account
// registered here with a zone here count, the registrable domain decides
// which name is the apex, and a wildcard keeps its delegation record.
func TestZoneHostedHereOnlyForThisAccountsZoneApexAndWWW(t *testing.T) {
	f := newPurchaseFixture(t)
	ctx := context.Background()
	p := f.boughtUnpointed(t)
	if err := f.st.CreateAccount(990001, "zhother", "Other", "other@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	other, err := f.st.AccountBySqid("zhother")
	if err != nil || other == nil {
		t.Fatalf("other account: %+v %v", other, err)
	}
	for _, r := range []DomainRegistration{
		{Domain: "theirs.com", AccountID: other.ID, RegistrarID: "reg-theirs", ZoneID: "zone-theirs"},
		{Domain: "moved.com", AccountID: f.acct.ID, RegistrarID: "reg-moved", ZoneID: ""},
		{Domain: "www.com", AccountID: f.acct.ID, RegistrarID: "reg-www", ZoneID: "zone-www"},
	} {
		r.Expires, r.Registrant = time.Now().AddDate(1, 0, 0), purchaseContact()
		if err := f.st.AddDomainRegistration(r); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		host, domain string
		hosted       bool
	}{
		{p.Domain, p.Domain, true},
		{"www." + p.Domain, p.Domain, true},
		{"WWW.Shop.com.", p.Domain, true},
		{"blog." + p.Domain, "", false},     // an ordinary subdomain: not in the managed set
		{"www.blog." + p.Domain, "", false}, // nor www of one
		{"theirs.com", "", false},           // another account's registration
		{"moved.com", "", false},            // moved in, DNS hosted elsewhere
		{"www.com", "www.com", true},        // a registrable www.<suffix> is an apex
		{"www.www.com", "www.com", true},    // and its www
		{"never.com", "", false},            // registered nowhere
	} {
		domain, hosted := f.srv.zoneHostedHere(ctx, domains.Claim{Host: c.host, Account: f.acct.Sqid})
		if hosted != c.hosted || domain != c.domain {
			t.Errorf("zoneHostedHere(%s) = %q %v, want %q %v", c.host, domain, hosted, c.domain, c.hosted)
		}
		item := f.srv.domainItem(ctx, domains.Claim{Host: c.host, Account: f.acct.Sqid, App: "kass"}, nil, nil, f.srv.dnsTargets(ctx), time.Now(), false)
		if c.hosted == (len(item.Records) != 0) {
			t.Errorf("%s: hosted %v but records %+v", c.host, c.hosted, item.Records)
		}
	}

	// A wildcard keeps its _acme-challenge delegation: the managed set does
	// not write it.
	f.srv.delegationZone = "acme.carloku.test"
	item := f.srv.domainItem(ctx, domains.Claim{Host: p.Domain, Account: f.acct.Sqid, App: "kass", Wildcard: true}, nil, nil, f.srv.dnsTargets(ctx), time.Now(), false)
	want := delegationRecords(p.Domain, true, "acme.carloku.test")
	if len(want) != 1 || !reflect.DeepEqual(item.Records, want) || item.Guidance != "" {
		t.Fatalf("wildcard on a hosted apex: records %+v guidance %q, want only %+v", item.Records, item.Guidance, want)
	}
}
