package console

// Account subdomains, Task 5 (spec docs/superpowers/specs/
// 2026-11-11-account-subdomains-design.md §4.2 and §4.5, Paul's choice B):
// the label directly under the apps domain is platform-owned. A new host two
// or more labels under it, or a one-label host whose claim gains coverage
// below it, may only be created under the creator's own sqid or a name it
// holds, at every console door. Hosts and claims an account already holds
// keep working.
//
// The fixture account is the ops account (fx.sqid, bab); bdq and bcd are the
// other accounts.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
)

const (
	nsApps  = "oncarlos.com"
	nsActor = "owner@example.com"
)

// nsShopFixture is the base console with app shop in the fixture account
// (bab, the ops account), the apps domain oncarlos.com, a member
// owner@example.com and an operator ops@example.com (an owner of the ops
// account, so the platform door admits it), each with a CLI token. Neutral
// names throughout, for the doors the attach fixture cannot reach.
func nsShopFixture(t *testing.T, code string) (fx *consoleFixture, member, operator string) {
	t.Helper()
	fx = newConsoleFixture(t)
	fx.srv.cfg.AppsDomain = nsApps
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", nsActor, now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(OpsAccountID, nsActor, RoleMember, now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(OpsAccountID, "ops@example.com", RoleOwner, now); err != nil {
		t.Fatal(err)
	}
	return fx, cliToken(t, fx, nsActor, code), cliToken(t, fx, "ops@example.com", code+"-ops")
}

// nsAttacher is a publish-role credential for shop, minted by an owner: a
// caller the CLI domain doors admit (they are owner-only, security hunt
// H4-M7) that is no platform operator, as every owner of the ops account
// is. The namespace refusals below exempt no operator either way.
func nsAttacher(t *testing.T, fx *consoleFixture) string {
	t.Helper()
	ownerMintsServices(t, fx)
	return serviceToken(t, fx.st, OpsAccountID, "ns-attacher", "shop", svcrole.Publish)
}

// nsNobodysCopy is the create refusal for a label no account holds, under
// the apps domain: team and www can never be names (team is a short
// sqid-shaped word, www is reserved), so they get the answer that says to
// use the account's own label or a custom domain; any other label gets the
// one that says to have it assigned.
func nsNobodysCopy(label string) string {
	switch label {
	case "team", "www":
		return fmt.Sprintf(subdomainCreateUnassignableCopy, label+"."+nsApps)
	}
	return fmt.Sprintf(subdomainCreateUnassignedCopy, label+"."+nsApps)
}

// nsShopManifest is shop's instance manifest on domain.
func nsShopManifest(domain string) provision.Manifest {
	return provision.Manifest{Schema: 1, App: "shop", Domain: domain, Channel: "stable", Regions: []string{"ie"}}
}

// nsShopRoute is shop's platform address, the route the alias attaches name.
func nsShopRoute(fx *consoleFixture) string { return "shop." + fx.sqid + "." + nsApps }

// nsAccount creates the account whose sqid is Sqid(id), with its bucket
// manifest, so the record walk knows it too.
func nsAccount(t *testing.T, fx *consoleFixture, id int64, sqid string) {
	t.Helper()
	if domains.Sqid(id) != sqid {
		t.Fatalf("Sqid(%d) = %s, not %s", id, domains.Sqid(id), sqid)
	}
	if err := fx.st.CreateAccount(id, sqid, "Other "+sqid, sqid+"@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(domains.AccountManifest{ID: id, Sqid: sqid, Name: "Other " + sqid, CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	putFixtureObject(t, fx.rel, domains.AccountManifestKey(sqid), body)
}

// nsHold gives account the subdomain name, as the Task 6 door will.
func nsHold(t *testing.T, fx *consoleFixture, name, account string) {
	t.Helper()
	_, created, err := domains.AttachAccountNamespace(context.Background(), fx.rel, name, nsApps, account,
		time.Now().UTC().Format(time.RFC3339), "ops@example.com")
	if err != nil || !created {
		t.Fatalf("hold %s for %s: created %v, %v", name, account, created, err)
	}
}

// nsRelease takes the name back from account.
func nsRelease(t *testing.T, fx *consoleFixture, name, account string) {
	t.Helper()
	_, etag, err := fx.rel.Get(context.Background(), domains.ClaimKey(domains.NamespaceHost(name, nsApps)))
	if err != nil {
		t.Fatal(err)
	}
	removed, err := domains.DetachAccountNamespaceAt(context.Background(), fx.rel, name, nsApps, account, etag)
	if err != nil || !removed {
		t.Fatalf("release %s: removed %v, %v", name, removed, err)
	}
}

func nsView(t *testing.T, s *Server) namespaceView {
	t.Helper()
	v, err := s.loadNamespaces(context.Background())
	if err != nil {
		t.Fatalf("loadNamespaces: %v", err)
	}
	return v
}

func noClaim(t *testing.T, fx *consoleFixture, host string) {
	t.Helper()
	if _, err := domains.GetClaim(context.Background(), fx.rel, host); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a claim at %s (err %v); the door wrote one", host, err)
	}
}

// nsFaultStore fails one listing prefix and one key's reads. It embeds
// release.Store only, so the claim cache takes its plain List path.
type nsFaultStore struct {
	release.Store
	failList string
	failGet  string
}

func (s *nsFaultStore) List(ctx context.Context, prefix string) ([]string, error) {
	if s.failList != "" && prefix == s.failList {
		return nil, errors.New("nsFaultStore: listing refused")
	}
	return s.Store.List(ctx, prefix)
}

func (s *nsFaultStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if s.failGet != "" && key == s.failGet {
		return nil, "", errors.New("nsFaultStore: read refused")
	}
	return s.Store.Get(ctx, key)
}

