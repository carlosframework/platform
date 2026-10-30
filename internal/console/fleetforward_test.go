package console

// The console reads forward rows right (fleet public routes plan Task 11,
// spec §4.3 step 4, §4.7): `apps place` stamps the records and no row, a
// fleet-placed instance's health is the fleet's answer and not the hub's
// forward row's, and the instance list names a host another route holds on
// the hub (FPR-C08).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

// fprHeldWords is FPR-C08 as the deck writes it.
const fprHeldWords = "another route on the router holds this name, so requests do not reach fleet %s. the deployment's operator can remove that route"

// fprHost is a host of app shop under example.com.
func fprHost(slug string) string { return slug + ".shop.example.com" }

// fprRecord creates a record of app shop in the fixture's account.
func fprRecord(t *testing.T, fx *consoleFixture, slug, region string, created time.Time) provision.Record {
	t.Helper()
	rec := provision.Record{Schema: 1, Host: fprHost(slug), Slug: slug, App: "shop", Account: fx.sqid,
		Region: region, Channel: "stable", CreatedAt: created, CreatedBy: "paul@keymail.dev"}
	if err := provision.CreateRecord(context.Background(), fx.rel, rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// fprForward writes the hub's forward row for rec, as the forward phase
// would mint it.
func fprForward(t *testing.T, reg *registry.Registry, rec provision.Record) {
	t.Helper()
	if err := reg.PutForward(registry.Route{Host: rec.Host, Kind: registry.KindForward, Slug: rec.Slug,
		App: rec.App, Account: rec.Account, Region: rec.Region, Channel: rec.Channel}); err != nil {
		t.Fatal(err)
	}
}

// fprListed is the instance list's rows by host, each as its raw keys.
func fprListed(t *testing.T, fx *consoleFixture, token string) (map[string]map[string]json.RawMessage, string) {
	t.Helper()
	code, _, out := rawReq(t, http.MethodGet, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/shop/instances", token, "")
	if code != http.StatusOK {
		t.Fatalf("list = %d %s", code, out)
	}
	var list struct {
		Instances []map[string]json.RawMessage `json:"instances"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatal(err)
	}
	rows := map[string]map[string]json.RawMessage{}
	for _, r := range list.Instances {
		var host string
		if err := json.Unmarshal(r["host"], &host); err != nil {
			t.Fatal(err)
		}
		rows[host] = r
	}
	return rows, out
}

// fprString is one string key of a listed row, "" when absent.
func fprString(t *testing.T, row map[string]json.RawMessage, key string) string {
	t.Helper()
	raw, ok := row[key]
	if !ok {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("%s = %s: %v", key, raw, err)
	}
	return s
}

// Spec §4.7, ruling Q5: `apps place` stamps the app's records and writes no
// registry row. The console box's instance row of shop keeps its Region and
// every other column; another app's row is untouched; the record moves.
func TestPlaceNoLongerStampsRows(t *testing.T) {
	fx, token := fleetFixture(t, "code-fpr-place")
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	reg := openTestReg(t, fx)
	t.Cleanup(func() { reg.Close() })
	rows := []registry.Route{
		{Host: fprHost("one"), Slug: "one", Kind: "instance", App: "shop", Account: fx.sqid, Region: "uk",
			Channel: "stable", Status: "ready", Provisioned: true},
		{Host: "blog.example.com", Slug: "blog", Kind: "instance", App: "blog", Account: fx.sqid, Region: "uk",
			Channel: "stable", Status: "ready"},
	}
	before := map[string]registry.Route{}
	for _, rt := range rows {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
		got, err := reg.Get(rt.Host)
		if err != nil || got == nil {
			t.Fatalf("fixture row %s: %v", rt.Host, err)
		}
		before[rt.Host] = *got
	}
	fprRecord(t, fx, "one", "uk", time.Now().UTC())
	if st, body := postJSON(t, fleetsURL(fx, fx.sqid)+"/new",
		map[string]string{"name": "home", "bucket": "home-data"}, token); st != http.StatusOK {
		t.Fatalf("create fleet = %d %v", st, body)
	}

	if st, body := postJSON(t, placeURL(fx, "shop"), map[string]string{"target": "fleet/home"}, token); st != http.StatusOK {
		t.Fatalf("place = %d %v, want 200", st, body)
	}

	for host, want := range before {
		got, err := reg.Get(host)
		if err != nil || got == nil {
			t.Fatalf("row %s after place: %v", host, err)
		}
		if *got != want {
			t.Errorf("row %s changed by apps place:\n got %+v\nwant %+v", host, *got, want)
		}
	}
	got, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "shop", fprHost("one"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Region != "fleet/home" {
		t.Fatalf("record Region = %q, want fleet/home", got.Region)
	}
}

// Spec §4.4 (console), preflight 1.19: a forward row on the hub is not the
// instance's local row. With it present, a fleet-placed record's health is
// the fleet answer, fleetHealth's word from the fleet box's rollout report:
// Running for the host the box reports awake, and unknown for the host no
// box reports. Read as local, the forward row would answer for both.
func TestFleetInstanceHealthIgnoresTheForwardRow(t *testing.T) {
	fx := newConsoleFixture(t)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	created := now.Add(-10 * time.Second)
	reported := fprRecord(t, fx, "one", registry.PlacementTarget("home"), created)
	quiet := fprRecord(t, fx, "two", registry.PlacementTarget("home"), created)
	reg := openTestReg(t, fx)
	fprForward(t, reg, reported)
	fprForward(t, reg, quiet)
	reg.Close()
	writeFleetRolloutBox(t, fx, "home", fx.sqid, "box-1", now, &status.RolloutReport{Hosts: map[string]status.HostRollout{
		reported.Host: {Account: fx.sqid, App: "shop", Installed: "v1", Awake: true},
	}}, nil)
	token := cliToken(t, fx, "paul@keymail.dev", "code-fpr-health")

	got := listHealth(t, fx, token, "shop")
	if got[reported.Host] != "Running" {
		t.Errorf("reported host health = %q, want Running (the fleet box's answer)", got[reported.Host])
	}
	if got[quiet.Host] != healthUnknown {
		t.Errorf("unreported host health = %q, want %q", got[quiet.Host], healthUnknown)
	}
}

// Spec §4.3 step 4, plan ruling P-3, Review Focus 1: a fleet-placed record
// whose host a row that is not a forward row holds on the hub carries
// route_held, FPR-C08 naming its fleet; the CLI's REASON shows it. A forward
// row at the host, no row, or a record not placed on a fleet carries none.
// Nor does a legacy row of the same app and account placed on the record's
// own fleet (controller ruling 2): the edge serves it toward that fleet, so
// requests do reach it. The same row on another fleet, or another
// account's row of an app of the same name on this fleet, is held.
// The sentence is the caller's own and names nothing of the holder: a row
// another account holds at the caller's host reads the same, and its app
// and account appear nowhere in the answer.
func TestInstanceListNamesTheHeldHost(t *testing.T) {
	fx := newConsoleFixture(t)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	created := time.Now().UTC().Add(-10 * time.Second)
	home := registry.PlacementTarget("home")
	hand := fprRecord(t, fx, "hand", home, created)
	foreign := fprRecord(t, fx, "foreign", home, created)
	fwd := fprRecord(t, fx, "fwd", home, created)
	fprRecord(t, fx, "none", home, created)
	platform := fprRecord(t, fx, "platform", "", created)
	legacy := fprRecord(t, fx, "legacy", home, created)
	elsewhere := fprRecord(t, fx, "elsewhere", home, created)
	namesake := fprRecord(t, fx, "namesake", home, created)
	reg := openTestReg(t, fx)
	// The console's box is the hub (plan ruling P-3): its fleets table says
	// who owns each fleet, as the edge's does.
	fprFleets(t, reg, map[string]string{"home": fx.sqid, "away": fx.sqid})
	for _, rt := range []registry.Route{
		// A hand row of the app's own (carlos add), never placed.
		{Host: hand.Host, Slug: "hand", Kind: "instance", App: "shop", Account: fx.sqid, Channel: "r10-proxy", Status: "ready"},
		// Another account's row at the caller's host.
		{Host: foreign.Host, Slug: "foreign", Kind: "instance", App: "blogk3x", Account: "k3x", Channel: "stable", Status: "ready"},
		// The platform record's own row.
		{Host: platform.Host, Slug: "platform", Kind: "instance", App: "shop", Account: fx.sqid, Channel: "stable", Status: "ready"},
		// A legacy row of the app placed on the record's own fleet: served toward it.
		{Host: legacy.Host, Slug: "legacy", Kind: "instance", App: "shop", Account: fx.sqid, Region: home, Channel: "r10-proxy", Status: "ready"},
		// The same, placed on another fleet.
		{Host: elsewhere.Host, Slug: "elsewhere", Kind: "instance", App: "shop", Account: fx.sqid, Region: registry.PlacementTarget("away"), Channel: "r10-proxy", Status: "ready"},
		// Another account's app of the same name, placed on this fleet.
		{Host: namesake.Host, Slug: "namesake", Kind: "instance", App: "shop", Account: "k3x", Region: home, Channel: "stable", Status: "ready"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	fprForward(t, reg, fwd)
	reg.Close()
	token := cliToken(t, fx, "paul@keymail.dev", "code-fpr-held")

	rows, body := fprListed(t, fx, token)
	held := fmt.Sprintf(fprHeldWords, "home")
	for slug, want := range map[string]string{
		"hand": held, "foreign": held, "fwd": "", "none": "", "platform": "",
		"legacy": "", "elsewhere": held, "namesake": held,
	} {
		row, ok := rows[fprHost(slug)]
		if !ok {
			t.Fatalf("%s not listed: %s", slug, body)
		}
		if got := fprString(t, row, "route_held"); got != want {
			t.Errorf("%s route_held = %q, want %q", slug, got, want)
		}
	}
	for _, leak := range []string{"blogk3x", `"k3x"`} {
		if strings.Contains(body, leak) {
			t.Errorf("the list names the holder (%s): %s", leak, body)
		}
	}
}

// fprFleets writes the hub's fleets table: each fleet's owning account.
func fprFleets(t *testing.T, reg *registry.Registry, owners map[string]string) {
	t.Helper()
	for name, account := range owners {
		if err := reg.UpsertFleet(registry.Fleet{Name: name, Account: account, Bucket: name + "-data"}); err != nil {
			t.Fatal(err)
		}
	}
}

// Whole-branch review round 1, finding 2: C08 is silent only when the edge's
// own decision (edge.FleetArmVerdict's Served) sends the row at the host
// toward the record's fleet, for the record's app and account. Every other
// row holds the name: a legacy row the edge sends down its explicit Tunnel,
// one it refuses because the fleet's owner is another account, one that is
// not ready, a sidecar, and a forward row of another app or another fleet
// left at the host in a collision. A served legacy row of the app on the
// record's fleet, accountless or the owner's, and the record's own forward
// row, are not held.
func TestHeldHostFollowsTheFleetArm(t *testing.T) {
	fx := newConsoleFixture(t)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	created := time.Now().UTC().Add(-10 * time.Second)
	home, away, lent := registry.PlacementTarget("home"), registry.PlacementTarget("away"), registry.PlacementTarget("lent")
	recs := map[string]provision.Record{}
	for slug, region := range map[string]string{
		"tunnel": home, "refused": lent, "failed": home, "sidecar": home,
		"otherapp": home, "otherfleet": home,
		"served": home, "accountless": home, "own": home,
	} {
		recs[slug] = fprRecord(t, fx, slug, region, created)
	}
	reg := openTestReg(t, fx)
	// lent is owned by another valid account: the record was placed on it,
	// and the hub's table no longer gives it to the record's account.
	fprFleets(t, reg, map[string]string{"home": fx.sqid, "away": fx.sqid, "lent": "baj"})
	legacy := func(slug string, edit func(*registry.Route)) registry.Route {
		rec := recs[slug]
		rt := registry.Route{Host: rec.Host, Slug: slug, Kind: "instance", App: "shop", Account: fx.sqid,
			Region: rec.Region, Channel: "stable", Status: "ready"}
		if edit != nil {
			edit(&rt)
		}
		return rt
	}
	for _, rt := range []registry.Route{
		legacy("tunnel", func(r *registry.Route) { r.Tunnel = "t1" }),
		legacy("refused", nil),
		legacy("failed", func(r *registry.Route) { r.Status = "failed" }),
		legacy("sidecar", func(r *registry.Route) { r.Kind = "sidecar" }),
		legacy("served", nil),
		legacy("accountless", func(r *registry.Route) { r.Account = "" }),
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatalf("%s: %v", rt.Host, err)
		}
	}
	otherApp := recs["otherapp"]
	otherApp.App = "blog"
	fprForward(t, reg, otherApp)
	otherFleet := recs["otherfleet"]
	otherFleet.Region = away
	fprForward(t, reg, otherFleet)
	fprForward(t, reg, recs["own"])
	reg.Close()
	token := cliToken(t, fx, "paul@keymail.dev", "code-fpr-arm")

	rows, body := fprListed(t, fx, token)
	for slug, fleet := range map[string]string{
		"tunnel": "home", "refused": "lent", "failed": "home", "sidecar": "home",
		"otherapp": "home", "otherfleet": "home",
		"served": "", "accountless": "", "own": "",
	} {
		row, ok := rows[fprHost(slug)]
		if !ok {
			t.Fatalf("%s not listed: %s", slug, body)
		}
		want := ""
		if fleet != "" {
			want = fmt.Sprintf(fprHeldWords, fleet)
		}
		if got := fprString(t, row, "route_held"); got != want {
			t.Errorf("%s route_held = %q, want %q", slug, got, want)
		}
	}
}

// Whole-branch review round 2: C08 reads the destination after the edge's
// platform-alias fold, where a platform alias takes its source's entry. A
// record placed on home whose host is a platform alias placed on home, but
// whose source is on away, is held: requests go toward away. A record
// placed on home whose host is an unplaced platform alias of a source on
// home is not: requests go toward home.
func TestHeldHostFollowsThePlatformAliasFold(t *testing.T) {
	fx := newConsoleFixture(t)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	created := time.Now().UTC().Add(-10 * time.Second)
	home, away := registry.PlacementTarget("home"), registry.PlacementTarget("away")
	toAway := fprRecord(t, fx, "toaway", home, created)
	toHome := fprRecord(t, fx, "tohome", home, created)
	reg := openTestReg(t, fx)
	fprFleets(t, reg, map[string]string{"home": fx.sqid, "away": fx.sqid})
	row := func(host, slug, region, socket string, platform bool) registry.Route {
		return registry.Route{Host: host, Slug: slug, Kind: "instance", App: "shop", Account: fx.sqid,
			Region: region, Socket: socket, Channel: "stable", Status: "ready", Platform: platform}
	}
	for _, rt := range []registry.Route{
		row("src-away.example.com", "src-away", away, "/run/carlos/away.sock", false),
		row(toAway.Host, "toaway", home, "/run/carlos/away.sock", true),
		row("src-home.example.com", "src-home", home, "/run/carlos/home.sock", false),
		row(toHome.Host, "tohome", "", "/run/carlos/home.sock", true),
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatalf("%s: %v", rt.Host, err)
		}
	}
	reg.Close()
	token := cliToken(t, fx, "paul@keymail.dev", "code-fpr-fold")

	rows, body := fprListed(t, fx, token)
	for slug, want := range map[string]string{"toaway": fmt.Sprintf(fprHeldWords, "home"), "tohome": ""} {
		row, ok := rows[fprHost(slug)]
		if !ok {
			t.Fatalf("%s not listed: %s", slug, body)
		}
		if got := fprString(t, row, "route_held"); got != want {
			t.Errorf("%s route_held = %q, want %q", slug, got, want)
		}
	}
}

// Controller ruling 1 (Task 11 review): an unplace leaves no fleet behind.
// The placement column is "" both for an app never placed and for one
// unplaced, and appPlacement and the startup backfill read the app's rows
// when it is "". So an unplace clears the fleet from the app's own
// non-forward rows on the console's box (a legacy hand row here), and both
// readers skip forward rows, which follow the records and are never a
// legacy placement. After the unplace, a new instance inherits no fleet and
// the backfill writes none, while the forward row is still there (the hub's
// next pass retires it). The forward row itself is not the console's to
// write: it stays as it was.
func TestUnplaceLeavesNoFleetBehind(t *testing.T) {
	fx := newConsoleFixture(t)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	enableInstances(t, fx, "shop", provision.Manifest{Schema: 1, App: "shop", Domain: "example.com",
		Channel: "stable", Regions: []string{"ie"}, Seed: []string{"seed"}})
	home := registry.PlacementTarget("home")
	reg := openTestReg(t, fx)
	t.Cleanup(func() { reg.Close() })
	// A legacy placed hand row (carlos add, then an older apps place).
	if err := reg.Upsert(registry.Route{Host: fprHost("hand"), Slug: "hand", Kind: "instance", App: "shop",
		Account: fx.sqid, Region: home, Channel: "stable", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	fwd := provision.Record{Host: fprHost("fwd"), Slug: "fwd", App: "shop", Account: fx.sqid, Region: home, Channel: "stable"}
	fprForward(t, reg, fwd)
	fwdBefore, err := reg.Get(fwd.Host)
	if err != nil || fwdBefore == nil {
		t.Fatalf("fixture forward row: %v", err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-fpr-unplace")
	if st, body := postJSON(t, fleetsURL(fx, fx.sqid)+"/new",
		map[string]string{"name": "home", "bucket": "home-data"}, token); st != http.StatusOK {
		t.Fatalf("create fleet = %d %v", st, body)
	}
	if st, body := postJSON(t, placeURL(fx, "shop"), map[string]string{"target": home}, token); st != http.StatusOK {
		t.Fatalf("place = %d %v", st, body)
	}
	if rt, _ := reg.Get(fprHost("hand")); rt == nil || rt.Region != home {
		t.Fatalf("a place stamped the hand row: %+v", rt)
	}

	if st, body := postJSON(t, placeURL(fx, "shop"), map[string]string{"target": ""}, token); st != http.StatusOK {
		t.Fatalf("unplace = %d %v", st, body)
	}
	if rt, err := reg.Get(fprHost("hand")); err != nil || rt == nil || rt.Region != "" {
		t.Errorf("after the unplace the hand row is %+v %v, want Region \"\"", rt, err)
	}
	if rt, err := reg.Get(fwd.Host); err != nil || rt == nil || *rt != *fwdBefore {
		t.Errorf("the unplace wrote the forward row:\n got %+v %v\nwant %+v", rt, err, fwdBefore)
	}

	code, _, out := rawReq(t, http.MethodPost, instancesURL(fx, fx.sqid, "shop"), token, `{"host":"fresh.example.com","region":"ie"}`)
	if code != http.StatusCreated {
		t.Fatalf("create after the unplace = %d %s", code, out)
	}
	var rec provision.Record
	if err := json.Unmarshal([]byte(out), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Region != "ie" {
		t.Errorf("a new instance after the unplace has Region %q, want ie: it inherited a fleet", rec.Region)
	}

	if err := fx.srv.backfillAppPlacements(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, err := fx.st.AppPlacement(OpsAccountID, "shop"); err != nil || got != "" {
		t.Errorf("the backfill after the unplace wrote placement %q %v, want \"\"", got, err)
	}
}
