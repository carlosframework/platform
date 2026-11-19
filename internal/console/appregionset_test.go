package console

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
	"github.com/carlosframework/platform/internal/svcrole"
)

// appRegionFx is the console fixture with HomeRegion ie, two boxes
// publishing themselves (the home box in eu-west-1 and a uk box in
// eu-west-2, both armed), a region name map read from them, and a tenant
// account cdef holding the app shop, owned by owner@example.test with
// member@example.test as a member. paul@keymail.dev owns the ops account,
// so he is a deployment operator and no member of cdef.
type appRegionFx struct {
	*consoleFixture
	acct *Account
}

const (
	arSqid   = "cdef"
	arOwner  = "owner@example.test"
	arMember = "member@example.test"
)

func newAppRegionFx(t *testing.T) *appRegionFx {
	t.Helper()
	return newAppRegionFxWith(t, nil)
}

// newAppRegionFxWith is newAppRegionFx with the console's handler wrapped.
func newAppRegionFxWith(t *testing.T, wrap func(http.Handler) http.Handler) *appRegionFx {
	t.Helper()
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, Wrap: wrap})
	fx.srv.cfg.HomeRegion = "ie"
	pub, _, _ := sealedFor(t, "irrelevant")
	fx.srv.cfg.SecretsPub = pub
	ctx := context.Background()
	for _, b := range []struct{ box, placement, aws, eip string }{
		{"ie-machine", "", "eu-west-1", "192.0.2.10"},
		{"uk-machine", "uk", "eu-west-2", "192.0.2.11"},
		// Published, but with no dial address: known and not armed.
		{"us-machine", "us", "us-east-1", ""},
		// Armed, but serving named pools only: offered by the explicit
		// gate, and no box there can take an ordinary instance.
		{"fr-machine", "fr", "eu-west-3", "192.0.2.13"},
	} {
		publishAppRegionBox(t, fx, b.box, b.placement, b.aws, b.eip, b.box == "fr-machine")
	}
	if !fx.srv.LoadRegionNames(ctx) {
		t.Fatal("the console did not read its region names")
	}
	now := time.Now()
	if err := fx.st.CreateAccount(42, arSqid, "Shop Co", arOwner, now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(42, arMember, RoleMember, now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(42, "shop", arOwner, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	acct, err := fx.st.AccountBySqid(arSqid)
	if err != nil || acct == nil {
		t.Fatalf("account: %v %v", acct, err)
	}
	return &appRegionFx{consoleFixture: fx, acct: acct}
}

// publishAppRegionBox writes a box's edges file, every eligibility field
// positively true, and a fresh status snapshot for it.
func publishAppRegionBox(t *testing.T, fx *consoleFixture, box, placement, aws, eip string, poolsOnly bool) {
	t.Helper()
	ctx := context.Background()
	body, err := json.Marshal(map[string]any{
		"v": 1, "box": box, "box_id": box, "eip": eip, "region": aws, "placement": placement,
		"hibernation_configured": true, "serves_shared_pool": !poolsOnly, "accepts_inbound": true,
		"secrets_key_fp": fx.srv.expectedSecretsFP(), "hosts": map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(ctx, edgesfile.Key(box), body, ""); err != nil {
		t.Fatal(err)
	}
	if err := status.WriteBox(ctx, fx.rel, status.Box{Label: box, GeneratedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
}

func (fx *appRegionFx) put(t *testing.T, token, app, region string) (int, string) {
	t.Helper()
	st, _, out := rawReq(t, http.MethodPut, fx.ts.URL+"/api/cli/apps/"+arSqid+"/"+app+"/region?exact=sqid", token,
		fmt.Sprintf(`{"region":%q}`, region))
	return st, out
}

func (fx *appRegionFx) get(t *testing.T, token, app string) (int, string) {
	t.Helper()
	st, _, out := rawReq(t, http.MethodGet, fx.ts.URL+"/api/cli/apps/"+arSqid+"/"+app+"/region?exact=sqid", token, "")
	return st, out
}

func (fx *appRegionFx) stored(t *testing.T, app string) (string, string) {
	t.Helper()
	r, src, err := fx.st.AppRegion(42, app)
	if err != nil {
		t.Fatal(err)
	}
	return r, src
}

func (fx *appRegionFx) regionEvents(t *testing.T, app string) []Event {
	t.Helper()
	evs, err := fx.st.Events(42, app, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []Event
	for _, e := range evs {
		if e.Action == "region" {
			out = append(out, e)
		}
	}
	return out
}

func decodeRegionView(t *testing.T, out string) appRegionView {
	t.Helper()
	var v appRegionView
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatalf("reply %q: %v", out, err)
	}
	return v
}

// Authorization: an owner may, a deployment operator may (an ops owner and
// an address on CARLOS_SYSTEM_OPERATORS, neither a member), a member is
// refused with the owner sentence, a service credential is refused by the
// role gate, and an owner of another account gets the bare 404. Nothing a
// refused caller sends is written or audited.
func TestAppRegionSetAuthorization(t *testing.T) {
	fx := newAppRegionFx(t)
	fx.srv.cfg.SystemOperators = []string{"sysop@example.test"}
	now := time.Now()
	if err := fx.st.CreateAccount(43, "efgh", "Other Co", "other@example.test", now); err != nil {
		t.Fatal(err)
	}
	owner := cliToken(t, fx.consoleFixture, arOwner, "code-ar-owner")
	member := cliToken(t, fx.consoleFixture, arMember, "code-ar-member")
	other := cliToken(t, fx.consoleFixture, "other@example.test", "code-ar-other")
	sysop := cliToken(t, fx.consoleFixture, "sysop@example.test", "code-ar-sysop")
	opsOwner := cliToken(t, fx.consoleFixture, "paul@keymail.dev", "code-ar-ops")
	_, bare := getRaw(t, fx.ts.URL+"/api/cli/apps/zzzz/nosuch/region", other)

	if st, out := fx.put(t, member, "shop", "uk"); st != http.StatusForbidden || !strings.Contains(out, appRegionSetCopy.NotOwner) {
		t.Fatalf("member = %d %s, want 403 with the owner sentence", st, out)
	}
	if st, out := fx.put(t, other, "shop", "uk"); st != http.StatusNotFound || out != bare {
		t.Fatalf("another account's owner = %d %q, want the bare 404 %q", st, out, bare)
	}
	for _, role := range []svcrole.Role{svcrole.Admin, svcrole.Publish, svcrole.Instance, svcrole.Operate} {
		svc := serviceToken(t, fx.st, 42, "svc-"+string(role), "shop", role)
		if st, out := fx.put(t, svc, "shop", "uk"); st != http.StatusForbidden {
			t.Fatalf("service %s = %d %s, want 403", role, st, out)
		}
		if st, out := fx.get(t, svc, "shop"); st != http.StatusForbidden {
			t.Fatalf("service %s GET = %d %s, want 403", role, st, out)
		}
	}
	if r, _ := fx.stored(t, "shop"); r != "" {
		t.Fatalf("a refused caller changed the region to %q", r)
	}
	if evs := fx.regionEvents(t, "shop"); len(evs) != 0 {
		t.Fatalf("refused callers audited %d rows", len(evs))
	}
	// A member may read the region; another account may not.
	if st, out := fx.get(t, member, "shop"); st != http.StatusOK || decodeRegionView(t, out).Label != "Dublin (IE)" {
		t.Fatalf("member GET = %d %s", st, out)
	}
	if st, out := fx.get(t, other, "shop"); st != http.StatusNotFound || out != bare {
		t.Fatalf("another account's GET = %d %q", st, out)
	}

	for i, c := range []struct {
		who, token, to string
	}{
		{arOwner, owner, "uk"},
		{"paul@keymail.dev", opsOwner, "ie"},
		{"sysop@example.test", sysop, "uk"},
	} {
		st, out := fx.put(t, c.token, "shop", c.to)
		if st != http.StatusOK {
			t.Fatalf("%s = %d %s, want 200", c.who, st, out)
		}
		v := decodeRegionView(t, out)
		if !v.Changed || v.Region != c.to {
			t.Fatalf("%s reply = %+v", c.who, v)
		}
		evs := fx.regionEvents(t, "shop")
		if len(evs) != i+1 || evs[0].Address != c.who {
			t.Fatalf("%s: audit rows %+v", c.who, evs)
		}
	}
	if r, src := fx.stored(t, "shop"); r != "uk" || src != "changed" {
		t.Fatalf("stored = %q %q, want uk changed", r, src)
	}
}

// The change is a SQLite write: no bucket object is written, changed or
// removed, so no box sees anything and no instance record moves. The audit
// row carries the old and the new region.
func TestAppRegionSetWritesOnlyTheRowAndAudits(t *testing.T) {
	fx := newAppRegionFx(t)
	owner := cliToken(t, fx.consoleFixture, arOwner, "code-ar-owner")
	ctx := context.Background()
	if err := provision.CreateRecord(ctx, fx.rel, provision.Record{Schema: 1, Host: "one.shop.example", Slug: "one", App: "shop",
		Account: arSqid, Channel: "edge", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	before := bucketSnapshot(t, fx.rel)
	st, out := fx.put(t, owner, "shop", "uk")
	if st != http.StatusOK {
		t.Fatalf("set = %d %s", st, out)
	}
	v := decodeRegionView(t, out)
	if v.Previous != "ie" || v.PreviousLabel != "Dublin (IE)" || v.Label != "London (UK)" {
		t.Fatalf("reply = %+v", v)
	}
	if after := bucketSnapshot(t, fx.rel); !equalSnapshots(before, after) {
		t.Fatalf("the change touched the bucket:\nbefore %v\nafter  %v", before, after)
	}
	rec, err := provision.GetRecord(ctx, fx.rel, arSqid, "shop", "one.shop.example")
	if err != nil || rec.Region != "" {
		t.Fatalf("the existing instance's region is %q (%v), want it unchanged", rec.Region, err)
	}
	evs := fx.regionEvents(t, "shop")
	if len(evs) != 1 || evs[0].Detail != "changed shop's region from Dublin (IE) to London (UK) (cli)" {
		t.Fatalf("audit = %+v", evs)
	}
	// The same region again changes nothing and audits nothing.
	st, out = fx.put(t, owner, "shop", "uk")
	if v := decodeRegionView(t, out); st != http.StatusOK || v.Changed || v.Label != "London (UK)" {
		t.Fatalf("same region = %d %s", st, out)
	}
	if evs := fx.regionEvents(t, "shop"); len(evs) != 1 {
		t.Fatalf("a no-op change audited: %+v", evs)
	}
	// The home by name stores the record's "" again.
	if st, out := fx.put(t, owner, "shop", "ie"); st != http.StatusOK {
		t.Fatalf("back home = %d %s", st, out)
	}
	if r, _ := fx.stored(t, "shop"); r != "" {
		t.Fatalf("home stored as %q, want \"\"", r)
	}
}

// Each refusal, checked before any write.
func TestAppRegionSetRefusals(t *testing.T) {
	fx := newAppRegionFx(t)
	owner := cliToken(t, fx.consoleFixture, arOwner, "code-ar-owner")
	ctx := context.Background()
	now := time.Now()
	for _, app := range []string{"fleeted", "pooled", "narrow", "binned"} {
		if _, err := fx.st.CreateAppIn(42, app, arOwner, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := fx.st.SetAppPlacement(42, "fleeted", "fleet/racks"); err != nil {
		t.Fatal(err)
	}
	if err := provision.PutManifest(ctx, fx.rel, arSqid, "pooled", provision.Manifest{Schema: 1, App: "pooled", Domain: "cdef.example", Pool: "web"}); err != nil {
		t.Fatal(err)
	}
	if err := provision.PutManifest(ctx, fx.rel, arSqid, "narrow", provision.Manifest{Schema: 1, App: "narrow", Domain: "cdef.example", Regions: []string{"uk"}}); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.TrashAppRow(42, "binned", now); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, app, region string
		status            int
		want              string
	}{
		{"unknown region", "shop", "zz", http.StatusBadRequest, "region zz is not offered by this platform. choose from: fr, ie, uk"},
		{"not armed", "shop", "us", http.StatusBadRequest, "region us is not offered by this platform. choose from: fr, ie, uk"},
		{"not a region", "shop", "UK!", http.StatusBadRequest, "region UK! is not offered by this platform. choose from: fr, ie, uk"},
		{"cannot start instances", "shop", "fr", http.StatusConflict, "region fr can't start new instances right now (boxes there don't take ordinary instances), so the app's region was not changed"},
		{"no region", "shop", " ", http.StatusBadRequest, appRegionSetCopy.NoRegion},
		{"fleet", "fleeted", "uk", http.StatusConflict, fmt.Sprintf(appRegionSetCopy.OnFleet, "fleeted", "racks")},
		{"pooled", "pooled", "uk", http.StatusConflict, fmt.Sprintf(appRegionSetCopy.Pooled, "pooled")},
		{"allow-list", "narrow", "ie", http.StatusConflict, "region ie cannot be used by this app's instances. allowed: uk"},
		{"trash", "binned", "uk", http.StatusConflict, fmt.Sprintf(appRegionSetCopy.InTrash, "binned")},
	} {
		st, out := fx.put(t, owner, c.app, c.region)
		var e struct{ Error string }
		json.Unmarshal([]byte(out), &e)
		if st != c.status || e.Error != c.want {
			t.Errorf("%s = %d %q, want %d %q", c.name, st, out, c.status, c.want)
		}
		if r, _, _ := fx.st.AppRegion(42, c.app); r != "" {
			t.Errorf("%s: stored %q", c.name, r)
		}
	}
	if evs, _ := fx.st.Events(42, "", 100); len(evs) != 0 {
		for _, e := range evs {
			if e.Action == "region" {
				t.Fatalf("a refusal audited: %+v", e)
			}
		}
	}
	// A temporary app is not pinned: its region changes like any other.
	if _, err := insertAppRow(fx.st.db, newAppRow{AccountID: 42, App: "tmp-docs", CreatedBy: arOwner, CreatedAt: now.Unix(),
		ExpiresAt: now.Add(time.Hour).Unix()}); err != nil {
		t.Fatal(err)
	}
	if st, out := fx.put(t, owner, "tmp-docs", "uk"); st != http.StatusOK {
		t.Fatalf("temporary app = %d %s", st, out)
	}
}

// With CONSOLE_APP_REGIONS off (the fixture's default) the change is still
// written, because the instance create door reads the stored region with
// the switch off too (member moves Q5).
func TestAppRegionSetWithTheSwitchOff(t *testing.T) {
	fx := newAppRegionFx(t)
	if fx.srv.appRegionsOn() {
		t.Fatal("fixture has app regions on")
	}
	owner := cliToken(t, fx.consoleFixture, arOwner, "code-ar-owner")
	if st, out := fx.put(t, owner, "shop", "uk"); st != http.StatusOK {
		t.Fatalf("switch off = %d %s", st, out)
	}
	if r, _ := fx.stored(t, "shop"); r != "uk" {
		t.Fatalf("stored %q", r)
	}
}

// The GET names a fleet that governs instead of a region.
func TestAppRegionGetOnAFleet(t *testing.T) {
	fx := newAppRegionFx(t)
	owner := cliToken(t, fx.consoleFixture, arOwner, "code-ar-owner")
	if err := fx.st.SetAppPlacement(42, "shop", "fleet/racks"); err != nil {
		t.Fatal(err)
	}
	st, out := fx.get(t, owner, "shop")
	if v := decodeRegionView(t, out); st != http.StatusOK || v.Fleet != "racks" {
		t.Fatalf("GET = %d %s", st, out)
	}
}

// The placement discrepancy log reads a record from before the change as
// made under the old region.
func TestAppRegionSetMovesTheDiscrepancyCut(t *testing.T) {
	fx := newAppRegionFx(t)
	created := time.Unix(1_700_000_000, 0)
	if _, err := fx.st.CreateAppInRegion(42, "cart", arOwner, "uk", "chosen", created); err != nil {
		t.Fatal(err)
	}
	inc, ok, err := fx.st.AppIncarnationContext(context.Background(), 42, "cart")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	changed := created.Add(48 * time.Hour)
	if ok, err := fx.st.SetAppRegion(context.Background(), 42, "cart", inc, "uk", "us", changed); err != nil || !ok {
		t.Fatalf("set = %v %v", ok, err)
	}
	// A second write pinned to the old region lands nowhere.
	if ok, err := fx.st.SetAppRegion(context.Background(), 42, "cart", inc, "uk", "ie", changed); err != nil || ok {
		t.Fatalf("stale set = %v %v, want false", ok, err)
	}
	rows, err := fx.st.NonHomeAppRegions()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.App == "cart" {
			if r.Region != "us" || !r.CreatedAt.Equal(changed) {
				t.Fatalf("row = %+v, want us from %v", r, changed)
			}
			return
		}
	}
	t.Fatalf("cart missing from %+v", rows)
}

// The browser control: shown to an owner on Settings > General, absent for
// a member; the form changes the region for an owner, and a member's post
// is the same 404 a non-member gets.
func TestAppRegionSettingsControl(t *testing.T) {
	fx := newAppRegionFx(t)
	ownerC, ownerCSRF := signInAs(t, fx.consoleFixture, arOwner, "code-ar-owner-web")
	memberC, memberCSRF := signInAs(t, fx.consoleFixture, arMember, "code-ar-member-web")
	page := fx.ts.URL + "/a/" + arSqid + "/apps/shop/settings"
	_, _, body := get(t, ownerC, page)
	if !strings.Contains(body, appRegionSetCopy.ControlButton) || !strings.Contains(body, `<option value="uk">London (UK)</option>`) ||
		!strings.Contains(body, `<option value="ie" selected>Dublin (IE)</option>`) {
		t.Fatalf("owner's settings page has no region control:\n%s", body)
	}
	if _, _, body := get(t, memberC, page); strings.Contains(body, appRegionSetCopy.ControlButton) {
		t.Fatal("a member sees the region control")
	}
	action := fx.ts.URL + "/a/" + arSqid + "/apps/shop/region"
	if st, _, _ := postForm(t, memberC, action, url.Values{"csrf": {memberCSRF}, "region": {"uk"}}); st != http.StatusNotFound {
		t.Fatalf("member post = %d, want 404", st)
	}
	if st, _, _ := postForm(t, ownerC, action, url.Values{"csrf": {"wrong"}, "region": {"uk"}}); st != http.StatusForbidden {
		t.Fatalf("bad csrf = %d, want 403", st)
	}
	if r, _ := fx.stored(t, "shop"); r != "" {
		t.Fatalf("a refused post stored %q", r)
	}
	st, loc, _ := postForm(t, ownerC, action, url.Values{"csrf": {ownerCSRF}, "region": {"uk"}})
	if st != http.StatusSeeOther || !strings.HasSuffix(loc, "/apps/shop/settings") {
		t.Fatalf("owner post = %d %q", st, loc)
	}
	if r, _ := fx.stored(t, "shop"); r != "uk" {
		t.Fatalf("stored %q after the owner's post", r)
	}
	_, _, body = get(t, ownerC, page)
	if !strings.Contains(body, fmt.Sprintf(appRegionSetCopy.FlashChanged, "London (UK)")) || !strings.Contains(body, appRegionSetCopy.SourceChanged) {
		t.Fatalf("no flash or source sentence after the change:\n%s", body)
	}
}

// bucketSnapshot is every key in the store with its bytes.
func bucketSnapshot(t *testing.T, s release.Store) map[string]string {
	t.Helper()
	keys, err := s.List(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, k := range keys {
		b, _, err := s.Get(context.Background(), k)
		if err != nil {
			t.Fatal(err)
		}
		out[k] = string(b)
	}
	return out
}

func equalSnapshots(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// A deployment operator who is an ordinary member keeps operator authority
// when naming the account by name (the member path), in the API and in the
// browser.
func TestAppRegionSetMemberOperator(t *testing.T) {
	fx := newAppRegionFx(t)
	fx.srv.cfg.SystemOperators = []string{arMember}
	member := cliToken(t, fx.consoleFixture, arMember, "code-ar-member")
	st, _, out := rawReq(t, http.MethodPut, fx.ts.URL+"/api/cli/apps/"+url.PathEscape("Shop Co")+"/shop/region", member, `{"region":"uk"}`)
	if st != http.StatusOK {
		t.Fatalf("member operator by name = %d %s", st, out)
	}
	c, csrf := signInAs(t, fx.consoleFixture, arMember, "code-ar-member-web")
	if _, _, body := get(t, c, fx.ts.URL+"/a/"+arSqid+"/apps/shop/settings"); !strings.Contains(body, appRegionSetCopy.ControlButton) {
		t.Fatal("a member operator does not see the region control")
	}
	if st, _, _ := postForm(t, c, fx.ts.URL+"/a/"+arSqid+"/apps/shop/region", url.Values{"csrf": {csrf}, "region": {"ie"}}); st != http.StatusSeeOther {
		t.Fatalf("member operator post = %d", st)
	}
	if r, _ := fx.stored(t, "shop"); r != "" {
		t.Fatalf("stored %q after the member operator's post, want the home", r)
	}
}

// A request that resolved one incarnation never writes another: the app is
// purged and created again under the same name in the same second between
// the request's resolution and its write.
func TestAppRegionSetRefusesAReplacedApp(t *testing.T) {
	fx := newAppRegionFx(t)
	ctx := context.Background()
	created := time.Unix(1_700_000_000, 0)
	if _, err := fx.st.CreateAppIn(42, "cart", arOwner, created); err != nil {
		t.Fatal(err)
	}
	found, ok, err := fx.st.AppIncarnationContext(ctx, 42, "cart")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := fx.st.TrashAppRow(42, "cart", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.PurgeAppRow(42, "cart"); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(42, "cart", arOwner, created); err != nil {
		t.Fatal(err)
	}
	_, ref := fx.srv.setAppRegion(ctx, fx.acct, "cart", found, "uk", arOwner, "cli")
	if ref == nil || ref.Status != http.StatusConflict || ref.Msg != appRegionSetCopy.Changed {
		t.Fatalf("refusal = %+v, want the 409 changed sentence", ref)
	}
	// The store's own check, under the name lock, refuses it too.
	if ok, err := fx.st.SetAppRegion(ctx, 42, "cart", found, "", "uk", time.Now()); err != nil || ok {
		t.Fatalf("store write with the replaced incarnation = %v %v, want false", ok, err)
	}
	if r, _ := fx.stored(t, "cart"); r != "" {
		t.Fatalf("the replacement's region became %q", r)
	}
}

// With no home region named, the change is refused: the home could not be
// chosen again afterwards.
func TestAppRegionSetNeedsANamedHome(t *testing.T) {
	fx := newAppRegionFx(t)
	fx.srv.cfg.HomeRegion = ""
	owner := cliToken(t, fx.consoleFixture, arOwner, "code-ar-owner")
	st, out := fx.put(t, owner, "shop", "uk")
	var e struct{ Error string }
	json.Unmarshal([]byte(out), &e)
	if st != http.StatusConflict || e.Error != appRegionSetCopy.NoHome {
		t.Fatalf("no home = %d %s", st, out)
	}
	if r, _ := fx.stored(t, "shop"); r != "" {
		t.Fatalf("stored %q", r)
	}
}

// The browser door resolves the app's incarnation before it reads the form
// body: a rename-and-replace while the body is still arriving changes
// nothing, and the replacement keeps its region.
func TestAppRegionBrowserRefusesAnAppReplacedMidRequest(t *testing.T) {
	// The server side of the form post signals its first body read: by
	// then the handler has resolved the app (accountAppIncarnation runs
	// before the CSRF check reads the form).
	reading := make(chan struct{})
	var once sync.Once
	fx := newAppRegionFxWith(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/apps/shop/region") {
				r.Body = &firstReadSignal{ReadCloser: r.Body, fire: func() { once.Do(func() { close(reading) }) }}
			}
			h.ServeHTTP(w, r)
		})
	})
	c, csrf := signInAs(t, fx.consoleFixture, arOwner, "code-ar-owner-web")
	pr, pw := io.Pipe()
	req, err := http.NewRequest(http.MethodPost, fx.ts.URL+"/a/"+arSqid+"/apps/shop/region", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	done := make(chan *http.Response, 1)
	go func() {
		res, err := c.Do(req)
		if err != nil {
			t.Error(err)
		}
		done <- res
	}()
	// The body's first part is written here, not from a goroutine: the
	// handler's first Read signals before any byte need arrive, so a
	// goroutine's write could lose the pipe to the token's write below and
	// send "<token>&region=uk" with no csrf field (a true 403). A pipe
	// write returns once the client has taken every byte, so "csrf=" is in
	// the body before the rest can be.
	if _, err := pw.Write([]byte("csrf=")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reading:
	case <-time.After(10 * time.Second):
		pw.CloseWithError(fmt.Errorf("timed out"))
		t.Fatal("the handler never read the form body")
	}
	now := time.Now()
	if err := fx.st.TrashAppRow(42, "shop", now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.PurgeAppRow(42, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(42, "shop", arOwner, now); err != nil {
		t.Fatal(err)
	}
	if _, err := pw.Write([]byte(url.QueryEscape(csrf) + "&region=uk")); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	res := <-done
	if res == nil {
		t.Fatal("no response")
	}
	res.Body.Close()
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want the flash redirect", res.StatusCode)
	}
	if r, _ := fx.stored(t, "shop"); r != "" {
		t.Fatalf("the replacement's region became %q", r)
	}
	if evs := fx.regionEvents(t, "shop"); len(evs) != 0 {
		t.Fatalf("audited %+v", evs)
	}
}

// A name never loses to a sqid: an operator who is a member of an account
// NAMED like another account's sqid, addressing it by name without
// ?exact=sqid, changes the app in the account it is a member of.
func TestAppRegionSetNameNeverLosesToASqid(t *testing.T) {
	fx := newAppRegionFx(t)
	fx.srv.cfg.SystemOperators = []string{"sysop@example.test"}
	now := time.Now()
	if err := fx.st.CreateAccount(44, "wxyz", arSqid, "sysop@example.test", now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(44, "shop", "sysop@example.test", now); err != nil {
		t.Fatal(err)
	}
	sysop := cliToken(t, fx.consoleFixture, "sysop@example.test", "code-ar-sysop")
	st, _, out := rawReq(t, http.MethodPut, fx.ts.URL+"/api/cli/apps/"+arSqid+"/shop/region", sysop, `{"region":"uk"}`)
	if st != http.StatusOK {
		t.Fatalf("by name = %d %s", st, out)
	}
	if r, _, _ := fx.st.AppRegion(44, "shop"); r != "uk" {
		t.Fatalf("the named account's shop is %q, want uk", r)
	}
	if r, _ := fx.stored(t, "shop"); r != "" {
		t.Fatalf("the sqid's account's shop became %q", r)
	}
	// With ?exact=sqid the operator reaches the sqid's account.
	if st, out := fx.put(t, sysop, "shop", "uk"); st != http.StatusOK {
		t.Fatalf("by exact sqid = %d %s", st, out)
	}
	if r, _ := fx.stored(t, "shop"); r != "uk" {
		t.Fatalf("exact sqid left %q", r)
	}
}

// A fleet placement committed after the door's check stops the write.
func TestAppRegionSetRefusesAPlacementMadeMeanwhile(t *testing.T) {
	fx := newAppRegionFx(t)
	ctx := context.Background()
	inc, ok, err := fx.st.AppIncarnationContext(ctx, 42, "shop")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := fx.st.SetAppPlacement(42, "shop", "fleet/racks"); err != nil {
		t.Fatal(err)
	}
	if ok, err := fx.st.SetAppRegion(ctx, 42, "shop", inc, "", "uk", time.Now()); err != nil || ok {
		t.Fatalf("write after a placement = %v %v, want false", ok, err)
	}
	if r, _ := fx.stored(t, "shop"); r != "" {
		t.Fatalf("stored %q", r)
	}
}

// firstReadSignal calls fire on the first Read of the body it wraps.
type firstReadSignal struct {
	io.ReadCloser
	fire func()
}

func (f *firstReadSignal) Read(p []byte) (int, error) {
	f.fire()
	return f.ReadCloser.Read(p)
}