// TestSubdomainRefusalRules: one row per §4.2 reason subdomainRefusal
// answers, and an allowed name. SubdomainRolledBack is the assignment
// door's own answer after its re-read (Task 6), not a rule.
func TestSubdomainRefusalRules(t *testing.T) {
	fx, _ := attachFixture(t)
	fx.srv.cfg.DenyDomains = []string{"monitor." + nsApps}
	ctx := context.Background()
	nsAccount(t, fx, 82, "bdq")
	nsAccount(t, fx, 49, "bcd")
	// Live and deleted accounts whose sqids are 7 letters: no name may be
	// either (rule 1).
	if err := fx.st.CreateAccount(7001, "bcdfghj", "Live", "live@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.CreateAccount(7002, "bcdfghk", "Gone", "gone@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.DeleteAccount(7002, time.Now()); err != nil {
		t.Fatal(err)
	}
	nsHold(t, fx, "harbour", "bcd")
	nsHold(t, fx, "pier", "bdq")
	// bcd has a host under marina; the fixture account has one too, which
	// is never another account's occupant.
	seedClaim(t, fx, domains.Claim{Schema: 1, Host: "blog.marina." + nsApps, Account: "bcd", App: "shop", CreatedAt: "2026-11-11T00:00:00Z"})
	seedClaim(t, fx, domains.Claim{Schema: 1, Host: "www.marina." + nsApps, Account: fx.sqid, App: "story", CreatedAt: "2026-11-11T00:00:00Z"})

	v := nsView(t, fx.srv)
	unread := v
	unread.unread = map[string]bool{"marketx": true}

	for _, c := range []struct {
		why, name, account string
		v                  namespaceView
		want               domains.SubdomainRefusal
		occupants          []occupant
	}{
		{"shape", "-harbour", "bdq", v, domains.SubdomainShape, nil},
		{"could become a sqid", "bcdf", "bdq", v, domains.SubdomainSqidShaped, nil},
		{"reserved label", "www", "bdq", v, domains.SubdomainReserved, nil},
		{"a live account's sqid", "bcdfghj", "bdq", v, domains.SubdomainHeld, nil},
		{"a deleted account's sqid", "bcdfghk", "bdq", v, domains.SubdomainHeld, nil},
		{"another account's name", "harbour", "bdq", v, domains.SubdomainHeld, nil},
		{"a name whose claim did not read", "marketx", "bdq", unread, domains.SubdomainUnreadable, nil},
		{"the deployment stands on it", "monitor", fx.sqid, v, domains.SubdomainInfrastructure, nil},
		{"the account has a name already", "lighthouse", "bdq", v, domains.SubdomainAccountHasOne, nil},
		{"another account lives there", "marina", fx.sqid, v, domains.SubdomainOccupied,
			[]occupant{{Host: "blog.marina." + nsApps, Account: "bcd", App: "shop", Source: occupantClaim}}},
		{"allowed", "lighthouse", fx.sqid, v, "", nil},
		{"the account's own name again", "pier", "bdq", v, "", nil},
	} {
		got, occ := fx.srv.subdomainRefusal(ctx, c.v, c.account, c.name)
		if got != c.want || !reflect.DeepEqual(occ, c.occupants) {
			t.Errorf("%s: subdomainRefusal(%s, %s) = %q %+v, want %q %+v", c.why, c.account, c.name, got, occ, c.want, c.occupants)
		}
	}
}

// TestSubdomainInfrastructure: rule 4 reads the reserved tier without the
// one synthetic apps-domain entry, the platform tier, and anything reserved,
// denied, console or demo at or below the name.
func TestSubdomainInfrastructure(t *testing.T) {
	for _, c := range []struct {
		why  string
		cfg  Config
		name string
		want bool
	}{
		{"the steering label", Config{}, "edge", true},
		{"an ordinary name", Config{}, "harbour", false},
		{"ReservePlatformDomains alone", Config{ReservePlatformDomains: true}, "harbour", false},
		{"a deny entry naming it", Config{DenyDomains: []string{"harbour." + nsApps}}, "harbour", true},
		{"a deny entry below it", Config{DenyDomains: []string{"admin.harbour." + nsApps}}, "harbour", true},
		{"a deny entry below another name", Config{DenyDomains: []string{"admin.harbour." + nsApps}}, "pier", false},
		{"the console host, reserve off", Config{Origin: "https://console." + nsApps}, "console", true},
		{"a redirect host below it", Config{RedirectHosts: []string{"old.console." + nsApps}}, "console", true},
		{"a deny entry naming the apps domain", Config{DenyDomains: []string{nsApps}}, "harbour", true},
		{"a deny entry naming the apps domain", Config{DenyDomains: []string{nsApps}}, "pier", true},
		{"the tunnel host below it", Config{TunnelHost: "hub.pier." + nsApps}, "pier", true},
		{"a configured steering host below it", Config{SteeringHost: "steer.pier." + nsApps}, "pier", true},
	} {
		cfg := c.cfg
		cfg.AppsDomain = nsApps
		s := &Server{cfg: cfg}
		if got := s.subdomainInfrastructure(c.name); got != c.want {
			t.Errorf("%s: subdomainInfrastructure(%s) = %v, want %v", c.why, c.name, got, c.want)
		}
	}
	// The demo domain at or below the name.
	s := &Server{cfg: Config{AppsDomain: nsApps}}
	s.cfg.Demo.Domain = "try.demo." + nsApps
	if !s.subdomainInfrastructure("demo") {
		t.Error("a demo domain under demo.<apps> does not refuse demo")
	}
	if s.subdomainInfrastructure("harbour") {
		t.Error("a demo domain elsewhere refuses harbour")
	}
}

// TestCreateUnderUnassignedLabelRefused (Review Focus 6): a self-hosted
// operator's account adds blog.team.<apps> where team is no one's subdomain:
// refused with the approved reason naming the fix. Once the account holds
// the label, the same attach goes through. A claim it already held under an
// unassigned label keeps working: re-attached, and changed.
//
// team is sqid-shaped (every letter is in the frozen alphabet, four
// letters) and no account has that sqid, so it is nobody's and gets the
// same answer as marina, which could never be a sqid. But team can never
// be a name either (§4.2 rule 2), so "once the account holds it" is shown
// with marina.
func TestCreateUnderUnassignedLabelRefused(t *testing.T) {
	fx, acct := attachFixture(t)
	shipVersion(t, fx, "story", "v1")
	seedChannel(t, fx, "story", "canary/live", "v1")
	ctx := context.Background()

	for _, label := range []string{"team", "marina"} {
		host := "blog." + label + "." + nsApps
		_, ref := fx.srv.attachDomain(ctx, testSigninHold(fx.srv), acct, "story", host, "", "", nsActor)
		if want := nsNobodysCopy(label); ref == nil || ref.Msg != want {
			t.Errorf("attach %s under an unassigned label = %+v, want %q", host, ref, want)
		}
		noClaim(t, fx, host)
	}

	host := "blog.marina." + nsApps
	nsHold(t, fx, "marina", fx.sqid)
	res, ref := fx.srv.attachDomain(ctx, testSigninHold(fx.srv), acct, "story", host, "", "", nsActor)
	if ref != nil || !res.FirstRoute {
		t.Fatalf("attach %s once marina is the account's = %+v %+v, want a first route", host, res, ref)
	}

	// dock is nobody's and could never be a sqid (firstRouteOutsideNamespace
	// refuses any first route under an unheld sqid-shaped label, as it did
	// before names). The account's existing first-route claim under it is
	// re-attached (declaring its record), and its existing alias converges.
	first := "x.dock." + nsApps
	seedClaim(t, fx, domains.Claim{Schema: 1, Host: first, Account: fx.sqid, App: "story", CreatedAt: "2026-11-11T00:00:00Z"})
	if res, ref := fx.srv.attachDomain(ctx, testSigninHold(fx.srv), acct, "story", first, "", "", nsActor); ref != nil || !res.FirstRoute {
		t.Errorf("re-attach of the account's own %s = %+v %+v, want its first route", first, res, ref)
	}
	alias := "y.dock." + nsApps
	seedClaim(t, fx, domains.Claim{Schema: 1, Host: alias, Account: fx.sqid, App: "story", Route: "old.story.example.com", CreatedAt: "2026-11-11T00:00:00Z"})
	ready := "story." + fx.sqid + "." + nsApps
	fx.srv.cfg.Registry = attachRegistry(t, registry.Route{Host: ready, Kind: "static", App: "story", Account: fx.sqid, Channel: "canary/live", Status: "ready"})
	if _, ref := fx.srv.attachDomain(ctx, testSigninHold(fx.srv), acct, "story", alias, "", "", nsActor); ref != nil {
		t.Errorf("re-pointing the account's own %s = %+v, want it changed", alias, ref)
	}
	if c, err := domains.GetClaim(ctx, fx.rel, alias); err != nil || c.Route != ready {
		t.Errorf("claim %s = %+v, %v; want it pointing at %s", alias, c, err, ready)
	}
	// A new host beside them is still refused.
	if _, ref := fx.srv.attachDomain(ctx, testSigninHold(fx.srv), acct, "story", "z.dock."+nsApps, "", "", nsActor); ref == nil {
		t.Error("a new host under dock was accepted")
	}
	noClaim(t, fx, "z.dock."+nsApps)
}

// TestCreateUnderOtherAccountsNameRefused: while bdq holds harbour, every
// console door refuses the fixture account x.harbour.<apps>, the operator's
// platform door included. Doors that already refused another account's
// sqid keep their text; instance create, which did not, answers with the
// approved other-account copy.
func TestCreateUnderOtherAccountsNameRefused(t *testing.T) {
	fx, member, operator := nsShopFixture(t, "code-ns-other")
	attacher := nsAttacher(t, fx)
	route := nsShopRoute(fx)
	nsAccount(t, fx, 82, "bdq")
	nsHold(t, fx, "harbour", "bdq")
	enableInstances(t, fx, "shop", nsShopManifest("shop.example.com"))
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	host := "x.harbour." + nsApps

	// The browser form's core, and the first-route core.
	if _, ref := fx.srv.attachDomain(ctx, testSigninHold(fx.srv), acct, "shop", host, "", "", nsActor); ref == nil || ref.Msg != "that hostname is platform-managed" {
		t.Errorf("attach core = %+v, want the platform-managed refusal", ref)
	}
	if _, ref := fx.srv.attachDomain(ctx, testSigninHold(fx.srv), acct, "shop", host, "static", "", nsActor); ref == nil {
		t.Error("first-route core accepted")
	}
	u := domainsURL(fx, "bab", "shop")
	for _, c := range []struct {
		door, token, body string
		want              int
	}{
		{"API alias", attacher, attachBody(host, route), http.StatusBadRequest},
		{"API first route", attacher, attachBodyKind(host, "", "static", ""), http.StatusBadRequest},
		{"API wildcard and catchall", attacher, `{"host":"` + host + `","route":"` + route + `","wildcard":true,"catchall":true}`, http.StatusBadRequest},
		{"platform door", operator, platformAttachBody(host, route), http.StatusBadRequest},
		{"one-label platform door", operator, platformAttachBody("harbour."+nsApps, route), http.StatusBadRequest},
		{"instance catch-all on the name", operator, `{"host":"*.harbour.` + nsApps + `"}`, http.StatusBadRequest},
		{"instance catch-all under the name", operator, `{"host":"*.` + host + `"}`, http.StatusBadRequest},
	} {
		if code, _, out := rawReq(t, http.MethodPost, u, c.token, c.body); code != c.want {
			t.Errorf("%s = %d %s, want %d", c.door, code, out, c.want)
		}
	}

	// Instance create: the host's own label decides.
	enableInstances(t, fx, "shop", nsShopManifest("harbour."+nsApps))
	code, _, out := rawReq(t, http.MethodPost, instancesURL(fx, "bab", "shop"), member, `{"host":"`+host+`","region":"ie"}`)
	if want := fmt.Sprintf(subdomainCreateOtherAccountCopy, "harbour."+nsApps); code != http.StatusUnprocessableEntity || cutoverErrorOf(out) != want {
		t.Errorf("instance create = %d %s, want 422 %q", code, out, want)
	}
	if _, _, err := fx.rel.Get(ctx, provision.RecordKey(fx.sqid, "shop", host)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a record at %s (err %v)", host, err)
	}
	for _, h := range []string{host, "harbour." + nsApps, "*.x.harbour." + nsApps} {
		noClaim(t, fx, h)
	}
	if c, err := domains.GetClaim(ctx, fx.rel, "*.harbour."+nsApps); err != nil || !c.AccountNamespace || c.Account != "bdq" {
		t.Errorf("the namespace claim = %+v, %v; want bdq's, untouched", c, err)
	}
}

// TestPlacementsUnderOtherAccountsNameRefused: the regional placements door,
// the remaining door of TestCreateUnderOtherAccountsNameRefused, and an
// unassigned label at the same door.
func TestPlacementsUnderOtherAccountsNameRefused(t *testing.T) {
	w := newRegionalWorld(t, "code-ns-placements")
	w.fx.srv.cfg.AppsDomain = nsApps
	nsAccount(t, w.fx, 82, "bdq")
	nsHold(t, w.fx, "harbour", "bdq")
	host := "x.harbour." + nsApps
	if code, out := w.put(t, host, rdBoth()); code != http.StatusBadRequest {
		t.Errorf("placements under bdq's name = %d %s, want 400", code, out)
	}
	noClaim(t, w.fx, host)
	unassigned := "x.team." + nsApps
	code, out := w.put(t, unassigned, rdBoth())
	if want := nsNobodysCopy("team"); code != http.StatusUnprocessableEntity || cutoverErrorOf(out) != want {
		t.Errorf("placements under an unassigned label = %d %s, want 422 %q", code, out, want)
	}
	noClaim(t, w.fx, unassigned)
	// A one-label regional claim with a catch-all covers names below it.
	yes := true
	body := rdBoth()
	body.Wildcard, body.Catchall = &yes, &yes
	if code, out := w.put(t, "team."+nsApps, body); code != http.StatusUnprocessableEntity {
		t.Errorf("a regional catch-all on team.<apps> = %d %s, want 422", code, out)
	}
	noClaim(t, w.fx, "team."+nsApps)
}

// TestCatchallUnderUnassignedLabelRefused: a catch-all on L.<apps> serves
// every name below it, so it is a create under L: Wildcard and Catchall in
// one attach, an instance catch-all on *.L.<apps>, and an existing claim's
// false-to-true Catchall are all refused while L is not the account's.
// Re-attaching the existing claim unchanged passes. team (sqid-shaped, so
// never a name) and marina are both nobody's; marina is then given to the
// account, and its catch-all goes through.
func TestCatchallUnderUnassignedLabelRefused(t *testing.T) {
	fx, _, operator := nsShopFixture(t, "code-ns-catchall")
	attacher := nsAttacher(t, fx)
	route := nsShopRoute(fx)
	enableInstances(t, fx, "shop", nsShopManifest("shop.example.com"))
	ctx := context.Background()
	u := domainsURL(fx, "bab", "shop")

	for _, label := range []string{"team", "marina"} {
		parent := label + "." + nsApps
		unassigned := nsNobodysCopy(label)
		code, _, out := rawReq(t, http.MethodPost, u, attacher, `{"host":"`+parent+`","route":"`+route+`","wildcard":true,"catchall":true}`)
		if code != http.StatusUnprocessableEntity || cutoverErrorOf(out) != unassigned {
			t.Errorf("wildcard and catchall on %s = %d %s, want 422 %q", parent, code, out, unassigned)
		}
		noClaim(t, fx, parent)
		// An instance catch-all is a person's act: the operator, an owner.
		code, _, out = rawReq(t, http.MethodPost, u, operator, `{"host":"*.`+parent+`"}`)
		if code != http.StatusUnprocessableEntity || cutoverErrorOf(out) != unassigned {
			t.Errorf("instance catch-all on *.%s = %d %s, want 422 %q", parent, code, out, unassigned)
		}
		noClaim(t, fx, "*."+parent)
	}

	// The account's existing claim on marina.<apps>, wildcard on, catchall
	// off.
	parent := "marina." + nsApps
	unassigned := fmt.Sprintf(subdomainCreateUnassignedCopy, parent)
	seedClaim(t, fx, domains.Claim{Schema: 1, Host: parent, Account: fx.sqid, App: "shop", Route: route, CreatedAt: "2026-11-11T00:00:00Z"})
	if _, err := domains.SetClaimCapabilities(ctx, fx.rel, parent, fx.sqid, "shop", true, false); err != nil {
		t.Fatal(err)
	}
	code, _, out := rawReq(t, http.MethodPost, u, attacher, `{"host":"`+parent+`","route":"`+route+`","catchall":true}`)
	if code != http.StatusUnprocessableEntity || cutoverErrorOf(out) != unassigned {
		t.Errorf("catchall on the existing %s = %d %s, want 422 %q", parent, code, out, unassigned)
	}
	for _, body := range []string{
		`{"host":"` + parent + `","route":"` + route + `","wildcard":true}`,
		`{"host":"` + parent + `","route":"` + route + `"}`,
	} {
		if code, _, out := rawReq(t, http.MethodPost, u, attacher, body); code != http.StatusOK {
			t.Errorf("re-attach unchanged %s = %d %s, want 200", body, code, out)
		}
	}
	if c, err := domains.GetClaim(ctx, fx.rel, parent); err != nil || !c.Wildcard || c.Catchall {
		t.Errorf("claim %s = %+v, %v; want wildcard on, catchall off", parent, c, err)
	}

	// The capability door's own check, under regionalMu, on the claim it
	// reads there.
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	rec := httptest.NewRecorder()
	if fx.srv.setDomainCapabilities(rec, httptest.NewRequest(http.MethodPost, "/", nil), ctx, nsView(t, fx.srv), acct, "shop",
		Principal{Kind: PrincipalUser, Address: nsActor}, parent, nil, &yes) {
		t.Error("setDomainCapabilities turned the catch-all on under an unassigned label")
	}
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("setDomainCapabilities answered %d %s, want 422", rec.Code, rec.Body)
	}

	// Once marina is the account's, the catch-all is its to turn on.
	nsHold(t, fx, "marina", fx.sqid)
	if code, _, out := rawReq(t, http.MethodPost, u, attacher, `{"host":"`+parent+`","route":"`+route+`","catchall":true}`); code != http.StatusOK {
		t.Errorf("catchall once marina is the account's = %d %s, want 200", code, out)
	}
	if c, err := domains.GetClaim(ctx, fx.rel, parent); err != nil || !c.Catchall {
		t.Errorf("claim %s = %+v, %v; want catchall on", parent, c, err)
	}
}

// TestDoorRefusesWhenNamespacesUnreadable: a namespace listing that fails
// refuses every attach under the apps domain with the retryable answer, the
// account's own sqid included, and leaves other hosts alone. A one-label
// host on another account's name is refused.
func TestDoorRefusesWhenNamespacesUnreadable(t *testing.T) {
	fx, acct := attachFixture(t)
	shipVersion(t, fx, "story", "v1")
	seedChannel(t, fx, "story", "canary/live", "v1")
	ctx := context.Background()
	nsAccount(t, fx, 49, "bcd")
	nsHold(t, fx, "harbour", "bcd")

	if _, ref := fx.srv.attachDomain(ctx, testSigninHold(fx.srv), acct, "story", "harbour."+nsApps, "", "", nsActor); ref == nil {
		t.Error("a one-label attach of bcd's harbour was accepted")
	}
	noClaim(t, fx, "harbour."+nsApps)

	fx.srv.cfg.Releases = &nsFaultStore{Store: fx.rel, failList: domains.ClaimsPrefix}
	fx.srv.claims.Reset()
	own := "blog." + fx.sqid + "." + nsApps
	_, ref := fx.srv.attachDomain(ctx, testSigninHold(fx.srv), acct, "story", own, "", "", nsActor)
	if want := fmt.Sprintf(subdomainCreateUnreadableCopy, fx.sqid+"."+nsApps); ref == nil || ref.Msg != want || ref.Status != http.StatusBadGateway {
		t.Errorf("attach %s with the listing down = %+v, want 502 %q", own, ref, want)
	}
	noClaim(t, fx, own)
	if _, err := fx.srv.loadNamespaces(ctx); err == nil {
		t.Error("loadNamespaces answered with the listing down")
	}
	// A host outside the apps domain needs no namespace and still attaches.
	if _, ref := fx.srv.attachDomain(ctx, testSigninHold(fx.srv), acct, "story", "story.example.com", "", "", nsActor); ref != nil {
		t.Errorf("attach outside the apps domain with the listing down = %+v, want it attached", ref)
	}
}

// TestInstanceCreateChecksHostLabel: instance create checks the host's own
// label, not the manifest domain's standing: an app whose manifest domain is
// team.<apps> (store-mode; no door assigns team, a sqid-shaped label) cannot
// create a.team.<apps>, one on marina.<apps> cannot create a.marina.<apps>
// until marina is the account's, and one pinned to another account's sqid
// cannot create there at all.
func TestInstanceCreateChecksHostLabel(t *testing.T) {
	fx, member, _ := nsShopFixture(t, "code-ns-instance")
	nsAccount(t, fx, 82, "bdq")
	m := nsShopManifest("")
	u := instancesURL(fx, "bab", "shop")
	for _, label := range []string{"team", "marina"} {
		m.Domain = label + "." + nsApps
		enableInstances(t, fx, "shop", m)
		code, _, out := rawReq(t, http.MethodPost, u, member, `{"host":"a.`+label+`.`+nsApps+`","region":"ie"}`)
		if want := nsNobodysCopy(label); code != http.StatusUnprocessableEntity || cutoverErrorOf(out) != want {
			t.Errorf("create a.%s = %d %s, want 422 %q", label, code, out, want)
		}
	}
	nsHold(t, fx, "marina", fx.sqid)
	if code, _, out := rawReq(t, http.MethodPost, u, member, `{"host":"a.marina.`+nsApps+`","region":"ie"}`); code != http.StatusCreated {
		t.Fatalf("create a.marina once marina is the account's = %d %s, want 201", code, out)
	}

	m.Domain = "bdq." + nsApps
	enableInstances(t, fx, "shop", m)
	code, _, out := rawReq(t, http.MethodPost, u, member, `{"host":"a.bdq.`+nsApps+`","region":"ie"}`)
	if want := fmt.Sprintf(subdomainCreateOtherAccountCopy, "bdq."+nsApps); code != http.StatusUnprocessableEntity || cutoverErrorOf(out) != want {
		t.Errorf("create a.bdq = %d %s, want 422 %q", code, out, want)
	}
}

// TestUnreadNamespaceRefusesEveryone: the namespace claim for marketx is
// listed but its body does not read. It counts as held by an unknown
// account: creating under marketx is refused for everyone, the one-label
// host too, and assigning marketx is refused, until the read succeeds.
func TestUnreadNamespaceRefusesEveryone(t *testing.T) {
	fx, acct := attachFixture(t)
	shipVersion(t, fx, "story", "v1")
	seedChannel(t, fx, "story", "canary/live", "v1")
	ctx := context.Background()
	nsAccount(t, fx, 82, "bdq")
	nsHold(t, fx, "marketx", "bdq")
	fx.srv.cfg.Releases = &nsFaultStore{Store: fx.rel, failGet: domains.ClaimKey(domains.NamespaceHost("marketx", nsApps))}
	fx.srv.claims.Reset()

	v := nsView(t, fx.srv)
	if owner, known := v.labelOwner("marketx"); known || owner != "" {
		t.Errorf("labelOwner(marketx) = %q, %v; want unknown", owner, known)
	}
	for _, account := range []string{fx.sqid, "bdq", "bcd"} {
		if !fx.srv.createRefusal(v, "x.marketx."+nsApps, account, createNewHost) {
			t.Errorf("createRefusal admits %s under the unread marketx", account)
		}
	}
	want := fmt.Sprintf(subdomainCreateUnreadableCopy, "marketx."+nsApps)
	for _, host := range []string{"x.marketx." + nsApps, "marketx." + nsApps} {
		if _, ref := fx.srv.attachDomain(ctx, testSigninHold(fx.srv), acct, "story", host, "", "", nsActor); ref == nil || ref.Msg != want {
			t.Errorf("attach %s = %+v, want %q", host, ref, want)
		}
		noClaim(t, fx, host)
	}
	if got, _ := fx.srv.subdomainRefusal(ctx, v, "bcd", "marketx"); got != domains.SubdomainUnreadable {
		t.Errorf("assigning marketx = %q, want %q", got, domains.SubdomainUnreadable)
	}
	// Other labels are untouched.
	if _, ref := fx.srv.attachDomain(ctx, testSigninHold(fx.srv), acct, "story", "blog."+fx.sqid+"."+nsApps, "", "", nsActor); ref != nil {
		t.Errorf("attach under the account's own sqid = %+v, want it attached", ref)
	}
}

// TestSubdomainOccupiedByUnmaterializedRecord: bcd's record at
// shop.harbour.<apps> has no claim and no route, and still occupies the
// name. A record walk that fails is unreadable, never an empty walk.
func TestSubdomainOccupiedByUnmaterializedRecord(t *testing.T) {
	fx, _ := attachFixture(t)
	ctx := context.Background()
	nsAccount(t, fx, 82, "bdq")
	nsAccount(t, fx, 49, "bcd")
	host := "shop.harbour." + nsApps
	if err := provision.CreateRecord(ctx, fx.rel, provision.Record{Schema: 1, Host: host, Slug: "shop", App: "shop",
		Account: "bcd", Channel: "stable", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	noClaim(t, fx, host)

	got, occ := fx.srv.subdomainRefusal(ctx, nsView(t, fx.srv), "bdq", "harbour")
	want := []occupant{{Host: host, Account: "bcd", App: "shop", Source: occupantRecord}}
	if got != domains.SubdomainOccupied || !reflect.DeepEqual(occ, want) {
		t.Errorf("assigning harbour = %q %+v, want %q %+v", got, occ, domains.SubdomainOccupied, want)
	}

	fx.srv.cfg.Releases = &nsFaultStore{Store: fx.rel, failList: "accounts/"}
	if got, occ := fx.srv.subdomainRefusal(ctx, nsView(t, fx.srv), "bdq", "harbour"); got != domains.SubdomainUnreadable {
		t.Errorf("assigning harbour with the record walk down = %q %+v, want %q", got, occ, domains.SubdomainUnreadable)
	}
}

// TestSubdomainOccupiedByPendingAllocation: a create stopped after its
// allocation and before its record write (the allocation stored, no record)
// occupies the name; recovery then writes the record without a door, and
// the name stays refused.
func TestSubdomainOccupiedByPendingAllocation(t *testing.T) {
	l := newLtOn(t)
	srv := l.fx.srv
	srv.cfg.AppsDomain = nsApps
	nsAccount(t, l.fx, 82, "bdq")
	ctx := context.Background()
	host := "shop.harbour." + nsApps
	key := recKey(ltApp, host)

	l.bucket.setHook(failNth("put", key, 1, true))
	life, err := l.fx.st.AppLife(OpsAccountID, ltApp)
	if err != nil || life == nil {
		t.Fatalf("app life %+v, %v", life, err)
	}
	rec := provision.Record{Schema: 1, Host: host, Slug: "shop", App: ltApp, Account: "bab", Channel: "stable", CreatedAt: time.Now().UTC()}
	if _, err := srv.createRecordWithLifetime(onCtx(t, srv), testSigninHold(srv), rec, life.Lifetime); err == nil {
		t.Fatal("the create wrote its record through a failing bucket")
	}
	if _, _, err := l.fx.rel.Get(ctx, key); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a record at %s (err %v); want the allocation alone", host, err)
	}
	if pending, err := l.fx.st.PendingAllocationsUnder("harbour." + nsApps); err != nil || len(pending) != 1 {
		t.Fatalf("pending allocations under harbour = %+v, %v; want one", pending, err)
	}
	got, occ := srv.subdomainRefusal(ctx, nsView(t, srv), "bdq", "harbour")
	want := []occupant{{Host: host, Account: "bab", App: ltApp, Source: occupantAllocation}}
	if got != domains.SubdomainOccupied || !reflect.DeepEqual(occ, want) {
		t.Errorf("assigning harbour over the allocation = %q %+v, want %q %+v", got, occ, domains.SubdomainOccupied, want)
	}

	l.bucket.setHook(nil)
	recoverOn(t, srv)
	if _, _, err := l.fx.rel.Get(ctx, key); err != nil {
		t.Fatalf("recovery did not write the record: %v", err)
	}
	got, occ = srv.subdomainRefusal(ctx, nsView(t, srv), "bdq", "harbour")
	want = []occupant{{Host: host, Account: "bab", App: ltApp, Source: occupantRecord}}
	if got != domains.SubdomainOccupied || !reflect.DeepEqual(occ, want) {
		t.Errorf("assigning harbour after recovery = %q %+v, want %q %+v", got, occ, domains.SubdomainOccupied, want)
	}
}

// TestPendingAllocationsUnder: pending allocations at or under the suffix,
// nothing that only ends in its letters, and nothing settled.
func TestPendingAllocationsUnder(t *testing.T) {
	s := openTestStore(t)
	for i, h := range []string{"harbour." + nsApps, "shop.harbour." + nsApps, "a.b.harbour." + nsApps, "xharbour." + nsApps, "shop.pier." + nsApps, "done.harbour." + nsApps} {
		if err := s.BeginAllocation(testAllocation(fmt.Sprintf("op-%d", i), h, 1)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetAllocationState("op-5", lifetimeCommitted); err != nil {
		t.Fatal(err)
	}
	got, err := s.PendingAllocationsUnder("harbour." + nsApps)
	if err != nil {
		t.Fatal(err)
	}
	var hosts []string
	for _, a := range got {
		hosts = append(hosts, a.Host)
	}
	if want := []string{"harbour." + nsApps, "shop.harbour." + nsApps, "a.b.harbour." + nsApps}; !reflect.DeepEqual(hosts, want) {
		t.Errorf("PendingAllocationsUnder = %v, want %v", hosts, want)
	}
	if got, err := s.PendingAllocationsUnder(""); err == nil {
		t.Errorf("an empty suffix = %+v, nil; want an error", got)
	}
}

// TestRemovedNameStopsProtecting: once bdq's harbour is removed, nothing
// about it protects harbour any more. The one-label harbour.<apps> attaches
// like any name, and a host under harbour gets the unassigned answer, not
// the other-account one.
func TestRemovedNameStopsProtecting(t *testing.T) {
	fx, acct := attachFixture(t)
	shipVersion(t, fx, "story", "v1")
	seedChannel(t, fx, "story", "canary/live", "v1")
	ctx := context.Background()
	nsAccount(t, fx, 82, "bdq")
	nsHold(t, fx, "harbour", "bdq")

	if got := fx.srv.domainHostPolicy(nsView(t, fx.srv), "x.harbour."+nsApps, fx.sqid); got != hostReserved {
		t.Errorf("policy under bdq's harbour = %v, want reserved", got)
	}
	if _, ref := fx.srv.attachDomain(ctx, testSigninHold(fx.srv), acct, "story", "harbour."+nsApps, "", "", nsActor); ref == nil {
		t.Error("harbour.<apps> attached while bdq holds harbour")
	}

	nsRelease(t, fx, "harbour", "bdq")
	if got := fx.srv.domainHostPolicy(nsView(t, fx.srv), "x.harbour."+nsApps, fx.sqid); got != hostOpen {
		t.Errorf("policy under the removed harbour = %v, want open", got)
	}
	if _, ref := fx.srv.attachDomain(ctx, testSigninHold(fx.srv), acct, "story", "harbour."+nsApps, "", "", nsActor); ref != nil {
		t.Errorf("harbour.<apps> after removal = %+v, want it attached", ref)
	}
	_, ref := fx.srv.attachDomain(ctx, testSigninHold(fx.srv), acct, "story", "x.harbour."+nsApps, "", "", nsActor)
	if want := fmt.Sprintf(subdomainCreateUnassignedCopy, "harbour."+nsApps); ref == nil || ref.Msg != want {
		t.Errorf("attach under the removed harbour = %+v, want %q", ref, want)
	}
}

// TestNamespaceClaimOnSqidLabelIgnored: no door writes a namespace claim for
// a label §4.2 refuses as a name, so one at *.bdq.<apps> (a direct bucket
// write by bcd) does not make bdq's sqid bcd's: bdq still creates under its
// own sqid and bcd still cannot.
func TestNamespaceClaimOnSqidLabelIgnored(t *testing.T) {
	fx, _ := attachFixture(t)
	nsAccount(t, fx, 82, "bdq")
	nsAccount(t, fx, 49, "bcd")
	nsHold(t, fx, "bdq", "bcd")
	v := nsView(t, fx.srv)
	if owner, known := v.labelOwner("bdq"); owner != "bdq" || !known {
		t.Errorf("labelOwner(bdq) = %q, %v; want bdq's own sqid", owner, known)
	}
	if fx.srv.createRefusal(v, "shop.bdq."+nsApps, "bdq", createNewHost) {
		t.Error("bdq refused under its own sqid")
	}
	if !fx.srv.createRefusal(v, "shop.bdq."+nsApps, "bcd", createNewHost) {
		t.Error("bcd admitted under bdq's sqid")
	}
	if _, ok := v.byAccount["bcd"]; ok {
		t.Error("bcd has a name from a claim on a sqid label")
	}
}

// nsDetachOnReadStore removes victim's claim the first time trigger is read:
// a concurrent detach landing between a door's namespace decision and its
// claim write. Every attach reads the instance catch-all key of host's
// parent (heldElsewhere) after that decision and before the write.
type nsDetachOnReadStore struct {
	release.Store
	trigger, victim string
	fired           bool
}

func (s *nsDetachOnReadStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.trigger && !s.fired {
		s.fired = true
		if err := s.Store.Delete(ctx, s.victim); err != nil {
			return nil, "", err
		}
	}
	return s.Store.Get(ctx, key)
}

// TestAttachExemptionHoldsThroughTheWrite (Task 5 round 1, I1): the
// account's own claim under an unassigned label admits a re-attach, and the
// claim write is held to the claim that decision read. Detached between the
// decision and the write, the attach is refused and writes nothing: no
// fresh claim, no record. Both branches: an alias converge and a first
// route.
func TestAttachExemptionHoldsThroughTheWrite(t *testing.T) {
	for _, branch := range []string{"alias", "first route"} {
		t.Run(branch, func(t *testing.T) {
			fx, acct := attachFixture(t)
			shipVersion(t, fx, "story", "v1")
			seedChannel(t, fx, "story", "canary/live", "v1")
			ctx := context.Background()
			host := "y.dock." + nsApps
			c := domains.Claim{Schema: 1, Host: host, Account: fx.sqid, App: "story", CreatedAt: "2026-11-11T00:00:00Z"}
			if branch == "alias" {
				fx.srv.cfg.Registry = attachRegistry(t, registry.Route{Host: "story." + fx.sqid + "." + nsApps, Kind: "static",
					App: "story", Account: fx.sqid, Channel: "canary/live", Status: "ready"})
				c.Route = "old.story.example.com"
			}
			seedClaim(t, fx, c)
			pause := &nsDetachOnReadStore{Store: fx.rel,
				trigger: domains.ClaimKey(domains.InstanceCatchallHost("dock." + nsApps)), victim: domains.ClaimKey(host)}
			fx.srv.cfg.Releases = pause
			_, ref := fx.srv.attachDomain(ctx, testSigninHold(fx.srv), acct, "story", host, "", "", nsActor)
			if !pause.fired {
				t.Fatal("the attach never reached the read between its decision and its write")
			}
			if want := nsNobodysCopy("dock"); ref == nil || ref.Msg != want {
				t.Errorf("attach after the claim was detached = %+v, want %q", ref, want)
			}
			noClaim(t, fx, host)
			if _, _, err := fx.rel.Get(ctx, provision.RecordKey(fx.sqid, "story", host)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("a record at %s (err %v)", host, err)
			}
		})
	}
}

// nsPutClaim writes c as stored, bypassing every writer's rules: a legacy
// claim, or one a direct bucket write left.
func nsPutClaim(t *testing.T, fx *consoleFixture, c domains.Claim) {
	t.Helper()
	body, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	putFixtureObject(t, fx.rel, domains.ClaimKey(c.Host), body)
}

// TestPendingCatchallClaimNotVerifiedUnderUnassignedLabel (round 1, I2): a
// legacy pending claim carrying Wildcard and Catchall serves nothing; a
// plain re-attach would verify it, and then it would serve every name below
// it. Under a label that is not the account's that is a create, refused,
// and the claim stays pending. A pending claim with no catch-all verifies
// as before.
func TestPendingCatchallClaimNotVerifiedUnderUnassignedLabel(t *testing.T) {
	fx, acct := attachFixture(t)
	shipVersion(t, fx, "story", "v1")
	seedChannel(t, fx, "story", "canary/live", "v1")
	ready := "story." + fx.sqid + "." + nsApps
	fx.srv.cfg.Registry = attachRegistry(t, registry.Route{Host: ready, Kind: "static", App: "story", Account: fx.sqid, Channel: "canary/live", Status: "ready"})
	ctx := context.Background()
	until := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	for _, host := range []string{"marina." + nsApps, "x.marina." + nsApps} {
		nsPutClaim(t, fx, domains.Claim{Schema: 1, Host: host, Account: fx.sqid, App: "story", Route: ready,
			CreatedAt: "2026-11-11T00:00:00Z", Wildcard: true, Catchall: true, Pending: true, PendingUntil: until})
		if _, ref := fx.srv.attachDomain(ctx, testSigninHold(fx.srv), acct, "story", host, "", "", nsActor); ref == nil || ref.Msg != nsNobodysCopy("marina") {
			t.Errorf("re-attach of the pending catch-all %s = %+v, want %q", host, ref, nsNobodysCopy("marina"))
		}
		if c, err := domains.GetClaim(ctx, fx.rel, host); err != nil || !c.Pending {
			t.Errorf("claim %s = %+v, %v; want it still pending", host, c, err)
		}
	}
	plain := "y.marina." + nsApps
	nsPutClaim(t, fx, domains.Claim{Schema: 1, Host: plain, Account: fx.sqid, App: "story", Route: ready,
		CreatedAt: "2026-11-11T00:00:00Z", Pending: true, PendingUntil: until})
	if _, ref := fx.srv.attachDomain(ctx, testSigninHold(fx.srv), acct, "story", plain, "", "", nsActor); ref != nil {
		t.Errorf("re-attach of a pending claim with no catch-all = %+v, want it verified", ref)
	}
	if c, err := domains.GetClaim(ctx, fx.rel, plain); err != nil || c.Pending {
		t.Errorf("claim %s = %+v, %v; want it verified", plain, c, err)
	}
}

// TestWildcardBesideLegacyCatchallRefused (round 1, I2): a legacy claim
// with Catchall on and Wildcard off serves nothing below it; turning
// Wildcard on would make it serve every name below it, so under a label
// that is not the account's it is refused, before any DNS gate, and the
// claim is unchanged.
func TestWildcardBesideLegacyCatchallRefused(t *testing.T) {
	fx, _, _ := nsShopFixture(t, "code-ns-wildcard")
	attacher := nsAttacher(t, fx)
	route := nsShopRoute(fx)
	ctx := context.Background()
	// The wildcard gate would pass: a delegation zone and the right CNAME
	// for every host. Only the namespace rule can refuse.
	lookups := 0
	fx.srv.delegationZone = "acme.example.net"
	fx.srv.lookupCNAME = func(_ context.Context, name string) (string, error) {
		lookups++
		return name + ".acme.example.net.", nil
	}
	u := domainsURL(fx, "bab", "shop")
	for _, host := range []string{"marina." + nsApps, "x.marina." + nsApps} {
		nsPutClaim(t, fx, domains.Claim{Schema: 1, Host: host, Account: fx.sqid, App: "shop", Route: route,
			CreatedAt: "2026-11-11T00:00:00Z", Catchall: true})
		code, _, out := rawReq(t, http.MethodPost, u, attacher, `{"host":"`+host+`","route":"`+route+`","wildcard":true}`)
		if want := nsNobodysCopy("marina"); code != http.StatusUnprocessableEntity || cutoverErrorOf(out) != want {
			t.Errorf("wildcard on beside the legacy catch-all %s = %d %s, want 422 %q", host, code, out, want)
		}
		if c, err := domains.GetClaim(ctx, fx.rel, host); err != nil || c.Wildcard || !c.Catchall {
			t.Errorf("claim %s = %+v, %v; want it unchanged", host, c, err)
		}
	}
	if lookups != 0 {
		t.Errorf("CNAME lookups = %d; the refusal comes before the wildcard gate", lookups)
	}
}

// TestInstanceCreateOneLabelOtherAccountRefused (round 1, Fable minor 1): an
// app whose manifest is pinned to the apps domain itself cannot create a
// one-label host that is another account's namespace: a name it holds or
// its sqid. A one-label host nobody holds is created as before.
func TestInstanceCreateOneLabelOtherAccountRefused(t *testing.T) {
	fx, member, _ := nsShopFixture(t, "code-ns-onelabel")
	nsAccount(t, fx, 82, "bdq")
	nsHold(t, fx, "harbour", "bdq")
	enableInstances(t, fx, "shop", nsShopManifest(nsApps))
	u := instancesURL(fx, "bab", "shop")
	for _, label := range []string{"harbour", "bdq"} {
		code, _, out := rawReq(t, http.MethodPost, u, member, `{"host":"`+label+`.`+nsApps+`","region":"ie"}`)
		if want := fmt.Sprintf(subdomainCreateOtherAccountCopy, label+"."+nsApps); code != http.StatusUnprocessableEntity || cutoverErrorOf(out) != want {
			t.Errorf("create %s.%s = %d %s, want 422 %q", label, nsApps, code, out, want)
		}
	}
	if code, _, out := rawReq(t, http.MethodPost, u, member, `{"host":"lighthouse.`+nsApps+`","region":"ie"}`); code != http.StatusCreated {
		t.Errorf("create lighthouse.%s = %d %s, want 201", nsApps, code, out)
	}
}

// TestUnassignableLabelAnswer (round 1, Fable minor 2): a label §4.2 refuses
// as a name, short sqid-shaped or reserved, gets the answer that says to use
// the account's own label or a custom domain, not the one that says to have
// it assigned.
func TestUnassignableLabelAnswer(t *testing.T) {
	fx, acct := attachFixture(t)
	shipVersion(t, fx, "story", "v1")
	seedChannel(t, fx, "story", "canary/live", "v1")
	for _, label := range []string{"team", "www"} {
		host := "blog." + label + "." + nsApps
		_, ref := fx.srv.attachDomain(context.Background(), testSigninHold(fx.srv), acct, "story", host, "", "", nsActor)
		if want := fmt.Sprintf(subdomainCreateUnassignableCopy, label+"."+nsApps); ref == nil || ref.Msg != want {
			t.Errorf("attach %s = %+v, want %q", host, ref, want)
		}
	}
}

// TestOwnClaimReadFailureRefuses (round 1, Fable minor 4): under a label
// that is not the account's, the attach reads host's claim to see whether
// it is the account's own; that read failing refuses, retryably.
func TestOwnClaimReadFailureRefuses(t *testing.T) {
	fx, acct := attachFixture(t)
	host := "x.dock." + nsApps
	fx.srv.cfg.Releases = &nsFaultStore{Store: fx.rel, failGet: domains.ClaimKey(host)}
	_, ref := fx.srv.attachDomain(context.Background(), testSigninHold(fx.srv), acct, "story", host, "", "", nsActor)
	if want := fmt.Sprintf(subdomainCreateUnreadableCopy, "dock."+nsApps); ref == nil || ref.Status != http.StatusBadGateway || ref.Msg != want {
		t.Errorf("attach with the claim unreadable = %+v, want 502 %q", ref, want)
	}
}

// TestCreateDoorsRefuseWhenNamespacesUnreadable (round 1, Fable minor 4):
// the instance create and placements doors refuse, retryably, when the
// namespace listing fails.
func TestCreateDoorsRefuseWhenNamespacesUnreadable(t *testing.T) {
	fx, member, _ := nsShopFixture(t, "code-ns-instance-unread")
	enableInstances(t, fx, "shop", nsShopManifest("marina."+nsApps))
	nsHold(t, fx, "marina", fx.sqid)
	fx.srv.cfg.Releases = &nsFaultStore{Store: fx.rel, failList: domains.ClaimsPrefix}
	fx.srv.claims.Reset()
	code, _, out := rawReq(t, http.MethodPost, instancesURL(fx, "bab", "shop"), member, `{"host":"a.marina.`+nsApps+`","region":"ie"}`)
	if want := fmt.Sprintf(subdomainCreateUnreadableCopy, "marina."+nsApps); code != http.StatusBadGateway || cutoverErrorOf(out) != want {
		t.Errorf("instance create with the listing down = %d %s, want 502 %q", code, out, want)
	}

	w := newRegionalWorld(t, "code-ns-placements-unread")
	w.fx.srv.cfg.AppsDomain = nsApps
	nsHold(t, w.fx, "marina", w.fx.sqid)
	w.fx.srv.cfg.Releases = &nsFaultStore{Store: w.fx.rel, failList: domains.ClaimsPrefix}
	w.fx.srv.claims.Reset()
	code, out = w.put(t, "x.marina."+nsApps, rdBoth())
	if want := fmt.Sprintf(subdomainCreateUnreadableCopy, "marina."+nsApps); code != http.StatusBadGateway || cutoverErrorOf(out) != want {
		t.Errorf("placements with the listing down = %d %s, want 502 %q", code, out, want)
	}
	noClaim(t, w.fx, "x.marina."+nsApps)
}

// TestRestoreUnderUnassignedLabelRefused (round 1, Fable minor 4; ruling: a
// restore is a create): an eligible restore of a deleted instance whose host
// sits under a label that is not the account's is refused, after its own
// ownership answer, and writes nothing.
func TestRestoreUnderUnassignedLabelRefused(t *testing.T) {
	d := newDoorFx(t)
	// one.shop.example.com, the deleted instance, now sits under the label
	// shop of the apps domain example.com, which nobody holds.
	d.fx.srv.cfg.AppsDomain = "example.com"
	code, out := d.restore(t, "")
	if want := fmt.Sprintf(subdomainCreateUnassignedCopy, "shop.example.com"); code != http.StatusUnprocessableEntity || ltErr(out) != want {
		t.Errorf("restore under an unassigned label = %d %s, want 422 %q", code, out, want)
	}
	d.requireNoRecord(t)
}

// TestCapabilityChangeUnderOtherAccountsNameRefused (round 1, Fable minor
// 4): a legacy claim of the fixture account under bdq's harbour cannot turn
// a catch-all on, at the attach door (the policy answer) or at the
// capability core (the other-account answer).
func TestCapabilityChangeUnderOtherAccountsNameRefused(t *testing.T) {
	fx, _, _ := nsShopFixture(t, "code-ns-cap-other")
	attacher := nsAttacher(t, fx)
	route := nsShopRoute(fx)
	nsAccount(t, fx, 82, "bdq")
	nsHold(t, fx, "harbour", "bdq")
	ctx := context.Background()
	host := "x.harbour." + nsApps
	nsPutClaim(t, fx, domains.Claim{Schema: 1, Host: host, Account: fx.sqid, App: "shop", Route: route,
		CreatedAt: "2026-11-11T00:00:00Z", Wildcard: true})
	code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "bab", "shop"), attacher, `{"host":"`+host+`","route":"`+route+`","catchall":true}`)
	if code != http.StatusBadRequest || cutoverErrorOf(out) != "that hostname is platform-managed" {
		t.Errorf("catchall at the attach door = %d %s, want 400 platform-managed", code, out)
	}
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	rec := httptest.NewRecorder()
	if fx.srv.setDomainCapabilities(rec, httptest.NewRequest(http.MethodPost, "/", nil), ctx, nsView(t, fx.srv), acct, "shop",
		Principal{Kind: PrincipalUser, Address: nsActor}, host, nil, &yes) {
		t.Error("setDomainCapabilities turned the catch-all on under bdq's name")
	}
	if want := fmt.Sprintf(subdomainCreateOtherAccountCopy, "harbour."+nsApps); rec.Code != http.StatusUnprocessableEntity || cutoverErrorOf(rec.Body.String()) != want {
		t.Errorf("setDomainCapabilities = %d %s, want 422 %q", rec.Code, rec.Body, want)
	}
	if c, err := domains.GetClaim(ctx, fx.rel, host); err != nil || c.Catchall {
		t.Errorf("claim %s = %+v, %v; want catchall still off", host, c, err)
	}
}
